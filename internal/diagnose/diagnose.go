// Package diagnose turns raw build and test output into the short, relevant
// failure report a coding agent needs to fix the problem.
//
// Raw output is mostly noise for an agent: progress lines, passing tests,
// warnings and repeated context. Worse, keeping only its tail (as most agent
// loops do) drops the first error, which is usually the real cause. Distill
// keeps the failing targets (from Bazel's Build Event Protocol when present)
// and the first occurrence of each error with a little context, in the order
// they happened.
package diagnose

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Failure is one failed Bazel target, test or action from the BEP stream.
type Failure struct {
	Label    string `json:"label"`
	Kind     string `json:"kind"`               // test | action | target
	Status   string `json:"status,omitempty"`   // FAILED, TIMEOUT, ...
	Mnemonic string `json:"mnemonic,omitempty"` // GoCompilePkg, CppCompile, ...
}

// Report is the distilled result.
type Report struct {
	Failures []Failure
	Lines    []string // key error lines with context, in output order
	RawBytes int      // size of the raw output
	Fallback bool     // no known error pattern matched; Lines is the raw tail
}

// Limits keep the report small. The defaults fit comfortably in a prompt.
type Limits struct {
	MaxLines int // key lines kept, context included
	MaxBytes int // size of the rendered report
	Context  int // lines kept after each error line
}

// DefaultLimits are used by Distill.
var DefaultLimits = Limits{MaxLines: 80, MaxBytes: 4000, Context: 3}

// Distill renders a report for raw output plus an optional BEP JSON stream
// (from bazel --build_event_json_file). It never returns an empty string for
// non-empty input.
func Distill(raw string, bep []byte) string {
	return Analyze(raw, bep, DefaultLimits).String(DefaultLimits.MaxBytes)
}

// Analyze builds a Report.
func Analyze(raw string, bep []byte, lim Limits) Report {
	r := Report{RawBytes: len(raw), Failures: ParseBEP(bep)}
	r.Lines = keyLines(raw, lim)
	if len(r.Lines) == 0 {
		r.Fallback = true
		r.Lines = tail(raw, lim.MaxLines, lim.MaxBytes/2)
	}
	return r
}

