package diagnose

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The corpus is real output from go test, g++, clang++, cargo and pytest run
// on small broken programs (paths scrubbed). For each log, the facts an agent
// needs to fix the failure. The distilled report must keep all of them.
var corpus = map[string][]string{
	"cpp-clang-template-error.log":   {"lru.cc:10:60", "a.id < b", "'const Key' and 'const Key'", "lru.cc:8:4"},
	"cpp-gcc-template-error.log":     {"lru.cc:10:61", "request for member 'id'", "no match for 'operator<'", "lru.cc:8:11"},
	"go-compile-error.log":           {"b/b.go:5:49", "b/b.go:7:21", "b/b.go:7:29", "undefined: undefinedThing"},
	"go-early-error-long-output.log": {"aaa/aaa.go:6:48", "c.Now undefined"},
	"go-test-failure.log":            {"TestBackoff/negative", "negative shift amount", "r.go:3"},
	"python-pytest-failure.log":      {"assert 51 == 50", "test_capacity_caps_tokens", "test_ratelimit.py:79"},
	"rust-compile-error.log":         {"src/lib.rs:3:44", "src/lib.rs:4:21", "expected `String`, found `u32`", "src/lib.rs:5:5"},
	"rust-test-failure.log":          {"checksum_of_empty_is_zero", "src/lib.rs:36:46", "left: 1", "right: 0"},
}

// tailFeedback is what the pipeline sent before the distiller: the last 8000
// bytes of combined output.
func tailFeedback(raw string) string {
	if len(raw) > 8000 {
		return raw[len(raw)-8000:]
	}
	return raw
}

func missing(s string, facts []string) []string {
	var out []string
	for _, f := range facts {
		if !strings.Contains(s, f) {
			out = append(out, f)
		}
	}
	return out
}

func TestCorpusKeepsEveryFact(t *testing.T) {
	var rawTotal, tailTotal, distTotal int
	tailMissing := 0
	var table strings.Builder
	fmt.Fprintf(&table, "\n%-32s %9s %9s %9s  %s\n", "log", "raw", "tail-8k", "distilled", "facts lost by tail-8k")
	for name, facts := range corpus {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		raw := string(b)
		d := Distill(raw, nil)
		if m := missing(d, facts); len(m) > 0 {
			t.Errorf("%s: distilled report lost %q:\n%s", name, m, d)
		}
		if len(d) >= len(raw) && len(raw) > 1000 {
			t.Errorf("%s: distilled %d bytes, raw %d: not smaller", name, len(d), len(raw))
		}
		tail := tailFeedback(raw)
		lost := missing(tail, facts)
		if len(lost) > 0 {
			tailMissing++
		}
		rawTotal += len(raw)
		tailTotal += len(tail)
		distTotal += len(d)
		fmt.Fprintf(&table, "%-32s %9d %9d %9d  %d of %d\n", name, len(raw), len(tail), len(d), len(lost), len(facts))
	}
	fmt.Fprintf(&table, "%-32s %9d %9d %9d  %d logs lost facts\n", "total", rawTotal, tailTotal, distTotal, tailMissing)
	t.Log(table.String())
	if distTotal*3 > tailTotal {
		t.Errorf("distilled total %d should be well under a third of tail-8k total %d", distTotal, tailTotal)
	}
}

func TestEarlyErrorSurvivesLongOutput(t *testing.T) {
	b, _ := os.ReadFile("testdata/go-early-error-long-output.log")
	if strings.Contains(tailFeedback(string(b)), "aaa/aaa.go:6:48") {
		t.Fatal("fixture no longer demonstrates the problem: the error is inside the tail")
	}
	if !strings.Contains(Distill(string(b), nil), "aaa/aaa.go:6:48") {
		t.Fatal("the only error, at the top of 125 KB of output, was lost")
	}
}

func TestNeverEmptyAndCapped(t *testing.T) {
	d := Distill("something went wrong\nexit status 2\n", nil)
	if !strings.Contains(d, "exit status 2") || !strings.Contains(d, "No recognised error lines") {
		t.Fatalf("fallback should show the raw tail:\n%s", d)
	}
	var big strings.Builder
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(&big, "pkg/f%d.go:%d:1: undefined: thing%d\n", i, i, i)
	}
	if d := Distill(big.String(), nil); len(d) > DefaultLimits.MaxBytes || !strings.Contains(d, "pkg/f0.go:0:1") {
		t.Fatalf("report must be capped and keep the first error: %d bytes", len(d))
	}
}

// BEP lines in the JSON form bazel --build_event_json_file writes. Proto3 JSON
// omits false and zero values, so a failed action has no "success" field.
const bep = `{"id":{"started":{}},"started":{"uuid":"x","command":"test"}}
{"id":{"actionCompleted":{"primaryOutput":"bazel-out/k8-fastbuild/bin/lru/_objs/lru/lru.o","label":"//targets/cpp/lru:lru","configuration":{"id":"abc"}}},"action":{"label":"//targets/cpp/lru:lru","type":"CppCompile","exitCode":1}}
{"id":{"targetCompleted":{"label":"//targets/cpp/lru:lru","configuration":{"id":"abc"}}},"completed":{}}
{"id":{"testResult":{"label":"//targets/go/ratelimit:ratelimit_test","run":1,"shard":1,"attempt":1}},"testResult":{"status":"FAILED","testAttemptDurationMillis":"12"}}
{"id":{"testResult":{"label":"//targets/rust/checksum:checksum_test","run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED"}}
{"id":{"targetCompleted":{"label":"//targets/go/ratelimit:ratelimit_test"}},"completed":{}}
{"id":{"targetCompleted":{"label":"//targets/go/broken:broken"}},"aborted":{"reason":"ANALYSIS_FAILURE"}}
not json
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}}}
`

func TestParseBEP(t *testing.T) {
	got := ParseBEP([]byte(bep))
	want := []Failure{
		{Label: "//targets/cpp/lru:lru", Kind: "action", Mnemonic: "CppCompile", Status: "exit 1"},
		{Label: "//targets/go/broken:broken", Kind: "target", Status: "FAILED"},
		{Label: "//targets/go/ratelimit:ratelimit_test", Kind: "test", Status: "FAILED"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	d := Distill("ERROR: /w/targets/cpp/lru/BUILD.bazel:3:11: Compiling lru.cc failed: (Exit 1)\n", []byte(bep))
	for _, s := range []string{"//targets/cpp/lru:lru  action CppCompile exit 1", "ratelimit_test  test FAILED", "Compiling lru.cc failed"} {
		if !strings.Contains(d, s) {
			t.Errorf("report missing %q:\n%s", s, d)
		}
	}
	if ParseBEP(nil) != nil || ParseBEP([]byte("  \n")) != nil {
		t.Error("empty BEP should give no failures")
	}
}
