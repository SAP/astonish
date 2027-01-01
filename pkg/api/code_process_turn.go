package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// Server-started Code Cloud turns.
//
// A process stage runs as an ordinary chat turn: the Orchestrator builds an
// internal POST /api/studio/chat request and runs StudioChatHandler against
// a writer that discards the SSE body. The runner registers as usual, so
// the browser attaches to the session stream exactly as for a turn it
// started. The request context always comes from a live, authenticated user
// request (start, continue or resume); identity is never rebuilt.

// codeTurnObserverKey carries a callback that receives the registered runner.
type codeTurnObserverKey struct{}

func withCodeTurnObserver(ctx context.Context, fn func(*ChatRunner)) context.Context {
	return context.WithValue(ctx, codeTurnObserverKey{}, fn)
}

var (
	errCodeTurnBusy      = errors.New("code turn: session busy")
	errCodeTurnNoContext = errors.New("code turn: no user request context")
)

// codeTurnContext is the request context a server-started turn runs with.
type codeTurnContext struct {
	ctx context.Context
	set bool
}

// newCodeTurnContext keeps every value of a live user request but detaches
// its cancellation, so the run outlives the HTTP call that started it.
func newCodeTurnContext(r *http.Request) codeTurnContext {
	return codeTurnContext{ctx: context.WithoutCancel(r.Context()), set: true}
}

// request rebuilds an *http.Request carrying the turn context (used by
// helpers that read request-scoped services, such as the PR flow).
func (tc codeTurnContext) request(method, target string) *http.Request {
	req, _ := http.NewRequestWithContext(tc.ctx, method, target, nil)
	return req
}

// codeTurnKind says how a server-started turn runs.
type codeTurnKind string

const (
	codeTurnNormal  codeTurnKind = "normal"
	codeTurnPlan    codeTurnKind = "plan"
	codeTurnExecute codeTurnKind = "execute"
)

type codeTurnSpec struct {
	SessionID     string
	Message       string
	Kind          codeTurnKind
	SystemContext string
	// MainSessionID and Role mark a process role turn: SessionID is then
	// the role's hidden session and its tools run in the main session's
	// container. Role is empty for Orchestrator turns.
	MainSessionID string
	Role          process.RoleID
	Handoff       string
	Attempt       int
	// Provider and Model override the session model for this turn (pack
	// role model); empty Provider keeps the resolved provider.
	Provider string
	Model    string
	// ModelMode selects which per-session model pin the turn uses (empty:
	// derived from Kind, see studioRequestModelMode).
	ModelMode store.ModelMode
	// AppName is the session namespace (empty: codeTurnAppName).
	AppName string
	// ToolGroups restricts a role turn's tools (pack role tool_groups).
	ToolGroups []string
	// Stop, when set, ends the turn: its runner is stopped when Stop is
	// done, also when the runner registers after that.
	Stop context.Context
	// Admit, when set, is asked right after the runner is registered (where
	// pause/delete stop scans find it); false stops the runner at once.
	Admit func() bool
}

type codeTurnResult struct {
	Err       error
	Blocked   bool
	Usage     process.Usage
	FinalText string
}

// discardSSEWriter is an http.ResponseWriter/Flusher that drops the stream
// body but remembers the status and the first SSE error message.
type discardSSEWriter struct {
	mu      sync.Mutex
	header  http.Header
	status  int
	pre     bytes.Buffer // body written before streaming (JSON errors)
	errMsg  string
	pending string
}

func newDiscardSSEWriter() *discardSSEWriter { return &discardSSEWriter{header: http.Header{}} }

func (w *discardSSEWriter) Header() http.Header { return w.header }

func (w *discardSSEWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status == 0 {
		w.status = code
	}
}

func (w *discardSSEWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if !strings.HasPrefix(w.header.Get("Content-Type"), "text/event-stream") {
		if w.pre.Len() < 4096 {
			w.pre.Write(p)
		}
		return len(p), nil
	}
	if w.errMsg != "" {
		return len(p), nil
	}
	w.pending += string(p)
	for {
		i := strings.Index(w.pending, "\n\n")
		if i < 0 {
			break
		}
		frame := w.pending[:i]
		w.pending = w.pending[i+2:]
		if !strings.HasPrefix(frame, "event: error\n") {
			continue
		}
		data := strings.TrimPrefix(frame[strings.Index(frame, "\n")+1:], "data: ")
		var payload map[string]any
		if json.Unmarshal([]byte(data), &payload) == nil {
			if msg, _ := payload["error"].(string); msg != "" {
				w.errMsg = msg
				break
			}
		}
		w.errMsg = "turn error"
	}
	if len(w.pending) > 1<<16 {
		w.pending = ""
	}
	return len(p), nil
}

func (w *discardSSEWriter) Flush() {}

func (w *discardSSEWriter) result() (int, string, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status, strings.TrimSpace(w.pre.String()), w.errMsg
}

// codeTurnObserverHook lets tests see the runner of a server-started turn.
var codeTurnObserverHook func(*ChatRunner)

// codeTurnAppName is the app server-started turns run under (tests swap it).
var codeTurnAppName = CodeCloudAppName

