package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// OpenAI calls an OpenAI-compatible /v1/chat/completions endpoint. Self-hosted
// servers such as vLLM, SGLang and Emmy expose this API, so this is the path
// for on-prem and air-gapped installs that run their own open-weight model.
type OpenAI struct {
	APIKey  string // optional: many self-hosted servers need none
	Model   string
	BaseURL string // e.g. http://gpu-box:8000 or http://gpu-box:8000/v1
	// Temperature and Seed are sent only when set. Pin both for repeatable runs.
	Temperature *float64
	Seed        *int
	// MaxTokensCap limits max_tokens per request. Self-hosted servers reject a
	// request whose prompt plus max_tokens exceeds the model's context window,
	// and tenure's code stage asks for 16000. 0 means no cap.
	MaxTokensCap int
	HTTP         *http.Client
}

// NewOpenAIFromEnv builds a client from OPENAI_BASE_URL, FACTORY_MODEL and the
// optional OPENAI_API_KEY, FACTORY_TEMPERATURE, FACTORY_SEED and
// FACTORY_MAX_OUTPUT_TOKENS.
func NewOpenAIFromEnv() (*OpenAI, error) {
	base := os.Getenv("OPENAI_BASE_URL")
	if base == "" {
		return nil, errors.New("OPENAI_BASE_URL is not set (for example http://localhost:8000/v1)")
	}
	model := os.Getenv("FACTORY_MODEL")
	if model == "" {
		return nil, errors.New("FACTORY_MODEL is not set: name the model the server is serving")
	}
	c := &OpenAI{APIKey: os.Getenv("OPENAI_API_KEY"), Model: model,
		BaseURL: strings.TrimRight(base, "/"), HTTP: &http.Client{Timeout: 10 * time.Minute}}
	if v := os.Getenv("FACTORY_TEMPERATURE"); v != "" {
		t, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, fmt.Errorf("FACTORY_TEMPERATURE: %w", err)
		}
		c.Temperature = &t
	}
	if v := os.Getenv("FACTORY_SEED"); v != "" {
		s, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("FACTORY_SEED: %w", err)
		}
		c.Seed = &s
	}
	if v := os.Getenv("FACTORY_MAX_OUTPUT_TOKENS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("FACTORY_MAX_OUTPUT_TOKENS: want a non-negative integer, got %q", v)
		}
		c.MaxTokensCap = n
	}
	return c, nil
}

// NewFromEnv returns the client FACTORY_PROVIDER names: "anthropic" (the
// default) or "openai" for any OpenAI-compatible server.
func NewFromEnv() (Client, error) {
	switch p := strings.ToLower(os.Getenv("FACTORY_PROVIDER")); p {
	case "", "anthropic":
		return NewAnthropicFromEnv()
	case "openai":
		return NewOpenAIFromEnv()
	default:
		return nil, fmt.Errorf("FACTORY_PROVIDER %q: want anthropic or openai", p)
	}
}

// endpoint accepts a base URL with or without the trailing /v1.
func (o *OpenAI) endpoint() string {
	if strings.HasSuffix(o.BaseURL, "/v1") {
		return o.BaseURL + "/chat/completions"
	}
	return o.BaseURL + "/v1/chat/completions"
}

type oaiReq struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	MaxTokens   int       `json:"max_tokens"`
	Temperature *float64  `json:"temperature,omitempty"`
	Seed        *int      `json:"seed,omitempty"`
}

type oaiResp struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content *string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	// OpenAI nests errors under "error"; vLLM also sends a top-level "message".
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	Message string `json:"message"`
}

// Complete implements Client.
func (o *OpenAI) Complete(ctx context.Context, req Request) (Response, error) {
	maxTokens := req.MaxTokens
	if maxTokens == 0 {
		maxTokens = 8192
	}
	if o.MaxTokensCap > 0 && maxTokens > o.MaxTokensCap {
		maxTokens = o.MaxTokensCap
	}
	msgs := make([]Message, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, Message{Role: "system", Content: req.System})
	}
	msgs = append(msgs, req.Messages...)
	body, _ := json.Marshal(oaiReq{Model: o.Model, Messages: msgs, MaxTokens: maxTokens,
		Temperature: o.Temperature, Seed: o.Seed})

	headers := map[string]string{}
	if o.APIKey != "" {
		headers["authorization"] = "Bearer " + o.APIKey
	}
	hc := o.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	status, raw, err := postJSON(ctx, hc, o.endpoint(), headers, body)
	if err != nil {
		return Response{}, err
	}
	var or oaiResp
	if err := json.Unmarshal(raw, &or); err != nil {
		return Response{}, fmt.Errorf("llm: HTTP %d: decode: %w: %s", status, err, truncate(string(raw), 300))
	}
	if status != 200 {
		msg := truncate(string(raw), 300)
		if or.Error != nil && or.Error.Message != "" {
			msg = or.Error.Message
		} else if or.Message != "" {
			msg = or.Message
		}
		return Response{}, fmt.Errorf("llm: HTTP %d: %s", status, msg)
	}
	if len(or.Choices) == 0 {
		return Response{}, errors.New("llm: response has no choices")
	}
	text := ""
	if c := or.Choices[0].Message.Content; c != nil {
		text = stripThinking(*c)
	}
	model := or.Model
	if model == "" {
		model = o.Model
	}
	return Response{Text: text, InputTokens: or.Usage.PromptTokens, OutputTokens: or.Usage.CompletionTokens, Model: model}, nil
}

// stripThinking drops the <think>...</think> blocks that reasoning models such
// as Qwen3 put before the answer when the server does not separate them out.
// The pipeline parses the answer, so the reasoning must not reach it.
func stripThinking(s string) string {
	for {
		t := strings.TrimLeft(s, " \t\r\n")
		if !strings.HasPrefix(t, "<think>") {
			return s
		}
		end := strings.Index(t, "</think>")
		if end < 0 {
			return s // unterminated: leave it for the caller to see
		}
		s = t[end+len("</think>"):]
	}
}
