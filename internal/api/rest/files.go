package rest

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/averios-gmbh/magma/internal/filemeta"
	"github.com/averios-gmbh/magma/internal/log"
	"github.com/averios-gmbh/magma/internal/tools"
	"github.com/gin-gonic/gin"
)

// DefaultMaxUploadBytes caps one upload request when the configuration names
// none: 100 MB.
const DefaultMaxUploadBytes = 100 * 1024 * 1024

// DefaultMaxDataBytes caps one request body of the data endpoints when the
// configuration names none: 1 MB. Interactive documents store small
// payloads; a runaway page must not be able to fill the disk.
const DefaultMaxDataBytes = 1024 * 1024

// uploadTempPrefix marks the temporary files an upload writes before renaming
// them into place. The listing skips them so a half-finished upload never
// shows up as a workspace file.
const uploadTempPrefix = ".upload-"

// DefaultMetaCollection is the collection holding the workspace file
// metadata — the access grants — when the configuration names none. It rides
// on the sessions' mongo_uri and mongo_database.
const DefaultMetaCollection = "workspace_files"

// FilesConfig bounds the workspace file endpoints.
type FilesConfig struct {
	// MaxUploadBytes caps the total file content of one upload request. Zero
	// or less means DefaultMaxUploadBytes.
	MaxUploadBytes int64 `mapstructure:"max_upload_bytes"`
	// MaxDataBytes caps one request body of the data endpoints. Zero or less
	// means DefaultMaxDataBytes.
	MaxDataBytes int64 `mapstructure:"max_data_bytes"`
	// MetaCollection is the collection holding the workspace file metadata
	// the sharing endpoints check the grants on. Empty means
	// DefaultMetaCollection. An empty sessions.mongo_uri turns the metadata
	// off entirely: the workspaces stay owner-only.
	MetaCollection string `mapstructure:"meta_collection"`
}

// withDefaults fills every unset field with its safe default.
func (c FilesConfig) withDefaults() FilesConfig {
	if c.MaxUploadBytes <= 0 {
		c.MaxUploadBytes = DefaultMaxUploadBytes
	}
	if c.MaxDataBytes <= 0 {
		c.MaxDataBytes = DefaultMaxDataBytes
	}
	if strings.TrimSpace(c.MetaCollection) == "" {
		c.MetaCollection = DefaultMetaCollection
	}
	return c
}

// uploadedFile names one file an upload stored in the workspace.
type uploadedFile struct {
	// Path is the file's path relative to the user's workspace.
	Path string `json:"path"`
	// Size is the stored file size in bytes.
	Size int64 `json:"size"`
}

// fileEntry is one file of the workspace listing.
type fileEntry struct {
	// Path is the file's path relative to the user's workspace.
	Path string `json:"path"`
	// Size is the file size in bytes.
	Size int64 `json:"size"`
	// Modified is the file's last modification time.
	Modified time.Time `json:"modified"`
}

// fileMoveBody is the JSON body of PUT /files/move.
type fileMoveBody struct {
	// From is the file to move or rename, relative to the user's workspace.
	From string `json:"from"`
	// To is the new path of the file, relative to the user's workspace.
	To string `json:"to"`
}

// RegisterFiles registers the workspace file endpoints on the api group:
//
//	POST   /files            upload files into the user's workspace
//	GET    /files            list the files of the user's workspace
//	DELETE /files            delete one file of the user's workspace
//	GET    /files/download   download one file of the user's workspace
//	PUT    /files/move       move or rename one file
//
// Every endpoint is keyed by user_id, the same user a chat turn runs as, so
// an uploaded file lands in the directory the agent's tools work in and a
// downloaded file is one the agent wrote. Every conversation of the user
// shares that directory. The upload, the download and the delete reach into
// another user's workspace when ?owner= names it and the owner granted the
// access the endpoint needs — see accessDir; the metadata store (nil when
// off) keeps the access entries.
func RegisterFiles(group *gin.RouterGroup, ws *tools.Workspace, cfg FilesConfig, meta filemeta.Store) {
	cfg = cfg.withDefaults()
	group.POST("/files", handleUpload(ws, cfg, meta))
	group.GET("/files", handleList(ws, meta))
	group.DELETE("/files", handleFileDelete(ws, meta))
	group.GET("/files/download", handleDownload(ws, meta))
	group.PUT("/files/move", handleFileMove(ws))
}

