package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/model"
	"google.golang.org/genai"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud process runs (Factory mode).
//
// A run carries one request through a process pack (pkg/process): the pack
// declares the team (roles), the kinds of work items, the rules and the
// Orchestrator's playbook. The Orchestrator is an agent turn in the session
// the user opened (the main session); it acts only through the rule-checked
// tools in code_process_tools.go. Each role works in its own hidden,
// persistent session (code_process_roles.go). The driver below starts role
// turns for pending handoffs, applies their reports and wakes the
// Orchestrator when there is something to decide. The run lives on the
// session binding: every change is a compare-and-set write, and a lease
// stops two API pods from driving the same run. Every turn runs with the
// context of the live user request that started, continued or resumed it.
// HTTP handlers and the view are in code_process_http.go.

const (
	codeProcessRequestMax  = 8 << 10
	codeProcessInputMax    = 4 << 10
	codeProcessInboxMax    = 20
	codeProcessHistoryMax  = 10
	codeProcessOrchTurnMax = 100
	// codeProcessRunOrchTurnMax caps Orchestrator turns over the whole run
	// (persisted), across driver passes and restarts.
	codeProcessRunOrchTurnMax = 400
	// codeProcessStuckNotices is how many driver passes in a row may find
	// pending handoffs that cannot start before the run waits for the user.
	codeProcessStuckNotices = 3
)

var (
	// codeProcessLeaseTTL / codeProcessLeaseRenew are vars for tests.
	codeProcessLeaseTTL   = 60 * time.Second
	codeProcessLeaseRenew = 20 * time.Second
	// codeProcessBusyWait / codeProcessBusyTries bound the wait for a
	// running user turn before an Orchestrator turn gives up.
	codeProcessBusyWait  = 5 * time.Second
	codeProcessBusyTries = 12
	// codeScriptedStageDelay gives pause and parallelism checks a window
	// per scripted turn.
	codeScriptedStageDelay = time.Second
	// codeRunTurn runs a server-started turn (tests swap it; set in init
	// to break the StudioChatHandler initialization cycle).
	codeRunTurn func(codeTurnContext, codeTurnSpec) codeTurnResult
	// codeClassifyRequest classifies a request against a pack (tests swap it).
	codeClassifyRequest = classifyCodeRequest
	// codePackSource resolves pack ids (tests swap it).
	codePackSource = defaultCodePackSource
)

func init() { codeRunTurn = runCodeTurn }

// codeProcessOwner identifies this API process as a lease holder.
var codeProcessOwner = func() string {
	host, _ := os.Hostname()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return host + ":" + hex.EncodeToString(b)
}()

// codeProcessScripted reports whether scripted turns may be used. Both
// switches are honoured only together with test routes.
func codeProcessScripted(requested bool) (bool, error) {
	if !codeTestRoutesEnabled() {
		if requested {
			return false, errors.New("scripted runs require test routes")
		}
		return false, nil
	}
	return requested || os.Getenv("ASTONISH_CODE_PROCESS_SCRIPTED") == "1", nil
}

// --- pack source -------------------------------------------------------------

// defaultCodePackSource is the built-in packs, preceded (test routes only)
// by the packs in ASTONISH_CODE_PROCESS_EXTRA_PACKS.
func defaultCodePackSource() process.PackSource {
	var src process.ChainSource
	if codeTestRoutesEnabled() {
		if dir := strings.TrimSpace(os.Getenv("ASTONISH_CODE_PROCESS_EXTRA_PACKS")); dir != "" {
			src = append(src, codeDirPackSource{dir: dir})
		}
	}
	return append(src, process.BuiltinSource{})
}

var codePackIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// codeDirPackSource reads <dir>/<id>.yaml (test-only extra packs).
type codeDirPackSource struct{ dir string }

func (s codeDirPackSource) Pack(_ context.Context, id string) (*process.Pack, error) {
	if !codePackIDRe.MatchString(id) {
		return nil, fmt.Errorf("%w %q", process.ErrUnknownPack, id)
	}
	data, err := os.ReadFile(filepath.Join(s.dir, id+".yaml")) // #nosec G304 -- test-only dir, id validated
	if err != nil {
		return nil, fmt.Errorf("%w %q", process.ErrUnknownPack, id)
	}
	return process.ParsePack(data)
}

func (s codeDirPackSource) List(ctx context.Context) ([]process.PackInfo, error) {
	entries, _ := os.ReadDir(s.dir)
	var out []process.PackInfo
	for _, e := range entries {
		id := strings.TrimSuffix(e.Name(), ".yaml")
		if id == e.Name() {
			continue
		}
		if p, err := s.Pack(ctx, id); err == nil {
			out = append(out, process.InfoOf(p))
		}
	}
	return out, nil
}

// --- record helpers ---------------------------------------------------------

