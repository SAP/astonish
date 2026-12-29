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
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/model"
	"google.golang.org/genai"

	"github.com/SAP/astonish/pkg/agentteam"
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
	// codeProcessInterruptPoll is how often a running role turn checks for
	// an Orchestrator stop request; codeProcessProgressEvery how often its
	// progress is sampled (tests swap both).
	codeProcessInterruptPoll = 2 * time.Second
	codeProcessProgressEvery = 20 * time.Second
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

func init() {
	codeRunTurn = runCodeTurn
	codeApplyProcessTestKnobs()
}

// codeApplyProcessTestKnobs reads the test-only timing and crash knobs.
// They are honoured only with test routes enabled.
func codeApplyProcessTestKnobs() {
	if !codeTestRoutesEnabled() {
		return
	}
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv("ASTONISH_CODE_PROCESS_LEASE_TTL"))); err == nil && d > 0 {
		codeProcessLeaseTTL, codeProcessLeaseRenew = d, d/3
	}
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv("ASTONISH_CODE_PROCESS_SCRIPTED_DELAY"))); err == nil && d >= 0 {
		codeScriptedStageDelay = d
	}
	codeCrashAfterReportRole = process.RoleID(strings.TrimSpace(os.Getenv("ASTONISH_CODE_PROCESS_TEST_CRASH_AFTER_REPORT")))
}

// codeCrashAfterReportRole (test routes only) makes the process exit right
// after that scripted role's report is saved and before it is applied, so
// the restart smoke can prove a saved report is applied, not re-run.
var codeCrashAfterReportRole process.RoleID

// codeCrashExit is swapped by tests.
var codeCrashExit = func() { os.Exit(3) }

// --- graceful shutdown -------------------------------------------------------

// codeShutdownCtx is cancelled when the server shuts down. Every driver
// derives from it; a turn cut off by shutdown leaves its handoff running for
// Recover on whichever pod picks the run up next.
var codeShutdownCtx, codeShutdownCancel = context.WithCancel(context.Background())

func codeShuttingDown() bool { return codeShutdownCtx.Err() != nil }

// CodeProcessShutdown stops every process driver in this process and waits
// (up to 10 s) for them to release their leases, so another pod can pick
// their runs up at its next recovery sweep.
func CodeProcessShutdown() {
	codeShutdownCancel()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		codeDriversMu.Lock()
		n := len(codeDrivers)
		codeDriversMu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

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
	return codeChainPackSource(nil)
}

// codeChainPackSource is the test-only extra packs, then library (when not
// nil), then the built-in packs, limited to pull-request delivery.
func codeChainPackSource(library process.PackSource) process.PackSource {
	var src process.ChainSource
	if codeTestRoutesEnabled() {
		if dir := strings.TrimSpace(os.Getenv("ASTONISH_CODE_PROCESS_EXTRA_PACKS")); dir != "" {
			src = append(src, codeDirPackSource{dir: dir})
		}
	}
	if library != nil {
		src = append(src, library)
	}
	// Code Cloud delivers by pull request only.
	return process.DeliverySource{Inner: append(src, process.BuiltinSource{}), Allow: []process.Delivery{process.DeliveryPR}}
}

// codeLibraryScope is the agent-pack scope key of the team's Process
// Studio library.
const codeLibraryScope = "code:library"

// codeLibraryStore returns the team's pack store for the Process Studio
// library, or nil outside a team workspace (tests swap it).
var codeLibraryStore = func(r *http.Request) process.PackStore {
	svc := store.FromRequest(r)
	if svc == nil || svc.AgentPacks == nil {
		return nil
	}
	return svc.AgentPacks
}

// codeLibrarySource serves the team library packs. Library ids never equal
// a built-in id (create refuses them), so a library pack never shadows a
// built-in one.
func codeLibrarySource(r *http.Request) process.PackSource {
	st := codeLibraryStore(r)
	if st == nil {
		return nil
	}
	return process.StoreSource{Store: st, ScopeKey: codeLibraryScope}
}

