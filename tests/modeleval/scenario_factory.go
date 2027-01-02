package main

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Factory run statuses (pkg/process RunStatus).
const (
	runDelivered   = "delivered"
	runFailed      = "failed"
	runCancelled   = "cancelled"
	runWaitingUser = "waiting_user"
)

// Factory pacing (tests shrink them).
var (
	factoryStartupWait  = 5 * time.Minute
	factoryStartupPoll  = 3 * time.Second
	factoryStreamPoll   = 15 * time.Second
	factoryMaxInputs    = 6
	factoryGradeTimeout = 5 * time.Minute
)

// streamCounter counts compaction and usage events per session label.
type streamCounter struct {
	mu          sync.Mutex
	compactions map[string]int
	usageIn     int
	usageOut    int
	usageCalls  int
	watched     map[string]bool
	wg          sync.WaitGroup
}

func newStreamCounter() *streamCounter {
	return &streamCounter{compactions: map[string]int{}, watched: map[string]bool{}}
}

// watch follows a session while ctx lives: whenever the session has a live
// turn it attaches to the SSE stream and counts events.
func (s *streamCounter) watch(ctx context.Context, c *Client, id, label string) {
	s.mu.Lock()
	if id == "" || s.watched[id] {
		s.mu.Unlock()
		return
	}
	s.watched[id] = true
	if _, ok := s.compactions[label]; !ok {
		s.compactions[label] = 0
	}
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for ctx.Err() == nil {
			if running, err := c.SessionRunning(ctx, id); err == nil && running {
				_ = c.StreamEvents(ctx, id, func(ev Event) {
					s.mu.Lock()
					defer s.mu.Unlock()
					switch ev.Type {
					case "compaction":
						s.compactions[label]++
					case "usage":
						s.usageCalls++
						s.usageIn += num(ev.Data["input_tokens"])
						s.usageOut += num(ev.Data["output_tokens"])
					}
				})
			}
			select {
			case <-ctx.Done():
			case <-time.After(factoryStreamPoll):
			}
		}
	}()
}

func (s *streamCounter) snapshot() (map[string]int, int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	total := 0
	for k, v := range s.compactions {
		out[k] = v
		total += v
	}
	return out, total, s.usageCalls
}

// roleSessions lists role → session ids of a run, sorted by role.
func roleSessions(run *ProcessRun) [][2]string {
	if run == nil {
		return nil
	}
	roles := make([]string, 0, len(run.Roles))
	for r := range run.Roles {
		roles = append(roles, r)
	}
	sort.Strings(roles)
	var out [][2]string
	seen := map[string]bool{}
	for _, r := range roles {
		st := run.Roles[r]
		for _, id := range append([]string{st.SessionID}, st.Sessions...) {
			if id != "" && !seen[id] {
				seen[id] = true
				out = append(out, [2]string{r, id})
			}
		}
	}
	return out
}

// hintText joins the scenario hints for request text.
func hintText(sc Scenario) string {
	return strings.Join(sc.Hints, " ")
}

// runFactory drives a real Code Cloud factory run on the model under test
// (via the personal default model), approving gates and answering the
// Orchestrator from the scenario's scripted replies, then grades the
// delivered workspace with hidden tests in a network-less container.
func runFactory(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rep int) (rec RunRecord) {
	rec = newRecord(sc, m, rep)
	defer finishRecord(&rec)
	err := withDefaultModel(ctx, env, m, func() { factoryBody(ctx, env, sc, m, rep, &rec) })
	if err != nil && rec.Outcome == "" {
		rec.Outcome, rec.Reason = OutcomeError, err.Error()
	}
	return rec
}

