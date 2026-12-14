package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
)

// reintegrateTestBackend scripts Prepare/Finish/CompletePop results and
// records agent turns started by the /reintegrate state machine.
type reintegrateTestBackend struct {
	staticBackend
	prepare   []backend.ReintegrationStatus
	prepErr   []error
	finish    []backend.ReintegrationStatus
	finishErr []error
	complete  []backend.ReintegrationStatus
	calls     []string
	allow     []bool
	turns     []string
	turnOpts  []backend.TurnOptions
}

func (b *reintegrateTestBackend) Info() backend.Info {
	return backend.Info{Mode: "code", WorkingDir: "/ws", ProjectRoot: "/original", WorkspaceID: "ws-1", SessionID: "s1", WorkspaceMode: backend.WorkspaceIndependent}
}
func (b *reintegrateTestBackend) PrepareWorkspaceLaunch(_ context.Context, r backend.WorkspaceLaunchRequest) (backend.WorkspaceLaunchRequest, error) {
	return r, nil
}
func pop[T any](q *[]T) (T, bool) {
	var zero T
	if len(*q) == 0 {
		return zero, false
	}
	v := (*q)[0]
	*q = (*q)[1:]
	return v, true
}
func (b *reintegrateTestBackend) PrepareReintegration(context.Context) (backend.ReintegrationStatus, error) {
	b.calls = append(b.calls, "prepare")
	st, _ := pop(&b.prepare)
	err, _ := pop(&b.prepErr)
	return st, err
}
func (b *reintegrateTestBackend) FinishReintegration(_ context.Context, allow bool, _ string) (backend.ReintegrationStatus, error) {
	b.calls = append(b.calls, "finish")
	b.allow = append(b.allow, allow)
	st, _ := pop(&b.finish)
	err, _ := pop(&b.finishErr)
	return st, err
}
func (b *reintegrateTestBackend) CompleteReintegrationStashPop(context.Context) (backend.ReintegrationStatus, error) {
	b.calls = append(b.calls, "complete")
	st, _ := pop(&b.complete)
	return st, nil
}
func (b *reintegrateTestBackend) RunTurn(_ context.Context, msg string, opts backend.TurnOptions) (<-chan events.Event, error) {
	b.turns = append(b.turns, msg)
	b.turnOpts = append(b.turnOpts, opts)
	ch := make(chan events.Event)
	close(ch)
	return ch, nil
}

var (
	ready      = backend.ReintegrationStatus{Phase: backend.ReintegrateReady, SourceBranch: "main", SourceTip: "abc"}
	done       = backend.ReintegrationStatus{Phase: backend.ReintegrateDone, SourceBranch: "main", CommitSHA: "1234567890", Subject: "Add feature"}
	wsConflict = backend.ReintegrationStatus{Phase: backend.ReintegrateWorkspaceConflicts, SourceBranch: "main", Conflicts: []string{"a.go"}}
	popConf    = backend.ReintegrationStatus{Phase: backend.ReintegratePopConflicts, SourceBranch: "main", Conflicts: []string{"b.go"}, StashRef: "deadbeef", OriginalRoot: "/original"}
)

func reintegrateModel(t *testing.T, b *reintegrateTestBackend) model {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := newModel(context.Background(), Config{Backend: b, Width: 100, Height: 30})
	t.Cleanup(m.cancel)
	m.ready = true
	m.tr.SessionID = "s1"
	return m
}

// drive feeds a command's message back into Update until no command remains,
// mimicking the Bubble Tea runtime for synchronous scripted backends.
func drive(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	for i := 0; cmd != nil && i < 50; i++ {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			cmd = nil
			for _, c := range batch {
				if c == nil {
					continue
				}
				if inner := c(); inner != nil {
					if _, tick := inner.(timerTickMsg); tick {
						continue
					}
					next, nc := m.Update(inner)
					m = next.(model)
					if nc != nil {
						cmd = nc
					}
				}
			}
			continue
		}
		if msg == nil {
			return m
		}
		next, nc := m.Update(msg)
		m, cmd = next.(model), nc
	}
	return m
}

