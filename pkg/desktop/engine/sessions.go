package engine

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/SAP/astonish/pkg/desktop/sessionhost"
)

// ErrSessionNotFound is returned by SessionStore.History for an id that does
// not belong to the repository.
var ErrSessionNotFound = errors.New("session not found")

// ErrSessionLocked is returned by SessionStore.Delete when another process
// (the TUI or another app window) holds the session.
var ErrSessionLocked = errors.New("session is open in another Astonish window")

// ErrSessionBusy is returned by SessionStore.Delete when the session's
// workspace is in use elsewhere and cannot be removed right now.
var ErrSessionBusy = errors.New("session is busy")

// ErrInvalidTitle is returned by SessionStore.Rename for an empty or too
// long title.
var ErrInvalidTitle = errors.New("title must be 1-200 characters")

// SessionStore lists persisted Code sessions and serves their history without
// a session child. pkg/launcher implements it over the Code session files.
type SessionStore interface {
	// List returns dir's sessions, newest first.
	List(ctx context.Context, dir string) ([]SessionSummary, error)
	// History returns the session transcript (JSON array of StudioMessage).
	History(ctx context.Context, dir, id string) (json.RawMessage, error)
	// Locked reports whether another process currently holds the session.
	Locked(id string) bool
	// Rename sets a manual title on a stored session of dir.
	Rename(ctx context.Context, dir, id, title string) error
	// Delete removes a stored session of dir (and its managed workspace,
	// exactly like the TUI's /sessions delete).
	Delete(ctx context.Context, dir, id string) error
	// Root returns the folder a stored session of dir works in: its managed
	// workspace checkout, or dir itself. It never takes a writer lease.
	Root(ctx context.Context, dir, id string) (string, error)
}

// SessionSummary is one entry of a repository's session list.
type SessionSummary struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	UpdatedAt    string `json:"updatedAt"`
	MessageCount int    `json:"messageCount"`
	Working      bool   `json:"working"`
	ReadOnly     bool   `json:"readOnly"`
	// Workspace is set for a session that works in a managed workspace.
	Workspace *SessionWorkspace `json:"workspace,omitempty"`
}

// SessionWorkspace describes the managed workspace a session works in.
type SessionWorkspace struct {
	ID           string `json:"id"`
	Path         string `json:"path"`
	Branch       string `json:"branch"`
	SourceBranch string `json:"sourceBranch"`
	// Retained is set when the workspace was kept after a failed start.
	Retained bool `json:"retained,omitempty"`
}

const (
	defaultSessionIdle      = 10 * time.Minute
	defaultSessionReapEvery = 30 * time.Second
	childReadyTimeout       = 15 * time.Second
	childStopTimeout        = 5 * time.Second
	childStatusTimeout      = time.Second
	newSessionTitle         = "New session"
)

// errSessionLocked reports that a session child exited because another
// process holds the session lock (exit code sessionhost.ExitSessionLocked).
var errSessionLocked = errors.New("session is open in another Astonish window")

// ringBuffer keeps the last bytes written (a child's stderr).
type ringBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (r *ringBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) >= r.max {
		r.buf = append(r.buf[:0], p[len(p)-r.max:]...)
		return len(p), nil
	}
	if over := len(r.buf) + len(p) - r.max; over > 0 {
		n := copy(r.buf, r.buf[over:])
		r.buf = r.buf[:n]
	}
	r.buf = append(r.buf, p...)
	return len(p), nil
}

// Tail returns up to n trailing non-empty lines.
func (r *ringBuffer) Tail(n int) string {
	r.mu.Lock()
	s := string(r.buf)
	r.mu.Unlock()
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, strings.TrimRight(l, "\r"))
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

type child struct {
	id      string
	repoID  string
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	sockDir string
	token   string
	client  *http.Client
	proxy   *httputil.ReverseProxy
	stderr  *ringBuffer
	exited  chan struct{}
	started time.Time

	streams atomic.Int32
	// gen is the config generation the child runs with (guarded by mu).
	gen      uint64
	mu       sync.Mutex
	lastUsed time.Time
	// title is a manual title set through this engine before the session
	// is stored (fresh sessions are listed from the child, not the store).
	title string
	// workingDir is the child's working directory (its /session/v1/info),
	// fetched once.
	workingDir string
	// workspace is the managed workspace the child works in (from info).
	workspace *SessionWorkspace
}

// root returns the child's working directory, asking the child once.
func (c *child) root(ctx context.Context) (string, error) {
	c.mu.Lock()
	dir := c.workingDir
	c.mu.Unlock()
	if dir != "" {
		return dir, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://session/session/v1/info", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("child info %d", resp.StatusCode)
	}
	var info sessionhost.Info
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return "", err
	}
	if info.WorkingDir == "" {
		return "", errors.New("child reported no working directory")
	}
	c.mu.Lock()
	c.workingDir = info.WorkingDir
	if w := info.Workspace; w != nil {
		c.workspace = &SessionWorkspace{ID: w.ID, Path: w.Path, Branch: w.Branch, SourceBranch: w.SourceBranch}
	}
	c.mu.Unlock()
	return info.WorkingDir, nil
}

