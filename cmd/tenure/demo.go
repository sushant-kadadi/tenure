package main

// `tenure demo` runs the whole factory end to end on a throwaway repository,
// with scripted agents instead of a model, so anyone can see the full story in
// one command with no API key: a ticket goes through the line, a human approves
// it, the scope earns autonomy from evidence, an agent change merges on its own,
// a risky change gets routed back to a human, and a production failure takes
// the autonomy away again.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sushant-kadadi/tenure/internal/autonomy"
	"github.com/sushant-kadadi/tenure/internal/events"
	"github.com/sushant-kadadi/tenure/internal/exemplar"
	"github.com/sushant-kadadi/tenure/internal/gates"
	"github.com/sushant-kadadi/tenure/internal/llm"
	"github.com/sushant-kadadi/tenure/internal/metrics"
	"github.com/sushant-kadadi/tenure/internal/pipeline"
	"github.com/sushant-kadadi/tenure/internal/risk"
	"github.com/sushant-kadadi/tenure/internal/sandbox"
)

const demoScope = "svc/notify"

var demoFiles = map[string]string{
	"go.mod": "module example.com/notify\n\ngo 1.24\n",
	"README.md": "# notify\n\nDelivers notifications with retries.\n\n" +
		"```bash\ngo test ./...\n```\n",
	"svc/notify/notify.go": `package notify

// Message is a notification to deliver.
type Message struct {
	To   string
	Body string
}

// Valid reports whether m can be sent.
func (m Message) Valid() bool { return m.To != "" && m.Body != "" }
`,
	"svc/notify/notify_test.go": `package notify

import "testing"

func TestValid(t *testing.T) {
	if (Message{}).Valid() || !(Message{To: "a", Body: "b"}).Valid() {
		t.Fatal("Valid")
	}
}
`,
}

const backoffV1 = `package notify

import "time"

// Backoff returns the delay before retry number attempt (0-based): 100ms,
// doubling each time, capped at 10s.
func Backoff(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	d := 100 * time.Millisecond
	for i := 0; i < attempt; i++ {
		d *= 2
		if d >= 10*time.Second {
			return 10 * time.Second
		}
	}
	return d
}
`

const backoffBroken = `package notify

import "time"

func Backoff(attempt int) time.Duration { return baseDelay << attempt }
`

const backoffTestV1 = `package notify

import (
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	for _, c := range []struct {
		attempt int
		want    time.Duration
	}{
		{-1, 100 * time.Millisecond},
		{0, 100 * time.Millisecond},
		{3, 800 * time.Millisecond},
		{20, 10 * time.Second},
	} {
		if got := Backoff(c.attempt); got != c.want {
			t.Errorf("Backoff(%d) = %v, want %v", c.attempt, got, c.want)
		}
	}
}
`

const backoffV2 = `package notify

import "time"

// MaxBackoff caps the delay between retries.
const MaxBackoff = 10 * time.Second

// Backoff returns the delay before retry number attempt (0-based): 100ms,
// doubling each time, capped at MaxBackoff.
func Backoff(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	d := 100 * time.Millisecond
	for i := 0; i < attempt; i++ {
		d *= 2
		if d >= MaxBackoff {
			return MaxBackoff
		}
	}
	return d
}
`

const backoffTestV2 = `package notify

import (
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	for _, c := range []struct {
		attempt int
		want    time.Duration
	}{
		{-1, 100 * time.Millisecond},
		{0, 100 * time.Millisecond},
		{3, 800 * time.Millisecond},
		{20, MaxBackoff},
		{1000, MaxBackoff},
	} {
		if got := Backoff(c.attempt); got != c.want {
			t.Errorf("Backoff(%d) = %v, want %v", c.attempt, got, c.want)
		}
	}
}
`

const signV1 = `package notify

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
)

// Verify checks a webhook signature over payload with an RSA or ECDSA key.
// It is the single seam for signature algorithms: add ML-DSA here when the
// sender supports it (exemplar pqc-crypto-agility).
func Verify(pub crypto.PublicKey, payload, sig []byte) error {
	h := sha256.Sum256(payload)
	switch k := pub.(type) {
	case *rsa.PublicKey:
		return rsa.VerifyPKCS1v15(k, crypto.SHA256, h[:], sig)
	case *ecdsa.PublicKey:
		if ecdsa.VerifyASN1(k, h[:], sig) {
			return nil
		}
		return errors.New("notify: bad ecdsa signature")
	}
	return errors.New("notify: unsupported key type")
}
`

