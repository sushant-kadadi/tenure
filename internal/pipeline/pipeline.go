// Package pipeline is the factory line: plan -> code -> test -> review ->
// fix -> gates -> risk -> autonomy decision. Every stage is logged so the
// change can be measured and the agent's tenure updated.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sushant-kadadi/tenure/internal/autonomy"
	"github.com/sushant-kadadi/tenure/internal/diagnose"
	"github.com/sushant-kadadi/tenure/internal/events"
	"github.com/sushant-kadadi/tenure/internal/exemplar"
	"github.com/sushant-kadadi/tenure/internal/gates"
	"github.com/sushant-kadadi/tenure/internal/jsonx"
	"github.com/sushant-kadadi/tenure/internal/llm"
	"github.com/sushant-kadadi/tenure/internal/risk"
	"github.com/sushant-kadadi/tenure/internal/sandbox"
)

// Ticket is a unit of work.
type Ticket struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Scope string `json:"scope,omitempty"` // e.g. "targets/go"; derived from the plan if empty
}

// Config controls one factory line.
type Config struct {
	RepoDir  string   // git repository the agents work on
	BaseRef  string   // branch/commit to start from (default HEAD)
	WorkRoot string   // where worktrees are created (default <repo>/.tenure/work)
	TestCmd  []string // e.g. ["bazel","test","//..."]
	// RawFeedback sends the agent the last 8000 bytes of test output instead
	// of a distilled failure report (for A/B comparisons).
	RawFeedback       bool
	MaxCodeIterations int // build/test fix attempts (default 3)
	MaxFileBytes      int // per-file context cap (default 40k)
	UseBazelRdeps     bool
}

// Pipeline wires the stages together.
type Pipeline struct {
	Cfg       Config
	Model     llm.Client
	Exemplars []exemplar.Exemplar
	Runner    sandbox.Runner // builds, tests, command gates (may be Docker)
	Git       sandbox.Runner // git + bazel query on the host
	Gates     []gates.Gate
	Policy    autonomy.Policy
	RiskCfg   risk.Config
	Log       *events.Log
	Progress  func(string)
}

// Plan from the planning agent.
type Plan struct {
	Summary string   `json:"summary"`
	Files   []string `json:"files"`
	Tests   []string `json:"tests"`
	Risks   []string `json:"risks"`
}

// ReviewComment from the review agent.
type ReviewComment struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Exemplar  string `json:"exemplar"`
	Severity  string `json:"severity"`
	Body      string `json:"body"`
	Addressed bool   `json:"addressed"`
}

// Review from the review agent.
type Review struct {
	Verdict  string          `json:"verdict"`
	Comments []ReviewComment `json:"comments"`
}

type edit struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type codeReply struct {
	Edits     []edit   `json:"edits"`
	Addressed []string `json:"addressed"`
	Notes     string   `json:"notes"`
}

// Outcome is everything the line produced.
type Outcome struct {
	ChangeID    string          `json:"change_id"`
	Ticket      Ticket          `json:"ticket"`
	Branch      string          `json:"branch"`
	Worktree    string          `json:"worktree"`
	Plan        Plan            `json:"plan"`
	Iterations  int             `json:"iterations"`
	TestsPassed bool            `json:"tests_passed"`
	Review      Review          `json:"review"`
	Gates       []gates.Result  `json:"gates"`
	GatesPassed bool            `json:"gates_passed"`
	Risk        risk.Result     `json:"risk"`
	Level       autonomy.Level  `json:"autonomy_level"`
	Action      autonomy.Action `json:"action"`
	TokensIn    int             `json:"tokens_in"`
	TokensOut   int             `json:"tokens_out"`
	CostUSD     float64         `json:"cost_usd"`
	Duration    time.Duration   `json:"duration_ns"`
	Diff        string          `json:"-"`
	Abandoned   string          `json:"abandoned,omitempty"`
}

func (p *Pipeline) say(format string, a ...any) {
	if p.Progress != nil {
		p.Progress(fmt.Sprintf(format, a...))
	}
}

func (p *Pipeline) defaults() {
	if p.Cfg.BaseRef == "" {
		p.Cfg.BaseRef = "HEAD"
	}
	if p.Cfg.WorkRoot == "" {
		p.Cfg.WorkRoot = filepath.Join(p.Cfg.RepoDir, ".tenure", "work")
	}
	if p.Cfg.MaxCodeIterations <= 0 {
		p.Cfg.MaxCodeIterations = 3
	}
	if p.Cfg.MaxFileBytes <= 0 {
		p.Cfg.MaxFileBytes = 40_000
	}
	if p.Git == nil {
		p.Git = sandbox.Local{Timeout: 10 * time.Minute}
	}
	if p.Runner == nil {
		p.Runner = p.Git
	}
}

