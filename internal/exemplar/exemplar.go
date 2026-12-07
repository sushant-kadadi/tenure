// Package exemplar holds institutional engineering judgment as small YAML
// files ("exemplars") mined from past code review. Coding and review agents
// load the exemplars that match the files they touch.
//
// The idea follows Roblox's public work on exemplar alignment: the knowledge
// that makes a senior reviewer valuable lives in review threads, not docs.
package exemplar

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Exemplar is one rule of institutional judgment.
type Exemplar struct {
	ID        string
	Title     string
	Severity  string   // block | warn | info
	Paths     []string // glob patterns (supports **)
	Rule      string
	Rationale string
	Examples  []string
	Support   int    // how many review comments backed this rule
	Source    string // repo it was mined from, or "manual"
}

// Load reads every *.yaml / *.yml file in dir.
func Load(dir string) ([]Exemplar, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Exemplar
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !(strings.HasSuffix(n, ".yaml") || strings.HasSuffix(n, ".yml")) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return nil, err
		}
		ex, err := Parse(string(b))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		if ex.ID == "" {
			ex.ID = strings.TrimSuffix(strings.TrimSuffix(n, ".yaml"), ".yml")
		}
		out = append(out, ex)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Parse reads the restricted YAML subset exemplars use: scalar keys,
// "key: |" block scalars and "- item" lists.
func Parse(src string) (Exemplar, error) {
	var ex Exemplar
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	set := func(k, v string) error {
		switch k {
		case "id":
			ex.ID = v
		case "title":
			ex.Title = v
		case "severity":
			ex.Severity = v
		case "rule":
			ex.Rule = v
		case "rationale":
			ex.Rationale = v
		case "source":
			ex.Source = v
		case "support":
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return fmt.Errorf("support: %w", err)
			}
			ex.Support = n
		}
		return nil
	}
	setList := func(k string, items []string) {
		switch k {
		case "paths":
			ex.Paths = items
		case "examples":
			ex.Examples = items
		}
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			return ex, fmt.Errorf("line %d: unexpected indentation", i+1)
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			return ex, fmt.Errorf("line %d: expected key: value", i+1)
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch {
		case v == "|" || v == "|-" || v == ">":
			var block []string
			for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], "  ") || strings.TrimSpace(lines[i+1]) == "") {
				i++
				block = append(block, strings.TrimPrefix(lines[i], "  "))
			}
			text := strings.TrimRight(strings.Join(block, "\n"), "\n ")
			if v == ">" {
				text = strings.Join(strings.Fields(text), " ")
			}
			if err := set(k, text); err != nil {
				return ex, err
			}
		case v == "":
			var items []string
			for i+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), "- ") {
				i++
				items = append(items, unquote(strings.TrimPrefix(strings.TrimSpace(lines[i]), "- ")))
			}
			setList(k, items)
		case strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]"):
			var items []string
			for _, p := range strings.Split(strings.Trim(v, "[]"), ",") {
				if p = strings.TrimSpace(p); p != "" {
					items = append(items, unquote(p))
				}
			}
			setList(k, items)
		default:
			if err := set(k, unquote(v)); err != nil {
				return ex, err
			}
		}
	}
	if ex.Severity == "" {
		ex.Severity = "warn"
	}
	return ex, nil
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"') {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	return s
}

// Format renders an exemplar in the same YAML subset Parse reads.
func Format(ex Exemplar) string {
	var b strings.Builder
	fmt.Fprintf(&b, "id: %s\n", ex.ID)
	fmt.Fprintf(&b, "title: %s\n", strconv.Quote(ex.Title))
	fmt.Fprintf(&b, "severity: %s\n", ex.Severity)
	if ex.Source != "" {
		fmt.Fprintf(&b, "source: %s\n", strconv.Quote(ex.Source))
	}
	fmt.Fprintf(&b, "support: %d\n", ex.Support)
	b.WriteString("paths:\n")
	for _, p := range ex.Paths {
		fmt.Fprintf(&b, "  - %s\n", strconv.Quote(p))
	}
	writeBlock(&b, "rule", ex.Rule)
	writeBlock(&b, "rationale", ex.Rationale)
	if len(ex.Examples) > 0 {
		b.WriteString("examples:\n")
		for _, e := range ex.Examples {
			fmt.Fprintf(&b, "  - %s\n", strconv.Quote(e))
		}
	}
	return b.String()
}

func writeBlock(b *strings.Builder, key, text string) {
	if text == "" {
		return
	}
	fmt.Fprintf(b, "%s: |\n", key)
	for _, l := range strings.Split(text, "\n") {
		fmt.Fprintf(b, "  %s\n", l)
	}
}

// Match reports whether path matches the glob pattern. "**" matches any
// number of directories; "*" matches within one path segment.
func Match(pattern, path string) bool {
	re, err := globToRegexp(pattern)
	if err != nil {
		return false
	}
	return re.MatchString(filepath.ToSlash(path))
}

var reCache = map[string]*regexp.Regexp{}

func globToRegexp(p string) (*regexp.Regexp, error) {
	if re, ok := reCache[p]; ok {
		return re, nil
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch c {
		case '*':
			if i+1 < len(p) && p[i+1] == '*' {
				i++
				if i+1 < len(p) && p[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err == nil {
		reCache[p] = re
	}
	return re, err
}

// Select returns the exemplars whose path patterns match any of files.
// Exemplars with no paths apply everywhere.
func Select(all []Exemplar, files []string) []Exemplar {
	var out []Exemplar
	for _, ex := range all {
		if len(ex.Paths) == 0 {
			out = append(out, ex)
			continue
		}
	match:
		for _, p := range ex.Paths {
			for _, f := range files {
				if Match(p, f) {
					out = append(out, ex)
					break match
				}
			}
		}
	}
	return out
}

// Render formats exemplars for inclusion in an agent prompt.
func Render(exs []Exemplar) string {
	if len(exs) == 0 {
		return "(no exemplars apply)"
	}
	var b strings.Builder
	for _, ex := range exs {
		fmt.Fprintf(&b, "[%s] (%s) %s\n  Rule: %s\n", ex.ID, ex.Severity, ex.Title, oneLine(ex.Rule))
		if ex.Rationale != "" {
			fmt.Fprintf(&b, "  Why: %s\n", oneLine(ex.Rationale))
		}
	}
	return b.String()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
