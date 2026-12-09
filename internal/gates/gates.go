// Package gates are the non-negotiable checks every change passes, whoever
// wrote it: build and test, secrets, and post-quantum crypto exposure.
package gates

import (
	"bufio"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/sushant-kadadi/tenure/internal/exemplar"
	"github.com/sushant-kadadi/tenure/internal/sandbox"
)

// Line is one added line in a change.
type Line struct {
	N    int
	Text string
}

// Change is what a gate inspects.
type Change struct {
	Files   []string          // all changed files
	Added   map[string][]Line // added lines per file
	Removed map[string][]Line // removed lines per file, numbered in the old version
}

// ParseUnifiedDiff builds a Change from `git diff -U0` output.
func ParseUnifiedDiff(diff string) Change {
	ch := Change{Added: map[string][]Line{}, Removed: map[string][]Line{}}
	var file, oldFile string
	var n, old int
	sc := bufio.NewScanner(strings.NewReader(diff))
	sc.Buffer(make([]byte, 1024*1024), 64*1024*1024)
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "+++ "):
			p := strings.TrimPrefix(l, "+++ ")
			if p == "/dev/null" {
				file = ""
				continue
			}
			file = strings.TrimPrefix(p, "b/")
			ch.Files = append(ch.Files, file)
		case strings.HasPrefix(l, "--- "):
			oldFile = ""
			if p := strings.TrimPrefix(l, "--- "); p != "/dev/null" {
				oldFile = strings.TrimPrefix(p, "a/")
			}
		case strings.HasPrefix(l, "@@"):
			// @@ -a,b +c,d @@
			if i := strings.Index(l, "-"); i >= 0 {
				rest := l[i+1:]
				if end := strings.IndexAny(rest, ", "); end > 0 {
					old, _ = strconv.Atoi(rest[:end])
				}
			}
			if i := strings.Index(l, "+"); i >= 0 {
				rest := l[i+1:]
				end := strings.IndexAny(rest, ", ")
				if end > 0 {
					n, _ = strconv.Atoi(rest[:end])
				}
			}
		case strings.HasPrefix(l, "+") && file != "":
			ch.Added[file] = append(ch.Added[file], Line{N: n, Text: l[1:]})
			n++
		case strings.HasPrefix(l, "-") && oldFile != "":
			ch.Removed[oldFile] = append(ch.Removed[oldFile], Line{N: old, Text: l[1:]})
			old++
		case strings.HasPrefix(l, " "):
			n++
			old++
		}
	}
	return ch
}

// Finding is one issue a gate raised.
type Finding struct {
	Gate     string `json:"gate"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Severity string `json:"severity"` // block | warn
	Message  string `json:"message"`
}

// Result of one gate.
type Result struct {
	Gate     string    `json:"gate"`
	Pass     bool      `json:"pass"`
	Findings []Finding `json:"findings,omitempty"`
	Output   string    `json:"output,omitempty"`
}

// Gate is a check.
type Gate interface {
	Name() string
	Run(ctx context.Context, dir string, ch Change) Result
}

// Command runs an arbitrary command (e.g. `bazel test //...`, or an external
// scanner such as pqc-inventory) and passes on exit 0.
type Command struct {
	GateName string
	Cmd      []string
	Runner   sandbox.Runner
}

// Name implements Gate.
func (c Command) Name() string { return c.GateName }

// Run implements Gate.
func (c Command) Run(ctx context.Context, dir string, _ Change) Result {
	r := c.Runner.Run(ctx, dir, c.Cmd)
	res := Result{Gate: c.GateName, Pass: r.OK(), Output: r.Combined(6000)}
	if !res.Pass {
		res.Findings = []Finding{{Gate: c.GateName, Severity: "block",
			Message: fmt.Sprintf("`%s` exited %d", strings.Join(c.Cmd, " "), r.ExitCode)}}
	}
	return res
}

// OnlyIf runs Inner only when the change touches one of Paths, and passes
// without running otherwise. It keeps expensive gates off the hot path: the
// first-day onboarding check only matters when docs or build files change.
type OnlyIf struct {
	Inner Gate
	Paths []string
}

// Name implements Gate.
func (o OnlyIf) Name() string { return o.Inner.Name() }

// Run implements Gate.
func (o OnlyIf) Run(ctx context.Context, dir string, ch Change) Result {
	for _, f := range ch.Files {
		for _, p := range o.Paths {
			if exemplar.Match(p, f) {
				return o.Inner.Run(ctx, dir, ch)
			}
		}
	}
	return Result{Gate: o.Name(), Pass: true, Output: "skipped: change touches no matching files"}
}

// OnboardingPaths are files whose changes can break a new engineer's setup:
// docs, build definitions, dependency manifests and dev-environment config.
var OnboardingPaths = []string{
	"**/README*", "**/CONTRIBUTING*", "docs/**", "**/Makefile", "**/Dockerfile",
	"MODULE.bazel", "WORKSPACE*", ".bazelrc", ".bazelversion", "**/BUILD.bazel",
	"**/go.mod", "**/Cargo.toml", "**/package.json", "**/pyproject.toml", "**/requirements*.txt",
	".devcontainer/**", "**/docker-compose*.y*ml", "**/compose*.y*ml",
}

type pattern struct {
	re  *regexp.Regexp
	msg string
}

var secretPatterns = []pattern{
	{regexp.MustCompile(`AKIA[0-9A-Z]{16}`), "AWS access key id"},
	{regexp.MustCompile(`-----BEGIN (RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----`), "private key material"},
	{regexp.MustCompile(`ghp_[A-Za-z0-9]{36}`), "GitHub personal access token"},
	{regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{20,}`), "Anthropic API key"},
	{regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`), "Slack token"},
	{regexp.MustCompile(`(?i)(password|passwd|secret|api_?key)\s*[:=]\s*["'][^"'\s]{8,}["']`), "hard-coded credential"},
}

