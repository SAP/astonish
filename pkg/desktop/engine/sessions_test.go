package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/desktop/sessionhost"
)

const (
	envSessionChild = "GO_WANT_DESKTOP_SESSION_CHILD"
	envSessionFail  = "GO_DESKTOP_SESSION_CHILD_FAIL"
	// envSessionTip makes a resumed fake child report "<id>-tip" as its
	// session id, like a real child resuming a compacted session.
	envSessionTip = "GO_DESKTOP_SESSION_CHILD_TIP"
	// envSessionLocked makes the fake child exit as if the session lock is
	// held by another process.
	envSessionLocked = "GO_DESKTOP_SESSION_CHILD_LOCKED"
	// envSessionDelay delays the fake child's ready line.
	envSessionDelay = "GO_DESKTOP_SESSION_CHILD_DELAY"
	// envSessionPIDDir is where each fake child records its pid at start, so
	// tests can count children without reading exec.Cmd fields the engine
	// writes concurrently.
	envSessionPIDDir = "GO_DESKTOP_SESSION_CHILD_PIDDIR"
)

func TestMain(m *testing.M) {
	if os.Getenv(envSessionChild) == "1" {
		os.Exit(runFakeSessionChild(os.Args[1:]))
	}
	// Never run the developer's login shell in tests.
	loginEnvSource = func(context.Context) []string { return os.Environ() }
	os.Exit(m.Run())
}

// fakeAgent is a scripted sessionhost.Agent: "slow" emits two texts 300ms
// apart, "block" waits until stopped, anything else echoes once.
type fakeAgent struct {
	id, dir         string
	workspace       *sessionhost.WorkspaceInfo
	provider, model string
	allFolders      bool
	// mode is the active mode; pins holds the per-mode models.
	mode string
	pins map[string]sessionhost.ModelPinInfo
}

func (a *fakeAgent) Turn(ctx context.Context, req sessionhost.TurnRequest, emit func(sessionhost.Event)) error {
	text := func(s string) {
		raw, _ := json.Marshal(map[string]any{"text": s})
		emit(sessionhost.Event{Type: "text", Data: raw})
	}
	switch req.Message {
	case "slow":
		text("first")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		text("second")
	case "block":
		text("blocking")
		<-ctx.Done()
		return ctx.Err()
	default:
		text("echo: " + req.Message)
	}
	return nil
}
func (a *fakeAgent) RespondSubAgent(string) bool { return false }
func (a *fakeAgent) History(context.Context) (json.RawMessage, error) {
	return json.RawMessage(`[{"role":"user","content":"from-child"}]`), nil
}
func (a *fakeAgent) Info() sessionhost.Info {
	mode := a.mode
	if mode == "" {
		mode = sessionhost.ModeNormal
	}
	return sessionhost.Info{SessionID: a.id, WorkingDir: a.dir, Configured: true, Workspace: a.workspace, Provider: a.provider, Model: a.model, Mode: mode, Modes: a.pins}
}

// Reintegrate makes the fake child a sessionhost.Reintegrator.
func (a *fakeAgent) Reintegrate(_ context.Context, step sessionhost.ReintegrateStep, allowStash bool, tip string) (sessionhost.Reintegration, error) {
	if a.workspace == nil {
		return sessionhost.Reintegration{}, errors.New("no workspace")
	}
	return sessionhost.Reintegration{Phase: sessionhost.ReintegratePhase("step-" + string(step)), SourceBranch: a.workspace.SourceBranch, WorkspaceBranch: a.workspace.Branch, SourceTip: tip, NeedsStash: allowStash}, nil
}
func (a *fakeAgent) Close() error { return nil }

// SetModel makes the fake child a sessionhost.ModelSetter: "nope" is
// unavailable, anything else switches the model of mode.
func (a *fakeAgent) SetModel(_ context.Context, mode, provider, model string) (sessionhost.Info, error) {
	if model == "nope" {
		return sessionhost.Info{}, fmt.Errorf("%w: no swap", sessionhost.ErrModelUnavailable)
	}
	if a.pins == nil {
		a.pins = map[string]sessionhost.ModelPinInfo{}
	}
	a.mode = mode
	a.pins[mode] = sessionhost.ModelPinInfo{Provider: provider, Model: model}
	a.provider, a.model = provider, model
	return a.Info(), nil
}

// SelectMode makes the fake child a sessionhost.ModeSelector: the mode's
// pin applies, else normal's.
func (a *fakeAgent) SelectMode(_ context.Context, mode string) (sessionhost.Info, error) {
	a.mode = mode
	for _, k := range []string{mode, sessionhost.ModeNormal} {
		if pin, ok := a.pins[k]; ok {
			a.provider, a.model = pin.Provider, pin.Model
			break
		}
	}
	return a.Info(), nil
}

func (a *fakeAgent) Permissions(context.Context) (sessionhost.Permissions, error) {
	return sessionhost.Permissions{AllFolders: a.allFolders, Source: "current_approvals"}, nil
}

func (a *fakeAgent) SetPermission(_ context.Context, scope sessionhost.PermissionScope, allow bool) (sessionhost.Permissions, error) {
	if scope == sessionhost.PermissionAllFolders {
		a.allFolders = allow
	}
	return a.Permissions(context.Background())
}

// HandoffSummary makes the fake child a sessionhost.HandoffSummarizer:
// branch "astonish/none" has no model, anything else is summarized.
func (a *fakeAgent) HandoffSummary(_ context.Context, branch string) (string, error) {
	if branch == "astonish/none" {
		return "", fmt.Errorf("%w: unconfigured", sessionhost.ErrNoModel)
	}
	return "## Goal\nsummary of " + a.id + " for " + branch, nil
}

// SetTitle makes the fake child a sessionhost.TitleSetter.
func (a *fakeAgent) SetTitle(_ context.Context, title string) error {
	if title == "bad" {
		return fmt.Errorf("%w: rejected", sessionhost.ErrInvalidTitle)
	}
	return nil
}

