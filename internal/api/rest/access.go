package rest

import (
	"net/http"
	"strings"

	"github.com/averios-gmbh/magma/internal/filemeta"
	"github.com/averios-gmbh/magma/internal/tools"
	"github.com/gin-gonic/gin"
)

// accessDir resolves the workspace directory a request may touch, and checks
// the grant when the request reaches into another user's tree.
//
// The acting user is the authenticated identity when the provider recorded
// one — the kratos mode — and otherwise the user_id query parameter, the
// bearer token or the open API authenticating the request itself; a data
// token (forcedOwner, the workspace a minted token binds) authenticates as
// the user it was minted for. The ?owner= query names
// the tree to reach into: when it differs from the actor, the actor must hold
// the perm on the path — an access entry on it or on one of its ancestor
// directories, see filemeta — and the request then lands in the owner's
// workspace. The owner's own workspace is always reachable; without the
// metadata store no grant can exist, so a cross-user request is refused.
//
// On failure it aborts the request and reports false, like userDir.
func accessDir(ws *tools.Workspace, c *gin.Context, meta filemeta.Store, forcedOwner, rel, perm string) (owner, dir string, ok bool) {
	actor := effectiveUser(c, c.Query("user_id"))
	if forcedOwner != "" {
		actor = forcedOwner
	}
	target := strings.TrimSpace(c.Query("owner"))
	if target == "" || target == actor {
		d, err := ws.Dir(actor)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return "", "", false
		}
		return actor, d, true
	}
	if rel == "" {
		abort(c, http.StatusBadRequest, "a path is required to reach into another user's workspace")
		return "", "", false
	}
	if meta == nil {
		abort(c, http.StatusForbidden, "file sharing needs the metadata store (sessions.mongo_uri)")
		return "", "", false
	}
	// The actor becomes the house claims the access filter runs on: the
	// user id, the fixed tenant, no groups until the service has a group
	// source.
	allowed, err := meta.CanAccess(c.Request.Context(), filemeta.NewActorClaims(actor), target, rel, perm)
	if err != nil {
		abort(c, http.StatusInternalServerError, "check the access grant: "+err.Error())
		return "", "", false
	}
	if !allowed {
		abort(c, http.StatusForbidden,
			target+" did not grant you "+perm+" access to "+rel)
		return "", "", false
	}
	d, err := ws.Dir(target)
	if err != nil {
		abort(c, http.StatusBadRequest, err.Error())
		return "", "", false
	}
	return target, d, true
}
