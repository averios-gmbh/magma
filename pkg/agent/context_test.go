package agent

import (
	"context"
	"iter"
	"strings"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

/* ------------------------------ test helpers ------------------------------ */

func userText(text string) *genai.Content {
	return &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: text}}}
}

func modelText(text string) *genai.Content {
	return &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: text}}}
}

func modelCall(id, name string, args map[string]any) *genai.Content {
	return &genai.Content{Role: genai.RoleModel,
		Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: id, Name: name, Args: args}}}}
}

func toolResult(id, name string, response map[string]any) *genai.Content {
	return &genai.Content{Role: genai.RoleUser,
		Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: id, Name: name, Response: response}}}}
}

// recordingModel answers every request with a fixed text and remembers what
// the request carried: its conversation tokens and its text.
type recordingModel struct {
	estimates []int
	texts     []string
}

func (m *recordingModel) Name() string { return "recording" }

func (m *recordingModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	total := 0
	var text strings.Builder
	for _, content := range req.Contents {
		total += contentTokens(content)
		for _, part := range content.Parts {
			if part != nil && part.Text != "" {
				text.WriteString(part.Text)
			}
		}
	}
	m.estimates = append(m.estimates, total)
	m.texts = append(m.texts, text.String())

	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{
			Content:      genai.NewContentFromText("short reply", genai.RoleModel),
			TurnComplete: true,
			FinishReason: genai.FinishReasonStop,
		}, nil)
	}
}

/* --------------------------------- tests --------------------------------- */

func TestTextTokensApproximates(t *testing.T) {
	if got := textTokens("abcd"); got != 1 {
		t.Errorf("four ascii characters: got %d tokens, want 1", got)
	}
	if got := textTokens(strings.Repeat("a", 8)); got != 2 {
		t.Errorf("eight ascii characters: got %d tokens, want 2", got)
	}
	if got := textTokens("你好世界"); got != 4 {
		t.Errorf("four CJK characters: got %d tokens, want 4", got)
	}
	if got := textTokens("你好abcd"); got != 3 {
		t.Errorf("mixed text: got %d tokens, want 3", got)
	}
}

func TestIsTurnBoundary(t *testing.T) {
	if !isTurnBoundary(userText("a question")) {
		t.Error("a user message of text should be a turn boundary")
	}
	if isTurnBoundary(modelText("an answer")) {
		t.Error("a model turn should not be a boundary")
	}
	if isTurnBoundary(toolResult("call-1", "shell", map[string]any{"output": "x"})) {
		t.Error("a tool result rides on the user role but is not a boundary")
	}
	if isTurnBoundary(modelCall("call-1", "shell", nil)) {
		t.Error("a model call should not be a boundary")
	}
}

func TestCapValueCopiesAlongTheChangedPath(t *testing.T) {
	original := map[string]any{
		"short": "fine",
		"long":  strings.Repeat("x", 5000),
		"nested": map[string]any{
			"deep": strings.Repeat("y", 4100),
		},
		"list": []any{strings.Repeat("z", 4001)},
	}

	capped, changed := capValue(original, 4000)
	if !changed {
		t.Fatal("a long string should have been capped")
	}
	got, ok := capped.(map[string]any)
	if !ok {
		t.Fatalf("the capped value is a %T, want a map", capped)
	}
	if got["short"] != "fine" {
		t.Error("the short string should be untouched")
	}
	for _, key := range []string{"long"} {
		runes := []rune(got[key].(string))
		if !strings.HasSuffix(got[key].(string), "… (truncated)") || len(runes) != 4014 {
			t.Errorf("the %q string: got %d runes ending %q, want 4014 runes with the marker",
				key, len(runes), string(runes[len(runes)-3:]))
		}
	}
	deep := got["nested"].(map[string]any)["deep"].(string)
	if !strings.HasSuffix(deep, "… (truncated)") {
		t.Error("the nested string should be capped")
	}
	listed := got["list"].([]any)[0].(string)
	if !strings.HasSuffix(listed, "… (truncated)") {
		t.Error("the string in the list should be capped")
	}

	// The session stores the original; the cap must not have touched it.
	if len([]rune(original["long"].(string))) != 5000 {
		t.Error("the original long string was modified in place")
	}
	if len([]rune(original["nested"].(map[string]any)["deep"].(string))) != 4100 {
		t.Error("the original nested string was modified in place")
	}
	if len([]rune(original["list"].([]any)[0].(string))) != 4001 {
		t.Error("the original list string was modified in place")
	}
}

