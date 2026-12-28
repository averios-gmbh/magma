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

	"github.com/averios-gmbh/magma/internal/auth"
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

// TestEffectiveUser covers the user a request acts as under the provider
// seam: the recorded identity wins, and the explicit id only decides when no
// identity was recorded — the open and bearer modes record none.
func TestEffectiveUser(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// No identity recorded: the explicit id, else the default.
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	if got := effectiveUser(c, "someone"); got != "someone" {
		t.Errorf("effectiveUser explicit = %q, want someone", got)
	}
	if got := effectiveUser(c, ""); got != DefaultUser {
		t.Errorf("effectiveUser empty = %q, want %q", got, DefaultUser)
	}

	// An identity recorded (the kratos mode): it wins over any explicit id,
	// so a caller cannot act as another user.
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Set(auth.UserContext, "id-123")
	if got := effectiveUser(c, "someone"); got != "id-123" {
		t.Errorf("effectiveUser with identity = %q, want id-123", got)
	}
	if got := effectiveUser(c, ""); got != "id-123" {
		t.Errorf("effectiveUser with identity, no explicit = %q, want id-123", got)
	}
}

// TestTokenAuthSignedIn covers the view and data credential policy behind
// sign-in: a data token or the session credential authenticates, and a
// request without one is refused — the endpoints do not fall open the way
// they do in the open and bearer modes.
func TestTokenAuthSignedIn(t *testing.T) {
	tokens := NewDataTokens()
	tok, err := tokens.Issue("user-1", time.Hour)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	gin.SetMode(gin.TestMode)

	// A data token works and forces the workspace it was minted for.
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPut, "/?token="+tok, nil)
	if owner, ok := tokenAuth(c, "", tokens, true, nil); !ok || owner != "user-1" {
		t.Errorf("data token = %q/%v, want user-1/true", owner, ok)
	}

	// The session credential — the view endpoint's cookie check —
	// authenticates as the identity it reports.
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	sessionUser := func(*gin.Context) (string, bool) { return "id-9", true }
	if owner, ok := tokenAuth(c, "", tokens, true, sessionUser); !ok || owner != "id-9" {
		t.Errorf("session credential = %q/%v, want id-9/true", owner, ok)
	}

	// Behind sign-in, a request without a credential is refused — not open.
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	if owner, ok := tokenAuth(c, "", tokens, true, nil); ok || owner != "" {
		t.Errorf("tokenless behind sign-in = %q/%v, want \"\"/false", owner, ok)
	}

	// A session check that fails is refused too.
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	failing := func(*gin.Context) (string, bool) { return "", false }
	if owner, ok := tokenAuth(c, "", tokens, true, failing); ok || owner != "" {
		t.Errorf("failed session = %q/%v, want \"\"/false", owner, ok)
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
	RegisterData(g.Group("/api/v1"), ws, FilesConfig{}, "", tokens, nil, false)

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
	RegisterData(g2.Group("/api/v1"), ws, FilesConfig{}, "sekret", tokens, nil, false)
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
	RegisterAuthConfig(g.Group("/api/v1"), auth.Open{})
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/config", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if body := w.Body.String(); !strings.Contains(body, `"static_token":false`) {
		t.Errorf("/auth/config = %s, want static_token false", body)
	}

	// A configured token: the endpoint reports the flag and never the value.
	bearer, err := auth.Build("bearer", "sekret", "", "")
	if err != nil {
		t.Fatalf("Build bearer: %v", err)
	}
	g = gin.New()
	RegisterAuthConfig(g.Group("/api/v1"), bearer)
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