func runSlash(t *testing.T, m model, text string) model {
	t.Helper()
	next, cmd := m.handleSlash(text)
	return drive(t, next.(model), cmd)
}

func lastItem(m model) string {
	if len(m.tr.Items) == 0 {
		return ""
	}
	return m.tr.Items[len(m.tr.Items)-1].Content
}

func TestReintegrateHiddenOutsideWorkspace(t *testing.T) {
	m, _ := workspaceModel(t) // original checkout, no workspace
	m.ta.SetValue("/")
	m.syncSlashCompletion()
	for _, c := range m.slash.matches {
		if c.Name == "reintegrate" {
			t.Fatal("/reintegrate offered outside a workspace")
		}
	}
	m = runSlash(t, m, "/reintegrate")
	if !strings.Contains(lastItem(m), "available only in a Code session that owns a workspace") {
		t.Fatal(lastItem(m))
	}
	w := reintegrateModel(t, &reintegrateTestBackend{})
	w.ta.SetValue("/re")
	w.syncSlashCompletion()
	found := false
	for _, c := range w.slash.matches {
		found = found || c.Name == "reintegrate"
	}
	if !found {
		t.Fatal("/reintegrate missing in workspace session")
	}
}

func TestReintegrateCleanFlow(t *testing.T) {
	b := &reintegrateTestBackend{prepare: []backend.ReintegrationStatus{ready}, finish: []backend.ReintegrationStatus{done}}
	m := runSlash(t, reintegrateModel(t, b), "/reintegrate")
	if strings.Join(b.calls, ",") != "prepare,finish" || b.allow[0] {
		t.Fatal(b.calls, b.allow)
	}
	if !strings.Contains(lastItem(m), "Reintegrated into main as 1234567 'Add feature'") || m.reintegrate.stage != reintegrateIdle {
		t.Fatal(lastItem(m))
	}
}

func TestReintegrateWorkspaceConflictRunsAgentTurnThenContinues(t *testing.T) {
	b := &reintegrateTestBackend{prepare: []backend.ReintegrationStatus{wsConflict, ready}, finish: []backend.ReintegrationStatus{done}}
	m := runSlash(t, reintegrateModel(t, b), "/reintegrate")
	if len(b.turns) != 1 || !strings.Contains(b.turns[0], "`git merge main` produced conflicts in: a.go") || !strings.Contains(b.turns[0], "Do NOT commit") {
		t.Fatalf("turns %v", b.turns)
	}
	if strings.Join(b.calls, ",") != "prepare,prepare,finish" || !strings.Contains(lastItem(m), "Reintegrated into main") {
		t.Fatal(b.calls, lastItem(m))
	}
	shown := false
	for _, it := range m.tr.Items {
		shown = shown || (it.Kind == events.ItemUser && it.Content == "/reintegrate: resolve merge conflicts in 1 files")
	}
	if !shown {
		t.Fatal("resolution turn not visible")
	}
}

