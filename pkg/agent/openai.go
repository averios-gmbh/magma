package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"os"
	"strings"
	"time"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// OpenAIConfig configures the OpenAI-compatible model. The endpoint must speak
// the OpenAI chat completions API: OpenAI itself, OpenRouter, a LiteLLM proxy,
// vLLM, and the like.
type OpenAIConfig struct {
	// BaseURL is the API root, without a trailing slash and without the
	// /chat/completions suffix, e.g. "https://openrouter.ai/api/v1".
	BaseURL string
	// APIKey is sent as "Authorization: Bearer <key>". Optional for a local
	// endpoint.
	APIKey string
	// APIKeyEnv names an environment variable the key is read from when
	// APIKey is empty (e.g. OPENROUTER_API_KEY, OPENAI_API_KEY). It lets a
	// deployment set the key without hard-coding it.
	APIKeyEnv string
	// Model is the model name the endpoint expects, e.g.
	// "openai/gpt-4o-mini" on OpenRouter.
	Model string
	// Headers adds request headers, for example OpenRouter's HTTP-Referer
	// and X-Title. Optional.
	Headers http.Header
	// HTTPClient overrides the client. Optional.
	HTTPClient *http.Client
	// Timeout bounds a single request. Zero means 60 seconds.
	Timeout time.Duration
}

// OpenAIModel returns a model.LLM backed by an OpenAI-compatible endpoint.
func OpenAIModel(config OpenAIConfig) model.LLM {
	return &openAIModel{config: config}
}

// OpenRouterModel is the common case: an OpenRouter model by its name, e.g.
// "openai/gpt-4o-mini". The API key is the first argument; when it is empty it
// is read from the OPENROUTER_API_KEY environment variable.
func OpenRouterModel(apiKey, modelName string) model.LLM {
	return OpenAIModel(OpenAIConfig{
		BaseURL:   "https://openrouter.ai/api/v1",
		APIKey:    apiKey,
		APIKeyEnv: "OPENROUTER_API_KEY",
		Model:     modelName,
	})
}

// apiKey returns the configured key, or the one named by APIKeyEnv.
func (m *openAIModel) apiKey() string {
	if m.config.APIKey != "" {
		return m.config.APIKey
	}
	if m.config.APIKeyEnv != "" {
		return os.Getenv(m.config.APIKeyEnv)
	}
	return ""
}

type openAIModel struct {
	config OpenAIConfig
}

func (m *openAIModel) Name() string {
	return m.config.Model
}

func (m *openAIModel) client() *http.Client {
	if m.config.HTTPClient != nil {
		return m.config.HTTPClient
	}
	timeout := m.config.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &http.Client{Timeout: timeout}
}

// GenerateContent sends the request to the endpoint and yields its answer.
func (m *openAIModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if m.config.BaseURL == "" {
			yield(nil, errors.New("agent: openai base url is required"))
			return
		}
		body, err := json.Marshal(m.buildRequest(req))
		if err != nil {
			yield(nil, fmt.Errorf("agent: encode request: %w", err))
			return
		}

		endpoint := strings.TrimRight(m.config.BaseURL, "/") + "/chat/completions"
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			yield(nil, fmt.Errorf("agent: build request: %w", err))
			return
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if key := m.apiKey(); key != "" {
			httpReq.Header.Set("Authorization", "Bearer "+key)
		}
		for key, values := range m.config.Headers {
			for _, value := range values {
				httpReq.Header.Add(key, value)
			}
		}

		resp, err := m.client().Do(httpReq)
		if err != nil {
			yield(nil, fmt.Errorf("agent: request: %w", err))
			return
		}
		defer resp.Body.Close()

		var answer chatResponse
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
			yield(nil, fmt.Errorf("agent: decode response: %w", err))
			return
		}
		if answer.Error != nil {
			yield(nil, fmt.Errorf("agent: %s", answer.Error.Message))
			return
		}
		if len(answer.Choices) == 0 {
			yield(nil, errors.New("agent: the endpoint returned no choices"))
			return
		}
		yield(response(answer.Choices[0]), nil)
	}
}

// buildRequest maps the ADK request onto the chat completions payload.
func (m *openAIModel) buildRequest(req *model.LLMRequest) chatRequest {
	out := chatRequest{Model: m.config.Model, Messages: make([]chatMessage, 0, len(req.Contents)+1)}
	if req.Config != nil && req.Config.SystemInstruction != nil {
		if text := textOf(req.Config.SystemInstruction); text != "" {
			out.Messages = append(out.Messages, chatMessage{Role: "system", Content: text})
		}
		out.Tools = toolsOf(req.Config.Tools)
		if len(out.Tools) > 0 {
			out.ToolChoice = "auto"
		}
	}
	for _, content := range req.Contents {
		out.Messages = append(out.Messages, messagesOf(content)...)
	}
	return out
}

