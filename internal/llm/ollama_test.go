package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTwoStepAndEmbed(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		switch r.URL.Path {
		case "/api/chat":
			calls++
			if _, ok := in["think"]; ok && calls == 1 {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":"model does not support thinking"}`))
				return
			}
			if in["format"] != nil {
				w.Write([]byte(`{"message":{"role":"assistant","content":"` + "```json\\n{\\\"category\\\":\\\"ALTA_ADERENCIA\\\",\\\"confidence\\\":0.9}\\n```" + `"}}`))
				return
			}
			w.Write([]byte(`{"message":{"role":"assistant","content":"<think>hmm</think>Strong fit: Swift, SwiftUI."}}`))
		case "/api/embed":
			n := len(in["input"].([]any))
			vecs := make([][]float32, n)
			for i := range vecs {
				vecs[i] = []float32{1, float32(i)}
			}
			json.NewEncoder(w).Encode(map[string]any{"embeddings": vecs})
		case "/api/tags":
			w.Write([]byte(`{"models":[{"name":"qwen3:8b"},{"name":"bge-m3:latest"}]}`))
		case "/v1/rerank":
			w.Write([]byte(`{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`))
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "qwen3:8b", "bge-m3", srv.URL, 5*time.Second)
	ctx := context.Background()

	var out struct {
		Category   string  `json:"category"`
		Confidence float64 `json:"confidence"`
	}
	analysis, err := c.TwoStep(ctx, "sys", "job", json.RawMessage(`{"type":"object"}`), &out)
	if err != nil {
		t.Fatal(err)
	}
	if analysis != "Strong fit: Swift, SwiftUI." || out.Category != "ALTA_ADERENCIA" || out.Confidence != 0.9 {
		t.Errorf("analysis=%q out=%+v", analysis, out)
	}
	if !c.noThink {
		t.Error("think option should be dropped after the model rejected it")
	}

	vecs, err := c.Embed(ctx, []string{"a", "b"})
	if err != nil || len(vecs) != 2 || vecs[1][1] != 1 {
		t.Errorf("embed = %v, %v", vecs, err)
	}
	models, _ := c.Models(ctx)
	if !HasModel(models, "bge-m3") || HasModel(models, "llama3") {
		t.Errorf("models = %v", models)
	}
	scores, err := c.Rerank(ctx, "q", []string{"x", "y"})
	if err != nil || scores[1] != 0.9 {
		t.Errorf("rerank = %v, %v", scores, err)
	}
	if _, err := New(srv.URL, "m", "e", "", time.Second).Rerank(ctx, "q", nil); err != ErrNoReranker {
		t.Errorf("no reranker = %v", err)
	}
	if got := extractJSON("Sure! {\"a\":1} done"); !strings.HasPrefix(got, "{") || !strings.HasSuffix(got, "}") {
		t.Errorf("extractJSON = %q", got)
	}
}

func TestContextKeepAliveVersionAndFootprint(t *testing.T) {
	var chatOpts, embedOpts map[string]any
	var chatKeep, embedKeep any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		switch r.URL.Path {
		case "/api/chat":
			chatOpts, chatKeep = in["options"].(map[string]any), in["keep_alive"]
			w.Write([]byte(`{"message":{"role":"assistant","content":"OK"}}`))
		case "/api/embed":
			embedOpts, embedKeep = in["options"].(map[string]any), in["keep_alive"]
			w.Write([]byte(`{"embeddings":[[1,0]]}`))
		case "/api/version":
			w.Write([]byte(`{"version":"0.40.11"}`))
		case "/api/ps":
			w.Write([]byte(`{"models":[
				{"name":"qwen3:8b","size":7516192768,"size_vram":7516192768,"context_length":8192},
				{"name":"qwen3-embedding:0.6b","size":1073741824,"size_vram":1073741824},
				{"name":"llama3:70b","size":42949672960,"size_vram":0}]}`))
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "qwen3:8b", "qwen3-embedding:0.6b", "", 5*time.Second)
	c.NumCtx, c.KeepAlive = 8192, "5m"
	ctx := context.Background()
	if err := c.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	if chatOpts["num_ctx"] != float64(8192) || chatKeep != "5m" || embedOpts["num_ctx"] != float64(embedCtx) || embedKeep != "5m" {
		t.Errorf("chat options %v keep %v; embed options %v keep %v", chatOpts, chatKeep, embedOpts, embedKeep)
	}
	if v, err := c.Version(ctx); err != nil || v != "0.40.11" || !VersionAtLeast(v, "0.40") {
		t.Errorf("version = %q, %v", v, err)
	}
	for v, want := range map[string]bool{"0.40.0": true, "0.39.9": false, "v0.41": true, "0.4": false, "1.0.0-rc1": true} {
		if VersionAtLeast(v, "0.40") != want {
			t.Errorf("VersionAtLeast(%q, 0.40) != %v", v, want)
		}
	}
	// Only the engine's two models count: 7 GiB + 1 GiB = 8 GiB.
	f, err := c.MeasureFootprint(ctx, 16)
	if err != nil || len(f.Models) != 2 || f.TotalGB != 8 || f.Over || len(f.OnCPU) != 0 {
		t.Errorf("footprint = %+v, %v", f, err)
	}
	if f, _ := c.MeasureFootprint(ctx, 6); !f.Over {
		t.Errorf("8 GiB must exceed a 6 GB budget: %+v", f)
	}
}

func TestFootprintFlagsCPUOffload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"models":[{"name":"qwen3:14b","size":12884901888,"size_vram":10737418240}]}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "qwen3:14b", "qwen3-embedding:0.6b", "", 5*time.Second)
	f, err := c.MeasureFootprint(context.Background(), 16)
	if err != nil || len(f.OnCPU) != 1 || !strings.Contains(f.OnCPU[0], "17% on CPU") {
		t.Errorf("footprint = %+v, %v", f, err)
	}
}
