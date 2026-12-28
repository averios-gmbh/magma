package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"sync"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// This file restores the token usage the OpenAI-compatible endpoint reports.
// The OpenAI adapter (pkg/agent) decodes the chat completions response into its
// own wire types and drops the usage field, so responses reach the harness
// without any token counts. The transport hook below captures the usage block
// from the wire — the request context carries the sink of the call it belongs
// to, so concurrent turns never mix counts — and the model decorator attaches
// it to the responses as UsageMetadata, where the API layer meters it.

// usageSinkKey carries the sink of one GenerateContent call through the HTTP
// round trip, so the transport can hand the captured usage back to the right
// caller even when turns run concurrently.
type usageSinkKey struct{}

// usageSink collects the usage of a single model call.
type usageSink struct {
	mu    sync.Mutex
	usage *genai.GenerateContentResponseUsageMetadata
}

func (s *usageSink) set(u *genai.GenerateContentResponseUsageMetadata) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usage = u
}

func (s *usageSink) snapshot() *genai.GenerateContentResponseUsageMetadata {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usage
}

// usageTransport tees the JSON response of a chat completion and extracts its
// usage block into the sink the request context carries. Responses without a
// sink in the context — any request the decorator did not tag — pass through
// untouched.
type usageTransport struct{}

func (usageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	sink, _ := req.Context().Value(usageSinkKey{}).(*usageSink)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if sink == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp, nil
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	sink.set(parseChatUsage(data))
	out := *resp
	out.Body = io.NopCloser(bytes.NewReader(data))
	return &out, nil
}

// chatUsage is the usage block of an OpenAI chat completions response.
type chatUsage struct {
	Prompt     int `json:"prompt_tokens"`
	Completion int `json:"completion_tokens"`
	Total      int `json:"total_tokens"`
}

// parseChatUsage maps the usage block of a chat completions response onto the
// genai usage metadata; nil when the response carries no usage.
func parseChatUsage(data []byte) *genai.GenerateContentResponseUsageMetadata {
	var body struct {
		Usage *chatUsage `json:"usage"`
	}
	if err := json.Unmarshal(data, &body); err != nil || body.Usage == nil {
		return nil
	}
	u := body.Usage
	total := u.Total
	if total == 0 {
		total = u.Prompt + u.Completion
	}
	return &genai.GenerateContentResponseUsageMetadata{
		PromptTokenCount:     int32(u.Prompt),
		CandidatesTokenCount: int32(u.Completion),
		TotalTokenCount:      int32(total),
	}
}

// usageModel decorates a model.LLM so every response carries the usage the
// endpoint reported for the call.
type usageModel struct {
	inner model.LLM
}

// trackUsage wraps a model so its responses carry token usage metadata.
func trackUsage(inner model.LLM) model.LLM {
	return &usageModel{inner: inner}
}

func (m *usageModel) Name() string {
	return m.inner.Name()
}

// GenerateContent forwards to the inner model, tagging the context with a sink
// the transport hook fills, and attaches the captured usage to every response.
func (m *usageModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	sink := &usageSink{}
	ctx = context.WithValue(ctx, usageSinkKey{}, sink)
	inner := m.inner.GenerateContent(ctx, req, stream)
	return func(yield func(*model.LLMResponse, error) bool) {
		for resp, err := range inner {
			if resp != nil {
				resp.UsageMetadata = sink.snapshot()
			}
			if !yield(resp, err) {
				return
			}
		}
	}
}