// handleUpload stores the multipart form's file parts in the user's
// workspace. The user_id and an optional path (a subdirectory below the
// workspace) are query parameters, so they can precede the file
// parts; every part with a file name is stored, each under a sanitised name.
// The total file content is capped by the configured maximum. The ?owner=
// query uploads into another user's workspace when the owner granted write
// access to the target directory; the upload records its files in the
// metadata store, so a share covers them right away.
func handleUpload(ws *tools.Workspace, cfg FilesConfig, meta filemeta.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		subdir := strings.TrimSpace(c.Query("path"))
		userID, dir, ok := accessDir(ws, c, meta, "", subdir, filemeta.PermsWrite)
		if !ok {
			return
		}

		reader, err := c.Request.MultipartReader()
		if err != nil {
			abort(c, http.StatusBadRequest, "expected a multipart/form-data body")
			return
		}

		var uploaded []uploadedFile
		total := int64(0)
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				abort(c, http.StatusBadRequest, "read the upload: "+err.Error())
				return
			}
			if part.FileName() == "" {
				// A plain form field; drain it (bounded) and ignore it.
				_, _ = io.Copy(io.Discard, io.LimitReader(part, 1<<20))
				_ = part.Close()
				continue
			}

			name := tools.SanitizeFilename(part.FileName())
			rel := name
			if subdir != "" {
				rel = subdir + "/" + name
			}
			dest, err := ws.ResolveIn(dir, rel)
			if err != nil {
				_ = part.Close()
				abort(c, http.StatusBadRequest, err.Error())
				return
			}
			if parent := filepath.Dir(dest); parent != dir {
				if err := os.MkdirAll(parent, 0o755); err != nil {
					_ = part.Close()
					abort(c, http.StatusInternalServerError, "create the target directory: "+err.Error())
					return
				}
			}

			// Write to a temporary file in the workspace directory and rename
			// it into place, so a reader never sees a half-written file and a
			// failed or capped upload leaves nothing behind.
			tmp, err := os.CreateTemp(dir, uploadTempPrefix+"*")
			if err != nil {
				_ = part.Close()
				abort(c, http.StatusInternalServerError, "store the file: "+err.Error())
				return
			}
			tmpName := tmp.Name()
			// Stop one byte past the cap so an over-limit upload is detected.
			n, copyErr := io.Copy(tmp, io.LimitReader(part, cfg.MaxUploadBytes-total+1))
			closeErr := tmp.Close()
			_ = part.Close()
			if copyErr != nil {
				_ = os.Remove(tmpName)
				abort(c, http.StatusInternalServerError, "store the file: "+copyErr.Error())
				return
			}
			if closeErr != nil {
				_ = os.Remove(tmpName)
				abort(c, http.StatusInternalServerError, "store the file: "+closeErr.Error())
				return
			}
			if n > cfg.MaxUploadBytes-total {
				_ = os.Remove(tmpName)
				abort(c, http.StatusRequestEntityTooLarge, fmt.Sprintf(
					"the upload exceeds the %d byte limit", cfg.MaxUploadBytes))
				return
			}
			if err := os.Chmod(tmpName, 0o644); err != nil {
				_ = os.Remove(tmpName)
				abort(c, http.StatusInternalServerError, "store the file: "+err.Error())
				return
			}
			if err := os.Rename(tmpName, dest); err != nil {
				_ = os.Remove(tmpName)
				abort(c, http.StatusInternalServerError, "store the file: "+err.Error())
				return
			}
			total += n
			uploaded = append(uploaded, uploadedFile{Path: filepath.ToSlash(rel), Size: n})
		}

		if len(uploaded) == 0 {
			abort(c, http.StatusBadRequest, "no file was uploaded")
			return
		}
		if meta != nil {
			entries := make([]filemeta.Entry, 0, len(uploaded))
			for _, f := range uploaded {
				entries = append(entries, filemeta.Entry{
					Path: f.Path, Kind: filemeta.KindFile, Size: f.Size, Mod: time.Now(),
				})
			}
			if err := meta.Touch(c.Request.Context(), userID,
				effectiveUser(c, c.Query("user_id")), entries); err != nil {
				// The files are stored; a metadata hiccup must not fail
				// the upload — the next listing syncs the records.
				log.Errorf(err, "magma files: record the upload in the metadata store")
			}
		}
		c.JSON(http.StatusOK, gin.H{"user_id": userID, "uploaded": uploaded})
	}
}