// workspaceInfo returns the child's managed workspace (nil outside one).
func (c *child) workspaceInfo() *SessionWorkspace {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.workspace == nil {
		return nil
	}
	cp := *c.workspace
	return &cp
}

func (c *child) setTitle(t string) {
	c.mu.Lock()
	c.title = t
	c.mu.Unlock()
}

// manualTitle is a title set through this engine, or "".
func (c *child) manualTitle() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.title
}

// freshTitle is the title of a session not yet in the store.
func (c *child) freshTitle() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.title != "" {
		return c.title
	}
	return newSessionTitle
}

func (c *child) touch() {
	c.mu.Lock()
	c.lastUsed = time.Now()
	c.mu.Unlock()
}

func (c *child) idleFor() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Since(c.lastUsed)
}

// childStatus is the child's /session/v1/status reply.
type childStatus struct {
	Running         bool            `json:"running"`
	PendingApproval json.RawMessage `json:"pendingApproval"`
}

// hasPending reports whether the child waits on an approval.
func (st childStatus) hasPending() bool {
	p := strings.TrimSpace(string(st.PendingApproval))
	return p != "" && p != "null"
}

func (c *child) status(ctx context.Context) (childStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, childStatusTimeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://session/session/v1/status", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.client.Do(req)
	if err != nil {
		return childStatus{}, err
	}
	defer resp.Body.Close()
	var st childStatus
	if resp.StatusCode != http.StatusOK {
		return st, fmt.Errorf("child status %d", resp.StatusCode)
	}
	err = json.NewDecoder(resp.Body).Decode(&st)
	return st, err
}

// maxProxyBody bounds a request body proxied to a child (a turn with pasted
// screenshots; the child itself accepts up to 48 MiB).
const maxProxyBody = 48 << 20

// serve proxies r to the child's /session/v1/<suffix>.
//
// The request body is read completely before proxying. Otherwise the child
// can start its SSE reply (a turn's first event) while the proxy is still
// copying the body; once the reply is being written, net/http closes the
// incoming HTTP/1.1 request body, the body copy fails and the transport tears
// down the connection, cutting the stream off before "done".
func (c *child) serve(w http.ResponseWriter, r *http.Request, suffix string) {
	c.streams.Add(1)
	c.touch()
	defer func() {
		c.touch()
		c.streams.Add(-1)
	}()
	var body []byte
	if r.Body != nil && r.Body != http.NoBody {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxProxyBody))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
				return
			}
			writeError(w, http.StatusBadRequest, "could not read the request body")
			return
		}
	}
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(body))
	r2.ContentLength = int64(len(body))
	r2.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	if len(body) == 0 {
		r2.Body = http.NoBody
	}
	r2.URL.Path = "/session/v1/" + suffix
	r2.URL.RawPath = ""
	c.proxy.ServeHTTP(w, r2)
}

// sessionManager supervises one `desktop-session` child per open session.
type sessionManager struct {
	command   func(args []string) *exec.Cmd
	idle      time.Duration
	reapEvery time.Duration

	mu       sync.Mutex
	children map[string]*child
	// starting holds in-flight resumes by session id, so concurrent requests
	// for an idle session share one child instead of racing for its lock.
	starting map[string]*startCall
	// restarting holds the sessions a settings restart is replacing; other
	// requests for them wait (waitRestart) until the new child is up.
	restarting map[string]chan struct{}
	closed     bool
	// gen is the config generation; a child spawned under an older one is
	// restarted (when idle) before its next turn.
	gen atomic.Uint64
}

type startCall struct {
	done chan struct{}
	c    *child
	err  error
}

func newSessionManager(command func(args []string) *exec.Cmd, idle, reapEvery time.Duration) *sessionManager {
	if idle <= 0 {
		idle = defaultSessionIdle
	}
	if reapEvery <= 0 {
		reapEvery = defaultSessionReapEvery
	}
	return &sessionManager{command: command, idle: idle, reapEvery: reapEvery, children: map[string]*child{}, starting: map[string]*startCall{}, restarting: map[string]chan struct{}{}}
}

// beginRestart claims the restart of id; ok is false when another restart
// of id is in progress. done ends the restart and wakes the waiters.
func (m *sessionManager) beginRestart(id string) (done func(), ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.restarting[id] != nil {
		return nil, false
	}
	ch := make(chan struct{})
	m.restarting[id] = ch
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.restarting, id)
			m.mu.Unlock()
			close(ch)
		})
	}, true
}

