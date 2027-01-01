package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Runner runs one scenario on one model (one repetition) and grades it.
type Runner func(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rep int) RunRecord

// Env is what runners share.
type Env struct {
	Client *Client
	Judge  *Judge
	// Root is the tests/modeleval directory; scenario fixture paths are
	// relative to it.
	Root    string
	Keep    bool
	Exec    Execer
	Log     io.Writer
	Cleanup *CleanupRegistry
	// PollEvery is the Bot team / factory poll interval (default 5s / 10s).
	PollEvery time.Duration
	// Analyzer is the findings judge (nil: no Analysis).
	Analyzer Analyzer
	// HintMode adds the scenario's hints to the request (hint reruns).
	HintMode bool
	// RestoreFile records the user's default model while a run has changed
	// it (see withDefaultModel); "" disables the record.
	RestoreFile string
}

func (e *Env) logf(format string, args ...any) {
	if e == nil || e.Log == nil {
		return
	}
	fmt.Fprintf(e.Log, format+"\n", args...)
}

// Execer runs a host command (only docker, for hidden tests).
type Execer interface {
	Run(ctx context.Context, dir, name string, args ...string) (stdout string, exit int, err error)
}

// osExec is the real Execer.
type osExec struct{}

// Run returns the combined output and exit code; err is set only when the
// command could not be started.
func (osExec) Run(ctx context.Context, dir, name string, args ...string) (string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return string(out), ee.ExitCode(), nil
		}
		return string(out), -1, err
	}
	return string(out), 0, nil
}

// CleanupRegistry holds cleanups (restore the default model) that the signal
// handler must run if the process is interrupted.
type CleanupRegistry struct {
	mu   sync.Mutex
	next int
	fns  map[int]func()
}

// Add registers fn and returns a function that deregisters it. Nil-safe.
func (r *CleanupRegistry) Add(fn func()) (remove func()) {
	if r == nil {
		return func() {}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fns == nil {
		r.fns = map[int]func(){}
	}
	id := r.next
	r.next++
	r.fns[id] = fn
	return func() {
		r.mu.Lock()
		delete(r.fns, id)
		r.mu.Unlock()
	}
}

// Len is the number of registered cleanups.
func (r *CleanupRegistry) Len() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.fns)
}

// RunAll runs and clears every remaining cleanup.
func (r *CleanupRegistry) RunAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	fns := r.fns
	r.fns = map[int]func(){}
	r.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// RunnerFor returns the runner of a surface.
func RunnerFor(s Surface) Runner {
	switch s {
	case SurfaceChat:
		return runChat
	case SurfaceCode:
		return runCode
	case SurfaceBot:
		return runBot
	case SurfaceFactory:
		return runFactory
	}
	return nil
}

// timeoutUnit scales Scenario.TimeoutMinutes (tests shrink it).
var timeoutUnit = time.Minute

func capCtx(ctx context.Context, sc Scenario) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, time.Duration(sc.TimeoutMinutes)*timeoutUnit)
}

// cleanupCtx survives cancellation of ctx (cleanup after timeout/interrupt).
func cleanupCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
}

// ctxOutcome classifies a run whose context ended: an interrupted parent is
// an error, the scenario's own deadline is a timeout.
func ctxOutcome(parent, run context.Context, sc Scenario) (Outcome, string, bool) {
	if parent.Err() != nil {
		return OutcomeError, "interrupted", true
	}
	if errors.Is(run.Err(), context.DeadlineExceeded) {
		return OutcomeTimeout, fmt.Sprintf("safety cap of %d minutes reached", sc.TimeoutMinutes), true
	}
	return "", "", false
}

func newRecord(sc Scenario, m ModelSpec, rep int) RunRecord {
	return RunRecord{Scenario: sc.ID, Model: m.Name, Rep: rep, StartedAt: time.Now()}
}

