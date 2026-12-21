// Package sandbox — backend-agnostic ToolNodePool implementation.
//
// backendPool / backendNodeClient satisfy ToolNodePool / ToolNodeClient
// (node_interfaces.go) by delegating to an arbitrary sandbox.Backend. This
// is the Phase E slice-2 deliverable described in
// docs/architecture/sandbox-backends.md §11: a pool that NodeTool can
// consume WITHOUT knowing which backend (Incus, K8s, mock) fulfils it.
//
// Scope (slice 2):
//
//   - Only the tool-call hot path is wired here. Template build, fleet
//     provisioning, org networking etc. remain the caller's job (they
//     live on Backend directly).
//   - Per-call execution model: each Call() spawns a fresh
//     `astonish node` process inside the sandbox via Backend.Exec,
//     feeds it exactly one NDJSON request on stdin, reads one response
//     from stdout. This is slower than the persistent-NDJSON model used
//     by Incus's *NodeClient (one process, many calls) but avoids the
//     PTY canonical-mode CR/LF munging that would corrupt framing on
//     the K8s backend (exec.go:273 hardcodes Tty:true for interactive
//     streams; non-TTY stdin via Exec is framing-safe).
//
//     Trade-off is explicit: ~50ms overhead per tool call vs. the
//     correctness risk of PTY byte mangling. Revisit in Phase F if
//     per-call latency becomes a bottleneck — the most likely fix is a
//     backend-side FIFO-based persistent worker, not reverting to PTY.
//
//   - Session lifecycle: BindSession creates and starts a session
//     lazily, once, per sessionID (matches LazyNodeClient semantics so
//     the interface contract is uniform across backends). Session
//     destruction happens on pool Cleanup — matching NodeClientPool.
//
// Non-goals (slice 2):
//
//   - NOT a drop-in replacement for *NodeClientPool. Chat still uses
//     the Incus-bound pool (chat_factory.go keeps the concrete type).
//   - NO org network provisioning, NO port exposure, NO save-as. Those
//     callers talk to Backend directly already.
//   - NO retry on "container gone" mid-call. Backend.Exec surfaces the
//     underlying error verbatim; higher-level retry policy stays in
//     flow/tool code, not here.

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// The NDJSON request/response shapes are defined once on the package in
// node.go (nodeRequest / nodeResponse). backend_pool.go reuses them so
// there is no drift between the Incus-bound *NodeClient path and the
// backend-agnostic path below. Both talk to the same `astonish node`
// server in cmd/astonish/node.go.

// backendExecTimeout caps an individual per-tool Exec. Tools that need longer
// (e.g. npm install under shell_command) should pass their own ctx via the
// tool args — this is a backstop against runaway exec streams on a broken
// backend, not a per-tool policy.
const backendExecTimeout = 5 * time.Minute

// nodeCallMaxTimeout caps a single node call that asked for a long timeout.
const nodeCallMaxTimeout = 3660 * time.Second

// nodeCallTimeout is the exec budget for one node call. Foreground
// shell_command calls that request more than four minutes get their own
// timeout plus a minute of slack (capped), so long builds are not cut at the
// default. Everything else keeps backendExecTimeout. A managed run's own
// deadline still applies on top (contexts take the earlier deadline).
func nodeCallTimeout(toolName string, args map[string]interface{}) time.Duration {
	if toolName != "shell_command" || args == nil {
		return backendExecTimeout
	}
	if bg, _ := args["background"].(bool); bg {
		return backendExecTimeout
	}
	var secs float64
	switch v := args["timeout"].(type) {
	case float64:
		secs = v
	case int:
		secs = float64(v)
	case int64:
		secs = float64(v)
	case json.Number:
		secs, _ = v.Float64()
	default:
		return backendExecTimeout
	}
	if secs <= 240 {
		return backendExecTimeout
	}
	d := time.Duration(secs+60) * time.Second
	if d > nodeCallMaxTimeout {
		d = nodeCallMaxTimeout
	}
	return d
}

// backendNodeClient implements ToolNodeClient over a sandbox.Backend.
//
// One instance per sessionID. Construction is cheap (no I/O); BindSession
// triggers the first network round-trip. Safe for concurrent Call().
type backendReadinessState uint8

const (
	backendUnbound backendReadinessState = iota
	backendPreparing
	backendReady
	backendFailed
	backendClosed
)

// Each attempt owns its result and signal. Waiters never observe a later
// generation's result or close a channel that another generation replaced.
type backendPrepareAttempt struct {
	initial    bool // first provisioning has not successfully created the owner
	created    bool // initial CreateSession succeeded; published with done
	generation uint64
	done       chan struct{}
	cancel     context.CancelFunc
	err        error // published before done closes
}

type backendNodeClient struct {
	backend       Backend
	sessionID     string // immutable owner: pool construction or first direct bind
	templateID    string
	layerChain    []string
	image         string
	limits        ResourceLimits
	sessionEnv    map[string]string
	botHome       *BotHomeBinding
	workspace     *SessionWorkspace
	executor      *botPoolExecutor
	lifecycle     *ComputeLifecycle
	lease         ComputeLease
	computeConfig BackendPoolComputeConfig
	// successors maps a replaced (lost) run token to its replacement lease, so
	// views captured before replacement follow the same admitted run.
	successors map[ComputeRunToken]ComputeLease

	mu                    sync.Mutex
	state                 backendReadinessState
	generation            uint64
	attempt               *backendPrepareAttempt
	closedDone            chan struct{}
	networkAllowEndpoints []NetworkAllowEndpoint
}

func newBackendNodeClient(b Backend, templateID string, layerChain []string, image string, limits ResourceLimits, sessionEnv map[string]string) *backendNodeClient {
	env := make(map[string]string, len(sessionEnv))
	for k, v := range sessionEnv {
		env[k] = v
	}
	return &backendNodeClient{
		backend: b, templateID: templateID,
		layerChain: append([]string(nil), layerChain...), image: image,
		limits: limits, sessionEnv: env,
	}
}

// SandboxSessionID returns the stable physical owner, never a delegate ID.
func (c *backendNodeClient) SandboxSessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

// BindSession only warms the first attempt; readiness calls coordinate retries.
func (c *backendNodeClient) BindSession(sessionID string) {
	if sessionID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != backendUnbound {
		return
	}
	if c.sessionID == "" {
		c.sessionID = sessionID
	}
	if !c.managedLocked() {
		c.startPrepareLocked()
	}
}

// startPrepareLocked snapshots all inputs before starting backend I/O.
func (c *backendNodeClient) startPrepareLocked() *backendPrepareAttempt {
	c.generation++
	ctx, cancel := context.WithTimeout(context.Background(), backendExecTimeout)
	initial := c.state == backendUnbound || (c.state == backendFailed && c.attempt.initial && !c.attempt.created)
	a := &backendPrepareAttempt{initial: initial, generation: c.generation, done: make(chan struct{}), cancel: cancel}
	if c.closedDone == nil {
		c.closedDone = make(chan struct{})
	}
	c.attempt, c.state = a, backendPreparing
	env := make(map[string]string, len(c.sessionEnv))
	for k, v := range c.sessionEnv {
		env[k] = v
	}
	spec := SessionSpec{
		SessionID: c.sessionID, Type: SessionTypeChat, TemplateID: c.templateID,
		LayerChain: append([]string(nil), c.layerChain...), Image: c.image,
		Limits: c.limits, Env: env, BotHome: c.botHome.Clone(), Workspace: cloneSessionWorkspace(c.workspace),
		NetworkAllowEndpoints: append([]NetworkAllowEndpoint(nil), c.networkAllowEndpoints...),
	}
	// BotHome is bound only after the caller authorizes the owner and run lease.
	// Carry that pinned identity into backend isolation metadata as well as the
	// retained-home mount. Personal mode intentionally has no org/team scope.
	if spec.BotHome != nil {
		spec.OrgSlug = spec.BotHome.Scope.OrgID
		spec.TeamSlug = spec.BotHome.Scope.TeamID
		spec.UserID = spec.BotHome.Scope.UserID
	}
	go c.provision(ctx, c.backend, spec, a)
	return a
}

func (c *backendNodeClient) EnsureReady(sessionID string) error {
	return c.EnsureReadyContext(context.Background(), sessionID)
}