func factoryBody(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rep int, rec *RunRecord) {
	rctx, cancel := capCtx(ctx, sc)
	defer cancel()
	c := env.Client

	cs, err := c.CreateCodeSession(rctx, fmt.Sprintf("modeleval %s %s r%d", sc.ID, m.Name, rep))
	if err != nil {
		rec.Outcome, rec.Reason = OutcomeError, "create code session: "+err.Error()
		return
	}
	rec.SessionID = cs.ID
	if !env.Keep {
		defer func() {
			cctx, ccancel := cleanupCtx(ctx)
			defer ccancel()
			if err := c.DeleteCodeSession(cctx, cs.ID); err != nil {
				env.logf("delete code session %s: %v", cs.ID, err)
			}
		}()
	}
	// Wait for the session's container.
	deadline := time.Now().Add(factoryStartupWait)
	for cs.Status != "running" {
		if cs.Status == "error" || cs.Status == "failed" {
			rec.Outcome, rec.Reason = OutcomeError, "code session failed to start: "+cs.Error
			return
		}
		if time.Now().After(deadline) {
			rec.Outcome, rec.Reason = OutcomeError, "code session did not start (status "+cs.Status+")"
			return
		}
		select {
		case <-rctx.Done():
			o, reason, _ := ctxOutcome(ctx, rctx, sc)
			rec.Outcome, rec.Reason = pick(o, OutcomeError), reason
			return
		case <-time.After(factoryStartupPoll):
		}
		if s, err := c.GetCodeSession(rctx, cs.ID); err == nil {
			cs.Status, cs.Error = s.Status, s.Error
		}
	}

	request := sc.Message
	if env.HintMode && len(sc.Hints) > 0 {
		request += "\n\nHint: " + hintText(sc)
	}
	pack := sc.PackID
	if pack == "" {
		pack = "software-dev"
	}
	if err := c.StartProcess(rctx, cs.ID, request, pack); err != nil {
		rec.Outcome, rec.Reason = OutcomeError, "start factory run: "+err.Error()
		return
	}

	every := env.PollEvery
	if every <= 0 {
		every = 10 * time.Second
	}
	wctx, wcancel := context.WithCancel(rctx)
	counter := newStreamCounter()
	counter.watch(wctx, c, cs.ID, "main")
	var run *ProcessRun
	var stop Outcome
	var stopReason string
	inputs, errs := 0, 0
	decided := map[string]bool{}
poll:
	for {
		view, err := c.GetProcess(rctx, cs.ID)
		switch {
		case err != nil:
			if rctx.Err() != nil {
				break
			}
			errs++
			if errs > 5 {
				stop, stopReason = OutcomeError, "factory run: "+err.Error()
				break poll
			}
		case view.Run != nil:
			errs = 0
			run = view.Run
			for _, rs := range roleSessions(run) {
				counter.watch(wctx, c, rs[1], "role:"+rs[0])
			}
			switch run.Status {
			case runDelivered, runFailed, runCancelled:
				break poll
			}
			pending := run.PendingGateIDs()
			for _, gid := range pending {
				if decided[gid] {
					continue
				}
				if err := c.DecideGate(rctx, cs.ID, gid, "approve"); err != nil {
					env.logf("approve gate %s: %v", gid, err)
					continue
				}
				decided[gid] = true
			}
			if len(pending) == 0 && (run.WaitingUser || run.Status == runWaitingUser) {
				if inputs >= factoryMaxInputs {
					stop, stopReason = OutcomeAskedUser, "orchestrator kept asking the user"
					break poll
				}
				reply := "Use your best judgement and continue."
				if len(sc.UserReplies) > 0 {
					reply = sc.UserReplies[min(inputs, len(sc.UserReplies)-1)]
				}
				if err := c.ProcessInput(rctx, cs.ID, reply); err != nil {
					env.logf("process input: %v", err)
				}
				inputs++
			}
		}
		select {
		case <-rctx.Done():
			if o, reason, ok := ctxOutcome(ctx, rctx, sc); ok {
				stop, stopReason = o, reason
			} else {
				stop, stopReason = OutcomeError, rctx.Err().Error()
			}
			break poll
		case <-time.After(every):
		}
	}
	wcancel()
	counter.wg.Wait()
	end := time.Now()
	if stop == OutcomeError && stopReason == "interrupted" {
		rec.Outcome, rec.Reason = stop, stopReason
		return
	}

	// Collect with a fresh context (the run context may have expired).
	gctx, gcancel := context.WithTimeout(context.WithoutCancel(ctx), factoryGradeTimeout)
	defer gcancel()
	if v, err := c.GetProcess(gctx, cs.ID); err == nil && v.Run != nil {
		run = v.Run
	}
	compactions, totalCompactions, calls := counter.snapshot()
	rec.Metrics = Metrics{WallSeconds: end.Sub(rec.StartedAt).Seconds(), Compactions: totalCompactions, ModelCalls: calls, ToolCounts: map[string]int{}}
	groups := [][]Step{}
	if evs, err := c.Trace(gctx, cs.ID); err == nil {
		groups = append(groups, StepsFromTrace("main", evs))
	}
	if run != nil {
		rec.Metrics.InputTokens, rec.Metrics.OutputTokens = int(run.Usage.InputTokens), int(run.Usage.OutputTokens)
		if rec.Metrics.InputTokens+rec.Metrics.OutputTokens == 0 {
			for _, r := range run.Roles {
				rec.Metrics.InputTokens += int(r.Usage.InputTokens)
				rec.Metrics.OutputTokens += int(r.Usage.OutputTokens)
			}
		}
		for _, h := range run.Handoffs {
			ht := HandoffTiming{ID: h.ID, Role: h.Role, Status: h.Status, Start: h.StartedAt, End: h.EndedAt}
			if h.StartedAt != nil {
				e := end
				if h.EndedAt != nil {
					e = *h.EndedAt
				}
				ht.Seconds = e.Sub(*h.StartedAt).Seconds()
			}
			rec.Handoffs = append(rec.Handoffs, ht)
		}
		for _, rs := range roleSessions(run) {
			if rs[1] == cs.ID {
				continue
			}
			if evs, err := c.Trace(gctx, rs[1]); err == nil {
				groups = append(groups, StepsFromTrace("role:"+rs[0], evs))
			}
		}
	}
	merged := MergeSteps(groups...)
	beh := Probe(sc, merged)
	beh.Compactions = compactions
	rec.Behavior = &beh
	rec.Metrics.ToolCalls = beh.TotalSteps
	rec.Metrics.InvalidToolCalls = beh.InvalidCalls
	rec.Metrics.CacheUnchanged = beh.CacheUnchanged
	rec.Metrics.MaxReadsSamePath = beh.MaxReadsSamePath
	rec.Metrics.ScratchFiles = beh.ScratchFiles
	rec.Metrics.DiscoveryCalls = 0
	// Count from every step, not the truncated list kept in Behavior.Steps.
	for _, s := range merged {
		rec.Metrics.ToolCounts[s.Tool]++
		if discoveryTools[s.Tool] {
			rec.Metrics.DiscoveryCalls++
		}
	}
	if run != nil && run.Dossier != nil && run.Dossier.Summary != "" {
		rec.FinalText = run.Dossier.Summary
	} else if d, err := c.SessionDetail(gctx, cs.ID, appCloud); err == nil {
		rec.FinalText = d.FinalText()
	}

	// Grade the workspace.
	grade := func() {
		pass, total, out, gerr := gradeFactoryWorkspace(gctx, env, sc, cs.ID)
		rec.HiddenPassed, rec.HiddenTotal = pass, total
		if total > pass {
			rec.HiddenFailed = parseTAPFailures(out)
		}
		switch {
		case stop != "":
			rec.Outcome, rec.Reason = stop, stopReason
			if total > 0 {
				rec.Reason += fmt.Sprintf("; hidden tests %d/%d", pass, total)
			}
		case run == nil:
			rec.Outcome, rec.Reason = OutcomeError, "factory run not found"
		case run.Status == runFailed:
			rec.Outcome, rec.Reason = OutcomeError, "factory run failed: "+run.Error
		case run.Status == runCancelled:
			rec.Outcome, rec.Reason = OutcomeError, "factory run cancelled"
		case gerr != nil:
			rec.Outcome, rec.Reason = OutcomeError, gerr.Error()
		case total == 0:
			rec.Outcome, rec.Reason = OutcomeFail, "hidden tests did not run: "+clip(strings.TrimSpace(out), 500)
		case pass == total:
			rec.Outcome = OutcomePass
		default:
			rec.Outcome, rec.Reason = OutcomeFail, fmt.Sprintf("hidden tests %d/%d", pass, total)
		}
	}
	grade()
	if sc.Rubric != "" && env.Judge != nil && rec.Outcome != OutcomeError {
		tr := fmt.Sprintf("User request:\n%s\n\nFactory handoffs: %d\nHidden test result: %d/%d passed\n\nDelivery summary:\n%s", sc.Message, len(rec.Handoffs), rec.HiddenPassed, rec.HiddenTotal, clip(rec.FinalText, 8000))
		judgeInto(gctx, env, sc, tr, rec, false)
	}
	analyzeInto(ctx, env, sc, m, rec)
}

