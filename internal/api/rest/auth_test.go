package rest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/averios-gmbh/magma/internal/tools"
	"github.com/gin-gonic/gin"
)

// TestResolveUser covers the user a request acts as: the explicit id when
// the caller names one, the default otherwise.
func TestResolveUser(t *testing.T) {
	if got := resolveUser("someone"); got != "someone" {
		t.Errorf("resolveUser explicit = %q, want someone", got)
	}
	if got := resolveUser(""); got != DefaultUser {
		t.Errorf("resolveUser empty = %q, want %q", got, DefaultUser)
	}
	if got := resolveUser("   "); got != DefaultUser {
		t.Errorf("resolveUser blank = %q, want %q", got, DefaultUser)
	}
}

func TestDataTokens(t *testing.T) {
	s := NewDataTokens()
	tok, err := s.Issue("user-1", time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if len(tok) != 48 {
		t.Errorf("token = %q, want 48 hex characters", tok)
	}
	owner, ok := s.Lookup(tok)
	if !ok || owner != "user-1" {
		t.Errorf("Lookup = %q/%v, want user-1/true", owner, ok)
	}
	if _, ok := s.Lookup("nope"); ok {
		t.Error("Lookup of an unknown token reported ok")
	}

	// An expired token is not one.
	expiring, _ := s.Issue("user-2", 20*time.Millisecond)
	time.Sleep(60 * time.Millisecond)
	if _, ok := s.Lookup(expiring); ok {
		t.Error("Lookup of an expired token reported ok")
	}

	// A nil store holds no tokens and mints none.
	var nilStore *DataTokens
	if _, ok := nilStore.Lookup(tok); ok {
		t.Error("nil store Lookup reported ok")
	}
	if _, err := nilStore.Issue("u", time.Hour); err == nil {
		t.Error("nil store Issue reported no error")
	}
}

func TestDataTokenForcesWorkspace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	ws, err := tools.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	tokens := NewDataTokens()
	tok, err := tokens.Issue("user-1", time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	g := gin.New()
	// No static token configured: the data token is the only credential.
	RegisterData(g.Group("/api/v1"), ws, FilesConfig{}, "", tokens, nil)

	// A store with the data token and no user_id lands in the owner's
	// workspace, and the response reports the owner.
	w := putData(t, g, "/api/v1/files/data?path=data/x.json&token="+tok, `{"a":1}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("store status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var resp struct {
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.UserID != "user-1" {
		t.Errorf("store user_id = %q, want user-1", resp.UserID)
	}
	if _, err := os.Stat(filepath.Join(root, "user-1", "data", "x.json")); err != nil {
		t.Errorf("stored file missing: %v", err)
	}

	// A user_id in the query cannot move the write elsewhere.
	w = putData(t, g, "/api/v1/files/data?user_id=user-2&path=y.json&token="+tok, `{}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("forced store status = %d, want 200", w.Code)
	}
	if _, err := os.Stat(filepath.Join(root, "user-1", "y.json")); err != nil {
		t.Errorf("forced file missing in the owner's workspace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "user-2", "y.json")); err == nil {
		t.Error("the forced write landed in another user's workspace")
	}

	// The read-back works with the token.
	w = httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/files/data?path=y.json&token="+tok, nil))
	if w.Code != http.StatusOK {
		t.Errorf("read status = %d, want 200", w.Code)
	}

	// Once a static token is configured, a garbage token matches neither
	// credential and is refused — while the data token still works next to
	// it, and the open-mode router above stays open for tokenless callers.
	g2 := gin.New()
	RegisterData(g2.Group("/api/v1"), ws, FilesConfig{}, "sekret", tokens, nil)
	w = putData(t, g2, "/api/v1/files/data?path=z.json&token=nope", `{}`, nil)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("unknown token status = %d, want 401", w.Code)
	}
	w = putData(t, g2, "/api/v1/files/data?path=z.json&token="+tok, `{}`, nil)
	if w.Code != http.StatusOK {
		t.Errorf("data token beside a static token: status = %d, want 200", w.Code)
	}
}

func TestDataTokenEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokens := NewDataTokens()
	g := gin.New()
	RegisterDataTokens(g.Group("/api/v1"), tokens)

	// The minted token binds to the user the call acts as.
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/auth/data-token?user_id=user-1", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("mint status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var resp struct {
		Token     string `json:"token"`
		UserID    string `json:"user_id"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.UserID != "user-1" || resp.Token == "" || resp.ExpiresAt == "" {
		t.Errorf("mint response = %+v, want the caller's token", resp)
	}
	if owner, ok := tokens.Lookup(resp.Token); !ok || owner != "user-1" {
		t.Errorf("minted token resolves to %q/%v, want user-1/true", owner, ok)
	}

	// Without a user_id the mint binds to the default user.
	w = httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/auth/data-token", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("mint status = %d, want 200", w.Code)
	}
	var plain struct {
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &plain); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if plain.UserID != DefaultUser {
		t.Errorf("mint without user_id = %q, want %q", plain.UserID, DefaultUser)
	}
}

// TestAuthConfig covers the boot endpoint the chat UI reads: it reports
// whether the service requires a bearer token — as a flag, never as the
// token itself.
func TestAuthConfig(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Open mode: no token is required.
	g := gin.New()
	RegisterAuthConfig(g.Group("/api/v1"), "")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/config", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if body := w.Body.String(); !strings.Contains(body, `"static_token":false`) {
		t.Errorf("/auth/config = %s, want static_token false", body)
	}

	// A configured token: the endpoint reports the flag and never the value.
	g = gin.New()
	RegisterAuthConfig(g.Group("/api/v1"), "sekret")
	w = httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/config", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if body := w.Body.String(); !strings.Contains(body, `"static_token":true`) ||
		strings.Contains(body, "sekret") {
		t.Errorf("/auth/config = %s, want static_token true and never the token", body)
	}
}