// EnsureReadyContext joins a shared bounded preparation. Cancelling one waiter
// does not cancel preparation needed by another. A completed attempt is checked
// again on the next call, including backend overlay readiness when running.
func (c *backendNodeClient) EnsureReadyContext(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	if c.state == backendClosed {
		c.mu.Unlock()
		return fmt.Errorf("backend node client: closed")
	}
	if c.sessionID == "" {
		if sessionID == "" {
			c.mu.Unlock()
			return fmt.Errorf("backend node client: no session bound (empty session ID)")
		}
		c.sessionID = sessionID
	}
	if c.managedLocked() {
		lifecycle, lease := c.lifecycle, c.lease
		c.mu.Unlock()
		if lifecycle == nil || lease.Scope == nil {
			return ErrComputeLifecycleBusy
		}
		snapshot := lifecycle.Snapshot()
		if snapshot.State != ComputeActive || snapshot.Token != lease.Token {
			return ErrComputeLifecycleStale
		}
		return nil // acquisition already prepared; never resume a sealed run here
	}
	a := c.attempt
	if c.state != backendPreparing {
		a = c.startPrepareLocked()
	}
	closedDone := c.closedDone
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-closedDone:
		return fmt.Errorf("backend node client: closed")
	case <-a.done:
		c.mu.Lock()
		closed := c.state == backendClosed
		c.mu.Unlock()
		if closed {
			return fmt.Errorf("backend node client: closed")
		}
		return a.err
	}
}

// SetNetworkAllowEndpoints supplies allow rules for the next create snapshot.
// Already captured attempts are immutable; later recovery retains these rules.
func (c *backendNodeClient) SetNetworkAllowEndpoints(endpoints []NetworkAllowEndpoint) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state == backendClosed || c.lifecycle != nil || (c.state != backendUnbound && len(c.networkAllowEndpoints) > 0) {
		return
	}
	c.networkAllowEndpoints = append([]NetworkAllowEndpoint(nil), endpoints...)
}

func (c *backendNodeClient) GetBackend() Backend { return c.backend }

func (c *backendNodeClient) provision(ctx context.Context, backend Backend, spec SessionSpec, a *backendPrepareAttempt) {
	defer a.cancel()
	err := func() error {
		if c.executor != nil {
			e := c.executor
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.identity == nil {
				if e.submitted {
					return fmt.Errorf("sandbox: executor submission unresolved")
				}
				e.submitted = true
				identity, err := backend.(BotRunExecutorBackend).PrepareBotRunExecutor(WithBotExecutorSessionSpec(ctx, spec), e.reservation, e.commit)
				if err != nil {
					return err
				}
				if identity == nil || identity.Reservation != e.reservation {
					return fmt.Errorf("sandbox: executor identity mismatch")
				}
				copied := *identity
				e.identity = &copied
			}
			ready, ok := backend.(BotRunExecutorReadinessBackend)
			if !ok {
				return fmt.Errorf("sandbox: immutable executor readiness unsupported")
			}
			return ready.WaitBotRunExecutorReady(ctx, *e.identity)
		}
		// A new owner is not registered yet on authorization-enforcing backends.
		// Initial creation is intentional, not recovery inferred from an error.
		if a.initial {
			if _, err := backend.CreateSession(ctx, spec); err != nil {
				return fmt.Errorf("backend create session: %w", err)
			}
			a.created = true
			if err := backend.StartSession(ctx, spec.SessionID); err != nil {
				return fmt.Errorf("backend start session: %w", err)
			}
			if err := backend.WaitForSessionReady(ctx, spec.SessionID); err != nil {
				return fmt.Errorf("backend wait for session ready: %w", err)
			}
			return nil
		}
		return prepareBackendSession(ctx, backend, spec)
	}()
	c.mu.Lock()
	defer c.mu.Unlock()
	a.err = err
	if c.state != backendClosed && c.generation == a.generation {
		if err != nil {
			c.state = backendFailed
		} else {
			c.state = backendReady
		}
	}
	close(a.done)
}

func prepareBackendSession(ctx context.Context, backend Backend, spec SessionSpec) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		state, err := backend.SessionState(ctx, spec.SessionID)
		if err != nil {
			return fmt.Errorf("backend inspect session: %w", err)
		}
		switch state {
		case SessionStateGone:
			if _, err := backend.CreateSession(ctx, spec); err != nil {
				return fmt.Errorf("backend create session: %w", err)
			}
			if err := backend.StartSession(ctx, spec.SessionID); err != nil {
				return fmt.Errorf("backend start session: %w", err)
			}
		case SessionStateStopped: // Includes evicted sessions with preserved data.
			if err := backend.StartSession(ctx, spec.SessionID); err != nil {
				return fmt.Errorf("backend start session: %w", err)
			}
		case SessionStateRunning, SessionStateCreating, SessionStateResuming:
			// Running is not sufficient: the overlay/entrypoint must be ready.
		case SessionStateEvicting:
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
				continue
			}
		default:
			return fmt.Errorf("backend session has unsupported state %q", state)
		}
		if err := backend.WaitForSessionReady(ctx, spec.SessionID); err != nil {
			return fmt.Errorf("backend wait for session ready: %w", err)
		}
		return nil
	}
}

// Call executes toolName inside the bound sandbox and returns the raw JSON
// result. If BindSession has not been called (safety net), Call binds
// synchronously first.
//
// Execution shape: one Backend.Exec per call, running `astonish node`.
// Stdin carries a single NDJSON request; stdout carries the ready line plus
// one NDJSON response. Stderr is logged but not propagated — in-sandbox
// logs stay in-sandbox unless debug is explicitly wired.
func (c *backendNodeClient) Call(sessionID, toolName string, args map[string]interface{}) (json.RawMessage, error) {
	c.mu.Lock()
	managed, lease := c.managedLocked(), c.lease
	c.mu.Unlock()
	return c.callRun(sessionID, toolName, args, managed, lease)
}

// callRun dispatches once. When a managed Bot run's compute is lost (gone,
// unresponsive or out of processes), the exact incarnation is replaced after
// this call's operation has been released, and the caller receives
// ErrComputeReplaced. The interrupted command is never replayed.
func (c *backendNodeClient) callRun(sessionID, toolName string, args map[string]interface{}, managed bool, lease ComputeLease) (json.RawMessage, error) {
	raw, err := c.callRunOnce(sessionID, toolName, args, managed, lease)
	var lost *ComputeLostError
	if managed && errors.As(err, &lost) {
		return nil, c.replaceLost(lost)
	}
	return raw, err
}

func (c *backendNodeClient) callRunOnce(sessionID, toolName string, args map[string]interface{}, managed bool, lease ComputeLease) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), nodeCallTimeout(toolName, args))
	defer cancel()
	if managed {
		var finish func()
		var err error
		ctx, finish, err = c.runContext(ctx, lease)
		if err != nil {
			return nil, err
		}
		defer finish()
	} else if err := c.EnsureReadyContext(ctx, sessionID); err != nil {
		return nil, err
	}
	owner := c.SandboxSessionID()

	// Build NDJSON request. Request ID is synthetic — the one-shot Exec
	// only ever sees a single request/response pair, but the node server
	// requires a non-empty id.
	req := nodeRequest{
		ID:   "1",
		Tool: toolName,
		Args: args,
	}
	reqBytes, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal node request: %w", err)
	}
	reqBytes = append(reqBytes, '\n')

	spec := ExecSpec{
		Command: []string{"astonish", "node"},
		Stdin:   bytes.NewReader(reqBytes),
	}
	if managed {
		// Managed launch must resolve to the canonical read-only workload binary,
		// never a PATH-selected executable in the writable overlay.
		spec.Command[0] = "/usr/local/bin/astonish"
	}
	c.mu.Lock()
	if c.workspace != nil {
		spec.WorkDir = c.workspace.MountPath
	}
	c.mu.Unlock()
	res, err := c.backend.Exec(ctx, owner, spec)
	if err != nil {
		err = fmt.Errorf("backend exec: %w", err)
		if managed {
			return nil, c.classifyComputeLoss(ctx, owner, lease, err, nil, nil)
		}
		return nil, err
	}

	if len(res.Stderr) > 0 {
		slog.Debug("backend node stderr", "component", "sandbox",
			"session", shortSession(owner),
			"tool", toolName,
			"stderr", truncate(string(res.Stderr), 512))
	}

	// Parse NDJSON output. The node server emits:
	//   {"ready":true}\n
	//   {"id":"1","result":...}  OR  {"id":"1","error":"..."}\n
	// Skip any line that lacks an "id" field (so the ready line is ignored
	// regardless of ordering), take the first line that has one.
	raw, err := parseNodeResponse(res.Stdout, res.ExitCode)
	if err != nil && managed && errors.Is(err, errNoNodeResponse) {
		return nil, c.classifyComputeLoss(ctx, owner, lease, err, res.Stdout, res.Stderr)
	}
	return raw, err
}