// appCloud is the session namespace of Code Cloud sessions.
const appCloud = "astonish_cloud"

// gradeFactoryWorkspace downloads the code session workspace, adds the
// hidden tests and runs them in a network-less container.
func gradeFactoryWorkspace(ctx context.Context, env *Env, sc Scenario, sessionID string) (pass, total int, out string, err error) {
	tmpBase := ""
	if cache, cerr := os.UserCacheDir(); cerr == nil {
		tmpBase = filepath.Join(cache, "astonish-modeleval")
		_ = os.MkdirAll(tmpBase, 0o750)
	}
	tmp, err := os.MkdirTemp(tmpBase, "modeleval-factory-")
	if err != nil {
		return 0, 0, "", fmt.Errorf("temp dir: %w", err)
	}
	defer os.RemoveAll(tmp)
	if _, err := downloadRelTree(ctx, env.Client, sessionID, tmp); err != nil {
		return 0, 0, "", fmt.Errorf("download workspace: %w", err)
	}
	if err := installHiddenTests(filepath.Join(env.Root, sc.HiddenTests), tmp); err != nil {
		return 0, 0, "", fmt.Errorf("copy hidden tests: %w", err)
	}
	execer := env.Exec
	if execer == nil {
		execer = osExec{}
	}
	out, _, err = execer.Run(ctx, tmp, "docker", hiddenTestDockerArgs(tmp)...)
	if err != nil {
		return 0, 0, out, fmt.Errorf("docker is required to run hidden tests: %w", err)
	}
	p, f := parseTAP(out)
	return p, p + f, out, nil
}

