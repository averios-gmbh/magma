// Package rest exposes the magma's HTTP API: a chat turn, a streaming
// turn, and the conversation listing and transcript. It is deliberately small
// and generic — there is no domain data, only the agent and its workspace.
package rest

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"strings"
	"time"

	"github.com/averios-gmbh/magma/internal/auth"
	agent "github.com/averios-gmbh/magma/pkg/agent"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"google.golang.org/adk/session"
)

// Runner is the slice of the agent harness the API uses. *agent.Harness
// satisfies it; a test can supply a fake.
type Runner interface {
	// RunEvents yields every event of the turn; the API folds the final text
	// and the turn metrics from it.
	RunEvents(ctx context.Context, userID, sessionID, prompt string) iter.Seq2[*session.Event, error]
	// Sessions lists the conversations of a user, most recent first.
	Sessions(ctx context.Context, userID string) ([]agent.SessionSummary, error)
	// Transcript returns every entry of a conversation up to a point, tool
	// calls and results included.
	Transcript(ctx context.Context, userID, sessionID, until string) ([]agent.Message, error)
	// Rename sets the name of a conversation.
	Rename(ctx context.Context, userID, sessionID, title string) error
	// Move places a conversation in the folder hierarchy.
	Move(ctx context.Context, userID, sessionID, folder string) error
	// Delete removes a conversation.
	Delete(ctx context.Context, userID, sessionID string) error
}

// DefaultUser is the identity a conversation is keyed by when the caller names
// none. The baseline service has no sign-in, so a request without a user_id
// shares this workspace and conversation space.
const DefaultUser = "default"

// chatRequest is the body of a chat turn.
type chatRequest struct {
	// Message is the user's turn.
	Message string `json:"message"`
	// SessionID continues a conversation. Empty starts a new one.
	SessionID string `json:"session_id"`
	// UserID keys the conversation and the workspace. Empty means DefaultUser.
	UserID string `json:"user_id"`
}

// chatResponse is the agent's answer with the usage and timing of the turn. A
// turn the user stopped answers with canceled set and no reply: it produced no
// answer, and the client should not treat it as a failure.
type chatResponse struct {
	Reply     string          `json:"reply"`
	SessionID string          `json:"session_id"`
	Canceled  bool            `json:"canceled,omitempty"`
	Metrics   metricsResponse `json:"metrics"`
}

// metaRequest is the body of a session patch: the name and the folder are
// both optional, at least one has to be given. A nil Folder leaves the folder
// alone; the empty one moves the conversation to the root.
type metaRequest struct {
	Title  *string `json:"title,omitempty"`
	Folder *string `json:"folder,omitempty"`
	// UserID keys the conversation. Empty means DefaultUser.
	UserID string `json:"user_id"`
}

// sessionsResponse lists the conversations of a user.
type sessionsResponse struct {
	Sessions []agent.SessionSummary `json:"sessions"`
}

// transcriptResponse is the transcript of a conversation.
type transcriptResponse struct {
	SessionID string          `json:"session_id"`
	Messages  []agent.Message `json:"messages"`
}

// RegisterChat registers the agent endpoints on the api group:
//
//	POST   /chat                a turn, the reply and the turn metrics in the body
//	POST   /chat/stream         a turn, streamed as server-sent events
//	POST   /chat/:session/stop  cancel the running turn of a conversation
//	GET    /sessions            the conversations of the user
//	GET    /chat/:session       the transcript (?,until= a point)
//	PATCH  /chat/:session       rename or move (body: title, folder, user_id)
//	DELETE /chat/:session       remove a conversation
//
// turnTimeout bounds one turn even when a model call or a tool hangs.
func RegisterChat(group *gin.RouterGroup, runner Runner, turnTimeout time.Duration) {
	if turnTimeout <= 0 {
		turnTimeout = 600 * time.Second
	}
	turns := newActiveTurns()
	group.POST("/chat", handleChat(runner, turns, turnTimeout))
	group.POST("/chat/stream", handleStream(runner, turns, turnTimeout))
	group.POST("/chat/:session/stop", handleStop(turns))
	group.GET("/sessions", handleSessions(runner))
	group.GET("/chat/:session", handleTranscript(runner))
	group.PATCH("/chat/:session", handleMeta(runner))
	group.DELETE("/chat/:session", handleDelete(runner))
}

