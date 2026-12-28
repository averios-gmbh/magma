package rest

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/averios-gmbh/magma/internal/auth"
	"github.com/averios-gmbh/magma/internal/log"
	"github.com/gin-gonic/gin"
)

// RegisterAuthConfig registers the public endpoint the chat UI reads at boot
// to learn which auth mode the service runs in — the provider's config
// payload: the mode, whether a bearer token is required, and, for the
// Kratos mode, the URLs the login lives at. It discloses no credential.
//
// It sits outside the authenticated groups — the UI needs the answer before
// anyone is signed in.
func RegisterAuthConfig(group *gin.RouterGroup, provider auth.Provider) {
	group.GET("/auth/config", func(c *gin.Context) {
		c.JSON(http.StatusOK, provider.Config())
	})
}

// RegisterMe registers the endpoint that reports the signed-in identity:
//
//	GET /me  {id, traits}
//
// It only makes sense behind the Kratos middleware, which records the
// identity on the request; without one it is not registered. The UI reads it
// at boot to decide between the signed-in header and the sign-in redirect,
// and the traits carry the display name.
func RegisterMe(group *gin.RouterGroup) {
	group.GET("/me", func(c *gin.Context) {
		id := auth.User(c)
		if id == "" {
			abort(c, http.StatusUnauthorized, "unauthorized")
			return
		}
		resp := gin.H{"id": id}
		if traits := auth.Traits(c); traits != nil {
			resp["traits"] = traits
		}
		c.JSON(http.StatusOK, resp)
	})
}

// RegisterLogoutProxy registers the same-origin logout fallback the chat UI
// uses when its cross-origin Kratos flow fetch fails — a network error, or
// CORS refusing the call from the page's origin:
//
//	GET /auth/logout?return_to=<the app's url>
//
// It drives Kratos' browser logout server-side, the way the UI drives it in
// the browser: the flow endpoint mints the one-time logout URL, and a GET on
// that URL invalidates the session, clears the cookie on the response and
// redirects onward. The session cookie rides the incoming request, so no
// credential crosses an origin and no CSRF token is involved — every call to
// Kratos is a GET. The cookie clearing Kratos answers with is handed back to
// the browser verbatim, and the browser lands on the app signed out.
//
// It sits outside the authenticated group: a browser whose session has
// already expired must still get the redirect back to the app rather than a
// 401 to stare at. The return_to is confined to the app's own origin.
func RegisterLogoutProxy(group *gin.RouterGroup, kratos *auth.Kratos) {
	group.GET("/auth/logout", func(c *gin.Context) {
		returnTo := logoutReturnTo(c)
		cookie, err := c.Request.Cookie(kratos.CookieName())
		if err != nil || strings.TrimSpace(cookie.Value) == "" {
			// No session to log out: the app reloads signed out.
			c.Redirect(http.StatusSeeOther, returnTo)
			return
		}
		logoutURL, err := kratos.LogoutURL(c.Request.Context(), cookie.Value, returnTo)
		if err != nil {
			// The flow could not be minted — Kratos unreachable or a bad
			// answer. Send the browser back anyway; the session check on
			// the app reports whatever state the session is in.
			log.Warnf("magma: the logout flow failed: %v", err)
			c.Redirect(http.StatusSeeOther, returnTo)
			return
		}
		cookies, err := kratos.LogoutCookies(c.Request.Context(), logoutURL, cookie.Value)
		if err != nil {
			log.Warnf("magma: the logout failed: %v", err)
			c.Redirect(http.StatusSeeOther, returnTo)
			return
		}
		// Add, not set: every cookie Kratos answered with rides back —
		// the cleared session and the refreshed CSRF token alike.
		for _, v := range cookies {
			c.Writer.Header().Add("Set-Cookie", v)
		}
		c.Redirect(http.StatusSeeOther, returnTo)
	})
}

// logoutReturnTo confines the logout redirect to the app itself: a path of
// the app's own origin, or the app root. A crafted link must not turn the
// endpoint into an open redirect.
func logoutReturnTo(c *gin.Context) string {
	ret := strings.TrimSpace(c.Query("return_to"))
	if ret == "" {
		return "/"
	}
	if strings.HasPrefix(ret, "/") && !strings.HasPrefix(ret, "//") && !strings.HasPrefix(ret, `/\`) {
		return ret
	}
	u, err := url.Parse(ret)
	if err != nil || u.Host == "" || u.Host != c.Request.Host {
		return "/"
	}
	if u.Path == "" {
		return "/"
	}
	return ret
}

// RegisterDataTokens registers the endpoint that mints the short-lived
// tokens the sandboxed document tabs authenticate with:
//
//	POST /auth/data-token  {token, user_id, expires_at}
//
// It runs behind the API group's auth — the provider's middleware — so only
// an authenticated caller can mint, and the token is bound to the user the
// call acts as: the workspace it may touch is the one the caller already
// acts as. Under Kratos that is the signed-in identity, which an explicit
// user_id cannot override.
func RegisterDataTokens(group *gin.RouterGroup, tokens *DataTokens) {
	group.POST("/auth/data-token", func(c *gin.Context) {
		userID := effectiveUser(c, c.Query("user_id"))
		token, err := tokens.Issue(userID, DataTokenTTL)
		if err != nil {
			abort(c, http.StatusInternalServerError, err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"token":      token,
			"user_id":    userID,
			"expires_at": time.Now().Add(DataTokenTTL).UTC().Format(time.RFC3339),
		})
	})
}
