package rest

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/averios-gmbh/magma/internal/filemeta"
	"github.com/averios-gmbh/magma/internal/tools"
	"github.com/gin-gonic/gin"
)

// folderCreateBody is the JSON body of POST /folders.
type folderCreateBody struct {
	// Path is the directory to create, relative to the user's workspace.
	// Nested paths ("reports/q1") are created as needed.
	Path string `json:"path"`
}

// folderRenameBody is the JSON body of PUT /folders.
type folderRenameBody struct {
	// From is the directory to rename or move, relative to the workspace.
	From string `json:"from"`
	// To is the new path of the directory, relative to the workspace.
	To string `json:"to"`
}

// RegisterFolders registers the workspace folder endpoints on the api group:
//
//	POST   /folders   create a directory; nested paths are made as needed
//	PUT    /folders   rename or move a directory (from → to)
//	DELETE /folders   delete a directory; a non-empty one only with
//	                 recursive=true, so a delete is never an accident
//
// Like the file endpoints every route is keyed by user_id, and every path
// is resolved inside the user's workspace: a folder operation can never
// touch anything outside it, nor the workspace root itself. The delete
// reaches into another user's workspace when ?owner= names it and the owner
// granted delete access — see accessDir.
func RegisterFolders(group *gin.RouterGroup, ws *tools.Workspace, meta filemeta.Store) {
	group.POST("/folders", handleFolderCreate(ws))
	group.PUT("/folders", handleFolderRename(ws))
	group.DELETE("/folders", handleFolderDelete(ws, meta))
}

// userDir resolves the acting user to their workspace — the directory every
// conversation of that user shares. The user is the authenticated identity
// when the provider recorded one, and otherwise the user_id query parameter
// falling back to the default user — the same effectiveUser the chat
// endpoints use — so a caller without an identity still gets a stable
// workspace. On failure it aborts the request and reports false.
func userDir(ws *tools.Workspace, c *gin.Context) (userID, dir string, ok bool) {
	return userDirFor(ws, c, "")
}

// userDirFor is userDir with a forced user: the workspace owner a data token
// names. An empty forced user resolves the acting user the normal way.
func userDirFor(ws *tools.Workspace, c *gin.Context, forced string) (userID, dir string, ok bool) {
	if forced != "" {
		userID = forced
	} else {
		userID = effectiveUser(c, c.Query("user_id"))
	}
	dir, err := ws.Dir(userID)
	if err != nil {
		abort(c, http.StatusBadRequest, err.Error())
		return "", "", false
	}
	return userID, dir, true
}

// checkRelPath refuses a relative workspace path that is empty or aims at the
// workspace root itself ("." or ".."), or that carries an empty or dot
// segment ("a//b", "/abs", "a/"). Without it a delete could target the
// workspace root and a rename could silently target something else. Folder
// and file endpoints share it.
func checkRelPath(rel string) error {
	rel = strings.TrimSpace(rel)
	if rel == "" || rel == "." || rel == ".." {
		return errors.New("a path below the workspace is required")
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.TrimSpace(seg) == "" || seg == "." || seg == ".." {
			return errors.New("the path has an empty or dot segment: " + rel)
		}
	}
	return nil
}

// folderAbs validates rel and resolves it inside the workspace directory.
func folderAbs(ws *tools.Workspace, dir, rel string) (string, error) {
	if err := checkRelPath(rel); err != nil {
		return "", err
	}
	return ws.ResolveIn(dir, rel)
}

// handleFolderCreate makes the directory of the JSON body's path, parents
// included. Creating a directory that already exists is a no-op success; a
// path that exists as a file is a conflict.
func handleFolderCreate(ws *tools.Workspace) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID, dir, ok := userDir(ws, c)
		if !ok {
			return
		}
		var body folderCreateBody
		if err := c.ShouldBindJSON(&body); err != nil {
			abort(c, http.StatusBadRequest, "expected a JSON body with \"path\"")
			return
		}
		rel := strings.TrimSpace(body.Path)
		abs, err := folderAbs(ws, dir, rel)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		if err := os.MkdirAll(abs, 0o755); err != nil {
			if fi, serr := os.Stat(abs); serr == nil && !fi.IsDir() {
				abort(c, http.StatusConflict, rel+" already exists as a file")
				return
			}
			abort(c, http.StatusInternalServerError, "create the folder: "+err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{"user_id": userID, "path": filepath.ToSlash(rel)})
	}
}

// handleFolderRename moves the directory of the body's from path to to. The
// source must be an existing directory, the target must not exist, and the
// target's parent must. A folder cannot be moved into itself.
func handleFolderRename(ws *tools.Workspace) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID, dir, ok := userDir(ws, c)
		if !ok {
			return
		}
		var body folderRenameBody
		if err := c.ShouldBindJSON(&body); err != nil {
			abort(c, http.StatusBadRequest, "expected a JSON body with \"from\" and \"to\"")
			return
		}
		from := strings.TrimSpace(body.From)
		to := strings.TrimSpace(body.To)
		absFrom, err := folderAbs(ws, dir, from)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		absTo, err := folderAbs(ws, dir, to)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		if absFrom == absTo {
			abort(c, http.StatusBadRequest, "the folder is already at that path")
			return
		}
		if strings.HasPrefix(absTo, absFrom+string(os.PathSeparator)) {
			abort(c, http.StatusBadRequest, "a folder cannot be moved into itself")
			return
		}
		fi, err := os.Stat(absFrom)
		if err != nil || !fi.IsDir() {
			abort(c, http.StatusNotFound, "no such folder: "+from)
			return
		}
		if _, err := os.Stat(absTo); err == nil {
			abort(c, http.StatusConflict, to+" already exists")
			return
		}
		if _, err := os.Stat(filepath.Dir(absTo)); err != nil {
			abort(c, http.StatusBadRequest, "the target directory of "+to+" does not exist")
			return
		}
		if err := os.Rename(absFrom, absTo); err != nil {
			abort(c, http.StatusInternalServerError, "rename the folder: "+err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"user_id": userID,
			"from":    filepath.ToSlash(from),
			"to":      filepath.ToSlash(to),
		})
	}
}

// handleFolderDelete removes the directory of the path query parameter. A
// non-empty directory is only removed when recursive=true: the count goes
// into the 409 message so a client can ask the user before retrying. The
// ?owner= query deletes a folder another user shared when the caller holds
// delete access — see accessDir.
func handleFolderDelete(ws *tools.Workspace, meta filemeta.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		rel := strings.TrimSpace(c.Query("path"))
		userID, dir, ok := accessDir(ws, c, meta, "", rel, filemeta.PermsDelete)
		if !ok {
			return
		}
		abs, err := folderAbs(ws, dir, rel)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		fi, err := os.Stat(abs)
		if err != nil || !fi.IsDir() {
			abort(c, http.StatusNotFound, "no such folder: "+rel)
			return
		}
		recursive := c.Query("recursive") == "true" || c.Query("recursive") == "1"
		files := 0
		walkErr := filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				files++
			}
			return nil
		})
		if walkErr != nil {
			abort(c, http.StatusInternalServerError, "count the folder content: "+walkErr.Error())
			return
		}
		if files > 0 && !recursive {
			abort(c, http.StatusConflict, fmt.Sprintf(
				"the folder holds %d file(s); repeat with recursive=true to delete it and its content", files))
			return
		}
		if err := os.RemoveAll(abs); err != nil {
			abort(c, http.StatusInternalServerError, "delete the folder: "+err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"user_id":       userID,
			"path":          filepath.ToSlash(rel),
			"deleted_files": files,
		})
	}
}
