package rest

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/averios-gmbh/magma/internal/tools"
	"github.com/gin-gonic/gin"
)

// newFilesRouter builds a gin router with the file endpoints registered on a
// workspace below a temporary directory, and returns it with the root.
func newFilesRouter(t *testing.T, cfg FilesConfig) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	ws, err := tools.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	g := gin.New()
	RegisterFiles(g.Group("/api/v1"), ws, cfg, nil)
	return g, root
}

// uploadPart is one part of a test upload.
type uploadPart struct {
	field    string
	filename string
	content  string
}

// doUpload POSTs the parts as a multipart body to the URL.
func doUpload(t *testing.T, g *gin.Engine, url string, parts ...uploadPart) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, p := range parts {
		part, err := mw.CreateFormFile(p.field, p.filename)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		if _, err := io.WriteString(part, p.content); err != nil {
			t.Fatalf("write part: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, url, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w
}

// decodeUpload reads an upload response into its JSON shape.
func decodeUpload(t *testing.T, w *httptest.ResponseRecorder) struct {
	UserID   string         `json:"user_id"`
	Uploaded []uploadedFile `json:"uploaded"`
} {
	t.Helper()
	var resp struct {
		UserID   string         `json:"user_id"`
		Uploaded []uploadedFile `json:"uploaded"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode upload response %q: %v", w.Body.String(), err)
	}
	return resp
}

func TestUploadStoresFiles(t *testing.T) {
	g, root := newFilesRouter(t, FilesConfig{})

	w := doUpload(t, g, "/api/v1/files?user_id=user-1",
		uploadPart{"file", "data.csv", "a,b\n1,2\n"},
		uploadPart{"file", "notes.txt", "hello"},
	)
	if w.Code != http.StatusOK {
		t.Fatalf("upload status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	resp := decodeUpload(t, w)
	if resp.UserID != "user-1" {
		t.Errorf("user_id = %q, want user-1", resp.UserID)
	}
	if len(resp.Uploaded) != 2 {
		t.Fatalf("uploaded %d files, want 2", len(resp.Uploaded))
	}
	if resp.Uploaded[0].Path != "data.csv" || resp.Uploaded[0].Size != int64(len("a,b\n1,2\n")) {
		t.Errorf("first upload = %+v", resp.Uploaded[0])
	}
	if resp.Uploaded[1].Path != "notes.txt" {
		t.Errorf("second upload = %+v", resp.Uploaded[1])
	}
	for _, f := range resp.Uploaded {
		if _, err := os.Stat(filepath.Join(root, "user-1", filepath.FromSlash(f.Path))); err != nil {
			t.Errorf("uploaded file %q not in the workspace: %v", f.Path, err)
		}
	}
}

func TestUploadIntoSubdirectory(t *testing.T) {
	g, root := newFilesRouter(t, FilesConfig{})

	w := doUpload(t, g, "/api/v1/files?user_id=user-1&path=reports",
		uploadPart{"file", "q1.csv", "x"},
	)
	if w.Code != http.StatusOK {
		t.Fatalf("upload status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	resp := decodeUpload(t, w)
	if len(resp.Uploaded) != 1 || resp.Uploaded[0].Path != "reports/q1.csv" {
		t.Fatalf("upload = %+v, want reports/q1.csv", resp.Uploaded)
	}
	if _, err := os.Stat(filepath.Join(root, "user-1", "reports", "q1.csv")); err != nil {
		t.Errorf("file not stored in the subdirectory: %v", err)
	}
}

func TestUploadSanitizesFileNames(t *testing.T) {
	g, root := newFilesRouter(t, FilesConfig{})

	w := doUpload(t, g, "/api/v1/files?user_id=user-1",
		uploadPart{"file", "../../evil.csv", "x"},
		uploadPart{"file", `C:\Users\me\report.csv`, "y"},
	)
	if w.Code != http.StatusOK {
		t.Fatalf("upload status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	resp := decodeUpload(t, w)
	want := map[string]int64{"evil.csv": 1, "report.csv": 1}
	if len(resp.Uploaded) != len(want) {
		t.Fatalf("uploaded %d files, want %d (%+v)", len(resp.Uploaded), len(want), resp.Uploaded)
	}
	for _, f := range resp.Uploaded {
		size, ok := want[f.Path]
		if !ok {
			t.Errorf("unexpected upload path %q", f.Path)
			continue
		}
		if f.Size != size {
			t.Errorf("upload %q size = %d, want %d", f.Path, f.Size, size)
		}
		if _, err := os.Stat(filepath.Join(root, "user-1", f.Path)); err != nil {
			t.Errorf("sanitised file %q missing from the workspace: %v", f.Path, err)
		}
	}
	// Nothing landed above the workspace directory.
	if _, err := os.Stat(filepath.Join(root, "evil.csv")); err == nil {
		t.Error("a traversal filename escaped the workspace")
	}
}

func TestUploadRejectsEscapingPath(t *testing.T) {
	g, _ := newFilesRouter(t, FilesConfig{})

	w := doUpload(t, g, "/api/v1/files?user_id=user-1&path=../escape",
		uploadPart{"file", "x.csv", "x"},
	)
	if w.Code != http.StatusBadRequest {
		t.Errorf("escaping path status = %d, want 400 (body %q)", w.Code, w.Body.String())
	}
}

func TestUploadSizeCap(t *testing.T) {
	g, root := newFilesRouter(t, FilesConfig{MaxUploadBytes: 10})

	w := doUpload(t, g, "/api/v1/files?user_id=user-1",
		uploadPart{"file", "big.csv", strings.Repeat("a", 50)},
	)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over-cap upload status = %d, want 413 (body %q)", w.Code, w.Body.String())
	}
	// The aborted upload left no file and no temp file behind.
	entries, err := os.ReadDir(filepath.Join(root, "user-1"))
	if err != nil {
		t.Fatalf("read workspace dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("workspace dir holds %d entries after the capped upload, want 0", len(entries))
	}
}

func TestUploadRequiresFile(t *testing.T) {
	g, root := newFilesRouter(t, FilesConfig{})

	// A multipart body without any file part.
	w := doUpload(t, g, "/api/v1/files?user_id=user-1")
	if w.Code != http.StatusBadRequest {
		t.Errorf("missing file status = %d, want 400 (body %q)", w.Code, w.Body.String())
	}

	// No user id falls back to the default user, the identity the chat
	// endpoints use, so the file lands in the default workspace.
	w = doUpload(t, g, "/api/v1/files", uploadPart{"file", "x.csv", "x"})
	if w.Code != http.StatusOK {
		t.Fatalf("default-user upload status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, DefaultUser, "x.csv")); err != nil {
		t.Errorf("file not in the default workspace: %v", err)
	}
}

func TestListFiles(t *testing.T) {
	g, root := newFilesRouter(t, FilesConfig{})

	dir := filepath.Join(root, "user-2")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.csv"), []byte("12345"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "a.txt"), []byte("ab"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	// A half-finished upload temp must not show up in the listing.
	if err := os.WriteFile(filepath.Join(dir, ".upload-12345"), []byte("partial"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	// The tool commands keep their state in dot-directories (TMPDIR) and
	// dotfiles; neither the dot entries nor anything below them may show up.
	if err := os.MkdirAll(filepath.Join(dir, ".tmp"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".tmp", "scratch"), []byte("junk"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitconfig"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/files?user_id=user-2", nil)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var resp struct {
		UserID string      `json:"user_id"`
		Files  []fileEntry `json:"files"`
		Dirs   []string    `json:"dirs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(resp.Files) != 2 {
		t.Fatalf("listed %d files, want 2 (%+v)", len(resp.Files), resp.Files)
	}
	if resp.Files[0].Path != "b.csv" || resp.Files[0].Size != 5 {
		t.Errorf("first entry = %+v, want b.csv of 5 bytes", resp.Files[0])
	}
	if resp.Files[1].Path != "sub/a.txt" || resp.Files[1].Size != 2 {
		t.Errorf("second entry = %+v, want sub/a.txt of 2 bytes", resp.Files[1])
	}
	if resp.Files[0].Modified.IsZero() {
		t.Error("listing entry carries no modification time")
	}
	for _, d := range resp.Dirs {
		if strings.HasPrefix(d, ".") {
			t.Errorf("dirs %v carries the dot directory %q", resp.Dirs, d)
		}
	}
	if len(resp.Dirs) != 1 || resp.Dirs[0] != "sub" {
		t.Errorf("dirs = %v, want [sub]", resp.Dirs)
	}

	// An unknown user lists as empty, not as an error.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/files?user_id=user-3", nil)
	w = httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("empty list status = %d, want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"files":[]`) {
		t.Errorf("empty list body = %q, want an empty files array", w.Body.String())
	}

	// No user id falls back to the default user, whose workspace is empty.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/files", nil)
	w = httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("default-user list status = %d, want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"files":[]`) {
		t.Errorf("default-user list body = %q, want an empty files array", w.Body.String())
	}
}

func TestDownloadFile(t *testing.T) {
	g, root := newFilesRouter(t, FilesConfig{})

	dir := filepath.Join(root, "user-4")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "a,b\n1,2\n"
	if err := os.WriteFile(filepath.Join(dir, "result.csv"), []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	get := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		return w
	}

	// A file downloads as an attachment with its content.
	w := get("/api/v1/files/download?user_id=user-4&path=result.csv")
	if w.Code != http.StatusOK {
		t.Fatalf("download status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if body := w.Body.String(); body != content {
		t.Errorf("download body = %q, want %q", body, content)
	}
	if disp := w.Header().Get("Content-Disposition"); !strings.Contains(disp, "attachment") ||
		!strings.Contains(disp, "result.csv") {
		t.Errorf("Content-Disposition = %q, want an attachment named result.csv", disp)
	}

	// A missing file is a 404.
	if w := get("/api/v1/files/download?user_id=user-4&path=nope.csv"); w.Code != http.StatusNotFound {
		t.Errorf("missing file status = %d, want 404", w.Code)
	}
	// A directory is a 404, not a download.
	if w := get("/api/v1/files/download?user_id=user-4&path=sub"); w.Code != http.StatusNotFound {
		t.Errorf("directory status = %d, want 404", w.Code)
	}
	// A path that climbs into another user's workspace is refused.
	if w := get("/api/v1/files/download?user_id=user-4&path=../user-9/result.csv"); w.Code != http.StatusBadRequest {
		t.Errorf("escaping path status = %d, want 400", w.Code)
	}
	// A path far above the root is refused too.
	if w := get("/api/v1/files/download?user_id=user-4&path=../../../etc/passwd"); w.Code != http.StatusBadRequest {
		t.Errorf("root-escaping path status = %d, want 400", w.Code)
	}
	// A missing path is a bad request; a missing user id falls back to the
	// default user, where the file does not exist.
	if w := get("/api/v1/files/download?user_id=user-4"); w.Code != http.StatusBadRequest {
		t.Errorf("missing path status = %d, want 400", w.Code)
	}
	if w := get("/api/v1/files/download?path=result.csv"); w.Code != http.StatusNotFound {
		t.Errorf("default-user download status = %d, want 404", w.Code)
	}
}

func TestFileMove(t *testing.T) {
	g, root := newFilesRouter(t, FilesConfig{})
	setupUser(t, root)
	url := "/api/v1/files/move?user_id=user-1"
	wsDir := filepath.Join(root, "user-1")

	// Renaming within the folder keeps the content.
	w := doJSON(t, g, http.MethodPut, url,
		map[string]string{"from": "reports/q1.csv", "to": "reports/q1b.csv"})
	if w.Code != http.StatusOK {
		t.Fatalf("rename status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	content, err := os.ReadFile(filepath.Join(wsDir, "reports", "q1b.csv"))
	if err != nil || string(content) != "a,b\n1,2\n" {
		t.Errorf("renamed file wrong: %q, %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "reports", "q1.csv")); err == nil {
		t.Error("the old path still exists after the move")
	}

	// Moving into an existing folder works.
	w = doJSON(t, g, http.MethodPut, url,
		map[string]string{"from": "reports/q1b.csv", "to": "deep/q1b.csv"})
	if w.Code != http.StatusOK {
		t.Fatalf("move status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(wsDir, "deep", "q1b.csv")); err != nil {
		t.Errorf("moved file missing: %v", err)
	}

	// The target must not exist — file or folder alike.
	w = doJSON(t, g, http.MethodPut, url,
		map[string]string{"from": "deep/q1b.csv", "to": "deep/nested/readme.txt"})
	if w.Code != http.StatusConflict {
		t.Errorf("move onto a file status = %d, want 409", w.Code)
	}
	w = doJSON(t, g, http.MethodPut, url,
		map[string]string{"from": "deep/q1b.csv", "to": "deep/nested"})
	if w.Code != http.StatusConflict {
		t.Errorf("move onto a folder status = %d, want 409", w.Code)
	}

	// The target's parent must exist: a move never creates folders.
	w = doJSON(t, g, http.MethodPut, url,
		map[string]string{"from": "deep/q1b.csv", "to": "nope/x.csv"})
	if w.Code != http.StatusBadRequest {
		t.Errorf("move to a missing parent status = %d, want 400", w.Code)
	}

	// The source must be an existing file.
	w = doJSON(t, g, http.MethodPut, url,
		map[string]string{"from": "nope.csv", "to": "x.csv"})
	if w.Code != http.StatusNotFound {
		t.Errorf("move of a missing file status = %d, want 404", w.Code)
	}
	w = doJSON(t, g, http.MethodPut, url,
		map[string]string{"from": "deep", "to": "x"})
	if w.Code != http.StatusBadRequest {
		t.Errorf("move of a directory status = %d, want 400", w.Code)
	}

	// A move to the same path is refused, invalid paths never reach the disk.
	w = doJSON(t, g, http.MethodPut, url,
		map[string]string{"from": "deep/q1b.csv", "to": "deep/q1b.csv"})
	if w.Code != http.StatusBadRequest {
		t.Errorf("move to the same path status = %d, want 400", w.Code)
	}
	for _, bad := range [][2]string{
		{"../x.csv", "x.csv"}, {"x.csv", "."}, {"x.csv", "a//b"}, {"", "x.csv"},
	} {
		w = doJSON(t, g, http.MethodPut, url,
			map[string]string{"from": bad[0], "to": bad[1]})
		if w.Code != http.StatusBadRequest {
			t.Errorf("move %q → %q status = %d, want 400", bad[0], bad[1], w.Code)
		}
	}

	// Nothing escaped: the workspace root holds only the user directory.
	// (The default-user case below creates the default workspace, so it
	// runs last.)
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read root: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "user-1" {
		t.Errorf("workspace root holds %+v, want only user-1", entries)
	}

	// No JSON body is a bad request; no user id falls back to the default
	// user, where the source does not exist.
	w = doJSON(t, g, http.MethodPut, url, nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("missing body status = %d, want 400", w.Code)
	}
	w = doJSON(t, g, http.MethodPut, "/api/v1/files/move",
		map[string]string{"from": "a", "to": "b"})
	if w.Code != http.StatusNotFound {
		t.Errorf("default-user move status = %d, want 404", w.Code)
	}
}

func TestFileDelete(t *testing.T) {
	g, root := newFilesRouter(t, FilesConfig{})
	setupUser(t, root)
	url := "/api/v1/files?user_id=user-1"
	wsDir := filepath.Join(root, "user-1")

	// Deleting an existing file removes it — and only it.
	w := doJSON(t, g, http.MethodDelete, url+"&path=reports/q1.csv", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("delete status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(wsDir, "reports", "q1.csv")); err == nil {
		t.Error("the file still exists after the delete")
	}
	if _, err := os.Stat(filepath.Join(wsDir, "reports")); err != nil {
		t.Errorf("the delete took the folder with it: %v", err)
	}

	// A missing file is a 404.
	w = doJSON(t, g, http.MethodDelete, url+"&path=nope.csv", nil)
	if w.Code != http.StatusNotFound {
		t.Errorf("delete missing status = %d, want 404 (body %q)", w.Code, w.Body.String())
	}

	// A directory is not a file — folders have their own, guarded endpoint.
	w = doJSON(t, g, http.MethodDelete, url+"&path=reports", nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("delete a directory status = %d, want 400 (body %q)", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(wsDir, "reports")); err != nil {
		t.Errorf("the refused delete removed the folder anyway: %v", err)
	}

	// The workspace root itself and escaping paths are refused, and the
	// workspace directory survives.
	for _, p := range []string{"", ".", "..", "../x", "reports/"} {
		req := url + "&path=" + p
		if p == "" {
			req = url
		}
		w = doJSON(t, g, http.MethodDelete, req, nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("delete path %q status = %d, want 400 (body %q)", p, w.Code, w.Body.String())
		}
	}
	if _, err := os.Stat(wsDir); err != nil {
		t.Errorf("the workspace directory itself was touched: %v", err)
	}

	// No user id falls back to the default user, where the file does not
	// exist.
	w = doJSON(t, g, http.MethodDelete, "/api/v1/files?path=x", nil)
	if w.Code != http.StatusNotFound {
		t.Errorf("default-user delete status = %d, want 404", w.Code)
	}

	// The listing no longer knows the file.
	w = doJSON(t, g, http.MethodGet, "/api/v1/files?user_id=user-1", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200", w.Code)
	}
	var resp struct {
		Files []fileEntry `json:"files"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	for _, f := range resp.Files {
		if f.Path == "reports/q1.csv" {
			t.Error("the deleted file still shows up in the listing")
		}
	}
}

// newViewRouter builds a gin router with the view endpoint registered on a
// workspace below a temporary directory, and returns it with the root. The
// token mirrors the root.go wiring: the view route sits outside the
// bearer-auth group and checks the token itself.
func newViewRouter(t *testing.T, token string) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	ws, err := tools.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	g := gin.New()
	RegisterFilesView(g.Group("/api/v1"), ws, token, NewDataTokens(), nil, false, nil)
	return g, root
}

func TestFileView(t *testing.T) {
	g, root := newViewRouter(t, "")
	dir := filepath.Join(root, "user-1")
	// The workspace creates a user's directory on demand; the test writes
	// fixtures before any request, so it makes the directory itself.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir user dir: %v", err)
	}
	files := map[string]string{
		"page.html": "<h1>Hi</h1>",
		"pic.png":   "\x89PNG\r\n\x1a\nfake",
		"data.zip":  "zipbytes",
		"notes.md":  "# hi",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	get := func(target string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		return w
	}

	// HTML: inline, the type a browser renders, and the CSP sandbox that
	// gives the top-level document an opaque origin.
	w := get("/api/v1/files/view?user_id=user-1&path=page.html", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("view status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/html; charset=utf-8", got)
	}
	if got := w.Header().Get("Content-Security-Policy"); got != "sandbox allow-scripts" {
		t.Errorf("Content-Security-Policy = %q, want the sandbox", got)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Disposition"), "inline;") {
		t.Errorf("Content-Disposition = %q, want inline", w.Header().Get("Content-Disposition"))
	}
	if w.Body.String() != "<h1>Hi</h1>" {
		t.Errorf("body = %q, want the file content", w.Body.String())
	}
	// Hygiene headers on every view response.
	if got := w.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if got := w.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q, want no-referrer", got)
	}
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}

	// Images and text get their renderable types, and no CSP sandbox — they
	// carry no scripts.
	for name, want := range map[string]string{
		"pic.png":  "image/png",
		"notes.md": "text/plain; charset=utf-8",
	} {
		w := get("/api/v1/files/view?user_id=user-1&path="+name, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("view %s status = %d, want 200", name, w.Code)
		}
		if got := w.Header().Get("Content-Type"); got != want {
			t.Errorf("view %s Content-Type = %q, want %q", name, got, want)
		}
		if got := w.Header().Get("Content-Security-Policy"); got != "" {
			t.Errorf("view %s CSP = %q, want none", name, got)
		}
	}

	// Anything else falls back to a download.
	w = get("/api/v1/files/view?user_id=user-1&path=data.zip", nil)
	if got := w.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Errorf("zip Content-Type = %q, want application/octet-stream", got)
	}

	// The guards are the download endpoint's.
	if w := get("/api/v1/files/view?user_id=user-1&path=../user-9/x", nil); w.Code != http.StatusBadRequest {
		t.Errorf("escaping path status = %d, want 400", w.Code)
	}
	if w := get("/api/v1/files/view?user_id=user-1", nil); w.Code != http.StatusBadRequest {
		t.Errorf("missing path status = %d, want 400", w.Code)
	}
	if w := get("/api/v1/files/view?user_id=user-1&path=nope.html", nil); w.Code != http.StatusNotFound {
		t.Errorf("missing file status = %d, want 404", w.Code)
	}
	if w := get("/api/v1/files/view?user_id=user-1&path=sub", nil); w.Code != http.StatusNotFound {
		t.Errorf("directory status = %d, want 404", w.Code)
	}
}

func TestFileViewAuth(t *testing.T) {
	g, root := newViewRouter(t, "sekret")
	if err := os.MkdirAll(filepath.Join(root, "user-1"), 0o755); err != nil {
		t.Fatalf("mkdir user dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "user-1", "page.html"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	url := "/api/v1/files/view?user_id=user-1&path=page.html"

	// No token at all, and a wrong one, are refused.
	req := httptest.NewRequest(http.MethodGet, url, nil)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("no token status = %d, want 401", w.Code)
	}
	w = httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url+"&token=nope", nil))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("wrong token status = %d, want 401", w.Code)
	}

	// The token query parameter carries the tab open.
	w = httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url+"&token=sekret", nil))
	if w.Code != http.StatusOK {
		t.Errorf("token query status = %d, want 200", w.Code)
	}

	// So does the header, for callers that can send one.
	req = httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer sekret")
	w = httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("bearer header status = %d, want 200", w.Code)
	}
}

// newDataRouter builds a gin router with the data endpoints registered on a
// workspace below a temporary directory, and returns it with the root. The
// token mirrors the root.go wiring: the data routes sit outside the
// bearer-auth group and check the token themselves.
func newDataRouter(t *testing.T, cfg FilesConfig, token string) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	ws, err := tools.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	g := gin.New()
	RegisterData(g.Group("/api/v1"), ws, cfg, token, NewDataTokens(), nil, false)
	return g, root
}

// putData sends one PUT /files/data request with the given body.
func putData(t *testing.T, g *gin.Engine, url, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, url, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w
}

func TestDataStore(t *testing.T) {
	g, root := newDataRouter(t, FilesConfig{}, "")
	// The workspace creates a user's directory on demand; the test reads
	// fixtures before any request, so it makes the directory itself.
	if err := os.MkdirAll(filepath.Join(root, "user-1"), 0o755); err != nil {
		t.Fatalf("mkdir user dir: %v", err)
	}
	url := "/api/v1/files/data?user_id=user-1&path="

	// Overwrite: the file lands with its content, the response reports it,
	// and a parent directory that did not exist is created.
	w := putData(t, g, url+"data%2Fanswers.json", `{"a":1}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("store status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var resp struct {
		UserID string `json:"user_id"`
		Path   string `json:"path"`
		Size   int64  `json:"size"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode store response: %v", err)
	}
	if resp.UserID != "user-1" || resp.Path != "data/answers.json" || resp.Size != 7 {
		t.Errorf("store response = %+v, want user-1 / data/answers.json / 7", resp)
	}
	saved, err := os.ReadFile(filepath.Join(root, "user-1", "data", "answers.json"))
	if err != nil {
		t.Fatalf("stored file missing: %v", err)
	}
	if string(saved) != `{"a":1}` {
		t.Errorf("stored content = %q, want the body", saved)
	}
	// A second store replaces the file.
	w = putData(t, g, url+"data%2Fanswers.json", `{"b":22}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("re-store status = %d, want 200", w.Code)
	}
	saved, _ = os.ReadFile(filepath.Join(root, "user-1", "data", "answers.json"))
	if string(saved) != `{"b":22}` {
		t.Errorf("re-stored content = %q, want the new body", saved)
	}

	// Append adds one JSON line per call — the JSONL shape.
	for _, rec := range []string{`{"n":1}`, `{"n":2}`} {
		w := putData(t, g, url+"data%2Flog.jsonl&mode=append", rec, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("append status = %d, want 200 (body %q)", w.Code, w.Body.String())
		}
	}
	saved, err = os.ReadFile(filepath.Join(root, "user-1", "data", "log.jsonl"))
	if err != nil {
		t.Fatalf("appended file missing: %v", err)
	}
	if string(saved) != "{\"n\":1}\n{\"n\":2}\n" {
		t.Errorf("JSONL content = %q, want one record per line", saved)
	}
	// A record that is not a single JSON value is refused, and the file
	// keeps its previous content.
	w = putData(t, g, url+"data%2Flog.jsonl&mode=append", `not json`, nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("invalid append status = %d, want 400", w.Code)
	}
	saved, _ = os.ReadFile(filepath.Join(root, "user-1", "data", "log.jsonl"))
	if strings.Contains(string(saved), "not json") {
		t.Error("the refused append changed the file")
	}

	// The size cap: one byte over is a 413, and nothing is stored.
	g2, root2 := newDataRouter(t, FilesConfig{MaxDataBytes: 8}, "")
	if err := os.MkdirAll(filepath.Join(root2, "user-1"), 0o755); err != nil {
		t.Fatalf("mkdir user dir: %v", err)
	}
	w = putData(t, g2, "/api/v1/files/data?user_id=user-1&path=x.json", "123456789", nil)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("over-cap status = %d, want 413", w.Code)
	}
	if _, err := os.Stat(filepath.Join(root2, "user-1", "x.json")); err == nil {
		t.Error("the over-cap request stored a file")
	}

	// The path guards are the file endpoints'.
	for _, p := range []string{"", ".", "..", "../x", "a//b"} {
		target := url + p
		if p == "" {
			target = url
		}
		w := putData(t, g, target, "x", nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("store path %q status = %d, want 400", p, w.Code)
		}
	}

	// CORS: the sandboxed documents that call the endpoint can read the
	// response, and the preflight a PUT triggers is answered.
	w = putData(t, g, url+"cors.json", `{"c":1}`, nil)
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("store ACAO = %q, want *", got)
	}
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/files/data", nil)
	req.Header.Set("Origin", "null")
	req.Header.Set("Access-Control-Request-Method", "PUT")
	w = httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Errorf("preflight status = %d, want 204", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "PUT") {
		t.Errorf("preflight allow-methods = %q, want it to include PUT", got)
	}
}

func TestDataRead(t *testing.T) {
	g, root := newDataRouter(t, FilesConfig{}, "")
	if err := os.MkdirAll(filepath.Join(root, "user-1"), 0o755); err != nil {
		t.Fatalf("mkdir user dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "user-1", "data.json"), []byte(`{"a":1}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "user-1", "notes.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	get := func(target string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		return w
	}

	// The stored data comes back, JSON with the JSON content type.
	w := get("/api/v1/files/data?user_id=user-1&path=data.json")
	if w.Code != http.StatusOK {
		t.Fatalf("read status = %d, want 200", w.Code)
	}
	if w.Body.String() != `{"a":1}` {
		t.Errorf("read body = %q, want the stored data", w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("read Content-Type = %q, want application/json", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("read ACAO = %q, want *", got)
	}
	// Anything else reads back as plain text.
	w = get("/api/v1/files/data?user_id=user-1&path=notes.txt")
	if got := w.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Errorf("txt read Content-Type = %q, want text/plain", got)
	}

	// The guards and the misses.
	if w := get("/api/v1/files/data?user_id=user-1&path=nope.json"); w.Code != http.StatusNotFound {
		t.Errorf("missing file status = %d, want 404", w.Code)
	}
	if w := get("/api/v1/files/data?user_id=user-1&path=../user-9/x"); w.Code != http.StatusBadRequest {
		t.Errorf("escaping path status = %d, want 400", w.Code)
	}
	if w := get("/api/v1/files/data?user_id=user-1"); w.Code != http.StatusBadRequest {
		t.Errorf("missing path status = %d, want 400", w.Code)
	}
}

func TestDataAuth(t *testing.T) {
	g, root := newDataRouter(t, FilesConfig{}, "sekret")
	if err := os.MkdirAll(filepath.Join(root, "user-1"), 0o755); err != nil {
		t.Fatalf("mkdir user dir: %v", err)
	}
	url := "/api/v1/files/data?user_id=user-1&path=x.json"

	// No token at all, and a wrong one, are refused — on both verbs.
	if w := putData(t, g, url, `{}`, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("PUT without token status = %d, want 401", w.Code)
	}
	if w := putData(t, g, url+"&token=nope", `{}`, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("PUT with wrong token status = %d, want 401", w.Code)
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("GET without token status = %d, want 401", w.Code)
	}

	// The token query parameter carries the sandboxed document's call, and
	// the header carries a caller that can send one.
	if w := putData(t, g, url+"&token=sekret", `{"a":1}`, nil); w.Code != http.StatusOK {
		t.Errorf("PUT with token query status = %d, want 200", w.Code)
	}
	if w := putData(t, g, url, `{"b":2}`, map[string]string{"Authorization": "Bearer sekret"}); w.Code != http.StatusOK {
		t.Errorf("PUT with bearer header status = %d, want 200", w.Code)
	}
	// The preflight is never authenticated — it carries no credentials.
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/files/data", nil)
	req.Header.Set("Access-Control-Request-Method", "PUT")
	w = httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Errorf("preflight status = %d, want 204", w.Code)
	}
}