// computeProbeTimeout bounds the liveness probe that separates an ordinary
// failed command from compute that can no longer run anything.
const computeProbeTimeout = 5 * time.Second

// classifyComputeLoss returns execErr unchanged unless the session is gone or
// stopped, or a bounded /bin/true probe also fails. It never retries the call.
func (c *backendNodeClient) classifyComputeLoss(ctx context.Context, owner string, lease ComputeLease, execErr error, stdout, stderr []byte) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return execErr // the run was cancelled or released, not lost
	}
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), computeProbeTimeout)
	defer cancel()
	var cause ComputeLostCause
	if state, err := c.backend.SessionState(probeCtx, owner); err == nil && (state == SessionStateGone || state == SessionStateStopped) {
		cause = ComputeLostGone
	} else {
		res, perr := c.backend.Exec(probeCtx, owner, ExecSpec{Command: []string{"/bin/true"}})
		if perr == nil && res != nil && res.ExitCode == 0 {
			return execErr // compute answers: an ordinary tool failure
		}
		cause = ComputeLostUnresponsive
		parts := []string{string(stdout), string(stderr), execErr.Error()}
		if res != nil {
			parts = append(parts, string(res.Stdout), string(res.Stderr))
		}
		if perr != nil {
			parts = append(parts, perr.Error())
		}
		if processLimitText(parts...) {
			cause = ComputeLostProcessLimit
		}
	}
	processes := 0
	if counter, ok := c.backend.(SessionProcessCounter); ok && cause != ComputeLostGone {
		countCtx, countCancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
		if n, err := counter.SessionProcessCount(countCtx, owner); err == nil {
			processes = n
			c.mu.Lock()
			limit := c.limits.PIDs
			c.mu.Unlock()
			if limit > 0 && n >= limit*3/4 { // near the cap: forks are failing
				cause = ComputeLostProcessLimit
			}
		} else {
			slog.Debug("sandbox process count unavailable", "component", "sandbox", "session", shortSession(owner), "error", err)
		}
		countCancel()
	}
	slog.Warn("sandbox compute lost", "component", "sandbox", "session", shortSession(owner), "cause", cause, "processes", processes, "error", truncate(execErr.Error(), 256))
	return &ComputeLostError{Cause: cause, Processes: processes, Err: execErr, token: lease.Token}
}

// replaceLost replaces the exact lost incarnation of an admitted Bot run. Other
// managed compute (Chat turns) only reports the loss; their turn leases are
// owned by the Chat runtime and are not rebound here.
func (c *backendNodeClient) replaceLost(lost *ComputeLostError) error {
	c.mu.Lock()
	lifecycle, e := c.lifecycle, c.executor
	c.mu.Unlock()
	if lifecycle == nil || e == nil || e.admissionStore == nil {
		return lost
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	lease, err := lifecycle.ReplaceActive(ctx, lost.token)
	if err != nil {
		slog.Warn("sandbox compute replacement failed", "component", "sandbox", "session", shortSession(c.SandboxSessionID()), "cause", lost.Cause, "error", err)
		return fmt.Errorf("%w: replacement failed: %v", lost, err)
	}
	c.mu.Lock()
	if c.successors == nil {
		c.successors = make(map[ComputeRunToken]ComputeLease)
	}
	if lease.Token != lost.token {
		c.successors[lost.token] = lease
	}
	if c.lease.Token == lost.token {
		c.lease = lease
	}
	c.mu.Unlock()
	slog.Info("sandbox compute replaced", "component", "sandbox", "session", shortSession(c.SandboxSessionID()), "cause", lost.Cause)
	return &ComputeReplacedError{Cause: lost.Cause, Processes: lost.Processes}
}

// followLease maps a lease captured before replacement to the run's current
// replacement lease. Unrelated or newer leases are returned unchanged.
func (c *backendNodeClient) followLease(l ComputeLease) ComputeLease {
	c.mu.Lock()
	defer c.mu.Unlock()
	for range 64 {
		next, ok := c.successors[l.Token]
		if !ok {
			return l
		}
		l = next
	}
	return l
}

// close is called by the pool on Cleanup. It destroys the backend session.
// Safe to call multiple times; subsequent calls are no-ops.
func (c *backendNodeClient) close() {
	c.mu.Lock()
	if c.state == backendClosed {
		c.mu.Unlock()
		return
	}
	c.markClosedLocked()
	sessionID, a := c.sessionID, c.attempt
	executor, lifecycle, managed := c.executor, c.lifecycle, c.managedLocked()
	c.mu.Unlock()
	if managed {
		if lifecycle != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := lifecycle.Shutdown(ctx); err != nil {
				slog.Warn("compute shutdown failed", "session", sessionID, "error", err)
			}
		}
		return // never destroy managed compute by a reusable name
	}
	// Cancellation prevents normal backends from creating after teardown. If a
	// backend ignores cancellation, defer destruction until it actually exits.
	destroy := func() {
		if sessionID == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if executor != nil {
			executor.mu.Lock()
			defer executor.mu.Unlock()
			if executor.identity != nil {
				_ = c.backend.(BotRunExecutorBackend).RevokeBotRunExecutor(ctx, *executor.identity)
			}
			return // Never tear down a Bot owner by its reusable canonical name.
		}
		if err := c.backend.DestroySession(ctx, sessionID); err != nil {
			slog.Warn("backend destroy session failed", "component", "sandbox", "session", shortSession(sessionID), "error", err)
		}
	}
	if a != nil {
		select {
		case <-a.done:
		case <-time.After(10 * time.Second):
			slog.Warn("backend node client: preparation did not complete before close", "component", "sandbox", "session", shortSession(sessionID))
			go func() { <-a.done; destroy() }()
			return
		}
	}
	destroy()
}

// markClosedLocked is terminal: a late preparation cannot publish ready.
func (c *backendNodeClient) markClosedLocked() {
	c.state = backendClosed
	if c.closedDone == nil {
		c.closedDone = make(chan struct{})
	}
	close(c.closedDone)
	if c.attempt != nil {
		c.attempt.cancel()
	}
}

// discard marks the client unusable without destroying the stable owner.
func (c *backendNodeClient) discard() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != backendClosed {
		c.markClosedLocked()
	}
}

// maxNodeResponseLineBytes bounds one NDJSON line, excluding its LF/CRLF
// delimiter. Tool results routinely exceed bufio.Scanner's 64 KiB default.
const maxNodeResponseLineBytes = 10 * 1024 * 1024

// parseNodeResponse scans NDJSON stdout for the first response line with an
// "id" field and returns its Result / Error. The ready message is ignored
// (it has no id). exitCode is included in the error when there is no parsable
// response — helps operators diagnose container-side panics.
//
// The implementation is line-oriented: it splits stdout on newlines, attempts
// JSON unmarshal per line, and silently skips lines that are not valid JSON.
// This makes it robust to non-JSON prefix garbage (e.g. ANSI banners, locale
// messages, debug prints) that may appear on stdout before or between the
// protocol messages.
func parseNodeResponse(stdout []byte, exitCode int) (json.RawMessage, error) {
	scanner := bufio.NewScanner(bytes.NewReader(stdout))
	// Allow the full JSON budget plus CRLF. Check the actual token length
	// separately so the delimiter allowance cannot admit oversized JSON.
	scanner.Buffer(make([]byte, 64*1024), maxNodeResponseLineBytes+2)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) > maxNodeResponseLineBytes {
			return nil, fmt.Errorf("backend exec: node response line exceeds %d bytes (exit=%d)", maxNodeResponseLineBytes, exitCode)
		}
		if len(line) == 0 {
			continue
		}

		// Fast reject: valid NDJSON always starts with '{'.
		if line[0] != '{' {
			continue
		}

		var probe struct {
			ID     string          `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  string          `json:"error"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			// Looks like it starts with '{' but isn't valid JSON — skip.
			continue
		}
		if probe.ID == "" {
			continue // ready line or diagnostic
		}
		if probe.Error != "" {
			return nil, fmt.Errorf("node: %s", probe.Error)
		}
		return probe.Result, nil
	}
	if err := scanner.Err(); err != nil {
		if err == bufio.ErrTooLong {
			return nil, fmt.Errorf("backend exec: node response line exceeds %d bytes (exit=%d): %w", maxNodeResponseLineBytes, exitCode, err)
		}
		return nil, fmt.Errorf("backend exec: scan node response (exit=%d): %w", exitCode, err)
	}
	// If we get here, no valid response line was found.
	// Include a truncated sample of stdout for diagnostic context.
	sample := string(stdout)
	if len(sample) > 256 {
		sample = sample[:256] + "..."
	}
	return nil, fmt.Errorf("%w in stdout (exit=%d, %d bytes, sample=%q)",
		errNoNodeResponse, exitCode, len(stdout), sample)
}

