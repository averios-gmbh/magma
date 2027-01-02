package rest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"google.golang.org/genai"
)

// handleStream runs one turn and streams it as server-sent events: a tool_call
// and a tool_result for every step the agent takes, a message for intermediate
// text, a final event with the answer, a metrics event with the usage and
// timing of the turn, and a done event when the turn ends. It gives a client
// live observability into what the agent is doing.
//
// A turn the user stops ends with a canceled event instead of an error — the
// stop is not a failure — and still reports its metrics and done, so the
// client's reader ends on the same events as any other turn.
func handleStream(runner Runner, turns *activeTurns, turnTimeout time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req chatRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		message := strings.TrimSpace(req.Message)
		if message == "" {
			abort(c, http.StatusBadRequest, "message is required")
			return
		}

		userID := effectiveUser(c, req.UserID)
		sessionID := strings.TrimSpace(req.SessionID)
		if sessionID == "" {
			sessionID = uuid.NewString()
		}

		// Open the event stream before running the turn.
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")
		c.Writer.WriteHeader(http.StatusOK)
		writeSSE(c.Writer, "session", gin.H{"session_id": sessionID})

		ctx, turn, endTurn := beginTurn(c, turns, userID, sessionID, turnTimeout)
		defer endTurn()

		metrics := newTurnMetrics()
		for event, err := range runner.RunEvents(ctx, userID, sessionID, message) {
			if err != nil {
				if turn.stopped.Load() {
					writeSSE(c.Writer, "canceled", gin.H{"session_id": sessionID})
				} else {
					writeSSE(c.Writer, "error", gin.H{"message": err.Error()})
				}
				break
			}
			if event == nil {
				continue
			}
			metrics.observe(event)

			if event.Content != nil {
				for _, part := range event.Content.Parts {
					if part == nil {
						continue
					}
					if part.FunctionCall != nil {
						writeSSE(c.Writer, "tool_call", gin.H{
							"name": part.FunctionCall.Name,
							"args": part.FunctionCall.Args,
						})
					}
					if part.FunctionResponse != nil {
						writeSSE(c.Writer, "tool_result", gin.H{
							"name":     part.FunctionResponse.Name,
							"response": part.FunctionResponse.Response,
						})
					}
				}
				if event.IsFinalResponse() {
					writeSSE(c.Writer, "final", gin.H{
						"text":       textOf(event.Content),
						"session_id": sessionID,
					})
				} else if !event.Partial && event.Content.Role == genai.RoleModel {
					if text := textOf(event.Content); text != "" {
						writeSSE(c.Writer, "message", gin.H{"text": text})
					}
				}
			}

			if event.LLMResponse.ErrorCode != "" {
				writeSSE(c.Writer, "error", gin.H{"message": event.LLMResponse.ErrorMessage})
			}
		}
		summary := metrics.response(time.Now())
		writeSSE(c.Writer, "metrics", summary)
		metrics.logTurn(sessionID, summary)
		writeSSE(c.Writer, "done", gin.H{"session_id": sessionID})
	}
}

// textOf concatenates the non-thought text of a content.
func textOf(content *genai.Content) string {
	var builder strings.Builder
	for _, part := range content.Parts {
		if part != nil && part.Text != "" && !part.Thought {
			builder.WriteString(part.Text)
		}
	}
	return builder.String()
}

// writeSSE writes one server-sent event and flushes it to the client.
func writeSSE(w gin.ResponseWriter, event string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		data = []byte("{}")
	}
	_, _ = fmt.Fprintf(w, "event: %s\n", event)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}
