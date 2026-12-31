// Context management for the harness.
//
// A conversation grows with every turn and the model's context window does
// not: a request carrying the whole history eventually exceeds what the
// endpoint accepts, and the turn fails. The trimmer keeps a request within a
// token budget the configuration names, in two passes. It first caps the
// payloads of tool calls and results — the OCR text, the listing, the file —
// where the bulk of a long conversation lives. If the request is still too
// large, it drops the oldest turns whole, cutting only at the boundary
// between them, so a tool call never loses its result and the model never
// sees a fragment of an exchange.

package agent

import (
	"encoding/json"
	"log/slog"
	"maps"

	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// DefaultMaxContextTokens is the prompt budget a harness runs with when the
// configuration names none: enough history for a long conversation, small
// enough for the context windows typical of a self-hosted endpoint. An
// endpoint with a wider window should raise the budget to match.
const DefaultMaxContextTokens = 16 * 1024

// contextTrimmer is the before-model callback that keeps a request within a
// token budget. It holds no state beyond the budget, so one trimmer serves
// every session.
type contextTrimmer struct {
	budget int
}

// beforeModel caps the payloads and, when the request still outgrows the
// budget, drops the oldest turns. It never answers: the turn continues with
// the trimmed request.
func (t contextTrimmer) beforeModel(_ adkagent.CallbackContext, req *model.LLMRequest) (*model.LLMResponse, error) {
	if t.budget <= 0 || req == nil {
		return nil, nil
	}

	// The first pass caps the payloads. The request shares its parts with the
	// events the session holds, so a cap must replace, never edit: capContent
	// copies along the changed path and leaves the stored events whole.
	for i, content := range req.Contents {
		if capped := capContent(content, maxPayloadRunes); capped != content {
			req.Contents[i] = capped
		}
	}

	// Measure what the request carries: the instruction and the tool
	// declarations, which every request bears in full, and the conversation
	// from the newest content back, so a cut can be chosen by its suffix.
	suffix := make([]int, len(req.Contents)+1)
	for i := len(req.Contents) - 1; i >= 0; i-- {
		suffix[i] = suffix[i+1] + contentTokens(req.Contents[i])
	}
	fixed := systemTokens(req) + toolsTokens(req)
	if fixed+suffix[0] <= t.budget {
		return nil, nil
	}

	// The second pass drops turns. A cut is only ever taken at a turn
	// boundary — a user message of text alone — so the kept history starts
	// with a fresh prompt and every tool call in it keeps its result. The
	// oldest boundary that fits is taken; when none fits, the newest one is,
	// keeping as little as possible rather than sending a request the
	// endpoint would refuse.
	cut, last := -1, -1
	for i := range req.Contents {
		if !isTurnBoundary(req.Contents[i]) {
			continue
		}
		last = i
		if cut < 0 && fixed+suffix[i] <= t.budget {
			cut = i
		}
	}
	if cut < 0 {
		cut = last
	}
	if cut <= 0 {
		return nil, nil
	}

	slog.Info("the request outgrew the token budget; the oldest turns were dropped",
		"budget", t.budget, "before", fixed+suffix[0], "after", fixed+suffix[cut],
		"dropped_contents", cut)
	req.Contents = req.Contents[cut:]
	return nil, nil
}

// isTurnBoundary reports whether a content opens a turn: a user message of
// text alone. Tool results ride on user-role contents as well, so a boundary
// is a content that carries text and neither a call nor a response.
func isTurnBoundary(content *genai.Content) bool {
	if content == nil || content.Role != genai.RoleUser {
		return false
	}
	text := false
	for _, part := range content.Parts {
		if part == nil {
			continue
		}
		if part.FunctionCall != nil || part.FunctionResponse != nil {
			return false
		}
		if part.Text != "" {
			text = true
		}
	}
	return text
}

// systemTokens measures the instruction, which every request carries in full.
func systemTokens(req *model.LLMRequest) int {
	if req.Config == nil || req.Config.SystemInstruction == nil {
		return 0
	}
	return textTokens(textOf(req.Config.SystemInstruction))
}

// toolsTokens measures the tool declarations, which every request carries in
// full beside the conversation.
func toolsTokens(req *model.LLMRequest) int {
	if req.Config == nil || len(req.Config.Tools) == 0 {
		return 0
	}
	data, err := json.Marshal(req.Config.Tools)
	if err != nil {
		return 0
	}
	return textTokens(string(data))
}

// contentTokens measures one content: the text of its parts and the JSON of
// any call arguments or response payload.
func contentTokens(content *genai.Content) int {
	if content == nil {
		return 0
	}
	total := 0
	for _, part := range content.Parts {
		if part == nil {
			continue
		}
		if part.Text != "" {
			total += textTokens(part.Text)
		}
		if part.FunctionCall != nil {
			total += textTokens(part.FunctionCall.Name)
			if len(part.FunctionCall.Args) > 0 {
				total += jsonTokens(part.FunctionCall.Args)
			}
		}
		if part.FunctionResponse != nil {
			total += textTokens(part.FunctionResponse.Name)
			if part.FunctionResponse.Response != nil {
				total += jsonTokens(part.FunctionResponse.Response)
			}
		}
	}
	return total
}

func jsonTokens(value any) int {
	data, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	return textTokens(string(data))
}

// textTokens approximates the token count of a text without a tokenizer: a
// CJK character costs about one token, the rest about four characters per
// token. The estimate is a budget guard, not a measurement — an operator who
// needs the request to stay under a hard limit sets the budget below it.
func textTokens(text string) int {
	cjk, other := 0, 0
	for _, r := range text {
		if isCJK(r) {
			cjk++
		} else {
			other++
		}
	}
	return cjk + (other+3)/4
}

// isCJK reports whether a rune belongs to a writing system that carries
// roughly one token per character: the CJK scripts, the kana, the hangul.
func isCJK(r rune) bool {
	switch {
	case r >= 0x3040 && r <= 0x30FF: // hiragana, katakana
		return true
	case r >= 0x3400 && r <= 0x4DBF: // CJK extension A
		return true
	case r >= 0x4E00 && r <= 0x9FFF: // CJK unified ideographs
		return true
	case r >= 0xAC00 && r <= 0xD7AF: // hangul syllables
		return true
	case r >= 0xF900 && r <= 0xFAFF: // CJK compatibility ideographs
		return true
	case r >= 0x20000 && r <= 0x2A6DF: // CJK extension B
		return true
	default:
		return false
	}
}

// capContent returns a content whose call arguments and response payloads
// carry no string longer than max, or the content itself when nothing had to
// change.
func capContent(content *genai.Content, max int) *genai.Content {
	if content == nil {
		return nil
	}
	changed := false
	parts := make([]*genai.Part, 0, len(content.Parts))
	for _, part := range content.Parts {
		capped, did := capPart(part, max)
		parts = append(parts, capped)
		changed = changed || did
	}
	if !changed {
		return content
	}
	return &genai.Content{Role: content.Role, Parts: parts}
}

// capPart returns a copy of a part whose call arguments or response payload
// were capped, and whether anything changed. A part that carries neither, or
// whose payload holds no long string, is returned as it is.
func capPart(part *genai.Part, max int) (*genai.Part, bool) {
	if part == nil {
		return nil, false
	}
	if part.FunctionCall != nil && len(part.FunctionCall.Args) > 0 {
		if capped, did := capValue(part.FunctionCall.Args, max); did {
			copied := *part
			call := *part.FunctionCall
			if args, ok := capped.(map[string]any); ok {
				call.Args = args
			}
			copied.FunctionCall = &call
			return &copied, true
		}
	}
	if part.FunctionResponse != nil && len(part.FunctionResponse.Response) > 0 {
		if capped, did := capValue(part.FunctionResponse.Response, max); did {
			copied := *part
			response := *part.FunctionResponse
			if cappedMap, ok := capped.(map[string]any); ok {
				response.Response = cappedMap
			}
			copied.FunctionResponse = &response
			return &copied, true
		}
	}
	return part, false
}

// capValue returns a copy of a value whose strings all fit the cap, and
// whether anything changed. Containers are copied along the changed path
// only, so the value the session stored keeps its full text.
func capValue(value any, max int) (any, bool) {
	switch typed := value.(type) {
	case string:
		runes := []rune(typed)
		if len(runes) <= max {
			return typed, false
		}
		return string(runes[:max]) + " … (truncated)", true
	case map[string]any:
		changed := false
		var copied map[string]any
		for key, item := range typed {
			capped, did := capValue(item, max)
			if !did {
				continue
			}
			if copied == nil {
				copied = make(map[string]any, len(typed))
				maps.Copy(copied, typed)
			}
			copied[key] = capped
			changed = true
		}
		if !changed {
			return typed, false
		}
		return copied, true
	case []any:
		changed := false
		var copied []any
		for i, item := range typed {
			capped, did := capValue(item, max)
			if !did {
				continue
			}
			if copied == nil {
				copied = make([]any, len(typed))
				copy(copied, typed)
			}
			copied[i] = capped
			changed = true
		}
		if !changed {
			return typed, false
		}
		return copied, true
	default:
		return value, false
	}
}