func shortSession(s string) string {
	if len(s) <= 8 {
		return s
	}
	return s[:8]
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---------------------------------------------------------------------------
// Pool
// ---------------------------------------------------------------------------

// backendPool is a ToolNodePool backed by a single sandbox.Backend. One pool
// per flow/chat context; the pool manages per-session *backendNodeClient
// instances and destroys them on Cleanup.
//
// The pool does NOT own the Backend. Multiple pools may share a Backend
// (e.g. one pool per concurrent flow), and the Backend outlives any pool.
// Cleanup only tears down sessions created by this pool's clients.
type backendPool struct {
	backend       Backend
	limits        ResourceLimits
	registry      *SessionRegistry
	computeConfig BackendPoolComputeConfig

	mu         sync.Mutex
	clients    map[string]*backendNodeClient // keyed by sessionID
	workspaces map[string]*SessionWorkspace
	homes      map[string]*BotHomeBinding // staged without pinning template selection
	// sessionLimits overrides limits for individual sessions (Code Cloud
	// per-project sizing). Zero fields fall back to limits.
	sessionLimits map[string]ResourceLimits
	executors  map[string]*botPoolExecutor
	// retained sessions outlive the pool: Shutdown/Cleanup discards their
	// clients instead of destroying the backend session (Code Cloud
	// sessions keep their container and overlay across daemon restarts).
	retained       map[string]bool
	closed         bool
	watchdogCancel context.CancelFunc
	watchdogDone   chan struct{}
}

type botPoolExecutor struct {
	mu               sync.Mutex
	reservation      store.BotExecutorReservation
	commit           BotExecutorCommit
	submitted        bool
	identity         *store.BotExecutorIdentity
	admissionStore   store.BotExecutorAdmissionStore
	admissionContext context.Context
	intent           store.BotExecutorSubmissionIntent
	confirmRelease   func(context.Context, store.BotExecutorReleaseProof) error
	// replaced records a mid-run compute replacement. The durable identity
	// names the lost object, so only destructive release is valid afterwards.
	replaced bool
}

func (p *backendPool) BindBotRunExecutor(sessionID string, r store.BotExecutorReservation, commit BotExecutorCommit) error {
	h, err := BotExecutorHome(r)
	if err != nil {
		return err
	}
	if sessionID != r.CanonicalSessionID || commit == nil {
		return fmt.Errorf("sandbox: invalid executor binding")
	}
	if _, ok := p.backend.(BotRunExecutorBackend); !ok {
		return store.ErrBotUnsupported
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return fmt.Errorf("sandbox: pool closed")
	}
	if p.executors == nil {
		p.executors = make(map[string]*botPoolExecutor)
	}
	if old := p.executors[sessionID]; old != nil {
		if old.reservation == r {
			return nil
		}
		return fmt.Errorf("sandbox: executor binding immutable")
	}
	if old := p.homes[sessionID]; old != nil && !old.Equal(h) {
		return fmt.Errorf("sandbox: executor Home conflict")
	}
	e := &botPoolExecutor{reservation: r, commit: commit}
	if c := p.clients[sessionID]; c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.state != backendUnbound || c.sessionID != sessionID || (c.botHome != nil && !c.botHome.Equal(h)) {
			return fmt.Errorf("sandbox: executor must bind before preparation")
		}
		c.executor, c.botHome = e, h
	}
	if p.homes == nil {
		p.homes = make(map[string]*BotHomeBinding)
	}
	p.homes[sessionID], p.executors[sessionID] = h, e
	return nil
}

// Release drops only aliases carrying this exact reservation. SQL revocation
// must already be committed; it never removes a newer canonical owner's client.
func (p *backendPool) ReleaseBotRunExecutor(identity store.BotExecutorIdentity) error {
	b, ok := p.backend.(BotRunExecutorBackend)
	if !ok {
		return store.ErrBotUnsupported
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p.mu.Lock()
	c := p.clients[identity.Reservation.CanonicalSessionID]
	p.mu.Unlock()
	if c != nil {
		c.mu.Lock()
		e, lifecycle, lease := c.executor, c.lifecycle, c.lease
		managed := e != nil && e.admissionStore != nil && e.reservation == identity.Reservation
		c.mu.Unlock()
		if managed && lifecycle != nil {
			if err := lifecycle.CancelAndJoin(ctx, lease.Token); err != nil {
				return err
			}
		}
	}
	if err := p.discardBotRunExecutor(ctx, identity.Reservation); err != nil {
		return err
	}
	return b.RevokeBotRunExecutor(ctx, identity)
}

func (p *backendPool) DiscardBotRunExecutor(r store.BotExecutorReservation) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return p.discardBotRunExecutor(ctx, r)
}

