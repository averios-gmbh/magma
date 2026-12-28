package rest

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"strings"

	"github.com/averios-gmbh/magma/internal/filemeta"
	share "github.com/averios-gmbh/magma/internal/share"
	"github.com/averios-gmbh/magma/internal/tools"
	"github.com/gin-gonic/gin"
)

// fileMetaAccess is the house access entry the share endpoints trade in: a
// permission code — OR OW OD GR GW GD XR XW XD — and the id it names.
type fileMetaAccess = share.Access

// shareBody is the JSON body of PUT /files/share.
type shareBody struct {
	// Path is the file or directory to grant access to, relative to the
	// owner's workspace.
	Path string `json:"path"`
	// GranteeType is the tier the grant names: "user", "group" or
	// "public" — the O, G and X codes of the house access model.
	GranteeType string `json:"grantee_type"`
	// GranteeID is the user or group id the grant names; the public tier
	// takes none — its id is "*".
	GranteeID string `json:"grantee_id"`
	// Perms is "read", "write" or "delete"; the ladder stacks, a write
	// grant carries read with it and a delete grant write.
	Perms string `json:"perms"`
}

// RegisterShares registers the sharing endpoints on the api group:
//
//	GET    /files/shared   everything the acting user holds access to,
//	                       inherited entries included
//	GET    /files/share    the direct access entries of one path
//	PUT    /files/share    grant a user, a group or everyone access to a path
//	DELETE /files/share    revoke one access entry
//
// Sharing is the owner's tool: the grant endpoints act on the acting user's
// own workspace only — ?owner= does not apply here — and a grantee never
// re-grants. The metadata store decides whether sharing exists at all:
// without it the listings come back empty and the grant endpoints answer
// 501, so the workspaces stay owner-only, as before.
func RegisterShares(group *gin.RouterGroup, ws *tools.Workspace, meta filemeta.Store) {
	group.GET("/files/shared", handleShared(meta))
	group.GET("/files/share", handleShareGet(ws, meta))
	group.PUT("/files/share", handleSharePut(ws, meta))
	group.DELETE("/files/share", handleShareDelete(ws, meta))
}

// handleShared lists everything the acting user holds access to: the flat
// source of the Files panel's "Shared with me" section.
func handleShared(meta filemeta.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := effectiveUser(c, c.Query("user_id"))
		resp := gin.H{"user_id": userID, "meta": meta != nil}
		shared := []filemeta.SharedEntry{}
		if meta != nil {
			var err error
			shared, err = meta.SharedWith(c.Request.Context(), filemeta.NewActorClaims(userID))
			if err != nil {
				abort(c, http.StatusInternalServerError, "list the shared files: "+err.Error())
				return
			}
			if shared == nil {
				shared = []filemeta.SharedEntry{}
			}
		}
		resp["shared"] = shared
		c.JSON(http.StatusOK, resp)
	}
}

// handleShareGet reports the direct access entries of one path of the acting
// user's workspace. The path must exist on disk — a share target is something
// the workspace holds — but its record need not exist yet; a path the listing
// has not synced holds no entries.
func handleShareGet(ws *tools.Workspace, meta filemeta.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		if meta == nil {
			abort(c, http.StatusNotImplemented, errNoMetaStore.Error())
			return
		}
		userID := effectiveUser(c, c.Query("user_id"))
		rel, ok := sharePath(c)
		if !ok {
			return
		}
		if _, _, err := shareTarget(ws, userID, rel); err != nil {
			abort(c, http.StatusNotFound, err.Error())
			return
		}
		access, err := meta.Grants(c.Request.Context(), userID, rel)
		if err != nil {
			abort(c, http.StatusInternalServerError, err.Error())
			return
		}
		if access == nil {
			access = []fileMetaAccess{}
		}
		c.JSON(http.StatusOK, gin.H{"owner": userID, "path": rel, "access": access})
	}
}