// handleChat runs one turn and answers with the final text.
func handleChat(runner Runner, turns *activeTurns, turnTimeout time.Duration) gin.HandlerFunc {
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

		ctx, turn, endTurn := beginTurn(c, turns, userID, sessionID, turnTimeout)
		defer endTurn()

		// Fold the reply and the turn metrics from the event stream, so the
		// non-streaming endpoint reports usage like the streaming one.
		metrics := newTurnMetrics()
		var reply strings.Builder
		var turnErr error
		for event, err := range runner.RunEvents(ctx, userID, sessionID, message) {
			if err != nil {
				turnErr = err
				break
			}
			metrics.observe(event)
			if event == nil || event.Content == nil || !event.IsFinalResponse() {
				continue
			}
			for _, part := range event.Content.Parts {
				if part != nil {
					reply.WriteString(part.Text)
				}
			}
		}
		if turnErr != nil {
			// A stop the user asked for is not a failure: the turn answers
			// empty and says it was canceled.
			if turn.stopped.Load() {
				c.JSON(http.StatusOK, chatResponse{SessionID: sessionID, Canceled: true})
				return
			}
			reportTurnError(c, turnErr)
			return
		}
		summary := metrics.response(time.Now())
		metrics.logTurn(sessionID, summary)
		c.JSON(http.StatusOK, chatResponse{Reply: reply.String(), SessionID: sessionID, Metrics: summary})
	}
}

// handleStop cancels the running turn of a conversation. A conversation with no
// turn running answers with not found, so a client can tell a stop that did
// something from one that arrived too late.
func handleStop(turns *activeTurns) gin.HandlerFunc {
	return func(c *gin.Context) {
		sessionID := c.Param("session")
		if sessionID == "" {
			abort(c, http.StatusBadRequest, "session_id is required")
			return
		}
		userID := effectiveUser(c, c.Query("user_id"))
		if !turns.stop(userID, sessionID) {
			abort(c, http.StatusNotFound, "no turn is running for this conversation")
			return
		}
		c.Status(http.StatusNoContent)
	}
}

// handleSessions lists the conversations of the user, so a client can pick one.
func handleSessions(runner Runner) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := effectiveUser(c, c.Query("user_id"))
		sessions, err := runner.Sessions(c.Request.Context(), userID)
		if err != nil {
			abort(c, http.StatusBadGateway, err.Error())
			return
		}
		c.JSON(http.StatusOK, sessionsResponse{Sessions: sessions})
	}
}

// handleTranscript returns the transcript of a conversation. The `until` query
// names an event id, so a client can read the thread as it stood at that point.
// A conversation the service does not know answers with an empty list.
func handleTranscript(runner Runner) gin.HandlerFunc {
	return func(c *gin.Context) {
		sessionID := c.Param("session")
		if sessionID == "" {
			abort(c, http.StatusBadRequest, "session_id is required")
			return
		}
		userID := effectiveUser(c, c.Query("user_id"))

		messages, err := runner.Transcript(c.Request.Context(), userID, sessionID, c.Query("until"))
		if err != nil {
			if errors.Is(err, session.ErrNotFound) {
				c.JSON(http.StatusOK, transcriptResponse{SessionID: sessionID, Messages: []agent.Message{}})
				return
			}
			abort(c, http.StatusBadGateway, err.Error())
			return
		}
		c.JSON(http.StatusOK, transcriptResponse{SessionID: sessionID, Messages: messages})
	}
}