// finishRecord stamps the end time and wall time.
func finishRecord(rec *RunRecord) {
	rec.EndedAt = time.Now()
	rec.Metrics.WallSeconds = rec.EndedAt.Sub(rec.StartedAt).Seconds()
}

// textFromEvents concatenates SSE `text` chunks.
func textFromEvents(events []Event) string {
	var b strings.Builder
	for _, ev := range events {
		if ev.Type == "text" {
			s, _ := ev.Data["text"].(string)
			b.WriteString(s)
		}
	}
	return b.String()
}

// evalChecks returns the failed deterministic checks (empty when all pass).
func evalChecks(sc Scenario, detail *Detail, metrics Metrics, finalText string) []string {
	calls := callsFromDetail(detail)
	var failed []string
	for _, c := range sc.Checks {
		var ok bool
		switch c.Type {
		case CheckContains:
			ok = strings.Contains(strings.ToLower(finalText), strings.ToLower(c.Value))
		case CheckToolUsed:
			ok = false
			for _, name := range strings.Split(c.Value, "|") {
				name = strings.TrimSpace(name)
				if name == "" {
					continue
				}
				if metrics.ToolCounts[name] > 0 {
					ok = true
				}
				for _, call := range calls {
					if n, _ := effective(call); n == name {
						ok = true
					}
				}
			}
		case CheckFileExists:
			ok = false
			if detail != nil {
				for _, a := range detail.Artifacts {
					if strings.HasSuffix(a.Path, c.Value) {
						ok = true
					}
				}
			}
			for _, call := range calls {
				n, args := effective(call)
				if n == "write_file" || n == "edit_file" {
					if p, _ := args["path"].(string); p != "" && strings.HasSuffix(p, c.Value) {
						ok = true
					}
				}
			}
		default:
			continue
		}
		if !ok {
			failed = append(failed, fmt.Sprintf("%s %q", c.Type, c.Value))
		}
	}
	return failed
}

// recheckFilesInWorkspace drops file_exists failures for files that exist in
// the session workspace. Only the directories the scenario names are listed
// (paths under /workspace in the message), plus /workspace itself.
func recheckFilesInWorkspace(ctx context.Context, sc Scenario, failed []string, list func(context.Context, string) ([]FileEntry, error)) []string {
	dirs := map[string]bool{"/workspace": true}
	for _, m := range workspacePathRE.FindAllString(sc.Message, -1) {
		dirs[path.Dir(strings.TrimRight(m, ".,;:)"))] = true
	}
	var files []string
	for d := range dirs {
		entries, err := list(ctx, d)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir {
				files = append(files, e.Path)
			}
		}
	}
	var out []string
	for _, f := range failed {
		keep := true
		for _, c := range sc.Checks {
			if c.Type != CheckFileExists || f != fmt.Sprintf("%s %q", c.Type, c.Value) {
				continue
			}
			for _, p := range files {
				if strings.HasSuffix(p, c.Value) {
					keep = false
				}
			}
		}
		if keep {
			out = append(out, f)
		}
	}
	return out
}

// workspacePathRE finds /workspace paths in a scenario message.
var workspacePathRE = regexp.MustCompile(`/workspace/[^\s"'` + "`" + `]+`)

