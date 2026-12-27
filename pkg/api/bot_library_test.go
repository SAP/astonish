package api

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
)

// memBotWorkspace is an in-memory tools.BotWorkspace for INDEX.md updates.
type memBotWorkspace struct {
	mu    sync.Mutex
	files map[string]string
}

func (m *memBotWorkspace) ReadFile(_ context.Context, rel string, max int) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.files[rel]
	if len(s) > max {
		s = s[:max]
	}
	return s, ok, nil
}

func (m *memBotWorkspace) WriteFile(_ context.Context, rel, content string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[rel] = content
	return nil
}

func (m *memBotWorkspace) ListFiles(context.Context, string, int) ([]string, error) { return nil, nil }

// runLibraryScript runs a library script in a real shell (the container runs
// the same POSIX script) and returns its exit code.
func runLibraryScript(t *testing.T, script string) int {
	t.Helper()
	if exec.Command("sh", "-c", "realpath -e / && d=$(mktemp -d) && touch \"$d/a\" && mv -fT -- \"$d/a\" \"$d/b\"; r=$?; rm -rf \"$d\"; exit $r").Run() != nil {
		t.Skip("realpath -e / mv -T (GNU coreutils, as in the Bot's container) are not available")
	}
	cmd := exec.Command("sh", "-c", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		t.Fatalf("run: %v %s", err, out)
	}
	return 0
}

