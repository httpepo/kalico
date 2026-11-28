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
	"time"
)

// Client talks to the local Ollama server and, optionally, to a llama.cpp
// server running a cross-encoder for reranking.
type Client struct {
	BaseURL     string // http://localhost:11434
	ChatModel   string // qwen3:8b
	EmbedModel  string // qwen3-embedding:0.6b
	RerankerURL string // optional llama.cpp server (--reranking)
	HTTP        *http.Client
	// NumCtx is the chat context window (0 = the model's default) and
	// KeepAlive how long Ollama keeps models loaded ("" = its default).
	NumCtx    int
	KeepAlive string

	noThink bool // the model rejected the "think" option
}

// embedCtx bounds the embedding context: inputs are cut to 2,000 characters,
// so a small window keeps the embedding model's KV cache small.
const embedCtx = 2048

// New builds a client.
func New(baseURL, chatModel, embedModel, rerankerURL string, timeout time.Duration) *Client {
	return &Client{BaseURL: strings.TrimSuffix(baseURL, "/"), ChatModel: chatModel, EmbedModel: embedModel,
		RerankerURL: strings.TrimSuffix(rerankerURL, "/"), HTTP: &http.Client{Timeout: timeout}}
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
	// Schema, when set, asks Ollama for structured output (JSON schema).
	Schema json.RawMessage
}

func (c *Client) post(ctx context.Context, url string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w (is Ollama running?)", url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(data, &e)
		return &APIError{Status: resp.StatusCode, Message: orRaw(e.Error, data)}
	}
	return json.Unmarshal(data, out)
}

func orRaw(msg string, data []byte) string {
	if msg != "" {
		return msg
	}
	return strings.TrimSpace(string(data))
}

// APIError is a non-200 answer.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("llm: HTTP %d: %s", e.Status, e.Message) }

var thinkBlock = regexp.MustCompile(`(?s)<think>.*?</think>`)

// Chat runs a non-streaming chat completion and returns the answer text,
// without any <think> block.
func (c *Client) Chat(ctx context.Context, r ChatRequest) (string, error) {
	msgs := []Message{}
	if r.System != "" {
		msgs = append(msgs, Message{Role: "system", Content: r.System})
	}
	msgs = append(msgs, Message{Role: "user", Content: r.Prompt})
	opts := map[string]any{"temperature": r.Temperature}
	if c.NumCtx > 0 {
		opts["num_ctx"] = c.NumCtx
	}
	in := map[string]any{
		"model":    c.ChatModel,
		"messages": msgs,
		"stream":   false,
		"options":  opts,
	}
	if c.KeepAlive != "" {
		in["keep_alive"] = c.KeepAlive
	}
	if len(r.Schema) > 0 {
		in["format"] = r.Schema
	}
	if !c.noThink {
		in["think"] = false // reasoning goes in the answer text (step 1)
	}
	var out struct {
		Message Message `json:"message"`
	}
	err := c.post(ctx, c.BaseURL+"/api/chat", in, &out)
	var apiErr *APIError
	if errors.As(err, &apiErr) && strings.Contains(strings.ToLower(apiErr.Message), "think") {
		c.noThink = true
		delete(in, "think")
		err = c.post(ctx, c.BaseURL+"/api/chat", in, &out)
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(thinkBlock.ReplaceAllString(out.Message.Content, "")), nil
}

// Embed returns one embedding per input text.
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	in := map[string]any{"model": c.EmbedModel, "input": texts, "options": map[string]any{"num_ctx": embedCtx}}
	if c.KeepAlive != "" {
		in["keep_alive"] = c.KeepAlive
	}
	if err := c.post(ctx, c.BaseURL+"/api/embed", in, &out); err != nil {
		return nil, err
	}
	if len(out.Embeddings) != len(texts) {
		return nil, fmt.Errorf("llm: %d embeddings for %d inputs", len(out.Embeddings), len(texts))
	}
	return out.Embeddings, nil
}