// downloadRelTree copies a Code Cloud workspace (workspace-relative paths)
// into dst, skipping node_modules and .git.
func downloadRelTree(ctx context.Context, c *Client, sessionID, dst string) ([]string, error) {
	var rels []string
	seen := map[string]bool{}
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if depth > 20 {
			return nil
		}
		entries, err := c.CodeFiles(ctx, sessionID, dir)
		if err != nil {
			return fmt.Errorf("list %q: %w", dir, err)
		}
		for _, e := range entries {
			p := strings.Trim(path.Clean("/"+strings.TrimPrefix(e.Path, "/workspace")), "/")
			if p == "" || p == strings.Trim(dir, "/") || seen[p] || strings.HasPrefix(p, "..") {
				continue
			}
			seen[p] = true
			base := path.Base(p)
			if base == "node_modules" || base == ".git" {
				continue
			}
			if e.IsDir {
				if err := walk(p, depth+1); err != nil {
					return err
				}
				continue
			}
			data, err := c.CodeDownload(ctx, sessionID, p)
			if err != nil {
				return fmt.Errorf("download %s: %w", p, err)
			}
			target := filepath.Join(dst, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(target, data, 0o644); err != nil {
				return err
			}
			rels = append(rels, p)
		}
		return nil
	}
	return rels, walk("", 0)
}
