// Command tenure is an agentic software factory where AI agents earn
// autonomy through rules, gates and production signals.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sushant-kadadi/tenure/internal/autonomy"
	"github.com/sushant-kadadi/tenure/internal/diagnose"
	"github.com/sushant-kadadi/tenure/internal/events"
	"github.com/sushant-kadadi/tenure/internal/exemplar"
	"github.com/sushant-kadadi/tenure/internal/gates"
	"github.com/sushant-kadadi/tenure/internal/llm"
	"github.com/sushant-kadadi/tenure/internal/metrics"
	"github.com/sushant-kadadi/tenure/internal/miner"
	"github.com/sushant-kadadi/tenure/internal/pipeline"
	"github.com/sushant-kadadi/tenure/internal/risk"
	"github.com/sushant-kadadi/tenure/internal/sandbox"
)

var version = "0.1.0-dev"

const usage = `tenure - agents earn autonomy through rules, gates and production signals

Usage:
  tenure run      --ticket FILE | --title T [--body B]   run a ticket through the factory line
  tenure approve  CHANGE_ID                             human approval: merge an agent change
  tenure record   KIND CHANGE_ID                        record a signal: started|merged|deployed|failed|restored|rework
  tenure report   [--json]                              DORA + trust metrics, agent vs human
  tenure ladder   [--write]                             evaluate promotions/demotions per scope
  tenure mine     --github OWNER/REPO                   mine review history into exemplars
  tenure risk     [--base main]                         score the current diff
  tenure serve    [--addr :8080]                        HTTP API (for Kubernetes / on-prem installs)
  tenure demo     [--dir DIR]                           the whole factory end to end, offline (no API key)
  tenure distill  [--bep FILE] [LOG]                    shrink build/test output to what an agent needs to fix it
  tenure version

Common flags (all commands): --repo DIR --events FILE --policy FILE --exemplars DIR
Environment: FACTORY_PROVIDER (anthropic|openai), FACTORY_MODEL, ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL,
  OPENAI_BASE_URL, OPENAI_API_KEY, FACTORY_TEMPERATURE, FACTORY_SEED, FACTORY_MAX_OUTPUT_TOKENS, GITHUB_TOKEN
`

type common struct {
	repo, eventsPath, policyPath, exemplarDir string
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.repo, "repo", ".", "git repository to operate on")
	fs.StringVar(&c.eventsPath, "events", "", "event log (default <repo>/.tenure/events.jsonl)")
	fs.StringVar(&c.policyPath, "policy", "", "autonomy policy (default <repo>/policy/autonomy.json)")
	fs.StringVar(&c.exemplarDir, "exemplars", "", "exemplar dir (default <repo>/exemplars)")
}

