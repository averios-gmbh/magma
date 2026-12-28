package rest

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// BearerAuth returns middleware that requires an "Authorization: Bearer <token>"
// header when a token is configured. An empty token yields a no-op middleware,
// so the baseline service is open for local use and a deployment can lock it
// down with a single config value.
func BearerAuth(token string) gin.HandlerFunc {
	token = strings.TrimSpace(token)
	return func(c *gin.Context) {
		if token == "" {
			c.Next()
			return
		}
		const prefix = "Bearer "
		header := c.GetHeader("Authorization")
		if !strings.HasPrefix(header, prefix) || strings.TrimSpace(header[len(prefix):]) != token {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.Next()
	}
}

// RegisterAuthConfig registers the public endpoint the chat UI reads at boot
// to learn whether the service requires a bearer token:
//
//	GET /auth/config  {static_token}
//
// It sits outside the authenticated groups — the UI needs the answer before
// it makes any call — and discloses nothing but whether a token is set.
func RegisterAuthConfig(group *gin.RouterGroup, staticToken string) {
	group.GET("/auth/config", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"static_token": strings.TrimSpace(staticToken) != "",
		})
	})
}

// RegisterDataTokens registers the endpoint that mints the short-lived
// tokens the sandboxed document tabs authenticate with:
//
//	POST /auth/data-token  {token, user_id, expires_at}
//
// It runs behind the API group's auth — the bearer token when one is
// configured — so only an authenticated caller can mint, and the token is
// bound to the user the call acts as: the workspace it may touch is the one
// the caller already acts as.
func RegisterDataTokens(group *gin.RouterGroup, tokens *DataTokens) {
	group.POST("/auth/data-token", func(c *gin.Context) {
		userID := resolveUser(c.Query("user_id"))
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