// Secrets blocks added lines that look like credentials.
type Secrets struct{}

// Name implements Gate.
func (Secrets) Name() string { return "secrets" }

// Run implements Gate.
func (Secrets) Run(_ context.Context, _ string, ch Change) Result {
	res := Result{Gate: "secrets", Pass: true}
	for f, lines := range ch.Added {
		for _, l := range lines {
			for _, p := range secretPatterns {
				if p.re.MatchString(l.Text) {
					res.Pass = false
					res.Findings = append(res.Findings, Finding{Gate: "secrets", Path: f, Line: l.N, Severity: "block", Message: p.msg})
					break // one finding per line
				}
			}
		}
	}
	return res
}

// quantum-vulnerable public-key crypto and weak primitives, per language.
var cryptoPatterns = map[string][]pattern{
	".go": {
		{regexp.MustCompile(`"crypto/(rsa|ecdsa|elliptic|dsa)"`), "quantum-vulnerable public-key import (migrate to ML-KEM / ML-DSA)"},
		{regexp.MustCompile(`ecdh\.(P256|P384|P521|X25519)\(\)`), "classical ECDH key exchange (prefer hybrid X25519MLKEM768)"},
		{regexp.MustCompile(`"crypto/ed25519"`), "Ed25519 signatures are quantum-vulnerable (plan ML-DSA)"},
		{regexp.MustCompile(`"crypto/(md5|sha1|des|rc4)"`), "weak primitive"},
	},
	".rs": {
		{regexp.MustCompile(`\b(rsa|p256|p384|ed25519_dalek|x25519_dalek)::`), "quantum-vulnerable public-key crate"},
		{regexp.MustCompile(`ECDSA_P(256|384)`), "classical ECDSA"},
		{regexp.MustCompile(`\b(md5|sha1)::`), "weak primitive"},
	},
	".cc": cppCrypto, ".cpp": cppCrypto, ".h": cppCrypto, ".hpp": cppCrypto, ".c": cppCrypto,
	".py": {
		{regexp.MustCompile(`asymmetric\.(rsa|ec|ed25519|x25519|dsa)`), "quantum-vulnerable public-key primitive"},
		{regexp.MustCompile(`Crypto\.PublicKey\.(RSA|ECC|DSA)`), "quantum-vulnerable public-key primitive"},
		{regexp.MustCompile(`hashlib\.(md5|sha1)\(`), "weak primitive"},
	},
}

var cppCrypto = []pattern{
	{regexp.MustCompile(`\b(RSA_new|RSA_generate_key|EVP_PKEY_RSA|EVP_PKEY_EC|EC_KEY_new|ECDSA_sign|EVP_PKEY_ED25519|NID_X9_62_prime256v1)\b`), "quantum-vulnerable OpenSSL public-key API"},
	{regexp.MustCompile(`\b(MD5|SHA1|DES_)\w*\(`), "weak primitive"},
}

// Crypto flags new uses of quantum-vulnerable or weak cryptography in added
// lines. Block=false makes findings warnings that raise risk instead of
// failing the change, which suits teams still mid-migration.
type Crypto struct{ Block bool }

// Name implements Gate.
func (Crypto) Name() string { return "pqc-crypto" }

// Run implements Gate.
func (c Crypto) Run(_ context.Context, _ string, ch Change) Result {
	res := Result{Gate: "pqc-crypto", Pass: true}
	sev := "warn"
	if c.Block {
		sev = "block"
	}
	for f, lines := range ch.Added {
		pats := cryptoPatterns[ext(f)]
		for _, l := range lines {
			for _, p := range pats {
				if p.re.MatchString(l.Text) {
					res.Findings = append(res.Findings, Finding{Gate: "pqc-crypto", Path: f, Line: l.N, Severity: sev, Message: p.msg})
					if c.Block {
						res.Pass = false
					}
				}
			}
		}
	}
	return res
}

func ext(p string) string {
	i := strings.LastIndex(p, ".")
	if i < 0 {
		return ""
	}
	return p[i:]
}

// RunAll executes gates in order and reports whether all passed.
func RunAll(ctx context.Context, gs []Gate, dir string, ch Change) ([]Result, bool) {
	ok := true
	var out []Result
	for _, g := range gs {
		r := g.Run(ctx, dir, ch)
		out = append(out, r)
		if !r.Pass {
			ok = false
		}
	}
	return out, ok
}

// WarnCount counts non-blocking findings.
func WarnCount(rs []Result) int {
	n := 0
	for _, r := range rs {
		for _, f := range r.Findings {
			if f.Severity == "warn" {
				n++
			}
		}
	}
	return n
}