func runFakeSessionChild(args []string) int {
	if len(args) > 0 && args[0] == "desktop-session" {
		args = args[1:]
	}
	fs := flag.NewFlagSet("desktop-session", flag.ContinueOnError)
	dir := fs.String("dir", "", "")
	sess := fs.String("session", "", "")
	sock := fs.String("socket", "", "")
	ws := fs.String("workspace", "current", "")
	wsCopy := fs.String("workspace-copy", "", "")
	_ = fs.String("workspace-base", "", "")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if os.Getenv(envSessionFail) == "1" {
		fmt.Fprintln(os.Stderr, "boom: cannot open session store")
		return 3
	}
	if os.Getenv(envSessionLocked) == "1" {
		fmt.Fprintln(os.Stderr, "Error: something else entirely")
		return sessionhost.ExitSessionLocked
	}
	if d := os.Getenv(envSessionPIDDir); d != "" {
		_ = os.WriteFile(filepath.Join(d, strconv.Itoa(os.Getpid())), nil, 0o600)
	}
	if d, err := time.ParseDuration(os.Getenv(envSessionDelay)); err == nil {
		time.Sleep(d)
	}
	id := *sess
	if id == "" {
		id = fmt.Sprintf("fake-%d", os.Getpid())
	} else if os.Getenv(envSessionTip) == "1" {
		id += "-tip"
	}
	agent := &fakeAgent{id: id, dir: *dir}
	if *ws == "independent" {
		agent.workspace = &sessionhost.WorkspaceInfo{ID: "w1", Path: *dir + "/ws-" + *wsCopy, Branch: "astonish/ws-" + *wsCopy, SourceBranch: "main"}
		agent.dir = agent.workspace.Path
		_ = os.MkdirAll(agent.dir, 0o755)
	}
	err := sessionhost.Serve(context.Background(), sessionhost.ServeOptions{
		Stdin: os.Stdin, Stdout: os.Stdout, Socket: *sock, Agent: agent,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

type fakeStore struct {
	mu        sync.Mutex
	list      []SessionSummary
	locked    map[string]bool
	history   map[string]json.RawMessage
	renamed   map[string]string
	deleted   []string
	deleteErr error
	// roots maps a session id to its workspace folder (default: the repo).
	roots map[string]string
}

func (f *fakeStore) known(id string) bool {
	for _, s := range f.list {
		if s.ID == id {
			return true
		}
	}
	return false
}

func (f *fakeStore) Rename(_ context.Context, _, id, title string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.known(id) {
		return ErrSessionNotFound
	}
	if f.renamed == nil {
		f.renamed = map[string]string{}
	}
	f.renamed[id] = title
	return nil
}

func (f *fakeStore) Root(_ context.Context, dir, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.known(id) {
		return "", ErrSessionNotFound
	}
	if r, ok := f.roots[id]; ok {
		return r, nil
	}
	return dir, nil
}

func (f *fakeStore) Delete(_ context.Context, _, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if !f.known(id) {
		return ErrSessionNotFound
	}
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *fakeStore) List(context.Context, string) ([]SessionSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SessionSummary(nil), f.list...), nil
}
func (f *fakeStore) History(_ context.Context, _, id string) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.history[id]; ok {
		return h, nil
	}
	return nil, ErrSessionNotFound
}
func (f *fakeStore) Locked(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.locked[id]
}

type sessionEngine struct {
	*runningEngine
	repoID  string
	repoDir string
	pidDir  string
	mu      sync.Mutex
	cmds    []*exec.Cmd
}

func (e *sessionEngine) pids() []int {
	entries, _ := os.ReadDir(e.pidDir)
	out := make([]int, 0, len(entries))
	for _, en := range entries {
		if pid, err := strconv.Atoi(en.Name()); err == nil {
			out = append(out, pid)
		}
	}
	return out
}

type sessionEngineOpts struct {
	store     SessionStore
	settings  SettingsService
	opener    opener
	repoDir   string
	fail      bool
	tip       bool
	locked    bool
	delay     time.Duration
	idle      time.Duration
	reapEvery time.Duration
}

func startSessionEngine(t *testing.T, o sessionEngineOpts) *sessionEngine {
	t.Helper()
	base := t.TempDir()
	se := &sessionEngine{pidDir: t.TempDir()}
	pr, pw := io.Pipe()
	out := &lineWriter{first: make(chan string, 1)}
	done := make(chan error, 1)
	opts := Options{
		Stdin: pr, Stdout: out, ConfigBase: base, Version: "test", Sessions: o.store,
		sessionIdle: o.idle, sessionReapEvery: o.reapEvery, opener: o.opener, Settings: o.settings,
		ChildCommand: func(args []string) *exec.Cmd {
			cmd := exec.Command(os.Args[0], args...)
			cmd.Env = append(os.Environ(), envSessionChild+"=1", envSessionPIDDir+"="+se.pidDir)
			if o.fail {
				cmd.Env = append(cmd.Env, envSessionFail+"=1")
			}
			if o.tip {
				cmd.Env = append(cmd.Env, envSessionTip+"=1")
			}
			if o.locked {
				cmd.Env = append(cmd.Env, envSessionLocked+"=1")
			}
			if o.delay > 0 {
				cmd.Env = append(cmd.Env, envSessionDelay+"="+o.delay.String())
			}
			se.mu.Lock()
			se.cmds = append(se.cmds, cmd)
			se.mu.Unlock()
			return cmd
		},
	}
	go func() { done <- Run(context.Background(), opts) }()
	if _, err := fmt.Fprintf(pw, "%s\n", testToken); err != nil {
		t.Fatal(err)
	}
	var ready ReadyEvent
	select {
	case line := <-out.first:
		if err := json.Unmarshal([]byte(line), &ready); err != nil {
			t.Fatalf("ready line %q: %v", line, err)
		}
	case err := <-done:
		t.Fatalf("engine exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no ready line")
	}
	se.runningEngine = &runningEngine{base: fmt.Sprintf("http://127.0.0.1:%d", ready.Port), stdin: pw, done: done, config: base}
	t.Cleanup(func() {
		_ = pw.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
	})
	repoDir := o.repoDir
	if repoDir == "" {
		repoDir = t.TempDir()
	}
	se.repoDir = repoDir
	resp := se.do(t, http.MethodPost, pathRepositories, strings.NewReader(fmt.Sprintf(`{"path":%q}`, repoDir)), auth())
	var repo Repository
	if err := json.NewDecoder(resp.Body).Decode(&repo); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("add repo = %d %v", resp.StatusCode, err)
	}
	se.repoID = repo.ID
	return se
}

func (e *sessionEngine) sessionsPath() string { return pathRepositories + "/" + e.repoID + "/sessions" }