// codeDecodeRun decodes the current run. Legacy (pre-v2) runs are history
// only and read as no current run.
func codeDecodeRun(rec *store.CodeProcessRecord) (*process.Run, error) {
	if rec == nil || len(rec.Run) == 0 || string(rec.Run) == "null" {
		return nil, nil
	}
	run, err := process.DecodeRun(rec.Run)
	if errors.Is(err, process.ErrLegacyRun) {
		return nil, nil
	}
	return run, err
}

func codeSaveRun(ctx context.Context, ps store.CodeProjectStore, sessionID string, rec *store.CodeProcessRecord, run *process.Run) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	next := *rec
	next.Run = raw
	rev, err := ps.CASProcess(ctx, sessionID, rec.Rev, next)
	if err != nil {
		return err
	}
	next.Rev = rev
	*rec = next
	return nil
}

// codeUpdateRun reloads the record and applies fn until the CAS write wins.
// fn returns false to skip the write.
func codeUpdateRun(ctx context.Context, ps store.CodeProjectStore, sessionID string, fn func(*process.Run) (bool, error)) (*process.Run, *store.CodeProcessRecord, error) {
	for i := 0; i < 16; i++ {
		rec, err := ps.GetProcess(ctx, sessionID)
		if err != nil {
			return nil, nil, err
		}
		if rec == nil {
			return nil, nil, nil
		}
		run, err := codeDecodeRun(rec)
		if err != nil || run == nil {
			return run, rec, err
		}
		write, err := fn(run)
		if err != nil || !write {
			return run, rec, err
		}
		run.UpdatedAt = time.Now()
		if err := codeSaveRun(ctx, ps, sessionID, rec, run); errors.Is(err, store.ErrCodeProcessConflict) {
			continue
		} else if err != nil {
			return nil, nil, err
		}
		return run, rec, nil
	}
	return nil, nil, store.ErrCodeProcessConflict
}

// codeLoadRun reads the current run (nil when none).
func codeLoadRun(ctx context.Context, ps store.CodeProjectStore, sessionID string) (*process.Run, *store.CodeProcessRecord, error) {
	if ps == nil {
		return nil, nil, nil
	}
	rec, err := ps.GetProcess(ctx, sessionID)
	if err != nil || rec == nil {
		return nil, rec, err
	}
	run, err := codeDecodeRun(rec)
	return run, rec, err
}

// codeLeaseLive reports whether a running run's driver still holds a lease.
func codeLeaseLive(rec *store.CodeProcessRecord, now time.Time) bool {
	return rec != nil && rec.LeaseOwner != "" && rec.LeaseUntil != nil && rec.LeaseUntil.After(now)
}

// --- environment -------------------------------------------------------------

// codeProcessEnv is everything a driver needs for one main session. Real
// envs are built from a turn context; tests build them directly.
type codeProcessEnv struct {
	ps        store.CodeProjectStore
	sessionID string
	project   *store.CodeProject // nil for a standalone session
	// read/write/appendLine access workspace-relative files.
	read       func(ctx context.Context, rel string) (string, bool)
	write      func(ctx context.Context, rel, content string) error
	appendLine func(ctx context.Context, rel, line string) error
	turn       func(spec codeTurnSpec) codeTurnResult
	deliver    func(ctx context.Context, run *process.Run) (prURL string, err error)
	// roleSession returns the role's hidden session, creating it when
	// existing is empty or gone.
	roleSession func(role *process.RoleSpec, existing string) (string, error)
	// persist appends a user or model text message to a session.
	persist func(ctx context.Context, sessionID, role, text string)
}

func codeExecScript(ctx context.Context, backend sandbox.Backend, sessionID, script string) (string, int, error) {
	res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-lc", script}})
	if err != nil {
		return "", -1, err
	}
	if res == nil {
		return "", -1, errors.New("no exec result")
	}
	return string(res.Stdout) + string(res.Stderr), res.ExitCode, nil
}

// codeRunSessionIDs lists the main session and every role session of run.
func codeRunSessionIDs(mainID string, run *process.Run) []string {
	ids := []string{mainID}
	if run != nil {
		for _, rs := range run.Roles {
			if rs != nil && rs.SessionID != "" {
				ids = append(ids, rs.SessionID)
			}
		}
	}
	return ids
}

// codeStopRunners stops the main session's and every role session's runner.
func codeStopRunners(mainID string, run *process.Run) {
	for _, id := range codeRunSessionIDs(mainID, run) {
		if runner := getChatRunnerRegistry().Get(id); runner != nil && !runner.IsDone() {
			runner.Stop()
		}
	}
}

