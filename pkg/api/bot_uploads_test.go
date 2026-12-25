package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
	"github.com/SAP/astonish/pkg/store"
)

func TestBotUploadName(t *testing.T) {
	for in, want := range map[string]string{
		"report.pdf":           "report.pdf",
		"../../etc/passwd":     "passwd",
		`C:\Users\me\data.zip`: "data.zip",
		"  notes .txt ":        "notes .txt",
		"..":                   "",
		"":                     "",
		"a\x00b\nc.txt":        "abc.txt",
	} {
		if got := botUploadName(in); got != want {
			t.Errorf("botUploadName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := botUploadName(strings.Repeat("x", 300) + ".csv"); len(got) > 180 || !strings.HasSuffix(got, ".csv") {
		t.Errorf("long name %q", got)
	}
	if !botUploadIsZip("A.ZIP", "") || !botUploadIsZip("blob", "application/zip") || botUploadIsZip("a.txt", "text/plain") {
		t.Error("zip detection")
	}
}

func testZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// runUploadScript runs the in-container script on the host against a temp
// workspace and returns its output fields.
func runUploadScript(t *testing.T, ws, name string, data []byte, extract bool) []string {
	t.Helper()
	tmp := filepath.Join(t.TempDir(), "upload")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sh", "-c", botUploadScript(ws, tmp, name, extract)).CombinedOutput()
	if err != nil {
		t.Fatalf("script: %v: %s", err, out)
	}
	return strings.SplitN(strings.TrimRight(string(out), "\n"), "\t", 4)
}

func TestBotUploadScriptStoresAndExtracts(t *testing.T) {
	if _, err := exec.LookPath("unzip"); err != nil {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("no unzip or python3")
		}
	}
	ws := t.TempDir()
	f := runUploadScript(t, ws, "notes.txt", []byte("hello"), false)
	if f[0] != ws+"/uploads/notes.txt" || f[1] != "" {
		t.Fatalf("plain upload %q", f)
	}
	// Same name again: a unique name, the first file is kept.
	f = runUploadScript(t, ws, "notes.txt", []byte("second"), false)
	if f[0] != ws+"/uploads/notes (2).txt" {
		t.Fatalf("second upload %q", f)
	}
	if b, _ := os.ReadFile(ws + "/uploads/notes.txt"); string(b) != "hello" {
		t.Fatalf("first upload overwritten: %q", b)
	}
	data := testZip(t, map[string]string{"data/a.csv": "1,2", "readme.md": "# hi"})
	f = runUploadScript(t, ws, "project.zip", data, true)
	if f[0] != ws+"/uploads/project.zip" || f[1] != ws+"/uploads/project" || f[2] != "2" || f[3] != "" {
		t.Fatalf("zip upload %q", f)
	}
	if b, _ := os.ReadFile(ws + "/uploads/project/data/a.csv"); string(b) != "1,2" {
		t.Fatalf("extracted %q", b)
	}
	// A broken zip is kept, not extracted, and the error is reported.
	f = runUploadScript(t, ws, "broken.zip", []byte("not a zip"), true)
	if f[0] != ws+"/uploads/broken.zip" || f[1] != "" || f[3] == "" {
		t.Fatalf("broken zip %q", f)
	}
	if _, err := os.Stat(ws + "/uploads/broken"); !os.IsNotExist(err) {
		t.Fatal("failed extraction left a folder")
	}
	// Names are quoted: shell metacharacters are literal.
	f = runUploadScript(t, ws, "$(touch pwned) 'x'.txt", []byte("q"), false)
	if f[0] != ws+"/uploads/$(touch pwned) 'x'.txt" {
		t.Fatalf("quoted name %q", f)
	}
	if _, err := os.Stat("pwned"); err == nil {
		t.Fatal("name was executed")
	}
}

// botUploadEnv is a Bot with a running mock container.
func botUploadEnv(t *testing.T, stdout string) (*botFixture, *botTeam, *mock.MockBackend, *[]string) {
	t.Helper()
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Analyst", false, nil)
	backend := mock.New()
	backend.SeedSession(&sandbox.Session{SessionID: bt.bot.SessionID, State: sandbox.SessionStateRunning})
	var scripts []string
	backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		scripts = append(scripts, strings.Join(spec.Command, " "))
		return &sandbox.ExecResult{Stdout: []byte(stdout)}, nil
	}
	cm := GetChatManager()
	cm.mu.Lock()
	old := cm.components
	cm.components = &StudioChatComponents{ChatAgent: &agent.ChatAgent{}, SandboxPool: sandbox.NewBackendPool(backend, sandbox.ResourceLimits{})}
	cm.mu.Unlock()
	t.Cleanup(func() { cm.mu.Lock(); cm.components = old; cm.mu.Unlock() })
	return f, bt, backend, &scripts
}

func botUpload(f *botFixture, bt *botTeam, user, name string, body []byte) *httptest.ResponseRecorder {
	base := f.request(user)
	r := httptest.NewRequest(http.MethodPost, "/api/studio/bots/"+bt.bot.ID+"/files/upload?name="+name, bytes.NewReader(body)).WithContext(base.Context())
	r = mux.SetURLVars(r, map[string]string{"id": bt.bot.ID})
	w := httptest.NewRecorder()
	BotFileUploadHandler(w, r)
	return w
}

