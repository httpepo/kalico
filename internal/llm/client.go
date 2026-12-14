package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Client talks to the local oMLX server, or to any server with the OpenAI
// API: chat completions, embeddings and, when RerankerModel is set,
// reranking with a cross-encoder served by the same server.
type Client struct {
	BaseURL       string // http://127.0.0.1:8000
	ChatModel     string // gemma-4-26b-a4b-it-4bit
	EmbedModel    string // Qwen3-Embedding-0.6B-8bit
	RerankerModel string // optional cross-encoder; "" skips reranking
	HTTP          *http.Client
	// APIKey returns the key sent as a Bearer token. Nil, or an empty key,
	// sends none. It runs on the first request; a key it found is kept, a
	// failure is retried on the next request.
	APIKey func(context.Context) (string, error)

	mu  sync.Mutex
	key string
}

// New builds a client.
func New(baseURL, chatModel, embedModel, rerankerModel string, timeout time.Duration) *Client {
	return &Client{BaseURL: strings.TrimSuffix(baseURL, "/"), ChatModel: chatModel, EmbedModel: embedModel,
		RerankerModel: rerankerModel, HTTP: &http.Client{Timeout: timeout}}
}

// Message is a chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatRequest is one completion.
type ChatRequest struct {
	System      string
	Prompt      string
	Temperature float64
	// Schema, when set, asks for JSON that matches it; oMLX enforces the
	// schema with a grammar while the model generates.
	Schema json.RawMessage
}

func (c *Client) apiKey(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key != "" || c.APIKey == nil {
		return c.key, nil
	}
	k, err := c.APIKey(ctx)
	if err != nil {
		return "", err
	}
	c.key = k
	return k, nil
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	key, err := c.apiKey(ctx)
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w (is oMLX running?)", method, c.BaseURL+path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &APIError{Status: resp.StatusCode, Message: errorMessage(data)}
	}
	return json.Unmarshal(data, out)
}

// errorMessage reads the OpenAI ({"error": {"message"}}) and FastAPI
// ({"detail"}) error bodies, falling back to the raw text.
func errorMessage(data []byte) string {
	var e struct {
		Error  json.RawMessage `json:"error"`
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(data, &e) == nil {
		for _, raw := range []json.RawMessage{e.Error, e.Detail} {
			var s string
			if json.Unmarshal(raw, &s) == nil && s != "" {
				return s
			}
			var m struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(raw, &m) == nil && m.Message != "" {
				return m.Message
			}
		}
	}
	return strings.TrimSpace(string(data))
}

// APIError is a non-200 answer.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("llm: HTTP %d: %s", e.Status, e.Message)
	if e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden {
		msg += " (check the key that llm.api_key_command or llm.api_key_env gives)"
	}
	return msg
}

var thinkBlock = regexp.MustCompile(`(?s)<think>.*?</think>`)