// codeProcessEnvFor builds the real env from a turn context.
func codeProcessEnvFor(tc codeTurnContext, sessionID string) (*codeProcessEnv, error) {
	r := tc.request(http.MethodGet, "/api/code/sessions/"+sessionID+"/process")
	ps := codeProjectStore(r)
	if ps == nil {
		return nil, errors.New("process runs need the team store")
	}
	pool, err := codeSandboxPoolCtx(tc.ctx)
	if err != nil {
		return nil, err
	}
	codeBindScope(r, pool, sessionID)
	backend := pool.GetBackend()
	ws := codeWorkspace(pool)
	env := &codeProcessEnv{ps: ps, sessionID: sessionID, project: codeBoundProject(r, sessionID)}
	abs := func(rel string) string { return strings.TrimRight(ws, "/") + "/" + strings.TrimLeft(rel, "/") }
	env.read = func(ctx context.Context, rel string) (string, bool) {
		out, code, err := codeExecScript(ctx, backend, sessionID, "f="+shellQuote(abs(rel))+`; [ -f "$f" ] || exit 3; head -c 65536 "$f"`)
		if err != nil || code != 0 {
			return "", false
		}
		return out, true
	}
	env.write = func(ctx context.Context, rel, content string) error {
		f := abs(rel)
		dir := f[:strings.LastIndex(f, "/")]
		out, code, err := codeExecScript(ctx, backend, sessionID, "mkdir -p "+shellQuote(dir)+" && printf '%s' "+shellQuote(content)+" > "+shellQuote(f))
		if err == nil && code != 0 {
			err = fmt.Errorf("write %s: %s", rel, strings.TrimSpace(out))
		}
		return err
	}
	env.appendLine = func(ctx context.Context, rel, line string) error {
		out, code, err := codeExecScript(ctx, backend, sessionID, "printf '%s\\n' "+shellQuote(line)+" >> "+shellQuote(abs(rel)))
		if err == nil && code != 0 {
			err = fmt.Errorf("append %s: %s", rel, strings.TrimSpace(out))
		}
		return err
	}
	env.turn = func(spec codeTurnSpec) codeTurnResult { return codeRunTurn(tc, spec) }
	env.roleSession = func(role *process.RoleSpec, existing string) (string, error) {
		return codeEnsureRoleSession(r, sessionID, role, existing)
	}
	env.persist = func(ctx context.Context, sid, role, text string) {
		svc, _ := codeSessionServices(r)
		persistSessionMessage(ctx, svc, effectiveUserID(r), sid, role, text, codeTurnAppName)
	}
	env.deliver = func(ctx context.Context, run *process.Run) (string, error) {
		if env.project == nil {
			return "", nil // standalone: delivered in the sandbox
		}
		return codeDeliverPR(ctx, r, backend, ws, sessionID, env.project, run)
	}
	return env, nil
}

// codeDeliverPR commits the run's work on its branch and opens (or reuses)
// the pull request through the same code as POST /git/pr.
func codeDeliverPR(ctx context.Context, r *http.Request, backend sandbox.Backend, ws, sessionID string, p *store.CodeProject, run *process.Run) (string, error) {
	if p.CloneURL == "" || p.RepoOwner == "" || p.RepoName == "" {
		return "", errors.New("the project has no GitHub repository")
	}
	token, err := codeProjectToken(r, p)
	if err != nil || token == "" {
		return "", errCodeGitHubHostNotConnected(codeProjectGitHost(p))
	}
	t := codeSyncTarget{backend: backend, ws: ws, sessionID: sessionID, project: p, token: token}
	unlock := codeSyncLock(sessionID)
	defer unlock()
	if err := t.link(ctx); err != nil {
		return "", err
	}
	title := codeRunTitle(run)
	commit := "cd " + shellQuote(ws) + " && git add -A && (git diff --cached --quiet || git commit -q -m " + shellQuote(title) + ")"
	if out, errOut, code, err := t.exec(ctx, commit); err != nil || code != 0 {
		if err == nil {
			err = fmt.Errorf("commit: %s", strings.TrimSpace(out+errOut))
		}
		return "", err
	}
	pr, err := t.createPR(ctx, CodeGitPRRequest{Title: title, Body: codeRunPRBody(run)})
	if err != nil {
		return "", err
	}
	return pr.URL, nil
}

func codeRunPRBody(run *process.Run) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nDelivered by a %s process run.\n", strings.TrimSpace(run.Request), run.Pack.Name)
	if s := strings.TrimSpace(run.DeliverSummary); s != "" {
		fmt.Fprintf(&b, "\n%s\n", s)
	}
	if docs := codeRunDocs(run); len(docs) > 0 {
		fmt.Fprintf(&b, "\nDocuments in `%s/`:\n", run.FeatureDir)
		for _, d := range docs {
			fmt.Fprintf(&b, "- `%s/%s`\n", run.FeatureDir, d)
		}
	}
	b.WriteString("\nWork items:\n")
	for _, it := range run.Items {
		if it.Status == process.ItemDone {
			fmt.Fprintf(&b, "- %s %s: %s\n", it.ID, run.Pack.KindLabel(it.Kind), it.Title)
		}
	}
	return b.String()
}

