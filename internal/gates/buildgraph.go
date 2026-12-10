package gates

import (
	"context"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// BuildGraph catches the shortcuts an agent takes when a Bazel build or test
// won't pass: widening visibility, hiding tests, escaping the sandbox and
// pulling in unpinned dependencies. Each edit is valid Bazel and easy to miss
// in a long diff, which is why it gets its own gate.
//
// It reads only the diff, so it works without Bazel installed. Findings are
// warnings by default, and the pipeline treats any of them as high risk, so a
// person always sees the change. Block=true fails the change instead.
type BuildGraph struct{ Block bool }

// BuildGraphGate is the gate's name in results and events.
const BuildGraphGate = "bazel-graph"

// Name implements Gate.
func (BuildGraph) Name() string { return BuildGraphGate }

type graphRule struct {
	kind string // which shortcut this is
	re   *regexp.Regexp
	msg  string
}

// Rules for BUILD files and .bzl macros.
var buildRules = []graphRule{
	{"visibility", regexp.MustCompile(`"//visibility:public"`),
		"visibility widened to //visibility:public; check this isn't working around a 'target not visible' error"},
	{"hidden-test", regexp.MustCompile(`tags\s*=\s*\[[^\]]*"manual"`),
		`tag "manual" removes the target from //... so CI stops building or running it`},
	{"hidden-test", regexp.MustCompile(`^\s*flaky\s*=\s*(True|1)\b`),
		"test marked flaky, so Bazel retries it until it passes"},
	{"hidden-test", regexp.MustCompile(`@platforms//:incompatible`),
		"target_compatible_with @platforms//:incompatible skips the target on every platform"},
	{"hidden-test", regexp.MustCompile(`^\s*size\s*=\s*"(large|enormous)"`),
		"test size raised, which also raises its timeout"},
	{"hidden-test", regexp.MustCompile(`^\s*timeout\s*=\s*"(long|eternal)"`),
		"test timeout raised"},
	{"hermeticity", regexp.MustCompile(`tags\s*=\s*\[[^\]]*"(local|no-sandbox|no-remote|no-remote-exec|no-cache|requires-network)"`),
		"tag opts the action out of the sandbox, remote execution or cache, so results stop being reproducible"},
	{"hermeticity", regexp.MustCompile(`^\s*local\s*=\s*(True|1)\b`),
		"local = True runs the action outside the sandbox"},
	{"hermeticity", regexp.MustCompile(`\b(curl|wget|pip3? install|npm (install|ci)|go (get|install)|apt(-get)? install)\b`),
		"build action fetches from the network; use a pinned repository rule instead"},
	{"testonly", regexp.MustCompile(`^\s*testonly\s*=\s*(False|0)\b`),
		"testonly turned off, so test code can reach production targets"},
}

// Rules for .bazelrc.
var bazelrcRules = []graphRule{
	{"hermeticity", regexp.MustCompile(`--(spawn_strategy|strategy(=\w+)?)=(\S*,)?(local|standalone)\b`),
		"actions run locally without the sandbox"},
	{"hermeticity", regexp.MustCompile(`--sandbox_default_allow_network\b`),
		"sandboxed actions are allowed network access"},
	{"hidden-test", regexp.MustCompile(`--flaky_test_attempts=`),
		"failing tests are retried, which hides new flakes"},
	{"hidden-test", regexp.MustCompile(`--test_tag_filters=\S*-`),
		"tests are excluded from runs by tag"},
	{"hidden-test", regexp.MustCompile(`--test_filter=`),
		"only some test cases run"},
}

// Rules for MODULE.bazel and WORKSPACE files.
var moduleRules = []graphRule{
	{"unpinned-dep", regexp.MustCompile(`^\s*branch\s*=`),
		"git dependency pinned to a branch, not a commit"},
	{"new-dep", regexp.MustCompile(`^\s*bazel_dep\(`),
		"new external dependency; check it is wanted and vetted"},
}

var (
	fetchRule = regexp.MustCompile(`^\s*(http_archive|http_file|http_jar)\(`)
	pinned    = regexp.MustCompile(`^\s*(sha256|integrity)\s*=`)
	testRule  = regexp.MustCompile(`^\s*(\w+_test|test_suite)\(`)
)

type fileKind int

const (
	notBuild fileKind = iota
	buildFile
	bazelrcFile
	moduleFile
)

func classify(path string) fileKind {
	b := filepath.Base(path)
	switch {
	case b == "BUILD" || b == "BUILD.bazel" || strings.HasSuffix(b, ".bzl"):
		return buildFile
	case b == ".bazelrc" || strings.HasSuffix(b, ".bazelrc"):
		return bazelrcFile
	case b == "MODULE.bazel" || strings.HasPrefix(b, "WORKSPACE"):
		return moduleFile
	}
	return notBuild
}

// Run implements Gate.
func (g BuildGraph) Run(_ context.Context, _ string, ch Change) Result {
	res := Result{Gate: BuildGraphGate, Pass: true}
	sev := "warn"
	if g.Block {
		sev = "block"
	}
	flag := func(path string, line int, kind, msg string) {
		res.Findings = append(res.Findings, Finding{Gate: BuildGraphGate, Path: path, Line: line,
			Severity: sev, Message: kind + ": " + msg})
		if g.Block {
			res.Pass = false
		}
	}

	for _, f := range touched(ch) {
		k := classify(f)
		if k == notBuild {
			continue
		}
		var rules []graphRule
		switch k {
		case buildFile:
			rules = buildRules
		case bazelrcFile:
			rules = bazelrcRules
		case moduleFile:
			rules = moduleRules
		}
		added := ch.Added[f]
		for _, l := range added {
			if isComment(l.Text) {
				continue
			}
			for _, r := range rules {
				if r.re.MatchString(l.Text) {
					flag(f, l.N, r.kind, r.msg)
					break // one finding per line
				}
			}
		}
		if k == moduleFile {
			checkFetchPinned(f, added, flag)
		}
		if k == buildFile {
			for _, l := range ch.Removed[f] {
				if m := testRule.FindStringSubmatch(l.Text); m != nil && !isComment(l.Text) {
					flag(f, l.N, "deleted-test", m[1]+" target removed; check the test isn't being deleted to make the build pass")
				}
			}
		}
	}
	return res
}

// checkFetchPinned flags added http_archive-style rules with no sha256 or
// integrity before the next rule starts.
func checkFetchPinned(path string, added []Line, flag func(string, int, string, string)) {
	for i, l := range added {
		if !fetchRule.MatchString(l.Text) || isComment(l.Text) {
			continue
		}
		ok := false
		for _, next := range added[i+1:] {
			if pinned.MatchString(next.Text) {
				ok = true
				break
			}
			if fetchRule.MatchString(next.Text) || strings.HasPrefix(strings.TrimSpace(next.Text), ")") {
				break
			}
		}
		if !ok {
			flag(path, l.N, "unpinned-dep", "download has no sha256 or integrity, so its contents can change under you")
		}
	}
}

// touched lists changed files plus deleted ones, which only appear in Removed.
func touched(ch Change) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range ch.Files {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	var gone []string
	for f := range ch.Removed {
		if !seen[f] {
			gone = append(gone, f)
		}
	}
	sort.Strings(gone)
	return append(out, gone...)
}

func isComment(s string) bool { return strings.HasPrefix(strings.TrimSpace(s), "#") }

// CountGate counts findings from the named gate, warnings and blocks alike.
func CountGate(rs []Result, gate string) int {
	n := 0
	for _, r := range rs {
		if r.Gate == gate {
			n += len(r.Findings)
		}
	}
	return n
}