// handleMeta sets the name and the folder of a conversation. The title and
// the folder ride in the body, like the message of a turn; at least one has
// to be given. A path the hierarchy cannot hold answers with a bad request;
// a conversation the service does not know, with not found.
func handleMeta(runner Runner) gin.HandlerFunc {
	return func(c *gin.Context) {
		sessionID := c.Param("session")
		if sessionID == "" {
			abort(c, http.StatusBadRequest, "session_id is required")
			return
		}
		var req metaRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		if req.Title == nil && req.Folder == nil {
			abort(c, http.StatusBadRequest, "title or folder is required")
			return
		}

		title := ""
		if req.Title != nil {
			title = strings.TrimSpace(*req.Title)
			if title == "" {
				abort(c, http.StatusBadRequest, "title is required")
				return
			}
		}
		folder := ""
		if req.Folder != nil {
			clean, err := agent.NormalizeFolder(*req.Folder)
			if err != nil {
				abort(c, http.StatusBadRequest, "the folder path is not valid")
				return
			}
			folder = clean
		}

		userID := effectiveUser(c, req.UserID)
		ctx := c.Request.Context()
		if req.Title != nil {
			if err := runner.Rename(ctx, userID, sessionID, title); err != nil {
				reportMetaError(c, err)
				return
			}
		}
		if req.Folder != nil {
			if err := runner.Move(ctx, userID, sessionID, folder); err != nil {
				reportMetaError(c, err)
				return
			}
		}
		c.Status(http.StatusNoContent)
	}
}

// reportMetaError maps a meta error to a status: an unknown conversation is
// not found, anything else a bad gateway.
func reportMetaError(c *gin.Context, err error) {
	if errors.Is(err, session.ErrNotFound) {
		abort(c, http.StatusNotFound, "the conversation does not exist")
		return
	}
	abort(c, http.StatusBadGateway, err.Error())
}

// handleDelete removes a conversation.
func handleDelete(runner Runner) gin.HandlerFunc {
	return func(c *gin.Context) {
		sessionID := c.Param("session")
		if sessionID == "" {
			abort(c, http.StatusBadRequest, "session_id is required")
			return
		}
		userID := effectiveUser(c, c.Query("user_id"))

		if err := runner.Delete(c.Request.Context(), userID, sessionID); err != nil {
			if errors.Is(err, session.ErrNotFound) {
				c.Status(http.StatusNoContent)
				return
			}
			abort(c, http.StatusBadGateway, err.Error())
			return
		}
		c.Status(http.StatusNoContent)
	}
}

// resolveUser trims an explicit user id, falling back to the default.
func resolveUser(explicit string) string {
	if value := strings.TrimSpace(explicit); value != "" {
		return value
	}
	return DefaultUser
}

// effectiveUser is the user a request acts as: the authenticated identity
// when the provider's middleware recorded one — the identity keys the
// workspace then, and an explicit id from the query or body cannot override
// it — and otherwise the id the caller passed, falling back to the default
// user like resolveUser. In the open and bearer modes no identity is
// recorded, so the two agree.
func effectiveUser(c *gin.Context, explicit string) string {
	if id := auth.User(c); id != "" {
		return id
	}
	return resolveUser(explicit)
}

// reportTurnError maps a turn error to a status: a deadline is a gateway
// timeout, a cancellation the caller did not handle as a stop is reported as a
// closed request, anything else a bad gateway.
func reportTurnError(c *gin.Context, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		abort(c, http.StatusGatewayTimeout, "the agent took too long to answer")
		return
	}
	if errors.Is(err, context.Canceled) {
		abort(c, statusClientClosedRequest, "the turn was cancelled")
		return
	}
	abort(c, http.StatusBadGateway, err.Error())
}

// statusClientClosedRequest is the non-standard status a server uses to say the
// client went away before the answer did; nginx's 499.
const statusClientClosedRequest = 499

// abort writes a JSON error and stops the chain.
func abort(c *gin.Context, status int, message string) {
	c.AbortWithStatusJSON(status, gin.H{"error": message})
}
