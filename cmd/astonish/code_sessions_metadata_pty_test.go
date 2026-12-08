//go:build pty

package astonish

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	adkmodel "google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
)

// This is a real CLI/PTY drill: discovery runs against read-blocked transcripts,
// explicit resume follows compaction rather than a newer legacy delegate, and
// confirmed deletion removes the managed checkout and the complete mixed-app tree.
func TestCodeSessionsMetadataLegacyWorkspacePTYAcceptance(t *testing.T) {
	f := newSidebarPTYFixture(t)
	ctx := context.Background()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", f.work}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.test")
	if err := os.WriteFile(filepath.Join(f.work, "original.marker"), []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "base")
	branchesBefore, headBefore := git("show-ref", "--heads"), git("rev-parse", "HEAD")
	configDir, err := config.ConfigDirFromBase(f.home)
	if err != nil {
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
	owner := fmt.Sprintf("local_user_%x", sum[:8])
	store, err := persistentsession.NewFileStore(f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	create := func(app string, parent string) adksession.Session {
		t.Helper()
		state := map[string]any{}
		if parent != "" {
			state[persistentsession.StateKeyParentID] = parent
		}
		got, err := store.Create(ctx, &adksession.CreateRequest{AppName: app, UserID: owner, State: state})
		if err != nil {
			t.Fatal(err)
		}
		return got.Session
	}
	root := create("astonish_code", "")
	tip := create("astonish_code", root.ID())
	appendEvent := func(s adksession.Session, e *adksession.Event) {
		t.Helper()
		e.Timestamp = time.Now()
		if err := store.AppendEvent(ctx, s, e); err != nil {
			t.Fatal(err)
		}
	}
	appendEvent(root, &adksession.Event{ID: "root-history", Author: "agent", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("ROOT HISTORY MUST NOT BE RESUMED", genai.RoleModel)}})
	appendEvent(tip, &adksession.Event{ID: "tip-history", Author: "agent", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("COMPACTED METADATA WORKSPACE HISTORY", genai.RoleModel)}})
	legacy := create("astonish", tip.ID())
	if err := store.SetSessionTitle(ctx, legacy.ID(), "newer legacy delegate"); err != nil {
		t.Fatal(err)
	}
	capture, err := json.Marshal(agent.DelegationHandoff{Version: agent.DelegationHandoffVersion, ParentSessionID: tip.ID(), ChildSessionID: legacy.ID(), Name: "newer legacy delegate", BatchID: "metadata-batch", TaskID: "metadata-task", Attempt: 1, WorkDir: record.InvocationDir, Plan: agent.DelegationPlanContext{Status: agent.DelegationPlanMissing}})
	if err != nil {
		t.Fatal(err)
	}
	appendEvent(legacy, &adksession.Event{ID: "handoff", Author: "system", Actions: adksession.EventActions{StateDelta: map[string]any{agent.DelegationHandoffStateKey: string(capture)}}})
	appendEvent(legacy, &adksession.Event{ID: "delegate-history", Author: "agent", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("NEWER DELEGATE MUST NOT DIVERT RESUME", genai.RoleModel)}})
	if err := store.SetSessionTitle(ctx, root.ID(), "METADATA LEGACY WORKSPACE"); err != nil {
		t.Fatal(err)
	}
	// Deterministic order: the seeded conversation is first even after fresh startup.
	for i, s := range []adksession.Session{root, tip, legacy} {
		if err := store.Index().Update(s.ID(), func(m *persistentsession.SessionMeta) { m.UpdatedAt = time.Now().Add(time.Duration(i+1) * time.Hour) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.BindSession(ctx, record.Project, record.ID, gitutil.SessionBinding{SessionID: tip.ID(), AppName: "astonish_code", UserID: owner}); err != nil {
		t.Fatal(err)
	}
	bases := []string{}
	for _, s := range []adksession.Session{root, tip, legacy} {
		base := filepath.Join(f.storePath, s.AppName(), owner, s.ID())
		bases = append(bases, base)
		if err := os.WriteFile(base+".PLAN.md", []byte("# persisted fixture plan\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	start := func(resume string) *handoffPTY {
		t.Helper()
		args := []string{"-test.run=^TestBotCLIProcess$", "--", "code", "--model", "fixture:pty-model", "--dir", f.work, "--yolo"}
		if resume != "" {
			args = append(args, "--resume", resume)
		}
		cmd := exec.Command(os.Args[0], args...)
		cmd.Dir = f.work
		cmd.Env = append(os.Environ(), "ASTONISH_BOT_CLI_CHILD=1", "ASTONISH_WORKSPACE_HANDOFF_CHILD=1", "TERM=xterm-256color", "NO_COLOR=1", "HOME="+f.home, "XDG_CONFIG_HOME="+f.home, "SUDO_USER=", "PATH="+f.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		term := newHandoffPTYSize(t, cmd, 180, 32)
		term.mu.Lock()
		term.screen = newSidebarPTYScreen(180, 32)
		term.screen.p.Parse([]byte(term.raw.String()))
		term.mu.Unlock()
		return term
	}
	term := start("")
	term.wait("Enter send")
	// Keep writers open but supply no bytes. Any attempted transcript read blocks;
	// no mocked store or reducer can accidentally make this discovery pass.
	var held []*os.File
	for _, base := range bases {
		path := base + ".jsonl"
		if err := os.Rename(path, path+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
		fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK, 0600)
		if err != nil {
			t.Fatal(err)
		}
		fifo := os.NewFile(uintptr(fd), path)
		held = append(held, fifo)
		t.Cleanup(func() { _ = fifo.Close() })
	}
	started := time.Now()
	term.send("/sessions\r")
	term.waitWithin(2*time.Second, "Sessions", root.ID()[:8], "METADATA LEGACY WORKSPACE", "workspace", "d delete")
	t.Logf("fresh original /sessions rendered root+workspace with all three conversation transcripts read-blocked in %s", time.Since(started))
	for _, absent := range []string{legacy.ID()[:8], tip.ID()[:8]} {
		term.assertAbsent(absent)
	}
	for i, base := range bases {
		if err := os.Remove(base + ".jsonl"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(base+".jsonl.saved", base+".jsonl"); err != nil {
			t.Fatal(err)
		}
		_ = held[i].Close()
	}
	term.close()
	// Explicit parent resume must pick the tip, not the newer mixed-app delegate.
	resumed := start(root.ID())
	resumed.wait("COMPACTED METADATA WORKSPACE HISTORY", "Enter send")
	for _, absent := range []string{"NEWER DELEGATE MUST NOT DIVERT RESUME", "ROOT HISTORY MUST NOT BE RESUMED", "Failed to load session"} {
		resumed.assertAbsent(absent)
	}
	resumed.close()
	t.Log("explicit parent resume selected compaction tip and ignored newer delegate")
	// A fresh original process deletes the inactive workspace without exec handoff.
	deletion := start("")
	deletion.wait("Enter send")
	deletion.send("/sessions\r")
	deletion.waitWithin(2*time.Second, "Sessions", root.ID()[:8], "METADATA LEGACY WORKSPACE", "workspace", "d delete")
	deletion.send("d")
	deletion.wait("Delete this session and its workspace?", "original checkout and named branches are preserved")
	deletion.send("y")
	deletion.waitWithin(5*time.Second, "Sessions", "(untitled)")
	deletion.assertAbsent("Failed to delete session")
	deletion.assertAbsent(root.ID()[:8])
	deletion.assertAbsent("METADATA LEGACY WORKSPACE")
	deletion.close()
	for _, base := range bases {
		for _, suffix := range []string{".jsonl", ".PLAN.md"} {
			if _, err := os.Stat(base + suffix); !os.IsNotExist(err) {
				t.Fatalf("confirmed deletion retained %s: %v", base+suffix, err)
			}
		}
	}
	freshStore, err := persistentsession.NewFileStore(f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []adksession.Session{root, tip, legacy} {
		if meta, _ := freshStore.GetSessionMeta(s.ID()); meta != nil {
			t.Fatalf("deleted tree retained metadata: %+v", meta)
		}
	}
	if _, err := os.Stat(record.Root); !os.IsNotExist(err) {
		t.Fatalf("workspace retained: %v", err)
	}
	records, err := manager.List(ctx, record.Project)
	if err != nil || len(records) != 0 {
		t.Fatalf("workspace registry retained: %+v: %v", records, err)
	}
	if strings.Contains(git("worktree", "list", "--porcelain"), record.Root) {
		t.Fatal("Git retained removed workspace")
	}
	if git("show-ref", "--heads") != branchesBefore || git("rev-parse", "HEAD") != headBefore {
		t.Fatal("original branches or HEAD changed")
	}
	data, err := os.ReadFile(filepath.Join(f.work, "original.marker"))
	if err != nil || string(data) != "original\n" {
		t.Fatalf("original changed: %q: %v", data, err)
	}
	t.Log("real d,y deleted root+compaction tip+valid legacy delegate transcripts/plans/metadata and managed Git workspace; original HEAD, branches and file preserved")
}