// waitRestart blocks until no restart of id is in progress (or ctx ends).
func (m *sessionManager) waitRestart(ctx context.Context, id string) {
	for {
		m.mu.Lock()
		ch := m.restarting[id]
		m.mu.Unlock()
		if ch == nil {
			return
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return
		}
	}
}

func defaultChildCommand(configBase string) func(args []string) *exec.Cmd {
	return func(args []string) *exec.Cmd {
		exe, err := os.Executable()
		if err != nil {
			exe = os.Args[0]
		}
		cmd := exec.Command(exe, args...)
		// The user's login environment, so the agent's shell tools find the
		// same commands as the user's terminal even when the app was opened
		// from Finder.
		env := LoginEnv(context.Background())
		if configBase != "" {
			env = withEnv(env, "XDG_CONFIG_HOME="+configBase)
		}
		cmd.Env = env
		return cmd
	}
}

func (m *sessionManager) get(id string) *child {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.children[id]
}

// startingNow reports whether a resume of id is in flight in this engine.
func (m *sessionManager) startingNow(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.starting[id] != nil
}

func (m *sessionManager) forRepo(repoID string) []*child {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*child
	for _, c := range m.children {
		if c.repoID == repoID {
			out = append(out, c)
		}
	}
	return out
}

func (m *sessionManager) all() []*child {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*child, 0, len(m.children))
	for _, c := range m.children {
		out = append(out, c)
	}
	return out
}

func socketBaseDir() string {
	// Unix socket paths are limited (~104 bytes on macOS); $TMPDIR is long.
	if st, err := os.Stat("/tmp"); err == nil && st.IsDir() {
		return "/tmp"
	}
	return ""
}

func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// start spawns a child for repo (resuming sid when non-empty) and waits for
// its ready line. An existing child for sid is returned as is, and concurrent
// starts of the same sid share one child (single flight).
func (m *sessionManager) start(ctx context.Context, repo Repository, sid string) (*child, error) {
	if sid == "" {
		return m.spawn(repo, "", nil)
	}
	m.mu.Lock()
	if c := m.children[sid]; c != nil {
		m.mu.Unlock()
		return checkRepo(c, repo)
	}
	if call := m.starting[sid]; call != nil {
		m.mu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if call.err != nil {
			return nil, call.err
		}
		return checkRepo(call.c, repo)
	}
	call := &startCall{done: make(chan struct{})}
	m.starting[sid] = call
	m.mu.Unlock()
	// The spawn itself is not tied to one request: a joined request may
	// still want the child after the first client went away.
	call.c, call.err = m.spawn(repo, sid, nil)
	m.mu.Lock()
	delete(m.starting, sid)
	m.mu.Unlock()
	close(call.done)
	return call.c, call.err
}

// checkRepo refuses a child that belongs to another repository.
func checkRepo(c *child, repo Repository) (*child, error) {
	if c.repoID != repo.ID {
		return nil, ErrSessionNotFound
	}
	return c, nil
}

