package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/sessionhost"
	"github.com/SAP/astonish/pkg/gitutil"
	"github.com/SAP/astonish/pkg/provider"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tui"
	"github.com/SAP/astonish/pkg/tui/backend"
	adkmodel "google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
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
	if !strings.Contains(sys["content"], "No AI model is configured. Choose a model") {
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

func TestDesktopSessionManualTitle(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	b := newLockTestBackend(t, dir)
	defer b.Close()
	if err := b.SetManualTitle(ctx, "x"); err == nil {
		t.Fatal("SetManualTitle without a session should fail")
	}
	id, _, err := b.ensureSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	gen := b.sessionGeneration
	b.mu.Unlock()
	if !b.acceptCodeTitle(id, gen, "auto") {
		t.Fatal("automatic title rejected before a rename")
	}
	if err := b.SetManualTitle(ctx, "  "); !errors.Is(err, errInvalidTitle) {
		t.Fatalf("empty title err = %v", err)
	}
	if err := b.SetManualTitle(ctx, strings.Repeat("é", 201)); !errors.Is(err, errInvalidTitle) {
		t.Fatalf("long title err = %v", err)
	}
	if err := b.SetManualTitle(ctx, "  My rename "); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.fileStore.GetSessionTitle(ctx, id); got != "My rename" {
		t.Fatalf("stored title = %q", got)
	}
	if b.acceptCodeTitle(id, gen, "auto later") || b.autoTitleAllowed(id, gen) {
		t.Fatal("automatic title must not replace a manual one")
	}
	if b.title != "My rename" {
		t.Fatalf("backend title = %q", b.title)
	}
	// A refined LLM title arriving after the rename is not persisted.
	if b.writeAutoTitle(ctx, id, gen, "refined later") {
		t.Fatal("an automatic title was written after a manual rename")
	}
	if got, _ := b.fileStore.GetSessionTitle(ctx, id); got != "My rename" {
		t.Fatalf("stored title after refine = %q", got)
	}
	da := newDesktopAgent(b)
	if err := da.SetTitle(ctx, ""); !errors.Is(err, sessionhost.ErrInvalidTitle) {
		t.Fatalf("desktopAgent empty title err = %v", err)
	}
	if err := da.SetTitle(ctx, "Via host"); err != nil || da.Info().Title != "Via host" {
		t.Fatalf("desktopAgent SetTitle = %v, info title %q", err, da.Info().Title)
	}

	b.NewSession()
	if b.manualTitle {
		t.Fatal("NewSession kept the manual-title flag")
	}
	id2, _, err := b.ensureSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	gen2 := b.sessionGeneration
	b.mu.Unlock()
	if !b.acceptCodeTitle(id2, gen2, "auto") {
		t.Fatal("new session rejects automatic titles")
	}
}

// buildDesktopWorkspaceAgent builds the real local backend in a new managed
// workspace of dir (like `desktop-session --workspace independent`).
func buildDesktopWorkspaceAgent(t *testing.T, dir string, copyMode backend.WorkspaceCopyMode) *desktopAgent {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	built, err := buildCodeBackend(context.Background(), &CodeConfig{WorkingDir: dir, Workspace: backend.WorkspaceIndependent, WorkspaceCopy: copyMode})
	if err != nil {
		t.Fatal(err)
	}
	b := built.(*localAgentBackend)
	da := newDesktopAgent(b)
	if _, _, err := b.ensureSession(context.Background()); err != nil {
		_ = da.Close()
		t.Fatal(err)
	}
	da.created = true
	return da
}

func TestDesktopWorkspaceCreateAndEmptyCleanup(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	da := buildDesktopWorkspaceAgent(t, dir, backend.WorkspaceCommitted)
	info := da.Info()
	if info.Workspace == nil || !strings.HasPrefix(info.Workspace.Branch, gitutil.WorkspaceBranchPrefix) || info.Workspace.SourceBranch == "" {
		t.Fatalf("info workspace = %+v", info.Workspace)
	}
	if info.WorkingDir != info.Workspace.Path || info.WorkingDir == dir {
		t.Fatalf("working dir %q, workspace %q", info.WorkingDir, info.Workspace.Path)
	}
	if _, err := os.Stat(filepath.Join(info.WorkingDir, "file")); err != nil {
		t.Fatalf("workspace checkout lacks the committed file: %v", err)
	}
	branch := info.Workspace.Branch
	if err := da.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(info.Workspace.Path); !os.IsNotExist(err) {
		t.Fatalf("empty workspace checkout kept: %v", err)
	}
	if out := workspaceLaunchGit(t, dir, "branch", "--list", branch); out != "" {
		t.Fatalf("empty workspace branch kept: %q", out)
	}
}

func TestDesktopWorkspaceCurrentWorkAndReintegrate(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "wip.txt"), []byte("in progress\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	da := buildDesktopWorkspaceAgent(t, dir, backend.WorkspaceCurrentWork)
	defer da.Close()
	ws := da.Info().Workspace
	if ws == nil {
		t.Fatal("no workspace")
	}
	if b, err := os.ReadFile(filepath.Join(ws.Path, "wip.txt")); err != nil || string(b) != "in progress\n" {
		t.Fatalf("current-work did not carry the uncommitted file: %q %v", b, err)
	}
	if err := os.Remove(filepath.Join(dir, "wip.txt")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := da.Reintegrate(ctx, sessionhost.ReintegratePrepare, false, "")
	if err != nil || st.Phase != sessionhost.ReintegratePhase(backend.ReintegrateReady) || st.SourceTip == "" {
		t.Fatalf("prepare = %+v %v", st, err)
	}
	st, err = da.Reintegrate(ctx, sessionhost.ReintegrateFinish, false, st.SourceTip)
	if err != nil || st.Phase != sessionhost.ReintegratePhase(backend.ReintegrateDone) || st.CommitSHA == "" {
		t.Fatalf("finish = %+v %v", st, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "wip.txt")); err != nil || string(b) != "in progress\n" {
		t.Fatalf("original branch lacks the squashed change: %q %v", b, err)
	}
	if log := workspaceLaunchGit(t, dir, "log", "--format=%H", "-1"); !strings.HasPrefix(log, st.CommitSHA) && !strings.HasPrefix(st.CommitSHA, log[:7]) {
		t.Fatalf("head %s, reintegrated %s", log, st.CommitSHA)
	}
	st, err = da.Reintegrate(ctx, sessionhost.ReintegratePrepare, false, "")
	if err != nil || st.Phase != sessionhost.ReintegratePhase(backend.ReintegrateNoChanges) {
		t.Fatalf("second prepare = %+v %v", st, err)
	}
}

func TestDesktopSessionReintegrateOutsideWorkspace(t *testing.T) {
	da := newDesktopAgent(newTestBackend())
	if _, err := da.Reintegrate(context.Background(), sessionhost.ReintegratePrepare, false, ""); err == nil {
		t.Fatal("reintegrate outside a workspace must fail")
	}
	if da.Info().Workspace != nil {
		t.Fatal("workspace info outside a workspace")
	}
}

// A rename racing the automatic titles always wins: whatever the order, the
// stored title ends as the manual one.
func TestDesktopSessionManualTitleRacesAutoTitle(t *testing.T) {
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		b := newLockTestBackend(t, t.TempDir())
		id, _, err := b.ensureSession(ctx)
		if err != nil {
			t.Fatal(err)
		}
		b.mu.Lock()
		gen := b.sessionGeneration
		b.mu.Unlock()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = b.SetManualTitle(ctx, "Manual") }()
		go func() { defer wg.Done(); b.writeAutoTitle(ctx, id, gen, "Auto") }()
		wg.Wait()
		if got, _ := b.fileStore.GetSessionTitle(ctx, id); got != "Manual" {
			t.Fatalf("run %d: stored title = %q, want the manual one", i, got)
		}
		_ = b.Close()
	}
}

