package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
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

// blockingRunner runs a turn that never finishes on its own: it reports that it
// started, then waits for the turn's context to end and answers with the
// cancellation — what a model call or a tool that the user stops does.
type blockingRunner struct {
	metaRunner
	started chan struct{}
}

func (r *blockingRunner) RunEvents(ctx context.Context, _, _, _ string) iter.Seq2[*session.Event, error] {
	return func(yield func(*session.Event, error) bool) {
		select {
		case r.started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		yield(nil, ctx.Err())
	}
}

// newStopRouter builds a router whose turns run long enough for a test to stop
// them before the timeout would.
func newStopRouter(runner Runner) *gin.Engine {
	gin.SetMode(gin.TestMode)
	g := gin.New()
	RegisterChat(g.Group("/api/v1"), runner, 30*time.Second)
	return g
}

// waitStarted fails the test when the turn has not begun in time.
func waitStarted(t *testing.T, runner *blockingRunner) {
	t.Helper()
	select {
	case <-runner.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the turn never started")
	}
}

// TestStreamStopEndsWithACanceledEvent verifies that stopping a streamed turn
// cancels it and ends the stream with a canceled event and the usual metrics
// and done — not with an error, since a stop is not a failure.
func TestStreamStopEndsWithACanceledEvent(t *testing.T) {
	runner := &blockingRunner{started: make(chan struct{}, 1)}
	srv := httptest.NewServer(newStopRouter(runner))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/api/v1/chat/stream", "application/json",
		strings.NewReader(`{"message":"a long task","session_id":"sess-1","user_id":"u1"}`))
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer resp.Body.Close()
	waitStarted(t, runner)

	stop, err := http.Post(srv.URL+"/api/v1/chat/sess-1/stop?user_id=u1", "", nil)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	_ = stop.Body.Close()
	if stop.StatusCode != http.StatusNoContent {
		t.Fatalf("stop status = %d, want 204", stop.StatusCode)
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	body := string(raw)
	for _, want := range []string{"event: canceled", "event: metrics", "event: done"} {
		if !strings.Contains(body, want) {
			t.Errorf("the stream is missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "event: error") {
		t.Errorf("a stop should not read as an error:\n%s", body)
	}
}

// TestChatStopAnswersCanceled verifies that the blocking endpoint answers a
// stopped turn with 200 and canceled set, so a client can tell it apart from a
// failure.
func TestChatStopAnswersCanceled(t *testing.T) {
	runner := &blockingRunner{started: make(chan struct{}, 1)}
	srv := httptest.NewServer(newStopRouter(runner))
	defer srv.Close()

	type result struct {
		resp *http.Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := http.Post(srv.URL+"/api/v1/chat", "application/json",
			strings.NewReader(`{"message":"a long task","session_id":"sess-2","user_id":"u2"}`))
		done <- result{resp, err}
	}()
	waitStarted(t, runner)

	stop, err := http.Post(srv.URL+"/api/v1/chat/sess-2/stop?user_id=u2", "", nil)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	_ = stop.Body.Close()
	if stop.StatusCode != http.StatusNoContent {
		t.Fatalf("stop status = %d, want 204", stop.StatusCode)
	}

	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("chat: %v", got.err)
		}
		defer got.resp.Body.Close()
		var body struct {
			Canceled bool `json:"canceled"`
		}
		if err := json.NewDecoder(got.resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got.resp.StatusCode != http.StatusOK || !body.Canceled {
			t.Fatalf("chat = %d canceled=%v, want 200 canceled=true", got.resp.StatusCode, body.Canceled)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stopped turn never ended")
	}
}

// TestStopWithoutARunningTurn verifies that a stop for a conversation with no
// turn running answers with not found, and that a turn is forgotten once it is
// over — a stale registration would let a stop fire into a finished turn.
func TestStopWithoutARunningTurn(t *testing.T) {
	g := newStopRouter(&metaRunner{})
	resp := httptest.NewRecorder()
	g.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/v1/chat/nothing/stop", nil))
	if resp.Code != http.StatusNotFound {
		t.Fatalf("stop with no turn = %d, want 404", resp.Code)
	}
}

// TestTurnsRegisterAndForget verifies the registry contract the stop endpoint
// stands on: a turn is addressable by its conversation while it runs and gone
// once it ends.
func TestTurnsRegisterAndForget(t *testing.T) {
	turns := newActiveTurns()
	var cancelled bool
	cancel := func() { cancelled = true }

	turn := turns.begin("u1", "s1", cancel)
	if !turns.stop("u1", "s1") {
		t.Fatal("a registered turn should be stoppable")
	}
	if !cancelled || !turn.stopped.Load() {
		t.Fatal("a stop should set the flag and cancel the turn")
	}
	if turns.stop("u2", "s1") {
		t.Fatal("a stop must not reach another user's turn")
	}
	if turns.stop("u1", "s2") {
		t.Fatal("a stop must not reach another conversation")
	}

	turns.end("u1", "s1", turn)
	if turns.stop("u1", "s1") {
		t.Fatal("a finished turn should no longer be stoppable")
	}
}