// spawn starts one child and registers it. A resumed child is filed under
// the requested sid (the root id the UI and the session lock use), never
// under whatever id the child reports, which may be a compaction tip.
func (m *sessionManager) spawn(repo Repository, sid string, ws *WorkspaceRequest) (*child, error) {
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil, errors.New("engine is shutting down")
	}
	sockDir, err := os.MkdirTemp(socketBaseDir(), "asde-")
	if err != nil {
		return nil, fmt.Errorf("create session socket dir: %w", err)
	}
	if err := os.Chmod(sockDir, 0o700); err != nil {
		_ = os.RemoveAll(sockDir)
		return nil, err
	}
	token, err := newToken()
	if err != nil {
		_ = os.RemoveAll(sockDir)
		return nil, err
	}
	// Read the generation before the child loads config, so a change made
	// while it starts makes it stale rather than lost.
	gen := m.gen.Load()
	sock := filepath.Join(sockDir, "s.sock")
	args := []string{"desktop-session", "--dir", repo.Path, "--socket", sock}
	if sid != "" {
		args = append(args, "--session", sid)
	}
	if ws != nil {
		args = append(args, "--workspace", "independent", "--workspace-copy", string(ws.Copy))
		if ws.Base != "" {
			args = append(args, "--workspace-base", ws.Base)
		}
	}
	cmd := m.command(args)
	stderr := &ringBuffer{max: 16 << 10}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = os.RemoveAll(sockDir)
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = os.RemoveAll(sockDir)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(sockDir)
		return nil, fmt.Errorf("start session: %w", err)
	}
	exited := make(chan struct{})
	readyCh := make(chan string, 1)
	go func() {
		br := bufio.NewReader(stdout)
		line, err := br.ReadString('\n')
		if err == nil || line != "" {
			readyCh <- line
		}
		_, _ = io.Copy(io.Discard, br)
	}()
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	fail := func(msg string) error {
		_ = stdin.Close()
		select {
		case <-exited:
		case <-time.After(childStopTimeout):
			_ = cmd.Process.Kill()
			<-exited
		}
		_ = os.RemoveAll(sockDir)
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == sessionhost.ExitSessionLocked {
			return errSessionLocked
		}
		if tail := stderr.Tail(5); tail != "" {
			return fmt.Errorf("%s: %s", msg, tail)
		}
		return errors.New(msg)
	}
	if _, err := fmt.Fprintf(stdin, "%s\n", token); err != nil {
		return nil, fail("session failed to start")
	}
	var ready struct {
		Event     string `json:"event"`
		Socket    string `json:"socket"`
		SessionID string `json:"sessionId"`
	}
	select {
	case line := <-readyCh:
		if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &ready); err != nil || ready.Event != "ready" || ready.SessionID == "" {
			return nil, fail("session failed to start")
		}
	case <-exited:
		// The ready line may race with exit; prefer the error tail.
		return nil, fail("session failed to start")
	case <-time.After(childReadyTimeout):
		_ = cmd.Process.Kill()
		return nil, fail("session did not become ready")
	}

	id := sid
	if id == "" {
		id = ready.SessionID
	}
	c := &child{
		gen: gen,
		id:  id, repoID: repo.ID, cmd: cmd, stdin: stdin, sockDir: sockDir,
		token: token, stderr: stderr, exited: exited, started: time.Now(), lastUsed: time.Now(),
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}
	c.client = &http.Client{Transport: transport}
	target := &url.URL{Scheme: "http", Host: "session"}
	c.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = target.Scheme
			pr.Out.URL.Host = target.Host
			pr.Out.Host = target.Host
			pr.Out.Header.Del("Origin")
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Set("Authorization", "Bearer "+token)
		},
		Transport:     transport,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			msg := "session is not responding"
			select {
			case <-c.exited:
				msg = "session exited"
			default:
			}
			if tail := c.stderr.Tail(5); tail != "" {
				msg += ": " + tail
			}
			log.Printf("desktop-engine: session %s proxy: %v", c.id, err)
			writeError(w, http.StatusBadGateway, msg)
		},
	}

	m.mu.Lock()
	if existing := m.children[c.id]; existing != nil || m.closed {
		m.mu.Unlock()
		m.shutdown(c)
		if existing != nil {
			return existing, nil
		}
		return nil, errors.New("engine is shutting down")
	}
	m.children[c.id] = c
	m.mu.Unlock()
	log.Printf("desktop-engine: session %s started (pid %d)", c.id, cmd.Process.Pid)

	go func() {
		<-exited
		m.mu.Lock()
		if m.children[c.id] == c {
			delete(m.children, c.id)
		}
		m.mu.Unlock()
		_ = os.RemoveAll(sockDir)
		log.Printf("desktop-engine: session %s exited", c.id)
	}()
	return c, nil
}

// shutdown closes the child's stdin, waits, then kills it.
func (m *sessionManager) shutdown(c *child) {
	_ = c.stdin.Close()
	select {
	case <-c.exited:
	case <-time.After(childStopTimeout):
		_ = c.cmd.Process.Kill()
		<-c.exited
	}
	if t, ok := c.client.Transport.(*http.Transport); ok {
		t.CloseIdleConnections()
	}
	_ = os.RemoveAll(c.sockDir)
}

func (m *sessionManager) stop(id string) {
	m.mu.Lock()
	c := m.children[id]
	delete(m.children, id)
	m.mu.Unlock()
	if c != nil {
		m.shutdown(c)
	}
}

// stopAll stops every child and refuses new ones.
func (m *sessionManager) stopAll() {
	m.mu.Lock()
	m.closed = true
	list := make([]*child, 0, len(m.children))
	for id, c := range m.children {
		list = append(list, c)
		delete(m.children, id)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range list {
		wg.Add(1)
		go func(c *child) {
			defer wg.Done()
			m.shutdown(c)
		}(c)
	}
	wg.Wait()
}

// reap stops children that are idle: not running a turn, no proxied request
// in flight, and unused for longer than the idle limit.
func (m *sessionManager) reap(ctx context.Context) {
	for _, c := range m.all() {
		if c.streams.Load() > 0 || c.idleFor() < m.idle {
			continue
		}
		st, err := c.status(ctx)
		if err != nil || st.Running {
			continue
		}
		log.Printf("desktop-engine: session %s idle, stopping", c.id)
		m.stop(c.id)
	}
}

func (m *sessionManager) runReaper(ctx context.Context) {
	t := time.NewTicker(m.reapEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.reap(ctx)
		}
	}
}

// statuses queries the children's status in parallel (a hung child costs at
// most childStatusTimeout, not one timeout per child).
func statuses(ctx context.Context, list []*child) map[*child]childStatus {
	out := make(map[*child]childStatus, len(list))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, c := range list {
		wg.Add(1)
		go func(c *child) {
			defer wg.Done()
			if st, err := c.status(ctx); err == nil {
				mu.Lock()
				out[c] = st
				mu.Unlock()
			}
		}(c)
	}
	wg.Wait()
	return out
}

