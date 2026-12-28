package agent

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func collect(t *testing.T, seq iter.Seq2[*model.LLMResponse, error]) *model.LLMResponse {
	t.Helper()
	var out *model.LLMResponse
	for response, err := range seq {
		if err != nil {
			t.Fatalf("GenerateContent: %v", err)
		}
		out = response
	}
	if out == nil {
		t.Fatal("no response was yielded")
	}
	return out
}

// fakeEndpoint records the request body and answers with the given JSON.
func fakeEndpoint(t *testing.T, reply map[string]any, capture *map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %q, want /chat/completions", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer key" {
			t.Errorf("Authorization = %q, want Bearer key", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if capture != nil {
			*capture = body
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
}

func TestOpenAIModelText(t *testing.T) {
	var captured map[string]any
	server := fakeEndpoint(t, map[string]any{
		"choices": []any{map[string]any{
			"message":       map[string]any{"role": "assistant", "content": "hallo"},
			"finish_reason": "stop",
		}},
	}, &captured)
	defer server.Close()

	m := OpenAIModel(OpenAIConfig{BaseURL: server.URL, APIKey: "key", Model: "test/model"})
	response := collect(t, m.GenerateContent(context.Background(), &model.LLMRequest{
		Contents: []*genai.Content{{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "hi"}}}},
		Config: &genai.GenerateContentConfig{
			SystemInstruction: genai.NewContentFromText("be nice", "system"),
			Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{
				Name:        "get_x",
				Description: "reads x",
				Parameters: &genai.Schema{
					Type:       genai.TypeObject,
					Properties: map[string]*genai.Schema{"id": {Type: genai.TypeString}},
					Required:   []string{"id"},
				},
			}}}},
		},
	}, false))

	if got := response.Content.Parts[0].Text; got != "hallo" {
		t.Fatalf("text = %q, want hallo", got)
	}
	messages := captured["messages"].([]any)
	if first := messages[0].(map[string]any); first["role"] != "system" || first["content"] != "be nice" {
		t.Fatalf("system message = %v", first)
	}
	if second := messages[1].(map[string]any); second["role"] != "user" || second["content"] != "hi" {
		t.Fatalf("user message = %v", second)
	}
	tools := captured["tools"].([]any)
	if name := tools[0].(map[string]any)["function"].(map[string]any)["name"]; name != "get_x" {
		t.Fatalf("tool name = %v", name)
	}
}

func TestOpenAIModelToolCall(t *testing.T) {
	server := fakeEndpoint(t, map[string]any{
		"choices": []any{map[string]any{
			"message": map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "call_1", "type": "function",
				"function": map[string]any{"name": "get_x", "arguments": `{"id":"7"}`},
			}}},
			"finish_reason": "tool_calls",
		}},
	}, nil)
	defer server.Close()

	m := OpenAIModel(OpenAIConfig{BaseURL: server.URL, APIKey: "key", Model: "test/model"})
	response := collect(t, m.GenerateContent(context.Background(), &model.LLMRequest{
		Contents: []*genai.Content{{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "hi"}}}},
	}, false))

	call := response.Content.Parts[0].FunctionCall
	if call == nil || call.ID != "call_1" || call.Name != "get_x" {
		t.Fatalf("function call = %+v", call)
	}
	if call.Args["id"] != "7" {
		t.Fatalf("args = %v", call.Args)
	}
}

func TestOpenAIModelReadsTheKeyFromEnv(t *testing.T) {
	t.Setenv("MY_AGENT_KEY", "env-key")
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
		})
	}))
	defer server.Close()

	m := OpenAIModel(OpenAIConfig{BaseURL: server.URL, APIKeyEnv: "MY_AGENT_KEY", Model: "m"})
	collect(t, m.GenerateContent(context.Background(), &model.LLMRequest{
		Contents: []*genai.Content{{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "hi"}}}},
	}, false))

	if authorization != "Bearer env-key" {
		t.Fatalf("Authorization = %q, want %q", authorization, "Bearer env-key")
	}
}

func TestOpenAIModelMapsFunctionResponsesToToolMessages(t *testing.T) {
	var captured map[string]any
	server := fakeEndpoint(t, map[string]any{
		"choices": []any{map[string]any{
			"message":       map[string]any{"role": "assistant", "content": "done"},
			"finish_reason": "stop",
		}},
	}, &captured)
	defer server.Close()

	m := OpenAIModel(OpenAIConfig{BaseURL: server.URL, APIKey: "key", Model: "test/model"})
	collect(t, m.GenerateContent(context.Background(), &model.LLMRequest{
		Contents: []*genai.Content{
			{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "call_1", Name: "get_x", Args: map[string]any{"id": "7"}}}}},
			{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "call_1", Name: "get_x", Response: map[string]any{"value": "42"}}}}},
		},
	}, false))

	messages := captured["messages"].([]any)
	assistant := messages[0].(map[string]any)
	if assistant["role"] != "assistant" || assistant["tool_calls"] == nil {
		t.Fatalf("assistant message = %v", assistant)
	}
	if id := assistant["tool_calls"].([]any)[0].(map[string]any)["id"]; id != "call_1" {
		t.Fatalf("tool call id = %v", id)
	}
	reply := messages[1].(map[string]any)
	if reply["role"] != "tool" || reply["tool_call_id"] != "call_1" {
		t.Fatalf("tool message = %v", reply)
	}
}