// handleList returns the files of the user's workspace, recursively and
// sorted by path, so a client can offer them for download — plus the paths
// of every directory below the workspace root, so a tree client can show
// folders that hold no file yet. The listing is also the guaranteed
// reconciliation of the metadata store: every walk upserts the disk facts of
// the entries and removes the records whose paths are gone, so the access
// checks run on records that match the disk. A metadata error never fails
// the listing — the next one syncs again.
//
// The ?owner= query lists another user's workspace filtered to what the
// caller can read — the access entries decide, record by record, and the
// response carries the same shape as the own listing so a client can build
// the shared tree from it. That listing never reconciles records: the
// owner's own listing is the sync point.
func handleList(ws *tools.Workspace, meta filemeta.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		actor := effectiveUser(c, c.Query("user_id"))
		if target := strings.TrimSpace(c.Query("owner")); target != "" && target != actor {
			listShared(c, meta, actor, target)
			return
		}
		userID, dir, ok := userDir(ws, c)
		if !ok {
			return
		}

		var entries []fileEntry
		var dirs []string
		var syncEntries []filemeta.Entry
		collect := meta != nil
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// Skip dot entries: the tool commands keep their state in
			// dot-directories of the workspace (TMPDIR, the pip --user
			// tree, dotfiles a command drops), and those are not files
			// the user manages. The temp files a running upload writes
			// (.upload-*) share the pattern and are covered too. The
			// workspace directory itself is exempt: a user id that starts
			// with a dot must not blank its own listing.
			if p != dir && strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				// The workspace directory itself is the root of the listing;
				// every directory below it is a node of the client's tree.
				if p != dir {
					rel, err := filepath.Rel(dir, p)
					if err != nil {
						return err
					}
					dirs = append(dirs, filepath.ToSlash(rel))
					if collect {
						mod, err := d.Info()
						if err != nil {
							return err
						}
						syncEntries = append(syncEntries, filemeta.Entry{
							Path: filepath.ToSlash(rel), Kind: filemeta.KindDir, Mod: mod.ModTime(),
						})
					}
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			entries = append(entries, fileEntry{
				Path:     filepath.ToSlash(rel),
				Size:     info.Size(),
				Modified: info.ModTime(),
			})
			if collect {
				syncEntries = append(syncEntries, filemeta.Entry{
					Path: filepath.ToSlash(rel), Kind: filemeta.KindFile,
					Size: info.Size(), Mod: info.ModTime(),
				})
			}
			return nil
		})
		if err != nil {
			abort(c, http.StatusInternalServerError, "list the workspace: "+err.Error())
			return
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
		if entries == nil {
			entries = []fileEntry{}
		}
		sort.Strings(dirs)
		if dirs == nil {
			dirs = []string{}
		}
		if collect {
			if err := meta.Sync(c.Request.Context(), userID, syncEntries); err != nil {
				log.Errorf(err, "magma files: sync the workspace metadata")
			}
		}
		c.JSON(http.StatusOK, gin.H{
			"user_id": userID,
			"files":   entries,
			"dirs":    dirs,
			"meta":    meta != nil,
		})
	}
}

// listShared answers GET /files?owner= with the owner's tree filtered to
// what the caller can read: the store's shared listing walks the owner's
// records and keeps the ones whose access entries — on the path or on one
// of its ancestor directories — match the caller, so a folder grant shows
// everything below it. The shape is the own listing's, and the client
// builds the tree from it; a caller the owner shared nothing with gets an
// empty listing, never an error — there is nothing to check a grant
// against. The modified time rides the record's update trail, the store's
// own clock rather than the disk's.
func listShared(c *gin.Context, meta filemeta.Store, actor, target string) {
	if meta == nil {
		abort(c, http.StatusForbidden, "file sharing needs the metadata store (sessions.mongo_uri)")
		return
	}
	shared, err := meta.SharedWith(c.Request.Context(), filemeta.NewActorClaims(actor))
	if err != nil {
		abort(c, http.StatusInternalServerError, "list the shared files: "+err.Error())
		return
	}
	files := []fileEntry{}
	dirs := []string{}
	for _, e := range shared {
		if e.Owner != target {
			continue
		}
		if e.Kind == filemeta.KindDir {
			dirs = append(dirs, e.Path)
			continue
		}
		files = append(files, fileEntry{Path: e.Path, Size: e.Size, Modified: e.Updated})
	}
	c.JSON(http.StatusOK, gin.H{
		"user_id": actor,
		"owner":   target,
		"files":   files,
		"dirs":    dirs,
		"meta":    true,
	})
}