// Run takes a ticket through the whole line.
func (p *Pipeline) Run(ctx context.Context, t Ticket) (*Outcome, error) {
	p.defaults()
	start := time.Now()
	meter := llm.NewMeter(p.Model)
	if t.ID == "" {
		t.ID = time.Now().UTC().Format("20060102-150405")
	}
	o := &Outcome{ChangeID: t.ID, Ticket: t, Branch: "tenure/" + t.ID}

	// --- worktree ---------------------------------------------------------
	base, err := p.git(ctx, p.Cfg.RepoDir, "rev-parse", p.Cfg.BaseRef)
	if err != nil {
		return nil, err
	}
	base = strings.TrimSpace(base)
	o.Worktree = filepath.Join(p.Cfg.WorkRoot, t.ID)
	if err := os.MkdirAll(p.Cfg.WorkRoot, 0o755); err != nil {
		return nil, err
	}
	if _, err := p.git(ctx, p.Cfg.RepoDir, "worktree", "add", "-b", o.Branch, o.Worktree, base); err != nil {
		return nil, err
	}
	wt := o.Worktree

	// --- plan ---------------------------------------------------------------
	p.say("plan: reading repository")
	files, _ := p.git(ctx, wt, "ls-files")
	fileList := capLines(files, 600)
	stageStart := time.Now()
	resp, err := meter.Complete(ctx, llm.Request{Stage: "plan", System: planSystem, MaxTokens: 4000,
		Messages: []llm.Message{{Role: "user", Content: fmt.Sprintf("Ticket %s: %s\n\n%s\n\nRepository files:\n%s", t.ID, t.Title, t.Body, fileList)}}})
	if err != nil {
		return o, fmt.Errorf("plan: %w", err)
	}
	if err := jsonx.Extract(resp.Text, &o.Plan); err != nil {
		return o, fmt.Errorf("plan: %w", err)
	}
	o.Plan.Files = cleanPaths(o.Plan.Files)
	if t.Scope == "" {
		t.Scope = deriveScope(o.Plan.Files)
		o.Ticket.Scope = t.Scope
	}
	p.log(events.Event{Kind: events.ChangeStarted, ChangeID: t.ID, Actor: events.Agent, Scope: t.Scope,
		Data: map[string]any{"title": t.Title, "branch": o.Branch}})
	p.stage(meter, t, "plan", stageStart)
	p.say("plan: %d files -> %s", len(o.Plan.Files), strings.Join(o.Plan.Files, ", "))

	// --- code + test loop ------------------------------------------------------
	stageStart = time.Now()
	touched := append([]string(nil), o.Plan.Files...)
	feedback := ""
	for i := 1; i <= p.Cfg.MaxCodeIterations; i++ {
		o.Iterations = i
		p.say("code: iteration %d", i)
		reply, err := p.code(ctx, meter, wt, t, o.Plan, touched, feedback, nil)
		if err != nil {
			return p.abandon(o, t, fmt.Sprintf("coding agent error: %v", err), start, meter), nil
		}
		touched = union(touched, editedPaths(reply))
		res, bep := p.runTests(ctx, wt)
		if res.OK() {
			o.TestsPassed = true
			p.say("code: tests pass")
			break
		}
		feedback = p.feedback(t, "code", res, bep)
	}
	p.stage(meter, t, "code", stageStart)
	if !o.TestsPassed {
		return p.abandon(o, t, fmt.Sprintf("tests still failing after %d iterations", o.Iterations), start, meter), nil
	}

	// --- review + fix ------------------------------------------------------------
	stageStart = time.Now()
	p.say("review: reviewing diff")
	diff, err := p.stagedDiff(ctx, wt, base, false)
	if err != nil {
		return o, err
	}
	sel := exemplar.Select(p.Exemplars, touched)
	resp, err = meter.Complete(ctx, llm.Request{Stage: "review", System: reviewSystem, MaxTokens: 4000,
		Messages: []llm.Message{{Role: "user", Content: fmt.Sprintf("Ticket: %s\n%s\n\nExemplars:\n%s\nDiff:\n%s",
			t.Title, t.Body, exemplar.Render(sel), truncate(diff, 60_000))}}})
	if err != nil {
		return o, fmt.Errorf("review: %w", err)
	}
	if err := jsonx.Extract(resp.Text, &o.Review); err != nil {
		return o, fmt.Errorf("review: %w", err)
	}
	p.stage(meter, t, "review", stageStart)
	actionable := []ReviewComment{}
	for i, c := range o.Review.Comments {
		if c.ID == "" {
			o.Review.Comments[i].ID = fmt.Sprintf("r%d", i+1)
		}
		if c.Severity == "block" || c.Severity == "warn" {
			actionable = append(actionable, o.Review.Comments[i])
		}
	}
	if len(actionable) > 0 {
		stageStart = time.Now()
		p.say("fix: addressing %d review comments", len(actionable))
		reply, err := p.code(ctx, meter, wt, t, o.Plan, touched, "", actionable)
		if err == nil {
			touched = union(touched, editedPaths(reply))
			done := map[string]bool{}
			for _, id := range reply.Addressed {
				done[id] = true
			}
			for i := range o.Review.Comments {
				o.Review.Comments[i].Addressed = done[o.Review.Comments[i].ID]
			}
			res, bep := p.runTests(ctx, wt)
			if !res.OK() {
				p.say("fix: tests broke, one repair attempt")
				if _, err := p.code(ctx, meter, wt, t, o.Plan, touched, p.feedback(t, "fix", res, bep), nil); err == nil {
					res, _ = p.runTests(ctx, wt)
				}
			}
			o.TestsPassed = res.OK()
		}
		p.stage(meter, t, "fix", stageStart)
		if !o.TestsPassed {
			return p.abandon(o, t, "tests failing after addressing review", start, meter), nil
		}
	}
	for _, c := range o.Review.Comments {
		p.log(events.Event{Kind: events.ReviewComment, ChangeID: t.ID, Actor: events.Agent, Scope: t.Scope,
			Data: map[string]any{"accepted": c.Addressed, "severity": c.Severity, "exemplar": c.Exemplar}})
	}

	// --- commit -------------------------------------------------------------------
	if _, err := p.git(ctx, wt, "add", "-A"); err != nil {
		return o, err
	}
	if _, err := p.git(ctx, wt, "-c", "user.name=tenure-agent", "-c", "user.email=agent@tenure.local",
		"commit", "-q", "-m", fmt.Sprintf("tenure(%s): %s\n\n%s", t.ID, t.Title, o.Plan.Summary)); err != nil {
		return o, err
	}
	o.Diff, _ = p.git(ctx, wt, "diff", base, "HEAD")

	// --- gates --------------------------------------------------------------------
	p.say("gates: running %d gates", len(p.Gates))
	u0, _ := p.git(ctx, wt, "diff", "-U0", base, "HEAD")
	ch := gates.ParseUnifiedDiff(u0)
	o.Gates, o.GatesPassed = gates.RunAll(ctx, p.Gates, wt, ch)
	for _, g := range o.Gates {
		p.log(events.Event{Kind: events.GateResult, ChangeID: t.ID, Actor: events.Agent, Scope: t.Scope,
			Data: map[string]any{"gate": g.Gate, "pass": g.Pass, "findings": len(g.Findings)}})
	}

	// --- risk + decision ------------------------------------------------------------
	changed, add, del, err := risk.DiffStat(ctx, p.Git, wt, base)
	if err != nil {
		return o, err
	}
	graph := gates.CountGate(o.Gates, gates.BuildGraphGate)
	in := risk.Input{Files: changed, Additions: add, Deletions: del,
		// build-graph findings get their own high-risk factor; don't count them twice
		GateWarnings: gates.WarnCount(o.Gates) - warnsFrom(o.Gates, gates.BuildGraphGate), BuildGraphFindings: graph}
	for _, f := range changed {
		if risk.IsTest(f) {
			in.TestsChanged = true
		}
	}
	if p.Cfg.UseBazelRdeps {
		if n, err := risk.BazelRdeps(ctx, p.Git, wt, changed); err == nil {
			in.Rdeps, in.RdepsKnown = n, true
		} else {
			p.say("risk: bazel rdeps unavailable: %v", err)
		}
	}
	o.Risk = risk.Score(p.RiskCfg, in)
	o.Level = p.Policy.LevelFor(t.Scope)
	o.Action = autonomy.Decide(o.Level, o.Risk.Level, o.GatesPassed)
	o.TokensIn, o.TokensOut = meter.Total()
	o.CostUSD = llm.CostUSD(o.TokensIn, o.TokensOut)
	o.Duration = time.Since(start)
	p.log(events.Event{Kind: events.Decision, ChangeID: t.ID, Actor: events.Agent, Scope: t.Scope,
		Data: map[string]any{"risk_score": o.Risk.Score, "risk_level": o.Risk.Level, "autonomy_level": int(o.Level),
			"action": string(o.Action), "gates_passed": o.GatesPassed}})
	p.say("decision: risk %s (%d), %s -> %s", o.Risk.Level, o.Risk.Score, o.Level, o.Action)
	return o, nil
}

