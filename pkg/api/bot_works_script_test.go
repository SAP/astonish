package api

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/process"
)

// The work removal script is run in a real shell against a temporary
// workspace: it removes only the work's folder and its reported files, keeps
// files other works still report, refuses an outputs folder that is a
// symlink, and fails when the workspace is missing.

func runWorkScript(t *testing.T, ws string, c process.WorkCleanup) (string, int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	// The Bot computer is Linux (GNU realpath -e); skip where it is missing.
	if err := exec.Command("realpath", "-e", "/").Run(); err != nil {
		t.Skip("GNU realpath -e not available")
	}
	script, err := botRemoveWorkScript(ws, "outputs", c)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", script)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// realWS is a temporary workspace with its symlinks resolved (macOS /var).
func realWS(t *testing.T) string {
	t.Helper()
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestWorkScriptRemovesOnlyTheWork(t *testing.T) {
	ws := realWS(t)
	writeFiles(t, ws, map[string]string{
		"outputs/lisbon/Plan.md":  "x",
		"outputs/lisbon/a/b.md":   "x",
		"outputs/porto/Plan.md":   "x",
		"outputs/lisbon-notes.md": "only lisbon reported it",
		"outputs/shared.md":       "porto also reports it",
		"library/INDEX.md":        "x",
		"MEMORY.md":               "x",
	})
	out, code := runWorkScript(t, ws, process.WorkCleanup{Work: "lisbon", Files: []string{"lisbon-notes.md", "lisbon/Plan.md", "../MEMORY.md"}})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, gone := range []string{"outputs/lisbon", "outputs/lisbon-notes.md"} {
		if exists(filepath.Join(ws, gone)) {
			t.Errorf("%s survived", gone)
		}
	}
	for _, kept := range []string{"outputs/porto/Plan.md", "outputs/shared.md", "library/INDEX.md", "MEMORY.md"} {
		if !exists(filepath.Join(ws, kept)) {
			t.Errorf("%s was removed", kept)
		}
	}
}

func TestWorkScriptKeepsSharedFilesInTheWorkFolder(t *testing.T) {
	ws := realWS(t)
	writeFiles(t, ws, map[string]string{
		"outputs/lisbon/Plan.md":       "mine",
		"outputs/lisbon/sub/shared.md": "porto reports it too",
	})
	out, code := runWorkScript(t, ws, process.WorkCleanup{Work: "lisbon", Keep: []string{"lisbon/sub/shared.md"}})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if exists(filepath.Join(ws, "outputs/lisbon/Plan.md")) {
		t.Error("the work's own file survived")
	}
	b, err := os.ReadFile(filepath.Join(ws, "outputs/lisbon/sub/shared.md"))
	if err != nil || string(b) != "porto reports it too" {
		t.Errorf("shared file lost: %v %q", err, b)
	}
	if m, _ := filepath.Glob(filepath.Join(ws, "outputs/.keep-*")); len(m) != 0 {
		t.Errorf("temporary folder left: %v", m)
	}
}

// An agent replaces outputs with a symlink to the workspace root: the work
// slug "library" must not delete the Bot's real library.
func TestWorkScriptRefusesSymlinkedOutputs(t *testing.T) {
	ws := realWS(t)
	writeFiles(t, ws, map[string]string{"library/INDEX.md": "keep", "skills/x/SKILL.md": "keep"})
	if err := os.Symlink(ws, filepath.Join(ws, "outputs")); err != nil {
		t.Fatal(err)
	}
	out, code := runWorkScript(t, ws, process.WorkCleanup{Work: "library", Files: []string{"skills/x/SKILL.md"}})
	if code != 3 || !strings.Contains(out, "symlink") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !exists(filepath.Join(ws, "library/INDEX.md")) || !exists(filepath.Join(ws, "skills/x/SKILL.md")) {
		t.Fatal("the script followed the symlinked outputs folder")
	}
}

// The work's own folder is a symlink out of outputs: it is unlinked, its
// target is kept.
func TestWorkScriptUnlinksSymlinkedWorkFolder(t *testing.T) {
	ws := realWS(t)
	writeFiles(t, ws, map[string]string{"library/INDEX.md": "keep", "outputs/porto/x.md": "x"})
	if err := os.Symlink(filepath.Join(ws, "library"), filepath.Join(ws, "outputs", "lisbon")); err != nil {
		t.Fatal(err)
	}
	if out, code := runWorkScript(t, ws, process.WorkCleanup{Work: "lisbon"}); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if exists(filepath.Join(ws, "outputs", "lisbon")) || !exists(filepath.Join(ws, "library/INDEX.md")) {
		t.Fatal("symlinked work folder: link kept or target removed")
	}
}

// A reported file that is a symlink out of outputs is never followed.
func TestWorkScriptIgnoresEscapingFileLinks(t *testing.T) {
	ws := realWS(t)
	writeFiles(t, ws, map[string]string{"MEMORY.md": "keep", "outputs/x": ""})
	if err := os.Symlink(filepath.Join(ws, "MEMORY.md"), filepath.Join(ws, "outputs", "notes.md")); err != nil {
		t.Fatal(err)
	}
	if out, code := runWorkScript(t, ws, process.WorkCleanup{Work: "lisbon", Files: []string{"notes.md"}}); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !exists(filepath.Join(ws, "MEMORY.md")) {
		t.Fatal("followed a file symlink out of outputs")
	}
}

func TestWorkScriptMissingWorkspaceFails(t *testing.T) {
	_, code := runWorkScript(t, filepath.Join(t.TempDir(), "missing"), process.WorkCleanup{Work: "lisbon"})
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
}

func TestWorkScriptRejectsUnsafeInput(t *testing.T) {
	for _, c := range []struct{ ws, dir, wk string }{
		{"/root/workspace", "outputs", "../x"}, {"/root/workspace", "outputs", ""}, {"/root/workspace", "../x", "w"},
		{"rel", "outputs", "w"}, {"/root/workspace", "a/b", "w"},
	} {
		if _, err := botRemoveWorkScript(c.ws, c.dir, process.WorkCleanup{Work: c.wk}); err == nil {
			t.Errorf("unsafe input accepted: %+v", c)
		}
	}
	_, err := botRemoveWorkScript("/root/workspace", "../x", process.WorkCleanup{Work: "w"})
	if err == nil || !strings.Contains(err.Error(), "outputs folder") {
		t.Errorf("error does not name the cause: %v", err)
	}
}

// An earlier run was killed after moving a shared file aside: the retry
// finds it in .keep-<work> and puts it back.
func TestWorkScriptRestoresAfterInterruptedRun(t *testing.T) {
	ws := realWS(t)
	writeFiles(t, ws, map[string]string{
		"outputs/lisbon/Plan.md": "mine",
		"outputs/.keep-lisbon/0": "porto reports it too",
		"outputs/porto/Plan.md":  "x",
	})
	out, code := runWorkScript(t, ws, process.WorkCleanup{Work: "lisbon", Keep: []string{"lisbon/sub/shared.md"}})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	b, err := os.ReadFile(filepath.Join(ws, "outputs/lisbon/sub/shared.md"))
	if err != nil || string(b) != "porto reports it too" {
		t.Fatalf("shared file not restored: %v %q", err, b)
	}
	if exists(filepath.Join(ws, "outputs/.keep-lisbon")) || exists(filepath.Join(ws, "outputs/lisbon/Plan.md")) {
		t.Fatal("holding folder or the work's own file left")
	}
}

// When the holding folder cannot be emptied (here it still holds a file
// this cleanup does not list, left by an earlier run), the listed shared
// file is restored, the unlisted one is kept, and the script fails so the
// cleanup is not dropped.
func TestWorkScriptFailedRestoreFails(t *testing.T) {
	ws := realWS(t)
	writeFiles(t, ws, map[string]string{
		"outputs/lisbon/Plan.md": "mine",
		"outputs/lisbon/shared":  "porto reports it too",
	})
	writeFiles(t, ws, map[string]string{"outputs/.keep-lisbon/1": "left by an earlier run"})
	out, code := runWorkScript(t, ws, process.WorkCleanup{Work: "lisbon", Keep: []string{"lisbon/shared"}})
	if code != 5 || !strings.Contains(out, "could not be restored") {
		t.Fatalf("exit %d: %s", code, out)
	}
	b, err := os.ReadFile(filepath.Join(ws, "outputs/lisbon/shared"))
	if err != nil || string(b) != "porto reports it too" {
		t.Fatalf("listed shared file lost: %v %q", err, b)
	}
	if !exists(filepath.Join(ws, "outputs/.keep-lisbon/1")) {
		t.Fatal("an unlisted held file was dropped")
	}
}

// A symlinked holding folder is refused (exit 3, permanent).
func TestWorkScriptRefusesSymlinkedHoldingFolder(t *testing.T) {
	ws := realWS(t)
	writeFiles(t, ws, map[string]string{"outputs/lisbon/x": "x", "library/INDEX.md": "keep"})
	if err := os.Symlink(filepath.Join(ws, "library"), filepath.Join(ws, "outputs", ".keep-lisbon")); err != nil {
		t.Fatal(err)
	}
	if out, code := runWorkScript(t, ws, process.WorkCleanup{Work: "lisbon", Keep: []string{"lisbon/x"}}); code != 3 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !exists(filepath.Join(ws, "library/INDEX.md")) || !exists(filepath.Join(ws, "outputs/lisbon/x")) {
		t.Fatal("followed the symlinked holding folder")
	}
}