// codeRunDocs lists the documents the run's items recorded, in order.
func codeRunDocs(run *process.Run) []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range run.Items {
		for _, d := range it.Docs {
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return out
}

func codeRunTitle(run *process.Run) string {
	first := strings.TrimSpace(strings.SplitN(strings.TrimSpace(run.Request), "\n", 2)[0])
	title := run.Feature + ": " + first
	if r := []rune(title); len(r) > 200 {
		title = string(r[:200])
	}
	return title
}

// --- driver ------------------------------------------------------------------

// In-process driver registry: at most one driver goroutine per session in
// this process. A start while one is active asks it to run once more after
// it stops (so a resume racing a driver's exit is never lost).
var (
	codeDriversMu sync.Mutex
	codeDrivers   = map[string]*codeDriverSlot{}
)

type codeDriverSlot struct {
	again bool
	tc    codeTurnContext
}

// codeDriveProcess drives the session's run until it rests, stops or is
// delivered. It must only be started with a live user request's context.
func codeDriveProcess(tc codeTurnContext, sessionID string) {
	codeDriversMu.Lock()
	if slot, ok := codeDrivers[sessionID]; ok {
		slot.again, slot.tc = true, tc
		codeDriversMu.Unlock()
		return
	}
	slot := &codeDriverSlot{}
	codeDrivers[sessionID] = slot
	codeDriversMu.Unlock()
	for {
		if env, err := codeProcessEnvFor(tc, sessionID); err != nil {
			slog.Warn("code process: driver env", "session", sessionID, "error", err)
		} else {
			env.drive(tc.ctx)
		}
		codeDriversMu.Lock()
		if slot.again {
			slot.again, tc = false, slot.tc
			codeDriversMu.Unlock()
			continue
		}
		delete(codeDrivers, sessionID)
		codeDriversMu.Unlock()
		return
	}
}

// codeStartDriver takes the lease for this process (so the run reads as
// running at once) and starts the driver with this request's context.
func codeStartDriver(r *http.Request, sessionID string) {
	ps := codeProjectStore(r)
	if ps == nil {
		return
	}
	if err := ps.AcquireProcessLease(r.Context(), sessionID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)); err != nil {
		return // another pod drives the run
	}
	go codeDriveProcess(newCodeTurnContext(r), sessionID)
}

func (e *codeProcessEnv) drive(parent context.Context) {
	if err := e.ps.AcquireProcessLease(parent, e.sessionID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)); err != nil {
		return // another driver holds the run
	}
	// The pass stops as soon as the lease is lost (another pod took it) or
	// cannot be renewed before it would expire, so two drivers never start
	// turns for one run.
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(codeProcessLeaseRenew)
		defer t.Stop()
		held := time.Now()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				err := e.ps.AcquireProcessLease(ctx, e.sessionID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL))
				switch {
				case err == nil:
					held = time.Now()
				case errors.Is(err, store.ErrCodeProcessLeased):
					slog.Warn("code process: lease taken over; stopping", "session", e.sessionID)
					cancel()
					return
				case time.Since(held)+codeProcessLeaseRenew >= codeProcessLeaseTTL:
					slog.Warn("code process: lease renewal failing; stopping", "session", e.sessionID, "error", err)
					cancel()
					return
				}
			}
		}
	}()
	results := make(chan string, 64)
	inFlight := 0
	defer func() {
		for ; inFlight > 0; inFlight-- {
			<-results
		}
		close(stop)
		_ = e.ps.ReleaseProcessLease(context.WithoutCancel(parent), e.sessionID, codeProcessOwner)
	}()
	defer func() {
		if p := recover(); p != nil {
			slog.Error("code process: driver panic", "session", e.sessionID, "panic", fmt.Sprint(p))
			_, _, _ = codeUpdateRun(context.WithoutCancel(ctx), e.ps, e.sessionID, func(run *process.Run) (bool, error) {
				return run.Interrupt() == nil, nil
			})
		}
	}()
	// Handoffs left running by a driver that died re-run.
	_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(run *process.Run) (bool, error) {
		return run.Status == process.RunRunning && run.Recover(), nil
	})
	orchTurns, stuck := 0, 0
	for {
		run, _, err := codeLoadRun(ctx, e.ps, e.sessionID)
		if err != nil || run == nil || run.Status != process.RunRunning {
			return
		}
		// Start every pending handoff the rules allow now.
		for _, h := range run.PendingHandoffs() {
			if e.startHandoff(ctx, h.ID, results) {
				inFlight++
				stuck = 0
			}
		}
		if inFlight > 0 {
			select {
			case <-results:
				inFlight--
			case <-ctx.Done():
				return
			}
			continue
		}
		run, _, err = codeLoadRun(ctx, e.ps, e.sessionID)
		if err != nil || run == nil || run.Status != process.RunRunning {
			return
		}
		if run.DeliverRequested {
			e.doDeliver(ctx)
			continue
		}
		if len(run.PendingHandoffs()) > 0 && !codeOrchestratorDue(run) {
			// Pending but not startable with nothing running: tell the
			// Orchestrator rather than spin, and after a few tries wait for
			// the user instead of spending more turns.
			stuck++
			if stuck > codeProcessStuckNotices {
				_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
					cur.Notices = append(cur.Notices, "Handoffs still cannot start; waiting for the user.")
					return cur.WaitUser() == nil, nil
				})
				return
			}
			_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
				cur.Notices = append(cur.Notices, "Some handoffs could not start; check the board.")
				return true, nil
			})
			continue
		}
		if !codeOrchestratorDue(run) {
			_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
				if cur.Status != process.RunRunning || codeOrchestratorDue(cur) || len(cur.PendingHandoffs()) > 0 {
					return false, nil
				}
				cur.Rest(time.Now())
				return true, nil
			})
			if cur, _, _ := codeLoadRun(ctx, e.ps, e.sessionID); cur != nil && cur.Status == process.RunRunning {
				continue
			}
			return
		}
		if orchTurns >= codeProcessOrchTurnMax || run.OrchTurns >= codeProcessRunOrchTurnMax {
			_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
				return cur.Fail("the Orchestrator took too many turns without finishing", time.Now()) == nil, nil
			})
			return
		}
		orchTurns++
		if !e.orchestratorTurn(ctx, run) {
			return
		}
	}
}

