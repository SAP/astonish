package sessionhost

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// APIVersion is the route prefix version advertised in the ready line.
const APIVersion = "session/v1"

// ExitSessionLocked is the exit code of a `desktop-session` child that could
// not open its session because another Astonish process holds the session
// lock. The engine maps it to 423 read_only without parsing stderr.
const ExitSessionLocked = 75

const (
	pathTurn        = "/session/v1/turn"
	pathStream      = "/session/v1/stream"
	pathStatus      = "/session/v1/status"
	pathStop        = "/session/v1/stop"
	pathHistory     = "/session/v1/history"
	pathInfo        = "/session/v1/info"
	pathTitle       = "/session/v1/title"
	pathReintegrate = "/session/v1/reintegrate/{step}"
	pathModel       = "/session/v1/model"
	pathModelMode   = "/session/v1/model/mode"
	pathPermissions = "/session/v1/permissions"
	pathHandoff     = "/session/v1/handoff-summary"
	maxTitleBody    = 4 << 10
	minTokenLength  = 32
	// maxTurnBody fits a message and a few pasted screenshots (base64).
	maxTurnBody = 48 << 20
)

// ServeOptions configures Serve.
type ServeOptions struct {
	Stdin  io.Reader
	Stdout io.Writer
	// Socket is the Unix socket path. Its parent directory must exist with
	// mode 0700 (private to the user).
	Socket string
	Agent  Agent
}

// ReadyEvent is the single line printed on stdout once the socket listens.
type ReadyEvent struct {
	Event     string `json:"event"`
	Socket    string `json:"socket"`
	SessionID string `json:"sessionId"`
	API       string `json:"api"`
}

// Serve hosts opts.Agent on a private Unix socket until ctx is cancelled or
// stdin reaches EOF. Protocol (mirrors desktop-engine): the parent writes a
// per-launch token as the first stdin line and keeps stdin open; Serve prints
// one JSON ready line on stdout. On exit it stops any run, closes the agent and
// removes the socket.
func Serve(ctx context.Context, opts ServeOptions) error {
	if opts.Stdin == nil || opts.Stdout == nil || opts.Agent == nil || opts.Socket == "" {
		return errors.New("desktop-session: stdin, stdout, socket and agent are required")
	}
	closeAgent := true
	defer func() {
		if closeAgent {
			_ = opts.Agent.Close()
		}
	}()
	reader := bufio.NewReader(opts.Stdin)
	line, err := reader.ReadString('\n')
	token := strings.TrimSpace(line)
	if len(token) < minTokenLength {
		return errors.New("desktop-session: missing token on stdin")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("desktop-session: read token: %w", err)
	}
	stdinClosed := errors.Is(err, io.EOF)

	dir := filepath.Dir(opts.Socket)
	st, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("desktop-session: socket dir: %w", err)
	}
	if !st.IsDir() || st.Mode().Perm() != 0o700 {
		return fmt.Errorf("desktop-session: socket dir %s must be a directory with mode 0700", dir)
	}
	ln, err := net.Listen("unix", opts.Socket)
	if err != nil {
		return fmt.Errorf("desktop-session: listen: %w", err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(opts.Socket)
	}()
	if err := os.Chmod(opts.Socket, 0o600); err != nil {
		return fmt.Errorf("desktop-session: chmod socket: %w", err)
	}

	host := NewHost(opts.Agent)
	httpSrv := &http.Server{
		Handler:           requireToken(token, routes(host)),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if stdinClosed {
		cancel()
	} else {
		go func() {
			_, _ = io.Copy(io.Discard, reader)
			log.Printf("desktop-session: stdin closed, shutting down")
			cancel()
		}()
	}

	ready, _ := json.Marshal(ReadyEvent{Event: "ready", Socket: opts.Socket, SessionID: opts.Agent.Info().SessionID, API: APIVersion})
	if _, err := fmt.Fprintf(opts.Stdout, "%s\n", ready); err != nil {
		return fmt.Errorf("desktop-session: write ready line: %w", err)
	}
	log.Printf("desktop-session: listening on %s", opts.Socket)

	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.Serve(ln) }()
	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr = fmt.Errorf("desktop-session: serve: %w", err)
		}
	}
	host.Stop()
	host.Wait(5 * time.Second)
	shutdownCtx, done := context.WithTimeout(context.Background(), 2*time.Second)
	defer done()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		_ = httpSrv.Close()
	}
	closeAgent = false
	if err := opts.Agent.Close(); err != nil && serveErr == nil {
		log.Printf("desktop-session: close agent: %v", err)
	}
	return serveErr
}