// handleFileMove moves or renames the file of the body's from path to to.
// The source must be an existing file, the target must not exist, and the
// target's parent must exist — a move never creates folders and never
// overwrites. The guards are the folder endpoints' guards: both paths are
// validated and resolved inside the workspace directory.
func handleFileMove(ws *tools.Workspace) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID, dir, ok := userDir(ws, c)
		if !ok {
			return
		}
		var body fileMoveBody
		if err := c.ShouldBindJSON(&body); err != nil {
			abort(c, http.StatusBadRequest, "expected a JSON body with \"from\" and \"to\"")
			return
		}
		from := strings.TrimSpace(body.From)
		to := strings.TrimSpace(body.To)
		absFrom, err := fileAbs(ws, dir, from)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		absTo, err := fileAbs(ws, dir, to)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		if absFrom == absTo {
			abort(c, http.StatusBadRequest, "the file is already at that path")
			return
		}
		fi, err := os.Stat(absFrom)
		if err != nil {
			abort(c, http.StatusNotFound, "no such file: "+from)
			return
		}
		if fi.IsDir() {
			abort(c, http.StatusBadRequest, from+" is a directory, not a file")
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
			abort(c, http.StatusInternalServerError, "move the file: "+err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"user_id": userID,
			"from":    filepath.ToSlash(from),
			"to":      filepath.ToSlash(to),
		})
	}
}

// fileAbs validates rel and resolves it inside the workspace directory, the
// file counterpart of folderAbs.
func fileAbs(ws *tools.Workspace, dir, rel string) (string, error) {
	if err := checkRelPath(rel); err != nil {
		return "", err
	}
	return ws.ResolveIn(dir, rel)
}

// handleFileDelete removes the file of the path query parameter. The path is
// validated and resolved inside the workspace directory like every other
// file endpoint. A directory is not a file: folders have their own endpoint,
// and that one guards content with the recursive flag — a plain delete can
// never take folders or their content with it. The ?owner= query deletes a
// file another user shared when the caller holds delete access — see
// accessDir.
func handleFileDelete(ws *tools.Workspace, meta filemeta.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		rel := strings.TrimSpace(c.Query("path"))
		userID, dir, ok := accessDir(ws, c, meta, "", rel, filemeta.PermsDelete)
		if !ok {
			return
		}
		abs, err := fileAbs(ws, dir, rel)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		fi, err := os.Stat(abs)
		if err != nil {
			abort(c, http.StatusNotFound, "no such file: "+rel)
			return
		}
		if fi.IsDir() {
			abort(c, http.StatusBadRequest, rel+" is a directory, not a file")
			return
		}
		if err := os.Remove(abs); err != nil {
			abort(c, http.StatusInternalServerError, "delete the file: "+err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"user_id": userID,
			"path":    filepath.ToSlash(rel),
		})
	}
}

// handleDownload streams one file of the user's workspace back as an
// attachment. The path is resolved inside the workspace directory, so a path
// that climbs out is refused. The ?owner= query downloads a file another
// user shared when the owner granted read access — see accessDir.
func handleDownload(ws *tools.Workspace, meta filemeta.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		rel := strings.TrimSpace(c.Query("path"))
		if rel == "" {
			abort(c, http.StatusBadRequest, "path is required")
			return
		}
		if err := checkRelPath(rel); err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		_, dir, ok := accessDir(ws, c, meta, "", rel, filemeta.PermsRead)
		if !ok {
			return
		}
		abs, err := ws.ResolveIn(dir, rel)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() {
			abort(c, http.StatusNotFound, "no such file: "+rel)
			return
		}
		c.FileAttachment(abs, filepath.Base(abs))
	}
}

