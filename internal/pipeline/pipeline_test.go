package pipeline

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sushant-kadadi/tenure/internal/autonomy"
	"github.com/sushant-kadadi/tenure/internal/events"
	"github.com/sushant-kadadi/tenure/internal/exemplar"
	"github.com/sushant-kadadi/tenure/internal/gates"
	"github.com/sushant-kadadi/tenure/internal/llm"
	"github.com/sushant-kadadi/tenure/internal/risk"
	"github.com/sushant-kadadi/tenure/internal/sandbox"
)

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command(args[0], args[1:]...)
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

func j(v any) string { b, _ := json.Marshal(v); return string(b) }

// goTestEnv gives the nested `go test` somewhere to keep its build cache.
// Bazel's test sandbox runs without HOME, and without HOME (or GOCACHE) the
// go command refuses to build, which looks like the agent's code not compiling.
func goTestEnv(t *testing.T) {
	t.Helper()
	if os.Getenv("HOME") == "" {
		// Inside the Bazel sandbox: no HOME, no cache and no network. Keep the
		// nested go command local and offline so a failure means the code failed.
		t.Setenv("HOME", t.TempDir())
		if os.Getenv("GOPATH") == "" {
			t.Setenv("GOPATH", filepath.Join(os.Getenv("HOME"), "go"))
		}
		t.Setenv("GOTOOLCHAIN", "local")
		t.Setenv("GOPROXY", "off")
	}
	if os.Getenv("GOCACHE") == "" && os.Getenv("XDG_CACHE_HOME") == "" {
		t.Setenv("GOCACHE", filepath.Join(os.Getenv("HOME"), ".cache", "go-build"))
	}
}

