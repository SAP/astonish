//go:build pty

package astonish

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	adkmodel "google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
)

func TestCodeWorkspaceCompactedSessionPTYAcceptance(t *testing.T) {
	f := newSidebarPTYFixture(t)
	ctx := context.Background()
	for _, args := range [][]string{{"init"}, {"config", "user.name", "Fixture"}, {"config", "user.email", "fixture@example.test"}, {"commit", "--allow-empty", "-m", "base"}} {
		if out, err := exec.Command("git", append([]string{"-C", f.work}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	configDir, err := config.ConfigDirFromBase(f.home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	configDir, err = filepath.EvalSymlinks(configDir)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := gitutil.NewCodeWorkspaceManager(filepath.Join(configDir, "code-workspaces"))
	if err != nil {
		t.Fatal(err)
	}
	record, err := manager.Create(ctx, gitutil.WorkspaceCreateOptions{SourceDir: f.work, CopyMode: gitutil.WorkspaceCopyMode("committed")})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(record.InvocationDir))
	user := fmt.Sprintf("local_user_%x", sum[:8])
	store, err := persistentsession.NewFileStore(f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := store.Create(ctx, &adksession.CreateRequest{AppName: "astonish_code", UserID: user})
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.Create(ctx, &adksession.CreateRequest{AppName: "astonish_code", UserID: user, State: map[string]any{persistentsession.StateKeyParentID: root.Session.ID()}})
	if err != nil {
		t.Fatal(err)
	}
	event := &adksession.Event{ID: "compacted-history", Author: "agent", Timestamp: time.Now(), LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("COMPACTED WORKSPACE HISTORY", genai.RoleModel)}}
	if err := store.AppendEvent(ctx, child.Session, event); err != nil {
		t.Fatal(err)
	}
	if err := manager.BindSession(ctx, record.Project, record.ID, gitutil.SessionBinding{SessionID: child.Session.ID(), AppName: "astonish_code", UserID: user}); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "astonish")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	cmd := exec.Command(binary, "code", "--model", "fixture:pty-model", "--dir", f.work, "--resume", f.sessionID, "--yolo")
	cmd.Dir = f.work
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "NO_COLOR=1", "HOME="+f.home, "XDG_CONFIG_HOME="+f.home, "SUDO_USER=", "PATH="+f.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	term := newHandoffPTYSize(t, cmd, 180, 32)
	term.mu.Lock()
	term.screen = newSidebarPTYScreen(180, 32)
	term.screen.p.Parse([]byte(term.raw.String()))
	term.mu.Unlock()
	defer term.close()
	term.wait("Enter send")
	term.send("/sessions\r")
	term.wait("Sessions", root.Session.ID()[:8], "workspace")
	term.send("\x1b[A\r")
	term.wait("COMPACTED WORKSPACE HISTORY", "Enter send")
	term.assertAbsent("Failed to load session")
	term.send("Prove resumed workspace tools write in the correct checkout.\r")
	f.turn("shell_command", map[string]any{"command": "printf 'resumed\\n' > resumed.marker", "timeout": 10})
	codeRevisionPTYReply(t, f, sidebarPTYModelTurn{text: "RESUMED WORKSPACE WRITE FINISHED"})
	term.wait("RESUMED WORKSPACE WRITE FINISHED")
	data, err := os.ReadFile(filepath.Join(record.Root, "resumed.marker"))
	if err != nil || string(data) != "resumed\n" {
		t.Fatalf("wrong workspace write: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(f.work, "resumed.marker")); !os.IsNotExist(err) {
		t.Fatalf("write escaped into original: %v", err)
	}
}
