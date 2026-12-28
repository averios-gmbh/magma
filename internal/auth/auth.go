// Package auth holds the API auth providers: the seam the service uses to
// decide who a request acts as. The API group runs behind one provider's
// middleware, which either rejects the request or records the acting user on
// the context; the handlers read that user with User. Three providers ship:
// the open one (the local-use default — every request passes, no user
// recorded), the bearer one (a static token on every call) and the Kratos
// one (a browser session cookie validated against a Kratos server, whose
// identity is the acting user).
//
// The provider is chosen by auth.provider in the config; an empty value
// derives it from auth.token, so a deployment that only ever set the token
// keeps running in the bearer mode it was configured for.
package auth

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// The provider names auth.provider takes.
const (
	// ProviderOpen is the local-use mode: no credential, no user recorded.
	ProviderOpen = "open"
	// ProviderBearer is the static-token mode: one shared token on every
	// call.
	ProviderBearer = "bearer"
	// ProviderKratos is the session-cookie mode: the browser's Kratos
	// session is the credential, the identity the user.
	ProviderKratos = "kratos"
)

// The context keys the middleware record on a request.
const (
	// UserContext carries the acting user the middleware resolved.
	UserContext = "auth.user"
	// TraitsContext carries the identity traits the Kratos provider
	// resolved, for the endpoint that reports the signed-in identity.
	TraitsContext = "auth.traits"
)

// Provider authenticates API requests and resolves the acting user.
type Provider interface {
	// Name reports the provider's config name: "open", "bearer" or
	// "kratos".
	Name() string
	// Middleware guards the API group: it either rejects the request or
	// records the acting user on the context (UserContext, and for Kratos
	// the TraitsContext too).
	Middleware() gin.HandlerFunc
	// Config is the public /auth/config payload — what the chat UI needs
	// before it makes any call. It discloses the mode and the URLs the
	// login lives at, never a credential.
	Config() gin.H
}

// User reports the acting user a middleware recorded, or "" when none was
// — the open mode, or an endpoint outside the authenticated group.
func User(c *gin.Context) string { return c.GetString(UserContext) }

// Traits reports the identity traits a middleware recorded, or nil.
func Traits(c *gin.Context) map[string]any {
	value, ok := c.Get(TraitsContext)
	if !ok {
		return nil
	}
	traits, _ := value.(map[string]any)
	return traits
}

// Build returns the provider the config asks for. An empty name derives the
// provider from the token — a set token is the bearer mode, an empty one the
// open mode — the backward-compatible reading of the old auth.token. A name
// that contradicts its credentials (the open provider with a token, the
// bearer provider without one, the Kratos provider with a token) or an
// unknown name is an error the service refuses to start on.
func Build(name, token, kratosURL, loginURL string) (Provider, error) {
	name = strings.TrimSpace(strings.ToLower(name))
	token = strings.TrimSpace(token)
	switch name {
	case "":
		if token != "" {
			return Bearer{token: token}, nil
		}
		return Open{}, nil
	case ProviderOpen:
		if token != "" {
			return nil, fmt.Errorf("auth: the open provider takes no token; unset auth.token or pick the bearer provider")
		}
		return Open{}, nil
	case ProviderBearer:
		if token == "" {
			return nil, fmt.Errorf("auth: the bearer provider needs auth.token")
		}
		return Bearer{token: token}, nil
	case ProviderKratos:
		if token != "" {
			return nil, fmt.Errorf("auth: the kratos provider takes no token; unset auth.token — sign-in is the credential")
		}
		return NewKratos(kratosURL, loginURL)
	default:
		return nil, fmt.Errorf("auth: unknown provider %q (want open, bearer or kratos)", name)
	}
}

// Open is the local-use provider: every request passes and no user is
// recorded, so the handlers fall back to the caller's user_id. It is the
// default the service runs when no auth is configured.
type Open struct{}

// Name reports the provider name.
func (Open) Name() string { return ProviderOpen }

// Middleware returns a no-op guard: the API is open.
func (Open) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) { c.Next() }
}

// Config reports the open mode: no token is required.
func (Open) Config() gin.H {
	return gin.H{"provider": ProviderOpen, "static_token": false}
}

// Bearer is the static-token provider: one shared token is required as an
// "Authorization: Bearer <token>" header on every call. It is what the
// service ran before the provider seam existed — an auth.token with no
// provider set derives to it.
type Bearer struct{ token string }

// Name reports the provider name.
func (b Bearer) Name() string { return ProviderBearer }

// Middleware returns the bearer guard: a missing or wrong token is a 401.
func (b Bearer) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		const prefix = "Bearer "
		header := c.GetHeader("Authorization")
		if !strings.HasPrefix(header, prefix) || strings.TrimSpace(header[len(prefix):]) != b.token {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.Next()
	}
}

// Config reports the bearer mode: a token is required, never the token.
func (b Bearer) Config() gin.H {
	return gin.H{"provider": ProviderBearer, "static_token": b.token != ""}
}
