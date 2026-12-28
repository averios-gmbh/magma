package rest

import (
	"testing"
	"time"

	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

func TestTurnMetricsAccumulates(t *testing.T) {
	m := newTurnMetrics()

	// A model response with usage and a tool call.
	m.observe(&session.Event{LLMResponse: model.LLMResponse{
		UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
			PromptTokenCount:     100,
			CandidatesTokenCount: 10,
			TotalTokenCount:      110,
		},
		Content: &genai.Content{Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{Name: "run_shell"}},
		}},
	}})
	// A second model response without a tool call.
	m.observe(&session.Event{LLMResponse: model.LLMResponse{
		UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
			PromptTokenCount:     150,
			CandidatesTokenCount: 5,
			TotalTokenCount:      155,
		},
	}})
	// Events without usage and a nil event contribute nothing.
	m.observe(&session.Event{LLMResponse: model.LLMResponse{
		Content: &genai.Content{Role: "user", Parts: []*genai.Part{{Text: "hi"}}},
	}})
	m.observe(nil)

	r := m.response(time.Now())
	if r.ModelCalls != 2 {
		t.Errorf("model calls = %d, want 2", r.ModelCalls)
	}
	if r.ToolCalls != 1 {
		t.Errorf("tool calls = %d, want 1", r.ToolCalls)
	}
	if r.PromptTokens != 250 {
		t.Errorf("prompt tokens = %d, want 250", r.PromptTokens)
	}
	if r.CompletionTokens != 15 {
		t.Errorf("completion tokens = %d, want 15", r.CompletionTokens)
	}
	if r.TotalTokens != 265 {
		t.Errorf("total tokens = %d, want 265", r.TotalTokens)
	}
	if r.DurationMS < 0 {
		t.Errorf("duration = %d, want >= 0", r.DurationMS)
	}
}

func TestTurnMetricsDuration(t *testing.T) {
	m := newTurnMetrics()
	time.Sleep(5 * time.Millisecond)
	r := m.response(time.Now())
	if r.DurationMS < 4 {
		t.Errorf("duration = %d ms, want at least 4", r.DurationMS)
	}
}

func TestTurnMetricsEmpty(t *testing.T) {
	r := newTurnMetrics().response(time.Now())
	if r.ModelCalls != 0 || r.ToolCalls != 0 || r.TotalTokens != 0 {
		t.Errorf("empty turn metrics = %+v, want zeros", r)
	}
}
