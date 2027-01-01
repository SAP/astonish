package engine

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestOpenableURL: loopback http(s) URLs and the signed-in platform's exact
// origin are opened; nothing else is.
func TestOpenableURL(t *testing.T) {
	const platform = "https://astonish.example.com"
	allowed := map[string]string{
		"https://astonish.example.com/code/s1#terminal": platform,
		"https://ASTONISH.example.com/settings":         platform,
		"https://astonish.example.com":                  platform,
		"http://127.0.0.1:5173/":                        platform,
		"http://localhost:3000/app":                     "",
	}
	for u, p := range allowed {
		if got, err := openableURL(u, p); err != nil || got == "" {
			t.Fatalf("%q (platform %q) refused: %v", u, p, err)
		}
	}
	refused := map[string]string{
		"https://evil.example/":                        platform,
		"https://astonish.example.com.evil.example/":   platform,
		"https://evilastonish.example.com/":            platform,
		"https://astonish.example.com:8443/":           platform,
		"http://astonish.example.com/":                 platform,
		"https://user:pw@astonish.example.com/":        platform,
		"https://user@astonish.example.com/":           platform,
		"javascript:alert(1)":                          platform,
		"file:///etc/passwd":                           platform,
		"astonish.example.com/code":                    platform,
		"//astonish.example.com/code":                  platform,
		"https:astonish.example.com/code":              platform,
		"":                                             platform,
		"https://astonish.example.com/code/s1#running": "",
		"ftp://127.0.0.1/":                             platform,
	}
	for u, p := range refused {
		if got, err := openableURL(u, p); err == nil {
			t.Fatalf("%q (platform %q) accepted as %q", u, p, got)
		}
	}
}

func TestOpenURLRoute(t *testing.T) {
	e := startPlatformEngine(t, newMemSecrets(), "")
	post := func(u string, hdr map[string]string) (int, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"url": u})
		resp := e.do(t, http.MethodPost, pathOpenURL, strings.NewReader(string(body)), hdr)
		return resp.StatusCode, readAll(t, resp)
	}
	opened := func() []string {
		e.mu.Lock()
		defer e.mu.Unlock()
		return append([]string(nil), (*e.opened)...)
	}

	// The engine token is required.
	if st, out := post("http://127.0.0.1:3000/", map[string]string{"Content-Type": "application/json"}); st != http.StatusUnauthorized {
		t.Fatalf("without token: %d %s", st, out)
	}
	// Disconnected: loopback only.
	if st, out := post("http://127.0.0.1:3000/x", auth()); st != http.StatusOK || !strings.Contains(out, `"opened"`) {
		t.Fatalf("loopback: %d %s", st, out)
	}
	if got := opened(); len(got) != 1 || !strings.HasSuffix(got[0], " http://127.0.0.1:3000/x") {
		t.Fatalf("opened %v", got)
	}
	for _, bad := range []string{"https://evil.example/", "javascript:alert(1)", "file:///etc/passwd", "https://user@127.0.0.1/"} {
		if st, out := post(bad, auth()); st != http.StatusBadRequest || !strings.Contains(out, "only the signed-in platform or loopback URLs can be opened") {
			t.Fatalf("%q: %d %s", bad, st, out)
		}
	}
	if len(opened()) != 1 {
		t.Fatalf("a refused URL was opened: %v", opened())
	}

	// Signed in: the platform's own pages (the fake platform is on a
	// loopback address, so this is also the loopback rule; the platform
	// rule itself is TestOpenableURL's).
	fp := newFakePlatform(t)
	connectOK(t, e, fp)
	if st, out := post(fp.srv.URL+"/code/s1#files", auth()); st != http.StatusOK {
		t.Fatalf("platform page: %d %s", st, out)
	}
	if got := opened(); !strings.HasSuffix(got[len(got)-1], " "+fp.srv.URL+"/code/s1#files") {
		t.Fatalf("opened %v", got)
	}
	if st, out := post("https://evil.example/", auth()); st != http.StatusBadRequest {
		t.Fatalf("foreign while connected: %d %s", st, out)
	}
	if st, _ := post("x", auth()); st != http.StatusBadRequest {
		t.Fatalf("garbage: %d", st)
	}
	resp := e.do(t, http.MethodPost, pathOpenURL, strings.NewReader("{"), auth())
	if _ = readAll(t, resp); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad body: %d", resp.StatusCode)
	}
}