// Chat runs a non-streaming chat completion and returns the answer text,
// without any <think> block.
func (c *Client) Chat(ctx context.Context, r ChatRequest) (string, error) {
	msgs := []Message{}
	if r.System != "" {
		msgs = append(msgs, Message{Role: "system", Content: r.System})
	}
	msgs = append(msgs, Message{Role: "user", Content: r.Prompt})
	in := map[string]any{
		"model":       c.ChatModel,
		"messages":    msgs,
		"temperature": r.Temperature,
		"stream":      false,
		// The reasoning belongs in the answer text (TwoStep's step 1); oMLX
		// returns a model's hidden reasoning apart, in reasoning_content.
		"enable_thinking": false,
	}
	if len(r.Schema) > 0 {
		in["response_format"] = map[string]any{"type": "json_schema",
			"json_schema": map[string]any{"name": "answer", "schema": r.Schema, "strict": true}}
	}
	var out struct {
		Choices []struct {
			Message Message `json:"message"`
		} `json:"choices"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/chat/completions", in, &out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", errors.New("llm: answer without choices")
	}
	return strings.TrimSpace(thinkBlock.ReplaceAllString(out.Choices[0].Message.Content, "")), nil
}

// Embed returns one embedding per input text, in input order.
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	in := map[string]any{"model": c.EmbedModel, "input": texts}
	if err := c.do(ctx, http.MethodPost, "/v1/embeddings", in, &out); err != nil {
		return nil, err
	}
	if len(out.Data) != len(texts) {
		return nil, fmt.Errorf("llm: %d embeddings for %d inputs", len(out.Data), len(texts))
	}
	vecs := make([][]float32, len(texts))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vecs) || vecs[d.Index] != nil {
			return nil, fmt.Errorf("llm: embedding index %d out of place", d.Index)
		}
		vecs[d.Index] = d.Embedding
	}
	return vecs, nil
}

// Rerank scores documents against a query with the cross-encoder named by
// RerankerModel. It returns ErrNoReranker when none is configured.
func (c *Client) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	if c.RerankerModel == "" {
		return nil, ErrNoReranker
	}
	var out struct {
		Results []struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
		} `json:"results"`
	}
	in := map[string]any{"model": c.RerankerModel, "query": query, "documents": docs, "top_n": len(docs)}
	if err := c.do(ctx, http.MethodPost, "/v1/rerank", in, &out); err != nil {
		return nil, err
	}
	scores := make([]float64, len(docs))
	for _, r := range out.Results {
		if r.Index >= 0 && r.Index < len(scores) {
			scores[r.Index] = r.RelevanceScore
		}
	}
	return scores, nil
}

// ErrNoReranker means stage-4 reranking is disabled.
var ErrNoReranker = errors.New("no reranker configured")

// Models lists the model IDs the server serves.
func (c *Client) Models(ctx context.Context) ([]string, error) {
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/models", nil, &out); err != nil {
		return nil, err
	}
	ids := make([]string, len(out.Data))
	for i, m := range out.Data {
		ids[i] = m.ID
	}
	return ids, nil
}

// Memory is what oMLX reports about its models (GET /v1/models/status, an
// oMLX extension of the OpenAI API): its memory ceiling, the memory its
// loaded models take, and each model's context window.
type Memory struct {
	CeilingBytes int64
	UsedBytes    int64
	Models       []ServedModel
}

// ServedModel is one model the server can serve.
type ServedModel struct {
	ID            string
	Loaded        bool
	Bytes         int64 // memory it takes when loaded
	ContextWindow int   // tokens; 0 = not reported
}

// Memory reads the server's model status.
func (c *Client) Memory(ctx context.Context) (Memory, error) {
	// Sizes may arrive as JSON floats, so they are decoded as float64.
	var out struct {
		Ceiling float64 `json:"final_ceiling"`
		Used    float64 `json:"current_model_memory"`
		Models  []struct {
			ID      string  `json:"id"`
			Loaded  bool    `json:"loaded"`
			Size    float64 `json:"actual_size"`
			Context float64 `json:"max_context_window"`
		} `json:"models"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/models/status", nil, &out); err != nil {
		return Memory{}, err
	}
	m := Memory{CeilingBytes: int64(out.Ceiling), UsedBytes: int64(out.Used)}
	for _, s := range out.Models {
		m.Models = append(m.Models, ServedModel{ID: s.ID, Loaded: s.Loaded, Bytes: int64(s.Size), ContextWindow: int(s.Context)})
	}
	return m, nil
}

// Warm loads the embedding and chat models with tiny requests, so Memory
// reports what they take.
func (c *Client) Warm(ctx context.Context) error {
	if _, err := c.Embed(ctx, []string{"warm up"}); err != nil {
		return err
	}
	in := map[string]any{"model": c.ChatModel, "stream": false, "max_tokens": 1, "enable_thinking": false,
		"messages": []Message{{Role: "user", Content: "Reply with OK."}}}
	var out json.RawMessage
	return c.do(ctx, http.MethodPost, "/v1/chat/completions", in, &out)
}

// TwoStep implements the documentation's anti-hallucination pattern: the
// model first analyzes in free text (better reasoning), then a second call at
// temperature 0 converts the analysis into JSON constrained to the schema and
// decoded into out. It returns the free-text analysis.
func (c *Client) TwoStep(ctx context.Context, system, prompt string, schema json.RawMessage, out any) (string, error) {
	analysis, err := c.Chat(ctx, ChatRequest{System: system, Prompt: prompt, Temperature: 0.2})
	if err != nil {
		return "", err
	}
	conv := ChatRequest{
		System: "You convert an analysis into JSON. Output only JSON that matches the schema; " +
			"copy facts from the analysis and do not add anything that is not in it.",
		Prompt:      "ANALYSIS:\n" + analysis + "\n\nJSON SCHEMA:\n" + string(schema),
		Temperature: 0,
		Schema:      schema,
	}
	raw, err := c.Chat(ctx, conv)
	if err != nil {
		return analysis, err
	}
	if err := json.Unmarshal([]byte(extractJSON(raw)), out); err != nil {
		return analysis, fmt.Errorf("llm: invalid JSON from step 2: %w", err)
	}
	return analysis, nil
}

// extractJSON trims code fences or prose around a JSON object.
func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "{"); i >= 0 {
		if j := strings.LastIndex(s, "}"); j > i {
			return s[i : j+1]
		}
	}
	return s
}