func (e *sessionEngine) create(t *testing.T) string {
	t.Helper()
	resp := e.do(t, http.MethodPost, e.sessionsPath(), nil, auth())
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("create = %d %s", resp.StatusCode, b)
	}
	var body struct {
		Session SessionSummary `json:"session"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Session.ID == "" {
		t.Fatalf("create body: %v %+v", err, body)
	}
	return body.Session.ID
}

func (e *sessionEngine) list(t *testing.T) []SessionSummary {
	t.Helper()
	var body struct {
		Sessions []SessionSummary `json:"sessions"`
	}
	resp := e.do(t, http.MethodGet, e.sessionsPath(), nil, auth())
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body.Sessions
}

func (e *sessionEngine) active(t *testing.T) int {
	t.Helper()
	var body struct {
		Working int `json:"working"`
	}
	if err := json.NewDecoder(e.do(t, http.MethodGet, pathSessionsActive, nil, auth()).Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body.Working
}

// turn posts a message and returns the SSE response (status checked by caller).
func (e *sessionEngine) turn(t *testing.T, sid, msg string) *http.Response {
	t.Helper()
	return e.do(t, http.MethodPost, e.sessionsPath()+"/"+sid+"/turn",
		strings.NewReader(fmt.Sprintf(`{"message":%q}`, msg)), auth("Content-Type", "application/json"))
}

// sseEvents reads event names until EOF; onEvent is called for each.
func sseEvents(body io.Reader, onEvent func(string)) []string {
	var evs []string
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		if name, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
			evs = append(evs, name)
			if onEvent != nil {
				onEvent(name)
			}
		}
	}
	return evs
}

func endsWithDone(evs []string) bool {
	n := 0
	for _, e := range evs {
		if e == "done" {
			n++
		}
	}
	return len(evs) > 0 && evs[len(evs)-1] == "done" && n == 1
}

func TestEngineSessionCreateListHistory(t *testing.T) {
	store := &fakeStore{
		list:    []SessionSummary{{ID: "stored-1", Title: "Old work", UpdatedAt: "2020-01-01T00:00:00Z", MessageCount: 3}},
		history: map[string]json.RawMessage{"stored-1": json.RawMessage(`[{"role":"user","content":"old"}]`)},
	}
	e := startSessionEngine(t, sessionEngineOpts{store: store})
	if got := e.list(t); len(got) != 1 || got[0].ID != "stored-1" || got[0].Working || got[0].ReadOnly {
		t.Fatalf("initial list = %+v", got)
	}
	id := e.create(t)
	got := e.list(t)
	if len(got) != 2 || got[0].ID != id || got[0].Title != newSessionTitle || got[1].ID != "stored-1" {
		t.Fatalf("list after create = %+v", got)
	}
	// History from the store without a child, and from the child when running.
	h := e.do(t, http.MethodGet, e.sessionsPath()+"/stored-1/history", nil, auth())
	b, _ := io.ReadAll(h.Body)
	if h.StatusCode != http.StatusOK || !strings.Contains(string(b), "old") {
		t.Fatalf("stored history = %d %s", h.StatusCode, b)
	}
	h = e.do(t, http.MethodGet, e.sessionsPath()+"/"+id+"/history", nil, auth())
	b, _ = io.ReadAll(h.Body)
	if h.StatusCode != http.StatusOK || !strings.Contains(string(b), "from-child") {
		t.Fatalf("child history = %d %s", h.StatusCode, b)
	}
	if r := e.do(t, http.MethodGet, e.sessionsPath()+"/nope/history", nil, auth()); r.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown history = %d", r.StatusCode)
	}
	if r := e.do(t, http.MethodGet, pathRepositories+"/unknown/sessions", nil, auth()); r.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown repo = %d", r.StatusCode)
	}
	if r := e.do(t, http.MethodGet, e.sessionsPath(), nil, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token = %d", r.StatusCode)
	}
	var st map[string]any
	if err := json.NewDecoder(e.do(t, http.MethodGet, e.sessionsPath()+"/stored-1/status", nil, auth()).Body).Decode(&st); err != nil || st["running"] != false {
		t.Fatalf("status without child = %v %v", st, err)
	}
	if r := e.do(t, http.MethodPost, e.sessionsPath()+"/stored-1/stop", nil, auth()); r.StatusCode != http.StatusNoContent {
		t.Fatalf("stop without child = %d", r.StatusCode)
	}
}

func TestEngineSessionTurnSSEThroughProxy(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}})
	id := e.create(t)
	resp := e.turn(t, id, "hello")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("turn = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if evs := sseEvents(resp.Body, nil); !endsWithDone(evs) || evs[0] != "text" {
		t.Fatalf("events = %v", evs)
	}
	var st map[string]any
	if err := json.NewDecoder(e.do(t, http.MethodGet, e.sessionsPath()+"/"+id+"/status", nil, auth()).Body).Decode(&st); err != nil || st["running"] != false || st["sessionId"] != id {
		t.Fatalf("status = %v %v", st, err)
	}
	// Reattach after the run replays it and ends with done.
	if evs := sseEvents(e.do(t, http.MethodGet, e.sessionsPath()+"/"+id+"/stream", nil, auth()).Body, nil); !endsWithDone(evs) {
		t.Fatalf("reattach events = %v", evs)
	}
	// Resuming a stored (not running) session starts a child on turn.
	resp = e.turn(t, "stored-xyz", "hi")
	if evs := sseEvents(resp.Body, nil); resp.StatusCode != http.StatusOK || !endsWithDone(evs) {
		t.Fatalf("resume turn = %d %v", resp.StatusCode, evs)
	}
}

// TestEngineTurnBodyFinishesAfterReplyStarts reproduces the race behind the
// cut-off turn streams: the child decodes the JSON message and starts its
// SSE reply while the rest of the request body is still on its way. Before
// the engine buffered proxied bodies, net/http closed the incoming body once
// the reply began, the proxy's body copy failed and the stream ended without
// "done". The client here sends the message, then holds the body open.
func TestEngineTurnBodyFinishesAfterReplyStarts(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}})
	id := e.create(t)
	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, e.base+e.sessionsPath()+"/"+id+"/turn", pr)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range auth("Content-Type", "application/json") {
		req.Header.Set(k, v)
	}
	// Content-Length is set, and the remainder (whitespace after the JSON
	// value) is larger than net/http's 256 KiB post-handler read allowance, so
	// the server closes the body as soon as the reply starts instead of
	// draining it.
	const tail = 1 << 20
	msg := `{"message":"slow"}`
	req.ContentLength = int64(len(msg) + tail)
	go func() {
		_, _ = io.WriteString(pw, msg)
		time.Sleep(150 * time.Millisecond) // the child is already replying
		_, _ = io.WriteString(pw, strings.Repeat(" ", tail))
		_ = pw.Close()
	}()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if evs := sseEvents(resp.Body, nil); resp.StatusCode != http.StatusOK || !endsWithDone(evs) || len(evs) != 3 {
		t.Fatalf("turn = %d %v, want text, text, done", resp.StatusCode, evs)
	}
}

func TestEngineProxyBodyTooLarge(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}})
	id := e.create(t)
	big := `{"message":"` + strings.Repeat("x", 48<<20) + `"}`
	resp := e.do(t, http.MethodPost, e.sessionsPath()+"/"+id+"/turn", strings.NewReader(big), auth("Content-Type", "application/json"))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized turn = %d", resp.StatusCode)
	}
}

func TestEngineSessionsParallelAndActive(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}})
	a, b := e.create(t), e.create(t)
	if a == b {
		t.Fatal("two sessions share an id")
	}
	var started sync.WaitGroup
	started.Add(2)
	results := make(chan []string, 2)
	for _, id := range []string{a, b} {
		resp := e.turn(t, id, "slow")
		go func() {
			first := true
			results <- sseEvents(resp.Body, func(string) {
				if first {
					first = false
					started.Done()
				}
			})
		}()
	}
	started.Wait()
	if n := e.active(t); n != 2 {
		t.Fatalf("active while both run = %d, want 2", n)
	}
	working := 0
	for _, s := range e.list(t) {
		if s.Working {
			working++
		}
	}
	if working != 2 {
		t.Fatalf("list working = %d, want 2", working)
	}
	for range 2 {
		if evs := <-results; !endsWithDone(evs) || len(evs) != 3 {
			t.Fatalf("parallel events = %v", evs)
		}
	}
	if n := e.active(t); n != 0 {
		t.Fatalf("active after = %d", n)
	}
}

func TestEngineSessionReadOnly(t *testing.T) {
	store := &fakeStore{
		list:   []SessionSummary{{ID: "held", Title: "Held", MessageCount: 2}},
		locked: map[string]bool{"held": true},
	}
	e := startSessionEngine(t, sessionEngineOpts{store: store})
	if got := e.list(t); len(got) != 1 || !got[0].ReadOnly {
		t.Fatalf("list = %+v", got)
	}
	resp := e.turn(t, "held", "hi")
	var body map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusLocked || body["error"] != "read_only" {
		t.Fatalf("turn on held session = %d %v", resp.StatusCode, body)
	}
	if len(e.pids()) != 0 {
		t.Fatal("a child was started for a held session")
	}
}

func TestEngineSessionStop(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}})
	id := e.create(t)
	resp := e.turn(t, id, "block")
	got := make(chan []string, 1)
	first := make(chan struct{})
	go func() {
		once := sync.Once{}
		got <- sseEvents(resp.Body, func(string) { once.Do(func() { close(first) }) })
	}()
	<-first
	if r := e.do(t, http.MethodPost, e.sessionsPath()+"/"+id+"/stop", nil, auth()); r.StatusCode != http.StatusNoContent {
		t.Fatalf("stop = %d", r.StatusCode)
	}
	select {
	case evs := <-got:
		if !endsWithDone(evs) {
			t.Fatalf("stopped events = %v", evs)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not end after stop")
	}
}

func TestEngineSessionIdleReaper(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}, idle: 50 * time.Millisecond, reapEvery: 50 * time.Millisecond})
	e.create(t)
	pids := e.pids()
	deadline := time.Now().Add(5 * time.Second)
	for len(e.list(t)) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("idle child was not reaped")
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitGone(t, pids)
}

func TestEngineSessionChildrenKilledOnShutdown(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}})
	id := e.create(t)
	e.create(t)
	resp := e.turn(t, id, "block")
	go func() { _, _ = io.Copy(io.Discard, resp.Body) }()
	pids := e.pids()
	if len(pids) != 2 {
		t.Fatalf("pids = %v", pids)
	}
	start := time.Now()
	_ = e.stdin.Close()
	select {
	case err := <-e.done:
		e.done <- err // let cleanup observe the exit too
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("engine did not exit")
	}
	waitGone(t, pids)
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("children took %v to exit", d)
	}
}

func TestEngineSessionChildFailsBeforeReady(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}, fail: true})
	resp := e.do(t, http.MethodPost, e.sessionsPath(), nil, auth())
	var body map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body["error"], "boom: cannot open session store") {
		t.Fatalf("create with failing child = %d %v", resp.StatusCode, body)
	}
}

func waitGone(t *testing.T, pids []int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for _, pid := range pids {
		for {
			err := syscall.Kill(pid, 0)
			if errors.Is(err, syscall.ESRCH) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("child %d still running", pid)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// lockingStore reports a session locked while any engine child holds it, like
// the real flock: the child the engine started for the session holds the lock.
type lockingStore struct {
	fakeStore
	held func(id string) bool
}

func (l *lockingStore) Locked(id string) bool { return l.held(id) }

// A resumed compacted session reports its tip id; the engine must keep
// addressing it by the root id it asked for (issue: second turn got 423 and a
// duplicate "New session" row appeared).
func TestEngineResumedCompactedSessionKeepsRootID(t *testing.T) {
	var e *sessionEngine
	store := &lockingStore{fakeStore: fakeStore{list: []SessionSummary{{ID: "root", Title: "Long work", UpdatedAt: "2020-01-01T00:00:00Z", MessageCount: 40}}}}
	store.held = func(id string) bool { return e != nil && len(e.pids()) > 0 && id == "root" }
	e = startSessionEngine(t, sessionEngineOpts{store: store, tip: true})
	for i := range 2 {
		resp := e.turn(t, "root", "hello")
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("turn %d on resumed root = %d %s", i+1, resp.StatusCode, b)
		}
		if evs := sseEvents(resp.Body, nil); !endsWithDone(evs) {
			t.Fatalf("turn %d events = %v", i+1, evs)
		}
	}
	if n := len(e.pids()); n != 1 {
		t.Fatalf("children started = %d, want 1", n)
	}
	got := e.list(t)
	if len(got) != 1 || got[0].ID != "root" || got[0].ReadOnly {
		t.Fatalf("list = %+v, want only root, not read-only", got)
	}
	var st map[string]any
	if err := json.NewDecoder(e.do(t, http.MethodGet, e.sessionsPath()+"/root/status", nil, auth()).Body).Decode(&st); err != nil || st["sessionId"] != "root-tip" {
		t.Fatalf("status for root = %v %v (must reach the live child)", st, err)
	}
	h := e.do(t, http.MethodGet, e.sessionsPath()+"/root/history", nil, auth())
	if b, _ := io.ReadAll(h.Body); !strings.Contains(string(b), "from-child") {
		t.Fatalf("history for root = %s (must come from the live child)", b)
	}
}

// Two turns racing on an idle session share one child instead of the loser
// failing on the lock and reporting read-only.
func TestEngineConcurrentTurnsOnIdleSessionShareOneChild(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}, delay: 300 * time.Millisecond})
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := e.turn(t, "idle-1", "hello")
			_, _ = io.Copy(io.Discard, resp.Body)
			codes <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(codes)
	ok, busy := 0, 0
	for c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			busy++ // the second turn met the first still running
		default:
			t.Fatalf("racing turn status = %d (want 200 or 409, never 423/502)", c)
		}
	}
	if ok == 0 || ok+busy != 2 {
		t.Fatalf("ok=%d busy=%d", ok, busy)
	}
	if n := len(e.pids()); n != 1 {
		t.Fatalf("children started = %d, want 1", n)
	}
}

// The lock is detected from the child's exit code, not its stderr wording.
func TestEngineLockedChildExitCodeIsReadOnly(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}, locked: true})
	resp := e.turn(t, "elsewhere", "hi")
	var body map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusLocked || body["error"] != "read_only" {
		t.Fatalf("turn on a session locked elsewhere = %d %v", resp.StatusCode, body)
	}
}

func TestRingBufferKeepsTail(t *testing.T) {
	r := &ringBuffer{max: 8}
	for _, s := range []string{"abc", "defg", "hijkl", "0123456789"} {
		_, _ = r.Write([]byte(s))
	}
	if got := string(r.buf); got != "23456789" {
		t.Fatalf("buf = %q", got)
	}
	_, _ = r.Write([]byte("xy"))
	if got := string(r.buf); got != "456789xy" || cap(r.buf) > 16 {
		t.Fatalf("buf = %q cap %d", got, cap(r.buf))
	}
}

// While our own resume is starting, the child already holds the session lock;
// the sidebar list must not show the session read-only in that window.
func TestEngineListNotReadOnlyWhileOwnResumeStarts(t *testing.T) {
	var e *sessionEngine
	store := &lockingStore{fakeStore: fakeStore{list: []SessionSummary{{ID: "root", Title: "Work", UpdatedAt: "2020-01-01T00:00:00Z", MessageCount: 3}}}}
	store.held = func(id string) bool { return e != nil && len(e.pids()) > 0 && id == "root" }
	e = startSessionEngine(t, sessionEngineOpts{store: store, delay: 600 * time.Millisecond})
	done := make(chan int, 1)
	go func() {
		resp := e.turn(t, "root", "hello")
		_, _ = io.Copy(io.Discard, resp.Body)
		done <- resp.StatusCode
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(e.pids()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("child not started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := e.list(t); len(got) != 1 || got[0].ReadOnly {
		t.Fatalf("list during own resume = %+v, want not read-only", got)
	}
	if code := <-done; code != http.StatusOK {
		t.Fatalf("turn = %d", code)
	}
}

// A request joining an in-flight start gives up when its client goes away,
// and never receives a child of another repository.
func TestSessionManagerStartJoinHonorsContextAndRepo(t *testing.T) {
	m := newSessionManager(nil, 0, 0)
	call := &startCall{done: make(chan struct{})}
	m.starting["s1"] = call
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.start(ctx, Repository{ID: "r1"}, "s1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("join with cancelled ctx = %v", err)
	}
	call.c = &child{id: "s1", repoID: "r2"}
	close(call.done)
	if _, err := m.start(context.Background(), Repository{ID: "r1"}, "s1"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("join from another repo = %v", err)
	}
	delete(m.starting, "s1")
	m.children["s1"] = call.c
	if _, err := m.start(context.Background(), Repository{ID: "r1"}, "s1"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("existing child of another repo = %v", err)
	}
	if c, err := m.start(context.Background(), Repository{ID: "r2"}, "s1"); err != nil || c != call.c {
		t.Fatalf("existing child of its repo = %v %v", c, err)
	}
}

func (e *sessionEngine) rename(t *testing.T, sid, title string) (int, string) {
	t.Helper()
	resp := e.do(t, http.MethodPatch, e.sessionsPath()+"/"+sid,
		strings.NewReader(fmt.Sprintf(`{"title":%q}`, title)), auth("Content-Type", "application/json"))
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (e *sessionEngine) remove(t *testing.T, sid string) (int, string) {
	t.Helper()
	resp := e.do(t, http.MethodDelete, e.sessionsPath()+"/"+sid, nil, auth())
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestEngineSessionRename(t *testing.T) {
	store := &fakeStore{
		list:   []SessionSummary{{ID: "stored", Title: "Old", MessageCount: 2}, {ID: "held", Title: "Held", MessageCount: 2}},
		locked: map[string]bool{"held": true},
	}
	e := startSessionEngine(t, sessionEngineOpts{store: store})
	if code, body := e.rename(t, "stored", "  New name "); code != http.StatusOK || !strings.Contains(body, `"title":"New name"`) {
		t.Fatalf("rename stored = %d %s", code, body)
	}
	if store.renamed["stored"] != "New name" {
		t.Fatalf("store renamed = %v", store.renamed)
	}
	if code, _ := e.rename(t, "stored", "   "); code != http.StatusBadRequest {
		t.Fatalf("empty title = %d", code)
	}
	if code, _ := e.rename(t, "stored", strings.Repeat("x", 201)); code != http.StatusBadRequest {
		t.Fatalf("long title = %d", code)
	}
	if code, _ := e.rename(t, "nope", "x"); code != http.StatusNotFound {
		t.Fatalf("unknown = %d", code)
	}
	if code, body := e.rename(t, "held", "x"); code != http.StatusLocked || !strings.Contains(body, "read_only") {
		t.Fatalf("held = %d %s", code, body)
	}
	// A live child: the rename goes to the child, not the store.
	id := e.create(t)
	if code, body := e.rename(t, id, "Live title"); code != http.StatusOK {
		t.Fatalf("rename live = %d %s", code, body)
	}
	if _, ok := store.renamed[id]; ok {
		t.Fatal("live rename must go through the child")
	}
	found := false
	for _, s := range e.list(t) {
		if s.ID == id {
			found = s.Title == "Live title"
		}
	}
	if !found {
		t.Fatalf("fresh session row does not show the manual title: %+v", e.list(t))
	}
	if code, _ := e.rename(t, id, "bad"); code != http.StatusBadRequest {
		t.Fatalf("child-rejected title = %d", code)
	}
}

func TestEngineSessionDelete(t *testing.T) {
	store := &fakeStore{
		list:   []SessionSummary{{ID: "stored", Title: "Old", MessageCount: 2}, {ID: "held", Title: "Held", MessageCount: 2}},
		locked: map[string]bool{"held": true},
	}
	e := startSessionEngine(t, sessionEngineOpts{store: store})
	if code, body := e.remove(t, "stored"); code != http.StatusNoContent {
		t.Fatalf("delete stored = %d %s", code, body)
	}
	if len(store.deleted) != 1 || store.deleted[0] != "stored" {
		t.Fatalf("deleted = %v", store.deleted)
	}
	if code, _ := e.remove(t, "nope"); code != http.StatusNotFound {
		t.Fatalf("unknown = %d", code)
	}
	if code, body := e.remove(t, "held"); code != http.StatusLocked || !strings.Contains(body, "read_only") {
		t.Fatalf("held = %d %s", code, body)
	}

	// Working child: 409, child untouched.
	id := e.create(t)
	resp := e.turn(t, id, "block")
	defer resp.Body.Close()
	waitUntil(t, func() bool {
		var st map[string]any
		_ = json.NewDecoder(e.do(t, http.MethodGet, e.sessionsPath()+"/"+id+"/status", nil, auth()).Body).Decode(&st)
		return st["running"] == true
	})
	if code, body := e.remove(t, id); code != http.StatusConflict || !strings.Contains(body, "busy") {
		t.Fatalf("delete working = %d %s", code, body)
	}
	_ = e.do(t, http.MethodPost, e.sessionsPath()+"/"+id+"/stop", nil, auth())
	sseEvents(resp.Body, nil)

	// Idle child (fresh, not stored): 204 and the child is gone.
	pid := e.pids()[len(e.pids())-1]
	if code, body := e.remove(t, id); code != http.StatusNoContent {
		t.Fatalf("delete idle child = %d %s", code, body)
	}
	for _, s := range e.list(t) {
		if s.ID == id {
			t.Fatalf("deleted session still listed: %+v", s)
		}
	}
	waitUntil(t, func() bool { return syscall.Kill(pid, 0) != nil })

	// Workspace busy elsewhere: 409 with the store's message.
	store.mu.Lock()
	store.list = append(store.list, SessionSummary{ID: "ws", MessageCount: 1})
	store.deleteErr = fmt.Errorf("%w: workspace is open in another window", ErrSessionBusy)
	store.mu.Unlock()
	if code, body := e.remove(t, "ws"); code != http.StatusConflict || !strings.Contains(body, "another window") {
		t.Fatalf("busy workspace = %d %s", code, body)
	}
	store.mu.Lock()
	store.deleteErr = ErrSessionLocked
	store.mu.Unlock()
	if code, _ := e.remove(t, "ws"); code != http.StatusLocked {
		t.Fatalf("store locked = %d", code)
	}
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestEngineSessionCreateInWorkspace(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}})
	resp := e.do(t, http.MethodPost, e.sessionsPath(), strings.NewReader(`{"workspace":{"mode":"independent","copy":"current-work"}}`), auth("Content-Type", "application/json"))
	var body struct {
		Session SessionSummary `json:"session"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d %v", resp.StatusCode, err)
	}
	ws := body.Session.Workspace
	if ws == nil || ws.Branch != "astonish/ws-current-work" || ws.SourceBranch != "main" {
		t.Fatalf("workspace = %+v (the child must get --workspace independent --workspace-copy current-work)", ws)
	}
	id := body.Session.ID
	var listed *SessionWorkspace
	for _, s := range e.list(t) {
		if s.ID == id {
			listed = s.Workspace
		}
	}
	if listed == nil || listed.Path != ws.Path {
		t.Fatalf("listed workspace = %+v", listed)
	}
	// Files resolve inside the workspace checkout, not the repository.
	if err := os.WriteFile(ws.Path+"/in-ws.txt", []byte("ws"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, http.MethodGet, e.sessionURL(id, "files/content")+"?path=in-ws.txt", nil, auth())
	if b, _ := io.ReadAll(r.Body); r.StatusCode != 200 || string(b) != "ws" {
		t.Fatalf("workspace file = %d %s", r.StatusCode, b)
	}
	r = e.do(t, http.MethodPost, e.sessionURL(id, "reintegrate/finish"), strings.NewReader(`{"allowStash":true,"expectedSourceTip":"abc"}`), auth("Content-Type", "application/json"))
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 || !strings.Contains(string(b), `"phase":"step-finish"`) || !strings.Contains(string(b), `"needsStash":true`) {
		t.Fatalf("reintegrate = %d %s", r.StatusCode, b)
	}
	if r := e.do(t, http.MethodPost, e.sessionURL(id, "reintegrate/nope"), nil, auth()); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad step = %d", r.StatusCode)
	}
	for _, bad := range []string{`{"workspace":{"mode":"current"}}`, `{"workspace":{"mode":"independent","copy":"everything"}}`, `{"workspace":{"mode":"independent","base":"--evil"}}`} {
		if r := e.do(t, http.MethodPost, e.sessionsPath(), strings.NewReader(bad), auth("Content-Type", "application/json")); r.StatusCode != http.StatusBadRequest {
			t.Fatalf("create %s = %d, want 400", bad, r.StatusCode)
		}
	}
}

