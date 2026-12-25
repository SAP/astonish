package netpolicy

import "testing"

func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost":      true,
		"LOCALHOST":      true,
		"app.localhost":  true,
		"127.0.0.1":      true,
		"127.4.5.6":      true,
		"::1":            true,
		"[::1]":          true,
		"0.0.0.0":        true,
		"":               false,
		"example.com":    false,
		"localhost.com":  false,
		"10.0.0.1":       false,
		"api.openai.com": false,
	} {
		if got := IsLoopbackHost(host); got != want {
			t.Errorf("IsLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestExtractDenialSkipsLoopback(t *testing.T) {
	resp := map[string]any{"error": "page.goto: net::ERR_CONNECTION_REFUSED at http://localhost:8123/"}
	if got := ExtractDenialFromToolError(resp, "http://localhost:8123/preview"); len(got) != 0 {
		t.Fatalf("loopback must not be a denial, got %v", got)
	}
	resp = map[string]any{"error": `Get "https://127.0.0.1:9000/x": dial tcp 127.0.0.1:9000: connect: connection refused`}
	if got := ExtractDenialFromToolError(resp, ""); len(got) != 0 {
		t.Fatalf("127.0.0.1 must not be a denial, got %v", got)
	}
	resp = map[string]any{"error": "net::ERR_TUNNEL_CONNECTION_FAILED"}
	got := ExtractDenialFromToolError(resp, "https://example.com/a")
	if len(got) != 1 || got[0]["host"] != "example.com" {
		t.Fatalf("external host must stay a denial, got %v", got)
	}
}