func (m *sessionManager) working(ctx context.Context) int {
	n := 0
	for _, st := range statuses(ctx, m.all()) {
		if st.Running {
			n++
		}
	}
	return n
}

// --- HTTP handlers ---

const (
	pathRepoSessions   = pathRepositories + "/{rid}/sessions"
	pathRepoSession    = pathRepoSessions + "/{sid}"
	pathSessionsActive = "/local/v1/sessions/active"
)

func (s *server) registerSessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+pathRepoSessions, s.handleListSessions)
	mux.HandleFunc("POST "+pathRepoSessions, s.handleCreateSession)
	mux.HandleFunc("GET "+pathRepoSession+"/history", s.handleSessionHistory)
	mux.HandleFunc("POST "+pathRepoSession+"/turn", s.handleSessionTurn)
	mux.HandleFunc("GET "+pathRepoSession+"/stream", s.handleSessionProxy("stream"))
	mux.HandleFunc("GET "+pathRepoSession+"/status", s.handleSessionProxy("status"))
	mux.HandleFunc("POST "+pathRepoSession+"/stop", s.handleSessionProxy("stop"))
	mux.HandleFunc("GET "+pathRepoSession+"/files", s.withSessionRoot(handleListFiles))
	mux.HandleFunc("GET "+pathRepoSession+"/files/content", s.withSessionRoot(handleFileContent))
	mux.HandleFunc("POST "+pathRepoSession+"/open", s.withSessionRoot(s.handleOpen))
	mux.HandleFunc("GET "+pathRepoSession+"/terminal", s.withSessionRoot(s.handleTerminal))
	mux.HandleFunc("GET "+pathRepoSession+"/ports", s.withSessionRoot(s.handlePorts))
	s.registerGitRoutes(mux)
	mux.HandleFunc("POST "+pathRepoSession+"/reintegrate/{step}", s.handleReintegrate)
	mux.HandleFunc("POST "+pathRepositories+"/{rid}/open", s.handleRepositoryOpen)
	mux.HandleFunc("GET "+pathRepoSession+"/model", s.handleGetSessionModel)
	mux.HandleFunc("PUT "+pathRepoSession+"/model", s.handleSetSessionModel)
	mux.HandleFunc("GET "+pathRepoSession+"/permissions", s.handleSessionPermissions)
	mux.HandleFunc("POST "+pathRepoSession+"/permissions", s.handleSessionPermissions)
	mux.HandleFunc("POST "+pathRepoSession+"/handoff/push", s.handleHandoffPush)
	mux.HandleFunc("POST "+pathRepoSession+"/handoff-summary", s.handleHandoffSummary)
	mux.HandleFunc("PATCH "+pathRepoSession, s.handleRenameSession)
	mux.HandleFunc("DELETE "+pathRepoSession, s.handleDeleteSession)
	mux.HandleFunc("GET "+pathSessionsActive, s.handleSessionsActive)
	s.registerServiceRoutes(mux)
}

// repository resolves {rid}; it writes 404 and returns ok=false when unknown.
// Session routes only need the id and path, so it does not run git (enrich):
// these routes are polled and proxied constantly.
func (s *server) repository(w http.ResponseWriter, r *http.Request) (Repository, bool) {
	id := r.PathValue("rid")
	s.repos.mu.Lock()
	f, err := s.repos.load()
	s.repos.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return Repository{}, false
	}
	for _, st := range f.Repositories {
		if st.ID == id {
			return Repository{ID: st.ID, Name: filepath.Base(st.Path), Path: st.Path, AddedAt: st.AddedAt}, true
		}
	}
	writeError(w, http.StatusNotFound, ErrRepoNotFound.Error())
	return Repository{}, false
}

// SessionRootResolver is optionally implemented by a SessionStore whose
// sessions can be compacted into a chain: ConversationRoot returns the root
// of id's compaction chain (id itself when it has none). A running session
// whose history was compacted during a turn is listed under that root, while
// its child stays filed under the id it was opened with.
type SessionRootResolver interface {
	ConversationRoot(id string) string
}

// conversationRoot is id's compaction root, or id without a resolver.
func (s *server) conversationRoot(id string) string {
	if rr, ok := s.store.(SessionRootResolver); ok && s.store != nil {
		if root := rr.ConversationRoot(id); root != "" {
			return root
		}
	}
	return id
}

