package gates

import (
	"context"
	"testing"
)

const diff = `diff --git a/svc/main.go b/svc/main.go
index 111..222 100644
--- a/svc/main.go
+++ b/svc/main.go
@@ -3,0 +4,3 @@ import (
+	"crypto/rsa"
+	"fmt"
+const apiKey = "sk-ant-abcdefghijklmnopqrstuvwxyz"
diff --git a/new.py b/new.py
new file mode 100644
--- /dev/null
+++ b/new.py
@@ -0,0 +1,2 @@
+import hashlib
+h = hashlib.md5(b"x")
`

func TestParseAndGates(t *testing.T) {
	ch := ParseUnifiedDiff(diff)
	if len(ch.Files) != 2 || len(ch.Added["svc/main.go"]) != 3 || ch.Added["svc/main.go"][0].N != 4 {
		t.Fatalf("parse: %+v", ch)
	}
	s := Secrets{}.Run(context.Background(), "", ch)
	if s.Pass || len(s.Findings) != 1 || s.Findings[0].Line != 6 {
		t.Fatalf("secrets: %+v", s)
	}
	c := Crypto{}.Run(context.Background(), "", ch)
	if !c.Pass || len(c.Findings) != 2 {
		t.Fatalf("crypto warn mode: %+v", c)
	}
	cb := Crypto{Block: true}.Run(context.Background(), "", ch)
	if cb.Pass {
		t.Fatal("crypto block mode should fail")
	}
	if WarnCount([]Result{c}) != 2 {
		t.Fatal("warn count")
	}
}

type countingGate struct{ runs *int }

func (countingGate) Name() string { return "onboarding" }
func (g countingGate) Run(context.Context, string, Change) Result {
	*g.runs++
	return Result{Gate: "onboarding", Pass: false}
}

func TestOnlyIfRunsOnlyForMatchingFiles(t *testing.T) {
	runs := 0
	g := OnlyIf{Inner: countingGate{&runs}, Paths: OnboardingPaths}
	if r := g.Run(context.Background(), ".", Change{Files: []string{"svc/notify/retry.go"}}); !r.Pass || runs != 0 {
		t.Fatalf("code-only change should skip: pass=%v runs=%d", r.Pass, runs)
	}
	for _, f := range []string{"README.md", "svc/api/go.mod", "MODULE.bazel", "docs/setup.md", "web/package.json"} {
		if r := g.Run(context.Background(), ".", Change{Files: []string{f}}); r.Pass {
			t.Fatalf("%s should have run the inner gate", f)
		}
	}
	if runs != 5 {
		t.Fatalf("runs=%d", runs)
	}
}