// An empty workspace session whose checkout was edited outside the agent
// (Terminal tab, editor) keeps its checkout, branch and session on close.
func TestDesktopWorkspaceEditedCheckoutSurvivesClose(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	da := buildDesktopWorkspaceAgent(t, dir, backend.WorkspaceCommitted)
	info := da.Info()
	id := info.SessionID
	if err := os.WriteFile(filepath.Join(info.WorkingDir, "by-hand.txt"), []byte("terminal edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := da.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(info.WorkingDir, "by-hand.txt")); err != nil {
		t.Fatalf("edited workspace checkout removed: %v", err)
	}
	if out := workspaceLaunchGit(t, dir, "branch", "--list", info.Workspace.Branch); out == "" {
		t.Fatal("edited workspace branch removed")
	}
	if meta, _ := da.b.fileStore.GetSessionMeta(id); meta == nil {
		t.Fatal("session of an edited workspace deleted")
	}
}

// A failed event read is never taken as "empty": nothing is deleted.
func TestDesktopSessionCloseKeepsSessionWhenEventsUnreadable(t *testing.T) {
	dir := t.TempDir()
	b := newLockTestBackend(t, dir)
	da := newDesktopAgent(b)
	id, _, err := b.ensureSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	da.created = true
	b.sessionSvc = failingGetService{b.sessionSvc}
	if err := da.Close(); err != nil {
		t.Fatal(err)
	}
	if meta, _ := b.fileStore.GetSessionMeta(id); meta == nil {
		t.Fatal("session deleted although its events could not be read")
	}
}

// failingGetService fails every Get, like a transient store error.
type failingGetService struct{ adksession.Service }

func (failingGetService) Get(context.Context, *adksession.GetRequest) (*adksession.GetResponse, error) {
	return nil, errors.New("store unavailable")
}

func TestDesktopSessionSetModelReloadsConfigKeepsDefault(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	srv := fakeOpenAIModels(t)
	b := newTestBackend()
	b.appConfig = &config.AppConfig{Providers: map[string]config.ProviderConfig{}}
	b.result = &ChatFactoryResult{SwappableLLM: provider.NewSwappableLLM(provider.NewPlaceholderLLM())}
	a := newDesktopAgent(b)
	// A provider added (by Settings) after the child started.
	added := &config.AppConfig{
		General: config.GeneralConfig{DefaultProvider: "fake", DefaultModel: "fake-a"},
		Providers: map[string]config.ProviderConfig{
			"fake": {"type": "openai_compat", "base_url": srv.URL + "/v1", "api_key": desktopTestKey},
		},
	}
	if err := config.SaveAppConfigTo(base, added); err != nil {
		t.Fatal(err)
	}
	info, err := a.SetModel(context.Background(), "", "fake", "fake-b")
	if err != nil {
		t.Fatal(err)
	}
	if info.Provider != "fake" || info.Model != "fake-b" || !info.Configured || info.Mode != "normal" {
		t.Fatalf("info = %+v", info)
	}
	saved, err := config.LoadAppConfigFromBase(base)
	if err != nil {
		t.Fatal(err)
	}
	if saved.General.DefaultProvider != "fake" || saved.General.DefaultModel != "fake-a" {
		t.Fatalf("default changed by a session model switch: %+v", saved.General)
	}
	if _, err := a.SetModel(context.Background(), "", "ghost", "m"); err == nil {
		t.Fatal("unknown provider accepted")
	}
}

// Each mode keeps its own model in the session; the default never changes.
func TestDesktopSessionSetModelPerMode(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	srv := fakeOpenAIModels(t)
	pc := config.ProviderConfig{"type": "openai_compat", "base_url": srv.URL + "/v1", "api_key": desktopTestKey}
	cfg := &config.AppConfig{
		General:   config.GeneralConfig{DefaultProvider: "pa", DefaultModel: "fake-a"},
		Providers: map[string]config.ProviderConfig{"pa": pc, "pb": pc},
	}
	if err := config.SaveAppConfigTo(base, cfg); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	b := newLockTestBackend(t, t.TempDir())
	b.result = &ChatFactoryResult{SwappableLLM: provider.NewSwappableLLM(provider.NewPlaceholderLLM())}
	a := newDesktopAgent(b)
	id, _, err := b.ensureSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetModel(ctx, "normal", "pb", "fake-b"); err != nil {
		t.Fatal(err)
	}
	info, err := a.SetModel(ctx, "plan", "pa", "fake-b")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode != "plan" || info.Provider != "pa" || info.Model != "fake-b" {
		t.Fatalf("plan info = %+v", info)
	}
	if info.Modes["normal"] != (sessionhost.ModelPinInfo{Provider: "pb", Model: "fake-b"}) ||
		info.Modes["plan"] != (sessionhost.ModelPinInfo{Provider: "pa", Model: "fake-b"}) {
		t.Fatalf("modes = %+v", info.Modes)
	}
	if info, err := a.SelectMode(ctx, "normal"); err != nil || info.Mode != "normal" || info.Provider != "pb" {
		t.Fatalf("select normal = %+v %v", info, err)
	}
	if info, err := a.SelectMode(ctx, "plan"); err != nil || info.Mode != "plan" || info.Provider != "pa" {
		t.Fatalf("select plan = %+v %v", info, err)
	}
	// Factory without its own pin uses the Normal model.
	if info, err := a.SelectMode(ctx, "factory"); err != nil || info.Provider != "pb" || info.Model != "fake-b" {
		t.Fatalf("select factory = %+v %v", info, err)
	}
	pins, _ := b.fileStore.SessionModelPins(id)
	if pins["normal"].Provider != "pb" || pins["plan"].Provider != "pa" {
		t.Fatalf("stored pins = %+v", pins)
	}
	saved, err := config.LoadAppConfigFromBase(base)
	if err != nil {
		t.Fatal(err)
	}
	if saved.General.DefaultProvider != "pa" || saved.General.DefaultModel != "fake-a" {
		t.Fatalf("default changed: %+v", saved.General)
	}
}

func TestDesktopSessionSetModelUnavailable(t *testing.T) {
	a := newDesktopAgent(newTestBackend())
	if _, err := a.SetModel(context.Background(), "", "p", "m"); !errors.Is(err, sessionhost.ErrModelUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestDesktopSessionPermissionsWithoutAgent(t *testing.T) {
	a := newDesktopAgent(newTestBackend())
	p, err := a.Permissions(context.Background())
	if err != nil || p.AllFolders || p.Source != string(backend.CodePermissionSourceCurrent) {
		t.Fatalf("permissions = %+v %v", p, err)
	}
	a.b.autoApprove = true
	if _, err := a.SetPermission(context.Background(), sessionhost.PermissionAllFolders, true); !errors.Is(err, sessionhost.ErrPermissionLocked) {
		t.Fatalf("locked = %v", err)
	}
}

// handoffSummaryModel answers every request with a fixed summary and records
// the prompt it received.
type handoffSummaryModel struct {
	mu     sync.Mutex
	prompt string
	reply  string
}

func (*handoffSummaryModel) Name() string { return "handoff-summary" }
func (m *handoffSummaryModel) GenerateContent(_ context.Context, req *adkmodel.LLMRequest, _ bool) iter.Seq2[*adkmodel.LLMResponse, error] {
	return func(yield func(*adkmodel.LLMResponse, error) bool) {
		m.mu.Lock()
		if len(req.Contents) > 0 && len(req.Contents[0].Parts) > 0 {
			m.prompt = req.Contents[0].Parts[0].Text
		}
		m.mu.Unlock()
		yield(&adkmodel.LLMResponse{Content: genai.NewContentFromText(m.reply, genai.RoleModel)}, nil)
	}
}

func TestDesktopSessionHandoffSummaryRedacted(t *testing.T) {
	b := newFileStoreBackend(t, t.TempDir(), "owner")
	b.sessionID = seedSession(t, b, "refactor the parser please")
	b.workingDir = filepath.Join(t.TempDir(), "myrepo")
	b.title = "Parser refactor"
	b.configured = true
	redactor := credentials.NewRedactor()
	redactor.AddSecret("tok", "s3cr3t-token-value")
	llm := &handoffSummaryModel{reply: "## Goal\nRefactor. token s3cr3t-token-value\n"}
	b.result = &ChatFactoryResult{LLM: llm, ChatAgent: &agent.ChatAgent{Redactor: redactor}}
	a := newDesktopAgent(b)

	out, err := a.HandoffSummary(context.Background(), "astonish/parser-refactor-1234abcd")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "s3cr3t-token-value") || !strings.HasPrefix(out, "## Goal") {
		t.Fatalf("summary not redacted: %q", out)
	}
	for _, want := range []string{"refactor the parser please", "astonish/parser-refactor-1234abcd", "Repository: myrepo", "Parser refactor"} {
		if !strings.Contains(llm.prompt, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}

// Without the session's redactor the summary is refused, not returned as is.
func TestDesktopSessionHandoffSummaryNeedsRedactor(t *testing.T) {
	b := newFileStoreBackend(t, t.TempDir(), "owner")
	b.sessionID = seedSession(t, b, "refactor the parser please")
	b.configured = true
	b.result = &ChatFactoryResult{LLM: &handoffSummaryModel{reply: "## Goal\nRefactor.\n"}}
	out, err := newDesktopAgent(b).HandoffSummary(context.Background(), "astonish/x-1234abcd")
	if !errors.Is(err, errHandoffNoRedactor) || out != "" {
		t.Fatalf("no redactor: %q, %v", out, err)
	}
}

func TestDesktopSessionHandoffSummaryErrors(t *testing.T) {
	a := newDesktopAgent(newTestBackend()) // configured == false
	if _, err := a.HandoffSummary(context.Background(), "astonish/x"); !errors.Is(err, sessionhost.ErrNoModel) || !errors.Is(err, persistentsession.ErrNoModel) {
		t.Fatalf("unconfigured: %v", err)
	}
	b := newTestBackend()
	b.configured = true
	b.result = &ChatFactoryResult{LLM: &handoffSummaryModel{reply: "x"}}
	if _, err := newDesktopAgent(b).HandoffSummary(context.Background(), "astonish/x"); !errors.Is(err, sessionhost.ErrNothingToSummarize) {
		t.Fatalf("no session: %v", err)
	}
}

// The real desktop wiring (buildCodeBackend, as desktop-session runs it)
// gives the session a redactor, so the fail-closed redactor check never
// turns every handoff summary into an error. The model is swapped for a fake
// after wiring; the redactor and the session store are the real ones.
func TestDesktopSessionHandoffSummaryRealWiring(t *testing.T) {
	dir := workspaceLaunchRepo(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	built, err := buildCodeBackend(context.Background(), &CodeConfig{WorkingDir: dir, Workspace: backend.WorkspaceCurrent})
	if err != nil {
		t.Fatal(err)
	}
	b := built.(*localAgentBackend)
	da := newDesktopAgent(b)
	t.Cleanup(func() { _ = da.Close() })
	if b.result == nil || b.result.ChatAgent == nil || b.result.ChatAgent.Redactor == nil {
		t.Fatalf("real desktop wiring has no session redactor: %+v", b.result)
	}
	b.result.ChatAgent.Redactor.AddSecret("tok", "real-wiring-secret-1234")
	b.sessionID = seedSession(t, b, "continue the parser work")
	b.mu.Lock()
	b.configured = true
	b.result.LLM = &handoffSummaryModel{reply: "## Goal\nParser. key real-wiring-secret-1234\n"}
	b.mu.Unlock()
	out, err := da.HandoffSummary(context.Background(), "astonish/parser-1234abcd")
	if err != nil {
		t.Fatalf("handoff summary with the real wiring: %v", err)
	}
	if !strings.HasPrefix(out, "## Goal") || strings.Contains(out, "real-wiring-secret-1234") {
		t.Fatalf("summary = %q", out)
	}
}

// A Plan pin naming a removed provider can be replaced from the chip.
func TestDesktopSessionSetModelReplacesBrokenPin(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	srv := fakeOpenAIModels(t)
	pc := config.ProviderConfig{"type": "openai_compat", "base_url": srv.URL + "/v1", "api_key": desktopTestKey}
	cfg := &config.AppConfig{
		General:   config.GeneralConfig{DefaultProvider: "pa", DefaultModel: "fake-a"},
		Providers: map[string]config.ProviderConfig{"pa": pc},
	}
	if err := config.SaveAppConfigTo(base, cfg); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	b := newLockTestBackend(t, t.TempDir())
	b.result = &ChatFactoryResult{SwappableLLM: provider.NewSwappableLLM(provider.NewPlaceholderLLM())}
	a := newDesktopAgent(b)
	id, _, err := b.ensureSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.fileStore.SetSessionModelPin(id, "plan", persistentsession.ModelPin{Provider: "removed", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	info, err := a.SetModel(ctx, "plan", "pa", "fake-b")
	if err != nil {
		t.Fatalf("SetModel over a broken pin: %v", err)
	}
	if info.Mode != "plan" || info.Provider != "pa" || info.Model != "fake-b" {
		t.Fatalf("info = %+v", info)
	}
}

// A session reopened while it waited on a folder approval restores that
// request: the session's policy has it pending (so the answer resumes the
// tool call) and RestoredApproval returns it for the host. Once answered
// (a user message after the prompt) nothing is restored.
func TestDesktopSessionRestoresUnansweredApproval(t *testing.T) {
	ctx := context.Background()
	b := newFileStoreBackend(t, t.TempDir(), "owner")
	b.result = &ChatFactoryResult{ChatAgent: &agent.ChatAgent{}}
	b.sessionID = seedSession(t, b, "read the handoff file")
	resp, err := b.sessionSvc.Get(ctx, &adksession.GetRequest{AppName: codeAppName, UserID: b.effectiveUserID(), SessionID: b.sessionID})
	if err != nil {
		t.Fatal(err)
	}
	options := []string{"Allow once", "Always allow this folder", "Always allow any folder for this session", "Deny"}
	prompt := &adksession.Event{ID: "p1", Author: codeAppName, Timestamp: time.Now(),
		LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("`read_file` wants to access files outside the project directory:\n  • /x/a.md\n", genai.RoleModel)},
		Actions: adksession.EventActions{StateDelta: map[string]any{
			"awaiting_approval": true, "approval_tool": "read_file", "approval_kind": "folder",
			"approval_options": options, "approval_paths": []string{"/x/a.md"},
		}}}
	if err := b.sessionSvc.AppendEvent(ctx, resp.Session, prompt); err != nil {
		t.Fatal(err)
	}
	got := newDesktopAgent(b).RestoredApproval()
	if got == nil || got.Kind != "folder" || got.Tool != "read_file" || len(got.Options) != 4 || got.Options[0] != "Allow once" || len(got.Paths) != 1 {
		t.Fatalf("restored = %+v", got)
	}
	if p := b.result.ChatAgent.GetOrCreateAuthPolicy(b.sessionID).Pending(); p == nil || p.Tool != "read_file" || p.Kind != "folder" {
		t.Fatalf("policy pending = %+v", p)
	}
	// Answered: a user message follows the prompt.
	b2 := newFileStoreBackend(t, t.TempDir(), "owner")
	b2.result = &ChatFactoryResult{ChatAgent: &agent.ChatAgent{}}
	b2.sessionID = seedSession(t, b2, "read it")
	resp2, _ := b2.sessionSvc.Get(ctx, &adksession.GetRequest{AppName: codeAppName, UserID: b2.effectiveUserID(), SessionID: b2.sessionID})
	p2 := *prompt
	p2.ID = "p2"
	answer := &adksession.Event{ID: "a1", Author: "user", Timestamp: time.Now(), LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("Allow once", genai.RoleUser)}}
	for _, ev := range []*adksession.Event{&p2, answer} {
		if err := b2.sessionSvc.AppendEvent(ctx, resp2.Session, ev); err != nil {
			t.Fatal(err)
		}
	}
	if got := newDesktopAgent(b2).RestoredApproval(); got != nil {
		t.Fatalf("answered approval restored: %+v", got)
	}
}

// After the approval card, the prompt's own prose is not forwarded.
func TestApprovalBoxFilterDropsFolderPromptText(t *testing.T) {
	skip := newApprovalBoxFilter()
	if skip("approval", map[string]any{"tool": "read_file", "kind": "folder"}) {
		t.Fatal("approval dropped")
	}
	if !skip("text", map[string]any{"text": "`read_file` wants to access files outside the project directory:\n  • /x\n"}) {
		t.Fatal("folder prompt text forwarded")
	}
	if skip("text", map[string]any{"text": "I will read it now."}) {
		t.Fatal("prose dropped")
	}
}

// A tool result persisted after the prompt (a function response, role user)
// is not an answer: the request is still restored.
func TestUnansweredAuthorizationSkipsToolResults(t *testing.T) {
	prompt := &adksession.Event{ID: "p", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("prompt", genai.RoleModel)},
		Actions: adksession.EventActions{StateDelta: map[string]any{"awaiting_approval": true, "approval_tool": "read_file", "approval_kind": "folder", "approval_options": []any{"Allow once", "Deny"}}}}
	result := &adksession.Event{ID: "r", LLMResponse: adkmodel.LLMResponse{Content: &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "t1", Name: "read_file", Response: map[string]any{"status": "pending_authorization"}}}}}}}
	req := unansweredAuthorization([]*adksession.Event{prompt, result})
	if req == nil || req.Tool != "read_file" || len(req.Options) != 2 {
		t.Fatalf("request = %+v", req)
	}
	answer := &adksession.Event{ID: "a", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("Deny", genai.RoleUser)}}
	if unansweredAuthorization([]*adksession.Event{prompt, result, answer}) != nil {
		t.Fatal("answered request restored")
	}
}