func TestEngineReintegrateHeldElsewhere(t *testing.T) {
	store := &fakeStore{list: []SessionSummary{{ID: "held", MessageCount: 2}}, locked: map[string]bool{"held": true}}
	e := startSessionEngine(t, sessionEngineOpts{store: store})
	r := e.do(t, http.MethodPost, e.sessionURL("held", "reintegrate/prepare"), nil, auth())
	if r.StatusCode != http.StatusLocked {
		t.Fatalf("held = %d", r.StatusCode)
	}
}

func TestEngineRestartsStaleIdleChildBeforeTurn(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}, settings: newFakeSettings()})
	id := e.create(t)
	if evs := sseEvents(e.turn(t, id, "one").Body, nil); !endsWithDone(evs) {
		t.Fatalf("first turn = %v", evs)
	}
	if n := len(e.pids()); n != 1 {
		t.Fatalf("children = %d", n)
	}
	bump := func() {
		t.Helper()
		resp := e.do(t, http.MethodPost, pathProviders, strings.NewReader(fmt.Sprintf(`{"name":"p%d","type":"openai_compat","fields":{}}`, time.Now().UnixNano())), auth())
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("settings write = %d", resp.StatusCode)
		}
	}
	// A running child is never restarted by a settings change.
	resp := e.turn(t, id, "block")
	first := make(chan struct{})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		once := sync.Once{}
		sseEvents(resp.Body, func(string) { once.Do(func() { close(first) }) })
	}()
	<-first
	bump()
	if r := e.turn(t, id, "two"); r.StatusCode != http.StatusConflict {
		t.Fatalf("turn while running = %d", r.StatusCode)
	}
	if n := len(e.pids()); n != 1 {
		t.Fatalf("running child restarted: %d children", n)
	}
	if r := e.do(t, http.MethodPost, e.sessionsPath()+"/"+id+"/stop", nil, auth()); r.StatusCode != http.StatusNoContent {
		t.Fatalf("stop = %d", r.StatusCode)
	}
	waitUntil(t, func() bool {
		var st map[string]any
		_ = json.NewDecoder(e.do(t, http.MethodGet, e.sessionsPath()+"/"+id+"/status", nil, auth()).Body).Decode(&st)
		return st["running"] == false
	})
	// The stopped turn's proxied stream must be closed too: a child with an
	// open stream is never restarted.
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("stopped turn's stream did not end")
	}
	// The engine drops its stream count when the proxy handler returns, just
	// after the client sees the end of the body.
	time.Sleep(200 * time.Millisecond)
	// Idle and stale: the next turn runs in a fresh child with the same id.
	if evs := sseEvents(e.turn(t, id, "three").Body, nil); !endsWithDone(evs) {
		t.Fatalf("turn after restart = %v", evs)
	}
	if n := len(e.pids()); n != 2 {
		t.Fatalf("children after restart = %d", n)
	}
	// Not stale any more: no further restart.
	if evs := sseEvents(e.turn(t, id, "four").Body, nil); !endsWithDone(evs) {
		t.Fatalf("turn = %v", evs)
	}
	if n := len(e.pids()); n != 2 {
		t.Fatalf("children = %d", n)
	}
}

