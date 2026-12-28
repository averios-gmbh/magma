package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	agent "github.com/averios-gmbh/magma/pkg/agent"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// testModel builds a tracked model pointed at the test server, wiring the
// usage transport the same way buildModel does for the openai provider.
func testModel(t *testing.T, srv *httptest.Server) model.LLM {
	t.Helper()
	return trackUsage(agent.OpenAIModel(agent.OpenAIConfig{
		BaseURL: srv.URL,
		Model:   "test-model",
		HTTPClient: &http.Client{
			Transport: usageTransport{},
		},
	}))
}

func testRequest() *model.LLMRequest {
	return &model.LLMRequest{
		Contents: []*genai.Content{genai.NewContentFromText("hi", genai.RoleUser)},
	}
}

func TestTrackUsageAttachesUsageMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":120,"completion_tokens":7,"total_tokens":127}}`))
	}))
	defer srv.Close()

	m := testModel(t, srv)
	for resp, err := range m.GenerateContent(context.Background(), testRequest(), false) {
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if resp.UsageMetadata == nil {
			t.Fatal("usage metadata missing on the response")
		}
		if got := resp.UsageMetadata.PromptTokenCount; got != 120 {
			t.Errorf("prompt tokens = %d, want 120", got)
		}
		if got := resp.UsageMetadata.CandidatesTokenCount; got != 7 {
			t.Errorf("completion tokens = %d, want 7", got)
		}
		if got := resp.UsageMetadata.TotalTokenCount; got != 127 {
			t.Errorf("total tokens = %d, want 127", got)
		}
		if text := resp.Content.Parts[0].Text; text != "hi" {
			t.Errorf("text = %q, want %q", text, "hi")
		}
	}
}

func TestTrackUsageWithoutUsageBlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	m := testModel(t, srv)
	for resp, err := range m.GenerateContent(context.Background(), testRequest(), false) {
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if resp.UsageMetadata != nil {
			t.Errorf("usage metadata = %v, want nil for a response without usage", resp.UsageMetadata)
		}
	}
}

func TestTrackUsageTotalDefaultsToSum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":50,"completion_tokens":5}}`))
	}))
	defer srv.Close()

	m := testModel(t, srv)
	for resp, err := range m.GenerateContent(context.Background(), testRequest(), false) {
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if resp.UsageMetadata == nil {
			t.Fatal("usage metadata missing")
		}
		if got := resp.UsageMetadata.TotalTokenCount; got != 55 {
			t.Errorf("total tokens = %d, want 55 (prompt + completion)", got)
		}
	}
}

// TestTrackUsageConcurrentCalls checks that two turns running at the same time
// get their own counts: the sink travels through the request context, not a
// shared field.
func TestTrackUsageConcurrentCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		// The call whose last message says "b" answers with 20 completion
		// tokens, the other one with 10.
		completion := 10
		if n := len(req.Messages); n > 0 && req.Messages[n-1].Content == "b" {
			completion = 20
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":100,"completion_tokens":%d,"total_tokens":%d}}`,
			completion, 100+completion)
	}))
	defer srv.Close()

	m := testModel(t, srv)
	type result struct {
		completion int32
		err        error
	}
	results := make(chan result, 2)
	for _, prompt := range []string{"a", "b"} {
		go func(prompt string) {
			req := &model.LLMRequest{
				Contents: []*genai.Content{genai.NewContentFromText(prompt, genai.RoleUser)},
			}
			for resp, err := range m.GenerateContent(context.Background(), req, false) {
				if err != nil {
					results <- result{err: err}
					return
				}
				if resp.UsageMetadata != nil {
					results <- result{completion: resp.UsageMetadata.CandidatesTokenCount}
				}
			}
		}(prompt)
	}
	seen := map[int32]bool{}
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Fatalf("generate: %v", r.err)
		}
		seen[r.completion] = true
	}
	if !seen[10] || !seen[20] {
		t.Errorf("concurrent calls mixed up: completions seen = %v, want 10 and 20", seen)
	}
}
