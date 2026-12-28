package rest

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

// errNoTokenStore reports a mint request on a router without a store.
var errNoTokenStore = errors.New("no data-token store configured")

// DataTokenTTL is how long a minted data token stays valid: 24 hours, long
// enough for a working session, so a token never outlives the day it was
// minted.
const DataTokenTTL = 24 * time.Hour

// dataToken is one minted token: the workspace it may touch and when it dies.
type dataToken struct {
	userID  string
	expires time.Time
}

// DataTokens mints and looks up the short-lived tokens the interactive
// documents open in a tab authenticate with. A sandboxed document runs with
// an opaque origin, so its fetches to the data endpoints are cross-site and
// carry no credentials on their own — a token bound to the acting user is
// minted, put in the tab's URL, and the document passes it as ?token= like
// it passes the static token. The store is in-memory and per instance: a
// token works on the service that minted it.
type DataTokens struct {
	mu     sync.Mutex
	tokens map[string]dataToken
}

// NewDataTokens returns an empty store.
func NewDataTokens() *DataTokens {
	return &DataTokens{tokens: make(map[string]dataToken)}
}

// Issue mints a token bound to userID that stays valid for ttl and returns
// it. Expired entries are swept on the way, so a long-running service does
// not accumulate the tokens of tabs nobody opened anymore.
func (s *DataTokens) Issue(userID string, ttl time.Duration) (string, error) {
	if s == nil {
		return "", errNoTokenStore
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.tokens {
		if now.After(v.expires) {
			delete(s.tokens, k)
		}
	}
	s.tokens[token] = dataToken{userID: userID, expires: now.Add(ttl)}
	return token, nil
}

// Lookup returns the user a token belongs to. An unknown or expired token is
// not one; a nil store holds none, which keeps the endpoints working on the
// static token alone when nobody ever mints a data token.
func (s *DataTokens) Lookup(token string) (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.tokens[token]
	if !ok {
		return "", false
	}
	if time.Now().After(entry.expires) {
		delete(s.tokens, token)
		return "", false
	}
	return entry.userID, true
}
