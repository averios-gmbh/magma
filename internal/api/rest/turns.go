package rest

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

// activeTurns tracks the turns a user has running, so a stop request can cancel
// one from outside its own request — the client that stops a turn is not the
// request that runs it. The key is the user and the conversation, the pair the
// chat endpoints key a conversation by; a client runs one turn per
// conversation, so a turn can be addressed by the conversation alone.
type activeTurns struct {
	mu    sync.Mutex
	turns map[string]*activeTurn
}

// activeTurn is one running turn: how to cancel it, and whether a stop has
// asked for it. The flag lets the stream and the blocking turn tell a user stop
// from a failure — a stop is answered with a "canceled" event, a failure with
// an error.
type activeTurn struct {
	cancel  context.CancelFunc
	stopped atomic.Bool
}

func newActiveTurns() *activeTurns {
	return &activeTurns{turns: map[string]*activeTurn{}}
}

// begin registers a turn under the conversation and returns its handle. A
// second turn on the same conversation replaces the first, so a stop always
// reaches the newest.
func (a *activeTurns) begin(userID, sessionID string, cancel context.CancelFunc) *activeTurn {
	turn := &activeTurn{cancel: cancel}
	a.mu.Lock()
	a.turns[turnKey(userID, sessionID)] = turn
	a.mu.Unlock()
	return turn
}

// end forgets a turn once it is over, provided it is still the registered one:
// a turn replaced by a newer one on the same conversation must not unregister
// the newer turn.
func (a *activeTurns) end(userID, sessionID string, turn *activeTurn) {
	a.mu.Lock()
	key := turnKey(userID, sessionID)
	if a.turns[key] == turn {
		delete(a.turns, key)
	}
	a.mu.Unlock()
}

// stop cancels the running turn of a conversation and reports whether there was
// one to stop; a conversation with no turn running leaves a stop with nothing
// to do.
func (a *activeTurns) stop(userID, sessionID string) bool {
	a.mu.Lock()
	turn, ok := a.turns[turnKey(userID, sessionID)]
	if ok {
		turn.stopped.Store(true)
	}
	a.mu.Unlock()
	if ok {
		turn.cancel()
	}
	return ok
}

// turnKey identifies a running turn by the user and the conversation.
func turnKey(userID, sessionID string) string {
	return userID + "\x00" + sessionID
}

// beginTurn derives the context of a turn from the request, registers it so a
// stop request can cancel it, and returns the turn with a function that ends
// and unregisters it — the caller defers that function. The timeout still
// bounds the turn, so a turn the user never stops cannot run forever.
func beginTurn(c *gin.Context, turns *activeTurns, userID, sessionID string, timeout time.Duration) (context.Context, *activeTurn, func()) {
	base, cancel := context.WithCancel(c.Request.Context())
	ctx, timer := context.WithTimeout(base, timeout)
	turn := turns.begin(userID, sessionID, cancel)
	end := func() {
		turns.end(userID, sessionID, turn)
		timer()
		cancel()
	}
	return ctx, turn, end
}
