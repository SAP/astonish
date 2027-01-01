package tools

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Pages models misread as content in the evaluation: a 404 body ("404: Not
// Found" from raw.githubusercontent.com), a 401 bot wall ("Please enable JS
// and disable any ad blocker" from reuters.com) and empty JavaScript-only
// pages (weaviate.io) all came back as successful fetches.
func TestWebFetchErrorStatusAndThinPages(t *testing.T) {
	old := webFetchCheckSSRF
	webFetchCheckSSRF = func(string) error { return nil }
	t.Cleanup(func() { webFetchCheckSSRF = old })

	article := "<html><head><title>Release notes</title></head><body><article><h1>Release 1.2</h1><p>" +
		strings.Repeat("This release adds hybrid search and faster indexing. ", 20) + "</p></article></body></html>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(404)
			fmt.Fprint(w, "404: Not Found")
		case "/wall":
			w.Header().Set("Content-Type", "text/html;charset=utf-8")
			w.WriteHeader(401)
			fmt.Fprint(w, "<html><body>Please enable JS and disable any ad blocker</body></html>")
		case "/denied":
			w.WriteHeader(403)
		case "/down":
			w.WriteHeader(503)
		case "/spa":
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			fmt.Fprint(w, `<html><head><script src="/app.js"></script></head><body><div id="root"></div></body></html>`)
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"ok":true}`)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, article)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		path, wantErr string
	}{
		{"/missing", "HTTP 404"},
		{"/wall", "HTTP 401"},
		{"/denied", "HTTP 403"},
		{"/down", "HTTP 503"},
	} {
		res, err := WebFetch(nil, WebFetchArgs{URL: srv.URL + tc.path})
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) || res.Content != "" {
			t.Fatalf("%s: err=%v content=%q, want an error with %q", tc.path, err, res.Content, tc.wantErr)
		}
		// A site's own 403 must not look like a sandbox egress denial.
		if msg := strings.ToLower(err.Error()); strings.Contains(msg, "403 forbidden") || strings.Contains(msg, "\": forbidden") {
			t.Fatalf("%s: error %q would match proxy-denial detection", tc.path, err)
		}
	}

	res, err := WebFetch(nil, WebFetchArgs{URL: srv.URL + "/spa"})
	if err != nil || !strings.Contains(res.Note, "JavaScript") {
		t.Fatalf("empty JS page: err=%v note=%q", err, res.Note)
	}
	res, err = WebFetch(nil, WebFetchArgs{URL: srv.URL + "/spa", Mode: "raw"})
	if err != nil || res.Note != "" {
		t.Fatalf("raw mode returns the HTML, no note: err=%v note=%q", err, res.Note)
	}
	res, err = WebFetch(nil, WebFetchArgs{URL: srv.URL + "/article"})
	if err != nil || res.Note != "" || res.Status != 200 || !strings.Contains(res.Content, "hybrid search") {
		t.Fatalf("real article: err=%v note=%q status=%d", err, res.Note, res.Status)
	}
	res, err = WebFetch(nil, WebFetchArgs{URL: srv.URL + "/json"})
	if err != nil || res.Note != "" {
		t.Fatalf("short JSON is not a thin page: err=%v note=%q", err, res.Note)
	}
}