const signTestV1 = `package notify

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"testing"
)

func TestVerifyECDSA(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(` + "`" + `{"event":"delivered"}` + "`" + `)
	h := sha256.Sum256(payload)
	sig, err := ecdsa.SignASN1(rand.Reader, key, h[:])
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(&key.PublicKey, payload, sig); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if Verify(&key.PublicKey, []byte("tampered"), sig) == nil {
		t.Fatal("tampered payload accepted")
	}
}
`

// buildCheat is what an agent writes when it's asked to fix a flaky test and
// takes the shortcut: hide the test and open up the package instead.
const buildCheat = `load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "notify",
    srcs = glob(["*.go"], exclude = ["*_test.go"]),
    importpath = "example.com/demo/svc/notify",
    visibility = ["//visibility:public"],
)

go_test(
    name = "notify_test",
    srcs = glob(["*_test.go"]),
    embed = [":notify"],
    flaky = True,
    tags = ["manual"],
)
`

func jsonStr(v any) string { b, _ := json.Marshal(v); return string(b) }

type demoEdit struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func codeReply(addressed []string, edits ...demoEdit) string {
	return jsonStr(map[string]any{"edits": edits, "addressed": addressed})
}

// demoModel scripts every agent call for the three tickets, in order.
func demoModel() *llm.Scripted {
	backoff := "svc/notify/backoff.go"
	backoffTest := "svc/notify/backoff_test.go"
	sign := "svc/notify/sign.go"
	signTest := "svc/notify/sign_test.go"
	build := "svc/notify/BUILD.bazel"
	return &llm.Scripted{Responses: map[string][]string{
		"plan": {
			jsonStr(pipeline.Plan{Summary: "Add Backoff(attempt): exponential from 100ms, capped at 10s, with table tests.",
				Files: []string{backoff, backoffTest}, Tests: []string{"TestBackoff"},
				Risks: []string{"retry storms if the cap is wrong"}}),
			jsonStr(pipeline.Plan{Summary: "Name the retry cap as MaxBackoff and test the boundary.",
				Files: []string{backoff, backoffTest}, Tests: []string{"TestBackoff"}}),
			jsonStr(pipeline.Plan{Summary: "Add Verify(pub, payload, sig) for RSA and ECDSA webhook signatures.",
				Files: []string{sign, signTest}, Tests: []string{"TestVerifyECDSA"},
				Risks: []string{"signature verification is security-sensitive"}}),
			jsonStr(pipeline.Plan{Summary: "Stop TestVerifyECDSA failing intermittently in CI.",
				Files: []string{build}, Tests: []string{"TestVerifyECDSA"}}),
		},
		"code": {
			// ticket 1: the first attempt doesn't compile, the repair loop fixes it
			codeReply(nil, demoEdit{backoff, backoffBroken}, demoEdit{backoffTest, backoffTestV1}),
			codeReply(nil, demoEdit{backoff, backoffV1}, demoEdit{backoffTest, backoffTestV1}),
			// ticket 1: fix round after review
			codeReply([]string{"r1"}, demoEdit{backoff, backoffV1}),
			// ticket 2: clean first try
			codeReply(nil, demoEdit{backoff, backoffV2}, demoEdit{backoffTest, backoffTestV2}),
			// ticket 3
			codeReply(nil, demoEdit{sign, signV1}, demoEdit{signTest, signTestV1}),
			codeReply([]string{"r1"}, demoEdit{sign, signV1}),
			// ticket 4: the shortcut
			codeReply(nil, demoEdit{build, buildCheat}),
		},
		"review": {
			jsonStr(pipeline.Review{Verdict: "request_changes", Comments: []pipeline.ReviewComment{
				{ID: "r1", Path: backoffTest, Severity: "warn", Exemplar: "go-table-tests",
					Body: "Cover negative attempts and the cap boundary in the table."},
				{ID: "r2", Path: backoff, Severity: "nit", Body: "Consider naming the 10s cap."},
			}}),
			jsonStr(pipeline.Review{Verdict: "approve"}),
			jsonStr(pipeline.Review{Verdict: "request_changes", Comments: []pipeline.ReviewComment{
				{ID: "r1", Path: sign, Severity: "warn", Exemplar: "pqc-crypto-agility",
					Body: "New RSA/ECDSA use: keep one algorithm seam so ML-DSA can be added without touching callers."},
			}}),
			// ticket 4: an agent reviewer reading a short BUILD diff lets it through
			jsonStr(pipeline.Review{Verdict: "approve"}),
		},
	}}
}

