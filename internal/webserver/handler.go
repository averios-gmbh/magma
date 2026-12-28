package webserver

import "github.com/gin-gonic/gin"

// Handler is one endpoint the server registers on the router or the api
// group: the gin handler, the HTTP method and the path.
type Handler struct {
	Handler      gin.HandlerFunc
	Method       string
	RelativePath string
}
