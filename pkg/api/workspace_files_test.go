package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	if script != "outputs/report final.zip" {
		t.Fatalf("download command path argument = %q", script)
	}
	// Managed exec launches only an absolute executable (run supervisor).
	if cmd := sandbox.ManagedOverlayCommand(codeDownloadCommand("/root/workspace", "a")); !filepath.IsAbs(cmd[0]) {
		t.Fatalf("managed download argv[0] %q is not absolute", cmd[0])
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

// lateExitStream writes nothing, then reports its exit status only after a
// delay; Close before that discards the status (as an OpenShell stream whose
// exit event is still in flight when it is cancelled).
type lateExitStream struct {
	code   int
	delay  time.Duration
	closed chan struct{}
	once   sync.Once
}

func (s *lateExitStream) Read([]byte) (int, error)    { return 0, io.EOF }
func (s *lateExitStream) Write(p []byte) (int, error) { return len(p), nil }
func (s *lateExitStream) Resize(int, int) error       { return nil }
func (s *lateExitStream) Close() error                { s.once.Do(func() { close(s.closed) }); return nil }
func (s *lateExitStream) Wait() (int, error) {
	select {
	case <-time.After(s.delay):
		return s.code, nil
	case <-s.closed:
		return -1, errors.New("stream closed before the exit status arrived")
	}
}

// TestWorkspaceFileDownloadMissingWaitsForExit: a missing file produces no
// output and a clean EOF; its exit status (still in flight) is collected
// before the stream is cancelled, so the answer is 404, not 502. Bytes that
// are not a size line are a 502.
func TestWorkspaceFileDownloadMissingWaitsForExit(t *testing.T) {
	backend := mock.New()
	backend.SeedSession(&sandbox.Session{SessionID: "s", State: sandbox.SessionStateRunning})
	backend.ExecStreamingFn = func(string, sandbox.ExecStreamSpec) (sandbox.ExecStream, error) {
		return &lateExitStream{code: 4, delay: 50 * time.Millisecond, closed: make(chan struct{})}, nil
	}
	w := httptest.NewRecorder()
	codeStreamWorkspaceFile(context.Background(), w, backend, "s", "/root/workspace", "gone")
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing file: %d %s, want 404", w.Code, w.Body.String())
	}
	backend.ExecStreamingFn = func(string, sandbox.ExecStreamSpec) (sandbox.ExecStream, error) {
		return newFileStream("not-a-size", 0), nil
	}
	w = httptest.NewRecorder()
	codeStreamWorkspaceFile(context.Background(), w, backend, "s", "/root/workspace", "x")
	if w.Code != http.StatusBadGateway {
		t.Fatalf("malformed framing: %d, want 502", w.Code)
	}
}

// requireOpenat2 skips unless python3 can call openat2 here (Linux >= 5.6,
// as in the Bot's container); the download program has no weaker opener.
func requireOpenat2(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	cmd := codeDownloadCommand(t.TempDir(), "missing")
	err := exec.Command(cmd[0], cmd[1:]...).Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 4 {
		t.Skip("openat2 is not available here (needs Linux >= 5.6)")
	}
}