// String renders the report, capped at maxBytes.
func (r Report) String(maxBytes int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Build/test failed. Distilled from %d bytes of output.\n", r.RawBytes)
	if len(r.Failures) > 0 {
		b.WriteString("\nFailed:\n")
		for _, f := range r.Failures {
			fmt.Fprintf(&b, "- %s  %s", f.Label, f.Kind)
			if f.Mnemonic != "" {
				fmt.Fprintf(&b, " %s", f.Mnemonic)
			}
			if f.Status != "" {
				fmt.Fprintf(&b, " %s", f.Status)
			}
			b.WriteByte('\n')
		}
	}
	if r.Fallback {
		b.WriteString("\nNo recognised error lines; last lines of output:\n")
	} else {
		b.WriteString("\nErrors (first occurrence of each, in order):\n")
	}
	for _, l := range r.Lines {
		if b.Len()+len(l)+1 > maxBytes-40 {
			b.WriteString("...(more errors omitted; fix these first)\n")
			break
		}
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String()
}

// errorLine matches lines that state an error. Order doesn't matter.
var errorLine = []*regexp.Regexp{
	// file:line[:col]: message (Go, gcc, clang, javac, many linters)
	regexp.MustCompile(`^\s*[\w./\\-]+\.(go|c|cc|cpp|cxx|h|hh|hpp|rs|py|ts|tsx|js|java|kt|swift|proto|bzl):\d+(:\d+)?:`),
	regexp.MustCompile(`\berror(\[E\d+\])?:`),                              // gcc/clang/rustc "error:", rustc "error[E0308]:"
	regexp.MustCompile(`^\s*--> [\w./\\-]+:\d+:\d+`),                       // rustc location
	regexp.MustCompile(`^ERROR: `),                                         // Bazel
	regexp.MustCompile(`^//\S+\s+(FAILED|TIMEOUT|NO STATUS|INCOMPLETE)\b`), // Bazel test summary
	regexp.MustCompile(`^\s*--- FAIL: `),                                   // go test
	regexp.MustCompile(`^FAIL\s`),                                          // go test package line
	regexp.MustCompile(`^panic: `),                                         // Go panic
	regexp.MustCompile(`^thread '.*'( \(\d+\))? panicked at`),              // Rust panic
	regexp.MustCompile(`^E\s{3}`),                                          // pytest assertion detail
	regexp.MustCompile(`^(FAILED|ERROR) \S+::`),                            // pytest summary
	regexp.MustCompile(`^\w*(Error|Exception): `),                          // Python traceback last line
	regexp.MustCompile(`undefined reference to|ld: |linker command failed`),
	regexp.MustCompile(`^test \S+ \.\.\. FAILED`), // cargo test
}

// noise matches lines that look like errors but aren't useful to an agent.
var noise = []*regexp.Regexp{
	regexp.MustCompile(`^\s*\d+ errors? generated\.?$`),
	regexp.MustCompile(`^error: aborting due to`),
	regexp.MustCompile(`^error: could not compile`),
	regexp.MustCompile(`^ERROR: Build did NOT complete successfully`),
	regexp.MustCompile(`^FAIL\s*$`),
	regexp.MustCompile(`warning:`),
}

// skip matches lines that add length but no information for the agent, even
// as context: include chains, standard-library locations, and template notes
// pointing into system headers. Errors inside system headers are kept, since
// in C++ they carry the actual type mismatch.
var skip = []*regexp.Regexp{
	regexp.MustCompile(`^In file included from `),
	regexp.MustCompile(`^\s+from /`),
	regexp.MustCompile(`(-->|:::) /rustc/`),
	regexp.MustCompile(`^/(usr|opt|Library)/\S+: note: `),
	regexp.MustCompile(`^\s*(\d+ )?\| `), // source excerpts: see skipLine
}

func skipLine(l string, prevKept string) bool {
	for i, re := range skip {
		if i == len(skip)-1 {
			// source excerpt lines ("  408 |   code") are useful after an error
			// in the user's file, noise after one in a system header
			if re.MatchString(l) && strings.HasPrefix(prevKept, "/") {
				return true
			}
			continue
		}
		if re.MatchString(l) {
			return true
		}
	}
	return false
}

func isError(l string) bool {
	for _, n := range noise {
		if n.MatchString(l) {
			return false
		}
	}
	for _, re := range errorLine {
		if re.MatchString(l) {
			return true
		}
	}
	return false
}

// keyLines keeps each error line plus a few lines of context after it, in
// output order. Exact repeats are dropped, a line repeated at the same file
// location (a log call in a loop) is kept once with a count, and a Go panic
// keeps the stack frames in the user's own code.
func keyLines(raw string, lim Limits) []string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	keep := make([]bool, len(lines))
	passing := passingTestLogs(lines)
	lastErr := ""
	for i, l := range lines {
		if passing[i] || !isError(l) || skipLine(l, "") {
			continue
		}
		keep[i] = true
		lastErr = l
		if goPanic.MatchString(l) {
			for _, j := range userFrames(lines, i+1) {
				keep[j] = true
			}
			continue
		}
		for j := i + 1; j <= i+lim.Context && j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if t == "" || isError(lines[j]) || looksLikeProgress(lines[j]) {
				break
			}
			if !skipLine(lines[j], lastErr) {
				keep[j] = true
			}
		}
	}

	// count lines repeated at the same file:line so loops collapse to one
	locCount := map[string]int{}
	for i, l := range lines {
		if keep[i] {
			if loc := location(l); loc != "" {
				locCount[loc]++
			}
		}
	}
	locSeen := map[string]int{}
	seen := map[string]bool{}
	var out []string
	for i, l := range lines {
		if !keep[i] {
			continue
		}
		l = strings.TrimRight(l, " \t")
		if loc := location(l); loc != "" && locCount[loc] > 1 {
			locSeen[loc]++
			if locSeen[loc] < locCount[loc] {
				continue // keep the last, closest to the failure
			}
			l += fmt.Sprintf("   [same location x%d]", locCount[loc])
		}
		if len(l) > 300 {
			l = l[:300] + "..."
		}
		// an error header is a repeat only if what follows it repeats too;
		// in a system header the message alone decides (same template error
		// reported from several library lines)
		key := strings.TrimSpace(l)
		if _, msg, ok := strings.Cut(l, ": error: "); ok && strings.HasPrefix(l, "/") {
			key = "sys\x00" + msg
		} else if i+1 < len(lines) && isError(l) {
			key += "\x00" + strings.TrimSpace(lines[i+1])
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, l)
		if len(out) >= lim.MaxLines {
			break
		}
	}
	return out
}

var (
	goRun     = regexp.MustCompile(`^=== (RUN|CONT|PAUSE|NAME)\s+(\S+)`)
	goFail    = regexp.MustCompile(`^\s*--- FAIL: (\S+)`)
	goTestLog = regexp.MustCompile(`^\s+\S+_test\.go:\d+: `)
	goPanic   = regexp.MustCompile(`^panic: `)
	goFrame   = regexp.MustCompile(`^\t(\S+\.go):\d+`)
	goRuntime = regexp.MustCompile(`/src/(runtime|testing|reflect|internal)/|/go(\d[\d.]*)?/src/|/pkg/mod/`)
	locRe     = regexp.MustCompile(`^\s+([\w./-]+\.\w+:\d+):`)
)