// transcriptFor is what the judge sees.
func transcriptFor(sc Scenario, detail *Detail, final string) string {
	var b strings.Builder
	b.WriteString("User request:\n")
	if sc.Surface == SurfaceBot {
		b.WriteString("Bot name: " + sc.BotName + "\n")
	}
	b.WriteString(sc.Message)
	b.WriteString("\n\nTool calls:\n")
	calls := callsFromDetail(detail)
	if len(calls) == 0 {
		b.WriteString("(none)\n")
	}
	for i, c := range calls {
		if i == 60 {
			fmt.Fprintf(&b, "... %d more\n", len(calls)-60)
			break
		}
		args, _ := json.Marshal(c.Args)
		fmt.Fprintf(&b, "- %s(%s)\n", c.Name, clip(string(args), 200))
	}
	if detail != nil {
		for _, m := range detail.Messages {
			if m.Type != "subtask_execution" {
				continue
			}
			b.WriteString("\nDelegated sub-tasks (their own tool calls ran inside sub-agents and are not listed above):\n")
			for _, t := range m.Tasks {
				fmt.Fprintf(&b, "- task %q: %s\n", t.Name, clip(t.Description, 300))
			}
			for _, e := range m.Events {
				if e.Type == "task_text" && e.Text != "" {
					fmt.Fprintf(&b, "  result of %q: %s\n", e.TaskName, clip(e.Text, 600))
				}
				if e.Type == "task_failed" {
					fmt.Fprintf(&b, "  %q failed: %s\n", e.TaskName, clip(e.Error, 200))
				}
			}
		}
	}
	b.WriteString("\nFinal answer:\n")
	b.WriteString(clip(final, 8000))
	return b.String()
}

// verdictOutcome maps a judge verdict to an outcome.
func verdictOutcome(v Verdict, passScore float64) Outcome {
	switch v.Verdict {
	case string(OutcomeGaveUp):
		return OutcomeGaveUp
	case string(OutcomeAskedUser):
		return OutcomeAskedUser
	}
	if v.Score >= passScore {
		return OutcomePass
	}
	return OutcomeFail
}

// judgeInto scores transcript and stores the verdict in rec. When
// setOutcome is true the verdict decides the outcome (and a judge error is
// an OutcomeError); otherwise only the judge fields are filled.
func judgeInto(ctx context.Context, env *Env, sc Scenario, transcript string, rec *RunRecord, setOutcome bool) {
	v, err := env.Judge.Score(ctx, sc, transcript)
	if err != nil {
		rec.JudgeNotes = "judge error: " + err.Error()
		if setOutcome {
			rec.Outcome, rec.Reason = OutcomeError, "judge: "+err.Error()
		}
		return
	}
	score := v.Score
	rec.JudgeScore, rec.JudgeVerdict, rec.JudgeNotes = &score, v.Verdict, v.Notes
	if setOutcome {
		rec.Outcome = verdictOutcome(v, sc.PassScore)
		if rec.Outcome != OutcomePass {
			rec.Reason = fmt.Sprintf("judge: %s (score %.2f) %s", v.Verdict, v.Score, v.Notes)
		}
	}
}