func (c *common) resolve() {
	abs, err := filepath.Abs(c.repo)
	if err == nil {
		c.repo = abs
	}
	if c.eventsPath == "" {
		c.eventsPath = filepath.Join(c.repo, ".tenure", "events.jsonl")
	}
	if c.policyPath == "" {
		c.policyPath = filepath.Join(c.repo, "policy", "autonomy.json")
	}
	if c.exemplarDir == "" {
		c.exemplarDir = filepath.Join(c.repo, "exemplars")
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var err error
	switch os.Args[1] {
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "approve":
		err = cmdApprove(ctx, os.Args[2:])
	case "record":
		err = cmdRecord(os.Args[2:])
	case "report":
		err = cmdReport(os.Args[2:])
	case "ladder":
		err = cmdLadder(os.Args[2:])
	case "mine":
		err = cmdMine(ctx, os.Args[2:])
	case "risk":
		err = cmdRisk(ctx, os.Args[2:])
	case "serve":
		err = cmdServe(ctx, os.Args[2:])
	case "demo":
		err = cmdDemo(ctx, os.Args[2:])
	case "distill":
		err = cmdDistill(os.Args[2:])
	case "version", "--version":
		fmt.Println("tenure", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// parseArgs lets flags appear before or after positional arguments
// (`tenure record deployed c1 --actor human`).
func parseArgs(fs *flag.FlagSet, args []string) {
	var pos []string
	for {
		fs.Parse(args)
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	fs.Parse(pos)
}

// ---------------------------------------------------------------- run

type lineFlags struct {
	common
	base, testCmd, dockerImage, dockerNetwork, deployCmd    string
	onboardingCmd                                           string
	bazelRdeps, cryptoBlock, graphBlock, rawFeedback, apply bool
	iterations                                              int
}

func (lf *lineFlags) register(fs *flag.FlagSet) {
	lf.common.register(fs)
	fs.StringVar(&lf.base, "base", "HEAD", "base ref to branch from")
	fs.StringVar(&lf.testCmd, "test", "bazel test //...", "build+test command run after every coding iteration")
	fs.StringVar(&lf.dockerImage, "docker-image", "", "run build/test/gates inside this image (no network) instead of on the host")
	fs.StringVar(&lf.dockerNetwork, "docker-network", "none", "docker network for the sandbox")
	fs.BoolVar(&lf.bazelRdeps, "bazel-rdeps", true, "use `bazel query rdeps` for blast radius")
	fs.BoolVar(&lf.cryptoBlock, "crypto-block", false, "fail (not warn) on new quantum-vulnerable crypto")
	fs.BoolVar(&lf.graphBlock, "graph-block", false, "fail (not just escalate) on Bazel build-graph shortcuts")
	fs.BoolVar(&lf.rawFeedback, "raw-feedback", false, "send the agent the raw tail of failing test output instead of a distilled report (A/B)")
	fs.BoolVar(&lf.apply, "apply", false, "carry out auto_merge / auto_deploy decisions locally")
	fs.StringVar(&lf.deployCmd, "deploy-cmd", "", "command run on auto_deploy (records a deploy on success)")
	fs.IntVar(&lf.iterations, "iterations", 3, "max code/test iterations")
	fs.StringVar(&lf.onboardingCmd, "onboarding-cmd", "", "onboarding gate, run on the host when a change touches docs or build files, "+
		"e.g. 'first-day . --quiet --out .tenure/onboarding' (github.com/sushant-kadadi/first-day)")
}

func (lf *lineFlags) build(progress func(string)) (*pipeline.Pipeline, *events.Log, error) {
	lf.resolve()
	model, err := llm.NewFromEnv()
	if err != nil {
		return nil, nil, err
	}
	exs, err := exemplar.Load(lf.exemplarDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	pol, err := autonomy.LoadPolicy(lf.policyPath)
	if err != nil {
		return nil, nil, err
	}
	log, err := events.Open(lf.eventsPath)
	if err != nil {
		return nil, nil, err
	}
	var runner sandbox.Runner = sandbox.Local{Timeout: 30 * time.Minute}
	if lf.dockerImage != "" {
		runner = sandbox.Docker{Image: lf.dockerImage, Network: lf.dockerNetwork, Timeout: 30 * time.Minute}
	}
	test := strings.Fields(lf.testCmd)
	p := &pipeline.Pipeline{
		Cfg: pipeline.Config{RepoDir: lf.repo, BaseRef: lf.base, TestCmd: test,
			MaxCodeIterations: lf.iterations, UseBazelRdeps: lf.bazelRdeps, RawFeedback: lf.rawFeedback},
		Model:     model,
		Exemplars: exs,
		Runner:    runner,
		Git:       sandbox.Local{Timeout: 10 * time.Minute},
		Gates:     lf.gates(test, runner),
		Policy:    pol,
		RiskCfg:   risk.DefaultConfig(),
		Log:       log,
		Progress:  progress,
	}
	return p, log, nil
}

// gates are the checks every change passes. The onboarding gate runs on the
// host (first-day brings its own Docker sandbox and needs model access), and
// only for changes that touch docs, build definitions or dependency manifests.
func (lf *lineFlags) gates(test []string, runner sandbox.Runner) []gates.Gate {
	gs := []gates.Gate{
		gates.Secrets{},
		gates.Crypto{Block: lf.cryptoBlock},
		gates.BuildGraph{Block: lf.graphBlock},
		gates.Command{GateName: "build-test", Cmd: test, Runner: runner},
	}
	if lf.onboardingCmd != "" {
		gs = append(gs, gates.OnlyIf{
			Inner: gates.Command{GateName: "onboarding", Cmd: []string{"sh", "-c", lf.onboardingCmd},
				Runner: sandbox.Local{Timeout: 45 * time.Minute}},
			Paths: gates.OnboardingPaths,
		})
	}
	return gs
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var lf lineFlags
	lf.register(fs)
	ticketFile := fs.String("ticket", "", "markdown ticket: '# Title' then body; optional 'Scope: x' line")
	title := fs.String("title", "", "ticket title")
	body := fs.String("body", "", "ticket body")
	id := fs.String("id", "", "change id (default timestamp)")
	scope := fs.String("scope", "", "autonomy scope (default derived from the plan)")
	asJSON := fs.Bool("json", false, "print the outcome as JSON")
	parseArgs(fs, args)
	t := pipeline.Ticket{ID: *id, Title: *title, Body: *body, Scope: *scope}
	if *ticketFile != "" {
		b, err := os.ReadFile(*ticketFile)
		if err != nil {
			return err
		}
		ft := parseTicket(string(b))
		if t.Title == "" {
			t.Title = ft.Title
		}
		if t.Body == "" {
			t.Body = ft.Body
		}
		if t.Scope == "" {
			t.Scope = ft.Scope
		}
		if t.ID == "" {
			t.ID = strings.TrimSuffix(filepath.Base(*ticketFile), filepath.Ext(*ticketFile)) + "-" + time.Now().UTC().Format("0102-1504")
		}
	}
	if t.Title == "" {
		return errors.New("need --ticket or --title")
	}
	p, log, err := lf.build(func(s string) { fmt.Fprintln(os.Stderr, "  ·", s) })
	if err != nil {
		return err
	}
	o, err := p.Run(ctx, t)
	if err != nil {
		return err
	}
	if err := writeChangeReport(lf.repo, o); err != nil {
		return err
	}
	if lf.apply && o.Abandoned == "" {
		switch o.Action {
		case autonomy.AutoMerge, autonomy.AutoDeploy:
			if err := merge(ctx, lf.repo, o.Branch, o.ChangeID, true, log, o.Ticket.Scope); err != nil {
				return err
			}
			fmt.Fprintln(os.Stderr, "  · merged without a human (earned autonomy)")
			if o.Action == autonomy.AutoDeploy && lf.deployCmd != "" {
				r := sandbox.Local{Timeout: 30 * time.Minute}.Run(ctx, lf.repo, []string{"sh", "-c", lf.deployCmd})
				if r.OK() {
					log.Append(events.Event{Kind: events.Deployed, ChangeID: o.ChangeID, Actor: events.Agent, Scope: o.Ticket.Scope})
					fmt.Fprintln(os.Stderr, "  · deployed")
				} else {
					fmt.Fprintln(os.Stderr, "  · deploy failed:", r.Combined(500))
				}
			}
		}
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(o)
	}
	printOutcome(o)
	return nil
}

func parseTicket(s string) pipeline.Ticket {
	var t pipeline.Ticket
	var body []string
	for _, l := range strings.Split(s, "\n") {
		switch {
		case t.Title == "" && strings.HasPrefix(l, "# "):
			t.Title = strings.TrimSpace(strings.TrimPrefix(l, "# "))
		case strings.HasPrefix(strings.ToLower(l), "scope:"):
			t.Scope = strings.TrimSpace(l[len("scope:"):])
		default:
			body = append(body, l)
		}
	}
	t.Body = strings.TrimSpace(strings.Join(body, "\n"))
	return t
}

func printOutcome(o *pipeline.Outcome) {
	fmt.Printf("\nchange   %s  (branch %s)\n", o.ChangeID, o.Branch)
	fmt.Printf("scope    %s\n", o.Ticket.Scope)
	if o.Abandoned != "" {
		fmt.Printf("result   ABANDONED: %s\n", o.Abandoned)
	}
	fmt.Printf("plan     %s\n", o.Plan.Summary)
	fmt.Printf("tests    passed=%v after %d iteration(s)\n", o.TestsPassed, o.Iterations)
	fixed := 0
	for _, c := range o.Review.Comments {
		if c.Addressed {
			fixed++
		}
	}
	fmt.Printf("review   %s, %d comments, %d addressed\n", o.Review.Verdict, len(o.Review.Comments), fixed)
	for _, g := range o.Gates {
		fmt.Printf("gate     %-12s pass=%v findings=%d\n", g.Gate, g.Pass, len(g.Findings))
	}
	fmt.Printf("risk     %s (%d)\n", o.Risk.Level, o.Risk.Score)
	for _, f := range o.Risk.Factors {
		fmt.Printf("           +%d %s: %s\n", f.Points, f.Name, f.Detail)
	}
	fmt.Printf("autonomy %s\n", o.Level)
	fmt.Printf("action   %s\n", o.Action)
	fmt.Printf("cost     %d in / %d out tokens, ~$%.2f, %s\n", o.TokensIn, o.TokensOut, o.CostUSD, o.Duration.Round(time.Second))
	if o.Action == autonomy.NeedsApproval {
		fmt.Printf("\nnext     review %s/.tenure/changes/%s.md, then: tenure approve %s\n", "<repo>", o.ChangeID, o.ChangeID)
	}
}

func writeChangeReport(repo string, o *pipeline.Outcome) error {
	dir := filepath.Join(repo, ".tenure", "changes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n_Agent change `%s` on branch `%s`_\n\n", o.Ticket.Title, o.ChangeID, o.Branch)
	fmt.Fprintf(&b, "**Decision:** `%s` (autonomy %s, risk **%s** %d)\n\n", o.Action, o.Level, o.Risk.Level, o.Risk.Score)
	if o.Abandoned != "" {
		fmt.Fprintf(&b, "> Abandoned: %s\n\n", o.Abandoned)
	}
	fmt.Fprintf(&b, "## Plan\n%s\n\n", o.Plan.Summary)
	if len(o.Plan.Risks) > 0 {
		b.WriteString("Reviewer attention:\n")
		for _, r := range o.Plan.Risks {
			fmt.Fprintf(&b, "- %s\n", r)
		}
		b.WriteString("\n")
	}
	b.WriteString("## Risk factors\n")
	for _, f := range o.Risk.Factors {
		fmt.Fprintf(&b, "- +%d **%s**: %s\n", f.Points, f.Name, f.Detail)
	}
	b.WriteString("\n## Gates\n| gate | pass | findings |\n|---|---|---|\n")
	for _, g := range o.Gates {
		fmt.Fprintf(&b, "| %s | %v | %d |\n", g.Gate, g.Pass, len(g.Findings))
		for _, f := range g.Findings {
			fmt.Fprintf(&b, "| | | %s `%s:%d` %s |\n", f.Severity, f.Path, f.Line, f.Message)
		}
	}
	b.WriteString("\n## Agent review\n")
	for _, c := range o.Review.Comments {
		mark := " "
		if c.Addressed {
			mark = "x"
		}
		fmt.Fprintf(&b, "- [%s] **%s** `%s` %s", mark, c.Severity, c.Path, c.Body)
		if c.Exemplar != "" {
			fmt.Fprintf(&b, " _(exemplar: %s)_", c.Exemplar)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "\n## Cost\n%d input / %d output tokens, ~$%.2f, %d code iteration(s), %s\n",
		o.TokensIn, o.TokensOut, o.CostUSD, o.Iterations, o.Duration.Round(time.Second))
	if o.Diff != "" {
		fmt.Fprintf(&b, "\n<details><summary>Diff</summary>\n\n```diff\n%s\n```\n</details>\n", o.Diff)
	}
	return os.WriteFile(filepath.Join(dir, o.ChangeID+".md"), []byte(b.String()), 0o644)
}

// ---------------------------------------------------------------- approve / record

func merge(ctx context.Context, repo, branch, id string, auto bool, log *events.Log, scope string) error {
	r := sandbox.Local{Timeout: 5 * time.Minute}.Run(ctx, repo, []string{"git", "-c", "user.name=tenure", "-c", "user.email=tenure@local",
		"merge", "--no-ff", "-m", "Merge " + branch, branch})
	if !r.OK() {
		return fmt.Errorf("merge %s: %s", branch, r.Combined(800))
	}
	actor := events.Agent
	return log.Append(events.Event{Kind: events.Merged, ChangeID: id, Actor: actor, Scope: scope,
		Data: map[string]any{"auto": auto}})
}

func scopeOf(evs []events.Event, id string) string {
	for _, e := range evs {
		if e.ChangeID == id && e.Scope != "" {
			return e.Scope
		}
	}
	return ""
}

func cmdApprove(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("approve", flag.ExitOnError)
	var c common
	c.register(fs)
	parseArgs(fs, args)
	if fs.NArg() != 1 {
		return errors.New("usage: tenure approve CHANGE_ID")
	}
	c.resolve()
	id := fs.Arg(0)
	log, err := events.Open(c.eventsPath)
	if err != nil {
		return err
	}
	evs, _ := events.Load(c.eventsPath)
	if err := merge(ctx, c.repo, "tenure/"+id, id, false, log, scopeOf(evs, id)); err != nil {
		return err
	}
	fmt.Println("merged", id, "with human approval")
	return nil
}

func cmdRecord(args []string) error {
	fs := flag.NewFlagSet("record", flag.ExitOnError)
	var c common
	c.register(fs)
	actor := fs.String("actor", "", "agent|human (default: agent if the change is known, else human)")
	scope := fs.String("scope", "", "scope (defaults to the change's scope)")
	at := fs.String("at", "", "RFC3339 time (default now) - useful for backfilling human baselines")
	parseArgs(fs, args)
	if fs.NArg() != 2 {
		return errors.New("usage: tenure record started|merged|deployed|failed|restored|rework CHANGE_ID")
	}
	c.resolve()
	kinds := map[string]string{"started": events.ChangeStarted, "merged": events.Merged, "deployed": events.Deployed,
		"failed": events.ChangeFailed, "restored": events.Restored, "rework": events.Reworked}
	kind, ok := kinds[fs.Arg(0)]
	if !ok {
		return fmt.Errorf("unknown kind %q", fs.Arg(0))
	}
	id := fs.Arg(1)
	evs, _ := events.Load(c.eventsPath)
	if *scope == "" {
		*scope = scopeOf(evs, id)
	}
	if *actor == "" {
		*actor = events.Human
		for _, e := range evs {
			if e.ChangeID == id && e.Actor == events.Agent {
				*actor = events.Agent
				break
			}
		}
	}
	e := events.Event{Kind: kind, ChangeID: id, Actor: *actor, Scope: *scope}
	if *at != "" {
		t, err := time.Parse(time.RFC3339, *at)
		if err != nil {
			return err
		}
		e.Time = t
	}
	log, err := events.Open(c.eventsPath)
	if err != nil {
		return err
	}
	if err := log.Append(e); err != nil {
		return err
	}
	fmt.Printf("recorded %s for %s (%s)\n", kind, id, *actor)
	return nil
}

// ---------------------------------------------------------------- report / ladder

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	var c common
	c.register(fs)
	asJSON := fs.Bool("json", false, "JSON output")
	parseArgs(fs, args)
	c.resolve()
	evs, err := events.Load(c.eventsPath)
	if err != nil {
		return err
	}
	rs := metrics.Compute(evs)
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(rs)
	}
	if len(rs) == 0 {
		fmt.Println("no events yet - run `tenure run` or `tenure record`")
		return nil
	}
	fmt.Print(metrics.Table(rs))
	return nil
}

func cmdLadder(args []string) error {
	fs := flag.NewFlagSet("ladder", flag.ExitOnError)
	var c common
	c.register(fs)
	write := fs.Bool("write", false, "apply promotions/demotions to the policy file")
	parseArgs(fs, args)
	c.resolve()
	evs, err := events.Load(c.eventsPath)
	if err != nil {
		return err
	}
	pol, err := autonomy.LoadPolicy(c.policyPath)
	if err != nil {
		return err
	}
	log, _ := events.Open(c.eventsPath)
	changed := false
	for _, s := range autonomy.Scopes(pol, evs) {
		v := autonomy.Evaluate(pol, s, evs)
		arrow := "="
		if v.To > v.From {
			arrow = "↑"
		} else if v.To < v.From {
			arrow = "↓"
		}
		fmt.Printf("%-24s %s %s -> %s  %s\n", s, arrow, v.From, v.To, v.Reason)
		if *write && v.To != v.From {
			pol.Levels[s] = v.To
			changed = true
			log.Append(events.Event{Kind: events.AutonomyChanged, Scope: s,
				Data: map[string]any{"from": int(v.From), "to": int(v.To), "reason": v.Reason}})
		}
	}
	if changed {
		if err := os.MkdirAll(filepath.Dir(c.policyPath), 0o755); err != nil {
			return err
		}
		return pol.Save(c.policyPath)
	}
	return nil
}

// ---------------------------------------------------------------- mine / risk

func cmdMine(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("mine", flag.ExitOnError)
	repo := fs.String("github", "", "OWNER/REPO to mine")
	maxPRs := fs.Int("max-prs", 200, "merged PRs to scan")
	maxRules := fs.Int("max-rules", 25, "exemplars to keep")
	out := fs.String("out", "exemplars", "output dir")
	dump := fs.String("dump", "", "also write raw filtered comments as JSON here")
	parseArgs(fs, args)
	if *repo == "" {
		return errors.New("--github OWNER/REPO is required")
	}
	model, err := llm.NewFromEnv()
	if err != nil {
		return err
	}
	say := func(s string) { fmt.Fprintln(os.Stderr, "  ·", s) }
	gh := miner.NewGitHubFromEnv()
	cs, err := gh.FetchReviewComments(ctx, *repo, *maxPRs, say)
	if err != nil && len(cs) == 0 {
		return err
	}
	cs = miner.Filter(cs)
	say(fmt.Sprintf("%d substantive review comments", len(cs)))
	if *dump != "" {
		b, _ := json.MarshalIndent(cs, "", " ")
		os.WriteFile(*dump, b, 0o644)
	}
	exs, err := miner.Cluster(ctx, llm.NewMeter(model), *repo, cs, 150, *maxRules, say)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	for _, ex := range exs {
		p := filepath.Join(*out, ex.ID+".yaml")
		if err := os.WriteFile(p, []byte(exemplar.Format(ex)), 0o644); err != nil {
			return err
		}
		fmt.Printf("%4d  %s  %s\n", ex.Support, ex.ID, ex.Title)
	}
	fmt.Printf("\nwrote %d exemplars to %s - review them before committing; they become rules agents must follow\n", len(exs), *out)
	return nil
}

func cmdRisk(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("risk", flag.ExitOnError)
	var c common
	c.register(fs)
	base := fs.String("base", "HEAD", "compare working tree against this ref")
	rdeps := fs.Bool("bazel-rdeps", true, "use bazel query for blast radius")
	parseArgs(fs, args)
	c.resolve()
	run := sandbox.Local{Timeout: 10 * time.Minute}
	files, add, del, err := risk.DiffStat(ctx, run, c.repo, *base)
	if err != nil {
		return err
	}
	in := risk.Input{Files: files, Additions: add, Deletions: del}
	for _, f := range files {
		if risk.IsTest(f) {
			in.TestsChanged = true
		}
	}
	if *rdeps {
		if n, err := risk.BazelRdeps(ctx, run, c.repo, files); err == nil {
			in.Rdeps, in.RdepsKnown = n, true
		}
	}
	r := risk.Score(risk.DefaultConfig(), in)
	fmt.Printf("risk %s (%d) over %d files, +%d/-%d\n", r.Level, r.Score, len(files), add, del)
	for _, f := range r.Factors {
		fmt.Printf("  +%d %s: %s\n", f.Points, f.Name, f.Detail)
	}
	return nil
}

// ---------------------------------------------------------------- serve

func cmdServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var lf lineFlags
	lf.register(fs)
	addr := fs.String("addr", ":8080", "listen address")
	parseArgs(fs, args)
	var mu sync.Mutex // one change at a time per replica; scale with replicas + repos
	outcomes := map[string]*pipeline.Outcome{}
	p, log, err := lf.build(func(s string) { fmt.Fprintln(os.Stderr, s) })
	if err != nil {
		return err
	}
	_ = log
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /report", func(w http.ResponseWriter, _ *http.Request) {
		evs, err := events.Load(lf.eventsPath)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		json.NewEncoder(w).Encode(metrics.Compute(evs))
	})
	mux.HandleFunc("POST /tickets", func(w http.ResponseWriter, r *http.Request) {
		var t pipeline.Ticket
		if err := json.NewDecoder(r.Body).Decode(&t); err != nil || t.Title == "" {
			http.Error(w, "need JSON {id,title,body,scope}", 400)
			return
		}
		if t.ID == "" {
			t.ID = time.Now().UTC().Format("20060102-150405.000")
		}
		go func() {
			mu.Lock()
			defer mu.Unlock()
			o, err := p.Run(context.Background(), t)
			if err != nil {
				fmt.Fprintln(os.Stderr, "run", t.ID, "error:", err)
				return
			}
			writeChangeReport(lf.repo, o)
			outcomes[t.ID] = o
		}()
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]string{"change_id": t.ID})
	})
	mux.HandleFunc("GET /changes/{id}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		o, ok := outcomes[r.PathValue("id")]
		mu.Unlock()
		if !ok {
			http.Error(w, "unknown or still running", 404)
			return
		}
		json.NewEncoder(w).Encode(o)
	})
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); srv.Shutdown(context.Background()) }()
	fmt.Fprintln(os.Stderr, "tenure serving on", *addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// cmdDistill prints the report an agent would get for a failing build or test
// log, and how much smaller it is, to stderr.
func cmdDistill(args []string) error {
	fs := flag.NewFlagSet("distill", flag.ExitOnError)
	bepPath := fs.String("bep", "", "Bazel --build_event_json_file output to read failed targets from")
	_ = fs.Parse(args)
	var raw []byte
	var err error
	if fs.NArg() > 0 {
		raw, err = os.ReadFile(fs.Arg(0))
	} else {
		raw, err = io.ReadAll(os.Stdin)
	}
	if err != nil {
		return err
	}
	var bep []byte
	if *bepPath != "" {
		if bep, err = os.ReadFile(*bepPath); err != nil {
			return err
		}
	}
	out := diagnose.Distill(string(raw), bep)
	fmt.Print(out)
	if len(raw) > 0 {
		fmt.Fprintf(os.Stderr, "\n%d bytes -> %d bytes (%.1f%% smaller)\n", len(raw), len(out),
			100*(1-float64(len(out))/float64(len(raw))))
	}
	return nil
}
