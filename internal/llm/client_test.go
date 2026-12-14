package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeServer is an OpenAI-compatible server (oMLX) that fails the test on any
// Ollama route, so no code path can fall back to /api/*.
func fakeServer(t *testing.T, routes map[string]http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			t.Errorf("Ollama route called: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		h, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func decodeBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		t.Fatalf("request body: %v", err)
	}
	return m
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func chatReply(content string) map[string]any {
	return map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": content}}}}
}

func newTestClient(url string) *Client {
	c := New(url, "gemma-4-26b-a4b-it-4bit", "Qwen3-Embedding-0.6B-8bit", "", 5*time.Second)
	c.APIKey = func(context.Context) (string, error) { return "k-123", nil }
	return c
}

func TestChatSendsTheOpenAIRequest(t *testing.T) {
	srv := fakeServer(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != "Bearer k-123" {
				t.Errorf("Authorization = %q", got)
			}
			b := decodeBody(t, r)
			want := map[string]any{
				"model": "gemma-4-26b-a4b-it-4bit",
				"messages": []any{
					map[string]any{"role": "system", "content": "be brief"},
					map[string]any{"role": "user", "content": "hello"},
				},
				"temperature":     0.2,
				"stream":          false,
				"enable_thinking": false,
			}
			if !reflect.DeepEqual(b, want) {
				t.Errorf("body = %v\nwant  %v", b, want)
			}
			reply(w, chatReply("<think>hidden</think>\n answer \n"))
		},
	})
	got, err := newTestClient(srv.URL).Chat(context.Background(), ChatRequest{System: "be brief", Prompt: "hello", Temperature: 0.2})
	if err != nil {
		t.Fatal(err)
	}
	if got != "answer" {
		t.Errorf("Chat = %q, want the answer without the think block", got)
	}
}

func TestTwoStepAsksForTheJSONSchemaInStepTwo(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"category":{"type":"string"}},"required":["category"]}`)
	calls := 0
	srv := fakeServer(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			calls++
			b := decodeBody(t, r)
			switch calls {
			case 1:
				if _, ok := b["response_format"]; ok {
					t.Error("step 1 (free-text analysis) must not constrain the output")
				}
				reply(w, chatReply("The candidate covers Go and SQL."))
			case 2:
				if b["temperature"] != 0.0 {
					t.Errorf("step 2 temperature = %v, want 0", b["temperature"])
				}
				rf, _ := b["response_format"].(map[string]any)
				js, _ := rf["json_schema"].(map[string]any)
				if rf["type"] != "json_schema" || js["strict"] != true || js["name"] == "" {
					t.Errorf("response_format = %v", rf)
				}
				var wantSchema any
				json.Unmarshal(schema, &wantSchema)
				if !reflect.DeepEqual(js["schema"], wantSchema) {
					t.Errorf("schema = %v, want %s", js["schema"], schema)
				}
				reply(w, chatReply("```json\n{\"category\":\"ALTA_ADERENCIA\"}\n```"))
			default:
				t.Errorf("call %d: TwoStep makes two calls", calls)
			}
		},
	})
	var out struct {
		Category string `json:"category"`
	}
	analysis, err := newTestClient(srv.URL).TwoStep(context.Background(), "audit", "job + cv", schema, &out)
	if err != nil {
		t.Fatal(err)
	}
	if analysis != "The candidate covers Go and SQL." || out.Category != "ALTA_ADERENCIA" {
		t.Errorf("analysis = %q, out = %+v", analysis, out)
	}
}

func TestEmbedKeepsTheInputOrder(t *testing.T) {
	srv := fakeServer(t, map[string]http.HandlerFunc{
		"POST /v1/embeddings": func(w http.ResponseWriter, r *http.Request) {
			b := decodeBody(t, r)
			if b["model"] != "Qwen3-Embedding-0.6B-8bit" || !reflect.DeepEqual(b["input"], []any{"a", "b"}) {
				t.Errorf("body = %v", b)
			}
			reply(w, map[string]any{"data": []any{
				map[string]any{"index": 1, "embedding": []float32{2, 2}},
				map[string]any{"index": 0, "embedding": []float32{1, 1}},
			}})
		},
	})
	got, err := newTestClient(srv.URL).Embed(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, [][]float32{{1, 1}, {2, 2}}) {
		t.Errorf("Embed = %v, want the vectors in input order", got)
	}
}