// codePackSourceFor resolves pack ids for a request: the request-less
// source (tests swap codePackSource) with the team library in front of the
// built-in packs.
func codePackSourceFor(r *http.Request) process.PackSource {
	if !codePackSourceDefault() {
		return codePackSource()
	}
	return codeChainPackSource(codeLibrarySource(r))
}

// codePackSourceDefault reports whether codePackSource is the default (a
// test may have swapped it for a fixed source).
func codePackSourceDefault() bool {
	return reflect.ValueOf(codePackSource).Pointer() == reflect.ValueOf(defaultCodePackSource).Pointer()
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
	read func(ctx context.Context, rel string) (string, bool)
	// readDoc reads a gated document: its head (up to 64 KiB), the hash
	// and size of the whole file, and an error when the read itself failed
	// (a missing file is DocState{Exists: false}, not an error). When nil,
	// read is used (tests).
	readDoc    func(ctx context.Context, rel string) (process.DocState, error)
	write      func(ctx context.Context, rel, content string) error
	appendLine func(ctx context.Context, rel, line string) error
	turn       func(spec codeTurnSpec) codeTurnResult
	deliver    func(ctx context.Context, run *process.Run) (prURL string, err error)
	// roleSession returns the role's hidden session, creating it when
	// existing is empty or gone. work is the handoff's work with
	// sessionPerWork, else "" (Code ignores it).
	roleSession func(role *process.RoleSpec, work, existing string) (string, error)
	// persist appends a user or model text message to a session.
	persist func(ctx context.Context, sessionID, role, text string)
	// stopRole stops the running turn of a role session (an Orchestrator
	// interrupt); progress samples a running role turn.
	stopRole func(sessionID string)
	progress func(ctx context.Context, run *process.Run, h *process.Handoff, sessionID string) process.HandoffProgress
	// Agent-team adapters other than Code (Bots) set rs, prompts, appName
	// and log; Code leaves them empty (the run lives on the binding).
	rs      agentteam.RunStore
	prompts agentteam.Prompts
	appName string
	log     string
	// propose records a role proposal (scripted propose_role; Bots only).
	propose func(ctx context.Context, spec process.RoleSpec) error
	// libraryAdd copies a workspace file into the Bot's reference library
	// (scripted library_add; Bots only).
	libraryAdd func(ctx context.Context, src, name, note string) error
	// orchWhileWorking lets the Orchestrator answer queued input while
	// roles work (Bots).
	orchWhileWorking bool
	// sessionPerWork gives roles a fresh session per work (Bots); Code
	// keeps one session per role for the run.
	sessionPerWork bool
	// activity is called when a turn starts (Bots: keeps the idle sweep
	// from pausing a working Bot's container).
	activity func()
	// handoff and codeRequest run the scripted bot_handoff / code_request
	// steps (Bots only).
	handoff     func(ctx context.Context, bot, request string) error
	codeRequest func(ctx context.Context, project, request string) error
}

func (e *codeProcessEnv) touch() {
	if e.activity != nil {
		e.activity()
	}
}

// store is the env's run store.
func (e *codeProcessEnv) store() agentteam.RunStore {
	if e.rs != nil {
		return e.rs
	}
	return codeRunStore{ps: e.ps}
}

// app is the session app namespace of the env's turns.
func (e *codeProcessEnv) app() string {
	if e.appName != "" {
		return e.appName
	}
	return codeTurnAppName
}

// loadRun reads the current run (nil when none).
func (e *codeProcessEnv) loadRun(ctx context.Context) (*process.Run, error) {
	run, _, err := e.store().Load(ctx, e.sessionID)
	return run, err
}

// loadRunRec reads the current run (the record is unused by callers that
// only need the run).
func (e *codeProcessEnv) loadRunRec(ctx context.Context) (*process.Run, struct{}, error) {
	run, err := e.loadRun(ctx)
	return run, struct{}{}, err
}