func TestChildStatusPending(t *testing.T) {
	for raw, want := range map[string]bool{`{"running":false}`: false, `{"pendingApproval":null}`: false, `{"pendingApproval":{"kind":"tool"}}`: true} {
		var st childStatus
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			t.Fatal(err)
		}
		if st.hasPending() != want {
			t.Errorf("%s pending = %v", raw, !want)
		}
	}
}

func TestEngineSessionModelAndPermissions(t *testing.T) {
	fs := newFakeSettings()
	fs.providers["fake"] = ProviderEntry{Name: "fake"}
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{list: []SessionSummary{{ID: "stored-1"}}}, settings: fs})
	id := e.create(t)
	path := e.sessionsPath() + "/" + id
	call := func(method, p, body string) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		resp := e.do(t, method, p, rd, auth())
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, out := call("PUT", path+"/model", `{"provider":"fake","model":"fake-b"}`); code != 200 || !strings.Contains(out, `"model":"fake-b"`) {
		t.Fatalf("switch = %d %s", code, out)
	}
	if code, out := call("GET", path+"/model", ""); code != 200 || !strings.Contains(out, "fake-b") {
		t.Fatalf("get = %d %s", code, out)
	}
	// The child cannot switch: an error, and the default is untouched.
	if code, out := call("PUT", path+"/model", `{"provider":"fake","model":"nope"}`); code != 409 || !strings.Contains(out, "model switching is not available") || fs.def != [2]string{} {
		t.Fatalf("unavailable = %d %s %v", code, out, fs.def)
	}
	if code, _ := call("PUT", path+"/model", `{"provider":"fake"}`); code != 400 {
		t.Fatalf("missing model = %d", code)
	}
	if code, _ := call("PUT", path+"/model", `{"mode":"bogus","provider":"fake","model":"m"}`); code != 400 {
		t.Fatalf("unknown mode = %d", code)
	}
	// Without a child: the stored session is resumed and switched.
	if code, out := call("PUT", e.sessionsPath()+"/stored-1/model", `{"provider":"fake","model":"m2"}`); code != 200 || !strings.Contains(out, `"model":"m2"`) || fs.def != [2]string{} {
		t.Fatalf("no child = %d %s %v", code, out, fs.def)
	}
	// Busy while a turn runs.
	resp := e.turn(t, id, "block")
	first := make(chan struct{})
	go func() {
		once := sync.Once{}
		sseEvents(resp.Body, func(string) { once.Do(func() { close(first) }) })
	}()
	<-first
	if code, _ := call("PUT", path+"/model", `{"provider":"fake","model":"x"}`); code != 409 {
		t.Fatalf("busy = %d", code)
	}
	e.do(t, http.MethodPost, path+"/stop", nil, auth())
	if code, out := call("GET", path+"/permissions", ""); code != 200 || !strings.Contains(out, `"allFolders":false`) {
		t.Fatalf("permissions = %d %s", code, out)
	}
	if code, out := call("POST", path+"/permissions", `{"scope":"all_folders","allow":true}`); code != 200 || !strings.Contains(out, `"allFolders":true`) {
		t.Fatalf("grant = %d %s", code, out)
	}
}

