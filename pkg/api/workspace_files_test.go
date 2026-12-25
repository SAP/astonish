package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/sandbox"
)

func TestCodeTextPreview(t *testing.T) {
	cut := append([]byte(strings.Repeat("a", codeFilePreviewMax-1)), "é"[0]) // a rune cut by the cap
	for _, tc := range []struct {
		name string
		in   []byte
		want bool
	}{
		{"text", []byte("hello\nwörld"), true},
		{"empty", nil, true},
		{"nul", []byte("PK\x03\x04\x00\x00"), false},
		{"invalid-utf8", []byte{0xff, 0xfe, 'a'}, false},
		{"rune-cut-at-cap", cut, true},
	} {
		if got := codeTextPreview(tc.in); got != tc.want {
			t.Errorf("%s: codeTextPreview = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// botFilesRequest calls the Bot files handler with a scripted container.
func botFilesRequest(t *testing.T, action, path string, exec func(script string) *sandbox.ExecResult) *httptest.ResponseRecorder {
	t.Helper()
	f, bt, backend, _ := botUploadEnv(t, "")
	backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		return exec(spec.Command[len(spec.Command)-1]), nil
	}
	url := "/api/studio/bots/" + bt.bot.ID + "/files"
	if action != "" {
		url += "/" + action
	}
	r := httptest.NewRequest(http.MethodGet, url+"?path="+path, nil).WithContext(f.request(f.user).Context())
	r = mux.SetURLVars(r, map[string]string{"id": bt.bot.ID, "action": action})
	w := httptest.NewRecorder()
	BotFilesHandler(w, r)
	return w
}

func TestWorkspaceFileDownload(t *testing.T) {
	zipBytes := "PK\x03\x04binary\x00data"
	var script string
	w := botFilesRequest(t, "download", "outputs/report%20final.zip", func(s string) *sandbox.ExecResult {
		script = s
		return &sandbox.ExecResult{Stdout: []byte(zipBytes)}
	})
	if w.Code != http.StatusOK || w.Body.String() != zipBytes {
		t.Fatalf("download %d %q", w.Code, w.Body.String())
	}
	if cd := w.Header().Get("Content-Disposition"); cd != `attachment; filename="report final.zip"` {
		t.Fatalf("Content-Disposition %q", cd)
	}
	if w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers %v", w.Header())
	}
	// The read is confined to the workspace (realpath check) and size-capped.
	for _, want := range []string{"realpath -e", "'/root/workspace/outputs/report final.zip'", "exit 5", `cat -- "$P"`} {
		if !strings.Contains(script, want) {
			t.Fatalf("script %q missing %q", script, want)
		}
	}
	if w := botFilesRequest(t, "download", "big.bin", func(string) *sandbox.ExecResult { return &sandbox.ExecResult{ExitCode: 5} }); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too large %d", w.Code)
	}
	if w := botFilesRequest(t, "download", "missing.txt", func(string) *sandbox.ExecResult { return &sandbox.ExecResult{ExitCode: 4} }); w.Code != http.StatusNotFound {
		t.Fatalf("missing %d", w.Code)
	}
	for _, bad := range []string{"../etc/passwd", ""} {
		if w := botFilesRequest(t, "download", bad, func(string) *sandbox.ExecResult { return &sandbox.ExecResult{} }); w.Code != http.StatusBadRequest {
			t.Fatalf("path %q: %d", bad, w.Code)
		}
	}
}

func TestWorkspaceFilePreviewRefusesBinary(t *testing.T) {
	w := botFilesRequest(t, "content", "outputs/data.bin", func(string) *sandbox.ExecResult {
		return &sandbox.ExecResult{Stdout: []byte("\x00\x01\x02binary")}
	})
	if w.Code != http.StatusUnsupportedMediaType || !strings.Contains(w.Body.String(), "download it instead") {
		t.Fatalf("binary preview %d %s", w.Code, w.Body.String())
	}
	w = botFilesRequest(t, "content", "outputs/notes.md", func(string) *sandbox.ExecResult {
		return &sandbox.ExecResult{Stdout: []byte("# Notes\n")}
	})
	if w.Code != http.StatusOK || w.Body.String() != "# Notes\n" {
		t.Fatalf("text preview %d %q", w.Code, w.Body.String())
	}
}

func TestBotFileLinks(t *testing.T) {
	got := botFileLinks([]string{"outputs/flights.md", "outputs/Q3 [final].zip"})
	want := "Files:\n- [flights.md](workspace:outputs/flights.md)\n- [Q3 \\[final\\].zip](workspace:outputs/Q3%20%5Bfinal%5D.zip)"
	if got != want {
		t.Fatalf("links\n%s\nwant\n%s", got, want)
	}
}