func TestRerankScoresEachDocument(t *testing.T) {
	srv := fakeServer(t, map[string]http.HandlerFunc{
		"POST /v1/rerank": func(w http.ResponseWriter, r *http.Request) {
			b := decodeBody(t, r)
			want := map[string]any{"model": "bge-reranker-v2-m3", "query": "go dev", "documents": []any{"x", "y"}, "top_n": 2.0}
			if !reflect.DeepEqual(b, want) {
				t.Errorf("body = %v\nwant  %v", b, want)
			}
			reply(w, map[string]any{"results": []any{
				map[string]any{"index": 1, "relevance_score": 0.9},
				map[string]any{"index": 0, "relevance_score": 0.1},
			}})
		},
	})
	c := newTestClient(srv.URL)
	c.RerankerModel = "bge-reranker-v2-m3"
	got, err := c.Rerank(context.Background(), "go dev", []string{"x", "y"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []float64{0.1, 0.9}) {
		t.Errorf("Rerank = %v", got)
	}
}

func TestRerankWithoutModelMakesNoRequest(t *testing.T) {
	srv := fakeServer(t, nil)
	if _, err := newTestClient(srv.URL).Rerank(context.Background(), "q", []string{"d"}); !errors.Is(err, ErrNoReranker) {
		t.Errorf("err = %v, want ErrNoReranker", err)
	}
}

func TestModelsListsTheServedIDs(t *testing.T) {
	srv := fakeServer(t, map[string]http.HandlerFunc{
		"GET /v1/models": func(w http.ResponseWriter, r *http.Request) {
			reply(w, map[string]any{"object": "list", "data": []any{
				map[string]any{"id": "gemma-4-26b-a4b-it-4bit", "object": "model"},
				map[string]any{"id": "Qwen3-Embedding-0.6B-8bit", "object": "model"},
			}})
		},
	})
	got, err := newTestClient(srv.URL).Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"gemma-4-26b-a4b-it-4bit", "Qwen3-Embedding-0.6B-8bit"}) {
		t.Errorf("Models = %v", got)
	}
}

func TestMemoryReadsTheModelStatus(t *testing.T) {
	srv := fakeServer(t, map[string]http.HandlerFunc{
		"GET /v1/models/status": func(w http.ResponseWriter, r *http.Request) {
			reply(w, map[string]any{
				"final_ceiling":        19113000000,
				"current_model_memory": 16000000000,
				"models": []any{
					map[string]any{"id": "gemma-4-26b-a4b-it-4bit", "loaded": true, "actual_size": 15340000000, "max_context_window": 32768},
					map[string]any{"id": "other", "loaded": false, "actual_size": 0, "max_context_window": nil},
				},
			})
		},
	})
	m, err := newTestClient(srv.URL).Memory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := Memory{CeilingBytes: 19113000000, UsedBytes: 16000000000, Models: []ServedModel{
		{ID: "gemma-4-26b-a4b-it-4bit", Loaded: true, Bytes: 15340000000, ContextWindow: 32768},
		{ID: "other"},
	}}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("Memory = %+v\nwant     %+v", m, want)
	}
}

func TestWithoutAKeyNoAuthorizationIsSent(t *testing.T) {
	srv := fakeServer(t, map[string]http.HandlerFunc{
		"GET /v1/models": func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("Authorization = %q, want none", got)
			}
			reply(w, map[string]any{"data": []any{}})
		},
	})
	c := New(srv.URL, "m", "e", "", time.Second)
	if _, err := c.Models(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAKeyLookupErrorFailsBeforeAnyRequest(t *testing.T) {
	srv := fakeServer(t, nil)
	c := newTestClient(srv.URL)
	c.APIKey = func(context.Context) (string, error) { return "", errors.New("llm.api_key_command: exit status 44") }
	_, err := c.Chat(context.Background(), ChatRequest{Prompt: "hi"})
	if err == nil || !strings.Contains(err.Error(), "api_key_command") {
		t.Errorf("err = %v, want the key lookup error", err)
	}
}

func TestUnauthorizedNamesTheKey(t *testing.T) {
	srv := fakeServer(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusUnauthorized)
			reply(w, map[string]any{"detail": "Invalid API key"})
		},
	})
	_, err := newTestClient(srv.URL).Chat(context.Background(), ChatRequest{Prompt: "hi"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("err = %v, want an APIError 401", err)
	}
	if !strings.Contains(err.Error(), "Invalid API key") || !strings.Contains(err.Error(), "llm.api_key_command") {
		t.Errorf("err = %v, want the server message and the setting to fix", err)
	}
}

func TestNoChoicesIsAnError(t *testing.T) {
	srv := fakeServer(t, map[string]http.HandlerFunc{
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) { reply(w, map[string]any{"choices": []any{}}) },
	})
	if _, err := newTestClient(srv.URL).Chat(context.Background(), ChatRequest{Prompt: "hi"}); err == nil {
		t.Error("an answer without choices must fail")
	}
}

func TestWarmLoadsBothModels(t *testing.T) {
	var order []string
	srv := fakeServer(t, map[string]http.HandlerFunc{
		"POST /v1/embeddings": func(w http.ResponseWriter, r *http.Request) {
			order = append(order, "embed")
			reply(w, map[string]any{"data": []any{map[string]any{"index": 0, "embedding": []float32{1}}}})
		},
		"POST /v1/chat/completions": func(w http.ResponseWriter, r *http.Request) {
			order = append(order, "chat")
			if b := decodeBody(t, r); b["max_tokens"] != 1.0 || b["model"] != "gemma-4-26b-a4b-it-4bit" {
				t.Errorf("warm-up chat body = %v", b)
			}
			reply(w, chatReply("OK"))
		},
	})
	if err := newTestClient(srv.URL).Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(order, []string{"embed", "chat"}) {
		t.Errorf("calls = %v", order)
	}
}
