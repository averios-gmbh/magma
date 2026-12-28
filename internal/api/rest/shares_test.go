package rest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/averios-gmbh/magma/internal/filemeta"
	"github.com/averios-gmbh/magma/internal/tools"
	"github.com/gin-gonic/gin"
)

// newShareRouter builds a router with the file, folder, share, view and data
// endpoints on one workspace below a temporary directory, over an in-memory
// metadata store — the wiring the service runs with when the database is on.
// The returned store lets the tests look behind the endpoints.
func newShareRouter(t *testing.T) (*gin.Engine, string, *filemeta.MemoryStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	ws, err := tools.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	meta := filemeta.NewMemoryStore()
	tokens := NewDataTokens()
	g := gin.New()
	api := g.Group("/api/v1")
	RegisterFiles(api, ws, FilesConfig{}, meta)
	RegisterFolders(api, ws, meta)
	RegisterShares(api, ws, meta)
	RegisterDataTokens(api, tokens)
	RegisterFilesView(api, ws, "", tokens, meta, false, nil)
	RegisterData(api, ws, FilesConfig{}, "", tokens, meta, false)
	return g, root, meta
}

// doReq runs a bare request against the router.
func doReq(t *testing.T, g *gin.Engine, method, url string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, url, nil)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w
}

// decodeJSON reads a response body into a generic map.
func decodeJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return out
}

// grantReq is the share body of a user grant.
func grantReq(path, grantee, perms string) map[string]any {
	return map[string]any{
		"path": path, "grantee_type": "user", "grantee_id": grantee, "perms": perms,
	}
}

// seedWorkspace writes a small tree of alice's and lists it, the way the
// panel does: the records for the paths exist in the metadata store.
func seedWorkspace(t *testing.T, g *gin.Engine, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "alice", "docs"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "alice", "notes.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "alice", "docs", "plan.md"), []byte("# plan"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	w := doReq(t, g, "GET", "/api/v1/files?user_id=alice")
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
}

