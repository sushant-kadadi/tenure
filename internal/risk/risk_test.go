package risk

import (
	"context"
	"testing"

	"github.com/sushant-kadadi/tenure/internal/sandbox"
)

func TestScore(t *testing.T) {
	cfg := DefaultConfig()
	low := Score(cfg, Input{Files: []string{"targets/go/ratelimit/ratelimit.go", "targets/go/ratelimit/ratelimit_test.go"},
		Additions: 30, Deletions: 5, Rdeps: 2, RdepsKnown: true, TestsChanged: true})
	if low.Level != "low" {
		t.Fatalf("want low, got %+v", low)
	}
	high := Score(cfg, Input{Files: []string{"services/auth/token.go", ".github/workflows/ci.yml"},
		Additions: 300, RdepsKnown: true, Rdeps: 80})
	if high.Level != "high" {
		t.Fatalf("want high, got %+v", high)
	}
	med := Score(cfg, Input{Files: []string{"a.go"}, Additions: 10, RdepsKnown: false})
	if med.Level != "medium" { // unknown radius 10 + no tests 15
		t.Fatalf("want medium, got %+v", med)
	}
}

type fakeRunner struct{ out string }

func (f fakeRunner) Run(context.Context, string, []string) sandbox.Result {
	return sandbox.Result{Stdout: f.out}
}

func TestBazelRdeps(t *testing.T) {
	out := "//targets/go/ratelimit:ratelimit.go\n//targets/go/ratelimit:ratelimit\n//targets/go/ratelimit:ratelimit_test\n//cmd/tenure:tenure\n"
	n, err := BazelRdeps(context.Background(), fakeRunner{out}, ".", []string{"targets/go/ratelimit/ratelimit.go", "README.md"})
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestBuildGraphFindingsForceHighRisk(t *testing.T) {
	cfg := DefaultConfig()
	small := Input{Files: []string{"targets/go/ratelimit/BUILD.bazel"}, Additions: 1, RdepsKnown: true}
	if r := Score(cfg, small); r.Level != "low" {
		t.Fatalf("baseline should be low, got %+v", r)
	}
	small.BuildGraphFindings = 1
	r := Score(cfg, small)
	if r.Level != "high" {
		t.Fatalf("one build-graph shortcut must make the change high risk, got %+v", r)
	}
	if r.Factors[len(r.Factors)-1].Name != "build-graph" {
		t.Fatalf("missing build-graph factor: %+v", r.Factors)
	}
}