// repoChild returns our child for {sid} when it belongs to repo. sid may
// also be the compaction root of a child's session (the id the session list
// shows once a turn compacted it), so opening that row reaches the same
// child instead of starting a second one.
func (s *server) repoChild(repo Repository, sid string) *child {
	if c := s.sessions.get(sid); c != nil {
		if c.repoID != repo.ID {
			return nil
		}
		return c
	}
	if _, ok := s.store.(SessionRootResolver); !ok || s.store == nil {
		return nil
	}
	// Only on a miss: an id no child is filed under (the common path, a
	// child's own id, returned above without reading the index).
	for _, c := range s.sessions.forRepo(repo.ID) {
		if c.id != sid && s.conversationRoot(c.id) == sid {
			return c
		}
	}
	return nil
}

func (s *server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	list := []SessionSummary{}
	if s.store != nil {
		stored, err := s.store.List(r.Context(), repo.Path)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		list = append(list, stored...)
	}
	ours := map[string]*child{}
	// byRoot maps a compaction root to our child when a turn compacted the
	// child's session: the store lists the conversation under the root, the
	// child (and its lock) use the id it was opened with. That row is shown
	// with the child's id, so the conversation is listed once and opening it
	// reaches the running child.
	byRoot := map[string]*child{}
	var mine []*child
	for _, c := range s.sessions.forRepo(repo.ID) {
		ours[c.id] = c
		mine = append(mine, c)
		if root := s.conversationRoot(c.id); root != c.id {
			byRoot[root] = c
		}
	}
	st := statuses(r.Context(), mine)
	seen := map[string]bool{}
	for i := range list {
		if c := byRoot[list[i].ID]; c != nil && ours[list[i].ID] == nil {
			list[i].ID = c.id
			if list[i].Title == "" {
				list[i].Title = c.manualTitle()
			}
		}
		seen[list[i].ID] = true
		if c := ours[list[i].ID]; c != nil {
			// Held by our own child: never read-only.
			list[i].Working = st[c].Running
			if list[i].Workspace == nil {
				list[i].Workspace = c.workspaceInfo()
			}
			continue
		}
		// A session our own resume is starting already holds its lock.
		list[i].ReadOnly = s.store != nil && !s.sessions.startingNow(list[i].ID) && s.store.Locked(list[i].ID)
	}
	var fresh []SessionSummary
	for id, c := range ours {
		if seen[id] {
			continue
		}
		fresh = append(fresh, SessionSummary{ID: id, Title: c.freshTitle(), UpdatedAt: c.started.UTC().Format(time.RFC3339), Working: st[c].Running, Workspace: c.workspaceInfo()})
	}
	sort.SliceStable(fresh, func(i, j int) bool { return fresh[i].UpdatedAt > fresh[j].UpdatedAt })
	out := append(fresh, list...)
	if out == nil {
		out = []SessionSummary{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

// WorkspaceCopy is what a new workspace starts from.
type WorkspaceCopy string

const (
	// WorkspaceCopyCommitted starts from the last commit.
	WorkspaceCopyCommitted WorkspaceCopy = "committed"
	// WorkspaceCopyCurrentWork also carries the current uncommitted changes.
	WorkspaceCopyCurrentWork WorkspaceCopy = "current-work"
)

// WorkspaceRequest asks for a new session in a managed workspace.
type WorkspaceRequest struct {
	Mode string        `json:"mode"`
	Copy WorkspaceCopy `json:"copy"`
	Base string        `json:"base,omitempty"`
}

func (s *server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	var body struct {
		Workspace *WorkspaceRequest `json:"workspace"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	ws := body.Workspace
	if ws != nil {
		if ws.Mode != "independent" {
			writeError(w, http.StatusBadRequest, `workspace.mode must be "independent"`)
			return
		}
		if ws.Copy == "" {
			ws.Copy = WorkspaceCopyCommitted
		}
		if ws.Copy != WorkspaceCopyCommitted && ws.Copy != WorkspaceCopyCurrentWork {
			writeError(w, http.StatusBadRequest, `workspace.copy must be "committed" or "current-work"`)
			return
		}
		if strings.HasPrefix(ws.Base, "-") || strings.ContainsAny(ws.Base, " \t\n") {
			writeError(w, http.StatusBadRequest, "invalid workspace.base")
			return
		}
	}
	c, err := s.sessions.spawn(repo, "", ws)
	if err != nil {
		log.Printf("desktop-engine: start session in %s: %v", repo.Path, err)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	summary := SessionSummary{ID: c.id, Title: newSessionTitle, UpdatedAt: c.started.UTC().Format(time.RFC3339)}
	if _, err := c.root(r.Context()); err == nil {
		summary.Workspace = c.workspaceInfo()
	}
	writeJSON(w, http.StatusCreated, map[string]any{"session": summary})
}

func (s *server) handleSessionHistory(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	if c := s.repoChild(repo, sid); c != nil {
		c.serve(w, r, "history")
		return
	}
	if s.store == nil {
		writeError(w, http.StatusNotFound, ErrSessionNotFound.Error())
		return
	}
	msgs, err := s.store.History(r.Context(), repo.Path, sid)
	switch {
	case errors.Is(err, ErrSessionNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		if len(msgs) == 0 {
			msgs = json.RawMessage("[]")
		}
		writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
	}
}

func writeReadOnly(w http.ResponseWriter) {
	writeJSON(w, http.StatusLocked, map[string]string{"error": "read_only"})
}

func (s *server) handleSessionTurn(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	s.sessions.waitRestart(r.Context(), sid)
	c := s.repoChild(repo, sid)
	if c == nil {
		if s.sessions.get(sid) != nil {
			writeError(w, http.StatusNotFound, ErrSessionNotFound.Error())
			return
		}
		// A lock held while our own resume is starting is ours: wait for it.
		if s.store != nil && !s.sessions.startingNow(sid) && s.store.Locked(sid) {
			writeReadOnly(w)
			return
		}
		var err error
		c, err = s.sessions.start(r.Context(), repo, sid)
		if err != nil {
			if errors.Is(err, ErrSessionNotFound) {
				writeError(w, http.StatusNotFound, err.Error())
				return
			}
			if r.Context().Err() != nil {
				return
			}
			if errors.Is(err, errSessionLocked) {
				// A concurrent request may have started our own child.
				if c = s.repoChild(repo, sid); c != nil {
					c.serve(w, r, "turn")
					return
				}
				writeReadOnly(w)
				return
			}
			log.Printf("desktop-engine: resume session %s: %v", sid, err)
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	c = s.refreshStaleChild(r.Context(), repo, c)
	c.serve(w, r, "turn")
}

// refreshStaleChild restarts c when the shared config changed after it
// started and it is idle: no turn, no pending approval, no proxied stream.
// The session id is unchanged (resume). On any failure the old child is
// kept, so a turn is never lost to a restart attempt. One restart per
// session runs at a time; concurrent requests wait for it and use the new
// child.
func (s *server) refreshStaleChild(ctx context.Context, repo Repository, c *child) *child {
	stale := func(c *child) bool {
		c.mu.Lock()
		cgen := c.gen
		c.mu.Unlock()
		return cgen < s.sessions.gen.Load() && c.streams.Load() == 0
	}
	if !stale(c) {
		return c
	}
	done, ok := s.sessions.beginRestart(c.id)
	if !ok {
		s.sessions.waitRestart(ctx, c.id)
		if nc := s.repoChild(repo, c.id); nc != nil {
			return nc
		}
		return c
	}
	defer done()
	// Another request may have replaced c before we claimed the restart.
	if cur := s.repoChild(repo, c.id); cur != nil && cur != c {
		return cur
	}
	if !stale(c) {
		return c
	}
	st, err := c.status(ctx)
	if err != nil || st.Running || st.hasPending() {
		return c
	}
	log.Printf("desktop-engine: restarting session %s for new settings", c.id)
	title := c.freshTitle()
	s.sessions.stop(c.id)
	nc, err := s.sessions.start(ctx, repo, c.id)
	if err != nil {
		log.Printf("desktop-engine: restart session %s: %v", c.id, err)
		return c
	}
	if title != newSessionTitle {
		nc.setTitle(title)
	}
	return nc
}

func (s *server) handleSessionProxy(suffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.repository(w, r)
		if !ok {
			return
		}
		s.sessions.waitRestart(r.Context(), r.PathValue("sid"))
		c := s.repoChild(repo, r.PathValue("sid"))
		if c == nil {
			switch suffix {
			case "status":
				writeJSON(w, http.StatusOK, map[string]any{"running": false, "sessionId": r.PathValue("sid")})
			default:
				w.WriteHeader(http.StatusNoContent)
			}
			return
		}
		c.serve(w, r, suffix)
	}
}

func (s *server) handleSessionsActive(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int{"working": s.sessions.working(r.Context())})
}

// maxRenameBody bounds a rename request body.
const maxRenameBody = 4 << 10

// MaxTitleRunes bounds a user-set session title.
const MaxTitleRunes = 200

// ValidTitle trims title and reports whether it is an acceptable manual
// title (1-200 runes, one line). It is the one validator for the engine and
// the launcher.
func ValidTitle(title string) (string, bool) {
	t := strings.TrimSpace(title)
	if t == "" || utf8.RuneCountInString(t) > MaxTitleRunes || strings.ContainsAny(t, "\r\n") {
		return t, false
	}
	return t, true
}

// post sends a JSON POST to the child's /session/v1/<suffix> and returns the
// status code and the decoded error message, if any.
func (c *child) post(ctx context.Context, suffix string, body any) (int, string, error) {
	c.touch()
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://session/session/v1/"+suffix, strings.NewReader(string(raw)))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	var e struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&e)
	return resp.StatusCode, e.Error, nil
}

func (s *server) handleRenameSession(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	var req struct {
		Title string `json:"title"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxRenameBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	title, valid := ValidTitle(req.Title)
	if !valid {
		writeError(w, http.StatusBadRequest, ErrInvalidTitle.Error())
		return
	}
	if c := s.repoChild(repo, sid); c != nil {
		code, msg, err := c.post(r.Context(), "title", map[string]string{"title": title})
		switch {
		case err != nil:
			writeError(w, http.StatusBadGateway, "session is not responding")
		case code == http.StatusNoContent:
			c.setTitle(title)
			writeJSON(w, http.StatusOK, map[string]any{"session": map[string]string{"id": sid, "title": title}})
		case code == http.StatusBadRequest:
			writeError(w, http.StatusBadRequest, msg)
		default:
			if msg == "" {
				msg = fmt.Sprintf("rename failed (%d)", code)
			}
			writeError(w, http.StatusBadGateway, msg)
		}
		return
	}
	if s.sessions.get(sid) != nil {
		writeError(w, http.StatusNotFound, ErrSessionNotFound.Error())
		return
	}
	if s.store == nil {
		writeError(w, http.StatusNotFound, ErrSessionNotFound.Error())
		return
	}
	if !s.sessions.startingNow(sid) && s.store.Locked(sid) {
		writeReadOnly(w)
		return
	}
	err := s.store.Rename(r.Context(), repo.Path, sid, title)
	switch {
	case errors.Is(err, ErrSessionNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrInvalidTitle):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]any{"session": map[string]string{"id": sid, "title": title}})
	}
}

func (s *server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	s.sessions.waitRestart(r.Context(), sid)
	// The session's folder, resolved before the delete forgets it, so its
	// services can be stopped afterwards.
	var root string
	if c := s.repoChild(repo, sid); c != nil {
		root, _ = c.root(r.Context())
	} else if s.store != nil {
		root, _ = s.store.Root(r.Context(), repo.Path, sid)
	}
	hadChild := false
	if c := s.repoChild(repo, sid); c != nil {
		st, err := c.status(r.Context())
		if err != nil {
			// Unknown state: never stop a child that may be running a turn.
			writeError(w, http.StatusConflict, "busy")
			return
		}
		if st.Running {
			writeError(w, http.StatusConflict, "busy")
			return
		}
		// Stopping the child releases the session lock; an empty session it
		// created is deleted by the child itself on the way out.
		s.sessions.stop(sid)
		hadChild = true
	} else if s.sessions.get(sid) != nil || s.sessions.startingNow(sid) {
		writeError(w, http.StatusNotFound, ErrSessionNotFound.Error())
		return
	}
	if s.store == nil {
		if hadChild {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeError(w, http.StatusNotFound, ErrSessionNotFound.Error())
		return
	}
	if !hadChild && s.store.Locked(sid) {
		writeReadOnly(w)
		return
	}
	err := s.store.Delete(r.Context(), repo.Path, sid)
	switch {
	case err == nil:
		s.stopSessionServices(repo, root)
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, ErrSessionNotFound):
		if hadChild {
			s.stopSessionServices(repo, root)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrSessionLocked):
		writeReadOnly(w)
	case errors.Is(err, ErrSessionBusy):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

// stopSessionServices stops the services of a deleted session's workspace
// folder. The repository folder itself (current-branch sessions) is shared
// with the other sessions of the repository, so its services keep running.
func (s *server) stopSessionServices(repo Repository, root string) {
	if root == "" || s.services == nil {
		return
	}
	if sameDir(root, repo.Path) {
		return
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	s.services.stopRoot(root)
}

// sameDir reports whether a and b name the same folder.
func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// handleReintegrate runs one reintegration step in the session's child,
// which holds the workspace lease. A stored session gets a child first,
// like a turn.
func (s *server) handleReintegrate(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	switch sessionhost.ReintegrateStep(r.PathValue("step")) {
	case sessionhost.ReintegratePrepare, sessionhost.ReintegrateFinish, sessionhost.ReintegrateStashPop:
	default:
		writeError(w, http.StatusBadRequest, "unknown reintegrate step")
		return
	}
	c := s.repoChild(repo, sid)
	if c == nil {
		if s.sessions.get(sid) != nil {
			writeError(w, http.StatusNotFound, ErrSessionNotFound.Error())
			return
		}
		if s.store != nil && !s.sessions.startingNow(sid) && s.store.Locked(sid) {
			writeReadOnly(w)
			return
		}
		var err error
		c, err = s.sessions.start(r.Context(), repo, sid)
		if err != nil {
			switch {
			case errors.Is(err, ErrSessionNotFound):
				writeError(w, http.StatusNotFound, err.Error())
			case errors.Is(err, errSessionLocked):
				writeReadOnly(w)
			default:
				writeError(w, http.StatusBadGateway, err.Error())
			}
			return
		}
	}
	c.serve(w, r, "reintegrate/"+r.PathValue("step"))
}