func (p *Pipeline) code(ctx context.Context, meter *llm.Meter, wt string, t Ticket, plan Plan, files []string, failure string, comments []ReviewComment) (codeReply, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Ticket %s: %s\n%s\n\nPlan:\n%s\n\nExemplars you must follow:\n%s\n",
		t.ID, t.Title, t.Body, plan.Summary, exemplar.Render(exemplar.Select(p.Exemplars, files)))
	b.WriteString("\nCurrent contents of relevant files:\n")
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(wt, f))
		switch {
		case errors.Is(err, os.ErrNotExist):
			fmt.Fprintf(&b, "\n=== %s (does not exist yet) ===\n", f)
		case err != nil:
			continue
		default:
			fmt.Fprintf(&b, "\n=== %s ===\n%s\n", f, truncate(string(data), p.Cfg.MaxFileBytes))
		}
	}
	if failure != "" {
		fmt.Fprintf(&b, "\nThe build/tests FAILED with this output. Fix the cause:\n%s\n", failure)
	}
	if len(comments) > 0 {
		b.WriteString("\nAddress these review comments and list the ids you fixed in \"addressed\":\n")
		for _, c := range comments {
			fmt.Fprintf(&b, "- %s [%s] %s:%d %s (exemplar: %s)\n", c.ID, c.Severity, c.Path, c.Line, c.Body, c.Exemplar)
		}
	}
	resp, err := meter.Complete(ctx, llm.Request{Stage: "code", System: codeSystem, MaxTokens: 16000,
		Messages: []llm.Message{{Role: "user", Content: b.String()}}})
	if err != nil {
		return codeReply{}, err
	}
	var reply codeReply
	if err := jsonx.Extract(resp.Text, &reply); err != nil {
		return codeReply{}, err
	}
	for _, e := range reply.Edits {
		path, err := safePath(wt, e.Path)
		if err != nil {
			return reply, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return reply, err
		}
		if err := os.WriteFile(path, []byte(e.Content), 0o644); err != nil {
			return reply, err
		}
	}
	return reply, nil
}

