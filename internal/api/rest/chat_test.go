package rest

import (
	"bytes"
	"context"
	"iter"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	agent "github.com/averios-gmbh/magma/pkg/agent"
	"github.com/gin-gonic/gin"
	"google.golang.org/adk/session"
)

// renameRunner is the Runner the rename tests drive: it records the Rename
// call and answers with the error the test sets.
type renameRunner struct {
	err error

	renamedUser    string
	renamedSession string
	renamedTitle   string
}

func (r *renameRunner) RunEvents(context.Context, string, string, string) iter.Seq2[*session.Event, error] {
	return func(yield func(*session.Event, error) bool) {}
}

func (r *renameRunner) Sessions(context.Context, string) ([]agent.SessionSummary, error) {
	return nil, nil
}

func (r *renameRunner) Transcript(context.Context, string, string, string) ([]agent.Message, error) {
	return nil, nil
}

func (r *renameRunner) Rename(_ context.Context, userID, sessionID, title string) error {
	r.renamedUser, r.renamedSession, r.renamedTitle = userID, sessionID, title
	return r.err
}

func (r *renameRunner) Delete(context.Context, string, string) error { return nil }

// newChatRouter builds a gin router with the chat endpoints registered on a
// runner the test supplies.
func newChatRouter(runner Runner) *gin.Engine {
	gin.SetMode(gin.TestMode)
	g := gin.New()
	RegisterChat(g.Group("/api/v1"), runner, time.Second)
	return g
}

// patchRename sends a rename and answers with the recorder.
func patchRename(g *gin.Engine, sessionID string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/chat/"+sessionID, bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	g.ServeHTTP(resp, req)
	return resp
}

// TestRenameConversation verifies that a rename sets the name of the
// conversation the body names, and that the user falls back to the default
// when the body carries none.
func TestRenameConversation(t *testing.T) {
	runner := &renameRunner{}
	g := newChatRouter(runner)

	resp := patchRename(g, "session-1", `{"title":"My conversation","user_id":"user-1"}`)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("PATCH = %d, want %d (body %s)", resp.Code, http.StatusNoContent, resp.Body.String())
	}
	if runner.renamedUser != "user-1" || runner.renamedSession != "session-1" || runner.renamedTitle != "My conversation" {
		t.Fatalf("Rename(%q, %q, %q), want the body's values",
			runner.renamedUser, runner.renamedSession, runner.renamedTitle)
	}

	resp = patchRename(g, "session-2", `{"title":"Another"}`)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("PATCH = %d, want %d (body %s)", resp.Code, http.StatusNoContent, resp.Body.String())
	}
	if runner.renamedUser != DefaultUser {
		t.Fatalf("Rename user = %q, want the default", runner.renamedUser)
	}
}

// TestRenameRefusesWhatItCannotName verifies that an empty title is refused
// and a conversation the service does not know answers with not found.
func TestRenameRefusesWhatItCannotName(t *testing.T) {
	g := newChatRouter(&renameRunner{})

	resp := patchRename(g, "session-1", `{"title":"   ","user_id":"user-1"}`)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("PATCH with an empty title = %d, want %d", resp.Code, http.StatusBadRequest)
	}

	missing := &renameRunner{err: session.ErrNotFound}
	g = newChatRouter(missing)
	resp = patchRename(g, "missing", `{"title":"a name","user_id":"user-1"}`)
	if resp.Code != http.StatusNotFound {
		t.Fatalf("PATCH of a missing conversation = %d, want %d", resp.Code, http.StatusNotFound)
	}
}