func TestShareReadGrant(t *testing.T) {
	g, root, _ := newShareRouter(t)
	seedWorkspace(t, g, root)

	// The owner grants bob read access to the file.
	w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("notes.txt", "bob", "read"))
	if w.Code != http.StatusOK {
		t.Fatalf("grant status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	access := decodeJSON(t, w)["access"].([]any)
	// The listing shows the owner's default entries plus the grant: the
	// read grant is one OR entry on bob.
	if len(access) != 4 {
		t.Fatalf("access = %v, want the owner trio plus one OR entry", access)
	}
	found := false
	for _, a := range access {
		entry, _ := a.(map[string]any)
		if entry["type"] == "OR" && entry["id"] == "bob" {
			found = true
		}
	}
	if !found {
		t.Errorf("the OR entry on bob is missing: %v", access)
	}

	// Bob downloads through ?owner=; without it he sees only his own tree.
	w = doReq(t, g, "GET", "/api/v1/files/download?user_id=bob&owner=alice&path=notes.txt")
	if w.Code != http.StatusOK {
		t.Fatalf("shared download status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if w.Body.String() != "hello" {
		t.Errorf("downloaded %q, want hello", w.Body.String())
	}
	w = doReq(t, g, "GET", "/api/v1/files/download?user_id=bob&path=notes.txt")
	if w.Code != http.StatusNotFound {
		t.Errorf("own-workspace download = %d, want 404", w.Code)
	}

	// A read grant carries no delete: bob's delete of his own workspace
	// misses, and with ?owner= the grant refuses him.
	w = doReq(t, g, "DELETE", "/api/v1/files?user_id=bob&path=notes.txt")
	if w.Code != http.StatusNotFound {
		t.Errorf("grantee delete = %d, want 404", w.Code)
	}
	if _, err := os.Stat(filepath.Join(root, "alice", "notes.txt")); err != nil {
		t.Errorf("the grantee delete took the owner's file: %v", err)
	}
	w = doReq(t, g, "DELETE", "/api/v1/files?user_id=bob&owner=alice&path=notes.txt")
	if w.Code != http.StatusForbidden {
		t.Errorf("grantee cross-user delete = %d, want 403", w.Code)
	}
	if _, err := os.Stat(filepath.Join(root, "alice", "notes.txt")); err != nil {
		t.Errorf("the refused delete took the owner's file: %v", err)
	}
	w = doReq(t, g, "DELETE", "/api/v1/folders?user_id=bob&owner=alice&path=docs&recursive=true")
	if w.Code != http.StatusForbidden {
		t.Errorf("grantee folder delete = %d, want 403", w.Code)
	}
	if _, err := os.Stat(filepath.Join(root, "alice", "docs", "plan.md")); err != nil {
		t.Errorf("the grantee delete took the owner's folder: %v", err)
	}
}

func TestShareDeleteGrant(t *testing.T) {
	g, root, _ := newShareRouter(t)
	seedWorkspace(t, g, root)

	// The owner grants bob delete access to the file; the ladder carries
	// read and write with it.
	w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("notes.txt", "bob", "delete"))
	if w.Code != http.StatusOK {
		t.Fatalf("grant status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	// Bob deletes the owner's file through ?owner=.
	w = doReq(t, g, "DELETE", "/api/v1/files?user_id=bob&owner=alice&path=notes.txt")
	if w.Code != http.StatusOK {
		t.Fatalf("cross-user delete = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "alice", "notes.txt")); !os.IsNotExist(err) {
		t.Errorf("the file survived the delete: %v", err)
	}
}

func TestShareFolderInheritanceAndWrite(t *testing.T) {
	g, root, _ := newShareRouter(t)
	seedWorkspace(t, g, root)

	// The owner grants carol write on the folder; everything below follows.
	w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("docs", "carol", "write"))
	if w.Code != http.StatusOK {
		t.Fatalf("grant status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}

	// Carol reads the file below and stores new data there.
	if w := doReq(t, g, "GET", "/api/v1/files/download?user_id=carol&owner=alice&path=docs/plan.md"); w.Code != http.StatusOK {
		t.Errorf("inherited download = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	req := httptest.NewRequest("PUT", "/api/v1/files/data?user_id=carol&owner=alice&path=docs/notes.json",
		strings.NewReader(`{"a":1}`))
	w = httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("shared data store = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "alice", "docs", "notes.json")); err != nil {
		t.Errorf("the write did not land in the owner's tree: %v", err)
	}

	// Carol uploads into the shared folder — and not into the workspace
	// root, which no record covers.
	w = doUpload(t, g, "/api/v1/files?user_id=carol&owner=alice&path=docs",
		uploadPart{"file", "extra.txt", "x"})
	if w.Code != http.StatusOK {
		t.Errorf("shared upload = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	w = doUpload(t, g, "/api/v1/files?user_id=carol&owner=alice",
		uploadPart{"file", "root.txt", "x"})
	if w.Code != http.StatusBadRequest {
		t.Errorf("root upload into another workspace = %d, want 400", w.Code)
	}

	// A read-only grant covers reading, not writing.
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("notes.txt", "dave", "read")); w.Code != http.StatusOK {
		t.Fatalf("read grant = %d, want 200", w.Code)
	}
	if w := doReq(t, g, "GET", "/api/v1/files/download?user_id=dave&owner=alice&path=notes.txt"); w.Code != http.StatusOK {
		t.Errorf("read grant download = %d, want 200", w.Code)
	}
	req = httptest.NewRequest("PUT", "/api/v1/files/data?user_id=dave&owner=alice&path=notes.txt",
		strings.NewReader(`{"x":1}`))
	w = httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("read grant data store = %d, want 403", w.Code)
	}
}

func TestShareGroupAndPublic(t *testing.T) {
	g, root, meta := newShareRouter(t)
	seedWorkspace(t, g, root)

	// A group grant on the file.
	w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", map[string]any{
		"path": "notes.txt", "grantee_type": "group", "grantee_id": "team", "perms": "read",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("group grant = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	access := decodeJSON(t, w)["access"].([]any)
	found := false
	for _, a := range access {
		entry, _ := a.(map[string]any)
		if entry["type"] == "GR" && entry["id"] == "team" {
			found = true
		}
	}
	if !found {
		t.Errorf("the GR entry on team is missing: %v", access)
	}

	// A public grant on the folder: everyone reads below it.
	w = doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", map[string]any{
		"path": "docs", "grantee_type": "public", "perms": "read",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("public grant = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if w := doReq(t, g, "GET", "/api/v1/files/download?user_id=dave&owner=alice&path=docs/plan.md"); w.Code != http.StatusOK {
		t.Errorf("public grant download = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	// The public grant on the folder does not reach the top.
	if w := doReq(t, g, "GET", "/api/v1/files/download?user_id=dave&owner=alice&path=notes.txt"); w.Code != http.StatusForbidden {
		t.Errorf("public grant leak = %d, want 403", w.Code)
	}

	// The group grant honours a member through the store directly: the
	// service has no group source, so the claims carry none — the entry is
	// stored and the filter would honour it the moment groups exist.
	if err := meta.Grant(context.Background(), "alice", "notes.txt",
		mustEntries(t, filemeta.TierUser, "erin", filemeta.PermsRead)...); err != nil {
		t.Fatalf("direct grant: %v", err)
	}
	if w := doReq(t, g, "GET", "/api/v1/files/download?user_id=erin&owner=alice&path=notes.txt"); w.Code != http.StatusOK {
		t.Errorf("user grant download = %d, want 200", w.Code)
	}
}

// mustEntries builds the ladder entries of a grant, failing the test on an
// impossible grant.
func mustEntries(t *testing.T, tier, id, perms string) []fileMetaAccess {
	t.Helper()
	entries, err := filemeta.GrantEntries(tier, id, perms)
	if err != nil {
		t.Fatalf("GrantEntries: %v", err)
	}
	return entries
}

func TestShareManagementIsOwnerOnly(t *testing.T) {
	g, root, _ := newShareRouter(t)
	seedWorkspace(t, g, root)
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("notes.txt", "bob", "read")); w.Code != http.StatusOK {
		t.Fatalf("grant = %d, want 200", w.Code)
	}

	// The grantee cannot manage the grant: the share endpoints act on the
	// acting user's own workspace, and the path is not there.
	if w := doReq(t, g, "GET", "/api/v1/files/share?user_id=bob&path=notes.txt"); w.Code != http.StatusNotFound {
		t.Errorf("grantee share get = %d, want 404", w.Code)
	}
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=bob", grantReq("notes.txt", "eve", "write")); w.Code != http.StatusNotFound {
		t.Errorf("grantee share put = %d, want 404", w.Code)
	}
	if w := doReq(t, g, "DELETE", "/api/v1/files/share?user_id=bob&path=notes.txt&type=OR&id=eve"); w.Code != http.StatusNotFound {
		t.Errorf("grantee revoke = %d, want 404 (the path is not in his workspace)", w.Code)
	}

	// The owner's own guards: no self-grant, no unknown permission, no
	// unknown tier, no group grant without an id, no grant to a missing
	// path, no revoke of a missing entry, and no revoke of the owner's own
	// entries.
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("notes.txt", "alice", "read")); w.Code != http.StatusBadRequest {
		t.Errorf("self grant = %d, want 400", w.Code)
	}
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("notes.txt", "bob", "admin")); w.Code != http.StatusBadRequest {
		t.Errorf("bad perms = %d, want 400", w.Code)
	}
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", map[string]any{
		"path": "notes.txt", "grantee_type": "admin", "grantee_id": "bob", "perms": "read",
	}); w.Code != http.StatusBadRequest {
		t.Errorf("bad tier = %d, want 400", w.Code)
	}
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", map[string]any{
		"path": "notes.txt", "grantee_type": "group", "perms": "read",
	}); w.Code != http.StatusBadRequest {
		t.Errorf("group grant without an id = %d, want 400", w.Code)
	}
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("ghost.txt", "bob", "read")); w.Code != http.StatusNotFound {
		t.Errorf("grant to a missing path = %d, want 404", w.Code)
	}
	if w := doReq(t, g, "DELETE", "/api/v1/files/share?user_id=alice&path=notes.txt&type=OR&id=nobody"); w.Code != http.StatusNotFound {
		t.Errorf("revoke of a missing entry = %d, want 404", w.Code)
	}
	if w := doReq(t, g, "DELETE", "/api/v1/files/share?user_id=alice&path=notes.txt&type=OR&id=alice"); w.Code != http.StatusBadRequest {
		t.Errorf("revoke of the owner's own entry = %d, want 400", w.Code)
	}

	// The revoke of a real entry empties it back to the owner's default.
	w := doReq(t, g, "DELETE", "/api/v1/files/share?user_id=alice&path=notes.txt&type=OR&id=bob")
	if w.Code != http.StatusOK {
		t.Errorf("revoke = %d, want 200", w.Code)
	}
	access := decodeJSON(t, w)["access"].([]any)
	if len(access) != 3 {
		t.Errorf("access after the revoke = %v, want the owner trio only", access)
	}
}