// textOf joins the text parts of a content.
func textOf(content *genai.Content) string {
	var text strings.Builder
	for _, part := range content.Parts {
		if part != nil && part.Text != "" {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

// messagesOf maps one content to the chat messages it stands for: a tool result
// becomes one "tool" message per function response, a model turn with function
// calls becomes an assistant message carrying the calls, and text becomes a
// user or assistant message.
func messagesOf(content *genai.Content) []chatMessage {
	if content == nil {
		return nil
	}
	var calls []chatToolCall
	var responses []chatMessage
	var text strings.Builder
	for _, part := range content.Parts {
		if part == nil {
			continue
		}
		if part.Text != "" {
			text.WriteString(part.Text)
		}
		if part.FunctionCall != nil {
			arguments, _ := json.Marshal(part.FunctionCall.Args)
			calls = append(calls, chatToolCall{
				ID:       callID(part.FunctionCall),
				Type:     "function",
				Function: chatFunction{Name: part.FunctionCall.Name, Arguments: string(arguments)},
			})
		}
		if part.FunctionResponse != nil {
			payload, _ := json.Marshal(part.FunctionResponse.Response)
			responses = append(responses, chatMessage{
				Role:       "tool",
				ToolCallID: part.FunctionResponse.ID,
				Content:    string(payload),
			})
		}
	}

	var out []chatMessage
	switch {
	case len(calls) > 0:
		message := chatMessage{Role: "assistant", ToolCalls: calls}
		if text.Len() > 0 {
			message.Content = text.String()
		}
		out = append(out, message)
	case len(responses) > 0:
		out = append(out, responses...)
	case text.Len() > 0:
		out = append(out, chatMessage{Role: role(content.Role), Content: text.String()})
	}
	return out
}

// callID returns the id of a function call, deriving one when the model did not
// provide it (some endpoints omit it). The id is what ties the later function
// response back to the call.
func callID(call *genai.FunctionCall) string {
	if call.ID != "" {
		return call.ID
	}
	return "call_" + call.Name
}

// role maps a genai role to a chat role. Genai uses "model" where the chat API
// uses "assistant".
func role(value string) string {
	if value == genai.RoleModel || value == "assistant" {
		return "assistant"
	}
	if value == "system" {
		return "system"
	}
	return "user"
}

// toolsOf maps the function declarations to chat tools.
func toolsOf(tools []*genai.Tool) []chatTool {
	var out []chatTool
	for _, entry := range tools {
		if entry == nil {
			continue
		}
		for _, declaration := range entry.FunctionDeclarations {
			if declaration == nil {
				continue
			}
			out = append(out, chatTool{
				Type: "function",
				Function: chatToolFunction{
					Name:        declaration.Name,
					Description: declaration.Description,
					Parameters:  parametersOf(declaration),
				},
			})
		}
	}
	return out
}

func parametersOf(declaration *genai.FunctionDeclaration) map[string]any {
	if declaration.ParametersJsonSchema != nil {
		if schema, ok := declaration.ParametersJsonSchema.(map[string]any); ok {
			return schema
		}
	}
	if declaration.Parameters == nil {
		return map[string]any{"type": "object"}
	}
	return schemaOf(declaration.Parameters)
}

// schemaOf maps a genai schema onto the JSON schema the chat API expects.
func schemaOf(schema *genai.Schema) map[string]any {
	out := map[string]any{}
	if schema.Type != "" {
		out["type"] = strings.ToLower(string(schema.Type))
	}
	if schema.Description != "" {
		out["description"] = schema.Description
	}
	if len(schema.Enum) > 0 {
		out["enum"] = schema.Enum
	}
	if len(schema.Properties) > 0 {
		properties := make(map[string]any, len(schema.Properties))
		for name, property := range schema.Properties {
			properties[name] = schemaOf(property)
		}
		out["properties"] = properties
	}
	if len(schema.Required) > 0 {
		out["required"] = schema.Required
	}
	if schema.Items != nil {
		out["items"] = schemaOf(schema.Items)
	}
	if out["type"] == nil && out["properties"] != nil {
		out["type"] = "object"
	}
	return out
}

// response maps a chat choice back onto an ADK response.
func response(choice chatChoice) *model.LLMResponse {
	content := &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{}}
	if text := contentString(choice.Message.Content); text != "" {
		content.Parts = append(content.Parts, &genai.Part{Text: text})
	}
	for _, call := range choice.Message.ToolCalls {
		args := map[string]any{}
		if call.Function.Arguments != "" {
			_ = json.Unmarshal([]byte(call.Function.Arguments), &args)
		}
		functionCall := &genai.FunctionCall{
			ID:   call.ID,
			Name: call.Function.Name,
			Args: args,
		}
		// Normalise the id the same way messagesOf does, so a later function
		// response (which carries this id) matches the assistant tool call.
		functionCall.ID = callID(functionCall)
		content.Parts = append(content.Parts, &genai.Part{FunctionCall: functionCall})
	}
	return &model.LLMResponse{
		Content:      content,
		TurnComplete: true,
		FinishReason: finishReason(choice.FinishReason),
	}
}

// contentString reads the text of a chat message, which the API returns as a
// string (rarely as a structured list, which this adapter does not handle).
func contentString(value any) string {
	text, _ := value.(string)
	return text
}

func finishReason(value string) genai.FinishReason {
	switch value {
	case "stop", "tool_calls":
		return genai.FinishReasonStop
	case "length":
		return genai.FinishReasonMaxTokens
	default:
		return genai.FinishReasonUnspecified
	}
}

/* ------------------------------ wire types -------------------------------- */

type chatRequest struct {
	Model      string        `json:"model"`
	Messages   []chatMessage `json:"messages"`
	Tools      []chatTool    `json:"tools,omitempty"`
	ToolChoice any           `json:"tool_choice,omitempty"`
}

type chatMessage struct {
	Role       string         `json:"role"`
	Content    any            `json:"content,omitempty"`
	ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

type chatToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function chatFunction `json:"function"`
}

type chatFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type chatTool struct {
	Type     string           `json:"type"`
	Function chatToolFunction `json:"function"`
}

type chatToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type chatChoice struct {
	Message      chatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
}

type chatResponse struct {
	Choices []chatChoice `json:"choices"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
}
