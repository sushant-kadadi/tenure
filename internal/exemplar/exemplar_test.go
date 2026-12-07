package exemplar

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	in := Exemplar{
		ID: "go-wrap-errors", Title: `Wrap errors with "context"`, Severity: "block",
		Paths: []string{"**/*.go"}, Rule: "Use fmt.Errorf with %w.\nNever discard errors.",
		Rationale: "Callers need context.", Examples: []string{"return fmt.Errorf(\"load: %w\", err)"},
		Support: 42, Source: "kubernetes/kubernetes",
	}
	out, err := Parse(Format(in))
	if err != nil {
		t.Fatal(err)
	}
	if out.ID != in.ID || out.Title != in.Title || out.Rule != in.Rule || out.Support != 42 ||
		len(out.Paths) != 1 || out.Paths[0] != "**/*.go" || out.Examples[0] != in.Examples[0] || out.Source != in.Source {
		t.Fatalf("round trip mismatch:\n%+v\n%+v", in, out)
	}
}

func TestMatch(t *testing.T) {
	cases := []struct {
		p, path string
		want    bool
	}{
		{"**/*.go", "main.go", true},
		{"**/*.go", "a/b/c.go", true},
		{"**/*.go", "a/b/c.rs", false},
		{"targets/cpp/**", "targets/cpp/lru/lru.h", true},
		{"**/BUILD.bazel", "targets/go/ratelimit/BUILD.bazel", true},
		{"*.md", "docs/x.md", false},
	}
	for _, c := range cases {
		if got := Match(c.p, c.path); got != c.want {
			t.Errorf("Match(%q,%q)=%v want %v", c.p, c.path, got, c.want)
		}
	}
}

func TestSeedExemplarsLoad(t *testing.T) {
	dir := filepath.Join("..", "..", "exemplars")
	if _, err := os.Stat(dir); err != nil {
		t.Skip("exemplars dir not available in this sandbox")
	}
	exs, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(exs) == 0 {
		t.Fatal("expected seed exemplars")
	}
	sel := Select(exs, []string{"targets/go/ratelimit/ratelimit.go"})
	if len(sel) == 0 {
		t.Fatal("expected a Go exemplar to match")
	}
}
