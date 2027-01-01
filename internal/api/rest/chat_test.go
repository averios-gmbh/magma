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

// metaRunner is the Runner the meta tests drive: it records the Rename and
// the Move call and answers with the error the test sets.
type metaRunner struct {
	err error

	renamedUser    string
	renamedSession string
	renamedTitle   string

	movedUser    string
	movedSession string
	movedFolder  string
	moves        int
}

func (r *metaRunner) RunEvents(context.Context, string, string, string) iter.Seq2[*session.Event, error] {
	return func(yield func(*session.Event, error) bool) {}
}

func (r *metaRunner) Sessions(context.Context, string) ([]agent.SessionSummary, error) {
	return nil, nil
}

func (r *metaRunner) Transcript(context.Context, string, string, string) ([]agent.Message, error) {
	return nil, nil
}

func (r *metaRunner) Rename(_ context.Context, userID, sessionID, title string) error {
	r.renamedUser, r.renamedSession, r.renamedTitle = userID, sessionID, title
	return r.err
}

func (r *metaRunner) Move(_ context.Context, userID, sessionID, folder string) error {
	r.movedUser, r.movedSession, r.movedFolder = userID, sessionID, folder
	r.moves++
	return r.err
}

func (r *metaRunner) Delete(context.Context, string, string) error { return nil }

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
	runner := &metaRunner{}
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
	g := newChatRouter(&metaRunner{})

	resp := patchRename(g, "session-1", `{"title":"   ","user_id":"user-1"}`)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("PATCH with an empty title = %d, want %d", resp.Code, http.StatusBadRequest)
	}

	missing := &metaRunner{err: session.ErrNotFound}
	g = newChatRouter(missing)
	resp = patchRename(g, "missing", `{"title":"a name","user_id":"user-1"}`)
	if resp.Code != http.StatusNotFound {
		t.Fatalf("PATCH of a missing conversation = %d, want %d", resp.Code, http.StatusNotFound)
	}
}

// TestMoveConversation verifies that a move places the conversation in the
// folder the body names — the empty path the root — and that a path, or a
// body, without a place to go is refused.
func TestMoveConversation(t *testing.T) {
	runner := &metaRunner{}
	g := newChatRouter(runner)

	resp := patchRename(g, "session-1", `{"folder":"work/reports","user_id":"user-1"}`)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("PATCH = %d, want %d (body %s)", resp.Code, http.StatusNoContent, resp.Body.String())
	}
	if runner.movedUser != "user-1" || runner.movedSession != "session-1" || runner.movedFolder != "work/reports" {
		t.Fatalf("Move(%q, %q, %q), want the body's values",
			runner.movedUser, runner.movedSession, runner.movedFolder)
	}

	// The empty path moves to the root.
	resp = patchRename(g, "session-1", `{"folder":""}`)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("PATCH = %d, want %d (body %s)", resp.Code, http.StatusNoContent, resp.Body.String())
	}
	if runner.movedFolder != "" {
		t.Fatalf("Move folder = %q, want the root", runner.movedFolder)
	}

	// A title and a folder in one body do both.
	resp = patchRename(g, "session-1", `{"title":"Named","folder":"work"}`)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("PATCH = %d, want %d (body %s)", resp.Code, http.StatusNoContent, resp.Body.String())
	}
	if runner.renamedTitle != "Named" || runner.movedFolder != "work" {
		t.Fatalf("body did both: title %q, folder %q", runner.renamedTitle, runner.movedFolder)
	}

	// A path the hierarchy cannot hold is refused before the runner sees it.
	moves := runner.moves
	resp = patchRename(g, "session-1", `{"folder":"../x"}`)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("PATCH with a bad path = %d, want %d", resp.Code, http.StatusBadRequest)
	}
	if runner.moves != moves {
		t.Fatal("the runner was asked about a path that is not valid")
	}

	// A body without a name and a folder has nothing to set.
	resp = patchRename(g, "session-1", `{"user_id":"user-1"}`)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("PATCH without title or folder = %d, want %d", resp.Code, http.StatusBadRequest)
	}
}

// TestMoveRefusesWhatItCannotPlace verifies that a conversation the service
// does not know answers with not found.
func TestMoveRefusesWhatItCannotPlace(t *testing.T) {
	g := newChatRouter(&metaRunner{err: session.ErrNotFound})
	resp := patchRename(g, "missing", `{"folder":"work"}`)
	if resp.Code != http.StatusNotFound {
		t.Fatalf("PATCH of a missing conversation = %d, want %d", resp.Code, http.StatusNotFound)
	}
}