// handleSharePut grants access to one path of the acting user's workspace.
// The grant names a tier — user, group or public — an id (none for public),
// and a permission: the ladder stacks, so a write grant stores the read and
// write codes with it and a delete grant all three. The path must exist on
// disk; its record joins the store from the disk facts when the listing has
// not reached it yet, so the grant attaches right away. The owner never
// grants to themselves — they hold the workspace already.
func handleSharePut(ws *tools.Workspace, meta filemeta.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		if meta == nil {
			abort(c, http.StatusNotImplemented, errNoMetaStore.Error())
			return
		}
		userID := effectiveUser(c, c.Query("user_id"))
		var body shareBody
		if err := c.ShouldBindJSON(&body); err != nil {
			abort(c, http.StatusBadRequest, "expected a JSON body with \"path\", \"grantee_type\", \"grantee_id\" and \"perms\"")
			return
		}
		rel := strings.TrimSpace(body.Path)
		if err := checkRelPath(rel); err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		tier, err := filemeta.NormalizeTier(body.GranteeType)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		granteeID := strings.TrimSpace(body.GranteeID)
		if tier == filemeta.TierUser && granteeID == userID {
			abort(c, http.StatusBadRequest, "you hold your own workspace already")
			return
		}
		perms, err := filemeta.NormalizePerms(body.Perms)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		entries, err := filemeta.GrantEntries(tier, granteeID, perms)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		kind, size, err := shareTarget(ws, userID, rel)
		if err != nil {
			abort(c, http.StatusNotFound, err.Error())
			return
		}
		ctx := c.Request.Context()
		if err := meta.Ensure(ctx, userID, filemeta.Entry{
			Path: rel, Kind: kind, Size: size,
		}); err != nil {
			abort(c, http.StatusInternalServerError, err.Error())
			return
		}
		if err := meta.Grant(ctx, userID, rel, entries...); err != nil {
			abort(c, http.StatusInternalServerError, err.Error())
			return
		}
		access, err := meta.Grants(ctx, userID, rel)
		if err != nil {
			abort(c, http.StatusInternalServerError, err.Error())
			return
		}
		if access == nil {
			access = []fileMetaAccess{}
		}
		c.JSON(http.StatusOK, gin.H{"owner": userID, "path": rel, "access": access})
	}
}

// handleShareDelete revokes one access entry from one path. The path need
// not exist on disk anymore — revoking is record-keeping, and a record whose
// path is gone leaves with the next listing anyway. The owner's own entries
// are not revocable: the owner keeps their access to their workspace.
func handleShareDelete(ws *tools.Workspace, meta filemeta.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		if meta == nil {
			abort(c, http.StatusNotImplemented, errNoMetaStore.Error())
			return
		}
		userID := effectiveUser(c, c.Query("user_id"))
		rel, ok := sharePath(c)
		if !ok {
			return
		}
		entryType := strings.TrimSpace(c.Query("type"))
		entryID := strings.TrimSpace(c.Query("id"))
		if entryType == "" || entryID == "" {
			abort(c, http.StatusBadRequest, "a revoke needs a type and an id")
			return
		}
		if entryID == userID {
			abort(c, http.StatusBadRequest, "the owner keeps their own access")
			return
		}
		existed, err := meta.Revoke(c.Request.Context(), userID, rel, fileMetaAccess{Type: entryType, Id: entryID})
		if err != nil {
			abort(c, http.StatusInternalServerError, err.Error())
			return
		}
		if !existed {
			abort(c, http.StatusNotFound, "no "+entryType+" entry for "+entryID+" on "+rel)
			return
		}
		access, err := meta.Grants(c.Request.Context(), userID, rel)
		if err != nil {
			abort(c, http.StatusInternalServerError, err.Error())
			return
		}
		if access == nil {
			access = []fileMetaAccess{}
		}
		c.JSON(http.StatusOK, gin.H{"owner": userID, "path": rel, "access": access})
	}
}

// errNoMetaStore reports a share operation on a service without the metadata
// store: sharing needs the records the store keeps.
var errNoMetaStore = errors.New(
	"file sharing needs the metadata store (set sessions.mongo_uri)")

// sharePath reads and validates the path query parameter of the share
// endpoints.
func sharePath(c *gin.Context) (string, bool) {
	rel := strings.TrimSpace(c.Query("path"))
	if err := checkRelPath(rel); err != nil {
		abort(c, http.StatusBadRequest, err.Error())
		return "", false
	}
	return rel, true
}

// shareTarget stats the path in the owner's workspace and reports its kind
// and size: a share target is something the workspace holds, and the record
// that carries the grant describes it as the disk does.
func shareTarget(ws *tools.Workspace, owner, rel string) (kind string, size int64, err error) {
	dir, err := ws.Dir(owner)
	if err != nil {
		return "", 0, err
	}
	abs, err := ws.ResolveIn(dir, rel)
	if err != nil {
		return "", 0, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", 0, errors.New("no such file or folder: " + rel)
		}
		return "", 0, err
	}
	if fi.IsDir() {
		return filemeta.KindDir, 0, nil
	}
	return filemeta.KindFile, fi.Size(), nil
}
