package api

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/process"
)

// interruptEnv makes role turns block until the driver stops them (through
// stopRole) or until release is closed, with fast polling.
type interruptEnv struct {
	env     *codeProcessEnv
	f       *fakeProcessEnv
	ps      *memCodeProjects
	mu      sync.Mutex
	stops   map[string]chan struct{}
	stopped []string
}

func newInterruptEnv(t *testing.T) *interruptEnv {
	t.Helper()
	env, f, ps := newProcessTestEnv(t)
	oldPoll, oldEvery := codeProcessInterruptPoll, codeProcessProgressEvery
	codeProcessInterruptPoll, codeProcessProgressEvery = 10*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { codeProcessInterruptPoll, codeProcessProgressEvery = oldPoll, oldEvery })
	ie := &interruptEnv{env: env, f: f, ps: ps, stops: map[string]chan struct{}{}}
	env.stopRole = func(sid string) {
		ie.mu.Lock()
		defer ie.mu.Unlock()
		ie.stopped = append(ie.stopped, sid)
		if ch := ie.stops[sid]; ch != nil {
			close(ch)
			delete(ie.stops, sid)
		}
	}
	env.progress = func(_ context.Context, _ *process.Run, _ *process.Handoff, _ string) process.HandoffProgress {
		return process.HandoffProgress{Actions: []string{"edit_file: src/auth.ts"}, Changes: " 3 files changed, 40 insertions(+)", UpdatedAt: time.Now()}
	}
	return ie
}

// blockUntilStopped is a role turn that waits to be stopped.
func (ie *interruptEnv) blockUntilStopped(sid string) {
	ch := make(chan struct{})
	ie.mu.Lock()
	ie.stops[sid] = ch
	ie.mu.Unlock()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
	}
}

func waitHandoff(t *testing.T, ps *memCodeProjects, cond func(*process.Handoff) bool) *process.Handoff {
	t.Helper()
	for i := 0; i < 300; i++ {
		run, _ := loadRun(t, ps)
		if len(run.Handoffs) > 0 && cond(&run.Handoffs[0]) {
			return &run.Handoffs[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	run, _ := loadRun(t, ps)
	t.Fatalf("handoff never reached the condition: %+v", run.Handoffs)
	return nil
}

func TestDriverRedirectsRunningRole(t *testing.T) {
	ie := newInterruptEnv(t)
	assignOne(t, ie.ps)
	attempts := 0
	ie.f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			return codeTurnResult{}
		}
		attempts++
		if spec.Attempt == 1 {
			ie.blockUntilStopped(spec.SessionID)
			return codeTurnResult{Err: context.Canceled}
		}
		_, _, _ = codeUpdateRun(context.Background(), ie.ps, "s1", func(run *process.Run) (bool, error) {
			return true, run.SubmitReport(spec.Handoff, spec.Attempt, process.Report{Status: process.ReportDone, Summary: "API keys"})
		})
		return codeTurnResult{}
	}
	done := make(chan struct{})
	go func() { ie.env.drive(context.Background()); close(done) }()
	waitHandoff(t, ie.ps, func(h *process.Handoff) bool { return h.Status == process.HandoffRunning })
	start := time.Now()
	if refusal, err := codeOpInterrupt(context.Background(), ie.ps, "s1", "H-1", "redirect", "Use API keys, not OAuth"); err != nil || refusal != nil {
		t.Fatalf("interrupt %v %v", refusal, err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("driver did not finish")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("stop took %s", time.Since(start))
	}
	po := roleSpecs(ie.f, "po")
	if len(po) != 2 || po[1].Attempt != 2 || !strings.HasPrefix(po[1].Message, "**Orchestrator correction:**") || !strings.Contains(po[1].Message, "Use API keys, not OAuth") {
		t.Fatalf("role turns %+v", po)
	}
	run, _ := loadRun(t, ie.ps)
	h := run.Handoffs[0]
	if h.Status != process.HandoffDone || h.Redirects != 1 || h.Redirect != "" || run.Item("REQ-1").Interrupts != 1 {
		t.Fatalf("handoff %+v item %+v", h, run.Item("REQ-1"))
	}
	if len(ie.stopped) != 1 {
		t.Fatalf("stopRole calls %v", ie.stopped)
	}
}

func TestDriverStopFailsHandoff(t *testing.T) {
	ie := newInterruptEnv(t)
	assignOne(t, ie.ps)
	ie.f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			return codeTurnResult{}
		}
		ie.blockUntilStopped(spec.SessionID)
		return codeTurnResult{Err: context.Canceled}
	}
	done := make(chan struct{})
	go func() { ie.env.drive(context.Background()); close(done) }()
	waitHandoff(t, ie.ps, func(h *process.Handoff) bool { return h.Status == process.HandoffRunning })
	if refusal, err := codeOpInterrupt(context.Background(), ie.ps, "s1", "H-1", "stop", "the user dropped it"); err != nil || refusal != nil {
		t.Fatalf("interrupt %v %v", refusal, err)
	}
	<-done
	run, _ := loadRun(t, ie.ps)
	h := run.Handoffs[0]
	if h.Status != process.HandoffFailed || h.Error != "stopped by the Orchestrator: the user dropped it" || run.Item("REQ-1").Status != process.ItemBlocked {
		t.Fatalf("handoff %+v item %+v", h, run.Item("REQ-1"))
	}
	if len(roleSpecs(ie.f, "po")) != 1 {
		t.Fatal("a stopped handoff re-ran")
	}
}

