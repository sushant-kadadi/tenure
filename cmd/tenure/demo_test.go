package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sushant-kadadi/tenure/internal/autonomy"
	"github.com/sushant-kadadi/tenure/internal/events"
)

// The demo is the project's front door; it must keep telling the same story.
func TestDemoTellsTheWholeStory(t *testing.T) {
	for _, tool := range []string{"go", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH (e.g. inside the Bazel sandbox)", tool)
		}
	}
	goTestEnv(t)
	dir := filepath.Join(t.TempDir(), "demo")
	stdout := os.Stdout
	devnull, _ := os.Open(os.DevNull)
	os.Stdout = devnull
	err := cmdDemo(context.Background(), []string{"--dir", dir})
	os.Stdout = stdout
	if err != nil {
		t.Fatal(err)
	}

	evs, err := events.Load(filepath.Join(dir, ".tenure", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	actions := map[string]string{}
	var ladder []float64
	for _, e := range evs {
		switch e.Kind {
		case events.Decision:
			actions[e.ChangeID] = e.Str("action")
		case events.AutonomyChanged:
			ladder = append(ladder, e.Float("to"))
		}
	}
	want := map[string]autonomy.Action{
		"NOTIFY-1": autonomy.NeedsApproval, // L1: a human approves
		"NOTIFY-2": autonomy.AutoMerge,     // earned L2, low risk
		"NOTIFY-3": autonomy.NeedsApproval, // L2, but PQC warnings raise the risk
		"NOTIFY-4": autonomy.NeedsApproval, // L2, but hiding a test in Bazel is high risk
	}
	for id, a := range want {
		if actions[id] != string(a) {
			t.Errorf("%s: action %q, want %q", id, actions[id], a)
		}
	}
	if len(ladder) != 2 || ladder[0] != 2 || ladder[1] != 1 {
		t.Errorf("ladder moves = %v, want promote to L2 then demote to L1", ladder)
	}
	reports, _ := filepath.Glob(filepath.Join(dir, ".tenure", "changes", "*.md"))
	if len(reports) != 4 {
		t.Errorf("want 4 change reports, got %d", len(reports))
	}
}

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