// Keep entries until cancellation is joined so an unsuccessful join is retryable.
func (p *backendPool) discardBotRunExecutor(ctx context.Context, r store.BotExecutorReservation) error {
	p.mu.Lock()
	seen := make(map[*backendNodeClient]bool)
	for _, c := range p.clients {
		if c.executor != nil && c.executor.reservation == r {
			seen[c] = true
		}
	}
	p.mu.Unlock()
	for c := range seen {
		c.discard()
		c.mu.Lock()
		a := c.attempt
		c.mu.Unlock()
		if a != nil {
			select {
			case <-a.done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, c := range p.clients {
		if seen[c] {
			delete(p.clients, id)
		}
	}
	sid := r.CanonicalSessionID
	if e := p.executors[sid]; e != nil && e.reservation == r {
		delete(p.executors, sid)
		delete(p.homes, sid)
	}
	return nil
}

// NewBackendPool constructs a ToolNodePool backed by the given Backend.
// Passing a nil backend returns nil so callers can check for nil pool
// regardless of backend kind.
//
// limits is the per-session resource cap applied on CreateSession. Pass
// EffectiveLimits(&cfg.Sandbox) for parity with the Incus path.
func NewBackendPool(b Backend, limits ResourceLimits, registries ...*SessionRegistry) ToolNodePool {
	if b == nil {
		return nil
	}
	var registry *SessionRegistry
	if len(registries) > 0 {
		registry = registries[0]
	}
	return &backendPool{
		backend:  b,
		limits:   limits,
		registry: registry,
		clients:  make(map[string]*backendNodeClient),
		retained: make(map[string]bool),
	}
}

// SessionRetainer is implemented by pools whose sessions can be marked to
// survive pool shutdown.
type SessionRetainer interface {
	RetainSession(sessionID string)
}

// RetainPoolSession marks sessionID as durable on pools that support it:
// pool Shutdown/Cleanup then drops the client without destroying the
// backend session. Explicit DestroySession is unaffected.
func RetainPoolSession(pool ToolNodePool, sessionID string) {
	if r, ok := pool.(SessionRetainer); ok && sessionID != "" {
		r.RetainSession(sessionID)
	}
}

// RetainSession implements SessionRetainer. The mark lives until Remove (the
// explicit delete path) and only affects pool Shutdown/Cleanup. Retained
// sessions are unmanaged clients, so the idle watchdog (EvictIdleRuns, which
// only drives managed compute lifecycles) never evicts them.
func (p *backendPool) RetainSession(sessionID string) {
	if sessionID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.retained == nil {
		p.retained = make(map[string]bool)
	}
	p.retained[sessionID] = true
}

// SetBotHome must run before BindSession/EnsureReady. Rebinding the same value
// is idempotent; changing a prepared owner is rejected, including via aliases.
func (p *backendPool) SetBotHome(sessionID string, binding *BotHomeBinding) error {
	if binding == nil {
		return nil
	}
	if err := binding.Validate(); err != nil {
		return err
	}
	if _, ok := p.backend.(BotHomeBackend); !ok || p.backend.Kind() != binding.Backend {
		return ErrBotHomeUnsupported
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || sessionID == "" {
		return fmt.Errorf("sandbox: bot home requires an open pool and session ID")
	}
	if p.workspaces[sessionID] != nil {
		return fmt.Errorf("sandbox: conflicting session workspace")
	}
	c := p.clients[sessionID]
	if c == nil {
		if p.homes == nil {
			p.homes = make(map[string]*BotHomeBinding)
		}
		if old := p.homes[sessionID]; old != nil && !old.Equal(binding) {
			return fmt.Errorf("sandbox: bot home binding is immutable")
		}
		p.homes[sessionID] = binding.Clone()
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.workspace != nil {
		return fmt.Errorf("sandbox: conflicting session workspace")
	}
	if c.botHome.Equal(binding) {
		return nil
	}
	if c.state != backendUnbound || c.lifecycle != nil || c.botHome != nil {
		return fmt.Errorf("sandbox: bot home binding is immutable after binding or preparation")
	}
	c.botHome = binding.Clone()
	return nil
}

func (p *backendPool) GetOrCreate(sessionID string) ToolNodeClient {
	return p.getOrCreate(sessionID, "", nil, "")
}

func (p *backendPool) GetOrCreateWithTemplate(sessionID, template string) ToolNodeClient {
	return p.getOrCreate(sessionID, template, nil, "")
}

func (p *backendPool) GetOrCreateWithChain(sessionID, template string, chain []string) ToolNodeClient {
	return p.getOrCreate(sessionID, template, chain, "")
}

func (p *backendPool) GetOrCreateWithImage(sessionID, template string, chain []string, image string) ToolNodeClient {
	return p.getOrCreate(sessionID, template, chain, image)
}

// GetBackend returns the underlying Backend used by this pool. MCP lazy
// toolsets use this to create BackendMCPTransport instances for interactive
// exec streams into sandbox sessions.
func (p *backendPool) GetBackend() Backend {
	return p.backend
}

func (p *backendPool) SetSessionScope(sessionID, orgSlug, teamSlug string) {
	if p.registry != nil {
		p.registry.SetSessionScope(sessionID, orgSlug, teamSlug)
	}
}

// mergeLimits overlays the non-zero CPU and memory fields of override on base.
func mergeLimits(base, override ResourceLimits) ResourceLimits {
	out := base
	if override.CPUs > 0 {
		out.CPUs = override.CPUs
	}
	if override.MemoryMiB > 0 {
		out.MemoryMiB = override.MemoryMiB
	}
	return out
}

// limitsForLocked returns the effective limits for sessionID. p.mu must be held.
func (p *backendPool) limitsForLocked(sessionID string) ResourceLimits {
	if o, ok := p.sessionLimits[sessionID]; ok {
		return mergeLimits(p.limits, o)
	}
	return p.limits
}

// SetSessionLimits overrides the CPU and memory limits used when this pool
// creates (or recreates) sessionID. Zero fields fall back to the pool
// default. An existing client picks the new value up for later recreates.
func (p *backendPool) SetSessionLimits(sessionID string, l ResourceLimits) {
	if sessionID == "" {
		return
	}
	p.mu.Lock()
	if p.sessionLimits == nil {
		p.sessionLimits = make(map[string]ResourceLimits)
	}
	p.sessionLimits[sessionID] = l
	merged := mergeLimits(p.limits, l)
	c := p.clients[sessionID]
	p.mu.Unlock()
	// Lock the client after releasing the pool lock so the pool → client
	// lock order is never held at once here.
	if c != nil {
		c.mu.Lock()
		c.limits = merged
		c.mu.Unlock()
	}
}

// DefaultLimits returns the pool-wide session limits.
func (p *backendPool) DefaultLimits() ResourceLimits { return p.limits }

// sessionLimitsSetter is implemented by pools with per-session limits.
type sessionLimitsSetter interface {
	SetSessionLimits(sessionID string, l ResourceLimits)
	DefaultLimits() ResourceLimits
}

// SetPoolSessionLimits sets a per-session limits override on pools that
// support it and is a no-op otherwise.
func SetPoolSessionLimits(pool ToolNodePool, sessionID string, l ResourceLimits) {
	if s, ok := pool.(sessionLimitsSetter); ok {
		s.SetSessionLimits(sessionID, l)
	}
}

// PoolDefaultLimits returns the pool-wide session limits, or zero limits
// when the pool does not expose them.
func PoolDefaultLimits(pool ToolNodePool) ResourceLimits {
	if s, ok := pool.(sessionLimitsSetter); ok {
		return s.DefaultLimits()
	}
	return ResourceLimits{}
}

func (p *backendPool) getOrCreate(sessionID, template string, chain []string, image string) ToolNodeClient {
	if sessionID == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	if c, ok := p.clients[sessionID]; ok {
		// Template is pinned at create time (LazyNodeClient contract).
		// Silently ignore a mismatched override on re-fetch.
		if template != "" && template != c.templateID {
			slog.Debug("backend pool: ignoring template override on existing client",
				"component", "sandbox",
				"session", shortSession(sessionID),
				"existing", c.templateID,
				"requested", template)
		}
		return c.view()
	}
	c := newBackendNodeClient(p.backend, template, chain, image, p.limitsForLocked(sessionID), nil)
	c.sessionID = sessionID // pin before any aliased child can bind
	c.botHome = p.homes[sessionID].Clone()
	c.workspace = cloneSessionWorkspace(p.workspaces[sessionID])
	c.computeConfig = p.computeConfig
	delete(p.workspaces, sessionID)
	c.executor = p.executors[sessionID]
	delete(p.homes, sessionID)
	p.clients[sessionID] = c
	return c.view()
}

// Remove drops the cached client for sessionID (and any Alias entries that
// share the same client). Does NOT destroy the backend session — callers
// that own lifecycle (adaptive DestroySandbox) destroy first, then Remove.
func (p *backendPool) Remove(sessionID string) {
	if sessionID == "" {
		return
	}
	p.mu.Lock()
	delete(p.homes, sessionID)
	delete(p.workspaces, sessionID)
	delete(p.retained, sessionID)
	c, ok := p.clients[sessionID]
	if !ok {
		p.mu.Unlock()
		return
	}
	c.mu.Lock()
	managed := c.managedLocked()
	c.mu.Unlock()
	if managed {
		p.mu.Unlock()
		return
	}
	for id, other := range p.clients {
		if other == c {
			delete(p.clients, id)
		}
	}
	p.mu.Unlock()
	c.discard()
}

// Cleanup destroys every client the pool vended, then marks the pool
// closed. After Cleanup, GetOrCreate returns nil. The pool's Backend is
// NOT closed (it is not owned).
func (p *backendPool) Cleanup() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.Shutdown(ctx); err != nil {
		slog.Warn("backend pool shutdown failed", "error", err)
	}
}

// Alias maps a child session ID to the same backendNodeClient as the parent
// session. This enables sub-agents (which get fresh session IDs via
// delegate_task) to share the parent's sandbox pod instead of creating a new
// one. Thread-safe.
//
// If the parent session has no client yet, Alias is a no-op — the child will
// create its own sandbox via getOrCreate on the first tool call.
func (p *backendPool) Alias(childSessionID, parentSessionID string) {
	if childSessionID == "" || parentSessionID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	parent, ok := p.clients[parentSessionID]
	if !ok || parent == nil {
		return
	}
	p.clients[childSessionID] = parent
}

// Compile-time assertions mirroring node_interfaces.go's block for
// *LazyNodeClient. Keep these next to the concrete types so breakage
// surfaces at the defining package, not the consumer.
var (
	_ ToolNodeClient = (*backendNodeClient)(nil)
	_ ToolNodePool   = (*backendPool)(nil)
	_ ToolNodePool   = (*singleClientPool)(nil)
)

// NewPinnedBackendClient creates a backend node client with optional session env
// for fleet sessions that pin to a single sandbox session ID.
func NewPinnedBackendClient(b Backend, templateID string, sessionEnv map[string]string, limits ResourceLimits) ToolNodeClient {
	return newBackendNodeClient(b, templateID, nil, "", limits, sessionEnv)
}

// singleClientPool implements ToolNodePool with one pre-bound client (fleet sessions).
type singleClientPool struct {
	client  ToolNodeClient
	backend Backend
	closed  bool
}

// NewSingleClientPool returns a ToolNodePool that always vends the same client.
func NewSingleClientPool(client ToolNodeClient, backend Backend) ToolNodePool {
	return &singleClientPool{client: client, backend: backend}
}

func (p *singleClientPool) GetOrCreate(_ string) ToolNodeClient {
	if p == nil || p.closed {
		return nil
	}
	return p.client
}

func (p *singleClientPool) GetOrCreateWithTemplate(_ string, _ string) ToolNodeClient {
	return p.GetOrCreate("")
}

func (p *singleClientPool) GetOrCreateWithChain(_ string, _ string, _ []string) ToolNodeClient {
	return p.GetOrCreate("")
}

func (p *singleClientPool) GetOrCreateWithImage(_ string, _ string, _ []string, _ string) ToolNodeClient {
	return p.GetOrCreate("")
}

func (p *singleClientPool) GetBackend() Backend {
	if p == nil {
		return nil
	}
	return p.backend
}

func (p *singleClientPool) Cleanup() {
	p.closed = true
}

func (p *singleClientPool) Alias(_, _ string) {}

// Remove is a no-op for fleet single-client pools (the client is pinned).
func (p *singleClientPool) Remove(_ string) {}

// SetSessionScope is a no-op for fleet single-client pools. Fleet sessions bind
// their own registry and org/team at wiring time (wireFleetSandbox), so there
// is no per-session tenant resolution to perform here.
func (p *singleClientPool) SetSessionScope(_, _, _ string) {}

func cloneSessionWorkspace(w *SessionWorkspace) *SessionWorkspace {
	if w == nil {
		return nil
	}
	c := *w
	return &c
}

// BindSessionWorkspace stages trusted, immutable storage before any preparation.
func (p *backendPool) BindSessionWorkspace(id string, binding store.FileStorageBinding) error {
	return p.BindSessionWorkspaceAt(id, binding, DefaultSessionWorkspaceMount)
}

// BindSessionWorkspaceAt accepts only a trusted launch-time work directory.
func (p *backendPool) BindSessionWorkspaceAt(id string, binding store.FileStorageBinding, mountPath string) error {
	w := &SessionWorkspace{Binding: binding, MountPath: mountPath}
	if err := w.Validate(); err != nil {
		return err
	}
	if binding.ResourceID != id || binding.BackendID != string(p.backend.Kind()) {
		return fmt.Errorf("sandbox: workspace identity mismatch")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || id == "" {
		return fmt.Errorf("sandbox: workspace requires open pool")
	}
	if p.workspaces == nil {
		p.workspaces = make(map[string]*SessionWorkspace)
	}
	if c := p.clients[id]; c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.workspace != nil && *c.workspace == *w {
			return nil
		}
		if c.state != backendUnbound || c.lifecycle != nil || c.workspace != nil || c.botHome != nil {
			return fmt.Errorf("sandbox: workspace is immutable after preparation")
		}
		c.workspace = w
		return nil
	}
	if p.homes[id] != nil {
		return fmt.Errorf("sandbox: conflicting bot workspace")
	}
	if old := p.workspaces[id]; old != nil && *old != *w {
		return fmt.Errorf("sandbox: workspace is immutable")
	}
	p.workspaces[id] = w
	return nil
}

// managedLocked intentionally excludes released Chat bindings and local Code.
func (c *backendNodeClient) managedLocked() bool {
	return c.workspace != nil && c.workspace.Binding.Adapter == store.SharedFilesV1 || c.botHome != nil && strings.HasPrefix(c.botHome.Ref, botSharedRef)
}

// A view captures an epoch when fetched, not when a delayed callback executes.
// Fetching before admission fails closed; callers must fetch again after Acquire.
type computeRunClient struct {
	client *backendNodeClient
	lease  ComputeLease
}

func (c *backendNodeClient) view() ToolNodeClient {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.managedLocked() {
		return c
	}
	return &computeRunClient{client: c, lease: c.lease}
}
func (v *computeRunClient) SandboxSessionID() string { return v.client.SandboxSessionID() }
func (v *computeRunClient) GetBackend() Backend      { return v.client.backend }
func (v *computeRunClient) BindSession(string)       {} // metadata is already pinned
func (v *computeRunClient) EnsureReady(id string) error {
	return v.EnsureReadyContext(context.Background(), id)
}
func (v *computeRunClient) EnsureReadyContext(ctx context.Context, _ string) error {
	ctx, finish, err := v.client.runContext(ctx, v.client.followLease(v.lease))
	if err != nil {
		return err
	}
	defer finish()
	return ctx.Err()
}
func (v *computeRunClient) SetNetworkAllowEndpoints(e []NetworkAllowEndpoint) {
	v.client.SetNetworkAllowEndpoints(e)
}
func (v *computeRunClient) Call(id, tool string, args map[string]interface{}) (json.RawMessage, error) {
	return v.client.callRun(id, tool, args, true, v.client.followLease(v.lease))
}

func (c *backendNodeClient) runContext(ctx context.Context, lease ComputeLease) (context.Context, func(), error) {
	c.mu.Lock()
	lifecycle, owner, closed := c.lifecycle, c.sessionID, c.state == backendClosed
	admitted := c.lease
	c.mu.Unlock()
	if closed {
		return nil, nil, ErrComputeLifecycleClosed
	}
	if lifecycle == nil || lease.Scope == nil {
		return nil, nil, ErrComputeLifecycleBusy
	}
	snapshot := lifecycle.Snapshot()
	if snapshot.Token != lease.Token {
		return nil, nil, ErrComputeLifecycleStale
	}
	if snapshot.State != ComputeActive {
		return nil, nil, ErrComputeLifecycleBusy
	}
	if admitted.Token != lease.Token || admitted.Scope == nil {
		return nil, nil, ErrComputeLifecycleStale
	}
	opCtx, finish, err := admitted.Scope.BeginOperation(ctx, lease.Token)
	if err != nil {
		return nil, nil, err
	}
	if b, ok := c.backend.(ComputeRunContextBackend); ok {
		bound, err := b.ComputeRunContext(opCtx, owner, lease.Token)
		if err != nil {
			finish()
			return nil, nil, err
		}
		return bound, finish, nil
	}
	if b, ok := c.backend.(ComputeRunContextBinder); ok {
		return b.BindComputeRunContext(opCtx, lease.Token), finish, nil
	}
	finish()
	return nil, nil, ErrComputeContainmentUnsupported
}

func (c *backendNodeClient) lifecycleLocked() (*ComputeLifecycle, error) {
	if c.lifecycle != nil {
		return c.lifecycle, nil
	}
	if !c.managedLocked() {
		return nil, ErrComputeContainmentUnsupported
	}
	b, ok := c.backend.(ComputeRunBackend)
	if !ok {
		return nil, ErrComputeContainmentUnsupported
	}
	if _, ok := c.backend.(ComputeRunContextBackend); !ok {
		if _, ok := c.backend.(ComputeRunContextBinder); !ok {
			return nil, ErrComputeContainmentUnsupported
		}
	}
	// Durable Bot executor submission cannot be replaced by generic session creation.
	// Until the backend's durable admission includes this epoch, reject rather than
	// skip the SQL fence or adopt a preexisting executor.
	if c.executor != nil && c.executor.admissionStore == nil {
		return nil, ErrComputeContainmentUnsupported
	}
	var owner ComputeOwner
	if c.workspace != nil {
		binding := c.workspace.Binding
		owner = ComputeOwner{Kind: ComputeOwnerChat, OrgID: binding.OrgID, Scope: binding.ResourceScope, OwnerID: binding.OwnerID, ResourceID: binding.ResourceID}
	} else {
		scope := c.botHome.Scope
		owner = ComputeOwner{Kind: ComputeOwnerBot, OrgID: scope.OrgID, Scope: store.FileResourceTeam, OwnerID: scope.TeamID, ResourceID: scope.BotID}
		if scope.TeamID == "" {
			owner.OrgID = "local"
			owner.Scope = store.FileResourceUser
			owner.OwnerID = scope.UserID
		}
		if c.executor != nil {
			r := c.executor.reservation
			owner.OrgID = r.HomeScope.OrgID
			owner.Scope, owner.OwnerID = store.FileResourceUser, r.HomeScope.UserID
			if r.Home.Scope == store.BotScopeTeam {
				owner.Scope, owner.OwnerID = store.FileResourceTeam, r.HomeScope.TeamID
			}
		}
	}
	spec := SessionSpec{SessionID: c.sessionID, Type: SessionTypeChat, TemplateID: c.templateID, LayerChain: append([]string(nil), c.layerChain...), Image: c.image, Limits: c.limits, Env: clonePoolEnv(c.sessionEnv), BotHome: c.botHome.Clone(), Workspace: cloneSessionWorkspace(c.workspace), NetworkAllowEndpoints: append([]NetworkAllowEndpoint(nil), c.networkAllowEndpoints...)}
	if spec.BotHome != nil {
		spec.OrgSlug = spec.BotHome.Scope.OrgID
		spec.TeamSlug = spec.BotHome.Scope.TeamID
		spec.UserID = spec.BotHome.Scope.UserID
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	recipe := RecipeDigest(fmt.Sprintf("%x", sha256.Sum256(raw)))
	if c.executor != nil {
		bridge, ok := c.backend.(BotComputeAdmissionBackend)
		if !ok {
			return nil, ErrComputeContainmentUnsupported
		}
		spec, c.executor.intent, err = bridge.BotComputeAdmissionSpec(c.executor.admissionContext, c.executor.reservation, spec)
		if err != nil {
			return nil, err
		}
		recipe = RecipeDigest(c.executor.intent.RecipeDigest)
	}
	cfg := c.computeConfig
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 15 * time.Minute
	}
	if cfg.CleanupTimeout <= 0 {
		cfg.CleanupTimeout = 30 * time.Second
	}
	lifecycle, err := NewComputeLifecycle(ComputeLifecycleConfig{Owner: owner, Recipe: recipe, IdleTimeout: cfg.IdleTimeout, CleanupTimeout: cfg.CleanupTimeout, Now: cfg.Now, Callbacks: &ComputeLifecycleCallbacks{
		Acquire: func(ctx context.Context, t ComputeRunToken, prev *ComputeRunToken) error {
			return b.AcquireComputeRun(ctx, spec.SessionID, spec, t, prev)
		},
		TerminateAndVerify: func(ctx context.Context, t ComputeRunToken) error {
			if err := b.TerminateComputeRun(ctx, spec.SessionID, t); err != nil {
				return err
			}
			verifier, ok := c.backend.(ComputeRunRevocationVerifier)
			if !ok {
				return ErrComputeContainmentUnsupported
			}
			return verifier.VerifyComputeRunRevoked(ctx, spec.SessionID, t)
		},
		Destroy: func(ctx context.Context, t ComputeRunToken) error {
			err := b.DestroyComputeRun(ctx, spec.SessionID, t)
			// The session browser lived in this compute; it is gone with it.
			ResetSessionBrowser(c.backend, spec.SessionID)
			return err
		},
		Stop: func(ctx context.Context, t ComputeRunToken) error {
			err := b.StopComputeRun(ctx, spec.SessionID, t)
			ResetSessionBrowser(c.backend, spec.SessionID)
			return err
		},
	}})
	if err == nil {
		if c.executor != nil {
			lifecycle.cfg.Callbacks.AcquireAuthority = func(ctx context.Context, provisional ComputeRunToken, previous *ComputeRunToken) (ComputeRunToken, error) {
				e := c.executor
				e.mu.Lock()
				if previous != nil {
					e.intent.Incarnation = uuid.UUID(previous.Incarnation)
				}
				defer e.mu.Unlock()
				if isComputeReplacement(ctx) && previous == nil {
					// Mid-run replacement of lost compute reuses the run's committed
					// admission under its current lease fence. No new durable
					// submission is made; only a fresh incarnation is launched.
					if !e.submitted || e.identity == nil {
						return provisional, store.ErrBotConflict
					}
					if _, err := e.admissionStore.GetBotRunExecutorAdmission(e.admissionContext, e.reservation.BotID, e.reservation.RunID, e.reservation.Fence); err != nil {
						return provisional, fmt.Errorf("replacement admission: %w", err)
					}
					admitted := ComputeRunToken{Owner: owner, Recipe: recipe, Incarnation: provisional.Incarnation, Epoch: provisional.Epoch, RunID: e.reservation.RunID}
					if err := b.AcquireComputeRun(ctx, spec.SessionID, spec, admitted, nil); err != nil {
						return admitted, err
					}
					// The durable identity still names the admitted (lost) object;
					// warm release cannot be proven for a replacement.
					e.replaced = true
					return admitted, nil
				}
				if e.submitted {
					return provisional, store.ErrBotConflict
				}
				e.submitted = true // unknown submission is never replayable
				var admitted = provisional
				identity, submitErr := e.admissionStore.WithBotRunExecutorAdmissionCommit(e.admissionContext, e.reservation, e.intent, func(a store.BotExecutorAdmission) (*store.BotExecutorIdentity, error) {
					if a.Reservation != e.reservation || a.Intent != e.intent {
						return nil, fmt.Errorf("callback admission differs: %w", store.ErrBotConflict)
					}
					admitted = ComputeRunToken{Owner: owner, Recipe: recipe, Incarnation: ComputeIncarnation(a.Intent.Incarnation), Epoch: ComputeRunEpoch(a.Epoch), RunID: a.Reservation.RunID}
					if a.PreviousRelease != nil {
						proof := a.PreviousRelease
						prev := ComputeRunToken{Owner: owner, Recipe: recipe, Incarnation: ComputeIncarnation(proof.Ownership.Incarnation), Epoch: ComputeRunEpoch(proof.Epoch), RunID: proof.RunID}
						if previous == nil || *previous != prev {
							return nil, store.ErrBotConflict
						}
						previous = &prev
						physical, err := c.backend.(BotComputeAdmissionBackend).BotComputeIdentity(ctx, a.Reservation, prev)
						if err != nil {
							return nil, err
						}
						ownership, err := a.Intent.Bind(*physical)
						if err != nil || ownership != proof.Ownership {
							return nil, store.ErrBotConflict
						}
					} else if previous != nil {
						return nil, store.ErrBotConflict
					}
					if err := b.AcquireComputeRun(ctx, spec.SessionID, spec, admitted, previous); err != nil {
						return nil, err
					}
					return c.backend.(BotComputeAdmissionBackend).BotComputeIdentity(ctx, a.Reservation, admitted)
				})
				if submitErr == nil {
					e.identity = identity
				}
				if submitErr != nil {
					return admitted, fmt.Errorf("durable Bot admission: %w", submitErr)
				}
				return admitted, nil
			}
			lifecycle.cfg.Callbacks.ConfirmRelease = func(ctx context.Context, token ComputeRunToken) error {
				e := c.executor
				if e.identity == nil || e.confirmRelease == nil {
					return store.ErrBotUnsupported
				}
				ownership, err := e.intent.Bind(*e.identity)
				if err != nil {
					return err
				}
				return e.confirmRelease(ctx, store.BotExecutorReleaseProof{Ownership: ownership, RunID: token.RunID, RunFence: e.reservation.Fence, Epoch: uint64(token.Epoch), Generation: e.reservation.Generation})
			}
		}
		c.lifecycle = lifecycle
	}
	return lifecycle, err
}
func clonePoolEnv(env map[string]string) map[string]string {
	copy := make(map[string]string, len(env))
	for k, v := range env {
		copy[k] = v
	}
	return copy
}

func (p *backendPool) runClient(id string) (*backendNodeClient, error) {
	if p.GetOrCreate(id) == nil {
		return nil, ErrComputeLifecycleClosed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrComputeLifecycleClosed
	}
	return p.clients[id], nil
}
func (p *backendPool) AcquireRun(ctx context.Context, id string) (ComputeLease, error) {
	c, err := p.runClient(id)
	if err != nil {
		return ComputeLease{}, err
	}
	c.mu.Lock()
	if c.state == backendClosed {
		c.mu.Unlock()
		return ComputeLease{}, ErrComputeLifecycleClosed
	}
	lifecycle, err := c.lifecycleLocked()
	c.mu.Unlock()
	if err != nil {
		return ComputeLease{}, err
	}
	snapshot := lifecycle.Snapshot()
	lease, err := lifecycle.Acquire(ctx, snapshot.Token.Owner, snapshot.Token.Recipe)
	if err != nil {
		return ComputeLease{}, err
	}
	c.mu.Lock()
	c.lease = lease
	c.mu.Unlock()
	p.startIdleWatchdog()
	return lease, nil
}
func (p *backendPool) runLifecycle(id string) (*ComputeLifecycle, error) {
	p.mu.Lock()
	c := p.clients[id]
	p.mu.Unlock()
	if c == nil {
		return nil, ErrComputeLifecycleStale
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lifecycle == nil {
		return nil, ErrComputeLifecycleStale
	}
	return c.lifecycle, nil
}
func (p *backendPool) ReleaseRun(ctx context.Context, id string, t ComputeRunToken) error {
	lifecycle, err := p.runLifecycle(id)
	if err != nil {
		return err
	}
	return lifecycle.Release(ctx, t)
}
func (p *backendPool) CancelRun(ctx context.Context, id string, t ComputeRunToken) error {
	lifecycle, err := p.runLifecycle(id)
	if err != nil {
		return err
	}
	return lifecycle.CancelAndJoin(ctx, t)
}
func (p *backendPool) RegisterRunCloser(id string, t ComputeRunToken, closer func(context.Context) error) error {
	lifecycle, err := p.runLifecycle(id)
	if err != nil {
		return err
	}
	return lifecycle.RegisterCloseRun(t, closer)
}
func (p *backendPool) RunContext(ctx context.Context, id string, lease ComputeLease) (context.Context, func(), error) {
	p.mu.Lock()
	c := p.clients[id]
	p.mu.Unlock()
	if c == nil {
		return nil, nil, ErrComputeLifecycleStale
	}
	return c.runContext(ctx, lease)
}

// ConfigureComputeLifecycle is metadata-only and must precede client creation.
func (p *backendPool) ConfigureComputeLifecycle(cfg BackendPoolComputeConfig) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || len(p.clients) > 0 {
		return ErrComputeLifecycleBusy
	}
	p.computeConfig = cfg
	return nil
}

// EvictIdleRuns is the daemon watchdog tick, not a file-access activity refresh.
func (p *backendPool) EvictIdleRuns(ctx context.Context) error {
	p.mu.Lock()
	slots := make(map[*ComputeLifecycle]struct{})
	for _, c := range p.clients {
		c.mu.Lock()
		if c.lifecycle != nil {
			slots[c.lifecycle] = struct{}{}
		}
		c.mu.Unlock()
	}
	p.mu.Unlock()
	var result error
	for lifecycle := range slots {
		snapshot := lifecycle.Snapshot()
		if snapshot.State != ComputeWarmIdle {
			continue
		}
		err := lifecycle.EvictIdle(ctx, snapshot.Token)
		if !errors.Is(err, ErrComputeLifecycleBusy) && !errors.Is(err, ErrComputeLifecycleStale) {
			result = errors.Join(result, err)
		}
	}
	return result
}

// Shutdown joins managed lifecycle cleanup outside pool/client locks. The caller
// owns the daemon shutdown context. Legacy sessions retain their old close path.
func (p *backendPool) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	if p.watchdogCancel != nil {
		p.watchdogCancel()
	}
	watchdogDone := p.watchdogDone
	clients := make(map[*backendNodeClient]struct{})
	keep := make(map[*backendNodeClient]bool)
	for id, c := range p.clients {
		clients[c] = struct{}{}
		if p.retained[id] {
			keep[c] = true
		}
	}
	p.mu.Unlock()
	var result error
	if watchdogDone != nil {
		if err := waitCompute(ctx, watchdogDone); err != nil {
			return err
		}
	}
	for c := range clients {
		c.mu.Lock()
		lifecycle, managed := c.lifecycle, c.managedLocked()
		c.mu.Unlock()
		if managed {
			if lifecycle != nil {
				result = errors.Join(result, lifecycle.Shutdown(ctx))
			}
			c.discard()
		} else if keep[c] {
			c.discard() // durable session: keep container and overlay
		} else {
			c.close()
		}
	}
	return result
}

var _ ComputeRunPool = (*backendPool)(nil)

func (p *backendPool) startIdleWatchdog() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.watchdogDone != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.watchdogCancel = cancel
	p.watchdogDone = make(chan struct{})
	done := p.watchdogDone
	interval := time.Minute
	if p.computeConfig.IdleTimeout > 0 && p.computeConfig.IdleTimeout/2 < interval {
		interval = p.computeConfig.IdleTimeout / 2
	}
	if interval < time.Millisecond {
		interval = time.Millisecond
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := p.EvictIdleRuns(ctx); err != nil {
					slog.Warn("compute idle eviction failed", "error", err)
				}
			}
		}
	}()
}