// RegisterFilesView registers the single view endpoint on a group that must
// NOT carry the global API auth: a tab opened with window.open cannot send an
// Authorization header, so the endpoint checks the credentials itself. Under
// the kratos provider (signedIn) it also accepts the session cookie — a
// top-level navigation from the chat page carries it, and the signed-in
// identity is the owner the request acts as — and it does not fall open: a
// request without a data token or a valid session is refused. In the open
// and bearer modes the credential is the static token (header first, then a
// token query parameter for the tab URL) or a minted data token, which the
// sandboxed documents carry the same way, and an empty static token keeps the
// endpoint open, like the middleware. The ?owner= query views a file another
// user shared when the caller holds read access — the credential
// authenticates, the grant decides (accessDir). sessionUser is the kratos
// session check, nil for every other provider.
func RegisterFilesView(group *gin.RouterGroup, ws *tools.Workspace, token string, tokens *DataTokens, meta filemeta.Store, signedIn bool, sessionUser func(*gin.Context) (string, bool)) {
	group.GET("/files/view", handleFileView(ws, token, tokens, meta, signedIn, sessionUser))
}

// handleFileView streams one workspace file for display in a dedicated
// browser tab: the Content-Type a browser renders for the extension, an
// inline disposition, and — for HTML — a CSP sandbox that gives the document
// an opaque origin, the same guarantee the chat page's sandboxed preview
// iframe gives it. Scripts in an untrusted HTML file can therefore never read
// the page's token or call the API as the user. Path resolution and guards
// are the download endpoint's.
func handleFileView(ws *tools.Workspace, token string, tokens *DataTokens, meta filemeta.Store, signedIn bool, sessionUser func(*gin.Context) (string, bool)) gin.HandlerFunc {
	return func(c *gin.Context) {
		forced, authOK := tokenAuth(c, token, tokens, signedIn, sessionUser)
		if !authOK {
			abort(c, http.StatusUnauthorized, "unauthorized")
			return
		}
		rel := strings.TrimSpace(c.Query("path"))
		if rel == "" {
			abort(c, http.StatusBadRequest, "path is required")
			return
		}
		if err := checkRelPath(rel); err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		// A data token authenticates as the user it was minted for; without
		// ?owner= that is also the workspace it may touch — the document it
		// opened may only ever reach the workspace of the user who signed in
		// and minted it.
		_, dir, ok := accessDir(ws, c, meta, forced, rel, filemeta.PermsRead)
		if !ok {
			return
		}
		abs, err := ws.ResolveIn(dir, rel)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() {
			abort(c, http.StatusNotFound, "no such file: "+rel)
			return
		}
		// Hygiene: the tab URL can carry the token, so it must never leak via
		// a referrer, and the endpoint is never framed.
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("X-Content-Type-Options", "nosniff")
		ct := viewContentType(abs)
		if strings.HasPrefix(ct, "text/html") {
			// sandbox without allow-same-origin: the document gets an opaque
			// origin even as a top-level page — scripts run, but they cannot
			// touch this service's storage or make same-origin requests.
			c.Header("Content-Security-Policy", "sandbox allow-scripts")
		}
		// Quote the base name for the header: backslashes and quotes escaped,
		// control characters dropped, so a hostile file name cannot inject.
		name := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "", "\n", "").Replace(filepath.Base(abs))
		c.Header("Content-Type", ct)
		c.Header("Content-Disposition", `inline; filename="`+name+`"`)
		c.File(abs)
	}
}

// viewContentType maps the file extension to the type a browser displays
// inline; anything else falls back to a download.
func viewContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".pdf":
		return "application/pdf"
	case ".txt", ".md", ".markdown", ".json", ".yaml", ".yml", ".csv":
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

