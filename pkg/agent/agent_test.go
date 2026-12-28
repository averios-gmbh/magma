package agent

import (
	"context"
	"iter"
	"strings"
	"testing"

	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

// fakeModel answers every request with a fixed text, so the harness can be
// tested without a live language model.
type fakeModel struct{ reply string }

func (f fakeModel) Name() string { return "fake" }

func (f fakeModel) GenerateContent(_ context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{
			Content:      genai.NewContentFromText(f.reply, genai.RoleModel),
			TurnComplete: true,
			FinishReason: genai.FinishReasonStop,
		}, nil)
	}
}

// loopingModel always asks for the same tool call, so the turn loops until the
// step cap ends it.
type loopingModel struct{ calls int }

func (m *loopingModel) Name() string { return "looping" }

func (m *loopingModel) GenerateContent(_ context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		m.calls++
		yield(&model.LLMResponse{
			Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{
				{FunctionCall: &genai.FunctionCall{ID: "call-1", Name: "echo", Args: map[string]any{}}},
			}},
			TurnComplete: true,
		}, nil)
	}
}

func TestRunReturnsTheFinalText(t *testing.T) {
	harness, err := New(Config{
		Name:        "greeter",
		Instruction: "Greet the user.",
		Model:       fakeModel{reply: "hallo"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	out, err := harness.Run(context.Background(), "user-1", "session-1", "hi")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "hallo" {
		t.Fatalf("Run = %q, want %q", out, "hallo")
	}
}

func TestRunRequiresUserAndSession(t *testing.T) {
	harness, err := New(Config{Name: "greeter", Model: fakeModel{reply: "x"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := harness.Run(context.Background(), "", "session", "hi"); err == nil {
		t.Fatal("expected an error for an empty userID")
	}
}

func TestNewRequiresModel(t *testing.T) {
	if _, err := New(Config{Name: "greeter"}); err == nil {
		t.Fatal("expected an error when the model is missing")
	}
}

func TestMCPToolsetRequiresEndpoint(t *testing.T) {
	if _, err := MCPToolset("x", "1.0.0", ""); err == nil {
		t.Fatal("expected an error for a missing endpoint")
	}
}

func TestMCPToolsetBuilds(t *testing.T) {
	// The toolset connects lazily, so building it does not require a server.
	toolset, err := MCPToolset("sales-assistant", "1.0.0", "http://127.0.0.1:8081/mcp/sales")
	if err != nil {
		t.Fatalf("MCPToolset: %v", err)
	}
	if toolset == nil {
		t.Fatal("MCPToolset returned a nil toolset")
	}
}

// TestRunCapsAToolLoop verifies that a model that keeps calling a tool without
// ever finishing is stopped at the step cap instead of running forever.
func TestRunCapsAToolLoop(t *testing.T) {
	echo, err := functiontool.New(functiontool.Config{Name: "echo", Description: "echoes its input"},
		func(adkagent.ToolContext, map[string]any) (map[string]any, error) {
			return map[string]any{"ok": true}, nil
		})
	if err != nil {
		t.Fatalf("build the echo tool: %v", err)
	}

	model := &loopingModel{}
	harness, err := New(Config{
		Name:     "looper",
		Model:    model,
		Tools:    []tool.Tool{echo},
		MaxSteps: 4,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	out, err := harness.Run(context.Background(), "user", "session", "go")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "too many steps") {
		t.Fatalf("Run = %q, want the step-limit note", out)
	}
	// The cap ends the turn shortly after it is reached, not after hundreds of
	// calls.
	if model.calls > 6 {
		t.Fatalf("the model was called %d times, want the cap to stop it", model.calls)
	}
}
