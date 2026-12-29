package engine

import (
	"bufio"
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

	"github.com/SAP/astonish/pkg/desktop/sessionhost"
)

// ErrSessionNotFound is returned by SessionStore.History for an id that does
// not belong to the repository.
var ErrSessionNotFound = errors.New("session not found")

// SessionStore lists persisted Code sessions and serves their history without
// a session child. pkg/launcher implements it over the Code session files.
type SessionStore interface {
	// List returns dir's sessions, newest first.
	List(ctx context.Context, dir string) ([]SessionSummary, error)
	// History returns the session transcript (JSON array of StudioMessage).
	History(ctx context.Context, dir, id string) (json.RawMessage, error)
	// Locked reports whether another process currently holds the session.
	Locked(id string) bool
}

// SessionSummary is one entry of a repository's session list.
type SessionSummary struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	UpdatedAt    string `json:"updatedAt"`
	MessageCount int    `json:"messageCount"`
	Working      bool   `json:"working"`
	ReadOnly     bool   `json:"readOnly"`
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

	streams  atomic.Int32
	mu       sync.Mutex
	lastUsed time.Time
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
	Running bool `json:"running"`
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

// serve proxies r to the child's /session/v1/<suffix>.
func (c *child) serve(w http.ResponseWriter, r *http.Request, suffix string) {
	c.streams.Add(1)
	c.touch()
	defer func() {
		c.touch()
		c.streams.Add(-1)
	}()
	r2 := r.Clone(r.Context())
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
	closed   bool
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
	return &sessionManager{command: command, idle: idle, reapEvery: reapEvery, children: map[string]*child{}, starting: map[string]*startCall{}}
}

func defaultChildCommand(configBase string) func(args []string) *exec.Cmd {
	return func(args []string) *exec.Cmd {
		exe, err := os.Executable()
		if err != nil {
			exe = os.Args[0]
		}
		cmd := exec.Command(exe, args...)
		if configBase != "" {
			cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+configBase)
		}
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
		return m.spawn(repo, "")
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
	call.c, call.err = m.spawn(repo, sid)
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
func (m *sessionManager) spawn(repo Repository, sid string) (*child, error) {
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
	sock := filepath.Join(sockDir, "s.sock")
	args := []string{"desktop-session", "--dir", repo.Path, "--socket", sock}
	if sid != "" {
		args = append(args, "--session", sid)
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
		id: id, repoID: repo.ID, cmd: cmd, stdin: stdin, sockDir: sockDir,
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
	mux.HandleFunc("GET "+pathSessionsActive, s.handleSessionsActive)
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

// repoChild returns our child for {sid} when it belongs to repo.
func (s *server) repoChild(repo Repository, sid string) *child {
	c := s.sessions.get(sid)
	if c == nil || c.repoID != repo.ID {
		return nil
	}
	return c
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
	var mine []*child
	for _, c := range s.sessions.forRepo(repo.ID) {
		ours[c.id] = c
		mine = append(mine, c)
	}
	st := statuses(r.Context(), mine)
	seen := map[string]bool{}
	for i := range list {
		seen[list[i].ID] = true
		if c := ours[list[i].ID]; c != nil {
			// Held by our own child: never read-only.
			list[i].Working = st[c].Running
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
		fresh = append(fresh, SessionSummary{ID: id, Title: newSessionTitle, UpdatedAt: c.started.UTC().Format(time.RFC3339), Working: st[c].Running})
	}
	sort.SliceStable(fresh, func(i, j int) bool { return fresh[i].UpdatedAt > fresh[j].UpdatedAt })
	writeJSON(w, http.StatusOK, map[string]any{"sessions": append(fresh, list...)})
}

func (s *server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	c, err := s.sessions.start(r.Context(), repo, "")
	if err != nil {
		log.Printf("desktop-engine: start session in %s: %v", repo.Path, err)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"session": SessionSummary{
		ID: c.id, Title: newSessionTitle, UpdatedAt: c.started.UTC().Format(time.RFC3339),
	}})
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
	c.serve(w, r, "turn")
}

func (s *server) handleSessionProxy(suffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.repository(w, r)
		if !ok {
			return
		}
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