// tokenAuth authenticates the endpoints that live outside the auth group
// (view, data). The credentials, in the order they are checked:
//
//   - a minted data token (see DataTokens) as the token query parameter,
//     which additionally names the user's workspace it may touch. It is
//     checked first, so it works under every provider, and it binds the
//     document to one user's workspace;
//   - under the kratos provider (signedIn), the session cookie — the view
//     endpoint is handed the check, the data endpoints are not, because a
//     sandboxed document's fetches run from an opaque origin and carry no
//     cookie. A request without a credential is refused: behind sign-in the
//     endpoints do not fall open;
//   - otherwise the configured static token, as the Authorization header or
//     — for a tab opened with window.open, which cannot send headers — as the
//     token query parameter. An empty static token leaves the endpoints open,
//     like the middleware.
//
// The returned owner is the workspace a data token or a session forces; it is
// empty for the static token, which keeps the caller's user_id parameter.
func tokenAuth(c *gin.Context, token string, tokens *DataTokens, signedIn bool, sessionUser func(*gin.Context) (string, bool)) (owner string, ok bool) {
	token = strings.TrimSpace(token)
	q := strings.TrimSpace(c.Query("token"))
	if q != "" {
		if owner, ok := tokens.Lookup(q); ok {
			return owner, true
		}
	}
	if signedIn {
		if sessionUser != nil {
			if id, ok := sessionUser(c); ok {
				return id, true
			}
		}
		return "", false
	}
	if token == "" {
		return "", true
	}
	const prefix = "Bearer "
	if h := c.GetHeader("Authorization"); strings.HasPrefix(h, prefix) {
		if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(h[len(prefix):])), []byte(token)) == 1 {
			return "", true
		}
	}
	if q != "" && subtle.ConstantTimeCompare([]byte(q), []byte(token)) == 1 {
		return "", true
	}
	return "", false
}

// RegisterData registers the workspace data endpoints. Like the view route
// they sit outside the bearer-auth group — the sandboxed documents that call
// them pass the token as a query parameter, which the middleware never sees
// — and they answer the CORS preflight themselves.
//
//	PUT  /files/data   store data at a workspace path (overwrite or append)
//	GET  /files/data   read the stored data back
//
// They exist for interactive documents: an HTML page in the workspace
// collects user input and saves it back into the workspace, where the agent
// reads it in a later turn. Such a page runs sandboxed with an opaque
// origin, so only these routes carry Access-Control-Allow-Origin: the
// credential stays the token, never the origin. The token is a minted data
// token (see DataTokens) — the latter forces the workspace of the user that
// signed in and minted it — or, in the open and bearer modes, the static
// one; with no token configured the API is open anyway. Under the kratos
// provider (signedIn) a data token is the only credential — an opaque-origin
// fetch carries no session cookie — and a request without one is refused.
func RegisterData(group *gin.RouterGroup, ws *tools.Workspace, cfg FilesConfig, token string, tokens *DataTokens, meta filemeta.Store, signedIn bool) {
	cfg = cfg.withDefaults()
	group.OPTIONS("/files/data", handleDataPreflight())
	group.PUT("/files/data", handleDataStore(ws, cfg, token, tokens, meta, signedIn))
	group.GET("/files/data", handleDataRead(ws, token, tokens, meta, signedIn))
}

// dataCORS opens one data response to the documents that call it. See
// RegisterData for why only these routes carry it.
func dataCORS(c *gin.Context) {
	c.Header("Access-Control-Allow-Origin", "*")
	c.Header("Access-Control-Allow-Methods", "GET, PUT, OPTIONS")
	c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization")
	c.Header("Access-Control-Max-Age", "600")
}

// handleDataPreflight answers the CORS preflight a PUT with a JSON body
// triggers: 204 with the allowances, and nothing else. A preflight never
// carries credentials, so it is not authenticated.
func handleDataPreflight() gin.HandlerFunc {
	return func(c *gin.Context) {
		dataCORS(c)
		c.Status(http.StatusNoContent)
	}
}

