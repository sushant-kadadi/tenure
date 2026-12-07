// Package miner turns a repository's code-review history into exemplars:
// fetch review comments from merged PRs, cluster them with a model, and
// keep the rules that many reviewers enforced.
package miner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sushant-kadadi/tenure/internal/exemplar"
	"github.com/sushant-kadadi/tenure/internal/jsonx"
	"github.com/sushant-kadadi/tenure/internal/llm"
)

// Comment is one review comment on a merged PR.
type Comment struct {
	ID     int64  `json:"id"`
	PR     int    `json:"pr"`
	Path   string `json:"path"`
	Body   string `json:"body"`
	Author string `json:"author"`
}

// GitHub fetches review comments via the REST API.
type GitHub struct {
	Token   string
	BaseURL string
	HTTP    *http.Client
}

// NewGitHubFromEnv uses GITHUB_TOKEN if present (unauthenticated is heavily rate limited).
func NewGitHubFromEnv() *GitHub {
	base := os.Getenv("GITHUB_API_URL")
	if base == "" {
		base = "https://api.github.com"
	}
	return &GitHub{Token: os.Getenv("GITHUB_TOKEN"), BaseURL: strings.TrimRight(base, "/"), HTTP: &http.Client{Timeout: 60 * time.Second}}
}

func (g *GitHub) get(ctx context.Context, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.BaseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	res, err := g.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("github %s: HTTP %d", path, res.StatusCode)
	}
	return json.NewDecoder(res.Body).Decode(v)
}

// FetchReviewComments walks recently closed PRs in repo ("owner/name") and
// returns review comments from merged PRs, up to maxPRs PRs.
func (g *GitHub) FetchReviewComments(ctx context.Context, repo string, maxPRs int, progress func(string)) ([]Comment, error) {
	var out []Comment
	seen := 0
	for page := 1; seen < maxPRs; page++ {
		var prs []struct {
			Number   int     `json:"number"`
			MergedAt *string `json:"merged_at"`
		}
		if err := g.get(ctx, fmt.Sprintf("/repos/%s/pulls?state=closed&sort=updated&direction=desc&per_page=100&page=%d", repo, page), &prs); err != nil {
			return out, err
		}
		if len(prs) == 0 {
			break
		}
		for _, pr := range prs {
			if pr.MergedAt == nil || seen >= maxPRs {
				continue
			}
			seen++
			var cs []struct {
				ID   int64  `json:"id"`
				Path string `json:"path"`
				Body string `json:"body"`
				User struct {
					Login string `json:"login"`
					Type  string `json:"type"`
				} `json:"user"`
			}
			if err := g.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d/comments?per_page=100", repo, pr.Number), &cs); err != nil {
				return out, err
			}
			for _, c := range cs {
				if c.User.Type == "Bot" || strings.HasSuffix(c.User.Login, "[bot]") {
					continue
				}
				out = append(out, Comment{ID: c.ID, PR: pr.Number, Path: c.Path, Body: c.Body, Author: c.User.Login})
			}
			if progress != nil && seen%25 == 0 {
				progress(fmt.Sprintf("scanned %d merged PRs, %d review comments", seen, len(out)))
			}
		}
	}
	return out, nil
}

var noise = regexp.MustCompile(`(?i)^\s*(lgtm|thanks?( you)?|ty|nice|\+1|done|fixed|ack|good catch|sgtm|ptal|same here)[.!]*\s*$`)

// Filter drops short, social and reply-only comments that carry no judgment.
func Filter(cs []Comment) []Comment {
	var out []Comment
	for _, c := range cs {
		b := strings.TrimSpace(c.Body)
		if len(b) < 25 || noise.MatchString(b) {
			continue
		}
		out = append(out, c)
	}
	return out
}

type candidate struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Severity  string   `json:"severity"`
	Paths     []string `json:"paths"`
	Rule      string   `json:"rule"`
	Rationale string   `json:"rationale"`
	Examples  []string `json:"examples"`
	Support   int      `json:"support"`
}

