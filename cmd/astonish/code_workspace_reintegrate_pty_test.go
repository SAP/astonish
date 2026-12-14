//go:build pty

package astonish

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/gitutil"
)

// Real Code process in a managed workspace: /reintegrate syncs main into the
// workspace, asks before stashing the original checkout's uncommitted edit,
// squash-merges exactly one commit onto main and pops the edit back.
func TestCodeReintegratePTY(t *testing.T) {
	t.Parallel()
	f := newSidebarPTYFixture(t)
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(dir, name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git(f.work, "init", "-b", "main")
	git(f.work, "config", "user.name", "Fixture")
	git(f.work, "config", "user.email", "fixture@example.test")
	write(f.work, "scratch.txt", "base\n")
	git(f.work, "add", ".")
	git(f.work, "commit", "-m", "base")

	cmd := exec.Command(os.Args[0], "-test.run=^TestBotCLIProcess$", "--", "code", "--model", "fixture:pty-model", "--dir", f.work, "--yolo")
	cmd.Dir = f.work
	cmd.Env = append(os.Environ(), "ASTONISH_BOT_CLI_CHILD=1", "ASTONISH_WORKSPACE_HANDOFF_CHILD=1", "TERM=xterm-256color", "NO_COLOR=1", "HOME="+f.home, "XDG_CONFIG_HOME="+f.home, "SUDO_USER=", "PATH="+f.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	term := newHandoffPTYSize(t, cmd, 160, 32)
	term.mu.Lock()
	term.screen = newSidebarPTYScreen(160, 32)
	term.screen.p.Parse([]byte(term.raw.String()))
	term.mu.Unlock()
	defer term.close()
	term.wait("Message Astonish")
	// /new -> Work in a workspace -> Committed HEAD hands off into a fresh
	// workspace process on its managed branch.
	term.send("/new\r")
	term.wait("Work in current branch", "Work in a workspace")
	term.send("\x1b[B\r")
	term.wait("Committed HEAD")
	term.send("\x1b[A\r")
	term.wait("Message Astonish", "· workspace")

	dir, err := config.ConfigDirFromBase(f.home)
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	manager, err := gitutil.NewCodeWorkspaceManager(filepath.Join(dir, "code-workspaces"))
	if err != nil {
		t.Fatal(err)
	}
	project, err := manager.ResolveProject(context.Background(), f.work)
	if err != nil {
		t.Fatal(err)
	}
	records, err := manager.List(context.Background(), project)
	if err != nil || len(records) != 1 {
		t.Fatalf("records %+v %v", records, err)
	}
	ws := records[0]
	if branch := git(ws.Root, "symbolic-ref", "--short", "HEAD"); !strings.HasPrefix(branch, gitutil.WorkspaceBranchPrefix) || ws.SourceBranch != "main" {
		t.Fatalf("workspace branch %q source %q", branch, ws.SourceBranch)
	}

	// Workspace work, an unrelated new commit on main, and an uncommitted edit
	// in the original checkout.
	write(ws.Root, "feature.txt", "feature\n")
	write(f.work, "other.txt", "other\n")
	git(f.work, "add", "other.txt")
	git(f.work, "commit", "-m", "other")
	otherSHA := git(f.work, "rev-parse", "HEAD")
	write(f.work, "scratch.txt", "user edit\n")

	term.send("/rein")
	term.wait("/reintegrate", "Squash-merge this workspace")
	term.send("\x15/work")
	term.assertAbsent("Browse, review and manage")
	term.send("\x15/reintegrate\r")
	term.wait("Allow stash", "scratch.txt", "y allow")
	if git(f.work, "stash", "list") != "" || git(f.work, "rev-parse", "HEAD") != otherSHA {
		t.Fatal("original changed before the user allowed the stash")
	}
	term.send("y")
	term.wait("Reintegrated into main")

	if n := git(f.work, "rev-list", "--count", otherSHA+"..main"); n != "1" {
		t.Fatalf("expected exactly one squash commit, got %s", n)
	}
	if files := git(f.work, "show", "--name-only", "--format=", "main"); files != "feature.txt" {
		t.Fatalf("squash commit files %q", files)
	}
	if data, err := os.ReadFile(filepath.Join(f.work, "scratch.txt")); err != nil || string(data) != "user edit\n" {
		t.Fatalf("uncommitted edit lost: %q %v", data, err)
	}
	if out, err := exec.Command("git", "-C", f.work, "diff", "--cached", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("user edit left staged: %s", out)
	}
	if s := git(f.work, "stash", "list"); s != "" {
		t.Fatalf("stash retained: %s", s)
	}
	if git(ws.Root, "rev-parse", "HEAD") != git(f.work, "rev-parse", "main") {
		t.Fatal("workspace not synced to main")
	}
	t.Logf("Real Code PTY: /reintegrate asked to stash, squash-merged one commit onto main and restored the uncommitted edit")
}
