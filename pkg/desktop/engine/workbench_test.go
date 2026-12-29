package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWorkbenchConfine(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "b", "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "a"), filepath.Join(root, "inner")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"..", "../x", "a/../../x", "a/./b", "a//b", "\x00"} {
		if _, err := confine(root, bad); !errors.Is(err, errInvalidPath) {
			t.Errorf("confine(%q) err = %v, want invalid path", bad, err)
		}
	}
	// Absolute paths are treated as relative and cannot escape the root.
	if p, err := confine(root, "/etc/passwd"); err == nil && !strings.HasPrefix(p, mustReal(t, root)) {
		t.Errorf("absolute path escaped: %q", p)
	}
	for _, esc := range []string{"escape", "escape/new.txt"} {
		if _, err := confine(root, esc); !errors.Is(err, errOutsideRoot) {
			t.Errorf("confine(%q) err = %v, want outside root", esc, err)
		}
	}
	p, err := confine(root, "a/b/f.txt")
	if err != nil || p != filepath.Join(mustReal(t, root), "a", "b", "f.txt") {
		t.Fatalf("nested = %q %v", p, err)
	}
	if p, err := confine(root, "inner/b/f.txt"); err != nil || !strings.HasSuffix(p, filepath.Join("a", "b", "f.txt")) {
		t.Fatalf("inner link = %q %v", p, err)
	}
	if p, err := confine(root, "a/new/deeper.txt"); err != nil || !strings.HasPrefix(p, mustReal(t, root)) {
		t.Fatalf("not-yet-existing = %q %v", p, err)
	}
	if p, err := confine(root, ""); err != nil || p != mustReal(t, root) {
		t.Fatalf("root = %q %v", p, err)
	}
}

func mustReal(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// workbenchEngine starts an engine with one stored session "s1" whose root is
// a fresh folder.
func workbenchEngine(t *testing.T, op opener) (*sessionEngine, string) {
	t.Helper()
	dir := t.TempDir()
	store := &fakeStore{list: []SessionSummary{{ID: "s1", Title: "One", MessageCount: 1}}}
	e := startSessionEngine(t, sessionEngineOpts{store: store, repoDir: dir, opener: op})
	return e, dir
}

func (e *sessionEngine) sessionURL(sid, suffix string) string {
	return e.sessionsPath() + "/" + sid + "/" + suffix
}

func TestWorkbenchFilesListAndContent(t *testing.T) {
	e, dir := workbenchEngine(t, nil)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, "src"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, "Zeta"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "b.txt"), []byte("bee"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "A.md"), []byte("# A"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "src", "main.go"), []byte("package main"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{0x7f, 'E', 'L', 'F', 0, 1}, 0o644))
	must(os.WriteFile(filepath.Join(dir, "big.txt"), bytes.Repeat([]byte("abcdefghij"), 60<<10/10*10), 0o644))

	var listing struct {
		Path    string      `json:"path"`
		Entries []fileEntry `json:"entries"`
	}
	resp := e.do(t, http.MethodGet, e.sessionURL("s1", "files"), nil, auth())
	must(json.NewDecoder(resp.Body).Decode(&listing))
	var names []string
	for _, en := range listing.Entries {
		names = append(names, en.Name)
	}
	if got := strings.Join(names, ","); got != "src,Zeta,A.md,b.txt,big.txt,bin.dat" {
		t.Fatalf("listing = %s (dirs first, case-insensitive, .git hidden)", got)
	}
	resp = e.do(t, http.MethodGet, e.sessionURL("s1", "files")+"?path=src", nil, auth())
	must(json.NewDecoder(resp.Body).Decode(&listing))
	if listing.Path != "src" || len(listing.Entries) != 1 || listing.Entries[0].Path != "src/main.go" {
		t.Fatalf("src listing = %+v", listing)
	}

	resp = e.do(t, http.MethodGet, e.sessionURL("s1", "files/content")+"?path=src/main.go", nil, auth())
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "package main" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("content = %d %q", resp.StatusCode, body)
	}
	if resp := e.do(t, http.MethodGet, e.sessionURL("s1", "files/content")+"?path=bin.dat", nil, auth()); resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("binary = %d, want 415", resp.StatusCode)
	}
	resp = e.do(t, http.MethodGet, e.sessionURL("s1", "files/content")+"?path=big.txt", nil, auth())
	body, _ = io.ReadAll(resp.Body)
	if len(body) != maxFilePreview || resp.Header.Get("X-Astonish-Truncated") != "1" {
		t.Fatalf("big file = %d bytes, truncated header %q", len(body), resp.Header.Get("X-Astonish-Truncated"))
	}
	if resp := e.do(t, http.MethodGet, e.sessionURL("s1", "files")+"?path=../", nil, auth()); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("../ = %d", resp.StatusCode)
	}
	outside := t.TempDir()
	must(os.Symlink(outside, filepath.Join(dir, "out")))
	if resp := e.do(t, http.MethodGet, e.sessionURL("s1", "files")+"?path=out", nil, auth()); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("symlink escape = %d, want 403", resp.StatusCode)
	}
	if resp := e.do(t, http.MethodGet, e.sessionURL("nope", "files"), nil, auth()); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown session = %d", resp.StatusCode)
	}
	if resp := e.do(t, http.MethodGet, e.sessionURL("s1", "files"), nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token = %d", resp.StatusCode)
	}
}

