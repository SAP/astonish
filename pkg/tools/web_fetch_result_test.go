package tools

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox/netpolicy"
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
		case "/api":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"missing query parameter 'q'"}`)
		case "/limited":
			w.WriteHeader(429)
			fmt.Fprint(w, "Too many requests, retry after 60 seconds")
		case "/proxy":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(403)
			fmt.Fprint(w, `{"error":"egress denied","detail":"policy violation: host not allowed"}`)
		case "/nginx403":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(403)
			fmt.Fprint(w, "<html><head><title>403 Forbidden</title></head><body><center><h1>403 Forbidden</h1></center><hr><center>nginx</center></body></html>")
		case "/cf522":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(522)
			fmt.Fprint(w, "<html><body><h1>Connection timed out</h1><p>Error code 522</p></body></html>")
		case "/waf":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(403)
			fmt.Fprint(w, "<html><body>Request blocked: policy violation (WAF rule 942100)</body></html>")
		case "/long":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(404)
			fmt.Fprint(w, "<html><body><h1>Not Found</h1><p>"+strings.Repeat("lost ", 200)+"</p></body></html>")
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

	// The start of the response is kept, labelled, so the facts survive.
	for _, tc := range []struct{ path, want string }{
		{"/api", `missing query parameter 'q'`},
		{"/limited", "rate-limited; wait before retrying"},
		{"/limited", "retry after 60 seconds"},
		{"/missing", `Response began: "404: Not Found"`},
		{"/wall", "Please enable JS"},
		{"/api", "Use http_request to see the full response"},
	} {
		_, err := WebFetch(nil, WebFetchArgs{URL: srv.URL + tc.path})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want %q", tc.path, err, tc.want)
		}
	}
	if _, err := WebFetch(nil, WebFetchArgs{URL: srv.URL + "/nginx403"}); err == nil || !strings.Contains(err.Error(), "reads like a network error") || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("nginx 403: %v", err)
	}
	if _, err := WebFetch(nil, WebFetchArgs{URL: srv.URL + "/long"}); err == nil || strings.Contains(err.Error(), "<h1>") || len(err.Error()) > 700 {
		t.Fatalf("long HTML error not stripped and bounded: %v", err)
	}
	// A site's 403 is not a network-policy denial; the egress proxy's is.
	for _, tc := range []struct {
		path   string
		denial bool
	}{{"/denied", false}, {"/wall", false}, {"/nginx403", false}, {"/cf522", false}, {"/waf", false}, {"/proxy", true}} {
		_, err := WebFetch(nil, WebFetchArgs{URL: srv.URL + tc.path})
		if got := netpolicy.LooksLikeNetworkToolDenial(map[string]any{"error": err.Error()}); got != tc.denial {
			t.Fatalf("%s: denial detected = %v, want %v (%v)", tc.path, got, tc.denial, err)
		}
	}

	res, err := WebFetch(nil, WebFetchArgs{URL: srv.URL + "/spa"})
	if err != nil || !strings.Contains(res.Note, "JavaScript") || strings.Contains(res.Note, "Do not treat") {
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

// Routines fetch through the constrained transport: an error status is a
// tool error there too, with the same wording.
func TestWebFetchRoutinePathErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		fmt.Fprint(w, "404: Not Found")
	}))
	defer srv.Close()
	p := RoutineReadPolicy{
		Authorize: func(context.Context, string) error { return nil },
		AllowIP:   func(context.Context, string, net.IP) error { return nil },
	}
	_, err := WebFetch(&toolContextStub{Context: WithRoutineReadPolicy(context.Background(), p)}, WebFetchArgs{URL: srv.URL + "/gone"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") || !strings.Contains(err.Error(), "404: Not Found") {
		t.Fatalf("routine path: %v", err)
	}
}
