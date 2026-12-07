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
