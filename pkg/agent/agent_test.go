package agent

import (
	"context"
	"errors"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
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

// stepModel asks for a tool call for its first toolCalls requests and answers
// with a fixed text afterwards; it records the system instruction of every
// request, so a test can watch what the harness sends the model.
type stepModel struct {
	calls        int
	toolCalls    int
	instructions []string
}

func (m *stepModel) Name() string { return "steps" }

func (m *stepModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	m.calls++
	m.instructions = append(m.instructions, instructionText(req))
	call := m.calls
	if call <= m.toolCalls {
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(&model.LLMResponse{
				Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{
					{FunctionCall: &genai.FunctionCall{ID: "call-1", Name: "echo", Args: map[string]any{}}},
				}},
				TurnComplete: true,
			}, nil)
		}
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{
			Content:      genai.NewContentFromText("done", genai.RoleModel),
			TurnComplete: true,
			FinishReason: genai.FinishReasonStop,
		}, nil)
	}
}

// instructionText joins the parts of a request's system instruction.
func instructionText(req *model.LLMRequest) string {
	if req == nil || req.Config == nil || req.Config.SystemInstruction == nil {
		return ""
	}
	var text strings.Builder
	for _, part := range req.Config.SystemInstruction.Parts {
		if part != nil {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

// echoTool is the tool the step tests call: it answers anything.
func echoTool(t *testing.T) tool.Tool {
	t.Helper()
	echo, err := functiontool.New(functiontool.Config{Name: "echo", Description: "echoes its input"},
		func(adkagent.ToolContext, map[string]any) (map[string]any, error) {
			return map[string]any{"ok": true}, nil
		})
	if err != nil {
		t.Fatalf("build the echo tool: %v", err)
	}
	return echo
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
	toolset, err := MCPToolset("demo", "1.0.0", "http://127.0.0.1:8081/mcp/sales")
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
	if !strings.Contains(out, "continue") {
		t.Fatalf("Run = %q, want the note to offer continuing", out)
	}
	// The cap ends the turn shortly after it is reached, not after hundreds of
	// calls.
	if model.calls > 6 {
		t.Fatalf("the model was called %d times, want the cap to stop it", model.calls)
	}
}

// TestLastStepCarriesTheContinueNudge verifies that the last model call a turn
// is allowed to make is told the turn ends after its reply: the instruction
// carries the nudge, and the model's answer ends the turn.
func TestLastStepCarriesTheContinueNudge(t *testing.T) {
	model := &stepModel{toolCalls: 1}
	harness, err := New(Config{
		Name:     "nudge",
		Model:    model,
		Tools:    []tool.Tool{echoTool(t)},
		MaxSteps: 2,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	out, err := harness.Run(context.Background(), "user", "session", "go")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "done" {
		t.Fatalf("Run = %q, want the answer of the nudged last call", out)
	}
	if len(model.instructions) != 2 {
		t.Fatalf("the model saw %d requests, want 2", len(model.instructions))
	}
	if strings.Contains(model.instructions[0], "whether to continue") {
		t.Fatal("the first call carries the nudge, want it on the last call alone")
	}
	if !strings.Contains(model.instructions[1], "whether to continue") {
		t.Fatalf("the last call does not carry the nudge: %q", model.instructions[1])
	}
}

// TestTheNudgeDoesNotLeakIntoTheNextTurn verifies that the nudge lives on the
// one request it was added to: a later turn in the same session is built
// fresh, and its calls carry no nudge.
func TestTheNudgeDoesNotLeakIntoTheNextTurn(t *testing.T) {
	model := &stepModel{toolCalls: 1}
	harness, err := New(Config{
		Name:     "nudge",
		Model:    model,
		Tools:    []tool.Tool{echoTool(t)},
		MaxSteps: 2,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Turn one: the tool call, then the nudged last call answers.
	if _, err := harness.Run(context.Background(), "user", "session", "go"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Turn two: the model answers at once (its tool calls are spent), and the
	// fresh turn's first call must carry no nudge of the turn before.
	if _, err := harness.Run(context.Background(), "user", "session", "again"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(model.instructions) != 3 {
		t.Fatalf("the model saw %d requests, want 3", len(model.instructions))
	}
	if strings.Contains(model.instructions[2], "whether to continue") {
		t.Fatalf("the second turn carries the nudge of the first: %q", model.instructions[2])
	}
}

// TestRenameKeepsTheNameForAStoreWithoutTitles verifies that a conversation
// can be renamed even when the session store carries no titles: the harness
// keeps the name, and the listing shows it in place of the title derived
// from the first turn.
func TestRenameKeepsTheNameForAStoreWithoutTitles(t *testing.T) {
	harness, err := New(Config{
		Name:  "greeter",
		Model: fakeModel{reply: "hallo"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if _, err := harness.Run(ctx, "user-1", "session-1", "the first message"); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// Before the rename, the title is the first turn's text.
	summaries, err := harness.Sessions(ctx, "user-1")
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(summaries) != 1 || summaries[0].Title != "the first message" {
		t.Fatalf("Sessions = %+v, want the derived title", summaries)
	}

	if err := harness.Rename(ctx, "user-1", "session-1", " My conversation "); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	summaries, err = harness.Sessions(ctx, "user-1")
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(summaries) != 1 || summaries[0].Title != "My conversation" {
		t.Fatalf("Sessions = %+v, want the trimmed renamed title", summaries)
	}

	// The name survives further turns.
	if _, err := harness.Run(ctx, "user-1", "session-1", "another turn"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	summaries, err = harness.Sessions(ctx, "user-1")
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(summaries) != 1 || summaries[0].Title != "My conversation" {
		t.Fatalf("Sessions = %+v, want the name to survive", summaries)
	}
}

// TestRenameRequiresTheConversation verifies that renaming reports a
// conversation the service does not know, and refuses an empty name.
func TestRenameRequiresTheConversation(t *testing.T) {
	harness, err := New(Config{Name: "greeter", Model: fakeModel{reply: "x"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	if err := harness.Rename(ctx, "user-1", "missing", "a name"); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("Rename = %v, want ErrNotFound", err)
	}
	if _, err := harness.Run(ctx, "user-1", "session-1", "hi"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := harness.Rename(ctx, "user-1", "session-1", "   "); err == nil {
		t.Fatal("expected an error for an empty title")
	}
	if err := harness.Rename(ctx, "user-1", "session-1", "named"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if err := harness.Delete(ctx, "user-1", "session-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	summaries, err := harness.Sessions(ctx, "user-1")
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(summaries) != 0 {
		t.Fatalf("Sessions = %+v, want the conversation gone", summaries)
	}
}

// titledStore is a session store that carries titles: it wraps the in-memory
// service and remembers the names it is given.
type titledStore struct {
	session.Service
	mu     sync.Mutex
	titles map[string]string
}

func (s *titledStore) Summaries(_ context.Context, _, _ string) ([]SessionSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	title, ok := s.titles["session-1"]
	if !ok {
		return []SessionSummary{}, nil
	}
	return []SessionSummary{{ID: "session-1", Title: title, UpdatedAt: time.Now()}}, nil
}

func (s *titledStore) SetTitle(_ context.Context, _, _, sessionID, title string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.titles[sessionID] = title
	return nil
}

// TestRenameGoesToAStoreThatCarriesTitles verifies that a store with titles
// keeps the name itself: the harness hands it over, and the listing comes
// back from the store.
func TestRenameGoesToAStoreThatCarriesTitles(t *testing.T) {
	store := &titledStore{Service: session.InMemoryService(), titles: map[string]string{}}
	harness, err := New(Config{
		Name:           "greeter",
		Model:          fakeModel{reply: "x"},
		SessionService: store,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if _, err := harness.Run(ctx, "user-1", "session-1", "hi"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := harness.Rename(ctx, "user-1", "session-1", "Named"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	store.mu.Lock()
	stored := store.titles["session-1"]
	store.mu.Unlock()
	if stored != "Named" {
		t.Fatalf("the store holds %q, want the name it was given", stored)
	}
	summaries, err := harness.Sessions(ctx, "user-1")
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(summaries) != 1 || summaries[0].Title != "Named" {
		t.Fatalf("Sessions = %+v, want the stored name", summaries)
	}
}