func TestEndToEndWithScriptedAgents(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH (e.g. inside the Bazel sandbox)")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	goTestEnv(t)
	repo := t.TempDir()
	write := func(p, s string) {
		full := filepath.Join(repo, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(s), 0o644)
	}
	write("go.mod", "module example.com/demo\n\ngo 1.24\n")
	write("svc/mathx/mathx.go", "package mathx\n\n// Add adds.\nfunc Add(a, b int) int { return a + b }\n")
	write("svc/mathx/mathx_test.go", "package mathx\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal()\n\t}\n}\n")
	run(t, repo, "git", "init", "-q", "-b", "main")
	run(t, repo, "git", "add", "-A")
	run(t, repo, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")

	impl := "package mathx\n\n// Add adds.\nfunc Add(a, b int) int { return a + b }\n\n// Clamp limits v to [lo, hi].\nfunc Clamp(v, lo, hi int) int {\n\tif v < lo {\n\t\treturn lo\n\t}\n\tif v > hi {\n\t\treturn hi\n\t}\n\treturn v\n}\n"
	broken := "package mathx\n\nfunc Add(a, b int) int { return a + b }\n\nfunc Clamp(v, lo, hi int) int { return undefinedThing }\n"
	test := "package mathx\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal()\n\t}\n}\n\nfunc TestClamp(t *testing.T) {\n\tfor _, c := range []struct{ v, want int }{{-1, 0}, {5, 5}, {11, 10}} {\n\t\tif got := Clamp(c.v, 0, 10); got != c.want {\n\t\t\tt.Errorf(\"Clamp(%d)=%d\", c.v, got)\n\t\t}\n\t}\n}\n"
	model := &llm.Scripted{Responses: map[string][]string{
		"plan": {j(Plan{Summary: "Add Clamp with table tests", Files: []string{"svc/mathx/mathx.go", "svc/mathx/mathx_test.go"}})},
		"code": {
			// iteration 1 does not compile -> exercises the repair loop
			j(codeReply{Edits: []edit{{"svc/mathx/mathx.go", broken}}}),
			j(codeReply{Edits: []edit{{"svc/mathx/mathx.go", impl}, {"svc/mathx/mathx_test.go", test}}}),
			// fix round after review
			j(codeReply{Edits: []edit{{"svc/mathx/mathx.go", impl}}, Addressed: []string{"r1"}}),
		},
		"review": {j(Review{Verdict: "request_changes", Comments: []ReviewComment{
			{ID: "r1", Path: "svc/mathx/mathx.go", Severity: "warn", Exemplar: "go-table-tests", Body: "document lo>hi behavior"},
			{ID: "r2", Path: "svc/mathx/mathx.go", Severity: "nit", Body: "naming"},
		}})},
	}}
	logPath := filepath.Join(t.TempDir(), "events.jsonl")
	log, _ := events.Open(logPath)
	pol := autonomy.DefaultPolicy()
	pol.Levels["svc/mathx"] = autonomy.L2AutoMerge
	p := &Pipeline{
		Cfg:       Config{RepoDir: repo, BaseRef: "main", TestCmd: []string{"go", "test", "./..."}},
		Model:     model,
		Exemplars: []exemplar.Exemplar{{ID: "go-table-tests", Paths: []string{"**/*.go"}, Rule: "table tests"}},
		Runner:    sandbox.Local{Timeout: 2 * time.Minute, Env: []string{"GOFLAGS=-mod=mod", "GOTOOLCHAIN=local"}},
		Gates:     []gates.Gate{gates.Secrets{}, gates.Crypto{}, gates.BuildGraph{}},
		Policy:    pol,
		RiskCfg:   risk.DefaultConfig(),
		Log:       log,
	}
	o, err := p.Run(context.Background(), Ticket{ID: "T-1", Title: "Add Clamp"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Abandoned != "" || !o.TestsPassed || o.Iterations != 2 {
		t.Fatalf("outcome: abandoned=%q tests=%v iters=%d", o.Abandoned, o.TestsPassed, o.Iterations)
	}
	if o.Ticket.Scope != "svc/mathx" || !o.GatesPassed {
		t.Fatalf("scope/gates: %+v", o)
	}
	// rdeps unknown (+10) only -> low risk -> L2 auto-merge
	if o.Risk.Level != "low" || o.Action != autonomy.AutoMerge {
		t.Fatalf("risk/action: %+v %s", o.Risk, o.Action)
	}
	if !o.Review.Comments[0].Addressed || o.Review.Comments[1].Addressed {
		t.Fatalf("review addressed flags: %+v", o.Review.Comments)
	}
	evs, _ := events.Load(logPath)
	kinds := map[string]int{}
	for _, e := range evs {
		kinds[e.Kind]++
	}
	if kinds[events.ChangeStarted] != 1 || kinds[events.ReviewComment] != 2 || kinds[events.Decision] != 1 || kinds[events.GateResult] != 3 || kinds[events.TestFeedback] != 1 {
		t.Fatalf("events: %v", kinds)
	}
}

func TestSafePath(t *testing.T) {
	for _, bad := range []string{"", "/etc/passwd", "../x", ".git/config", "a/../../x"} {
		if _, err := safePath("/w", bad); err == nil {
			t.Errorf("safePath(%q) should fail", bad)
		}
	}
	if p, err := safePath("/w", "a/b.go"); err != nil || p != "/w/a/b.go" {
		t.Fatalf("%s %v", p, err)
	}
}

func TestWithBazelDiagnostics(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"bazel test //...", "bazel test --build_event_json_file=.tenure-bep.json --test_output=errors //..."},
		{"bazel --bazelrc=ci.rc build //x:y", "bazel --bazelrc=ci.rc build --build_event_json_file=.tenure-bep.json //x:y"},
		{"bazelisk test --test_output=all //...", "bazelisk test --build_event_json_file=.tenure-bep.json --test_output=all //..."},
		{"bazel test --build_event_json_file=x.json //...", "bazel test --test_output=errors --build_event_json_file=x.json //..."},
		{"bazel query //...", "bazel query //..."},
		{"go test ./...", "go test ./..."},
	} {
		if got := strings.Join(withBazelDiagnostics(strings.Fields(c.in)), " "); got != c.want {
			t.Errorf("%s:\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}