// Rerank scores documents against a query with the llama.cpp cross-encoder.
// It returns ErrNoReranker when no reranker is configured.
func (c *Client) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	if c.RerankerURL == "" {
		return nil, ErrNoReranker
	}
	var out struct {
		Results []struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
		} `json:"results"`
	}
	in := map[string]any{"query": query, "documents": docs, "top_n": len(docs)}
	if err := c.post(ctx, c.RerankerURL+"/v1/rerank", in, &out); err != nil {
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

// Models lists the locally available model names.
func (c *Client) Models(ctx context.Context) ([]string, error) {
	var out struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := c.get(ctx, "/api/tags", &out); err != nil {
		return nil, err
	}
	names := make([]string, len(out.Models))
	for i, m := range out.Models {
		names[i] = m.Name
	}
	return names, nil
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("ollama at %s: %w", c.BaseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return &APIError{Status: resp.StatusCode, Message: resp.Status}
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Version returns the Ollama server version ("0.40.11").
func (c *Client) Version(ctx context.Context) (string, error) {
	var out struct {
		Version string `json:"version"`
	}
	err := c.get(ctx, "/api/version", &out)
	return out.Version, err
}

// VersionAtLeast compares dotted versions numerically ("0.40.11" >= "0.40").
func VersionAtLeast(v, min string) bool {
	parse := func(s string) []int {
		s = strings.TrimPrefix(strings.TrimSpace(s), "v")
		s, _, _ = strings.Cut(s, "-")
		var out []int
		for _, p := range strings.Split(s, ".") {
			n := 0
			for _, r := range p {
				if r < '0' || r > '9' {
					break
				}
				n = n*10 + int(r-'0')
			}
			out = append(out, n)
		}
		return out
	}
	a, b := parse(v), parse(min)
	for i := 0; i < len(a) || i < len(b); i++ {
		x, y := 0, 0
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return true
}

// LoadedModel is a model resident in Ollama's memory (GET /api/ps): Size is
// what it takes (weights + KV cache), SizeVRAM the part in GPU/unified memory.
type LoadedModel struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	SizeVRAM int64  `json:"size_vram"`
	Context  int    `json:"context_length"`
}

// GPUShare is the fraction of the model held in fast memory (1 = 100%).
func (m LoadedModel) GPUShare() float64 {
	if m.Size <= 0 {
		return 1
	}
	return float64(m.SizeVRAM) / float64(m.Size)
}

// Loaded lists the models currently in memory.
func (c *Client) Loaded(ctx context.Context) ([]LoadedModel, error) {
	var out struct {
		Models []LoadedModel `json:"models"`
	}
	err := c.get(ctx, "/api/ps", &out)
	return out.Models, err
}

// Warm loads the chat and embedding models with tiny requests, using the
// configured context window, so Loaded reports their real footprint.
func (c *Client) Warm(ctx context.Context) error {
	if _, err := c.Embed(ctx, []string{"warm up"}); err != nil {
		return err
	}
	opts := map[string]any{"num_predict": 1}
	if c.NumCtx > 0 {
		opts["num_ctx"] = c.NumCtx
	}
	in := map[string]any{"model": c.ChatModel, "stream": false, "options": opts,
		"messages": []Message{{Role: "user", Content: "Reply with OK."}}}
	if c.KeepAlive != "" {
		in["keep_alive"] = c.KeepAlive
	}
	var out struct {
		Message Message `json:"message"`
	}
	return c.post(ctx, c.BaseURL+"/api/chat", in, &out)
}

// Footprint is the memory check of documentation §4 ("100% of the layers in
// fast memory") against an optional budget in GB.
type Footprint struct {
	Models  []LoadedModel
	TotalGB float64
	OnCPU   []string // models partly outside GPU/unified memory
	Over    bool     // TotalGB above the budget
}

// MeasureFootprint reads /api/ps for the engine's two models.
func (c *Client) MeasureFootprint(ctx context.Context, budgetGB float64) (Footprint, error) {
	loaded, err := c.Loaded(ctx)
	if err != nil {
		return Footprint{}, err
	}
	var f Footprint
	var total int64
	for _, m := range loaded {
		if !HasModel([]string{m.Name}, c.ChatModel) && !HasModel([]string{m.Name}, c.EmbedModel) {
			continue
		}
		f.Models = append(f.Models, m)
		total += m.Size
		if m.GPUShare() < 0.999 {
			f.OnCPU = append(f.OnCPU, fmt.Sprintf("%s (%.0f%% on CPU)", m.Name, 100*(1-m.GPUShare())))
		}
	}
	f.TotalGB = float64(total) / (1 << 30)
	f.Over = budgetGB > 0 && f.TotalGB > budgetGB
	return f, nil
}

// HasModel reports whether name (with or without ":latest") is installed.
func HasModel(models []string, name string) bool {
	for _, m := range models {
		if m == name || m == name+":latest" || strings.TrimSuffix(m, ":latest") == name {
			return true
		}
	}
	return false
}

// Pull downloads a model through Ollama (blocking).
func (c *Client) Pull(ctx context.Context, model string) error {
	var out struct {
		Status string `json:"status"`
	}
	return c.post(ctx, c.BaseURL+"/api/pull", map[string]any{"model": model, "stream": false}, &out)
}

// TwoStep implements the documentation's anti-hallucination pattern: the
// model first analyzes in free text (better reasoning), then a second call at
// temperature 0 converts the analysis into strict JSON decoded into out.
// It returns the free-text analysis.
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
