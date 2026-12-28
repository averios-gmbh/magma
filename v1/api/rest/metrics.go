package rest

import (
	"time"

	"github.com/averios-gmbh/magma/internal/log"
	"google.golang.org/adk/session"
)

// metricsResponse is the usage and performance summary of one chat turn: the
// token counts of all its model calls, the number of model and tool calls, and
// the wall-clock duration of the turn.
type metricsResponse struct {
	DurationMS       int64 `json:"duration_ms"`
	ModelCalls       int   `json:"model_calls"`
	ToolCalls        int   `json:"tool_calls"`
	PromptTokens     int   `json:"prompt_tokens"`
	CompletionTokens int   `json:"completion_tokens"`
	TotalTokens      int   `json:"total_tokens"`
}

// turnMetrics accumulates the usage and the timing of one chat turn as its
// events stream by.
type turnMetrics struct {
	started          time.Time
	modelCalls       int
	toolCalls        int
	promptTokens     int
	completionTokens int
	totalTokens      int
}

// newTurnMetrics starts the clock of a turn.
func newTurnMetrics() *turnMetrics {
	return &turnMetrics{started: time.Now()}
}

// observe folds one event of the turn into the totals: the usage metadata of a
// model response counts as a model call and adds to the token counts, every
// function call part counts as a tool call. Events without usage — tool
// results, acknowledgements — only contribute their tool calls.
func (m *turnMetrics) observe(event *session.Event) {
	if event == nil {
		return
	}
	if usage := event.LLMResponse.UsageMetadata; usage != nil {
		m.modelCalls++
		m.promptTokens += int(usage.PromptTokenCount)
		m.completionTokens += int(usage.CandidatesTokenCount)
		m.totalTokens += int(usage.TotalTokenCount)
	}
	if event.Content != nil {
		for _, part := range event.Content.Parts {
			if part != nil && part.FunctionCall != nil {
				m.toolCalls++
			}
		}
	}
}

// response freezes the totals and stamps the duration since the turn started.
func (m *turnMetrics) response(ended time.Time) metricsResponse {
	return metricsResponse{
		DurationMS:       ended.Sub(m.started).Milliseconds(),
		ModelCalls:       m.modelCalls,
		ToolCalls:        m.toolCalls,
		PromptTokens:     m.promptTokens,
		CompletionTokens: m.completionTokens,
		TotalTokens:      m.totalTokens,
	}
}

// logTurn writes the summary of a finished turn to the log.
func (m *turnMetrics) logTurn(sessionID string, r metricsResponse) {
	log.Infof("turn complete: session=%s duration=%.1fs model_calls=%d tool_calls=%d "+
		"prompt_tokens=%d completion_tokens=%d total_tokens=%d",
		sessionID, float64(r.DurationMS)/1000, r.ModelCalls, r.ToolCalls,
		r.PromptTokens, r.CompletionTokens, r.TotalTokens)
}