func TestWorkbenchFilesOfLiveChild(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "live.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}, repoDir: dir})
	id := e.create(t)
	resp := e.do(t, http.MethodGet, e.sessionURL(id, "files/content")+"?path=live.txt", nil, auth())
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "hi" {
		t.Fatalf("live child content = %d %q", resp.StatusCode, body)
	}
}

type recordedOpen struct {
	mu   sync.Mutex
	name string
	args []string
}

func (r *recordedOpen) open(name string, args []string, _ []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.name, r.args = name, args
	return nil
}

func (r *recordedOpen) get() (string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.name, append([]string(nil), r.args...)
}

func TestWorkbenchOpen(t *testing.T) {
	rec := &recordedOpen{}
	e, dir := workbenchEngine(t, rec.open)
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	post := func(body string) (int, string) {
		resp := e.do(t, http.MethodPost, e.sessionURL("s1", "open"), strings.NewReader(body), auth("Content-Type", "application/json"))
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, body := post(`{"target":"finder","path":"f.txt"}`)
	if code != http.StatusOK {
		t.Fatalf("finder = %d %s", code, body)
	}
	name, args := rec.get()
	want := filepath.Join(mustReal(t, dir), "f.txt")
	if isDarwin() {
		if name != "open" || len(args) != 2 || args[0] != "-R" || args[1] != want {
			t.Fatalf("finder ran %s %v", name, args)
		}
	} else if name != "xdg-open" {
		t.Fatalf("finder ran %s %v", name, args)
	}
	if code, body := post(`{"target":"finder","path":"../x"}`); code != http.StatusBadRequest && code != http.StatusForbidden {
		t.Fatalf("../x = %d %s", code, body)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	if code, body := post(`{"target":"editor","path":"out"}`); code != http.StatusForbidden {
		t.Fatalf("outside = %d %s", code, body)
	}
	if code, body := post(`{"target":"browser","url":"http://example.com"}`); code != http.StatusBadRequest {
		t.Fatalf("remote url = %d %s", code, body)
	}
	if code, body := post(`{"target":"browser","url":"file:///etc/passwd"}`); code != http.StatusBadRequest {
		t.Fatalf("file url = %d %s", code, body)
	}
	if code, body := post(`{"target":"browser","url":"http://localhost:3000/app"}`); code != http.StatusOK {
		t.Fatalf("localhost url = %d %s", code, body)
	}
	if _, args := rec.get(); len(args) == 0 || args[len(args)-1] != "http://localhost:3000/app" {
		t.Fatalf("browser args = %v", args)
	}
	if code, _ := post(`{"target":"rm"}`); code != http.StatusBadRequest {
		t.Fatalf("unknown target = %d", code)
	}
	if code, body := post(`{"target":"editor"}`); code != http.StatusOK || !strings.Contains(body, `"opened"`) {
		t.Fatalf("editor root = %d %s", code, body)
	}
}

func TestWorkbenchEditorResolution(t *testing.T) {
	bin := t.TempDir()
	mk := func(name string) string {
		p := filepath.Join(bin, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	code := mk("code")
	env := []string{"PATH=" + bin}
	name, args, err := openCommand(OpenEditor, "/tmp/x", "", env)
	if err != nil || name != code || fmt.Sprint(args) != "[/tmp/x]" {
		t.Fatalf("code = %s %v %v", name, args, err)
	}
	cursor := mk("cursor")
	if name, _, _ := openCommand(OpenEditor, "/tmp/x", "", env); name != cursor {
		t.Fatalf("cursor preferred over code: got %s", name)
	}
	custom := mk("myedit")
	env = append(env, "ASTONISH_EDITOR=myedit --wait")
	if name, args, _ := openCommand(OpenEditor, "/tmp/x", "", env); name != custom || fmt.Sprint(args) != "[--wait /tmp/x]" {
		t.Fatalf("ASTONISH_EDITOR = %s %v", name, args)
	}
}

func TestLoginEnvParse(t *testing.T) {
	out := []byte("Welcome banner\nlast login\n" + loginEnvMarker + "PATH=/usr/local/bin:/bin\x00HOME=/Users/me\x00MULTI=a\nb\x00junk\x00")
	env := parseLoginEnv(out)
	if fmt.Sprint(env) != fmt.Sprint([]string{"PATH=/usr/local/bin:/bin", "HOME=/Users/me", "MULTI=a\nb"}) {
		t.Fatalf("env = %q", env)
	}
	if parseLoginEnv([]byte("no marker here")) != nil {
		t.Fatal("missing marker must give nil")
	}
	merged := mergeOwnEnv([]string{"PATH=/login", "XDG_CONFIG_HOME=/login-cfg"}, []string{"PATH=/own", "XDG_CONFIG_HOME=/own-cfg", "ASTONISH_X=1", "ONLY_OWN=1"})
	if envValue(merged, "PATH") != "/login" || envValue(merged, "XDG_CONFIG_HOME") != "/own-cfg" || envValue(merged, "ASTONISH_X") != "1" || envValue(merged, "ONLY_OWN") != "1" {
		t.Fatalf("merged = %q", merged)
	}
	stripped := mergeOwnEnv([]string{"PATH=/l", "PWD=/tmp/probe", "OLDPWD=/x", "SHLVL=2"}, []string{"PWD=/engine"})
	for _, k := range []string{"PWD", "OLDPWD", "SHLVL"} {
		if envValue(stripped, k) != "" {
			t.Fatalf("%s leaked from the login probe: %q", k, stripped)
		}
	}
	if got := withEnv([]string{"A=1", "B=2"}, "A=3"); fmt.Sprint(got) != "[B=2 A=3]" {
		t.Fatalf("withEnv = %v", got)
	}
}

func isDarwin() bool { return runtime.GOOS == "darwin" }

func TestWorkbenchOpenRepository(t *testing.T) {
	rec := &recordedOpen{}
	e, dir := workbenchEngine(t, rec.open)
	path := pathRepositories + "/" + e.repoID + "/open"
	resp := e.do(t, http.MethodPost, path, strings.NewReader(`{"target":"finder"}`), auth("Content-Type", "application/json"))
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("open repository = %d %s", resp.StatusCode, b)
	}
	if _, args := rec.get(); len(args) == 0 || args[len(args)-1] != mustReal(t, dir) {
		t.Fatalf("opener args = %v, want the repository root %s", args, mustReal(t, dir))
	}
	if resp := e.do(t, http.MethodPost, path, strings.NewReader(`{"target":"browser","url":"http://localhost:1"}`), auth("Content-Type", "application/json")); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("browser target on repository = %d", resp.StatusCode)
	}
	if resp := e.do(t, http.MethodPost, pathRepositories+"/nope/open", strings.NewReader(`{"target":"editor"}`), auth("Content-Type", "application/json")); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown repository = %d", resp.StatusCode)
	}
}

func TestWorkbenchFileContentRejectsFIFO(t *testing.T) {
	e, dir := workbenchEngine(t, nil)
	if err := syscallMkfifo(filepath.Join(dir, "pipe")); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan int, 1)
	go func() {
		resp := e.do(t, http.MethodGet, e.sessionURL("s1", "files/content")+"?path=pipe", nil, auth())
		done <- resp.StatusCode
	}()
	select {
	case code := <-done:
		if code != http.StatusBadRequest {
			t.Fatalf("fifo = %d, want 400", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO blocked the handler")
	}
}

func TestSplitCommand(t *testing.T) {
	for in, want := range map[string]string{
		`code --wait`: `[code --wait]`,
		`"/Applications/My Editor.app/bin/ed" -w`: `[/Applications/My Editor.app/bin/ed -w]`,
		`'/opt/a b/ed'`:   `[/opt/a b/ed]`,
		`/opt/a\ b/ed  x`: `[/opt/a b/ed x]`,
		``:                `[]`,
	} {
		if got := fmt.Sprint(splitCommand(in)); got != want {
			t.Errorf("splitCommand(%q) = %s, want %s", in, got, want)
		}
	}
}