// Deleting a workspace session stops the services running in its folder;
// a current-branch session's services (the shared repository folder) stay.
func TestEngineDeleteWorkspaceSessionStopsServices(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make not installed")
	}
	repoDir, wsDir := t.TempDir(), t.TempDir()
	mk := []byte("run:\n\tsleep 30; echo done\n")
	for _, d := range []string{repoDir, wsDir} {
		if err := os.WriteFile(filepath.Join(d, "Makefile"), mk, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store := &fakeStore{
		list:  []SessionSummary{{ID: "ws1", MessageCount: 1}, {ID: "cur", MessageCount: 1}},
		roots: map[string]string{"ws1": wsDir},
	}
	e := startSessionEngine(t, sessionEngineOpts{store: store, repoDir: repoDir})
	run := func(sid string) int {
		t.Helper()
		var body struct{ Service serviceView }
		resp := e.do(t, http.MethodPost, e.sessionsPath()+"/"+sid+"/make/targets/run/run", nil, auth())
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("run in %s = %d", sid, resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Service.PID == 0 {
			t.Fatalf("run body %+v %v", body, err)
		}
		return body.Service.PID
	}
	wsPID, curPID := run("ws1"), run("cur")
	defer func() { _ = syscall.Kill(-curPID, syscall.SIGKILL) }()
	if code, body := e.remove(t, "ws1"); code != http.StatusNoContent {
		t.Fatalf("delete ws1 = %d %s", code, body)
	}
	if err := syscall.Kill(wsPID, 0); err == nil {
		t.Fatalf("service of the deleted workspace session still running (pid %d)", wsPID)
	}
	if code, body := e.remove(t, "cur"); code != http.StatusNoContent {
		t.Fatalf("delete cur = %d %s", code, body)
	}
	if err := syscall.Kill(curPID, 0); err != nil {
		t.Fatalf("service of the shared repository folder was stopped: %v", err)
	}
}

// Two turns racing on an idle child with stale settings restart it once,
// and both are answered by a child (never lost to the restart).
func TestRefreshStaleChildSerializesConcurrentTurns(t *testing.T) {
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{}, settings: newFakeSettings(), delay: 300 * time.Millisecond})
	id := e.create(t)
	if evs := sseEvents(e.turn(t, id, "one").Body, nil); !endsWithDone(evs) {
		t.Fatalf("first turn = %v", evs)
	}
	resp := e.do(t, http.MethodPost, pathProviders, strings.NewReader(`{"name":"pnew","type":"openai_compat","fields":{}}`), auth())
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("settings write = %d", resp.StatusCode)
	}
	var wg sync.WaitGroup
	type result struct {
		code int
		evs  []string
	}
	results := make(chan result, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := e.turn(t, id, "hello")
			defer r.Body.Close()
			res := result{code: r.StatusCode}
			if r.StatusCode == http.StatusOK {
				res.evs = sseEvents(r.Body, nil)
			}
			results <- res
		}()
	}
	wg.Wait()
	close(results)
	ok := 0
	for r := range results {
		switch {
		case r.code == http.StatusOK && endsWithDone(r.evs):
			ok++
		case r.code == http.StatusConflict:
			// served by the new child while the other turn was running
		default:
			t.Fatalf("turn during restart = %d %v", r.code, r.evs)
		}
	}
	if ok == 0 {
		t.Fatal("no turn completed")
	}
	if n := len(e.pids()); n != 2 {
		t.Fatalf("children = %d, want 2 (one restart)", n)
	}
}