func TestBotFileUploadHandler(t *testing.T) {
	f, bt, backend, scripts := botUploadEnv(t, "/root/workspace/uploads/data.zip\t/root/workspace/uploads/data\t3\t\n")
	data := testZip(t, map[string]string{"a.txt": "a"})
	w := botUpload(f, bt, f.user, "data.zip", data)
	if w.Code != http.StatusOK {
		t.Fatalf("upload %d %s", w.Code, w.Body.String())
	}
	var res BotUploadResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.RelPath != "uploads/data.zip" || res.ExtractedRelPath != "uploads/data" || res.ExtractedFiles != 3 || res.Size != int64(len(data)) || res.ExtractError != "" {
		t.Fatalf("result %+v", res)
	}
	calls := backend.PushFileCalls()
	if len(calls) != 1 || calls[0].SessionID != bt.bot.SessionID || !strings.HasPrefix(calls[0].Path, "/tmp/astonish-upload-") || !bytes.Equal(calls[0].Content, data) {
		t.Fatalf("push %+v", calls)
	}
	if script := (*scripts)[len(*scripts)-1]; !strings.Contains(script, "X=1") || !strings.Contains(script, "'data.zip'") || !strings.Contains(script, "ulimit -f") {
		t.Fatalf("script %q", script)
	}
	// Another user cannot upload into this Bot.
	if w := botUpload(f, bt, f.other, "x.txt", []byte("x")); w.Code != http.StatusNotFound {
		t.Fatalf("other user %d", w.Code)
	}
	if w := botUpload(f, bt, f.user, "..", []byte("x")); w.Code != http.StatusBadRequest {
		t.Fatalf("bad name %d", w.Code)
	}
}

// A zip that would unpack beyond the limits is stored packed, with the reason.
func TestBotFileUploadRefusesZipBomb(t *testing.T) {
	f, bt, _, scripts := botUploadEnv(t, "/root/workspace/uploads/bomb.zip\t\t0\t\n")
	oldMax := botUnzipMaxBytes
	botUnzipMaxBytes = 1 << 20
	t.Cleanup(func() { botUnzipMaxBytes = oldMax })
	big := testZip(t, map[string]string{"zeros.bin": strings.Repeat("0", 2<<20)})
	w := botUpload(f, bt, f.user, "bomb.zip", big)
	if w.Code != http.StatusOK {
		t.Fatalf("upload %d %s", w.Code, w.Body.String())
	}
	var res BotUploadResult
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.ExtractedTo != "" || !strings.Contains(res.ExtractError, "not extracted") || !strings.Contains(res.ExtractError, "unpacks to more than") {
		t.Fatalf("result %+v", res)
	}
	if script := (*scripts)[len(*scripts)-1]; !strings.Contains(script, "X=0") {
		t.Fatalf("a refused zip was extracted: %q", script)
	}
}

func TestBotZipCheck(t *testing.T) {
	check := func(build func(*zip.Writer)) string {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		build(zw)
		_ = zw.Close()
		return botZipCheck(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	}
	if got := check(func(zw *zip.Writer) { w, _ := zw.Create("ok/a.txt"); _, _ = w.Write([]byte("a")) }); got != "" {
		t.Fatalf("plain zip refused: %q", got)
	}
	if got := check(func(zw *zip.Writer) {
		h := &zip.FileHeader{Name: "link"}
		h.SetMode(os.ModeSymlink | 0o777)
		w, _ := zw.CreateHeader(h)
		_, _ = w.Write([]byte("/etc/passwd"))
	}); !strings.Contains(got, "symbolic links") {
		t.Fatalf("symlink: %q", got)
	}
	for _, name := range []string{"../escape.txt", "a/../../escape", "/abs.txt"} {
		if got := check(func(zw *zip.Writer) { _, _ = zw.Create(name) }); !strings.Contains(got, "outside") {
			t.Fatalf("%s: %q", name, got)
		}
	}
	oldEntries := botUnzipMaxEntries
	botUnzipMaxEntries = 3
	t.Cleanup(func() { botUnzipMaxEntries = oldEntries })
	if got := check(func(zw *zip.Writer) {
		for i := 0; i < 4; i++ {
			_, _ = zw.Create(fmt.Sprintf("f%d", i))
		}
	}); !strings.Contains(got, "more than 3 entries") {
		t.Fatalf("entries: %q", got)
	}
	if got := botZipCheck(bytes.NewReader([]byte("nope")), 4); got != "not a valid zip file" {
		t.Fatalf("invalid: %q", got)
	}
}

// A failed push removes the temp file and the client gets no internal detail.
func TestBotFileUploadPushFailureCleansUp(t *testing.T) {
	f, bt, backend, scripts := botUploadEnv(t, "")
	backend.ErrForMethod = func(m string) error {
		if m == "PushFile" {
			return errors.New("exec: /var/lib/secret-path: broken pipe")
		}
		return nil
	}
	w := botUpload(f, bt, f.user, "notes.txt", []byte("hello"))
	if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "secret-path") || !strings.Contains(w.Body.String(), "Could not save notes.txt") {
		t.Fatalf("response %d %s", w.Code, w.Body.String())
	}
	if len(*scripts) == 0 || !strings.HasPrefix((*scripts)[len(*scripts)-1], "rm -f -- /tmp/astonish-upload-") {
		t.Fatalf("temp file not removed: %v", *scripts)
	}
}
