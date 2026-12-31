package engine

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func saveDownloadReq(t *testing.T, e *runningEngine, name, body string, hdr map[string]string) *http.Response {
	t.Helper()
	return e.do(t, http.MethodPost, pathDownloads+"?name="+name, strings.NewReader(body), hdr)
}

func TestSaveDownloadWritesUnique(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(downloadsEnv, dir)
	e := startEngine(t)
	var paths []string
	for i := 0; i < 2; i++ {
		resp := saveDownloadReq(t, e, "a.pdf", "%PDF-1.4", auth())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
		var got struct{ Path, Name string }
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, got.Path)
	}
	want := []string{"a.pdf", "a (1).pdf"}
	real, _ := filepath.EvalSymlinks(dir)
	for i, p := range paths {
		if p != filepath.Join(real, want[i]) {
			t.Fatalf("path %d = %q, want %q", i, p, filepath.Join(real, want[i]))
		}
		b, err := os.ReadFile(p)
		if err != nil || string(b) != "%PDF-1.4" {
			t.Fatalf("content %q, %v", b, err)
		}
	}
}

func TestSaveDownloadRejectsPaths(t *testing.T) {
	t.Setenv(downloadsEnv, t.TempDir())
	e := startEngine(t)
	for _, name := range []string{"", "..%2Fx", "a%2Fb", "a%5Cb", "..", "%00x"} {
		if resp := saveDownloadReq(t, e, name, "x", auth()); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("name %q: status %d, want 400", name, resp.StatusCode)
		}
	}
	if n, ok := safeDownloadName(".hidden"); !ok || n != "hidden" {
		t.Fatalf("leading dots: %q %v", n, ok)
	}
	if n, ok := safeDownloadName(strings.Repeat("x", 300) + ".pdf"); !ok || len(n) > downloadsNameMax || !strings.HasSuffix(n, ".pdf") {
		t.Fatalf("long name: %q %v", n, ok)
	}
}

func TestSaveDownloadTooLarge(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(downloadsEnv, dir)
	old := downloadsMaxBytes
	downloadsMaxBytes = 4
	t.Cleanup(func() { downloadsMaxBytes = old })
	e := startEngine(t)
	if resp := saveDownloadReq(t, e, "big.bin", "123456789", auth()); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", resp.StatusCode)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a refused file was kept: %v", entries)
	}
}

func TestSaveDownloadNeedsToken(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(downloadsEnv, dir)
	e := startEngine(t)
	if resp := saveDownloadReq(t, e, "a.txt", "x", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", resp.StatusCode)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("saved without a token: %v", entries)
	}
}
