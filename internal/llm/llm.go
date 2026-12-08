// Package llm is a small, dependency-free model gateway. It talks to the
// Anthropic Messages API or to any OpenAI-compatible chat completions endpoint
// (vLLM, SGLang, Emmy, llama.cpp server ...), so the same binary can run
// against a hosted model or a self-hosted one behind a firewall. NewFromEnv
// picks the provider.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Message is one chat turn.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is a single completion request.
type Request struct {
	Stage     string // plan, code, review, mine ... used for cost accounting
	System    string
	Messages  []Message
	MaxTokens int
}

// Response is the model's reply plus usage.
type Response struct {
	Text         string
	InputTokens  int
	OutputTokens int
	Model        string
}

// Client is anything that can complete a request.
type Client interface {
	Complete(ctx context.Context, req Request) (Response, error)
}

// Anthropic calls the Anthropic Messages API.
type Anthropic struct {
	APIKey      string
	Model       string
	BaseURL     string
	WorkspaceID string // optional; needed for keys not scoped to one workspace
	HTTP        *http.Client
}

// DefaultModel is used when FACTORY_MODEL is unset.
const DefaultModel = "claude-sonnet-5-5"

// NewAnthropicFromEnv builds a client from ANTHROPIC_API_KEY, FACTORY_MODEL
// and ANTHROPIC_BASE_URL.
func NewAnthropicFromEnv() (*Anthropic, error) {
	key := os.Getenv("ANTHROPIC_API_KEY")
	if key == "" {
		return nil, errors.New("ANTHROPIC_API_KEY is not set")
	}
	model := os.Getenv("FACTORY_MODEL")
	if model == "" {
		model = DefaultModel
	}
	base := os.Getenv("ANTHROPIC_BASE_URL")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	return &Anthropic{APIKey: key, Model: model, BaseURL: strings.TrimRight(base, "/"),
		WorkspaceID: os.Getenv("ANTHROPIC_WORKSPACE_ID"),
		HTTP:        &http.Client{Timeout: 5 * time.Minute}}, nil
}

type apiReq struct {
	Model     string    `json:"model"`
	MaxTokens int       `json:"max_tokens"`
	System    string    `json:"system,omitempty"`
	Messages  []Message `json:"messages"`
}

type apiResp struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Model string `json:"model"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// Complete implements Client with simple retry on 429/5xx.
func (a *Anthropic) Complete(ctx context.Context, req Request) (Response, error) {
	if req.MaxTokens == 0 {
		req.MaxTokens = 8192
	}
	body, _ := json.Marshal(apiReq{Model: a.Model, MaxTokens: req.MaxTokens, System: req.System, Messages: req.Messages})
	headers := map[string]string{"x-api-key": a.APIKey, "anthropic-version": "2023-06-01"}
	if a.WorkspaceID != "" {
		headers["anthropic-workspace-id"] = a.WorkspaceID
	}
	status, raw, err := postJSON(ctx, a.HTTP, a.BaseURL+"/v1/messages", headers, body)
	if err != nil {
		return Response{}, err
	}
	var ar apiResp
	if err := json.Unmarshal(raw, &ar); err != nil {
		return Response{}, fmt.Errorf("llm: decode: %w", err)
	}
	if status != 200 {
		msg := string(raw)
		if ar.Error != nil {
			msg = ar.Error.Message
		}
		return Response{}, fmt.Errorf("llm: HTTP %d: %s", status, msg)
	}
	var sb strings.Builder
	for _, c := range ar.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	return Response{Text: sb.String(), InputTokens: ar.Usage.InputTokens, OutputTokens: ar.Usage.OutputTokens, Model: ar.Model}, nil
}

// retryBase is the first retry delay; later retries double it. Tests shrink it.
var retryBase = time.Second

// postJSON POSTs body to url, retrying transport errors, 429 and 5xx up to
// four attempts with exponential backoff. It returns the last status and body;
// err is set only when no attempt produced a non-retryable response.
func postJSON(ctx context.Context, hc *http.Client, url string, headers map[string]string, body []byte) (int, []byte, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			case <-time.After(retryBase << attempt):
			}
		}
		hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		hreq.Header.Set("content-type", "application/json")
		for k, v := range headers {
			hreq.Header.Set(k, v)
		}
		res, err := hc.Do(hreq)
		if err != nil {
			lastErr = err
			continue
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode == 429 || res.StatusCode >= 500 {
			lastErr = fmt.Errorf("llm: HTTP %d: %s", res.StatusCode, truncate(string(raw), 300))
			continue
		}
		return res.StatusCode, raw, nil
	}
	return 0, nil, lastErr
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// Meter wraps a Client and accumulates token usage per stage.
type Meter struct {
	Inner Client
	mu    sync.Mutex
	usage map[string][2]int
}

// NewMeter wraps c.
func NewMeter(c Client) *Meter { return &Meter{Inner: c, usage: map[string][2]int{}} }

// Complete implements Client.
func (m *Meter) Complete(ctx context.Context, req Request) (Response, error) {
	r, err := m.Inner.Complete(ctx, req)
	if err == nil {
		m.mu.Lock()
		u := m.usage[req.Stage]
		u[0] += r.InputTokens
		u[1] += r.OutputTokens
		m.usage[req.Stage] = u
		m.mu.Unlock()
	}
	return r, err
}

// Usage returns (input, output) tokens for a stage.
func (m *Meter) Usage(stage string) (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.usage[stage]
	return u[0], u[1]
}

// Total returns total input and output tokens.
func (m *Meter) Total() (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var in, out int
	for _, u := range m.usage {
		in += u[0]
		out += u[1]
	}
	return in, out
}

// CostUSD estimates spend from per-million-token prices (env overridable).
func CostUSD(in, out int) float64 {
	pin, pout := 3.0, 15.0
	if v := os.Getenv("FACTORY_PRICE_IN"); v != "" {
		fmt.Sscanf(v, "%g", &pin)
	}
	if v := os.Getenv("FACTORY_PRICE_OUT"); v != "" {
		fmt.Sscanf(v, "%g", &pout)
	}
	return float64(in)/1e6*pin + float64(out)/1e6*pout
}

// Scripted is a deterministic fake for tests: it returns responses keyed by stage,
// in order.
type Scripted struct {
	mu        sync.Mutex
	Responses map[string][]string
	Calls     []Request
}

// Complete implements Client.
func (s *Scripted) Complete(_ context.Context, req Request) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls = append(s.Calls, req)
	q := s.Responses[req.Stage]
	if len(q) == 0 {
		return Response{}, fmt.Errorf("scripted: no response left for stage %q", req.Stage)
	}
	s.Responses[req.Stage] = q[1:]
	return Response{Text: q[0], InputTokens: 100, OutputTokens: 50, Model: "scripted"}, nil
}
