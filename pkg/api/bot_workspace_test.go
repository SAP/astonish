package api

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
)

// hostWorkspace returns a Bot workspace whose scripts run with the host's
// sh against a temp folder, so the confinement scripts really execute.
func hostWorkspace(t *testing.T) (*botContainerWorkspace, string) {
	t.Helper()
	// The confinement scripts use GNU realpath -e, as in the Bot's Linux
	// container (BSD/macOS realpath has no -e).
	if err := exec.Command("realpath", "-e", "/").Run(); err != nil {
		t.Skip("realpath -e is not available on this host")
	}
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	backend := mock.New()
	backend.SeedSession(&sandbox.Session{SessionID: "main", State: sandbox.SessionStateRunning})
	backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		// sh -l resets PATH from the login profile; keep the test's PATH
		// (which may put GNU realpath first).
		args := append([]string(nil), spec.Command...)
		if len(args) == 3 && args[1] == "-lc" {
			args[1] = "-c"
		}
		cmd := exec.Command(args[0], args[1:]...)
		var out, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &stderr
		code := 0
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				return nil, err
			}
			code = exit.ExitCode()
		}
		return &sandbox.ExecResult{Stdout: []byte(out.String()), Stderr: []byte(stderr.String()), ExitCode: code}, nil
	}
	return &botContainerWorkspace{backend: backend, sessionID: "main", root: ws}, root
}

// TestBotWorkspaceStaysInsideWorkspace: reads, listings and writes of the
// Bot workspace never follow a symlink (file or folder) outside it, and a
// write replaces the file through a fresh temp file.
func TestBotWorkspaceStaysInsideWorkspace(t *testing.T) {
	w, root := hostWorkspace(t)
	ctx := context.Background()
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A folder symlink inside the workspace pointing outside it.
	if err := os.Symlink(outside, filepath.Join(w.root, "escape")); err != nil {
		t.Fatal(err)
	}
	if body, ok, _ := w.ReadFile(ctx, "escape/secret.txt", 1024); ok || strings.Contains(body, "secret") {
		t.Fatalf("read followed a folder symlink outside the workspace: %q", body)
	}
	if files, _ := w.ListFiles(ctx, "escape", 100); len(files) != 0 {
		t.Fatalf("listing followed a folder symlink outside the workspace: %v", files)
	}
	if err := w.WriteFile(ctx, "escape/planted.txt", "x"); err == nil {
		t.Fatal("write through a folder symlink outside the workspace succeeded")
	}
	if _, err := os.Stat(filepath.Join(outside, "planted.txt")); err == nil {
		t.Fatal("a file was written outside the workspace")
	}
	// A file symlink is refused too.
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(w.root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.ReadFile(ctx, "link.txt", 1024); err == nil {
		t.Fatal("read of a file symlink must be refused")
	}
	if err := w.WriteFile(ctx, "link.txt", "overwrite"); err == nil {
		t.Fatal("write onto a file symlink must be refused")
	}
	if got, _ := os.ReadFile(filepath.Join(outside, "secret.txt")); string(got) != "secret" {
		t.Fatalf("the symlink target was changed: %q", got)
	}
	// Ordinary use still works, with no temp files left behind.
	if err := w.WriteFile(ctx, "skills/demo/SKILL.md", "---\nname: demo\n---\n"); err != nil {
		t.Fatal(err)
	}
	if body, ok, err := w.ReadFile(ctx, "skills/demo/SKILL.md", 1024); err != nil || !ok || !strings.Contains(body, "name: demo") {
		t.Fatalf("read back %q %v %v", body, ok, err)
	}
	if files, err := w.ListFiles(ctx, "skills", 100); err != nil || len(files) != 1 || files[0] != "demo/SKILL.md" {
		t.Fatalf("list %v %v", files, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(w.root, "skills/demo")); len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
	if _, ok, err := w.ReadFile(ctx, "missing.md", 1024); ok || err != nil {
		t.Fatalf("a missing file is not found, not an error: %v %v", ok, err)
	}
}

// TestBotWorkspaceWriteCreatesNothingOutside: a write whose folder path
// runs through a symlink out of the workspace is refused before any folder
// is created on the other side, and a folder sitting where the file goes is
// never written into.
func TestBotWorkspaceWriteCreatesNothingOutside(t *testing.T) {
	w, root := hostWorkspace(t)
	ctx := context.Background()
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(w.root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteFile(ctx, "escape/new/deeper/file.txt", "x"); err == nil {
		t.Fatal("write through a folder symlink succeeded")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("folders were created outside the workspace: %v", entries)
	}
	// A folder named like the target: the file is not moved inside it.
	if err := os.MkdirAll(filepath.Join(w.root, "notes.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteFile(ctx, "notes.md", "x"); err == nil {
		t.Fatal("a write onto a folder must be refused")
	}
	if entries, _ := os.ReadDir(filepath.Join(w.root, "notes.md")); len(entries) != 0 {
		t.Fatalf("the write landed inside the folder: %v", entries)
	}
	if err := w.WriteFile(ctx, "a/b/c.md", "ok"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(w.root, "a/b/c.md")); string(got) != "ok" {
		t.Fatalf("nested write = %q", got)
	}
}
