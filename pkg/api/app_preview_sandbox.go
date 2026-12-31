package api

import (
	"net/http"
	"sync"

	"github.com/SAP/astonish/pkg/apppreview"
	"github.com/SAP/astonish/web"
)

// buildSandboxFullHTML is the sandbox document (see pkg/apppreview).
func buildSandboxFullHTML() string {
	html, _ := apppreview.Full()
	return html
}

// AppPreviewSandboxFullHandler serves the fully self-contained sandbox HTML
// with all JS inlined. The frontend caches this response and uses it as
// iframe.srcdoc, allowing sandbox="allow-scripts" without allow-same-origin.
//
// Uses ETag-based revalidation so browsers always check for freshness after
// a server rebuild, but get a cheap 304 Not Modified when the content hasn't
// changed. This prevents stale sandbox code from being served from browser
// cache after a binary update.
//
// GET /api/app-preview/sandbox-full
func AppPreviewSandboxFullHandler(w http.ResponseWriter, r *http.Request) {
	sandboxFullHTML, sandboxFullETag := apppreview.Full()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// no-cache: browser must revalidate with the server on every use, but can
	// store the response for conditional requests (If-None-Match).
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", sandboxFullETag)

	// If the client already has this version, return 304 (no body).
	if match := r.Header.Get("If-None-Match"); match == sandboxFullETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(sandboxFullHTML))
}

// AppPreviewSandboxHandler serves the legacy sandbox HTML (external script refs).
// Kept for backward compatibility but no longer used by the frontend.
func AppPreviewSandboxHandler(w http.ResponseWriter, r *http.Request) {
	// Build the legacy version with <script src> tags
	legacy := apppreview.Head +
		"\n<script src=\"/api/app-preview/runtime.js\"></script>" +
		"\n<script src=\"/api/app-preview/tailwind.js\"></script>" +
		apppreview.Body
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(legacy))
}

// sandboxRuntimeOnce caches the embedded sandbox-runtime.js file.
var (
	sandboxRuntimeOnce sync.Once
	sandboxRuntimeJS   []byte
)

// AppPreviewRuntimeHandler serves the pre-bundled sandbox runtime JS.
func AppPreviewRuntimeHandler(w http.ResponseWriter, r *http.Request) {
	sandboxRuntimeOnce.Do(func() {
		sandboxRuntimeJS = web.GetSandboxRuntime()
	})
	if sandboxRuntimeJS == nil {
		respondError(w, http.StatusNotFound, "sandbox runtime not found — run 'npm run build' in web/")
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(sandboxRuntimeJS)
}

// tailwindBrowserOnce caches the Tailwind CSS browser runtime.
var (
	tailwindBrowserOnce sync.Once
	tailwindBrowserJS   []byte
)

// AppPreviewTailwindHandler serves the Tailwind CSS v4 browser runtime.
func AppPreviewTailwindHandler(w http.ResponseWriter, r *http.Request) {
	tailwindBrowserOnce.Do(func() {
		tailwindBrowserJS = web.GetTailwindBrowser()
	})
	if tailwindBrowserJS == nil {
		respondError(w, http.StatusNotFound, "tailwind browser runtime not found — run 'npm run build' in web/")
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(tailwindBrowserJS)
}