// handleDataStore stores the request body at the workspace path the query
// names. The path goes through the file endpoints' guards and the body is
// capped by the configured maximum. mode=append adds one line to a JSONL
// file instead of replacing it — the shape repeated form submissions take —
// and the record must be a single JSON value so the file stays parseable.
// Parent directories are created as needed: unlike a move, storing data
// next to a document in a data/ subfolder is the common case, and the path
// is already confined to the user's workspace. The ?owner= query stores into
// another user's workspace when the caller holds write access — a shared
// interactive document saves its responses into the owner's tree; the write
// records the file in the metadata store.
func handleDataStore(ws *tools.Workspace, cfg FilesConfig, token string, tokens *DataTokens, meta filemeta.Store, signedIn bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		dataCORS(c)
		forced, authOK := tokenAuth(c, token, tokens, signedIn, nil)
		if !authOK {
			abort(c, http.StatusUnauthorized, "unauthorized")
			return
		}
		rel := strings.TrimSpace(c.Query("path"))
		if err := checkRelPath(rel); err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		// A data token authenticates as the user it was minted for; without
		// ?owner= that is also the workspace it may touch, whatever user_id
		// says.
		userID, dir, ok := accessDir(ws, c, meta, forced, rel, filemeta.PermsWrite)
		if !ok {
			return
		}
		abs, err := ws.ResolveIn(dir, rel)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		// Parent directories are made as needed, so a document can store
		// its data in a data/ subfolder it never created itself.
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			abort(c, http.StatusInternalServerError, err.Error())
			return
		}
		body, rerr := io.ReadAll(io.LimitReader(c.Request.Body, cfg.MaxDataBytes+1))
		if rerr != nil {
			abort(c, http.StatusBadRequest, rerr.Error())
			return
		}
		if int64(len(body)) > cfg.MaxDataBytes {
			abort(c, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("data exceeds the %d byte cap", cfg.MaxDataBytes))
			return
		}
		var size int64
		if c.Query("mode") == "append" {
			if !json.Valid(body) {
				abort(c, http.StatusBadRequest, "appended data must be a single JSON value")
				return
			}
			size, err = appendDataLine(abs, body)
		} else {
			size, err = writeDataFile(abs, body)
		}
		if err != nil {
			abort(c, http.StatusInternalServerError, err.Error())
			return
		}
		if meta != nil {
			entry := filemeta.Entry{
				Path: filepath.ToSlash(rel), Kind: filemeta.KindFile,
				Size: size, Mod: time.Now(),
			}
			if err := meta.Touch(c.Request.Context(), userID,
				effectiveUser(c, c.Query("user_id")), []filemeta.Entry{entry}); err != nil {
				// The data is stored; the next listing syncs the record.
				log.Errorf(err, "magma files: record the stored data in the metadata store")
			}
		}
		c.JSON(http.StatusOK, gin.H{
			"user_id": userID,
			"path":    filepath.ToSlash(rel),
			"size":    size,
		})
	}
}

// writeDataFile replaces the file with data atomically: a temporary file
// below the workspace directory is filled and renamed into place, so a
// reader never sees a half-written file. It returns the new file size.
func writeDataFile(abs string, data []byte) (int64, error) {
	tmp, err := os.CreateTemp(filepath.Dir(abs), uploadTempPrefix+"data-*")
	if err != nil {
		return 0, err
	}
	// The remove is a no-op once the rename succeeded, and clears the
	// temporary file when anything above fails.
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp.Name(), abs); err != nil {
		return 0, err
	}
	return int64(len(data)), nil
}

// appendDataLine adds the record as one line of a JSONL file, creating the
// file when it does not exist yet. The record and the newline go out in one
// write so concurrent appends cannot interleave; it returns the new file
// size.
func appendDataLine(abs string, record []byte) (int64, error) {
	f, err := os.OpenFile(abs, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	line := make([]byte, 0, len(record)+1)
	line = append(line, record...)
	line = append(line, '\n')
	if _, err := f.Write(line); err != nil {
		return 0, err
	}
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// handleDataRead returns the stored data back — the read half of the data
// endpoints, so an interactive document can show the responses saved before
// when it opens. The file is served as-is; the content type follows the
// extension so a browser renders JSON instead of offering a download. The
// ?owner= query reads a file another user shared when the caller holds read
// access — see accessDir.
func handleDataRead(ws *tools.Workspace, token string, tokens *DataTokens, meta filemeta.Store, signedIn bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		dataCORS(c)
		forced, authOK := tokenAuth(c, token, tokens, signedIn, nil)
		if !authOK {
			abort(c, http.StatusUnauthorized, "unauthorized")
			return
		}
		rel := strings.TrimSpace(c.Query("path"))
		if rel == "" {
			abort(c, http.StatusBadRequest, "path is required")
			return
		}
		if err := checkRelPath(rel); err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		// A data token authenticates as the user it was minted for; without
		// ?owner= that is also the workspace it may touch, whatever user_id
		// says.
		_, dir, ok := accessDir(ws, c, meta, forced, rel, filemeta.PermsRead)
		if !ok {
			return
		}
		abs, err := ws.ResolveIn(dir, rel)
		if err != nil {
			abort(c, http.StatusBadRequest, err.Error())
			return
		}
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() {
			abort(c, http.StatusNotFound, "no such file: "+rel)
			return
		}
		ct := "text/plain; charset=utf-8"
		if strings.ToLower(filepath.Ext(abs)) == ".json" {
			ct = "application/json"
		}
		c.Header("Content-Type", ct)
		c.File(abs)
	}
}