// codeOrchestratorDue reports whether the Orchestrator has something new.
func codeOrchestratorDue(run *process.Run) bool {
	return run.OrchPending || len(run.UnseenResults()) > 0 || len(run.Inbox) > 0 || len(run.Notices) > 0
}

// startHandoff marks a pending handoff running and starts its role turn.
func (e *codeProcessEnv) startHandoff(ctx context.Context, id string, results chan<- string) bool {
	attempt, epoch := 0, 0
	run, _, err := codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
		attempt = 0
		if cur.Status != process.RunRunning || cur.StartHandoff(id, time.Now()) != nil {
			return false, nil
		}
		attempt, epoch = cur.Handoff(id).Attempt, cur.Epoch
		return true, nil
	})
	if err != nil || run == nil || attempt == 0 {
		return false
	}
	go func() {
		defer func() {
			if p := recover(); p != nil {
				slog.Error("code process: role turn panic", "session", e.sessionID, "handoff", id, "panic", fmt.Sprint(p))
				// Never leave the handoff running: fail it so the
				// Orchestrator hears about it.
				e.finishHandoff(context.WithoutCancel(ctx), id, run.Handoff(id).Role, attempt, epoch, "the role turn crashed", process.Usage{}, nil)
			}
			results <- id
		}()
		e.runRole(ctx, run, id, attempt, epoch)
	}()
	return true
}

// runRole runs one role turn for a handoff and finishes the handoff.
func (e *codeProcessEnv) runRole(ctx context.Context, run *process.Run, id string, attempt, epoch int) {
	h := run.Handoff(id)
	role := run.Pack.Role(h.Role)
	finish := func(reason string, usage process.Usage, rep *process.Report) {
		e.finishHandoff(ctx, id, h.Role, attempt, epoch, reason, usage, rep)
	}
	if role == nil {
		finish("unknown role "+string(h.Role), process.Usage{}, nil)
		return
	}
	existing := ""
	if rs := run.Roles[h.Role]; rs != nil {
		existing = rs.SessionID
	}
	sid, err := e.roleSession(role, existing)
	if err != nil {
		finish("could not open the "+role.Name+" session: "+err.Error(), process.Usage{}, nil)
		return
	}
	if sid != existing {
		_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
			rs := cur.Role(h.Role)
			if rs == nil || rs.SessionID == sid {
				return false, nil
			}
			rs.SessionID = sid
			return true, nil
		})
	}
	msg := codeHandoffMessage(run, h)
	if run.Scripted {
		rep, err := e.scriptedRole(ctx, run, h, sid, msg)
		reason := ""
		if err != nil {
			reason = err.Error()
		}
		finish(reason, process.Usage{}, rep)
		return
	}
	spec := codeTurnSpec{
		SessionID: sid, MainSessionID: e.sessionID, Role: h.Role, Handoff: id, Attempt: attempt,
		Message: msg, Kind: codeTurnNormal, SystemContext: codeRoleSystemContext(run, role), Model: role.Model,
	}
	turn := e.turn(spec)
	reason := ""
	if turn.Err != nil {
		reason = "the " + role.Name + " turn failed: " + turn.Err.Error()
	}
	finish(reason, turn.Usage, nil)
}