func (p *Pipeline) abandon(o *Outcome, t Ticket, reason string, start time.Time, meter *llm.Meter) *Outcome {
	o.Abandoned = reason
	o.Action = autonomy.Blocked
	o.TokensIn, o.TokensOut = meter.Total()
	o.CostUSD = llm.CostUSD(o.TokensIn, o.TokensOut)
	o.Duration = time.Since(start)
	p.log(events.Event{Kind: events.ChangeAbandoned, ChangeID: t.ID, Actor: events.Agent, Scope: t.Scope,
		Data: map[string]any{"reason": reason}})
	p.say("abandoned: %s", reason)
	return o
}

func (p *Pipeline) stage(meter *llm.Meter, t Ticket, stage string, start time.Time) {
	in, out := meter.Usage(stage)
	p.log(events.Event{Kind: events.StageCompleted, ChangeID: t.ID, Actor: events.Agent, Scope: t.Scope,
		Data: map[string]any{"stage": stage, "tokens_in": in, "tokens_out": out,
			"cost_usd": llm.CostUSD(in, out), "duration_ms": time.Since(start).Milliseconds()}})
}

func (p *Pipeline) log(e events.Event) {
	if p.Log != nil {
		_ = p.Log.Append(e)
	}
}

func (p *Pipeline) git(ctx context.Context, dir string, args ...string) (string, error) {
	r := p.Git.Run(ctx, dir, append([]string{"git"}, args...))
	if !r.OK() {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), r.Combined(800))
	}
	return r.Stdout, nil
}

func (p *Pipeline) stagedDiff(ctx context.Context, wt, base string, _ bool) (string, error) {
	if _, err := p.git(ctx, wt, "add", "-A"); err != nil {
		return "", err
	}
	return p.git(ctx, wt, "diff", "--cached", base)
}

// safePath keeps agent edits inside the work tree and out of .git.
func safePath(root, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return "", fmt.Errorf("refusing edit path %q", rel)
	}
	clean := filepath.Clean(rel)
	if clean == ".." || strings.HasPrefix(clean, "../") || clean == ".git" || strings.HasPrefix(clean, ".git/") {
		return "", fmt.Errorf("refusing edit path %q", rel)
	}
	return filepath.Join(root, clean), nil
}