func (p *backendPool) BindBotComputeAdmission(ctx context.Context, id string, r store.BotExecutorReservation, repo store.BotExecutorAdmissionStore) error {
	h, err := BotExecutorHome(r)
	if err != nil {
		return err
	}
	if repo == nil || id != r.CanonicalSessionID {
		return store.ErrBotInvalid
	}
	if _, ok := p.backend.(BotComputeAdmissionBackend); !ok {
		return store.ErrBotUnsupported
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrComputeLifecycleClosed
	}
	old := p.executors[id]
	if old != nil && old.reservation == r {
		return nil
	}
	c := p.clients[id]
	if c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.state == backendClosed || c.botHome == nil || !c.botHome.Equal(h) {
			return store.ErrBotConflict
		}
		if c.lifecycle != nil {
			snapshot := c.lifecycle.Snapshot()
			if snapshot.State != ComputeWarmIdle && snapshot.State != ComputeStopped {
				return ErrComputeLifecycleBusy
			}
		} else if c.state != backendUnbound {
			return store.ErrBotConflict
		}
	}
	e := &botPoolExecutor{reservation: r, admissionStore: repo, admissionContext: ctx}
	if old != nil {
		e.intent = old.intent
	}
	if c != nil {
		c.executor = e
	}
	if p.executors == nil {
		p.executors = make(map[string]*botPoolExecutor)
	}
	if p.homes == nil {
		p.homes = make(map[string]*BotHomeBinding)
	}
	p.executors[id], p.homes[id] = e, h
	return nil
}
func (p *backendPool) ReleaseBotComputeAdmission(ctx context.Context, identity store.BotExecutorIdentity, confirm func(context.Context, store.BotExecutorReleaseProof) error) error {
	p.mu.Lock()
	c := p.clients[identity.Reservation.CanonicalSessionID]
	p.mu.Unlock()
	if c == nil {
		return ErrComputeLifecycleStale
	}
	c.mu.Lock()
	e, lifecycle, lease := c.executor, c.lifecycle, c.lease
	if e == nil || e.admissionStore == nil || e.identity == nil || *e.identity != identity || lifecycle == nil || confirm == nil {
		c.mu.Unlock()
		return ErrComputeLifecycleStale
	}
	e.mu.Lock()
	replaced := e.replaced
	e.mu.Unlock()
	if replaced {
		c.mu.Unlock()
		// The admitted object was lost and replaced mid-run; its warm release
		// proof cannot match the durable identity. Callers fall back to the
		// destructive release, which keeps overlay and files.
		return ErrComputeReplaced
	}
	e.confirmRelease = confirm
	c.mu.Unlock()
	return lifecycle.Release(ctx, lease.Token)
}

func (p *backendPool) BotComputeRunContext(ctx context.Context, id string) (context.Context, func(), error) {
	p.mu.Lock()
	c := p.clients[id]
	p.mu.Unlock()
	if c == nil {
		return nil, nil, ErrComputeLifecycleStale
	}
	c.mu.Lock()
	lease, e := c.lease, c.executor
	c.mu.Unlock()
	if e == nil || e.admissionStore == nil {
		return nil, nil, ErrComputeContainmentUnsupported
	}
	return c.runContext(ctx, lease)
}