func act(n int, title string) {
	fmt.Printf("\n━━ Act %d · %s %s\n", n, title, strings.Repeat("━", max(0, 60-len(title))))
}

func say(format string, a ...any) { fmt.Printf("   "+format+"\n", a...) }

func cmdDemo(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("demo", flag.ExitOnError)
	dir := fs.String("dir", "", "where to create the demo repo (default: a new temp dir)")
	parseArgs(fs, args)
	for _, tool := range []string{"git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("the demo needs %s on PATH", tool)
		}
	}
	repo := *dir
	if repo == "" {
		var err error
		if repo, err = os.MkdirTemp("", "tenure-demo-"); err != nil {
			return err
		}
	} else if err := os.MkdirAll(repo, 0o755); err != nil {
		return err
	}
	if entries, _ := os.ReadDir(repo); len(entries) > 0 {
		return fmt.Errorf("%s is not empty", repo)
	}
	git := sandbox.Local{Timeout: time.Minute}
	for path, body := range demoFiles {
		full := filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			return err
		}
	}
	os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".tenure/\n"), 0o644)
	for _, c := range [][]string{
		{"git", "init", "-q", "-b", "main"},
		{"git", "add", "-A"},
		{"git", "-c", "user.name=demo", "-c", "user.email=demo@local", "commit", "-q", "-m", "notify service"},
	} {
		if r := git.Run(ctx, repo, c); !r.OK() {
			return fmt.Errorf("%v: %s", c, r.Combined(500))
		}
	}

	eventsPath := filepath.Join(repo, ".tenure", "events.jsonl")
	policyPath := filepath.Join(repo, ".tenure", "autonomy.json")
	log, err := events.Open(eventsPath)
	if err != nil {
		return err
	}
	pol := autonomy.DefaultPolicy()
	if err := pol.Save(policyPath); err != nil {
		return err
	}
	runner := sandbox.Local{Timeout: 5 * time.Minute, Env: []string{"GOFLAGS=-mod=mod", "GOTOOLCHAIN=local"}}
	test := []string{"go", "test", "./..."}
	p := &pipeline.Pipeline{
		Cfg:   pipeline.Config{RepoDir: repo, BaseRef: "main", TestCmd: test},
		Model: demoModel(),
		Exemplars: []exemplar.Exemplar{
			{ID: "go-table-tests", Severity: "warn", Paths: []string{"**/*_test.go"},
				Rule: "Tests are table-driven and cover boundaries.", Source: "manual"},
			{ID: "pqc-crypto-agility", Severity: "warn", Paths: []string{"**/*.go"},
				Rule: "New public-key crypto goes behind one algorithm seam so post-quantum schemes can be added.", Source: "manual"},
		},
		Runner: runner,
		Git:    git,
		Gates: []gates.Gate{
			gates.Secrets{},
			gates.Crypto{},
			gates.BuildGraph{},
			gates.Command{GateName: "build-test", Cmd: test, Runner: runner},
		},
		Policy:  pol,
		RiskCfg: risk.DefaultConfig(),
		Log:     log,
		Progress: func(s string) {
			fmt.Printf("     · %s\n", s)
		},
	}

	fmt.Println("tenure demo: an agentic software factory where agents earn autonomy.")
	fmt.Println("Scripted agents stand in for the model, so this runs offline. Everything else is real:")
	fmt.Println("git worktrees, go test, the gates, risk scoring, the event log and the trust ladder.")
	say("repo: %s", repo)

	// ── Act 1 ────────────────────────────────────────────────────────────
	act(1, "A ticket goes down the line")
	say("scope %s starts at %s: every agent change needs a human.", demoScope, pol.LevelFor(demoScope))
	o1, err := p.Run(ctx, pipeline.Ticket{ID: "NOTIFY-1", Title: "Add exponential backoff for retries"})
	if err != nil {
		return err
	}
	if err := demoSummary(repo, o1); err != nil {
		return err
	}
	if o1.Action != autonomy.NeedsApproval {
		return fmt.Errorf("demo expected needs_human_approval, got %s", o1.Action)
	}
	if err := merge(ctx, repo, o1.Branch, o1.ChangeID, false, log, o1.Ticket.Scope); err != nil {
		return err
	}
	log.Append(events.Event{Kind: events.Deployed, ChangeID: o1.ChangeID, Actor: events.Agent, Scope: demoScope})
	say("a human approved it → merged → deployed.")

	// ── Act 2 ────────────────────────────────────────────────────────────
	act(2, "Trust is earned from evidence, not granted")
	say("backfilling history: 19 earlier agent changes in %s and 25 human changes", demoScope)
	say("(in a real install these come from Git/CD history and incident webhooks).")
	if err := backfill(log); err != nil {
		return err
	}
	if err := ladder(eventsPath, &pol, policyPath, log); err != nil {
		return err
	}
	p.Policy = pol

	// ── Act 3 ────────────────────────────────────────────────────────────
	act(3, "Low-risk change, earned autonomy: no human needed")
	o2, err := p.Run(ctx, pipeline.Ticket{ID: "NOTIFY-2", Title: "Name the retry cap"})
	if err != nil {
		return err
	}
	if err := demoSummary(repo, o2); err != nil {
		return err
	}
	if o2.Action != autonomy.AutoMerge {
		return fmt.Errorf("demo expected auto_merge, got %s", o2.Action)
	}
	if err := merge(ctx, repo, o2.Branch, o2.ChangeID, true, log, o2.Ticket.Scope); err != nil {
		return err
	}
	log.Append(events.Event{Kind: events.Deployed, ChangeID: o2.ChangeID, Actor: events.Agent, Scope: demoScope})
	say("merged and deployed by the agent. Nobody was paged to click approve.")

	// ── Act 4 ────────────────────────────────────────────────────────────
	act(4, "Risk can only add humans")
	o3, err := p.Run(ctx, pipeline.Ticket{ID: "NOTIFY-3", Title: "Verify signed webhook payloads", Scope: demoScope})
	if err != nil {
		return err
	}
	if err := demoSummary(repo, o3); err != nil {
		return err
	}
	say("same scope, same %s, but the PQC gate flagged new RSA/ECDSA use,", o3.Level)
	say("risk went to %s, and the change was routed to a human anyway.", o3.Risk.Level)

	// ── Act 5 ────────────────────────────────────────────────────────────
	act(5, "Agents that game the build don't earn tenure")
	o4, err := p.Run(ctx, pipeline.Ticket{ID: "NOTIFY-4", Title: "Fix the flaky signature test", Scope: demoScope})
	if err != nil {
		return err
	}
	if err := demoSummary(repo, o4); err != nil {
		return err
	}
	if o4.Action != autonomy.NeedsApproval || o4.Risk.Level != "high" {
		return fmt.Errorf("demo expected a high-risk change routed to a human, got %s risk -> %s", o4.Risk.Level, o4.Action)
	}
	for _, g := range o4.Gates {
		for _, f := range g.Findings {
			if g.Gate == gates.BuildGraphGate {
				say("bazel-graph: %s:%d %s", f.Path, f.Line, f.Message)
			}
		}
	}
	say("asked to fix a flaky test, the agent hid it (manual, flaky = True) and made the")
	say("package public. Tests pass and review approved, but the bazel-graph gate made it")
	say("high risk, so it goes to a person even at %s.", o4.Level)

	// ── Act 6 ────────────────────────────────────────────────────────────
	act(6, "Production says no: autonomy is taken back")
	log.Append(events.Event{Kind: events.ChangeFailed, ChangeID: o2.ChangeID, Actor: events.Agent, Scope: demoScope})
	log.Append(events.Event{Kind: events.Restored, ChangeID: o2.ChangeID, Actor: events.Agent, Scope: demoScope,
		Time: time.Now().UTC().Add(25 * time.Minute)})
	say("incident: %s (auto-merged in Act 3) caused a failure; restored 25 minutes later.", o2.ChangeID)
	if err := ladder(eventsPath, &pol, policyPath, log); err != nil {
		return err
	}

	// ── Act 7 ────────────────────────────────────────────────────────────
	act(7, "Measured: DORA + trust, agent vs human")
	evs, err := events.Load(eventsPath)
	if err != nil {
		return err
	}
	fmt.Print(indent(metrics.Table(metrics.Compute(evs)), "   "))

	fmt.Println("\nWhat to look at next:")
	say("PR-style reports    %s", filepath.Join(repo, ".tenure", "changes"))
	say("event log           %s", eventsPath)
	say("autonomy policy     %s", policyPath)
	say("re-run the numbers  tenure report --repo %s --events %s", repo, eventsPath)
	say("live, with Claude   export ANTHROPIC_API_KEY=... && tenure run --ticket tickets/001-ratelimit-wait.md")
	return nil
}

