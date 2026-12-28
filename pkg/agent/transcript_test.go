package agent

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

// TestEntriesOfTextCallAndResult reads an assistant event that answers in text
// and asks for a tool, and a tool event that carries the result.
func TestEntriesOfTextCallAndResult(t *testing.T) {
	at := time.Now()

	assistant := &session.Event{ID: "e1", Timestamp: at}
	assistant.Content = &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{
		{Text: "let me look"},
		{FunctionCall: &genai.FunctionCall{Name: "s3_list_objects", Args: map[string]any{"bucket": "demo-bucket"}}},
	}}

	entries := entriesOf(assistant)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2: %+v", len(entries), entries)
	}
	if entries[0].Kind != "" || entries[0].Role != "assistant" || entries[0].Text != "let me look" {
		t.Fatalf("text entry = %+v", entries[0])
	}
	if entries[1].Kind != "tool_call" || entries[1].Tool != "s3_list_objects" {
		t.Fatalf("call entry = %+v", entries[1])
	}
	if !strings.Contains(entries[1].Arguments, "demo-bucket") {
		t.Fatalf("call arguments = %q", entries[1].Arguments)
	}

	tool := &session.Event{ID: "e2", Timestamp: at}
	tool.Content = &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{
		{FunctionResponse: &genai.FunctionResponse{Name: "s3_list_objects", Response: map[string]any{"keys": []any{"a", "b"}}}},
	}}

	result := entriesOf(tool)
	if len(result) != 1 {
		t.Fatalf("result entries = %d, want 1: %+v", len(result), result)
	}
	if result[0].Kind != "tool_result" || result[0].Role != "tool" || result[0].Tool != "s3_list_objects" {
		t.Fatalf("result entry = %+v", result[0])
	}
	if !strings.Contains(result[0].Response, "keys") {
		t.Fatalf("response = %q", result[0].Response)
	}
}

// TestEntriesOfSkipsPartialAndEmpty drops the streaming deltas and the events
// that carry nothing.
func TestEntriesOfSkipsPartialAndEmpty(t *testing.T) {
	partial := &session.Event{ID: "p"}
	partial.Partial = true
	partial.Content = &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "stream"}}}
	if entries := entriesOf(partial); len(entries) != 0 {
		t.Fatalf("partial entries = %+v", entries)
	}
	if entries := entriesOf(&session.Event{ID: "empty"}); len(entries) != 0 {
		t.Fatalf("empty entries = %+v", entries)
	}
}

// TestPayloadOfCaps truncates a large payload and leaves a nil one empty.
func TestPayloadOfCaps(t *testing.T) {
	out := payloadOf(map[string]any{"text": strings.Repeat("x", maxPayloadRunes*3)})
	if !strings.HasSuffix(out, "(truncated)") {
		t.Fatalf("payload not capped: %d runes", len([]rune(out)))
	}
	if payloadOf(nil) != "" {
		t.Fatal("a nil payload must be empty")
	}
}