func TestDriverReportBeforeStopWins(t *testing.T) {
	ie := newInterruptEnv(t)
	assignOne(t, ie.ps)
	ie.f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			return codeTurnResult{}
		}
		_, _, _ = codeUpdateRun(context.Background(), ie.ps, "s1", func(run *process.Run) (bool, error) {
			return true, run.SubmitReport(spec.Handoff, spec.Attempt, process.Report{Status: process.ReportDone, Summary: "finished"})
		})
		// The stop arrives after the report was saved.
		if refusal, err := codeOpInterrupt(context.Background(), ie.ps, "s1", spec.Handoff, "stop", "too slow"); err != nil || refusal != nil {
			t.Errorf("interrupt %v %v", refusal, err)
		}
		ie.blockUntilStopped(spec.SessionID)
		return codeTurnResult{}
	}
	ie.env.drive(context.Background())
	run, _ := loadRun(t, ie.ps)
	h := run.Handoffs[0]
	if h.Status != process.HandoffDone || h.Report == nil || h.Report.Summary != "finished" || run.Item("REQ-1").Status != process.ItemDone {
		t.Fatalf("handoff %+v", h)
	}
}

func TestDriverRecordsProgress(t *testing.T) {
	ie := newInterruptEnv(t)
	assignOne(t, ie.ps)
	release := make(chan struct{})
	ie.f.onTurn = func(spec codeTurnSpec) codeTurnResult {
		if spec.Role == "" {
			return codeTurnResult{}
		}
		<-release
		_, _, _ = codeUpdateRun(context.Background(), ie.ps, "s1", func(run *process.Run) (bool, error) {
			return true, run.SubmitReport(spec.Handoff, spec.Attempt, process.Report{Status: process.ReportDone, Summary: "ok"})
		})
		return codeTurnResult{}
	}
	done := make(chan struct{})
	go func() { ie.env.drive(context.Background()); close(done) }()
	h := waitHandoff(t, ie.ps, func(h *process.Handoff) bool { return h.Status == process.HandoffRunning && h.Progress != nil })
	if len(h.Progress.Actions) != 1 || !strings.Contains(h.Progress.Changes, "3 files changed") {
		t.Fatalf("progress %+v", h.Progress)
	}
	time.Sleep(1100 * time.Millisecond)
	run, rec := loadRun(t, ie.ps)
	st := codeStatusResult(run, rec)
	open := st["handoffs"].([]map[string]any)
	if len(open) != 1 || open[0]["elapsedSeconds"].(int) < 1 || open[0]["actions"] == nil || open[0]["changes"] == nil {
		t.Fatalf("status handoffs %+v", open)
	}
	view := codeProcessViewOf(rec, run, true, nil)
	if v := view.Run.Handoffs[0]; v.ElapsedSeconds < 1 || v.Progress == nil || v.Progress.Actions[0] != "edit_file: src/auth.ts" {
		t.Fatalf("view %+v", v)
	}
	close(release)
	<-done
}

func TestInterruptToolRefusesNotRunningAndLimit(t *testing.T) {
	_, _, ps := newProcessTestEnv(t)
	assignOne(t, ps)
	refusal, err := codeOpInterrupt(context.Background(), ps, "s1", "H-1", "redirect", "x")
	if err != nil || refusal == nil || !strings.Contains(refusal.Reason, "is not running") {
		t.Fatalf("not running: %+v %v", refusal, err)
	}
	if run, _ := loadRun(t, ps); len(run.Refusals) != 0 {
		t.Fatal("a board refusal was recorded as a rule refusal")
	}
	// Exhaust the interrupt_limit (2) on REQ-1.
	_, _, _ = codeUpdateRun(context.Background(), ps, "s1", func(run *process.Run) (bool, error) {
		if err := run.StartHandoff("H-1", time.Now()); err != nil {
			return false, err
		}
		run.Item("REQ-1").Interrupts = 2
		return true, nil
	})
	refusal, err = codeOpInterrupt(context.Background(), ps, "s1", "H-1", "redirect", "again")
	if err != nil || refusal == nil || !strings.HasSuffix(refusal.Rule, ".interrupt_limit") {
		t.Fatalf("limit: %+v %v", refusal, err)
	}
	if run, _ := loadRun(t, ps); run.LastRefusal == nil || run.Handoffs[0].StopRequest != nil {
		t.Fatalf("refusal not recorded / request set: %+v", run.Handoffs[0])
	}
	res := codeRefusalResult(refusal)
	if res["refused"] != true {
		t.Fatalf("result %+v", res)
	}
}

func TestRecentActionsSummarizesToolCalls(t *testing.T) {
	evs := []ChatEvent{
		{Type: "tool_call", Data: map[string]any{"name": "read_file", "args": map[string]any{"path": "a.go"}}},
		{Type: "text", Data: map[string]any{"text": "x"}},
		{Type: "tool_call", Data: map[string]any{"name": "shell_command", "args": map[string]any{"command": "npm test\nnpm run build", "timeout": 5}}},
	}
	got := codeRecentActions(evs, 5)
	if len(got) != 2 || got[0] != "read_file: a.go" || got[1] != "shell_command: npm test npm run build" {
		t.Fatalf("actions %q", got)
	}
	if got := codeRecentActions(evs, 1); len(got) != 1 || !strings.HasPrefix(got[0], "shell_command") {
		t.Fatalf("last 1 %q", got)
	}
}
