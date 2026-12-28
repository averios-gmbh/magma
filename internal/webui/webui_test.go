package webui

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestHandlerServesThePageUnCached(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/", Handler())

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))

	if w.Code != 200 {
		t.Errorf("status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/html; charset=utf-8", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	if w.Body.Len() == 0 {
		t.Error("the page body is empty")
	}
}

func TestVendorHandlerServesBundlesUncached(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/vendor/:file", VendorHandler())

	for _, name := range []string{"mammoth.browser.min.js", "xlsx.full.min.js", "pptxjs.umd.js"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/vendor/"+name, nil))

		if w.Code != 200 {
			t.Errorf("%s: status = %d, want 200", name, w.Code)
			continue
		}
		if ct := w.Header().Get("Content-Type"); ct != "application/javascript; charset=utf-8" {
			t.Errorf("%s: Content-Type = %q, want application/javascript; charset=utf-8", name, ct)
		}
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", name, cc)
		}
		if w.Body.Len() == 0 {
			t.Errorf("%s: the bundle body is empty", name)
		}
	}
}

func TestVendorHandlerServesOnlyTheAllowList(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/vendor/:file", VendorHandler())

	// Everything else must 404: the license and notice files sit in the same
	// embedded directory, and traversal attempts must not escape it.
	for _, name := range []string{"NOTICE.txt", "LICENSE.mammoth.txt", "LICENSE.sheetjs.txt",
		"../index.html", "nope.js"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/vendor/"+name, nil))
		if w.Code != 404 {
			t.Errorf("%q: status = %d, want 404", name, w.Code)
		}
	}
}
