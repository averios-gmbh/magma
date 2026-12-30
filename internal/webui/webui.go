// Package webui serves the built-in chat UI: a single self-contained page that
// talks to the agent's HTTP/SSE API so the service can be exercised from a
// browser without a separate front end. It is embedded into the binary, so the
// Docker image carries it too.
package webui

import (
	"embed"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// indexHTML is the chat page. It is self-contained (CSS and JS inline) and
// calls the API same-origin under the api prefix.
//
//go:embed index.html
var indexHTML []byte

// vendor carries the third-party browser bundles the page lazy-loads for
// Office previews (see vendor/NOTICE.txt for provenance and licenses).
//
//go:embed vendor
var vendor embed.FS

// assets carries the UI image assets (the brand logo and its mobile mark),
// embedded like the page and the bundles.
//
//go:embed assets
var assets embed.FS

// vendorFiles is the allow list of bundles the page may request, keyed by the
// URL segment. An explicit map keeps the route from turning into a file
// browser over the embedded directory.
var vendorFiles = map[string]string{
	"mammoth.browser.min.js": "vendor/mammoth.browser.min.js",
	"xlsx.full.min.js":       "vendor/xlsx.full.min.js",
	"pptxjs.umd.js":          "vendor/pptxjs.umd.js",
}

// Handler serves the chat page at the given path. The page itself is open; the
// API calls it makes are the ones protected by the bearer token (if set).
func Handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		// The page changes with every build; no-store keeps a browser from
		// holding on to a stale copy of it.
		c.Header("Cache-Control", "no-store")
		c.Data(200, "text/html; charset=utf-8", indexHTML)
	}
}

// VendorHandler serves one vendored bundle at /vendor/<file>. Like the page,
// the bundles change with every build, so they are served uncached — a page
// and its bundles must never end up as a stale mix.
func VendorHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("file")
		path, ok := vendorFiles[name]
		// The allow list already pins the name; the suffix check is belt and
		// braces so the route can never serve a license or notice file.
		if !ok || !strings.HasSuffix(name, ".js") {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		data, err := vendor.ReadFile(path)
		if err != nil {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Data(200, "application/javascript; charset=utf-8", data)
	}
}

// assetFiles is the allow list of UI image assets, keyed by the URL segment —
// the same explicit-map pattern as vendorFiles, so /assets/<file> can never
// browse the embedded directory.
var assetFiles = map[string]string{
	"magma-logo.png": "assets/magma-logo.png",
	"magma-mark.png": "assets/magma-mark.png",
}

// AssetsHandler serves one UI image asset at /assets/<file>. Like the page
// and the bundles, the assets change with every build and are served
// uncached so a page and its images never end up as a stale mix.
func AssetsHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("file")
		path, ok := assetFiles[name]
		if !ok {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		data, err := assets.ReadFile(path)
		if err != nil {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Data(200, "image/png", data)
	}
}
