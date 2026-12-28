package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// goodSession is the session cookie value the fake Kratos accepts.
const goodSession = "good-session"

// theIdentity is the identity the fake Kratos reports for a valid session.
const theIdentity = "user-42"

// fakeKratos stands in for a Kratos server: it answers /sessions/whoami for
// the seeded session cookie, mints the browser logout flow, and runs the
// one-time logout URL. The logout URL it answers with is recorded so a test
// can drive it.
func fakeKratos(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/sessions/whoami", func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(defaultKratosCookie)
		if err != nil || cookie.Value != goodSession {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"identity":{"id":"` + theIdentity +
			`","traits":{"email":"dev@example.com","given_name":"Dee"}}}`))
	})
	mux.HandleFunc("/self-service/logout/browser", func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie(defaultKratosCookie); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// The one-time logout URL: a GET on it clears the session.
		_, _ = w.Write([]byte(`{"logout_url":"` + fakeKratosBase(r) + `/logout/once"}`))
	})
	mux.HandleFunc("/logout/once", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: defaultKratosCookie, Value: "", Path: "/", MaxAge: -1})
		w.WriteHeader(http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// fakeKratosBase is the fake server's own base URL, for minting the logout
// URL against it. The request carries it because the handler does not.
func fakeKratosBase(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// kratosRouter is a gin engine behind the provider's middleware, with a probe
// that reports the acting user and traits the middleware recorded.
func kratosRouter(t *testing.T, k *Kratos) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	g := gin.New()
	g.Use(k.Middleware())
	g.GET("/probe", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"user": User(c), "traits": Traits(c)})
	})
	return g
}

func TestKratosMiddleware(t *testing.T) {
	srv := fakeKratos(t)
	k, err := NewKratos(srv.URL, "")
	if err != nil {
		t.Fatalf("NewKratos: %v", err)
	}
	g := kratosRouter(t, k)

	// A valid session cookie authenticates: the identity is the user.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	req.AddCookie(&http.Cookie{Name: defaultKratosCookie, Value: goodSession})
	g.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid session status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"user":"`+theIdentity+`"`) {
		t.Errorf("probe = %s, want the identity as the user", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "dev@example.com") {
		t.Errorf("probe = %s, want the traits carried", w.Body.String())
	}

	// No cookie is a 401.
	w = httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/probe", nil))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("no cookie status = %d, want 401", w.Code)
	}

	// A cookie that is not a session is a 401.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/probe", nil)
	req.AddCookie(&http.Cookie{Name: defaultKratosCookie, Value: "wrong"})
	g.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("invalid session status = %d, want 401", w.Code)
	}
}

func TestKratosMiddlewareUnreachable(t *testing.T) {
	// A server that is already closed: the session check cannot reach it, so
	// the request is refused rather than waved through.
	srv := fakeKratos(t)
	k, err := NewKratos(srv.URL, "")
	if err != nil {
		t.Fatalf("NewKratos: %v", err)
	}
	srv.Close()
	g := kratosRouter(t, k)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	req.AddCookie(&http.Cookie{Name: defaultKratosCookie, Value: goodSession})
	g.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("unreachable kratos status = %d, want 401", w.Code)
	}
}

func TestKratosSessionUser(t *testing.T) {
	srv := fakeKratos(t)
	k, err := NewKratos(srv.URL, "")
	if err != nil {
		t.Fatalf("NewKratos: %v", err)
	}
	gin.SetMode(gin.TestMode)

	// A valid session reports the identity.
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Request.AddCookie(&http.Cookie{Name: defaultKratosCookie, Value: goodSession})
	if id, ok := k.SessionUser(c); !ok || id != theIdentity {
		t.Errorf("SessionUser valid = %q/%v, want %s/true", id, ok, theIdentity)
	}

	// No cookie, or a wrong one, is not a session.
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	if id, ok := k.SessionUser(c); ok || id != "" {
		t.Errorf("SessionUser no cookie = %q/%v, want \"\"/false", id, ok)
	}
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Request.AddCookie(&http.Cookie{Name: defaultKratosCookie, Value: "wrong"})
	if id, ok := k.SessionUser(c); ok || id != "" {
		t.Errorf("SessionUser wrong cookie = %q/%v, want \"\"/false", id, ok)
	}
}

func TestKratosLogoutFlow(t *testing.T) {
	srv := fakeKratos(t)
	k, err := NewKratos(srv.URL, "")
	if err != nil {
		t.Fatalf("NewKratos: %v", err)
	}
	ctx := t.Context()

	// The flow endpoint mints the one-time logout URL.
	logoutURL, err := k.LogoutURL(ctx, goodSession, "http://app.example/")
	if err != nil {
		t.Fatalf("LogoutURL: %v", err)
	}
	if !strings.Contains(logoutURL, "/logout/once") {
		t.Errorf("logout URL = %q, want the one-time URL", logoutURL)
	}

	// Running it clears the session: Kratos answers with a Set-Cookie.
	cookies, err := k.LogoutCookies(ctx, logoutURL, goodSession)
	if err != nil {
		t.Fatalf("LogoutCookies: %v", err)
	}
	if len(cookies) == 0 {
		t.Error("LogoutCookies answered with no cookie")
	}
}

func TestKratosConfig(t *testing.T) {
	k, err := NewKratos("http://kratos:4433/", "https://login.example/")
	if err != nil {
		t.Fatalf("NewKratos: %v", err)
	}
	cfg := k.Config()
	if cfg["provider"] != ProviderKratos {
		t.Errorf("provider = %v, want kratos", cfg["provider"])
	}
	if cfg["kratos_url"] != "http://kratos:4433" {
		t.Errorf("kratos_url = %v, want the base trimmed of its slash", cfg["kratos_url"])
	}
	if cfg["login_url"] != "https://login.example/" {
		t.Errorf("login_url = %v, want the configured login page", cfg["login_url"])
	}
	if cfg["static_token"] != false {
		t.Errorf("static_token = %v, want false", cfg["static_token"])
	}
}

func TestNewKratosNeedsURL(t *testing.T) {
	if _, err := NewKratos("  ", ""); err == nil {
		t.Error("NewKratos with an empty url reported no error")
	}
}

func TestBuild(t *testing.T) {
	cases := []struct {
		name                 string
		provider, token, url string
		want                 string // the provider name Build should return
		wantErr              bool
	}{
		{"empty derives open", "", "", "", ProviderOpen, false},
		{"empty derives bearer", "", "tok", "", ProviderBearer, false},
		{"open", "open", "", "", ProviderOpen, false},
		{"open refuses a token", "open", "tok", "", "", true},
		{"bearer", "bearer", "tok", "", ProviderBearer, false},
		{"bearer needs a token", "bearer", "", "", "", true},
		{"kratos", "kratos", "", "http://k:4433/", ProviderKratos, false},
		{"kratos refuses a token", "kratos", "tok", "http://k:4433/", "", true},
		{"kratos needs a url", "kratos", "", "", "", true},
		{"unknown", "oidc", "", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Build(tc.provider, tc.token, tc.url, "")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Build(%q, %q, %q) reported no error", tc.provider, tc.token, tc.url)
				}
				return
			}
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if p.Name() != tc.want {
				t.Errorf("Build provider = %q, want %q", p.Name(), tc.want)
			}
		})
	}
}
