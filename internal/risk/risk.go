// Package risk scores a change so the autonomy ladder can decide whether a
// human needs to look. Bazel supplies the most important signal: the exact
// reverse-dependency blast radius of the files touched.
package risk

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sushant-kadadi/tenure/internal/exemplar"
	"github.com/sushant-kadadi/tenure/internal/sandbox"
)

// Input describes a change.
type Input struct {
	Files        []string
	Additions    int
	Deletions    int
	Rdeps        int  // bazel reverse dependencies of touched targets
	RdepsKnown   bool // false when bazel was unavailable
	TestsChanged bool
	GateWarnings int
	// BuildGraphFindings counts build-graph shortcuts (widened visibility,
	// hidden tests, sandbox escapes, unpinned deps). Any of them makes the
	// change high risk, so a person always reviews it.
	BuildGraphFindings int
}

// Config tunes the scorer.
type Config struct {
	SensitivePaths []string // globs that always deserve a human
	MediumAt       int
	HighAt         int
}

// DefaultConfig flags auth, crypto, CI, build-system and deploy changes.
func DefaultConfig() Config {
	return Config{
		SensitivePaths: []string{
			"**/auth/**", "**/crypto/**", "**/security/**", "**/payments/**", "**/migrations/**",
			".github/**", "MODULE.bazel", "WORKSPACE*", "**/*.bzl", ".bazelrc",
			"deploy/**", "policy/**", "exemplars/**",
		},
		MediumAt: 25,
		HighAt:   50,
	}
}

// Factor is one contribution to the score.
type Factor struct {
	Name   string `json:"name"`
	Points int    `json:"points"`
	Detail string `json:"detail"`
}

// Result is the scored risk.
type Result struct {
	Score   int      `json:"score"`
	Level   string   `json:"level"` // low | medium | high
	Factors []Factor `json:"factors"`
}

// Score computes risk from in.
func Score(cfg Config, in Input) Result {
	var r Result
	add := func(name string, pts int, detail string) {
		if pts > 0 {
			r.Factors = append(r.Factors, Factor{name, pts, detail})
			r.Score += pts
		}
	}
	lines := in.Additions + in.Deletions
	switch {
	case lines > 400:
		add("size", 25, fmt.Sprintf("%d lines changed", lines))
	case lines > 150:
		add("size", 15, fmt.Sprintf("%d lines changed", lines))
	case lines > 50:
		add("size", 5, fmt.Sprintf("%d lines changed", lines))
	}
	switch {
	case len(in.Files) > 15:
		add("breadth", 15, fmt.Sprintf("%d files", len(in.Files)))
	case len(in.Files) > 5:
		add("breadth", 5, fmt.Sprintf("%d files", len(in.Files)))
	}
	var hits []string
	for _, f := range in.Files {
		for _, p := range cfg.SensitivePaths {
			if exemplar.Match(p, f) {
				hits = append(hits, f)
				break
			}
		}
	}
	if len(hits) > 0 {
		pts := 30 * len(hits)
		if pts > 60 {
			pts = 60
		}
		add("sensitive-paths", pts, strings.Join(hits, ", "))
	}
	switch {
	case !in.RdepsKnown:
		add("blast-radius", 10, "unknown (bazel query unavailable)")
	case in.Rdeps > 50:
		add("blast-radius", 25, fmt.Sprintf("%d reverse deps", in.Rdeps))
	case in.Rdeps > 10:
		add("blast-radius", 15, fmt.Sprintf("%d reverse deps", in.Rdeps))
	}
	if !in.TestsChanged && codeChanged(in.Files) {
		add("no-tests", 15, "code changed without test changes")
	}
	if in.GateWarnings > 0 {
		pts := 10 * in.GateWarnings
		if pts > 30 {
			pts = 30
		}
		add("gate-warnings", pts, fmt.Sprintf("%d non-blocking findings", in.GateWarnings))
	}
	if in.BuildGraphFindings > 0 {
		pts := cfg.HighAt
		if pts < 1 {
			pts = 1
		}
		add("build-graph", pts, fmt.Sprintf("%d Bazel build-graph shortcut(s): a human must review", in.BuildGraphFindings))
	}
	switch {
	case r.Score >= cfg.HighAt:
		r.Level = "high"
	case r.Score >= cfg.MediumAt:
		r.Level = "medium"
	default:
		r.Level = "low"
	}
	return r
}

var codeExt = map[string]bool{".go": true, ".rs": true, ".cc": true, ".cpp": true, ".h": true, ".hpp": true, ".c": true, ".py": true, ".ts": true, ".java": true}

func codeChanged(files []string) bool {
	for _, f := range files {
		if codeExt[filepath.Ext(f)] && !IsTest(f) {
			return true
		}
	}
	return false
}

// IsTest reports whether a path looks like a test file.
func IsTest(f string) bool {
	b := filepath.Base(f)
	return strings.HasSuffix(b, "_test.go") || strings.HasSuffix(b, "_test.cc") || strings.HasSuffix(b, "_test.rs") ||
		strings.HasPrefix(b, "test_") || strings.Contains(f, "/tests/") || strings.HasSuffix(b, "_test.py")
}

// BazelRdeps counts targets that transitively depend on the touched files.
func BazelRdeps(ctx context.Context, run sandbox.Runner, dir string, files []string) (int, error) {
	var srcs []string
	for _, f := range files {
		if codeExt[filepath.Ext(f)] || filepath.Base(f) == "BUILD.bazel" {
			srcs = append(srcs, f)
		}
	}
	if len(srcs) == 0 {
		return 0, nil
	}
	q := fmt.Sprintf("rdeps(//..., set(%s))", strings.Join(srcs, " "))
	r := run.Run(ctx, dir, []string{"bazel", "query", q, "--output=label", "--keep_going", "--noshow_progress"})
	// exit 3 = partial success with --keep_going
	if r.Err != nil || (r.ExitCode != 0 && r.ExitCode != 3) {
		return 0, fmt.Errorf("bazel query: %s", r.Combined(500))
	}
	inputs := map[string]bool{}
	for _, s := range srcs {
		inputs[s] = true
	}
	n := 0
	for _, l := range strings.Split(r.Stdout, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "//") {
			continue
		}
		// skip the source-file labels themselves
		pkg, name, _ := strings.Cut(strings.TrimPrefix(l, "//"), ":")
		if inputs[filepath.ToSlash(filepath.Join(pkg, name))] {
			continue
		}
		n++
	}
	return n, nil
}

// DiffStat returns changed files and line counts vs base using git.
func DiffStat(ctx context.Context, run sandbox.Runner, dir, base string) (files []string, add, del int, err error) {
	r := run.Run(ctx, dir, []string{"git", "diff", "--numstat", base})
	if !r.OK() {
		return nil, 0, 0, fmt.Errorf("git diff: %s", r.Combined(500))
	}
	for _, l := range strings.Split(strings.TrimSpace(r.Stdout), "\n") {
		parts := strings.Fields(l)
		if len(parts) < 3 {
			continue
		}
		a, _ := strconv.Atoi(parts[0])
		d, _ := strconv.Atoi(parts[1])
		add += a
		del += d
		files = append(files, parts[2])
	}
	return files, add, del, nil
}