func cleanPaths(ps []string) []string {
	var out []string
	for _, p := range ps {
		p = strings.TrimPrefix(filepath.Clean(strings.TrimSpace(p)), "./")
		if p != "" && p != "." {
			out = append(out, p)
		}
	}
	return out
}

func editedPaths(r codeReply) []string {
	var out []string
	for _, e := range r.Edits {
		out = append(out, filepath.Clean(e.Path))
	}
	return out
}

func union(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range append(a, b...) {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

func deriveScope(files []string) string {
	for _, f := range files {
		parts := strings.Split(filepath.ToSlash(f), "/")
		if len(parts) >= 3 {
			return parts[0] + "/" + parts[1]
		}
		if len(parts) == 2 {
			return parts[0]
		}
	}
	return "root"
}

func capLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = append(lines[:n], fmt.Sprintf("... (%d more files)", len(lines)-n))
	}
	return strings.Join(lines, "\n")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n...(truncated)"
}

// warnsFrom counts the warnings raised by one gate.
func warnsFrom(rs []gates.Result, gate string) int {
	n := 0
	for _, r := range rs {
		if r.Gate == gate {
			n += gates.WarnCount([]gates.Result{r})
		}
	}
	return n
}

// bepFile is where Bazel writes its Build Event Protocol stream, relative to
// the worktree so the path works the same inside the Docker sandbox.
const bepFile = ".tenure-bep.json"

// runTests runs the test command. For bazel build/test it also asks Bazel for
// a BEP stream and for failing tests' logs, and returns the BEP bytes.
func (p *Pipeline) runTests(ctx context.Context, wt string) (sandbox.Result, []byte) {
	cmd := withBazelDiagnostics(p.Cfg.TestCmd)
	path := filepath.Join(wt, bepFile)
	_ = os.Remove(path)
	res := p.Runner.Run(ctx, wt, cmd)
	bep, _ := os.ReadFile(path)
	_ = os.Remove(path) // never let it reach the diff
	return res, bep
}

// withBazelDiagnostics adds --build_event_json_file and --test_output=errors
// to a bazel build/test command unless they are already set.
func withBazelDiagnostics(cmd []string) []string {
	if len(cmd) < 2 || filepath.Base(cmd[0]) != "bazel" && filepath.Base(cmd[0]) != "bazelisk" {
		return cmd
	}
	sub := -1
	for i, a := range cmd[1:] {
		if a == "test" || a == "build" {
			sub = i + 1
			break
		}
		if !strings.HasPrefix(a, "-") {
			return cmd // some other command, e.g. query
		}
	}
	if sub < 0 {
		return cmd
	}
	var add []string
	if !hasFlag(cmd, "--build_event_json_file") {
		add = append(add, "--build_event_json_file="+bepFile)
	}
	if cmd[sub] == "test" && !hasFlag(cmd, "--test_output") {
		add = append(add, "--test_output=errors")
	}
	out := append([]string{}, cmd[:sub+1]...)
	out = append(out, add...)
	return append(out, cmd[sub+1:]...)
}

func hasFlag(cmd []string, name string) bool {
	for _, a := range cmd {
		if a == name || strings.HasPrefix(a, name+"=") {
			return true
		}
	}
	return false
}

// feedback turns a failed test run into what the coding agent sees, and
// records how much was cut.
func (p *Pipeline) feedback(t Ticket, stage string, res sandbox.Result, bep []byte) string {
	raw := res.Combined(0)
	out := ""
	failures := 0
	if p.Cfg.RawFeedback {
		out = res.Combined(8000)
	} else {
		r := diagnose.Analyze(raw, bep, diagnose.DefaultLimits)
		failures = len(r.Failures)
		out = r.String(diagnose.DefaultLimits.MaxBytes)
		if len(raw) <= len(out) {
			out = raw // already short: nothing to cut
		}
	}
	p.say("%s: tests failed (exit %d); sending %s of %s output", stage, res.ExitCode, size(len(out)), size(len(raw)))
	p.log(events.Event{Kind: events.TestFeedback, ChangeID: t.ID, Actor: events.Agent, Scope: t.Scope,
		Data: map[string]any{"stage": stage, "raw_bytes": len(raw), "sent_bytes": len(out),
			"distilled": !p.Cfg.RawFeedback, "bep_failures": failures}})
	return out
}

func size(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f KB", float64(n)/1024)
}