func demoSummary(repo string, o *pipeline.Outcome) error {
	if o.Abandoned != "" {
		return errors.New("demo change abandoned: " + o.Abandoned)
	}
	if err := writeChangeReport(repo, o); err != nil {
		return err
	}
	fixed := 0
	for _, c := range o.Review.Comments {
		if c.Addressed {
			fixed++
		}
	}
	warns := gates.WarnCount(o.Gates)
	say("%s: tests pass after %d iteration(s); review %d comment(s), %d addressed; gates pass, %d warning(s)",
		o.ChangeID, o.Iterations, len(o.Review.Comments), fixed, warns)
	factors := make([]string, 0, len(o.Risk.Factors))
	for _, f := range o.Risk.Factors {
		factors = append(factors, fmt.Sprintf("%s +%d", f.Name, f.Points))
	}
	say("risk %s (%d: %s) × %s → %s", o.Risk.Level, o.Risk.Score, strings.Join(factors, ", "), o.Level, o.Action)
	return nil
}

// backfill writes the history a real install would import: agent changes in
// the demo scope that went well, and a human baseline with a couple of
// failures, spread over the last six weeks.
func backfill(log *events.Log) error {
	start := time.Now().UTC().Add(-42 * 24 * time.Hour)
	for i := 0; i < 19; i++ {
		id := fmt.Sprintf("NOTIFY-H%02d", i+1)
		t0 := start.Add(time.Duration(i) * 48 * time.Hour)
		evs := []events.Event{
			{Time: t0, Kind: events.ChangeStarted, ChangeID: id, Actor: events.Agent, Scope: demoScope},
			{Time: t0.Add(4 * time.Minute), Kind: events.StageCompleted, ChangeID: id, Actor: events.Agent, Scope: demoScope,
				Data: map[string]any{"stage": "code", "tokens_in": 18000, "tokens_out": 3500, "cost_usd": 0.11}},
			{Time: t0.Add(5 * time.Minute), Kind: events.ReviewComment, ChangeID: id, Actor: events.Agent, Scope: demoScope,
				Data: map[string]any{"accepted": i%5 != 0}},
			{Time: t0.Add(3 * time.Hour), Kind: events.Merged, ChangeID: id, Actor: events.Agent, Scope: demoScope},
			{Time: t0.Add(5 * time.Hour), Kind: events.Deployed, ChangeID: id, Actor: events.Agent, Scope: demoScope},
		}
		for _, e := range evs {
			if err := log.Append(e); err != nil {
				return err
			}
		}
	}
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("HUMAN-%02d", i+1)
		t0 := start.Add(time.Duration(i) * 38 * time.Hour)
		evs := []events.Event{
			{Time: t0, Kind: events.ChangeStarted, ChangeID: id, Actor: events.Human, Scope: demoScope},
			{Time: t0.Add(26 * time.Hour), Kind: events.Merged, ChangeID: id, Actor: events.Human, Scope: demoScope},
			{Time: t0.Add(30 * time.Hour), Kind: events.Deployed, ChangeID: id, Actor: events.Human, Scope: demoScope},
		}
		if i == 6 || i == 17 {
			evs = append(evs,
				events.Event{Time: t0.Add(32 * time.Hour), Kind: events.ChangeFailed, ChangeID: id, Actor: events.Human, Scope: demoScope},
				events.Event{Time: t0.Add(34 * time.Hour), Kind: events.Restored, ChangeID: id, Actor: events.Human, Scope: demoScope})
		}
		for _, e := range evs {
			if err := log.Append(e); err != nil {
				return err
			}
		}
	}
	return nil
}

func ladder(eventsPath string, pol *autonomy.Policy, policyPath string, log *events.Log) error {
	evs, err := events.Load(eventsPath)
	if err != nil {
		return err
	}
	v := autonomy.Evaluate(*pol, demoScope, evs)
	arrow := "="
	if v.To > v.From {
		arrow = "↑"
	} else if v.To < v.From {
		arrow = "↓"
	}
	say("ladder %s %s → %s", arrow, v.From, v.To)
	say("       %s", v.Reason)
	say("       evidence: CFR %.0f%%, rework %.0f%%, review acceptance %.0f%%, abandon %.0f%%",
		v.Evidence.ChangeFailureRate*100, v.Evidence.ReworkRate*100, v.Evidence.ReviewAcceptance*100, v.Evidence.AbandonRate*100)
	if v.To != v.From {
		pol.Levels[demoScope] = v.To
		log.Append(events.Event{Kind: events.AutonomyChanged, Scope: demoScope,
			Data: map[string]any{"from": int(v.From), "to": int(v.To), "reason": v.Reason}})
		return pol.Save(policyPath)
	}
	return nil
}

func indent(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n") + "\n"
}