// TestCodeDownloadRefusesWithoutKernelConfinement: where the confined open
// is not available, the program refuses (exit 7) and sends no bytes; it
// never resolves the path some weaker way.
func TestCodeDownloadRefusesWithoutKernelConfinement(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Force the openat2 call to fail with ENOSYS (as a pre-5.6 kernel or a
	// seccomp policy would), whatever the host.
	prog := strings.Replace(codeDownloadPy, "fd = libc.syscall(ctypes.c_long(437)", "raise OSError(errno.ENOSYS, 'no openat2'); fd = libc.syscall(ctypes.c_long(437)", 1)
	if prog == codeDownloadPy {
		t.Fatal("test hook did not apply")
	}
	if !strings.HasPrefix(runtime.GOOS, "linux") {
		prog = strings.Replace(prog, `if not sys.platform.startswith("linux"):
    sys.exit(7)`, "", 1)
	}
	out, err := exec.Command("python3", "-c", prog, ws, "a.txt").Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 || len(out) != 0 {
		t.Fatalf("without openat2: %q %v, want exit 7 and no output", out, err)
	}
}

// TestCodeDownloadConfinedOpen runs the real download program: a regular
// file streams with its size line; a symlink anywhere on the path (file or
// folder, even one pointing back inside), "..", a FIFO and a missing file
// are refused during the open itself, and a FIFO never blocks it.
func TestCodeDownloadConfinedOpen(t *testing.T) {
	requireOpenat2(t)
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	for _, d := range []string{"ws/sub", "outside"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, body string) {
		if err := os.WriteFile(filepath.Join(root, p), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ws/sub/a.txt", "hello")
	write("outside/secret", "secret")
	for link, to := range map[string]string{"ws/escape": "../outside", "ws/file-link": "../outside/secret", "ws/inner-link": "sub"} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := exec.Command("mkfifo", filepath.Join(ws, "fifo")).Run(); err != nil {
		t.Fatal(err)
	}
	run := func(rel string) (string, int) {
		cmd := codeDownloadCommand(ws, rel)
		c := exec.Command(cmd[0], cmd[1:]...)
		done := make(chan struct{})
		var out []byte
		var err error
		go func() { out, err = c.Output(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = c.Process.Kill()
			t.Fatalf("download of %q blocked", rel)
		}
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		return string(out), code
	}
	if out, code := run("sub/a.txt"); code != 0 || out != "5\nhello" {
		t.Fatalf("download = %q exit %d", out, code)
	}
	if out, code := run("sub/./a.txt"); code != 0 || out != "5\nhello" {
		t.Fatalf("download = %q exit %d", out, code)
	}
	for rel, want := range map[string]int{
		"escape/secret": 3, "file-link": 3, "inner-link/a.txt": 3, "../outside/secret": 3, "sub/../../outside/secret": 3,
		"fifo": 4, "missing.txt": 4, "sub": 4,
	} {
		if out, code := run(rel); code != want || strings.Contains(out, "secret") || out != "" {
			t.Errorf("%s: %q exit %d, want exit %d and no output", rel, out, code, want)
		}
	}
}

// TestCodeDownloadConfinedAgainstRelocation: a directory on the path that
// is replaced by a symlink pointing outside, concurrently with downloads,
// never yields a byte of the outside file (openat2 RESOLVE_BENEATH on
// Linux; the per-component O_NOFOLLOW walk elsewhere).
func TestCodeDownloadConfinedAgainstRelocation(t *testing.T) {
	requireOpenat2(t)
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{filepath.Join(ws, "d"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "d", "f"), []byte("inside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "f"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	swapped := make(chan struct{})
	go func() {
		defer close(swapped)
		// Swap ws/d between the real folder and a symlink to outside.
		real := filepath.Join(ws, "d.real")
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Rename(filepath.Join(ws, "d"), real)
			_ = os.Symlink(outside, filepath.Join(ws, "d"))
			_ = os.Remove(filepath.Join(ws, "d"))
			_ = os.Rename(real, filepath.Join(ws, "d"))
		}
	}()
	// Stop the swapper and wait for it before TempDir cleanup runs, or it can
	// recreate ws/d while RemoveAll is emptying ws.
	defer func() { close(stop); <-swapped }()
	cmd := codeDownloadCommand(ws, "d/f")
	for i := 0; i < 60; i++ {
		out, _ := exec.Command(cmd[0], cmd[1:]...).Output()
		if strings.Contains(string(out), "SECRET") {
			t.Fatalf("a download read the outside file: %q", out)
		}
	}
}

// blockingCloseStream is a download stream whose Close blocks.
type blockingCloseStream struct{ *fileStream }

func (s blockingCloseStream) Close() error { select {} }

// TestWorkspaceFileDownloadBoundsClose: a backend whose Close blocks on
// cleanup cannot hold the download handler.
func TestWorkspaceFileDownloadBoundsClose(t *testing.T) {
	old := codeDownloadExitWait
	codeDownloadExitWait = 50 * time.Millisecond
	t.Cleanup(func() { codeDownloadExitWait = old })
	backend := mock.New()
	backend.SeedSession(&sandbox.Session{SessionID: "s", State: sandbox.SessionStateRunning})
	backend.ExecStreamingFn = func(string, sandbox.ExecStreamSpec) (sandbox.ExecStream, error) {
		return blockingCloseStream{newFileStream("2\nok", 0)}, nil
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		codeStreamWorkspaceFile(context.Background(), w, backend, "s", "/root/workspace", "a")
		done <- w
	}()
	select {
	case w := <-done:
		if w.Code != http.StatusOK || w.Body.String() != "ok" {
			t.Fatalf("download %d %q", w.Code, w.Body.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a blocking Close held the handler")
	}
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
		codeStreamWorkspaceFile(context.Background(), failingWriter{httptest.NewRecorder()}, backend, "s", "/root/workspace", "a")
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

// The preview reads one byte past the cap: a file of exactly the cap is
// whole, a longer one is cut and marked, and a character crossing the cap
// is not mistaken for binary content.
func TestWorkspaceFilePreviewTruncation(t *testing.T) {
	exact := strings.Repeat("a", codeFilePreviewMax)
	longer := exact + "b"
	// "é" (2 bytes) starting at the last byte inside the cap.
	crossing := strings.Repeat("a", codeFilePreviewMax-1) + "é" + "tail"
	for _, tc := range []struct {
		name      string
		file      string
		wantLen   int
		truncated bool
	}{
		{"exactly the cap", exact, codeFilePreviewMax, false},
		{"one byte over", longer, codeFilePreviewMax, true},
		{"utf-8 across the cap", crossing, codeFilePreviewMax, true},
	} {
		w := botFilesRequest(t, "content", "outputs/big.txt", func(script string) *sandbox.ExecResult {
			if !strings.Contains(script, "head -c "+strconv.Itoa(codeFilePreviewMax+1)) {
				t.Fatalf("%s: script does not read one byte past the cap: %s", tc.name, script)
			}
			out := tc.file
			if len(out) > codeFilePreviewMax+1 {
				out = out[:codeFilePreviewMax+1]
			}
			return &sandbox.ExecResult{Stdout: []byte(out)}
		})
		if w.Code != http.StatusOK || w.Body.Len() != tc.wantLen {
			t.Fatalf("%s: %d len %d", tc.name, w.Code, w.Body.Len())
		}
		if got := w.Header().Get(codeFileTruncatedHeader) == "1"; got != tc.truncated {
			t.Fatalf("%s: truncated header %v, want %v", tc.name, got, tc.truncated)
		}
	}
}