func TestCapValueLeavesShortValuesAlone(t *testing.T) {
	original := map[string]any{"a": "b", "c": []any{"d"}}
	capped, changed := capValue(original, 4000)
	if changed {
		t.Error("a value without a long string should not be reported as changed")
	}
	got, ok := capped.(map[string]any)
	if !ok || len(got) != 2 {
		t.Fatalf("the unchanged value should come back as it is, got %v", capped)
	}
}

func TestCapContentKeepsTheStoredEventWhole(t *testing.T) {
	payload := map[string]any{"output": strings.Repeat("x", 5000)}
	part := &genai.Part{FunctionResponse: &genai.FunctionResponse{ID: "call-1", Name: "shell", Response: payload}}
	content := &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{part}}

	capped := capContent(content, 4000)
	if capped == content {
		t.Fatal("a content with a long payload should come back as a copy")
	}
	cappedPart := capped.Parts[0].FunctionResponse
	if !strings.HasSuffix(cappedPart.Response["output"].(string), "… (truncated)") {
		t.Error("the capped content should carry the truncated payload")
	}
	if len([]rune(payload["output"].(string))) != 5000 {
		t.Error("the stored payload was modified in place")
	}

	// A content without a long string comes back as the same instance.
	plain := userText("hi")
	if again := capContent(plain, 4000); again != plain {
		t.Error("a content without a long string should not be copied")
	}
}

func TestTrimmerLeavesAFittingRequestAlone(t *testing.T) {
	contents := []*genai.Content{
		userText("a question"),
		modelText("an answer"),
		userText("another question"),
	}
	req := &model.LLMRequest{Contents: contents}

	if _, err := (contextTrimmer{budget: 1000}).beforeModel(nil, req); err != nil {
		t.Fatalf("beforeModel: %v", err)
	}
	if len(req.Contents) != 3 || req.Contents[0] != contents[0] {
		t.Errorf("a request within the budget should be untouched, got %d contents", len(req.Contents))
	}
}

func TestTrimmerDropsTheOldestTurnsAtBoundaries(t *testing.T) {
	first := userText(strings.Repeat("a", 2000))
	second := userText(strings.Repeat("b", 2000))
	last := userText("final question")
	contents := []*genai.Content{
		first,
		modelText("ok"),
		second,
		modelText("ok"),
		last,
	}
	req := &model.LLMRequest{Contents: contents}

	// A budget for one turn only: the two long turns cannot both stay.
	if _, err := (contextTrimmer{budget: 10}).beforeModel(nil, req); err != nil {
		t.Fatalf("beforeModel: %v", err)
	}
	if len(req.Contents) != 1 || req.Contents[0] != last {
		t.Fatalf("want the request cut to the newest turn, got %d contents", len(req.Contents))
	}
	if !isTurnBoundary(req.Contents[0]) {
		t.Error("the kept history should start at a turn boundary")
	}

	// A budget for the whole request: nothing is dropped.
	req.Contents = contents
	if _, err := (contextTrimmer{budget: 2000}).beforeModel(nil, req); err != nil {
		t.Fatalf("beforeModel: %v", err)
	}
	if len(req.Contents) != 5 || req.Contents[0] != first {
		t.Errorf("a request within the budget should be untouched, got %d contents", len(req.Contents))
	}
}

