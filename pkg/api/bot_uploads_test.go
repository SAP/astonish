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
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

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
	tmp := filepath.Join(t.TempDir(), "astonish-upload-"+uuid.NewString())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sh", "-c", botUploadScript(ws, tmp, name, extract)).CombinedOutput()
	if err != nil {
		t.Fatalf("script: %v: %s", err, out)
	}
	f := strings.SplitN(strings.TrimRight(string(out), "\n"), "\t", 6)
	for len(f) < 6 {
		f = append(f, "")
	}
	return f
}

func TestBotUploadScriptStoresAndExtracts(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	requireGNUMv(t)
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
	// The in-container extractor enforces the limits itself, on the bytes
	// it actually writes (declared sizes are not trusted there).
	oldMax, oldEntries := botUnzipMaxBytes, botUnzipMaxEntries
	t.Cleanup(func() { botUnzipMaxBytes, botUnzipMaxEntries = oldMax, oldEntries })
	botUnzipMaxBytes = 1 << 20
	f = runUploadScript(t, ws, "big.zip", testZip(t, map[string]string{"a.bin": strings.Repeat("0", 700<<10), "b.bin": strings.Repeat("0", 700<<10)}), true)
	if f[1] != "" || !strings.Contains(f[3], "unpacks to more than 1 MB") {
		t.Fatalf("total limit %q", f)
	}
	if _, err := os.Stat(ws + "/uploads/big"); !os.IsNotExist(err) {
		t.Fatal("a refused extraction left files")
	}
	botUnzipMaxBytes, botUnzipMaxEntries = oldMax, 2
	f = runUploadScript(t, ws, "many.zip", testZip(t, map[string]string{"1": "", "2": "", "3": ""}), true)
	if f[1] != "" || !strings.Contains(f[3], "more than 2 entries") {
		t.Fatalf("entry limit %q", f)
	}
	botUnzipMaxEntries = oldEntries
	var link bytes.Buffer
	zw := zip.NewWriter(&link)
	h := &zip.FileHeader{Name: "l"}
	h.SetMode(os.ModeSymlink | 0o777)
	lw, _ := zw.CreateHeader(h)
	_, _ = lw.Write([]byte("/etc"))
	_ = zw.Close()
	if f = runUploadScript(t, ws, "link.zip", link.Bytes(), true); f[1] != "" || !strings.Contains(f[3], "symbolic links") {
		t.Fatalf("symlink %q", f)
	}
	for i, bad := range []string{"../x", "C:/x"} {
		if f = runUploadScript(t, ws, fmt.Sprintf("bad%d.zip", i), testZip(t, map[string]string{bad: "x"}), true); f[1] != "" || !strings.Contains(f[3], "outside its folder") {
			t.Fatalf("%s: %q", bad, f)
		}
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
	if script := (*scripts)[len(*scripts)-1]; !strings.Contains(script, "X=1") || !strings.Contains(script, "'data.zip'") || !strings.Contains(script, "PYX=") {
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
	for _, name := range []string{"../escape.txt", "a/../../escape", "/abs.txt", "C:/win.txt", `c:\\win.txt`} {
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

// Uploads beyond botUploadSlots wait (and give up with the request).
func TestBotUploadSlotsBounded(t *testing.T) {
	f, bt, backend, _ := botUploadEnv(t, "/root/workspace/uploads/a.txt\t\t0\t\n")
	for i := 0; i < cap(botUploadSlots); i++ {
		botUploadSlots <- struct{}{}
	}
	defer func() {
		for i := 0; i < cap(botUploadSlots); i++ {
			<-botUploadSlots
		}
	}()
	old := botUploadTimeout
	botUploadTimeout = 50 * time.Millisecond
	t.Cleanup(func() { botUploadTimeout = old })
	if w := botUpload(f, bt, f.user, "a.txt", []byte("a")); w.Code != http.StatusBadGateway {
		t.Fatalf("upload past the slot limit: %d %s", w.Code, w.Body.String())
	}
	if n := len(backend.PushFileCalls()); n != 0 {
		t.Fatalf("an upload without a slot reached the container (%d pushes)", n)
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
	// Cleanup removes the temp file and this upload's staging folder and
	// claims (botUploadCleanupScript).
	if len(*scripts) == 0 {
		t.Fatal("no cleanup ran")
	}
	last := (*scripts)[len(*scripts)-1]
	for _, want := range []string{"rm -f -- '/tmp/astonish-upload-", "/.upload-", ".claim-"} {
		if !strings.Contains(last, want) {
			t.Fatalf("cleanup %q missing %q", last, want)
		}
	}
}

// TestBotUploadScriptInstallsSkills covers a zip that carries a skill: the
// folder holding SKILL.md becomes skills/<frontmatter name>/ in the workspace.
// requireGNUMv skips on hosts whose mv has no -T (macOS BSD mv); the Bot's
// Linux container has GNU coreutils.
func requireGNUMv(t *testing.T) {
	t.Helper()
	if err := exec.Command("sh", "-c", "d=$(mktemp -d) && mkdir \"$d/a\" \"$d/b\" && mv -T -- \"$d/a\" \"$d/b\" && touch \"$d/f\" && ln -T -- \"$d/f\" \"$d/g\"; r=$?; rm -rf \"$d\"; exit $r").Run(); err != nil {
		t.Skip("mv -T / ln -T (GNU coreutils, as in the Bot's container) are not available")
	}
}

func TestBotUploadScriptInstallsSkills(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	requireGNUMv(t)
	ws := t.TempDir()
	data := testZip(t, map[string]string{
		"cinematic-explainer/SKILL.md":               "---\nname: cinematic-explainer\ndescription: Rafael's workflow\n---\n# Body\n",
		"cinematic-explainer/references/workflow.md": "workflow",
		"cinematic-explainer/scripts/validate.py":    "print(1)",
		"notes/readme.md":                            "not a skill",
	})
	f := runUploadScript(t, ws, "cinematic-explainer.zip", data, true)
	if f[3] != "" || f[4] != "skills/cinematic-explainer" {
		t.Fatalf("skills field %q", f)
	}
	for _, rel := range []string{"SKILL.md", "references/workflow.md", "scripts/validate.py"} {
		if _, err := os.Stat(filepath.Join(ws, "skills/cinematic-explainer", rel)); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
	// A re-upload never replaces the Bot's skill (it may hold the Bot's own
	// improvements): the installed copy is untouched and the new one is
	// reported as pending, left in the extracted folder.
	data = testZip(t, map[string]string{"cinematic-explainer/SKILL.md": "---\nname: cinematic-explainer\ndescription: v2\n---\n"})
	f = runUploadScript(t, ws, "cinematic-explainer.zip", data, true)
	if _, err := os.Stat(filepath.Join(ws, "skills/cinematic-explainer/references/workflow.md")); err != nil {
		t.Fatalf("an upload replaced the existing skill: %v", err)
	}
	if body, _ := os.ReadFile(filepath.Join(ws, "skills/cinematic-explainer/SKILL.md")); !strings.Contains(string(body), "Rafael's workflow") {
		t.Fatalf("existing SKILL.md changed: %q", body)
	}
	if f[4] != "" || !strings.HasPrefix(f[5], "cinematic-explainer=") || !strings.Contains(f[5], "uploads/cinematic-explainer (2)") {
		t.Fatalf("re-upload must report the skill as pending, not installed: %q", f)
	}
	if entries, _ := os.ReadDir(filepath.Join(ws, "skills")); len(entries) != 1 {
		t.Fatalf("staging left files in skills/: %v", entries)
	}
	// No SKILL.md: nothing is installed.
	f = runUploadScript(t, ws, "data.zip", testZip(t, map[string]string{"a.csv": "1"}), true)
	if f[4] != "" {
		t.Fatalf("plain zip installed skills: %q", f)
	}
}

// TestBotUploadConcurrentSkillInstallOneWins: uploads that install the same
// new skill at once claim the exact destination atomically: one installs,
// the others are reported pending, and no copy lands inside another.
func TestBotUploadConcurrentSkillInstallOneWins(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	requireGNUMv(t)
	ws := t.TempDir()
	data := testZip(t, map[string]string{"race/SKILL.md": "---\nname: race\n---\n", "race/ref.md": "r"})
	const n = 6
	results := make(chan []string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- runUploadScript(t, ws, "race.zip", data, true) }()
	}
	wg.Wait()
	close(results)
	installed, pending := 0, 0
	for f := range results {
		if f[4] == "skills/race" {
			installed++
		}
		if strings.HasPrefix(f[5], "race=") {
			pending++
		}
	}
	if installed != 1 || pending != n-1 {
		t.Fatalf("installed=%d pending=%d, want 1 and %d", installed, pending, n-1)
	}
	entries, _ := os.ReadDir(filepath.Join(ws, "skills/race"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "SKILL.md,ref.md" {
		t.Fatalf("skills/race holds %v (a copy nested inside the installed skill?)", names)
	}
	if entries, _ := os.ReadDir(filepath.Join(ws, "skills")); len(entries) != 1 {
		t.Fatalf("staging left files in skills/: %v", entries)
	}
}

// TestBotUploadScriptNeverOpensWhatIsInTheWay: a FIFO (or a symlink) at the
// upload's name is skipped without being opened (no hang, nothing written
// through it), and when no extraction folder can be claimed the saved
// archive is still returned with extractError.
func TestBotUploadScriptNeverOpensWhatIsInTheWay(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	requireGNUMv(t)
	ws := t.TempDir()
	up := filepath.Join(ws, "uploads")
	if err := os.MkdirAll(up, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("mkfifo", filepath.Join(up, "notes.txt")).Run(); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "target")
	if err := os.Symlink(outside, filepath.Join(up, "notes (2).txt")); err != nil {
		t.Fatal(err)
	}
	done := make(chan []string, 1)
	go func() { done <- runUploadScript(t, ws, "notes.txt", []byte("hello"), false) }()
	var f []string
	select {
	case f = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the upload blocked on a FIFO at its name")
	}
	if f[0] != filepath.Join(up, "notes (3).txt") {
		t.Fatalf("upload saved as %q, want notes (3).txt", f[0])
	}
	if got, _ := os.ReadFile(f[0]); string(got) != "hello" {
		t.Fatalf("saved %q", got)
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("the upload wrote through a symlink")
	}
	// No folder left to extract into: the zip is kept and reported.
	for i := 1; i <= 1001; i++ {
		name := "pack"
		if i > 1 {
			name = fmt.Sprintf("pack (%d)", i)
		}
		if err := os.WriteFile(filepath.Join(up, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f = runUploadScript(t, ws, "pack.zip", testZip(t, map[string]string{"a.txt": "1"}), true)
	if f[0] == "" || f[1] != "" || !strings.Contains(f[3], "no free folder") {
		t.Fatalf("archive must be saved with extractError: %q", f)
	}
	if _, err := os.Stat(f[0]); err != nil {
		t.Fatalf("archive not saved: %v", err)
	}
}

// TestBotUploadNeverPublishesIntoADirectory: a folder that appears at the
// destination name is never published into (the link is exact-destination):
// the upload takes the next free name.
func TestBotUploadNeverPublishesIntoADirectory(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	requireGNUMv(t)
	ws := t.TempDir()
	up := filepath.Join(ws, "uploads")
	// Folders at the name the upload would take (as an extraction or
	// another writer may create concurrently).
	for _, d := range []string{"notes.txt", "notes (2).txt"} {
		if err := os.MkdirAll(filepath.Join(up, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f := runUploadScript(t, ws, "notes.txt", []byte("hello"), false)
	if f[0] != filepath.Join(up, "notes (3).txt") {
		t.Fatalf("published as %q", f[0])
	}
	for _, d := range []string{"notes.txt", "notes (2).txt"} {
		if entries, _ := os.ReadDir(filepath.Join(up, d)); len(entries) != 0 {
			t.Fatalf("published inside the folder %s: %v", d, entries)
		}
	}
	if st, err := os.Stat(f[0]); err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("published file mode %v %v", st, err)
	}
}

// TestBotUploadCleanupRemovesStagingAndClaims: request cleanup after an
// interrupted upload removes the temp file, this upload's staging folder
// and its claims, and nothing else.
func TestBotUploadCleanupRemovesStagingAndClaims(t *testing.T) {
	ws := t.TempDir()
	up := filepath.Join(ws, "uploads")
	tmp := filepath.Join(t.TempDir(), "astonish-upload-abc123")
	for _, d := range []string{".upload-abc123", "notes.txt.claim-abc123", ".env.claim-abc123", "other.txt.claim-zzz", "keep"} {
		if err := os.MkdirAll(filepath.Join(up, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(up, ".upload-abc123", "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/sh", "-c", botUploadCleanupScript(ws, tmp)).CombinedOutput(); err != nil {
		t.Fatalf("cleanup: %v %s", err, out)
	}
	var left []string
	entries, _ := os.ReadDir(up)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if strings.Join(left, ",") != "keep,other.txt.claim-zzz" {
		t.Fatalf("left %v", left)
	}
	if _, err := os.Stat(tmp); err == nil {
		t.Fatal("temp file left")
	}
}

// TestBotUploadCleanupHasADeadline: a cleanup exec that stalls is cut off,
// so it never holds the upload slot.
func TestBotUploadCleanupHasADeadline(t *testing.T) {
	old := botUploadCleanupTimeout
	botUploadCleanupTimeout = 50 * time.Millisecond
	t.Cleanup(func() { botUploadCleanupTimeout = old })
	f, bt, backend, _ := botUploadEnv(t, "")
	backend.ErrForMethod = func(m string) error {
		if m == "PushFile" {
			return errors.New("broken pipe")
		}
		return nil
	}
	backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		select {} // the cleanup exec never answers (and ignores its context)
	}
	done := make(chan struct{})
	go func() { botUpload(f, bt, f.user, "notes.txt", []byte("hello")); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a stalled cleanup held the upload request")
	}
}
