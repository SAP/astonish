//go:build pty

package astonish

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Real Code process, real Git project and a loopback provider; current-cell
// terminal assertions exercise the picker rather than a model-only fixture.
func TestCodeWorkspacePickerPTYAcceptance(t *testing.T) {
	t.Parallel()
	goEnv := exec.Command("go", "env", "GOMODCACHE", "GOCACHE", "GOPATH")
	envOut, err := goEnv.Output()
	if err != nil {
		t.Fatal(err)
	}
	values := strings.Fields(string(envOut))
	f := newSidebarPTYFixture(t)
	goEnvVars := map[string]string{}
	for i, key := range []string{"GOMODCACHE", "GOCACHE", "GOPATH"} {
		goEnvVars[key] = values[i]
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", f.work}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(f.work, "task.txt"), []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "task.txt")
	git("commit", "-m", "baseline")
	binary := filepath.Join(t.TempDir(), "astonish")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = filepath.Join("..", "..")
	build.Env = os.Environ()
	for k, v := range goEnvVars {
		build.Env = append(build.Env, k+"="+v)
	}
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v %s", err, out)
	}
	cmd := exec.Command(binary, "code", "--model", "fixture:pty-model", "--dir", f.work, "--resume", f.sessionID)
	cmd.Dir = f.work
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "NO_COLOR=1", "HOME="+f.home, "XDG_CONFIG_HOME="+f.home, "SUDO_USER=", "PATH="+f.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for k, v := range goEnvVars {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	term := newHandoffPTYSize(t, cmd, 120, 30)
	term.mu.Lock()
	term.screen = newSidebarPTYScreen(120, 30)
	term.screen.p.Parse([]byte(term.raw.String()))
	term.mu.Unlock()
	defer term.close()
	term.wait("Enter send")
	// /new offers the two-choice branch-vs-workspace prompt.
	term.send("/new\r")
	term.wait("Code workspaces", "Work in current branch", "Work in a workspace")
	// Choose "Work in a workspace" -> straight to the copy chooser (no list step).
	term.send("\x1b[B\r")
	term.wait("Committed HEAD", "Include current staged")
	term.assertAbsent("Create new workspace")
	// Esc from the copy chooser returns directly to the 2-row mode prompt.
	term.send("\x1b")
	term.wait("Work in current branch", "Work in a workspace")
	term.send("\x1b")
	term.wait("Enter send")
	term.assertAbsent("Code workspaces")
	// /workspaces shows the flat list — with no workspaces yet, just the
	// Create-new row (no synthetic "current" entry).
	term.send("/workspaces\r")
	term.wait("Code workspaces", "Create new workspace")
	term.send("\x1b")
	term.wait("Enter send")
	// /new -> Work in current branch starts a current-checkout session without
	// touching the original working tree.
	term.send("/new\r")
	term.wait("Work in current branch")
	term.send("\r")
	term.wait("Message Astonish", "Enter send")
	if got := git("status", "--porcelain"); got != "" {
		t.Fatalf("picker changed original: %s", got)
	}
	// /new -> Work in a workspace -> committed copy mode creates a detached
	// independent workspace directly (no intermediate list).
	term.send("/new\r")
	term.wait("Work in a workspace")
	term.send("\x1b[B\r") // choose workspace -> copy chooser
	term.wait("Committed HEAD")
	term.send("\r") // committed HEAD -> launch
	term.wait("Message Astonish", "Enter send")
	if got := git("worktree", "list", "--porcelain"); !strings.Contains(got, "detached") {
		t.Fatalf("create new workspace did not create detached workspace: %s", got)
	}
	if got := git("status", "--porcelain"); got != "" {
		t.Fatalf("handoff changed original: %s", got)
	}
	// /workspaces now lists the independent workspace. The flat list exposes
	// apply/delete as key actions — no detail menu, no session count/mode column.
	term.send("/workspaces\r")
	term.wait("Code workspaces", "Create new workspace", "a apply", "d delete")
	term.assertAbsent("Remove checkout")
	term.assertAbsent("Resume")
	term.assertAbsent("sessions")
	// Arrow onto the workspace and press d → inline delete confirm; cancel with n.
	term.send("\x1b[B")
	term.send("d")
	term.wait("Delete workspace")
	term.send("n")
	term.wait("Code workspaces", "a apply", "d delete")
	term.assertAbsent("Delete workspace")
	term.send("\x1b")
	term.wait("Enter send")
	// We are now running inside the independent workspace. /new -> Work in
	// current branch must relaunch into the original checkout, not stay in the
	// workspace. The fresh process's header shows the original project root and
	// "current" workspace mode; the original working tree stays clean.
	term.send("/new\r")
	term.wait("Work in current branch")
	term.send("\r") // Work in current branch -> handoff to original checkout
	term.wait("Enter send", "current")
	term.assertAbsent("independent")
	if got := git("status", "--porcelain"); got != "" {
		t.Fatalf("current-branch relaunch changed original: %s", got)
	}
}