func TestTrimmerNeverOrphansAToolResult(t *testing.T) {
	contents := []*genai.Content{
		userText(strings.Repeat("a", 2000)),
		modelCall("call-1", "shell", map[string]any{"command": "ls"}),
		toolResult("call-1", "shell", map[string]any{"output": strings.Repeat("x", 100)}),
		modelText("done"),
		userText("next question"),
		modelCall("call-2", "python", map[string]any{"code": "print(1)"}),
		toolResult("call-2", "python", map[string]any{"output": "1"}),
		modelText("answer"),
	}
	req := &model.LLMRequest{Contents: contents}

	// A budget that fits the newest turn but not the whole history.
	if _, err := (contextTrimmer{budget: 100}).beforeModel(nil, req); err != nil {
		t.Fatalf("beforeModel: %v", err)
	}
	if len(req.Contents) == len(contents) {
		t.Fatal("the request should have been trimmed")
	}
	if !isTurnBoundary(req.Contents[0]) {
		t.Errorf("the kept history should start at a turn boundary, got role %q", req.Contents[0].Role)
	}

	// Every kept tool result must have its call in the kept window.
	calls := map[string]bool{}
	orphans := 0
	for _, content := range req.Contents {
		for _, part := range content.Parts {
			if part == nil {
				continue
			}
			if part.FunctionCall != nil {
				calls[part.FunctionCall.ID] = true
			}
			if part.FunctionResponse != nil && !calls[part.FunctionResponse.ID] {
				orphans++
			}
		}
	}
	if orphans > 0 {
		t.Errorf("%d kept tool results lost their call", orphans)
	}
	// The newest turn is whole: its call and its result are both kept.
	if !calls["call-2"] {
		t.Error("the newest turn's tool call should be kept")
	}
}

func TestTrimmerCapsPayloadsBeforeDroppingTurns(t *testing.T) {
	payload := map[string]any{"output": strings.Repeat("x", 20000)}
	contents := []*genai.Content{
		userText("run the tool"),
		modelCall("call-1", "shell", map[string]any{"command": "cat big.txt"}),
		toolResult("call-1", "shell", payload),
		modelText("here it is"),
	}
	req := &model.LLMRequest{Contents: contents}

	// A budget the uncapped request outgrows but the capped one fits.
	if _, err := (contextTrimmer{budget: 2000}).beforeModel(nil, req); err != nil {
		t.Fatalf("beforeModel: %v", err)
	}
	if len(req.Contents) != len(contents) {
		t.Fatalf("capping the payload should have been enough; want no dropped turn, got %d of %d contents",
			len(req.Contents), len(contents))
	}
	got := req.Contents[2].Parts[0].FunctionResponse.Response["output"].(string)
	if !strings.HasSuffix(got, "… (truncated)") {
		t.Error("the payload should be capped before any turn is dropped")
	}
	if len([]rune(payload["output"].(string))) != 20000 {
		t.Error("the stored payload was modified in place")
	}
}

func TestTrimmerDisabledByNegativeBudget(t *testing.T) {
	contents := []*genai.Content{
		userText(strings.Repeat("a", 20000)),
		modelText("ok"),
	}
	req := &model.LLMRequest{Contents: contents}

	if _, err := (contextTrimmer{budget: -1}).beforeModel(nil, req); err != nil {
		t.Fatalf("beforeModel: %v", err)
	}
	if len(req.Contents) != 2 || req.Contents[0] != contents[0] {
		t.Error("a negative budget should leave the request as it is")
	}
}

func TestHarnessTrimsALongConversation(t *testing.T) {
	recorder := &recordingModel{}
	harness, err := New(Config{
		Name:             "chatty",
		Instruction:      "Be brief.",
		Model:            recorder,
		MaxContextTokens: 120,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	const turns = 6
	for i := 1; i <= turns; i++ {
		prompt := "T" + string(rune('0'+i)) + " question " + strings.Repeat("word ", 40)
		if _, err := harness.Run(context.Background(), "user-1", "session-1", prompt); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}

	if len(recorder.estimates) != turns {
		t.Fatalf("want %d model calls, got %d", turns, len(recorder.estimates))
	}
	// Every request stays within the budget once trimming starts…
	for i, estimate := range recorder.estimates {
		if estimate > 120 {
			t.Errorf("call %d: the request carried %d conversation tokens, budget is 120", i+1, estimate)
		}
	}
	// …and the oldest turn is gone from the later ones while the newest is there.
	last := recorder.texts[turns-1]
	if !strings.Contains(last, "T6") {
		t.Error("the newest turn should always reach the model")
	}
	if strings.Contains(last, "T1 ") {
		t.Error("the oldest turn should have been dropped by the end")
	}
}
