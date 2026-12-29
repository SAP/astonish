package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/desktop/sessionhost"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tui"
)

func TestRawEventTapReceivesApprovalPayload(t *testing.T) {
	b := newTestBackend()
	type got struct {
		typ  string
		data map[string]any
	}
	var seen []got
	b.SetRawEventTap(func(typ string, data map[string]any) { seen = append(seen, got{typ, data}) })
	// RunTurn's emit closure forwards every payload through callRawEventTap.
	emit := func(typ string, data map[string]any) { b.callRawEventTap(typ, data) }
	b.processStateDelta(map[string]any{
		"approval_options": []string{"Yes", "No"},
		"approval_tool":    "shell_command",
		"approval_kind":    "tool",
		"approval_args":    map[string]any{"command": "ls"},
	}, emit)
	if len(seen) != 1 || seen[0].typ != "approval" {
		t.Fatalf("tap saw %+v, want one approval", seen)
	}
	if seen[0].data["tool"] != "shell_command" || seen[0].data["kind"] != "tool" {
		t.Fatalf("approval payload = %+v", seen[0].data)
	}
	b.SetRawEventTap(nil)
	b.callRawEventTap("text", map[string]any{"text": "x"}) // nil tap is a no-op
	if len(seen) != 1 {
		t.Fatal("cleared tap still called")
	}
}

func TestDesktopSessionTurnPlanApprovalReply(t *testing.T) {
	a := newDesktopAgent(newTestBackend())
	p := a.turnPlan(sessionhost.TurnRequest{
		Message:         "Yes",
		GraphPlanMode:   true, // an approval reply carries no mode options
		PendingApproval: &sessionhost.Approval{Kind: "tool", Tool: "write_file", Options: []string{"Yes", "No"}},
	}, "s1")
	if p.message != "Yes" || p.opts.GraphPlanMode || p.opts.SystemContext != "" || p.prepareFolder != nil {
		t.Fatalf("approval reply plan = %+v", p)
	}

	folder := &sessionhost.Approval{Kind: "folder", Tool: "read_file", Paths: []string{"/etc"}, Options: []string{"a", "b", "c", "d"}}
	p = a.turnPlan(sessionhost.TurnRequest{Message: "c", PendingApproval: folder}, "s1")
	if p.prepareFolder == nil || p.prepareFolder.Tool != "read_file" || p.prepareFolder.Paths[0] != "/etc" {
		t.Fatalf("all-folders reply should prepare folder approval: %+v", p)
	}
	p = a.turnPlan(sessionhost.TurnRequest{Message: "a", PendingApproval: folder}, "s1")
	if p.prepareFolder != nil {
		t.Fatal("non all-folders option must not prepare folder approval")
	}

	// A message that is not one of the options is a fresh message.
	p = a.turnPlan(sessionhost.TurnRequest{Message: "do something else", GraphPlanMode: true, PendingApproval: folder}, "s1")
	if !p.opts.GraphPlanMode {
		t.Fatal("non-option message should be a normal graph-plan turn")
	}
}

func TestDesktopSessionTurnPlanPlanApproval(t *testing.T) {
	a := newDesktopAgent(newTestBackend())
	a.observePlan([]byte(`{"snapshot":{"plan_id":"p-1","revision":3}}`))
	a.observePlan([]byte(`{"snapshot":{"goal":"no id"}}`)) // ignored
	a.observePlan([]byte(`{"text":"unrelated"}`))          // ignored
	p := a.turnPlan(sessionhost.TurnRequest{Message: "Approve", ApprovedPlanExecution: true}, "s1")
	if p.message != desktopPlanApprovalMessage(agent.CodePlanRunToCompletion) ||
		p.message != "I approve this plan. Please run it to completion, continuing through verified phases." {
		t.Fatalf("message = %q", p.message)
	}
	o := p.opts
	if !o.ApprovedPlanExecution || o.CodePlanExecutionMode != agent.CodePlanRunToCompletion ||
		o.CodePlanPermissionMode != agent.CodePlanCurrentApprovals || o.CodePlanApprovalID != "p-1" ||
		o.CodePlanApprovalRevision != 3 || o.SystemContext != agent.BuildPlanExecutionSystemContext(a.b.planFilePath("s1")) {
		t.Fatalf("plan approval opts = %+v", o)
	}
}

func TestDesktopSessionTurnPlanGraphPlan(t *testing.T) {
	a := newDesktopAgent(newTestBackend())
	p := a.turnPlan(sessionhost.TurnRequest{Message: "plan it", GraphPlanMode: true}, "s1")
	if p.message != "plan it" || !p.opts.GraphPlanMode || p.opts.SystemContext != tui.GraphPlanModeSystemContext() || p.opts.SystemContext == "" {
		t.Fatalf("graph plan opts = %+v", p.opts)
	}
	p = a.turnPlan(sessionhost.TurnRequest{Message: "hi"}, "s1")
	if p.opts.GraphPlanMode || p.opts.SystemContext != "" || p.opts.ApprovedPlanExecution {
		t.Fatalf("normal turn opts = %+v", p.opts)
	}
}