// runChat runs a Chat scenario in a fresh pinned session.
func runChat(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rep int) (rec RunRecord) {
	rec = newRecord(sc, m, rep)
	defer finishRecord(&rec)
	rctx, cancel := capCtx(ctx, sc)
	defer cancel()

	req := ChatRequest{Message: sc.Message, Provider: m.Provider, Model: m.Model, AutoApprove: true}
	if env.HintMode {
		req.SystemContext = hintContext(sc)
	}
	res, err := env.Client.Chat(rctx, req, nil)
	end := time.Now()
	rec.SessionID = res.SessionID
	var detail *Detail
	if rec.SessionID != "" {
		dctx, dcancel := cleanupCtx(ctx)
		detail, _ = env.Client.SessionDetail(dctx, rec.SessionID, appChat)
		dcancel()
		if !env.Keep {
			defer func() {
				cctx, ccancel := cleanupCtx(ctx)
				defer ccancel()
				if err := env.Client.DeleteSession(cctx, rec.SessionID, appChat); err != nil {
					env.logf("delete session %s: %v", rec.SessionID, err)
				}
			}()
		}
	}
	final := detail.FinalText()
	if final == "" {
		final = textFromEvents(res.Events)
	}
	rec.FinalText = final
	rec.Metrics = FromChat(res.Events, detail, rec.StartedAt, end)
	if rec.SessionID != "" {
		rec.Behavior = collectBehavior(ctx, env, sc, []labeledSession{{"main", rec.SessionID, detail}})
		rec.Behavior.Compactions = map[string]int{"main": rec.Metrics.Compactions}
	}
	// Runs after the outcome is set (named result), before the session is deleted.
	defer func() { analyzeInto(ctx, env, sc, m, &rec) }()

	if err != nil {
		if o, reason, ok := ctxOutcome(ctx, rctx, sc); ok {
			rec.Outcome, rec.Reason = o, reason
		} else {
			rec.Outcome, rec.Reason = OutcomeError, err.Error()
		}
		return rec
	}
	switch {
	case res.Err != "":
		rec.Outcome, rec.Reason = OutcomeError, res.Err
		return rec
	case res.Blocked:
		rec.Outcome, rec.Reason = OutcomeAskedUser, "turn ended waiting for the user (approval or question)"
		return rec
	}
	failed := evalChecks(sc, detail, rec.Metrics, final)
	if len(failed) > 0 && rec.SessionID != "" {
		// A file written by a script through shell_command is neither a
		// write_file call nor a published artifact; look in the workspace
		// before counting it missing (session files are deleted after this).
		wctx, wcancel := cleanupCtx(ctx)
		failed = recheckFilesInWorkspace(wctx, sc, failed, func(ctx context.Context, dir string) ([]FileEntry, error) {
			return env.Client.ListFiles(ctx, rec.SessionID, dir)
		})
		wcancel()
	}
	if len(failed) > 0 {
		rec.Outcome, rec.Reason = OutcomeFail, "failed checks: "+strings.Join(failed, ", ")
		return rec
	}
	rec.Outcome = OutcomePass
	if sc.Rubric != "" && env.Judge != nil {
		judgeInto(ctx, env, sc, transcriptFor(sc, detail, final), &rec, true)
	}
	return rec
}

// hintContext is the chat system context of a hint rerun.
func hintContext(sc Scenario) string {
	if len(sc.Hints) == 0 {
		return ""
	}
	return "Hint for this task: " + strings.Join(sc.Hints, " ")
}

// labeledSession is one session of a run and its trace label.
type labeledSession struct {
	Label  string
	ID     string
	Detail *Detail // fallback source when the trace endpoint fails
}

// collectBehavior fetches every session's trace (falling back to the
// session detail) and probes the merged steps.
func collectBehavior(ctx context.Context, env *Env, sc Scenario, sessions []labeledSession) *Behavior {
	var groups [][]Step
	for _, s := range sessions {
		if s.ID == "" {
			continue
		}
		tctx, cancel := cleanupCtx(ctx)
		evs, err := env.Client.Trace(tctx, s.ID)
		cancel()
		if err == nil && len(evs) > 0 {
			groups = append(groups, StepsFromTrace(s.Label, evs))
			continue
		}
		groups = append(groups, stepsFromDetail(s.Label, s.Detail))
	}
	b := Probe(sc, MergeSteps(groups...))
	return &b
}

// stepsFromDetail builds steps from a session detail (no timestamps).
func stepsFromDetail(label string, d *Detail) []Step {
	var steps []Step
	for _, c := range callsFromDetail(d) {
		name, args := effective(c)
		full := compactJSON(args)
		errStr := traceResultError(c.Result)
		steps = append(steps, Step{Session: label, Tool: name, Args: clip(full, clipArgs), OK: errStr == "",
			Error: clip(errStr, clipArgs), Result: clip(compactJSON(c.Result), clipArgs),
			rawArgs: args, fullArgs: full, unchanged: unchangedResult(c.Result), invalid: name != "shell_command" && isInvalidResult(c.Result)})
	}
	if d != nil {
		for _, m := range d.Messages {
			if (m.Type == "agent" || m.Type == "model") && strings.Contains(m.Content, astonishFence) {
				steps = append(steps, Step{Session: label, Tool: "text", Args: markerAstonishApp, OK: true})
			}
		}
	}
	return steps
}