// passingTestLogs marks t.Log lines written by Go tests that passed, in
// go test -v output. Those look like errors (file:line: message) but aren't.
// Without -v, go test prints logs only for failing tests, so nothing is marked.
func passingTestLogs(lines []string) []bool {
	failed := map[string]bool{}
	for _, l := range lines {
		if m := goFail.FindStringSubmatch(l); m != nil {
			failed[m[1]] = true
		}
	}
	out := make([]bool, len(lines))
	current := ""
	for i, l := range lines {
		if m := goRun.FindStringSubmatch(l); m != nil {
			current = m[2]
			continue
		}
		if current != "" && goTestLog.MatchString(l) && !failed[current] {
			out[i] = true
		}
	}
	return out
}

// userFrames returns the indexes of Go stack frames (function line plus
// location line) outside the Go runtime and module cache, after a panic.
func userFrames(lines []string, from int) []int {
	var out []int
	for j := from; j < len(lines) && j < from+60; j++ {
		if m := goFrame.FindStringSubmatch(lines[j]); m != nil && !goRuntime.MatchString(lines[j]) {
			out = append(out, j-1, j)
		}
		if strings.HasPrefix(lines[j], "FAIL") || strings.HasPrefix(lines[j], "exit status") {
			break
		}
	}
	return out
}

// location returns "file:line" for an indented log or assertion line, such as
// Go's "    x_test.go:15: msg"; empty when the line isn't one.
func location(l string) string {
	if m := locRe.FindStringSubmatch(l); m != nil {
		return m[1]
	}
	return ""
}

var progress = regexp.MustCompile(`^(\?\s|INFO|Loading|Analyzing|Target |  bazel-bin|Executed \d+|\[\d+ / \d+\]|=== RUN|--- PASS|PASS$|ok\s)`)

func looksLikeProgress(l string) bool { return progress.MatchString(strings.TrimLeft(l, " ")) }

func tail(raw string, maxLines, maxBytes int) []string {
	raw = strings.TrimRight(raw, "\n")
	if len(raw) > maxBytes {
		raw = raw[len(raw)-maxBytes:]
		if i := strings.IndexByte(raw, '\n'); i >= 0 {
			raw = raw[i+1:]
		}
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines
}

// bepEvent is the subset of a BEP JSON event we read.
type bepEvent struct {
	ID struct {
		TestResult *struct {
			Label string `json:"label"`
		} `json:"testResult"`
		ActionCompleted *struct {
			Label string `json:"label"`
		} `json:"actionCompleted"`
		TargetCompleted *struct {
			Label string `json:"label"`
		} `json:"targetCompleted"`
	} `json:"id"`
	TestResult *struct {
		Status string `json:"status"`
	} `json:"testResult"`
	Action *struct {
		Success  bool   `json:"success"`
		Type     string `json:"type"`
		ExitCode int    `json:"exitCode"`
	} `json:"action"`
	Completed *struct {
		Success bool `json:"success"`
	} `json:"completed"`
	Aborted *struct {
		Reason string `json:"reason"`
	} `json:"aborted"`
}

// ParseBEP extracts failed tests, failed actions and failed targets from a
// newline-delimited BEP JSON stream. Malformed lines are skipped. A target is
// reported once, preferring the most specific kind (test, then action).
func ParseBEP(data []byte) []Failure {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	byLabel := map[string]Failure{}
	rank := map[string]int{"test": 3, "action": 2, "target": 1}
	put := func(f Failure) {
		if f.Label == "" {
			return
		}
		if old, ok := byLabel[f.Label]; ok && rank[old.Kind] >= rank[f.Kind] {
			return
		}
		byLabel[f.Label] = f
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var e bepEvent
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		switch {
		case e.ID.TestResult != nil && e.TestResult != nil && e.TestResult.Status != "PASSED":
			put(Failure{Label: e.ID.TestResult.Label, Kind: "test", Status: e.TestResult.Status})
		case e.ID.ActionCompleted != nil && e.Action != nil && !e.Action.Success:
			put(Failure{Label: e.ID.ActionCompleted.Label, Kind: "action", Mnemonic: e.Action.Type,
				Status: fmt.Sprintf("exit %d", e.Action.ExitCode)})
		case e.ID.TargetCompleted != nil && (e.Aborted != nil || (e.Completed != nil && !e.Completed.Success)):
			put(Failure{Label: e.ID.TargetCompleted.Label, Kind: "target", Status: "FAILED"})
		}
	}
	out := make([]Failure, 0, len(byLabel))
	for _, f := range byLabel {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}