// requireToken rejects requests without the bearer token, and any request
// carrying an Origin header (browsers must never reach a session child).
func requireToken(token string, next http.Handler) http.Handler {
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			writeError(w, http.StatusForbidden, "forbidden origin")
			return
		}
		got := bearerToken(r)
		if got == "" || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearerToken(r *http.Request) string {
	v := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(v) > len(prefix) && strings.EqualFold(v[:len(prefix)], prefix) {
		return strings.TrimSpace(v[len(prefix):])
	}
	return ""
}

func routes(h *Host) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+pathTurn, func(w http.ResponseWriter, r *http.Request) {
		var req TurnRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, maxTurnBody)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if strings.TrimSpace(req.Message) == "" && len(req.Attachments) == 0 {
			writeError(w, http.StatusBadRequest, "message is required")
			return
		}
		if len(req.Attachments) > MaxAttachments {
			writeError(w, http.StatusBadRequest, "too many attachments")
			return
		}
		for _, a := range req.Attachments {
			if !strings.HasPrefix(a.MimeType, "image/") || a.Data == "" {
				writeError(w, http.StatusBadRequest, "only image attachments are supported")
				return
			}
		}
		req.PendingApproval = nil
		sub, err := h.StartTurn(req)
		if errors.Is(err, ErrBusy) {
			writeError(w, http.StatusConflict, "busy")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		streamSSE(w, r, sub)
	})
	mux.HandleFunc("GET "+pathStream, func(w http.ResponseWriter, r *http.Request) {
		sub, ok := h.Attach()
		if !ok {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		streamSSE(w, r, sub)
	})
	mux.HandleFunc("GET "+pathStatus, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"running":         h.Running(),
			"sessionId":       h.agent.Info().SessionID,
			"pendingApproval": h.Pending(),
		})
	})
	mux.HandleFunc("POST "+pathStop, func(w http.ResponseWriter, _ *http.Request) {
		h.Stop()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET "+pathHistory, func(w http.ResponseWriter, r *http.Request) {
		msgs, err := h.agent.History(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if len(msgs) == 0 {
			msgs = json.RawMessage("[]")
		}
		writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
	})
	mux.HandleFunc("GET "+pathInfo, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, h.agent.Info())
	})
	mux.HandleFunc("POST "+pathTitle, func(w http.ResponseWriter, r *http.Request) {
		ts, ok := h.agent.(TitleSetter)
		if !ok {
			writeError(w, http.StatusNotImplemented, "rename is not supported")
			return
		}
		var req struct {
			Title string `json:"title"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxTitleBody)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if err := ts.SetTitle(r.Context(), req.Title); err != nil {
			if errors.Is(err, ErrInvalidTitle) {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST "+pathReintegrate, func(w http.ResponseWriter, r *http.Request) {
		ri, ok := h.agent.(Reintegrator)
		if !ok {
			writeError(w, http.StatusNotImplemented, "this session has no workspace")
			return
		}
		step := ReintegrateStep(r.PathValue("step"))
		switch step {
		case ReintegratePrepare, ReintegrateFinish, ReintegrateStashPop:
		default:
			writeError(w, http.StatusBadRequest, "unknown reintegrate step")
			return
		}
		var req struct {
			AllowStash        bool   `json:"allowStash"`
			ExpectedSourceTip string `json:"expectedSourceTip"`
		}
		if r.ContentLength != 0 {
			if err := json.NewDecoder(io.LimitReader(r.Body, maxTitleBody)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				writeError(w, http.StatusBadRequest, "invalid request body")
				return
			}
		}
		// Reintegration changes the checkout the agent works in: it runs
		// only while no turn runs, and no turn can start until it is done.
		var st Reintegration
		err := h.RunExclusive(func() error {
			var e error
			st, e = ri.Reintegrate(r.Context(), step, req.AllowStash, req.ExpectedSourceTip)
			return e
		})
		if errors.Is(err, ErrBusy) {
			writeError(w, http.StatusConflict, "busy")
			return
		}
		if errors.Is(err, ErrReintegrateSourceMoved) {
			writeError(w, http.StatusConflict, ErrReintegrateSourceMoved.Error())
			return
		}
		if errors.Is(err, ErrReintegrateConflict) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	})
	mux.HandleFunc("POST "+pathModel, func(w http.ResponseWriter, r *http.Request) {
		ms, ok := h.agent.(ModelSetter)
		if !ok {
			writeError(w, http.StatusNotImplemented, "model switching is not supported")
			return
		}
		var req struct {
			Mode     string `json:"mode"`
			Provider string `json:"provider"`
			Model    string `json:"model"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxTitleBody)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		req.Provider, req.Model = strings.TrimSpace(req.Provider), strings.TrimSpace(req.Model)
		if req.Provider == "" || req.Model == "" {
			writeError(w, http.StatusBadRequest, "provider and model are required")
			return
		}
		mode, ok := normalizeMode(req.Mode)
		if !ok {
			writeError(w, http.StatusBadRequest, "unknown mode")
			return
		}
		var info Info
		err := h.RunExclusive(func() error {
			var e error
			info, e = ms.SetModel(r.Context(), mode, req.Provider, req.Model)
			return e
		})
		switch {
		case errors.Is(err, ErrBusy):
			writeError(w, http.StatusConflict, "busy")
		case errors.Is(err, ErrModelUnavailable):
			writeError(w, http.StatusConflict, ErrModelUnavailable.Error())
		case err != nil:
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeJSON(w, http.StatusOK, info)
		}
	})
	mux.HandleFunc("POST "+pathModelMode, func(w http.ResponseWriter, r *http.Request) {
		sel, ok := h.agent.(ModeSelector)
		if !ok {
			writeError(w, http.StatusNotImplemented, "mode models are not supported")
			return
		}
		var req struct {
			Mode string `json:"mode"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxTitleBody)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		mode, ok := normalizeMode(req.Mode)
		if !ok {
			writeError(w, http.StatusBadRequest, "unknown mode")
			return
		}
		var info Info
		err := h.RunExclusive(func() error {
			var e error
			info, e = sel.SelectMode(r.Context(), mode)
			return e
		})
		switch {
		case errors.Is(err, ErrBusy):
			writeError(w, http.StatusConflict, "busy")
		case errors.Is(err, ErrModelUnavailable):
			writeError(w, http.StatusConflict, ErrModelUnavailable.Error())
		case err != nil:
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeJSON(w, http.StatusOK, info)
		}
	})
	mux.HandleFunc("POST "+pathHandoff, func(w http.ResponseWriter, r *http.Request) {
		hs, ok := h.agent.(HandoffSummarizer)
		if !ok {
			writeError(w, http.StatusNotImplemented, "handoff summaries are not supported")
			return
		}
		var req struct {
			Branch string `json:"branch"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxTitleBody)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		var summary string
		err := h.RunExclusive(func() error {
			var e error
			summary, e = hs.HandoffSummary(r.Context(), strings.TrimSpace(req.Branch))
			return e
		})
		switch {
		case errors.Is(err, ErrBusy):
			writeError(w, http.StatusConflict, "busy")
		case errors.Is(err, ErrNoModel):
			writeError(w, http.StatusConflict, ErrNoModel.Error())
		case errors.Is(err, ErrNothingToSummarize):
			writeError(w, http.StatusConflict, ErrNothingToSummarize.Error())
		case err != nil:
			writeError(w, http.StatusInternalServerError, err.Error())
		default:
			writeJSON(w, http.StatusOK, map[string]string{"summary": summary})
		}
	})
	mux.HandleFunc("GET "+pathPermissions, func(w http.ResponseWriter, r *http.Request) {
		pc, ok := h.agent.(PermissionsController)
		if !ok {
			writeError(w, http.StatusNotImplemented, "permissions are not supported")
			return
		}
		p, err := pc.Permissions(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, p)
	})
	mux.HandleFunc("POST "+pathPermissions, func(w http.ResponseWriter, r *http.Request) {
		pc, ok := h.agent.(PermissionsController)
		if !ok {
			writeError(w, http.StatusNotImplemented, "permissions are not supported")
			return
		}
		var req struct {
			Scope PermissionScope `json:"scope"`
			Allow bool            `json:"allow"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxTitleBody)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		switch req.Scope {
		case PermissionAllFolders, PermissionAllTools:
		case PermissionPlanFullAccess:
			if req.Allow {
				writeError(w, http.StatusBadRequest, "plan full access can only be revoked")
				return
			}
		default:
			writeError(w, http.StatusBadRequest, "unknown permission scope")
			return
		}
		p, err := pc.SetPermission(r.Context(), req.Scope, req.Allow)
		switch {
		case errors.Is(err, ErrPermissionLocked):
			writeError(w, http.StatusConflict, ErrPermissionLocked.Error())
		case err != nil:
			writeError(w, http.StatusInternalServerError, err.Error())
		default:
			writeJSON(w, http.StatusOK, p)
		}
	})
	return mux
}

// streamSSE writes the replay then live events as SSE frames, flushing each,
// and returns after done (or when the client goes away / is dropped).
func streamSSE(w http.ResponseWriter, r *http.Request, sub *Subscription) {
	defer sub.Close()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	write := func(ev Event) bool {
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, compactJSON(ev.Data)); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}
	for _, ev := range sub.Replay {
		if !write(ev) {
			return
		}
		if ev.Type == "done" {
			return
		}
	}
	if sub.C == nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-sub.C:
			if !ok {
				return
			}
			if !write(ev) || ev.Type == "done" {
				return
			}
		}
	}
}

// compactJSON keeps each SSE data payload on one line.
func compactJSON(data json.RawMessage) []byte {
	if len(data) == 0 {
		return []byte("{}")
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, data); err != nil {
		return data
	}
	return buf.Bytes()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
