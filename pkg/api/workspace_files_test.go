package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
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
// Wait blocks until the bytes were read or the stream was closed, like a
// backend whose command ends only after its output is consumed.
type fileStream struct {
	r      *strings.Reader
	code   int
	closed chan struct{}
	once   sync.Once
}

func newFileStream(out string, code int) *fileStream {
	return &fileStream{r: strings.NewReader(out), code: code, closed: make(chan struct{})}
}

func (s *fileStream) Read(p []byte) (int, error)  { return s.r.Read(p) }
func (s *fileStream) Write(p []byte) (int, error) { return len(p), nil }
func (s *fileStream) Resize(int, int) error       { return nil }
func (s *fileStream) Wait() (int, error) {
	if s.r.Len() == 0 {
		return s.code, nil
	}
	<-s.closed
	return s.code, nil
}
func (s *fileStream) Close() error { s.once.Do(func() { close(s.closed) }); return nil }

// botDownloadRequest calls the Bot download with a scripted streamed read.
func botDownloadRequest(t *testing.T, path string, read func(script string) *fileStream) (*httptest.ResponseRecorder, *int) {
	t.Helper()
	f, bt, backend, _ := botUploadEnv(t, "")
	backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		t.Fatalf("a download must not buffer through Exec: %q", spec.Command)
		return nil, nil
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

// TestWorkspaceFileDownload: a download is one confined exec that opens
// the file once, announces its size and streams exactly that many bytes.
func TestWorkspaceFileDownload(t *testing.T) {
	zipBytes := "PK\x03\x04binary\x00data"
	var script string
	w, streams := botDownloadRequest(t, "outputs/report%20final.zip",
		func(s string) *fileStream {
			script = s
			return newFileStream(strconv.Itoa(len(zipBytes))+"\n"+zipBytes, 0)
		})
	if w.Code != http.StatusOK || w.Body.String() != zipBytes || *streams != 1 {
		t.Fatalf("download %d %q streams=%d", w.Code, w.Body.String(), *streams)
	}
	if cd := w.Header().Get("Content-Disposition"); cd != `attachment; filename="report final.zip"` {
		t.Fatalf("Content-Disposition %q", cd)
	}
	if w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Length") != strconv.Itoa(len(zipBytes)) {
		t.Fatalf("headers %v", w.Header())
	}
	for _, want := range []string{"realpath -e", "'/root/workspace/outputs/report final.zip'", `exec 3< "$P"`, "/dev/fd/3", `exec head -c "$S" <&3`} {
		if !strings.Contains(script, want) {
			t.Fatalf("script %q missing %q", script, want)
		}
	}
	// A missing file (or one outside the workspace) is a 404.
	for _, code := range []int{3, 4} {
		if w, _ := botDownloadRequest(t, "missing.txt", func(string) *fileStream { return newFileStream("", code) }); w.Code != http.StatusNotFound {
			t.Fatalf("exit %d: %d", code, w.Code)
		}
	}
	for _, bad := range []string{"../etc/passwd", ""} {
		if w, _ := botDownloadRequest(t, bad, func(string) *fileStream { return newFileStream("", 0) }); w.Code != http.StatusBadRequest {
			t.Fatalf("path %q: %d", bad, w.Code)
		}
	}
}

// TestWorkspaceFileDownloadAbortsTruncatedStream: a read that ends short
// of the announced size closes the exec (so Wait cannot block) and aborts
// the response instead of completing it.
func TestWorkspaceFileDownloadAbortsTruncatedStream(t *testing.T) {
	var fs *fileStream
	defer func() {
		if r := recover(); r != http.ErrAbortHandler {
			t.Fatalf("a truncated download must abort the connection, got %v", r)
		}
		select {
		case <-fs.closed:
		default:
			t.Fatal("the exec must be closed when the copy fails")
		}
	}()
	botDownloadRequest(t, "outputs/big.bin", func(string) *fileStream { fs = newFileStream("100\nonly part", 1); return fs })
	t.Fatal("the handler returned normally")
}

// failingWriter is a ResponseWriter whose body writes fail (client gone).
type failingWriter struct{ *httptest.ResponseRecorder }

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// TestWorkspaceFileDownloadClientGone: when writing the response fails,
// the exec is closed before anything waits on it, so a backend with
// backpressure never keeps the producer blocked.
func TestWorkspaceFileDownloadClientGone(t *testing.T) {
	fs := newFileStream("5\nhello", 0)
	backend := mock.New()
	backend.SeedSession(&sandbox.Session{SessionID: "s", State: sandbox.SessionStateRunning})
	backend.ExecStreamingFn = func(string, sandbox.ExecStreamSpec) (sandbox.ExecStream, error) { return fs, nil }
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		codeStreamWorkspaceFile(context.Background(), failingWriter{httptest.NewRecorder()}, backend, "s", "/root/workspace", "/root/workspace/a", "a")
	}()
	select {
	case r := <-done:
		if r != http.ErrAbortHandler {
			t.Fatalf("recover = %v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("download blocked after the client went away")
	}
	select {
	case <-fs.closed:
	default:
		t.Fatal("exec not closed")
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
	got := botFileLinks([]string{"outputs/flights.md", "outputs/Q3 [final].zip", "outputs/trip/Flights.md"})
	want := "Files:\n- [flights.md](workspace:outputs/flights.md)\n- [Q3 \\[final\\].zip](workspace:outputs/Q3%20%5Bfinal%5D.zip)\n- [Flights.md](workspace:outputs/trip/Flights.md)"
	if got != want {
		t.Fatalf("links\n%s\nwant\n%s", got, want)
	}
}