const clusterSystem = `You extract institutional engineering judgment from code review comments.
Group comments that enforce the same standard. For each group that at least 3 comments support,
write one rule a coding agent can follow. Ignore one-off bugs, questions, and social chatter.
Rules must be specific and checkable (not "write good code").
Reply with ONLY a JSON array of objects:
{"id": kebab-case, "title": short imperative, "severity": "block"|"warn"|"info",
 "paths": glob patterns like "**/*.go" the rule applies to, "rule": 1-3 sentences,
 "rationale": 1 sentence, "examples": up to 2 short code snippets, "support": number of comments in the group}`

const mergeSystem = `You are merging candidate code-review rules extracted from batches of review comments.
Merge duplicates (sum their support), drop vague or contradictory rules, and return the strongest rules
ordered by support. Reply with ONLY a JSON array using the same object schema you were given.`

// Cluster turns comments into exemplars using the model, in batches.
func Cluster(ctx context.Context, model llm.Client, repo string, cs []Comment, batchSize, maxRules int, progress func(string)) ([]exemplar.Exemplar, error) {
	if batchSize <= 0 {
		batchSize = 150
	}
	var cands []candidate
	for i := 0; i < len(cs); i += batchSize {
		end := i + batchSize
		if end > len(cs) {
			end = len(cs)
		}
		var b strings.Builder
		for _, c := range cs[i:end] {
			body := strings.Join(strings.Fields(c.Body), " ")
			if len(body) > 400 {
				body = body[:400] + "..."
			}
			fmt.Fprintf(&b, "- [%s] %s\n", c.Path, body)
		}
		resp, err := model.Complete(ctx, llm.Request{Stage: "mine", System: clusterSystem, MaxTokens: 8000,
			Messages: []llm.Message{{Role: "user", Content: "Review comments:\n" + b.String()}}})
		if err != nil {
			return nil, err
		}
		var batch []candidate
		if err := jsonx.Extract(resp.Text, &batch); err != nil {
			if progress != nil {
				progress(fmt.Sprintf("batch %d: unparseable model output, skipping", i/batchSize+1))
			}
			continue
		}
		cands = append(cands, batch...)
		if progress != nil {
			progress(fmt.Sprintf("batch %d/%d: %d candidate rules", i/batchSize+1, (len(cs)+batchSize-1)/batchSize, len(batch)))
		}
	}
	if len(cands) == 0 {
		return nil, fmt.Errorf("no rules found in %d comments", len(cs))
	}
	if len(cs) > batchSize { // more than one batch: consolidate
		in, _ := json.Marshal(cands)
		resp, err := model.Complete(ctx, llm.Request{Stage: "mine", System: mergeSystem, MaxTokens: 8000,
			Messages: []llm.Message{{Role: "user", Content: string(in)}}})
		if err != nil {
			return nil, err
		}
		var merged []candidate
		if err := jsonx.Extract(resp.Text, &merged); err == nil && len(merged) > 0 {
			cands = merged
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].Support > cands[j].Support })
	if maxRules > 0 && len(cands) > maxRules {
		cands = cands[:maxRules]
	}
	var out []exemplar.Exemplar
	seen := map[string]bool{}
	for _, c := range cands {
		id := slug(c.ID)
		if id == "" {
			id = slug(c.Title)
		}
		for seen[id] {
			id += "-x"
		}
		seen[id] = true
		sev := c.Severity
		if sev != "block" && sev != "warn" && sev != "info" {
			sev = "warn"
		}
		out = append(out, exemplar.Exemplar{ID: id, Title: c.Title, Severity: sev, Paths: c.Paths, Rule: c.Rule,
			Rationale: c.Rationale, Examples: c.Examples, Support: c.Support, Source: repo})
	}
	return out, nil
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	s = nonSlug.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-")
	if len(s) > 60 {
		s = s[:60]
	}
	return s
}