// A session model change, through the engine's HTTP API and a real child,
// pins the model on that session for one mode and never writes the default.
func TestEngineSetSessionModelNeverWritesDefault(t *testing.T) {
	fs := newFakeSettings()
	fs.providers["fake"] = ProviderEntry{Name: "fake"}
	e := startSessionEngine(t, sessionEngineOpts{store: &fakeStore{list: []SessionSummary{{ID: "stored-1"}}}, settings: fs})
	dir, err := config.ConfigDirFromBase(e.config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	yaml := "general:\n  default_provider: fake\n  default_model: fake-a\nproviders:\n  fake:\n    type: openai_compat\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	summary := func() ConfigSummary {
		t.Helper()
		var s ConfigSummary
		if err := json.NewDecoder(e.do(t, http.MethodGet, pathConfigSummary, nil, auth()).Body).Decode(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := summary()
	if before.DefaultProvider != "fake" || before.DefaultModel != "fake-a" {
		t.Fatalf("summary before = %+v", before)
	}
	id := e.create(t)
	path := e.sessionsPath() + "/" + id + "/model"
	call := func(method, p, body string) (int, sessionModel) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		resp := e.do(t, method, p, rd, auth())
		var m sessionModel
		raw, _ := io.ReadAll(resp.Body)
		_ = json.Unmarshal(raw, &m)
		if resp.StatusCode != 200 {
			t.Fatalf("%s %s = %d %s", method, p, resp.StatusCode, raw)
		}
		return resp.StatusCode, m
	}
	if _, m := call("PUT", path, `{"mode":"normal","provider":"fake","model":"fake-n"}`); m.Model != "fake-n" || m.Mode != "normal" {
		t.Fatalf("normal = %+v", m)
	}
	if _, m := call("PUT", path, `{"mode":"plan","provider":"fake","model":"fake-p"}`); m.Model != "fake-p" || m.Mode != "plan" {
		t.Fatalf("plan = %+v", m)
	}
	if _, m := call("GET", path+"?mode=normal", ""); m.Model != "fake-n" || m.Mode != "normal" {
		t.Fatalf("get normal = %+v", m)
	}
	_, m := call("GET", path+"?mode=plan", "")
	if m.Model != "fake-p" || m.Modes["normal"].Model != "fake-n" || m.Modes["plan"].Model != "fake-p" {
		t.Fatalf("get plan = %+v", m)
	}
	// A stored session without a child is resumed and switched too.
	if _, m := call("PUT", e.sessionsPath()+"/stored-1/model", `{"mode":"plan","provider":"fake","model":"fake-s"}`); m.Model != "fake-s" {
		t.Fatalf("stored = %+v", m)
	}
	if fs.def != [2]string{} {
		t.Fatalf("SetDefault called: %v", fs.def)
	}
	if after := summary(); after.DefaultProvider != before.DefaultProvider || after.DefaultModel != before.DefaultModel {
		t.Fatalf("default changed: %+v -> %+v", before, after)
	}
}

// rootStore is a fakeStore whose sessions may have a compaction root.
type rootStore struct {
	fakeStore
	mu2   sync.Mutex
	roots map[string]string // session id -> compaction root
}

func (r *rootStore) ConversationRoot(id string) string {
	r.mu2.Lock()
	defer r.mu2.Unlock()
	if root, ok := r.roots[id]; ok {
		return root
	}
	return id
}

// A session compacted during a turn is listed by the store under its new
// compaction root while the child keeps the id it was opened with. The
// engine lists it once, under the child's id, and a request for the root
// reaches the same child instead of starting a second one.
func TestEngineCompactedSessionListedOnce(t *testing.T) {
	store := &rootStore{}
	e := startSessionEngine(t, sessionEngineOpts{store: store})
	id := e.create(t)
	// A turn compacts the session: the store now lists the archive root.
	store.mu2.Lock()
	store.roots = map[string]string{id: "archive-root"}
	store.mu2.Unlock()
	store.fakeStore.mu.Lock()
	store.fakeStore.list = []SessionSummary{{ID: "archive-root", Title: "Fleet Removal", MessageCount: 40}}
	store.fakeStore.mu.Unlock()

	list := e.list(t)
	if len(list) != 1 || list[0].ID != id || list[0].Title != "Fleet Removal" || list[0].ReadOnly {
		t.Fatalf("list = %+v, want one row with the child's id %s", list, id)
	}
	resp := e.do(t, http.MethodGet, e.sessionsPath()+"/archive-root/status", nil, auth())
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), id) {
		t.Fatalf("status by root = %d %s", resp.StatusCode, body)
	}
	if n := len(e.cmds); n != 1 {
		t.Fatalf("children started = %d, want 1", n)
	}
}