func TestDesktopSessionUnconfiguredModel(t *testing.T) {
	a := newDesktopAgent(newTestBackend()) // configured == false
	var evs []sessionhost.Event
	if err := a.Turn(context.Background(), sessionhost.TurnRequest{Message: "hi"}, func(e sessionhost.Event) { evs = append(evs, e) }); err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Type != "system" || evs[1].Type != "done" {
		t.Fatalf("events = %+v", evs)
	}
	var sys map[string]string
	_ = json.Unmarshal(evs[0].Data, &sys)
	if !strings.Contains(sys["content"], "No AI model is configured. Run `astonish setup`") {
		t.Fatalf("system content = %q", sys["content"])
	}
	if a.b.sessionID != "" {
		t.Fatal("unconfigured turn must not create a session")
	}
}

// newLockTestBackend builds a backend over a real FileStore in dir, so the
// cross-process session lock is active.
func newLockTestBackend(t *testing.T, dir string) *localAgentBackend {
	t.Helper()
	store, err := persistentsession.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &localAgentBackend{
		sessionSvc: common.NewAutoInitService(store),
		fileStore:  store,
		userID:     "lock-user",
		appConfig:  &config.AppConfig{},
	}
}

func TestDesktopSessionLockSharedBetweenBackends(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	a := newLockTestBackend(t, dir)
	id, created, err := a.ensureSession(ctx)
	if err != nil || !created {
		t.Fatalf("ensureSession = %q, %v, %v", id, created, err)
	}
	if !persistentsession.CodeSessionLocked(dir, id) {
		t.Fatal("created session is not locked")
	}

	b := newLockTestBackend(t, dir)
	_, err = b.ResumeSession(ctx, id)
	if !errors.Is(err, persistentsession.ErrCodeSessionLocked) {
		t.Fatalf("ResumeSession while held: err = %v, want ErrCodeSessionLocked", err)
	}
	if !strings.Contains(err.Error(), "open in another Astonish window — close it there first") {
		t.Fatalf("error text = %q", err.Error())
	}
	if b.sessionID != "" {
		t.Fatalf("failed resume switched session to %q", b.sessionID)
	}

	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if persistentsession.CodeSessionLocked(dir, id) {
		t.Fatal("Close did not release the lock")
	}
	if _, err := b.ResumeSession(ctx, id); err != nil {
		t.Fatalf("ResumeSession after holder closed: %v", err)
	}
	if !persistentsession.CodeSessionLocked(dir, id) {
		t.Fatal("resumed session is not locked")
	}
	// Re-resuming the held session is a no-op, not a self-conflict.
	if _, err := b.ResumeSession(ctx, id); err != nil {
		t.Fatalf("re-resume of held session: %v", err)
	}
	_ = b.Close()
}

func TestDesktopSessionLockNewSessionReleases(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	a := newLockTestBackend(t, dir)
	defer a.Close()
	id, _, err := a.ensureSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.NewSession()
	if persistentsession.CodeSessionLocked(dir, id) {
		t.Fatal("NewSession did not release the lock")
	}
	// Switching sessions moves the lock: resume id, then a new session id2.
	if _, err := a.ResumeSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	a.NewSession()
	id2, _, err := a.ensureSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if persistentsession.CodeSessionLocked(dir, id) || !persistentsession.CodeSessionLocked(dir, id2) {
		t.Fatalf("lock not moved: %s locked=%v, %s locked=%v", id, persistentsession.CodeSessionLocked(dir, id), id2, persistentsession.CodeSessionLocked(dir, id2))
	}
}

func TestDesktopSessionLockBindAndRelease(t *testing.T) {
	dir := t.TempDir()
	a := newLockTestBackend(t, dir)
	// newTestBackend has no FileStore, so locking is a no-op there.
	nb := newTestBackend()
	if err := nb.bindSessionLock("x"); err != nil || nb.sessionLock != nil {
		t.Fatalf("no-fileStore bindSessionLock = %v, lock=%v", err, nb.sessionLock)
	}
	if err := a.bindSessionLock("held"); err != nil {
		t.Fatal(err)
	}
	other := newLockTestBackend(t, dir)
	if err := other.bindSessionLock("held"); !errors.Is(err, persistentsession.ErrCodeSessionLocked) {
		t.Fatalf("second bind err = %v", err)
	}
	a.releaseSessionLock()
	if err := other.bindSessionLock("held"); err != nil {
		t.Fatalf("bind after release: %v", err)
	}
	other.releaseSessionLock()
}

func TestDesktopSessionCloseReleasesLockAndRemovesEmptySession(t *testing.T) {
	dir := t.TempDir()
	b := newLockTestBackend(t, dir)
	da := newDesktopAgent(b)
	id, _, err := b.ensureSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	da.created = true
	if err := da.Close(); err != nil {
		t.Fatal(err)
	}
	if persistentsession.CodeSessionLocked(dir, id) {
		t.Fatal("desktop Close left the session locked")
	}
	if _, err := os.Stat(filepath.Join(dir, ".locks", id+".lock")); !os.IsNotExist(err) {
		t.Fatalf("lock file for deleted session left behind: %v", err)
	}
}
