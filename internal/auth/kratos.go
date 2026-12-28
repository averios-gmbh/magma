package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// defaultKratosCookie is the session cookie Kratos sets on the browser and
// the service validates: the cookie rides the request, the service asks
// Kratos who the session belongs to, and the identity is the user.
const defaultKratosCookie = "ory_kratos_session"

// kratosHTTPTimeout bounds one call to Kratos — a whoami or a logout flow.
// A session check that hangs must not hold the request with it.
const kratosHTTPTimeout = 10 * time.Second

// identity is the slice of a Kratos identity the service uses: its id, the
// acting user, and its traits, the display name the chat UI shows.
type identity struct {
	ID     string         `json:"id"`
	Traits map[string]any `json:"traits"`
}

// Kratos authenticates the browser session cookie against a Kratos server:
// the cookie rides the request, the service asks Kratos who the session is
// (GET /sessions/whoami), and the identity is the acting user. The provider
// speaks plain net/http — no Ory client — because all it needs is the
// session validation and the browser logout flow, both plain HTTP and JSON.
//
// The session is checked per request, with no cache: a session that ends at
// Kratos ends here with it, and a long-lived credential is never cached past
// its life. The cost is one whoami per API call, which is the price the
// browser session model pays.
type Kratos struct {
	url      string // the Kratos public API base, trimmed of its trailing slash
	loginURL string // the deployment's login page; empty leaves the raw flow endpoint
	cookie   string // the session cookie name
	client   *http.Client
}

// NewKratos returns the Kratos provider for a public API base. The url is
// required — a provider with nowhere to validate is an error the service
// refuses to start on — and the loginURL is optional: it is where the chat
// UI sends an unauthenticated browser, and an empty one leaves the raw Kratos
// flow endpoint as the destination.
func NewKratos(base, loginURL string) (*Kratos, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		return nil, fmt.Errorf("auth: the kratos provider needs auth.kratos.url")
	}
	if _, err := url.Parse(base); err != nil {
		return nil, fmt.Errorf("auth: bad auth.kratos.url: %w", err)
	}
	return &Kratos{
		url:      strings.TrimRight(base, "/"),
		loginURL: strings.TrimSpace(loginURL),
		cookie:   defaultKratosCookie,
		client: &http.Client{
			Timeout: kratosHTTPTimeout,
			// The logout calls must not be redirected into a place the
			// proxy does not control, so a follow-up never chases a
			// Location.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// Name reports the provider name.
func (k *Kratos) Name() string { return ProviderKratos }

// CookieName reports the session cookie the provider validates.
func (k *Kratos) CookieName() string { return k.cookie }

// Config reports the kratos mode: the sign-in mode, the URLs the login lives
// at, and never a credential. The UI reads it at boot to decide between the
// signed-in header and the sign-in redirect.
func (k *Kratos) Config() gin.H {
	return gin.H{
		"provider":     ProviderKratos,
		"static_token": false,
		"kratos_url":   k.url,
		"login_url":    k.loginURL,
	}
}

// Middleware returns the session guard: the request carries the session
// cookie, Kratos says who the session is, and the identity is the acting
// user. A missing cookie, an invalid or expired session, or an unreachable
// Kratos is a 401 — the chat UI routes the browser to the login page.
func (k *Kratos) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		cookie, err := c.Request.Cookie(k.cookie)
		if err != nil || strings.TrimSpace(cookie.Value) == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		idn, err := k.whoami(c.Request.Context(), cookie.Value)
		if err != nil || idn == nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.Set(UserContext, idn.ID)
		c.Set(TraitsContext, idn.Traits)
		c.Next()
	}
}

// SessionUser reports the identity the request's session cookie belongs to.
// It is the credential the view endpoint accepts beside the data token: a
// top-level navigation from the chat page carries the cookie, and the
// identity is the owner the request acts as. The data endpoints do not take
// it — a sandboxed document's fetches run from an opaque origin and carry no
// cookie — so only the view endpoint is handed this.
func (k *Kratos) SessionUser(c *gin.Context) (string, bool) {
	cookie, err := c.Request.Cookie(k.cookie)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return "", false
	}
	idn, err := k.whoami(c.Request.Context(), cookie.Value)
	if err != nil || idn == nil {
		return "", false
	}
	return idn.ID, true
}

// whoami asks Kratos who a session belongs to: GET /sessions/whoami with the
// session cookie. A 200 carries the identity; anything else — a 401, an
// unreachable server, a malformed answer — is not an authenticated request.
func (k *Kratos) whoami(ctx context.Context, session string) (*identity, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url+"/sessions/whoami", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.AddCookie(&http.Cookie{Name: k.cookie, Value: session})
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the session check answered %d", resp.StatusCode)
	}
	var answer struct {
		Identity *identity `json:"identity"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&answer); err != nil {
		return nil, err
	}
	if answer.Identity == nil || strings.TrimSpace(answer.Identity.ID) == "" {
		return nil, errors.New("the session check carried no identity")
	}
	return answer.Identity, nil
}

// LogoutURL mints the one-time logout URL of a browser logout flow: Kratos
// answers with the URL the browser is sent to, carrying the token that
// invalidates the session. The return_to is where Kratos sends the browser
// once the session is cleared.
func (k *Kratos) LogoutURL(ctx context.Context, session, returnTo string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		k.url+"/self-service/logout/browser?return_to="+url.QueryEscape(returnTo), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.AddCookie(&http.Cookie{Name: k.cookie, Value: session})
	resp, err := k.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the logout flow answered %d", resp.StatusCode)
	}
	var flow struct {
		LogoutURL string `json:"logout_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&flow); err != nil {
		return "", err
	}
	if strings.TrimSpace(flow.LogoutURL) == "" {
		return "", errors.New("the logout flow carried no logout URL")
	}
	return flow.LogoutURL, nil
}

// LogoutCookies runs the one-time logout URL with the session cookie and
// reports the cookies Kratos answers with — the cleared session and the
// refreshed CSRF token alike — for the logout proxy to hand back to the
// browser.
func (k *Kratos) LogoutCookies(ctx context.Context, logoutURL, session string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, logoutURL, nil)
	if err != nil {
		return nil, err
	}
	req.AddCookie(&http.Cookie{Name: k.cookie, Value: session})
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return resp.Header["Set-Cookie"], nil
}
