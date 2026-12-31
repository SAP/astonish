package engine

import (
	"net/http"

	"github.com/SAP/astonish/pkg/apppreview"
)

// pathAppSandbox serves the generative UI sandbox document (Desktop P5b) for
// Studio chat's app previews. The platform serves it at
// /api/app-preview/sandbox-full, but the webview loads its own pages from
// tauri://, so a relative iframe src finds nothing; the app points the
// preview at this route instead. It needs no token (an iframe cannot send
// one) and is the same static document for everyone.
const pathAppSandbox = "/local/v1/app-preview/sandbox-full"

func handleAppSandbox(w http.ResponseWriter, r *http.Request) {
	html, etag := apppreview.Full()
	w.Header().Set("Content-Security-Policy", apppreview.CSP)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(html))
}