// codeTurnRequest builds the chat request for a stage turn.
func codeTurnRequest(spec codeTurnSpec) StudioChatRequest {
	req := StudioChatRequest{
		SessionID:     spec.SessionID,
		Message:       spec.Message,
		AppName:       codeTurnAppName,
		AutoApprove:   true,
		SystemContext: spec.SystemContext,
	}
	switch spec.Kind {
	case codeTurnPlan:
		req.GraphPlanMode = true
	case codeTurnExecute:
		req.ApprovedPlanExecution = true
	}
	req.Provider = spec.Provider
	req.Model = spec.Model
	req.ModelMode = string(spec.ModelMode)
	if spec.AppName != "" {
		req.AppName = spec.AppName
	}
	return req
}

// runCodeTurn runs one agent turn for a session and returns at turn end.
func runCodeTurn(tc codeTurnContext, spec codeTurnSpec) codeTurnResult {
	if !tc.set || tc.ctx == nil {
		return codeTurnResult{Err: errCodeTurnNoContext}
	}
	// Never replace a running user turn: ordinary turns would otherwise
	// stop the active runner.
	if codeRunnerActive(spec.SessionID) {
		return codeTurnResult{Err: errCodeTurnBusy}
	}
	body, err := json.Marshal(codeTurnRequest(spec))
	if err != nil {
		return codeTurnResult{Err: err}
	}
	var (
		mu     sync.Mutex
		runner *ChatRunner
	)
	// Every runCodeTurn turn is server-started: no user is attached to
	// answer prompts (network approval) while it runs.
	ctx := withCodeServerTurn(tc.ctx)
	if spec.MainSessionID != "" {
		ctx = withCodeTurnRole(ctx, codeTurnRole{Main: spec.MainSessionID, Role: spec.Role, Handoff: spec.Handoff, Attempt: spec.Attempt, ToolGroups: append([]string(nil), spec.ToolGroups...)})
	}
	if spec.Role != "" && spec.MainSessionID != "" && spec.SessionID != spec.MainSessionID {
		release, err := codeRoleTurnAlias(tc, spec.MainSessionID, spec.SessionID)
		if err != nil {
			return codeTurnResult{Err: fmt.Errorf("code turn: %w", err)}
		}
		defer release()
	}
	var stopAfter func() bool
	defer func() {
		if stopAfter != nil {
			stopAfter()
		}
	}()
	ctx = withCodeTurnObserver(ctx, func(r *ChatRunner) {
		mu.Lock()
		runner = r
		mu.Unlock()
		// The runner is registered now: a stop that lands from here on finds
		// it in the registry. One that landed before shows in the admission
		// check or the attempt context, and stops it here.
		if spec.Stop != nil {
			// Synchronously first: an attempt already stopped never starts.
			if spec.Stop.Err() != nil {
				r.Stop()
			}
			stopAfter = context.AfterFunc(spec.Stop, r.Stop)
		}
		if spec.Admit != nil && !spec.Admit() {
			r.Stop()
		}
		if codeTurnObserverHook != nil {
			codeTurnObserverHook(r)
		}
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "/api/studio/chat", bytes.NewReader(body))
	if err != nil {
		return codeTurnResult{Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	w := newDiscardSSEWriter()
	start := time.Now()
	StudioChatHandler(w, httpReq)
	status, pre, sseErr := w.result()

	mu.Lock()
	run := runner
	mu.Unlock()
	if run == nil {
		if status == http.StatusConflict {
			return codeTurnResult{Err: errCodeTurnBusy}
		}
		msg := pre
		if msg == "" {
			msg = sseErr
		}
		if msg == "" {
			msg = fmt.Sprintf("status %d", status)
		}
		return codeTurnResult{Err: fmt.Errorf("code turn: %s", codeTurnErrorText(msg))}
	}
	// The viewer returned when the runner closed its stream; wait for the
	// runner itself to finish recording completion.
	for !run.IsDone() {
		time.Sleep(20 * time.Millisecond)
	}
	c := run.Completion()
	res := codeTurnResult{
		Err:       c.Err,
		Blocked:   c.Blocked,
		FinalText: c.FinalText,
		Usage: process.Usage{
			InputTokens:  c.Usage.InputTokens,
			OutputTokens: c.Usage.OutputTokens,
			Seconds:      time.Since(start).Seconds(),
		},
	}
	if res.Err == nil && sseErr != "" {
		res.Err = errors.New(sseErr)
	}
	return res
}

// codeRoleTurnAlias leases the role session's alias to the main session's
// sandbox for one turn (tests swap it).
var codeRoleTurnAlias = func(tc codeTurnContext, mainID, roleID string) (func(), error) {
	r := tc.request(http.MethodPost, "/api/studio/chat")
	pool, err := codeSandboxPoolCtx(tc.ctx)
	if err != nil {
		return nil, err
	}
	codeBindScope(r, pool, mainID)
	return codeAliasRoleSession(tc.ctx, r, pool, mainID, roleID)
}

// codeTurnErrorText extracts {"error": "..."} bodies written by respondError.
func codeTurnErrorText(body string) string {
	var payload map[string]any
	if json.Unmarshal([]byte(body), &payload) == nil {
		if msg, _ := payload["error"].(string); msg != "" {
			return msg
		}
	}
	return body
}
