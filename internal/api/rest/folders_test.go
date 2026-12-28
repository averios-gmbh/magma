package rest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/averios-gmbh/magma/internal/tools"
	"github.com/gin-gonic/gin"
)

// newFolderRouter builds a gin router with the file and folder endpoints
// registered on a workspace below a temporary directory, and returns it with
// the root.
func newFolderRouter(t *testing.T) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	ws, err := tools.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	g := gin.New()
	group := g.Group("/api/v1")
	RegisterFiles(group, ws, FilesConfig{}, nil)
	RegisterFolders(group, ws, nil)
	return g, root
}

// setupUser fills the user-1 workspace with a known shape: an empty folder,
// a folder with one file, and a two-level tree with one file at the bottom.
func setupUser(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "user-1")
	mk := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, p), 0o755); err != nil {
			t.Fatalf("mkdir %q: %v", p, err)
		}
	}
	write := func(p, content string) {
		t.Helper()
		mk(filepath.Dir(p))
		if err := os.WriteFile(filepath.Join(dir, p), []byte(content), 0o644); err != nil {
			t.Fatalf("write %q: %v", p, err)
		}
	}
	mk("empty-dir")
	write("reports/q1.csv", "a,b\n1,2\n")
	write("deep/nested/readme.txt", "text")
}

// doJSON sends a JSON-bodied request (or a bodiless one when body is nil).
func doJSON(t *testing.T, g *gin.Engine, method, url string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, url, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w
}