// finishHandoff ends a running handoff attempt: the submitted (or given)
// report is applied, or the handoff fails with reason. A report that cannot
// be applied fails the handoff instead of leaving it running.
func (e *codeProcessEnv) finishHandoff(ctx context.Context, id string, roleID process.RoleID, attempt, epoch int, reason string, usage process.Usage, rep *process.Report) {
	_, _, err := codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
		if cur.Epoch != epoch {
			return false, nil
		}
		ch := cur.Handoff(id)
		if ch == nil || ch.Status != process.HandoffRunning || ch.Attempt != attempt {
			return false, nil
		}
		why := reason
		if rep != nil && why == "" {
			if err := cur.SubmitReport(id, attempt, *rep); err != nil {
				why = "invalid report: " + err.Error()
			}
		}
		before, _ := json.Marshal(cur)
		if _, err := cur.FinishHandoff(id, attempt, why, time.Now()); err != nil {
			// The report could not be applied (e.g. a finding the pack
			// cannot turn into an item): drop any partial change and fail
			// the attempt instead.
			if restored, derr := process.DecodeRun(before); derr == nil {
				*cur = *restored
			}
			ch = cur.Handoff(id)
			if ch == nil || ch.Status != process.HandoffRunning {
				return false, nil
			}
			if ferr := cur.FailHandoff(id, "the report could not be applied: "+err.Error(), time.Now()); ferr != nil {
				return false, nil
			}
		}
		cur.AddUsage(roleID, usage)
		return true, nil
	})
	if err != nil {
		slog.Error("code process: finish handoff", "session", e.sessionID, "handoff", id, "error", err)
	}
}

func (e *codeProcessEnv) doDeliver(ctx context.Context) {
	run, _, err := codeLoadRun(ctx, e.ps, e.sessionID)
	if err != nil || run == nil {
		return
	}
	url, derr := e.deliver(ctx, run)
	_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
		if cur.Status != process.RunRunning || !cur.DeliverRequested {
			return false, nil
		}
		if derr != nil {
			cur.DeliverRequested = false
			cur.Notices = append(cur.Notices, "Delivery failed: "+derr.Error())
			return true, nil
		}
		return cur.MarkDelivered(url, time.Now()) == nil, nil
	})
}

// orchestratorTurn runs one Orchestrator turn about everything new. It
// returns false when the driver should stop.
func (e *codeProcessEnv) orchestratorTurn(ctx context.Context, run *process.Run) bool {
	var seen []string
	for _, h := range run.UnseenResults() {
		seen = append(seen, h.ID)
	}
	inbox, notices, first := len(run.Inbox), len(run.Notices), run.OrchPending
	msg := codeOrchestratorMessage(run)
	epoch := run.Epoch
	_, _, _ = codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
		if cur.Epoch != epoch {
			return false, nil
		}
		cur.MarkSeen(seen)
		cur.Inbox = append([]string(nil), cur.Inbox[min(inbox, len(cur.Inbox)):]...)
		cur.Notices = append([]string(nil), cur.Notices[min(notices, len(cur.Notices)):]...)
		if first {
			cur.OrchPending = false
		}
		cur.OrchTurns++
		return true, nil
	})
	var turn codeTurnResult
	if run.Scripted {
		turn = e.scriptedOrchestrator(ctx, msg)
	} else {
		spec := codeTurnSpec{SessionID: e.sessionID, MainSessionID: e.sessionID, Message: msg, Kind: codeTurnNormal}
		for try := 0; ; try++ {
			turn = e.turn(spec)
			if !errors.Is(turn.Err, errCodeTurnBusy) || try >= codeProcessBusyTries {
				break
			}
			select {
			case <-ctx.Done():
				return false
			case <-time.After(codeProcessBusyWait):
			}
		}
	}
	cur, _, err := codeUpdateRun(ctx, e.ps, e.sessionID, func(cur *process.Run) (bool, error) {
		cur.AddUsage("", turn.Usage)
		if turn.Err != nil && cur.Status == process.RunRunning && cur.Epoch == epoch {
			cur.Error = "Orchestrator turn failed: " + turn.Err.Error()
			cur.Rest(time.Now())
		}
		return true, nil
	})
	return err == nil && cur != nil && cur.Status == process.RunRunning
}

// --- prompts -----------------------------------------------------------------