// updateRun applies fn with a compare-and-set write.
func (e *codeProcessEnv) updateRun(ctx context.Context, fn func(*process.Run) (bool, error)) (*process.Run, error) {
	return agentteam.Update(ctx, e.store(), e.sessionID, fn)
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

// codeRunSessionIDs lists the main session and every role session of run:
// the role's legacy session and its per-work sessions (a Bot specialist runs
// named work in RoleState.Sessions), so pause and delete stop and wait for
// every runner.
func codeRunSessionIDs(mainID string, run *process.Run) []string {
	ids := []string{mainID}
	if run != nil {
		for _, rs := range run.Roles {
			if rs != nil {
				ids = append(ids, rs.AllSessions()...)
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
	agentWorkspaceIO(env, backend, ws, sessionID)
	abs := func(rel string) string { return strings.TrimRight(ws, "/") + "/" + strings.TrimLeft(rel, "/") }
	env.readDoc = func(ctx context.Context, rel string) (process.DocState, error) {
		// Line 1: "<size> <sha256>" of the whole file, then its head.
		script := "exec 2>/dev/null; f=" + shellQuote(abs(rel)) + `; [ -f "$f" ] || exit 3; s=$(wc -c < "$f") || exit 4; ` +
			`h=$(sha256sum "$f" || shasum -a 256 "$f") || exit 4; printf '%s %s\n' $s "${h%% *}"; head -c 65536 "$f"`
		out, code, err := codeExecScript(ctx, backend, sessionID, script)
		switch {
		case err != nil:
			return process.DocState{}, err
		case code == 3:
			return process.DocState{}, nil
		case code != 0:
			return process.DocState{}, fmt.Errorf("read %s: exit %d", rel, code)
		}
		return codeParseDocRead(out)
	}
	env.turn = func(spec codeTurnSpec) codeTurnResult { return codeRunTurn(tc, spec) }
	env.roleSession = func(role *process.RoleSpec, _, existing string) (string, error) {
		return codeEnsureRoleSession(r, sessionID, role, existing)
	}
	env.persist = func(ctx context.Context, sid, role, text string) {
		svc, _ := codeSessionServices(r)
		persistSessionMessage(ctx, svc, effectiveUserID(r), sid, role, text, codeTurnAppName)
	}
	env.stopRole = func(sid string) {
		if runner := getChatRunnerRegistry().Get(sid); runner != nil && !runner.IsDone() {
			runner.Stop()
		}
	}
	env.progress = func(ctx context.Context, run *process.Run, h *process.Handoff, sid string) process.HandoffProgress {
		p := process.HandoffProgress{UpdatedAt: time.Now()}
		if run.Scripted {
			p.Actions = []string{"scripted: working on " + strings.Join(h.Items, ", ")}
		} else if runner := getChatRunnerRegistry().Get(sid); runner != nil {
			p.Actions = codeRecentActions(runner.GetHistory(), 5)
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		// The changed and new files (git status, so untracked files count),
		// then a one-line total the UI reads.
		out, _, err := codeExecScript(cctx, backend, sessionID, "cd "+shellQuote(ws)+" 2>/dev/null || exit 0; "+
			"git status --porcelain 2>/dev/null | head -n 12; "+
			"n=$(git status --porcelain 2>/dev/null | wc -l | tr -d ' '); [ \"$n\" != 0 ] && echo \"$n files changed\"")
		if err == nil {
			p.Changes = codeClipTail(strings.TrimSpace(out), 1500)
		}
		return p
	}
	env.deliver = func(ctx context.Context, run *process.Run) (string, error) {
		if env.project == nil {
			codeNotifyRequesters(ctx, sessionID, run, "")
			return "", nil // standalone: delivered in the sandbox
		}
		url, err := codeDeliverPR(ctx, r, backend, ws, sessionID, env.project, run)
		if err == nil {
			codeNotifyRequesters(ctx, sessionID, run, url)
		}
		return url, err
	}
	return env, nil
}

// codeRecentActions summarizes the last n tool calls of a runner's events
// as "tool: first string argument".
func codeRecentActions(events []ChatEvent, n int) []string {
	var out []string
	for i := len(events) - 1; i >= 0 && len(out) < n; i-- {
		ev := events[i]
		if ev.Type != "tool_call" {
			continue
		}
		name, _ := ev.Data["name"].(string)
		if name == "" {
			continue
		}
		line := name
		if args, ok := ev.Data["args"].(map[string]any); ok {
			keys := make([]string, 0, len(args))
			for k := range args {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, pref := range []string{"path", "file_path", "command", "url", "query", "pattern"} {
				if v, ok := args[pref].(string); ok && v != "" {
					keys = append([]string{pref}, keys...)
					break
				}
			}
			for _, k := range keys {
				if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
					line += ": " + codeClip(strings.ReplaceAll(v, "\n", " "), 80)
					break
				}
			}
		}
		out = append(out, line)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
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

// codeRunPRBodyMax keeps a delivery's PR body under GitHub's 65,536-character
// limit (bytes, which is stricter than characters), with room to spare.
const codeRunPRBodyMax = 60000

func codeRunPRBody(run *process.Run) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nDelivered by a %s process run.\n", process.ClipRunes(run.Request, 4000), run.Pack.Name)
	if s := strings.TrimSpace(run.DeliverSummary); s != "" {
		fmt.Fprintf(&b, "\n%s\n", process.ClipRunes(s, 4000))
	}
	if docs := codeRunDocs(run); len(docs) > 0 {
		fmt.Fprintf(&b, "\nDocuments in `%s/`:\n", run.FeatureDir)
		for i, d := range docs {
			if i == 50 {
				fmt.Fprintf(&b, "- … and %d more\n", len(docs)-i)
				break
			}
			fmt.Fprintf(&b, "- `%s/%s`\n", run.FeatureDir, d)
		}
	}
	b.WriteString("\nWork items:\n")
	n := 0
	for _, it := range run.Items {
		if it.Status != process.ItemDone {
			continue
		}
		if n++; n > 50 {
			b.WriteString("- … more in the delivery dossier below\n")
			break
		}
		fmt.Fprintf(&b, "- %s %s: %s\n", it.ID, run.Pack.KindLabel(it.Kind), process.ClipRunes(it.Title, 200))
	}
	// The dossier of this delivery (MarkDelivered stores the same projection
	// once the PR exists; this one counts the delivery about to happen),
	// shortened to the space left.
	d := process.BuildDossier(run, time.Now())
	d.Delivery = run.Deliveries + 1
	b.WriteString(process.DossierMarkdownLimit(d, codeRunPRBodyMax-b.Len()))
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
	build codeEnvBuilder
}

// codeEnvBuilder builds the driver env of a main session.
type codeEnvBuilder func(codeTurnContext, string) (*codeProcessEnv, error)

// codeDriverActive reports whether this process drives sessionID's run.
func codeDriverActive(sessionID string) bool {
	codeDriversMu.Lock()
	defer codeDriversMu.Unlock()
	_, ok := codeDrivers[sessionID]
	return ok
}

// codeDriveProcess drives the session's run until it rests, stops or is
// delivered. It must only be started with a live user request's context.
func codeDriveProcess(tc codeTurnContext, sessionID string) {
	agentDriveWith(tc, sessionID, codeProcessEnvFor)
}

// agentDriveWith is codeDriveProcess for any adapter's env builder.
func agentDriveWith(tc codeTurnContext, sessionID string, build codeEnvBuilder) {
	codeDriversMu.Lock()
	if slot, ok := codeDrivers[sessionID]; ok {
		slot.again, slot.tc, slot.build = true, tc, build
		codeDriversMu.Unlock()
		return
	}
	slot := &codeDriverSlot{}
	codeDrivers[sessionID] = slot
	codeDriversMu.Unlock()
	for {
		if env, err := build(tc, sessionID); err != nil {
			slog.Warn("agent team: driver env", "session", sessionID, "error", err)
		} else {
			env.drive(tc.ctx)
		}
		codeDriversMu.Lock()
		if slot.again {
			slot.again, tc, build = false, slot.tc, slot.build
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
func codeStartDriver(r *http.Request, sessionID string) bool {
	ps := codeProjectStore(r)
	if ps == nil {
		return false
	}
	if codeShuttingDown() {
		return false
	}
	if err := ps.AcquireProcessLease(r.Context(), sessionID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)); err != nil {
		return false // another pod drives the run
	}
	go codeDriveProcess(newCodeTurnContext(r), sessionID)
	return true
}

// codeGateDocs is the result of reading a run's gated documents: none
// needed (the run has no gates), read, or failed (the read itself failed;
// the gates are synced later instead of treating the document as missing).
type codeGateDocs struct {
	needed bool
	docs   map[string]process.DocState
	err    error
}

// codeSyncGates syncs cur's gates with docs read before the
// compare-and-set, or marks a sync due when they could not be read.
func codeSyncGates(cur *process.Run, d codeGateDocs) {
	switch {
	case cur.GatesOff || len(cur.Pack.Gates) == 0:
	case !d.needed || d.err != nil:
		cur.GateSyncDue = true
	default:
		cur.SyncGates(d.docs, time.Now())
	}
}

// codeParseDocRead parses readDoc's output: "<size> <sha256>\n<head>".
func codeParseDocRead(out string) (process.DocState, error) {
	line, text, ok := strings.Cut(out, "\n")
	f := strings.Fields(line)
	if !ok || len(f) != 2 || len(f[1]) < 16 {
		return process.DocState{}, errors.New("unreadable document header")
	}
	size, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return process.DocState{}, fmt.Errorf("document size: %w", err)
	}
	return process.DocState{Exists: true, Text: text, Hash: strings.ToLower(f[1][:16]), Size: size}, nil
}

// readGateDocs reads the documents the run's gates review from the feature
// folder (needed false when the run has no gates).
func (e *codeProcessEnv) readGateDocs(ctx context.Context, run *process.Run) codeGateDocs {
	if run == nil || run.GatesOff || len(run.Pack.Gates) == 0 {
		return codeGateDocs{}
	}
	out := codeGateDocs{needed: true, docs: map[string]process.DocState{}}
	for _, name := range run.GateDocNames() {
		rel := run.FeatureDir + "/" + name
		switch {
		case e.readDoc != nil:
			st, err := e.readDoc(ctx, rel)
			if err != nil {
				slog.Warn("code process: gated document read failed", "session", e.sessionID, "path", rel, "error", err)
				return codeGateDocs{needed: true, err: err}
			}
			out.docs[name] = st
		case e.read != nil:
			text, ok := e.read(ctx, rel)
			out.docs[name] = process.DocState{Exists: ok, Text: text}
		default:
			return codeGateDocs{needed: true, err: errors.New("no workspace reader")}
		}
	}
	return out
}

// gateDocsNow loads the run and reads its gated documents (outside the
// compare-and-set: the role's turn is over, so they are final).
func (e *codeProcessEnv) gateDocsNow(ctx context.Context) codeGateDocs {
	run, err := e.loadRun(context.WithoutCancel(ctx))
	if err != nil {
		return codeGateDocs{needed: true, err: err}
	}
	return e.readGateDocs(context.WithoutCancel(ctx), run)
}

// syncGatesIfNeeded raises the gates a missed sync left out (a report
// applied on recovery, a failed read) before more work starts. A failed
// read leaves the sync due for the next pass.
func (e *codeProcessEnv) syncGatesIfNeeded(ctx context.Context, run *process.Run) {
	if !run.GateSyncNeeded() {
		return
	}
	d := e.readGateDocs(context.WithoutCancel(ctx), run)
	if d.err != nil {
		return
	}
	_, _ = e.updateRun(ctx, func(cur *process.Run) (bool, error) {
		if !cur.Status.Open() || !cur.GateSyncNeeded() {
			return false, nil
		}
		codeSyncGates(cur, d)
		return true, nil
	})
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
	b.WriteString("\n\nUse process_create_items, process_assign, process_status, process_cancel_items, process_interrupt and process_deliver. " +
		"Handoffs interrupted by a server restart re-run by themselves; never assign their items again. " +
		"You alone talk to the user and to the agents. Never do an agent's work yourself: do not write the documents or the code. " +
		"After you assign work, end your turn; you are woken with the agents' reports. " +
		"Approval gates are decided only by the user on the approval card; you cannot approve and a chat message is not an approval.")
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
		if it.Work != "" {
			fmt.Fprintf(&b, " · work %s", it.Work)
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

// codeClipTail keeps the last n runes of s (the summary line stays).
func codeClipTail(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return "…" + string(r[len(r)-n:])
	}
	return s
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
		if conv := strings.TrimSpace(run.Conversation); conv != "" {
			b.WriteString("\n**Conversation so far** — the user worked on this with an assistant in this session and handed it to you (\"Take it from here\"). " +
				"The workspace already holds that work: build on it, do not start over. " +
				"The agents do not see this conversation; put what they need into the items and handoffs.\n\n")
			b.WriteString(conv + "\n")
		}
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

// codeRedirectNote opens the handoff message of a handoff the Orchestrator
// redirected while the role worked on it.
func codeRedirectNote(reason string) string {
	return "**Orchestrator correction:** your previous attempt at this handoff was stopped: " + strings.TrimSpace(reason) +
		". The workspace still holds what you changed; check it (git status), keep what fits and continue from there. End with role_report."
}

// codeGateFeedbackNote opens the handoff message of a re-run the user's
// "request changes" at an approval gate queued.
func codeGateFeedbackNote(run *process.Run, h *process.Handoff) string {
	var docs []string
	for _, id := range h.Items {
		if it := run.Item(id); it != nil {
			if k := run.Pack.Kind(it.Kind); k != nil && k.Produces != "" {
				docs = append(docs, run.FeatureDir+"/"+k.Produces)
			}
		}
	}
	what := "your documents"
	if len(docs) > 0 {
		what = strings.Join(docs, ", ")
	}
	return "**Changes requested by the user (gate " + h.Gate + "):** " + strings.TrimSpace(h.GateFeedback) +
		"\n\nRevise " + what + " accordingly and keep what was not questioned. End with role_report."
}

// codeInterruptedNote opens the handoff message of a handoff whose previous
// attempt was cut off by a server restart.
const codeInterruptedNote = "**Note:** your previous attempt at this handoff was interrupted by a server restart. " +
	"Check the workspace (git status, the files you were changing) and continue from there; do not redo finished work. End with role_report."

// codeHandoffMessage is the user-role message of a role turn.
func codeHandoffMessage(run *process.Run, h *process.Handoff) string {
	return teamHandoffMessage(run, h, codeRedirectNote, codeInterruptedNote)
}

// teamHandoffMessage renders a handoff message with an adapter's notes for
// a redirected or restarted handoff.
func teamHandoffMessage(run *process.Run, h *process.Handoff, redirectNote func(string) string, interruptedNote string) string {
	var b strings.Builder
	switch {
	case h.GateFeedback != "":
		b.WriteString(codeGateFeedbackNote(run, h) + "\n\n")
	case h.Redirect != "":
		b.WriteString(redirectNote(h.Redirect) + "\n\n")
	case h.Interrupted:
		b.WriteString(interruptedNote + "\n\n")
	}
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