func TestFolderCreate(t *testing.T) {
	g, root := newFolderRouter(t)
	setupUser(t, root)
	url := "/api/v1/folders?user_id=user-1"

	w := doJSON(t, g, http.MethodPost, url, map[string]string{"path": "archive"})
	if w.Code != http.StatusOK {
		t.Fatalf("create status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	fi, err := os.Stat(filepath.Join(root, "user-1", "archive"))
	if err != nil || !fi.IsDir() {
		t.Fatalf("archive not created: %v", err)
	}

	// Nested paths are created as needed.
	w = doJSON(t, g, http.MethodPost, url, map[string]string{"path": "a/b/c"})
	if w.Code != http.StatusOK {
		t.Fatalf("nested create status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if fi, err := os.Stat(filepath.Join(root, "user-1", "a", "b", "c")); err != nil || !fi.IsDir() {
		t.Fatalf("a/b/c not created: %v", err)
	}

	// Creating an existing folder is a no-op success.
	w = doJSON(t, g, http.MethodPost, url, map[string]string{"path": "archive"})
	if w.Code != http.StatusOK {
		t.Errorf("duplicate create status = %d, want 200", w.Code)
	}

	// A path that exists as a file is a conflict, not a 500.
	w = doJSON(t, g, http.MethodPost, url, map[string]string{"path": "reports/q1.csv"})
	if w.Code != http.StatusConflict {
		t.Errorf("create over a file status = %d, want 409 (body %q)", w.Code, w.Body.String())
	}

	// Paths that aim at the workspace root or climb out are refused.
	for _, p := range []string{"", "  ", ".", "..", "../x", "reports/", "/abs", "a//b"} {
		w = doJSON(t, g, http.MethodPost, url, map[string]string{"path": p})
		if w.Code != http.StatusBadRequest {
			t.Errorf("path %q status = %d, want 400 (body %q)", p, w.Code, w.Body.String())
		}
	}

	// No user id falls back to the default user; no JSON body is refused.
	w = doJSON(t, g, http.MethodPost, "/api/v1/folders", map[string]string{"path": "x"})
	if w.Code != http.StatusOK {
		t.Errorf("default-user create status = %d, want 200", w.Code)
	}
	if fi, err := os.Stat(filepath.Join(root, DefaultUser, "x")); err != nil || !fi.IsDir() {
		t.Errorf("default-user folder not created: %v", err)
	}
	w = doJSON(t, g, http.MethodPost, url, nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("missing body status = %d, want 400", w.Code)
	}
}

func TestFolderRename(t *testing.T) {
	g, root := newFolderRouter(t)
	setupUser(t, root)
	url := "/api/v1/folders?user_id=user-1"
	wsDir := filepath.Join(root, "user-1")

	// Rename with content moves the whole subtree.
	w := doJSON(t, g, http.MethodPut, url, map[string]string{"from": "reports", "to": "archive"})
	if w.Code != http.StatusOK {
		t.Fatalf("rename status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(wsDir, "archive", "q1.csv")); err != nil {
		t.Errorf("renamed folder lost its file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "reports")); err == nil {
		t.Error("the old path still exists after a rename")
	}

	// The target must not exist.
	w = doJSON(t, g, http.MethodPut, url, map[string]string{"from": "archive", "to": "deep"})
	if w.Code != http.StatusConflict {
		t.Errorf("rename onto an existing folder status = %d, want 409", w.Code)
	}

	// The source must be an existing folder.
	w = doJSON(t, g, http.MethodPut, url, map[string]string{"from": "nope", "to": "x"})
	if w.Code != http.StatusNotFound {
		t.Errorf("rename of a missing folder status = %d, want 404", w.Code)
	}
	w = doJSON(t, g, http.MethodPut, url, map[string]string{"from": "reports/q1.csv", "to": "x"})
	if w.Code != http.StatusNotFound {
		t.Errorf("rename of a file status = %d, want 404", w.Code)
	}

	// A rename to the same path, or into the folder itself, is refused.
	w = doJSON(t, g, http.MethodPut, url, map[string]string{"from": "deep", "to": "deep"})
	if w.Code != http.StatusBadRequest {
		t.Errorf("rename to the same path status = %d, want 400", w.Code)
	}
	w = doJSON(t, g, http.MethodPut, url, map[string]string{"from": "deep", "to": "deep/sub"})
	if w.Code != http.StatusBadRequest {
		t.Errorf("rename into itself status = %d, want 400", w.Code)
	}

	// The target's parent must exist.
	w = doJSON(t, g, http.MethodPut, url, map[string]string{"from": "deep", "to": "nope/x"})
	if w.Code != http.StatusBadRequest {
		t.Errorf("rename to a missing parent status = %d, want 400", w.Code)
	}

	// Moving into an existing parent works (that is a move, not just a rename).
	w = doJSON(t, g, http.MethodPut, url, map[string]string{"from": "deep", "to": "empty-dir/moved"})
	if w.Code != http.StatusOK {
		t.Fatalf("move status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(wsDir, "empty-dir", "moved", "nested", "readme.txt")); err != nil {
		t.Errorf("moved subtree incomplete: %v", err)
	}

	// Invalid paths are refused on either side.
	w = doJSON(t, g, http.MethodPut, url, map[string]string{"from": "..", "to": "x"})
	if w.Code != http.StatusBadRequest {
		t.Errorf("rename from %q status = %d, want 400", "..", w.Code)
	}
	w = doJSON(t, g, http.MethodPut, url, map[string]string{"from": "empty-dir", "to": ""})
	if w.Code != http.StatusBadRequest {
		t.Errorf("rename to empty status = %d, want 400", w.Code)
	}
}

func TestFolderDelete(t *testing.T) {
	g, root := newFolderRouter(t)
	setupUser(t, root)
	url := "/api/v1/folders?user_id=user-1"
	wsDir := filepath.Join(root, "user-1")

	// An empty folder deletes without a flag.
	w := doJSON(t, g, http.MethodDelete, url+"&path=empty-dir", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("delete empty status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(wsDir, "empty-dir")); err == nil {
		t.Error("the empty folder still exists")
	}

	// A non-empty folder refuses without recursive=true, and says how much
	// it holds so a client can ask the user.
	w = doJSON(t, g, http.MethodDelete, url+"&path=reports", nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("delete non-empty status = %d, want 409 (body %q)", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !bytes.Contains([]byte(body), []byte("1 file")) {
		t.Errorf("409 body %q does not carry the file count", body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "reports")); err != nil {
		t.Errorf("the refused delete removed the folder anyway: %v", err)
	}

	// With recursive=true it goes, content and all.
	w = doJSON(t, g, http.MethodDelete, url+"&path=reports&recursive=true", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("recursive delete status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(wsDir, "reports")); err == nil {
		t.Error("the recursive delete left the folder behind")
	}

	// Missing paths and files (not folders) are 404s.
	w = doJSON(t, g, http.MethodDelete, url+"&path=nope", nil)
	if w.Code != http.StatusNotFound {
		t.Errorf("delete missing status = %d, want 404", w.Code)
	}
	w = doJSON(t, g, http.MethodDelete, url+"&path=deep/nested/readme.txt", nil)
	if w.Code != http.StatusNotFound {
		t.Errorf("delete a file status = %d, want 404", w.Code)
	}

	// The workspace root itself can never be the target — with path "." or
	// empty the request is refused and the workspace directory survives.
	for _, p := range []string{".", "", ".."} {
		req := url + "&path=" + p
		if p == "" {
			req = url
		}
		w = doJSON(t, g, http.MethodDelete, req, nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("delete path %q status = %d, want 400", p, w.Code)
		}
	}
	if _, err := os.Stat(wsDir); err != nil {
		t.Errorf("the workspace directory itself was touched: %v", err)
	}

	// Escaping the workspace is refused.
	w = doJSON(t, g, http.MethodDelete, url+"&path=../other", nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("escaping delete status = %d, want 400", w.Code)
	}
}

func TestFileListReportsDirs(t *testing.T) {
	g, root := newFolderRouter(t)
	setupUser(t, root)

	w := doJSON(t, g, http.MethodGet, "/api/v1/files?user_id=user-1", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var resp struct {
		Files []fileEntry `json:"files"`
		Dirs  []string    `json:"dirs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	wantDirs := []string{"deep", "deep/nested", "empty-dir", "reports"}
	if len(resp.Dirs) != len(wantDirs) {
		t.Fatalf("dirs = %v, want %v", resp.Dirs, wantDirs)
	}
	for i, d := range wantDirs {
		if resp.Dirs[i] != d {
			t.Errorf("dirs[%d] = %q, want %q (all: %v)", i, resp.Dirs[i], d, resp.Dirs)
			break
		}
	}
	if len(resp.Files) != 2 {
		t.Errorf("files = %+v, want the two setup files", resp.Files)
	}

	// An unknown user lists as empty — files and dirs both, never null.
	w = doJSON(t, g, http.MethodGet, "/api/v1/files?user_id=user-9", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("empty list status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if !bytes.Contains([]byte(body), []byte(`"files":[]`)) || !bytes.Contains([]byte(body), []byte(`"dirs":[]`)) {
		t.Errorf("empty list body = %q, want empty files and dirs arrays", body)
	}
}