func TestReintegrateStashPromptAllow(t *testing.T) {
	b := &reintegrateTestBackend{prepare: []backend.ReintegrationStatus{ready}, finish: []backend.ReintegrationStatus{{NeedsStash: true, SourceBranch: "main", SourceTip: "abc", TargetDirty: []string{"x.txt"}}, done}}
	m := runSlash(t, reintegrateModel(t, b), "/reintegrate")
	if m.reintegrate.stage != reintegrateConfirmStash || !strings.Contains(m.renderReintegratePrompt(), "Allow stash") || !strings.Contains(m.renderReintegratePrompt(), "x.txt") {
		t.Fatal("no stash prompt")
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = drive(t, next.(model), cmd)
	if len(b.allow) != 2 || !b.allow[1] || !strings.Contains(lastItem(m), "Reintegrated") {
		t.Fatal(b.allow, lastItem(m))
	}
}

func TestReintegrateStashPromptCancel(t *testing.T) {
	b := &reintegrateTestBackend{prepare: []backend.ReintegrationStatus{ready}, finish: []backend.ReintegrationStatus{{NeedsStash: true, SourceTip: "abc", TargetDirty: []string{"x.txt"}}}}
	m := runSlash(t, reintegrateModel(t, b), "/reintegrate")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = drive(t, next.(model), cmd)
	if len(b.allow) != 1 || m.reintegrate.stage != reintegrateIdle || !strings.Contains(lastItem(m), "nothing in your checkout was changed") {
		t.Fatal(b.allow, lastItem(m))
	}
}

func TestReintegratePopConflictGrantsOriginalRoot(t *testing.T) {
	b := &reintegrateTestBackend{prepare: []backend.ReintegrationStatus{ready}, finish: []backend.ReintegrationStatus{popConf}, complete: []backend.ReintegrationStatus{done}}
	m := runSlash(t, reintegrateModel(t, b), "/reintegrate")
	if len(b.turnOpts) != 1 || len(b.turnOpts[0].ExtraAllowedDirs) != 1 || b.turnOpts[0].ExtraAllowedDirs[0] != "/original" {
		t.Fatalf("grant %+v", b.turnOpts)
	}
	if !strings.Contains(b.turns[0], "git stash pop") || !strings.Contains(b.turns[0], "b.go") {
		t.Fatal(b.turns[0])
	}
	if strings.Join(b.calls, ",") != "prepare,finish,complete" || !strings.Contains(lastItem(m), "Reintegrated") {
		t.Fatal(b.calls, lastItem(m))
	}
}

func TestReintegrateAttemptCap(t *testing.T) {
	b := &reintegrateTestBackend{prepare: []backend.ReintegrationStatus{wsConflict, wsConflict, wsConflict, wsConflict}}
	m := runSlash(t, reintegrateModel(t, b), "/reintegrate")
	if len(b.turns) != 3 || !strings.Contains(lastItem(m), "after 3 attempts") || m.reintegrate.stage != reintegrateIdle {
		t.Fatal(len(b.turns), lastItem(m))
	}
}

func TestReintegrateStaleResultDropped(t *testing.T) {
	b := &reintegrateTestBackend{prepare: []backend.ReintegrationStatus{ready}}
	m := reintegrateModel(t, b)
	next, cmd := m.handleSlash("/reintegrate")
	m = next.(model)
	msg := cmd()
	m.reintegrateGeneration++
	m.reintegrate.generation = m.reintegrateGeneration
	next, cmd = m.Update(msg)
	if cmd != nil || len(b.calls) != 1 {
		t.Fatal("stale result advanced reintegration", b.calls)
	}
	_ = next
}

func TestReintegrateSourceMovedLoops(t *testing.T) {
	b := &reintegrateTestBackend{prepare: []backend.ReintegrationStatus{ready, ready}, finish: []backend.ReintegrationStatus{{}, done}, finishErr: []error{backend.ErrReintegrateSourceMoved, nil}}
	m := runSlash(t, reintegrateModel(t, b), "/reintegrate")
	if strings.Join(b.calls, ",") != "prepare,finish,prepare,finish" || !strings.Contains(lastItem(m), "Reintegrated") {
		t.Fatal(b.calls, lastItem(m))
	}
}

func TestReintegrateCancelledTurnPauses(t *testing.T) {
	b := &reintegrateTestBackend{prepare: []backend.ReintegrationStatus{wsConflict}}
	m := reintegrateModel(t, b)
	next, cmd := m.handleSlash("/reintegrate")
	m = next.(model)
	next, _ = m.Update(cmd()) // conflicts -> resolution turn starts
	m = next.(model)
	if m.reintegrate.stage != reintegrateResolvingWorkspace {
		t.Fatal("resolution turn not started", m.reintegrate.stage)
	}
	m.tr.Streaming = true
	n, _, handled := m.cancelInFlightTurn()
	m = n.(model)
	if !handled || m.reintegrate.stage != reintegrateIdle || !strings.Contains(lastItem(m), "Reintegration paused") {
		t.Fatal(handled, lastItem(m))
	}
	if len(b.calls) != 1 {
		t.Fatal("cancelled turn continued reintegration", b.calls)
	}
	if errors.Is(nil, backend.ErrReintegrateSourceMoved) {
		t.Fatal()
	}
}