// codeOrchestratorSystemContext is the Orchestrator's per-turn contract,
// rendered from the run's pack.
func codeOrchestratorSystemContext(run *process.Run) string {
	var b strings.Builder
	b.WriteString(process.RenderPlaybook(&run.Pack))
	fmt.Fprintf(&b, "\n\n## This run\nRequest: %s\nTrack: %s", strings.TrimSpace(run.Request), run.Track)
	if flags := codeRunFlags(run); len(flags) > 0 {
		fmt.Fprintf(&b, "\nFlags: %s", strings.Join(flags, ", "))
	}
	fmt.Fprintf(&b, "\nFeature folder (relative to the workspace): %s", run.FeatureDir)
	if run.Delivered {
		b.WriteString("\nThis run was delivered before; new work is a follow-up.")
	}
	b.WriteString("\n\n## Board\n")
	b.WriteString(codeBoardText(run))
	b.WriteString("\n\nUse process_create_items, process_assign, process_status and process_deliver. " +
		"You alone talk to the user and to the agents. Never do an agent's work yourself: do not write the documents or the code. " +
		"After you assign work, end your turn; you are woken with the agents' reports.")
	return b.String()
}

func codeRunFlags(run *process.Run) []string {
	out := []string{}
	for f, on := range run.Flags {
		if on {
			out = append(out, string(f))
		}
	}
	sort.Strings(out)
	return out
}

