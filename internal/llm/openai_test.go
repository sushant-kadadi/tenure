package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func init() { retryBase = time.Millisecond }

func TestOpenAIRequestAndResponse(t *testing.T) {
	var got map[string]any
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("authorization")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		io.WriteString(w, `{"model":"qwen3-coder","choices":[{"message":{"content":"<think>hmm</think>\nPLAN: do it"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":7}}`)
	}))
	defer srv.Close()

	temp, seed := 0.0, 7
	c := &OpenAI{APIKey: "k", Model: "qwen3-coder", BaseURL: srv.URL + "/v1", Temperature: &temp, Seed: &seed,
		MaxTokensCap: 4096, HTTP: srv.Client()}
	resp, err := c.Complete(context.Background(), Request{System: "be brief", MaxTokens: 16000,
		Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/chat/completions" {
		t.Errorf("path = %q", path)
	}
	if auth != "Bearer k" {
		t.Errorf("authorization = %q", auth)
	}
	msgs := got["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" || msgs[0].(map[string]any)["content"] != "be brief" {
		t.Errorf("messages = %v", msgs)
	}
	if got["max_tokens"].(float64) != 4096 {
		t.Errorf("max_tokens = %v, want capped at 4096", got["max_tokens"])
	}
	if got["temperature"].(float64) != 0 || got["seed"].(float64) != 7 {
		t.Errorf("temperature/seed = %v/%v", got["temperature"], got["seed"])
	}
	if resp.Text != "\nPLAN: do it" || resp.InputTokens != 120 || resp.OutputTokens != 7 || resp.Model != "qwen3-coder" {
		t.Errorf("resp = %+v", resp)
	}
}

func TestOpenAIOmitsUnsetOptions(t *testing.T) {
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("authorization")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{}}`)
	}))
	defer srv.Close()

	c := &OpenAI{Model: "m", BaseURL: srv.URL, HTTP: srv.Client()} // no /v1 suffix
	resp, err := c.Complete(context.Background(), Request{Messages: []Message{{Role: "user", Content: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"temperature", "seed"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s sent but not set", k)
		}
	}
	if auth != "" {
		t.Errorf("authorization sent without a key: %q", auth)
	}
	if got["max_tokens"].(float64) != 8192 {
		t.Errorf("default max_tokens = %v", got["max_tokens"])
	}
	if resp.Model != "m" {
		t.Errorf("model falls back to configured name, got %q", resp.Model)
	}
}

func TestOpenAIRetriesThenSucceeds(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) < 3 {
			w.WriteHeader(503)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"done"}}]}`)
	}))
	defer srv.Close()

	c := &OpenAI{Model: "m", BaseURL: srv.URL, HTTP: srv.Client()}
	resp, err := c.Complete(context.Background(), Request{Messages: []Message{{Role: "user", Content: "x"}}})
	if err != nil || resp.Text != "done" || calls != 3 {
		t.Fatalf("resp=%+v err=%v calls=%d", resp, err, calls)
	}
}

func TestOpenAIErrorMessages(t *testing.T) {
	for name, body := range map[string]string{
		"openai": `{"error":{"message":"context too long"}}`,
		"vllm":   `{"object":"error","message":"context too long"}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(400)
				io.WriteString(w, body)
			}))
			defer srv.Close()
			c := &OpenAI{Model: "m", BaseURL: srv.URL, HTTP: srv.Client()}
			_, err := c.Complete(context.Background(), Request{Messages: []Message{{Role: "user", Content: "x"}}})
			if err == nil || !strings.Contains(err.Error(), "HTTP 400: context too long") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestStripThinking(t *testing.T) {
	cases := map[string]string{
		"answer":                                "answer",
		"<think>a</think>answer":                "answer",
		"\n<think>a</think>\n<think>b</think>x": "x",
		"<think>never closed":                   "<think>never closed",
		"text <think>mid</think>":               "text <think>mid</think>",
	}
	for in, want := range cases {
		if got := stripThinking(in); got != want {
			t.Errorf("stripThinking(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewFromEnv(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "a")
	t.Setenv("FACTORY_MODEL", "qwen")
	t.Setenv("OPENAI_BASE_URL", "http://gpu:8000/v1/")
	t.Setenv("FACTORY_TEMPERATURE", "0")
	t.Setenv("FACTORY_SEED", "42")
	t.Setenv("FACTORY_MAX_OUTPUT_TOKENS", "4096")

	t.Setenv("FACTORY_PROVIDER", "")
	if c, err := NewFromEnv(); err != nil {
		t.Fatal(err)
	} else if _, ok := c.(*Anthropic); !ok {
		t.Errorf("default provider = %T, want *Anthropic", c)
	}

	t.Setenv("FACTORY_PROVIDER", "openai")
	c, err := NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	o, ok := c.(*OpenAI)
	if !ok {
		t.Fatalf("provider = %T, want *OpenAI", c)
	}
	if o.endpoint() != "http://gpu:8000/v1/chat/completions" || *o.Temperature != 0 || *o.Seed != 42 || o.MaxTokensCap != 4096 {
		t.Errorf("client = %+v endpoint = %s", o, o.endpoint())
	}

	t.Setenv("FACTORY_SEED", "abc")
	if _, err := NewFromEnv(); err == nil {
		t.Error("bad FACTORY_SEED accepted")
	}

	t.Setenv("FACTORY_PROVIDER", "bedrock")
	if _, err := NewFromEnv(); err == nil {
		t.Error("unknown provider accepted")
	}
}