func TestBotLibraryNameAndSourceValidation(t *testing.T) {
	for _, ok := range []string{"examples/trip-plan.md", "Report.md", "a/b/c/d.md"} {
		if _, err := botLibraryName(ok); err != nil {
			t.Fatalf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "../x.md", "/abs.md", "a/../b.md", "a/b/c/d/e.md", "INDEX.md", ".hidden"} {
		if _, err := botLibraryName(bad); err == nil {
			t.Fatalf("name %q accepted", bad)
		}
	}
	for _, ok := range []string{"outputs/lisbon/Plan.md", "uploads/brief.pdf"} {
		if _, err := botLibrarySource(ok); err != nil {
			t.Fatalf("source %q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/etc/passwd", "../x", "outputs/../MEMORY.md", "library/x.md", "library"} {
		if _, err := botLibrarySource(bad); err == nil {
			t.Fatalf("source %q accepted", bad)
		}
	}
	if w := botLibraryWorkOf("outputs/lisbon/Plan.md", "outputs"); w != "lisbon" {
		t.Fatalf("work %q", w)
	}
	if w := botLibraryWorkOf("uploads/x.md", "outputs"); w != "" {
		t.Fatalf("work %q", w)
	}
}

// TestBotLibraryCopyScriptConfined runs the real copy script: the copy lands
// in library/<name>, survives the work's folder, and symlinked sources or
// folders are refused.
func TestBotLibraryCopyScriptConfined(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "outputs", "lisbon"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "outputs", "lisbon", "Plan.md"), []byte("# Lisbon"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := runLibraryScript(t, botLibraryCopyScript(ws, "outputs/lisbon/Plan.md", "examples/trip-plan.md")); code != 0 {
		t.Fatalf("copy exit %d", code)
	}
	got, err := os.ReadFile(filepath.Join(ws, "library", "examples", "trip-plan.md"))
	if err != nil || string(got) != "# Lisbon" {
		t.Fatalf("copy %q %v", got, err)
	}
	// Deleting the work's folder keeps the library copy.
	if err := os.RemoveAll(filepath.Join(ws, "outputs", "lisbon")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws, "library", "examples", "trip-plan.md")); err != nil {
		t.Fatalf("library copy did not survive: %v", err)
	}
	// A source outside the workspace (through a symlink) is refused.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	if code := runLibraryScript(t, botLibraryCopyScript(ws, "link", "x.md")); code != 3 {
		t.Fatalf("outside source exit %d", code)
	}
	// A symlinked folder in the library is refused.
	if err := os.Symlink(outside, filepath.Join(ws, "library", "evil")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "ok.md"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := runLibraryScript(t, botLibraryCopyScript(ws, "ok.md", "evil/x.md")); code != 4 {
		t.Fatalf("symlinked folder exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(outside, "x.md")); err == nil {
		t.Fatal("wrote through a symlink")
	}
}

// TestBotLibraryAddScriptAndIndex: the copy is one confined exec, and
// INDEX.md gains one line per name (replaced on re-add).
func TestBotLibraryAddScriptAndIndex(t *testing.T) {
	// INDEX.md through the library type (fake exec, in-memory files).
	backend := mock.New()
	backend.SeedSession(&sandbox.Session{SessionID: "s1", State: sandbox.SessionStateRunning})
	var scripts []string
	backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		scripts = append(scripts, strings.Join(spec.Command, " "))
		return &sandbox.ExecResult{}, nil
	}
	files := &memBotWorkspace{files: map[string]string{}}
	lib := botLibrary{backend: backend, ws: "/root/workspace", sessionID: "s1", artifactsDir: "outputs", files: files}
	ctx := context.Background()
	p, err := lib.add(ctx, "outputs/lisbon/Plan.md", "examples/trip-plan.md", "format the user liked")
	if err != nil || p != "library/examples/trip-plan.md" {
		t.Fatalf("add %q %v", p, err)
	}
	if len(scripts) != 1 || !strings.Contains(scripts[0], "'outputs/lisbon/Plan.md'") || strings.Contains(scripts[0], "MEMORY.md") {
		t.Fatalf("scripts %q", scripts)
	}
	idx := files.files[BotLibraryIndex]
	today := time.Now().Format("2006-01-02")
	if !strings.Contains(idx, "- `examples/trip-plan.md` — format the user liked (from work lisbon, "+today+")") || !strings.HasPrefix(idx, "# Library") {
		t.Fatalf("index %q", idx)
	}
	if _, err := lib.add(ctx, "outputs/porto/Plan.md", "examples/trip-plan.md", "newer format"); err != nil {
		t.Fatal(err)
	}
	idx = files.files[BotLibraryIndex]
	if strings.Count(idx, "examples/trip-plan.md") != 1 || !strings.Contains(idx, "newer format (from work porto") {
		t.Fatalf("re-add must replace the line: %q", idx)
	}
	if _, err := lib.add(ctx, "library/x.md", "y.md", "n"); err == nil {
		t.Fatal("copying from the library accepted")
	}
}

func TestBotLibraryRemove(t *testing.T) {
	backend := mock.New()
	backend.SeedSession(&sandbox.Session{SessionID: "s1", State: sandbox.SessionStateRunning})
	var scripts []string
	backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		scripts = append(scripts, strings.Join(spec.Command, " "))
		return &sandbox.ExecResult{}, nil
	}
	files := &memBotWorkspace{files: map[string]string{BotLibraryIndex: botLibraryIndexHeader + "- `a.md` — one (2026-01-01)\n- `b.md` — two (2026-01-01)\n"}}
	lib := botLibrary{backend: backend, ws: "/root/workspace", sessionID: "s1", artifactsDir: "outputs", files: files}
	if err := lib.remove(context.Background(), "a.md"); err != nil {
		t.Fatal(err)
	}
	idx := files.files[BotLibraryIndex]
	if strings.Contains(idx, "`a.md`") || !strings.Contains(idx, "`b.md`") {
		t.Fatalf("index %q", idx)
	}
	if len(scripts) != 1 || !strings.Contains(scripts[0], "'/root/workspace/library/a.md'") || !strings.Contains(scripts[0], `case "$P" in "$L"/*)`) {
		t.Fatalf("remove script %q", scripts)
	}
	if err := lib.remove(context.Background(), "../MEMORY.md"); err == nil {
		t.Fatal("remove outside the library accepted")
	}

}

// TestBotLibraryRemoveScriptConfined: a library entry that is a symlink to
// MEMORY.md is refused and MEMORY.md stays.
func TestBotLibraryRemoveScriptConfined(t *testing.T) {
	backend := mock.New()
	backend.SeedSession(&sandbox.Session{SessionID: "s1", State: sandbox.SessionStateRunning})
	lib := botLibrary{backend: backend, sessionID: "s1", artifactsDir: "outputs", files: &memBotWorkspace{files: map[string]string{}}}
	// A real removal stays inside library/.
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "library"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "MEMORY.md"), []byte("m"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ws, "MEMORY.md"), filepath.Join(ws, "library", "m.md")); err != nil {
		t.Fatal(err)
	}
	var real string
	backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		real = spec.Command[len(spec.Command)-1]
		return &sandbox.ExecResult{ExitCode: 4}, nil
	}
	lib.ws = ws
	_ = lib.remove(context.Background(), "m.md")
	if code := runLibraryScript(t, real); code != 4 {
		t.Fatalf("symlink remove exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(ws, "MEMORY.md")); err != nil {
		t.Fatal("MEMORY.md was removed through a library symlink")
	}
}

func TestBotLibraryIndexBound(t *testing.T) {
	files := &memBotWorkspace{files: map[string]string{BotLibraryIndex: botLibraryIndexHeader + strings.Repeat("x", botLibraryIndexMax-len(botLibraryIndexHeader)-10)}}
	err := botLibraryUpdateIndex(context.Background(), files, "s1", "a.md", botLibraryIndexLine("a.md", strings.Repeat("long note ", 10), "", time.Now()))
	if err == nil || !strings.Contains(err.Error(), "would exceed") {
		t.Fatalf("bound: %v", err)
	}
}