// codeBoardText is a compact text board.
func codeBoardText(run *process.Run) string {
	if len(run.Items) == 0 {
		return "(no items yet)"
	}
	var b strings.Builder
	for _, it := range run.Items {
		fmt.Fprintf(&b, "- %s [%s] %s · %s · owner %s", it.ID, it.Status, run.Pack.KindLabel(it.Kind), it.Title, run.Pack.RoleName(it.Owner))
		if it.Parent != "" {
			fmt.Fprintf(&b, " · parent %s", it.Parent)
		}
		if it.Loops > 0 {
			fmt.Fprintf(&b, " · sent back %d×", it.Loops)
		}
		if it.Answer != "" {
			fmt.Fprintf(&b, " · answer: %s", codeClip(it.Answer, 300))
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func codeClip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// codeOrchestratorMessage is the user-role message of a driver-started
// Orchestrator turn.
func codeOrchestratorMessage(run *process.Run) string {
	var b strings.Builder
	if run.OrchPending {
		fmt.Fprintf(&b, "**New request** · %s\n\n%s\n", run.Track, strings.TrimSpace(run.Request))
	} else {
		b.WriteString("**Reports**\n")
	}
	for _, h := range run.UnseenResults() {
		name := run.Pack.RoleName(h.Role)
		ids := strings.Join(h.Items, ", ")
		if h.Status == process.HandoffFailed {
			fmt.Fprintf(&b, "\n- %s · %s · %s: failed: %s", h.ID, name, ids, h.Error)
			continue
		}
		rep := h.Report
		fmt.Fprintf(&b, "\n- %s · %s · %s: %s — %s", h.ID, name, ids, rep.Status, codeClip(rep.Summary, 1500))
		if rep.Verdict != "" {
			fmt.Fprintf(&b, " (verdict %s)", rep.Verdict)
		}
		if len(h.Created) > 0 {
			fmt.Fprintf(&b, "\n  created: %s", strings.Join(h.Created, ", "))
		}
		for _, q := range rep.Questions {
			fmt.Fprintf(&b, "\n  question for %s: %s", run.Pack.RoleName(q.Topic), codeClip(q.Text, 600))
		}
		for _, f := range rep.Findings {
			fmt.Fprintf(&b, "\n  finding: %s", codeClip(f.Title, 300))
		}
	}
	if len(run.Inbox) > 0 {
		b.WriteString("\n\nMessages from the user:")
		for _, m := range run.Inbox {
			fmt.Fprintf(&b, "\n- %s", strings.TrimSpace(m))
		}
	}
	if len(run.Notices) > 0 {
		b.WriteString("\n\nNotices:")
		for _, n := range run.Notices {
			fmt.Fprintf(&b, "\n- %s", n)
		}
	}
	return strings.TrimSpace(b.String())
}

// codeRoleSystemContext is a role's per-turn contract.
func codeRoleSystemContext(run *process.Run, role *process.RoleSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the %s of a %q team. ", role.Name, run.Pack.Name)
	b.WriteString("Work comes only from the Orchestrator, as handoff messages in this conversation; you never talk to the user or to other agents. ")
	b.WriteString("Do not ask the user questions. If something essential is unclear, report status \"blocked\" with your questions, each tagged with the role that can answer it.\n\n")
	b.WriteString(strings.TrimSpace(role.Instructions))
	fmt.Fprintf(&b, "\n\nThe feature folder is %s (relative to the workspace).", run.FeatureDir)
	if len(role.OwnsDocs) > 0 {
		docs := make([]string, len(role.OwnsDocs))
		for i, d := range role.OwnsDocs {
			docs[i] = run.FeatureDir + "/" + d
		}
		fmt.Fprintf(&b, " You own these documents: %s. Do not write other documents in the feature folder.", strings.Join(docs, ", "))
	}
	var topics []string
	for _, r := range run.Pack.Roles {
		topics = append(topics, string(r.ID)+" ("+r.Name+")")
	}
	fmt.Fprintf(&b, "\n\nEnd every turn by calling role_report exactly once: status done, blocked or findings; a summary the Orchestrator can act on; "+
		"questions with a topic role (one of: %s) when blocked; findings and a verdict (approved or changes_requested) when you review.", strings.Join(topics, ", "))
	return b.String()
}

// codeHandoffMessage is the user-role message of a role turn.
func codeHandoffMessage(run *process.Run, h *process.Handoff) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Orchestrator → %s** · %s\n\n", run.Pack.RoleName(h.Role), strings.Join(h.Items, ", "))
	if h.Text != "" {
		b.WriteString(h.Text)
		b.WriteString("\n")
	}
	for _, id := range h.Items {
		it := run.Item(id)
		if it == nil {
			continue
		}
		fmt.Fprintf(&b, "\n### %s %s: %s\n", it.ID, run.Pack.KindLabel(it.Kind), it.Title)
		if it.Detail != "" {
			b.WriteString(it.Detail + "\n")
		}
		if k := run.Pack.Kind(it.Kind); k != nil && k.Produces != "" {
			fmt.Fprintf(&b, "Write %s/%s.\n", run.FeatureDir, k.Produces)
		}
		if p := run.Item(it.Parent); p != nil {
			fmt.Fprintf(&b, "Related to %s: %s.\n", p.ID, p.Title)
		}
		var answers, findings []string
		for _, c := range run.Children(it.ID) {
			ck := run.Pack.Kind(c.Kind)
			switch {
			case ck != nil && ck.Clarification && c.Status == process.ItemDone:
				answers = append(answers, fmt.Sprintf("- %s (%s): %s\n  Answer: %s", c.ID, run.Pack.RoleName(c.Owner), c.Detail, c.Answer))
			case c.Kind == run.Pack.FindingsKind && !c.Status.Closed():
				findings = append(findings, fmt.Sprintf("- %s: %s", c.ID, c.Title))
			}
		}
		if len(answers) > 0 {
			b.WriteString("Answers to your questions:\n" + strings.Join(answers, "\n") + "\n")
		}
		if len(findings) > 0 {
			b.WriteString("Open findings:\n" + strings.Join(findings, "\n") + "\n")
		}
	}
	if docs := codeRunDocs(run); len(docs) > 0 {
		paths := make([]string, len(docs))
		for i, d := range docs {
			paths[i] = run.FeatureDir + "/" + d
		}
		fmt.Fprintf(&b, "\nDocuments available: %s\n", strings.Join(paths, ", "))
	}
	return strings.TrimSpace(b.String())
}

// --- classification ----------------------------------------------------------

// classifyCodeRequest asks the model for the request's track and flags, as
// described by the pack. Any failure yields the pack's first track and no
// flags.
func classifyCodeRequest(ctx context.Context, llm model.LLM, p *process.Pack, request string) (process.TrackID, map[process.FlagID]bool) {
	fallback := p.Tracks[0].ID
	if llm == nil {
		return fallback, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var b strings.Builder
	b.WriteString("Classify this change request. Reply with JSON only: {\"track\":\"<track>\",\"flags\":[\"<flag>\",...]}.\n\nTracks:\n")
	for _, t := range p.Tracks {
		fmt.Fprintf(&b, "- %s: %s\n", t.ID, t.Description)
	}
	if len(p.Flags) > 0 {
		b.WriteString("\nFlags (list every one that applies):\n")
		for _, f := range p.Flags {
			fmt.Fprintf(&b, "- %s: %s\n", f.ID, f.Description)
		}
	}
	b.WriteString("\nRequest:\n" + request)
	req := &model.LLMRequest{
		Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: b.String()}}}},
		Config:   &genai.GenerateContentConfig{Temperature: genai.Ptr(float32(0)), MaxOutputTokens: 200},
	}
	var text strings.Builder
	for resp, err := range llm.GenerateContent(ctx, req, false) {
		if err != nil {
			return fallback, nil
		}
		if resp != nil && resp.Content != nil {
			for _, part := range resp.Content.Parts {
				text.WriteString(part.Text)
			}
		}
	}
	return codeParseClassification(p, text.String())
}

func codeParseClassification(p *process.Pack, text string) (process.TrackID, map[process.FlagID]bool) {
	fallback := p.Tracks[0].ID
	s := text
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		s = s[i : j+1]
	}
	var v struct {
		Track string   `json:"track"`
		Flags []string `json:"flags"`
	}
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return fallback, nil
	}
	track := process.TrackID(v.Track)
	if !p.HasTrack(track) {
		track = fallback
	}
	flags := map[process.FlagID]bool{}
	for _, f := range v.Flags {
		if p.HasFlag(process.FlagID(f)) {
			flags[process.FlagID(f)] = true
		}
	}
	return track, flags
}