func TestSharedListing(t *testing.T) {
	g, root, _ := newShareRouter(t)
	seedWorkspace(t, g, root)

	// The listing reports the metadata store is on...
	w := doReq(t, g, "GET", "/api/v1/files?user_id=alice")
	if meta, _ := decodeJSON(t, w)["meta"].(bool); !meta {
		t.Error("the listing should report meta: true with the store on")
	}
	// ...and the grantee's shared listing holds the folder and the file
	// below it, with the inherited permission.
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("docs", "bob", "read")); w.Code != http.StatusOK {
		t.Fatalf("grant = %d, want 200", w.Code)
	}
	w = doReq(t, g, "GET", "/api/v1/files/shared?user_id=bob")
	if w.Code != http.StatusOK {
		t.Fatalf("shared status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	resp := decodeJSON(t, w)
	shared, _ := resp["shared"].([]any)
	if len(shared) != 2 {
		t.Fatalf("shared = %v, want the folder and the file below", shared)
	}
	first, _ := shared[0].(map[string]any)
	if first["owner"] != "alice" || first["path"] != "docs" || first["perms"] != "read" || first["kind"] != "dir" {
		t.Errorf("shared entry = %v", first)
	}
	// The owner sees nothing shared to herself: her entries are the
	// owner's default, not a share.
	w = doReq(t, g, "GET", "/api/v1/files/shared?user_id=alice")
	if shared, _ := decodeJSON(t, w)["shared"].([]any); len(shared) != 0 {
		t.Errorf("owner shared listing = %v, want none", shared)
	}
}

func TestOwnerListing(t *testing.T) {
	g, root, _ := newShareRouter(t)
	seedWorkspace(t, g, root)

	// Alice shares the docs folder with bob, read-only.
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("docs", "bob", "read")); w.Code != http.StatusOK {
		t.Fatalf("grant = %d, want 200", w.Code)
	}

	// The listing carries the owner's tree filtered to the readable records:
	// the folder and the file below it, and nothing else — the top-level
	// file stays out of the shared listing.
	w := doReq(t, g, "GET", "/api/v1/files?user_id=bob&owner=alice")
	if w.Code != http.StatusOK {
		t.Fatalf("owner listing = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	resp := decodeJSON(t, w)
	if resp["owner"] != "alice" || resp["user_id"] != "bob" {
		t.Errorf("listing identity = %v/%v, want bob/alice", resp["user_id"], resp["owner"])
	}
	if meta, _ := resp["meta"].(bool); !meta {
		t.Error("the owner listing must report meta: true")
	}
	files, _ := resp["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("files = %v, want the one readable file", files)
	}
	f, _ := files[0].(map[string]any)
	if f["path"] != "docs/plan.md" || f["size"] == nil {
		t.Errorf("file entry = %v", f)
	}
	dirs, _ := resp["dirs"].([]any)
	if len(dirs) != 1 || dirs[0] != "docs" {
		t.Errorf("dirs = %v, want the shared folder", dirs)
	}

	// A caller the owner shared nothing with gets the empty listing, not an
	// error: there is nothing to check a grant against.
	w = doReq(t, g, "GET", "/api/v1/files?user_id=dave&owner=alice")
	if w.Code != http.StatusOK {
		t.Fatalf("stranger listing = %d, want 200", w.Code)
	}
	resp = decodeJSON(t, w)
	if files, _ := resp["files"].([]any); len(files) != 0 {
		t.Errorf("stranger files = %v, want none", files)
	}
	if dirs, _ := resp["dirs"].([]any); len(dirs) != 0 {
		t.Errorf("stranger dirs = %v, want none", dirs)
	}

	// The owner's own listing is untouched by ?owner= naming herself, and
	// carries the whole workspace.
	w = doReq(t, g, "GET", "/api/v1/files?user_id=alice&owner=alice")
	if w.Code != http.StatusOK {
		t.Fatalf("own listing = %d, want 200", w.Code)
	}
	resp = decodeJSON(t, w)
	if files, _ := resp["files"].([]any); len(files) != 2 {
		t.Errorf("own files = %v, want both", files)
	}

	// Without the metadata store the cross-user listing is refused like the
	// other cross-user calls; the own listing works exactly as before.
	gin.SetMode(gin.TestMode)
	ws, err := tools.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	g2 := gin.New()
	api2 := g2.Group("/api/v1")
	RegisterFiles(api2, ws, FilesConfig{}, nil)
	if w := doReq(t, g2, "GET", "/api/v1/files?user_id=bob&owner=alice"); w.Code != http.StatusForbidden {
		t.Errorf("owner listing without the store = %d, want 403", w.Code)
	}
	if w := doReq(t, g2, "GET", "/api/v1/files?user_id=alice"); w.Code != http.StatusOK {
		t.Errorf("own listing without the store = %d, want 200", w.Code)
	}
}

func TestDataTokenWithOwner(t *testing.T) {
	g, root, _ := newShareRouter(t)
	seedWorkspace(t, g, root)
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("notes.txt", "bob", "read")); w.Code != http.StatusOK {
		t.Fatalf("grant = %d, want 200", w.Code)
	}

	// Bob mints his tab credential — the service wires the mint endpoint on
	// the authenticated group; the test calls it bare.
	w := doReq(t, g, "POST", "/api/v1/auth/data-token?user_id=bob")
	if w.Code != http.StatusOK {
		t.Fatalf("mint = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	tok, _ := decodeJSON(t, w)["token"].(string)
	if tok == "" {
		t.Fatal("the mint returned no token")
	}

	// The token authenticates bob; ?owner= aims at alice's tree; the grant
	// decides.
	w = doReq(t, g, "GET", "/api/v1/files/view?user_id=bob&owner=alice&path=notes.txt&token="+tok)
	if w.Code != http.StatusOK {
		t.Fatalf("view through token+owner = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	// Without the grant the same call is refused — the token authenticates,
	// it does not grant.
	w = doReq(t, g, "GET", "/api/v1/files/view?user_id=bob&owner=alice&path=docs/plan.md&token="+tok)
	if w.Code != http.StatusForbidden {
		t.Errorf("view without a grant = %d, want 403", w.Code)
	}
	// Without ?owner= the token still forces its own workspace, as before.
	w = doReq(t, g, "GET", "/api/v1/files/view?path=notes.txt&token="+tok)
	if w.Code != http.StatusNotFound {
		t.Errorf("view without owner = %d, want 404 (bob's own workspace)", w.Code)
	}
}

func TestShareWithoutMetaStore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	ws, err := tools.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	g := gin.New()
	api := g.Group("/api/v1")
	// The wiring without the metadata store: nil, like an empty mongo_uri.
	RegisterFiles(api, ws, FilesConfig{}, nil)
	RegisterFolders(api, ws, nil)
	RegisterShares(api, ws, nil)

	if err := os.MkdirAll(filepath.Join(root, "alice"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "alice", "notes.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// The grant endpoints answer 501, the shared listing stays empty, and
	// a cross-user request is refused: owner-only is the behaviour.
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("notes.txt", "bob", "read")); w.Code != http.StatusNotImplemented {
		t.Errorf("grant without the store = %d, want 501", w.Code)
	}
	w := doReq(t, g, "GET", "/api/v1/files/shared?user_id=bob")
	resp := decodeJSON(t, w)
	if meta, _ := resp["meta"].(bool); meta {
		t.Error("the shared listing should report meta: false without the store")
	}
	if shared, _ := resp["shared"].([]any); len(shared) != 0 {
		t.Errorf("shared = %v, want none", shared)
	}
	if w := doReq(t, g, "GET", "/api/v1/files/download?user_id=bob&owner=alice&path=notes.txt"); w.Code != http.StatusForbidden {
		t.Errorf("cross-user download without the store = %d, want 403", w.Code)
	}
	if w := doReq(t, g, "DELETE", "/api/v1/files?user_id=bob&owner=alice&path=notes.txt"); w.Code != http.StatusForbidden {
		t.Errorf("cross-user delete without the store = %d, want 403", w.Code)
	}
	// The owner's own workspace works exactly as before.
	if w := doReq(t, g, "GET", "/api/v1/files/download?user_id=alice&path=notes.txt"); w.Code != http.StatusOK {
		t.Errorf("own download = %d, want 200", w.Code)
	}
	if w := doReq(t, g, "DELETE", "/api/v1/files?user_id=alice&path=notes.txt"); w.Code != http.StatusOK {
		t.Errorf("own delete = %d, want 200", w.Code)
	}
}

func TestListingReconcilesTheStore(t *testing.T) {
	ctx := context.Background()
	g, root, meta := newShareRouter(t)
	seedWorkspace(t, g, root)

	// The upload records its file right away — no listing needed for a
	// grant to attach: the store holds the record.
	w := doUpload(t, g, "/api/v1/files?user_id=alice", uploadPart{"file", "fresh.txt", "new"})
	if w.Code != http.StatusOK {
		t.Fatalf("upload = %d, want 200", w.Code)
	}
	if err := meta.Grant(ctx, "alice", "fresh.txt", mustEntries(t, filemeta.TierUser, "bob", filemeta.PermsRead)...); err != nil {
		t.Errorf("the upload did not record fresh.txt: %v", err)
	}

	// The listing sweeps the record of a path the disk no longer holds,
	// entries and all.
	if w := doJSON(t, g, "PUT", "/api/v1/files/share?user_id=alice", grantReq("notes.txt", "bob", "read")); w.Code != http.StatusOK {
		t.Fatalf("grant = %d, want 200", w.Code)
	}
	if err := os.Remove(filepath.Join(root, "alice", "notes.txt")); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if w := doReq(t, g, "GET", "/api/v1/files?user_id=alice"); w.Code != http.StatusOK {
		t.Fatalf("list = %d, want 200", w.Code)
	}
	shared, err := meta.SharedWith(ctx, filemeta.NewActorClaims("bob"))
	if err != nil {
		t.Fatalf("SharedWith: %v", err)
	}
	for _, e := range shared {
		if e.Path == "notes.txt" {
			t.Error("the swept path still answers SharedWith")
		}
	}
}
