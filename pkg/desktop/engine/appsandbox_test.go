package engine

import (
	"net/http"
	"strings"
	"testing"
)

// TestAppSandboxServedWithoutToken: the preview iframe loads the sandbox
// document from the engine without a bearer; it carries the sandbox CSP.
func TestAppSandboxServedWithoutToken(t *testing.T) {
	e := startEngine(t)
	resp := e.do(t, http.MethodGet, pathAppSandbox, nil, nil)
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "sandbox_ready") {
		t.Fatalf("status %d, body %.200s", resp.StatusCode, body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "connect-src 'none'") {
		t.Fatalf("CSP %q", csp)
	}
	if resp := e.do(t, http.MethodGet, pathAppSandbox, nil, map[string]string{"If-None-Match": resp.Header.Get("ETag")}); resp.StatusCode != http.StatusNotModified {
		t.Fatalf("revalidation status %d", resp.StatusCode)
	}
	// Only that GET is open: other routes still need the token.
	if resp := e.do(t, http.MethodPost, pathAppSandbox, nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST without token: %d", resp.StatusCode)
	}
	if resp := e.do(t, http.MethodGet, pathHealth, nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("health without token: %d", resp.StatusCode)
	}
}
