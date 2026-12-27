package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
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

// fileStream is an ExecStream that serves fixed bytes and an exit code.
type fileStream struct {
	r    *strings.Reader
	code int
}

func (s *fileStream) Read(p []byte) (int, error)  { return s.r.Read(p) }
func (s *fileStream) Write(p []byte) (int, error) { return len(p), nil }
func (s *fileStream) Resize(int, int) error       { return nil }
func (s *fileStream) Wait() (int, error)          { return s.code, nil }
func (s *fileStream) Close() error                { return nil }

// botDownloadRequest calls the Bot download with a scripted stat (Exec) and
// a scripted streamed read (ExecStreaming).
func botDownloadRequest(t *testing.T, path string, stat func(script string) *sandbox.ExecResult, read func(script string) *fileStream) (*httptest.ResponseRecorder, *int) {
	t.Helper()
	f, bt, backend, _ := botUploadEnv(t, "")
	backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		return stat(spec.Command[len(spec.Command)-1]), nil
	}
	streams := 0
	backend.ExecStreamingFn = func(_ string, spec sandbox.ExecStreamSpec) (sandbox.ExecStream, error) {
		streams++
		return read(spec.Command[len(spec.Command)-1]), nil
	}
	r := httptest.NewRequest(http.MethodGet, "/api/studio/bots/"+bt.bot.ID+"/files/download?path="+path, nil).WithContext(f.request(f.user).Context())
	r = mux.SetURLVars(r, map[string]string{"id": bt.bot.ID, "action": "download"})
	w := httptest.NewRecorder()
	BotFilesHandler(w, r)
	return w, &streams
}

// TestWorkspaceFileDownload: a download stats the file, then streams it
// from the container (never buffering the whole file), both confined to
// the workspace.
func TestWorkspaceFileDownload(t *testing.T) {
	zipBytes := "PK\x03\x04binary\x00data"
	var statScript, readScript string
	w, streams := botDownloadRequest(t, "outputs/report%20final.zip",
		func(s string) *sandbox.ExecResult {
			statScript = s
			return &sandbox.ExecResult{Stdout: []byte(strconv.Itoa(len(zipBytes)) + "\n")}
		},
		func(s string) *fileStream { readScript = s; return &fileStream{r: strings.NewReader(zipBytes)} })
	if w.Code != http.StatusOK || w.Body.String() != zipBytes || *streams != 1 {
		t.Fatalf("download %d %q streams=%d", w.Code, w.Body.String(), *streams)
	}
	if cd := w.Header().Get("Content-Disposition"); cd != `attachment; filename="report final.zip"` {
		t.Fatalf("Content-Disposition %q", cd)
	}
	if w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Length") != strconv.Itoa(len(zipBytes)) {
		t.Fatalf("headers %v", w.Header())
	}
	for script, want := range map[string]string{statScript: `stat -c %s -- "$P"`, readScript: `exec cat -- "$P"`} {
		for _, w := range []string{"realpath -e", "'/root/workspace/outputs/report final.zip'", want} {
			if !strings.Contains(script, w) {
				t.Fatalf("script %q missing %q", script, w)
			}
		}
	}
	// A missing file is a 404 from the stat; nothing is streamed.
	if w, streams := botDownloadRequest(t, "missing.txt", func(string) *sandbox.ExecResult { return &sandbox.ExecResult{ExitCode: 4} },
		func(string) *fileStream { return &fileStream{r: strings.NewReader("")} }); w.Code != http.StatusNotFound || *streams != 0 {
		t.Fatalf("missing %d streams=%d", w.Code, *streams)
	}
	for _, bad := range []string{"../etc/passwd", ""} {
		if w, _ := botDownloadRequest(t, bad, func(string) *sandbox.ExecResult { return &sandbox.ExecResult{} },
			func(string) *fileStream { return &fileStream{r: strings.NewReader("")} }); w.Code != http.StatusBadRequest {
			t.Fatalf("path %q: %d", bad, w.Code)
		}
	}
}

// TestWorkspaceFileDownloadAbortsTruncatedStream: a read that ends short of
// the stat size (or fails) aborts the response instead of completing it.
func TestWorkspaceFileDownloadAbortsTruncatedStream(t *testing.T) {
	defer func() {
		if r := recover(); r != http.ErrAbortHandler {
			t.Fatalf("a truncated download must abort the connection, got %v", r)
		}
	}()
	botDownloadRequest(t, "outputs/big.bin", func(string) *sandbox.ExecResult { return &sandbox.ExecResult{Stdout: []byte("100")} },
		func(string) *fileStream { return &fileStream{r: strings.NewReader("only part"), code: 1} })
	t.Fatal("the handler returned normally")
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
	got := botFileLinks([]string{"outputs/flights.md", "outputs/Q3 [final].zip", "outputs/trip/Flights.md"})
	want := "Files:\n- [flights.md](workspace:outputs/flights.md)\n- [Q3 \\[final\\].zip](workspace:outputs/Q3%20%5Bfinal%5D.zip)\n- [Flights.md](workspace:outputs/trip/Flights.md)"
	if got != want {
		t.Fatalf("links\n%s\nwant\n%s", got, want)
	}
}
