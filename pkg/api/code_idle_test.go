package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// codeTouchRecorder replaces the durable activity write and records it.
func codeTouchRecorder(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var touched []string
	oldFn, oldNow := codeTouchActivityFn, codeActivityNow
	codeTouchActivityFn = func(_ *sandbox.SessionRegistry, id string) {
		mu.Lock()
		touched = append(touched, id)
		mu.Unlock()
	}
	codeActivity.Range(func(k, _ any) bool { codeActivity.Delete(k); return true })
	t.Cleanup(func() {
		codeTouchActivityFn, codeActivityNow = oldFn, oldNow
		codeActivity.Range(func(k, _ any) bool { codeActivity.Delete(k); return true })
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), touched...)
	}
}

func TestCodeTouchActivityThrottles(t *testing.T) {
	touched := codeTouchRecorder(t)
	now := time.Unix(1_000_000, 0)
	codeActivityNow = func() time.Time { return now }
	codeTouchActivityReg(nil, "s1", false)
	codeTouchActivityReg(nil, "s1", false)
	if got := touched(); len(got) != 1 {
		t.Fatalf("touches within 30s = %v, want 1", got)
	}
	codeTouchActivityReg(nil, "s1", true) // forced (turn start/end)
	now = now.Add(31 * time.Second)
	codeTouchActivityReg(nil, "s1", false)
	if got := touched(); len(got) != 3 {
		t.Fatalf("touches = %v, want 3", got)
	}
	codeTouchActivityReg(nil, "", true)
	if got := touched(); len(got) != 3 {
		t.Fatal("empty id touched")
	}
}

// idleSweepEnv is a setup env with one running session and a sandbox
// store record for it.
type idleSweepEnv struct {
	*codeSetupEnv
	sid   string
	store store.SandboxSessionStore
	cmds  *[]string
}

func newIdleSweepEnv(t *testing.T, lastActive time.Time) *idleSweepEnv {
	t.Helper()
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, "understand").Session.ID
	cmds := codeServiceExecMock(e, `[]`)
	st, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put(context.Background(), &store.SandboxSession{SessionID: sid, ContainerName: "astn-" + sid, State: store.SandboxSessionStateRunning, LastActiveAt: lastActive}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { codeIdlePaused.Delete(sid) })
	return &idleSweepEnv{codeSetupEnv: e, sid: sid, store: st, cmds: cmds}
}

func (e *idleSweepEnv) target(ids map[string]string) CodeCloudIdleTarget {
	if ids == nil {
		ids = map[string]string{e.sid: "u1"}
	}
	return CodeCloudIdleTarget{Sandbox: e.store, Projects: e.projects, Limit: 30 * time.Minute,
		CodeSessionIDs: func(context.Context) (map[string]string, error) { return ids, nil }}
}

func TestCodeIdleSweepPausesIdleSession(t *testing.T) {
	e := newIdleSweepEnv(t, time.Now().Add(-2*time.Hour))
	n, err := CodeCloudIdleSweep(context.Background(), e.target(nil))
	if err != nil || n != 1 {
		t.Fatalf("sweep = %d %v", n, err)
	}
	stops := e.backend.StopSessionCalls()
	if len(stops) != 1 || stops[0] != e.sid {
		t.Fatalf("StopSession calls = %v", stops)
	}
	marked := false
	for _, c := range *e.cmds {
		marked = marked || strings.HasSuffix(c, "'mark-resume'")
	}
	if !marked {
		t.Fatalf("running targets not marked before stop: %v", *e.cmds)
	}
	rec := e.do(t, http.MethodGet, "/api/code/sessions/"+e.sid, nil)
	var v CodeSessionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if v.Status != CodeSessionPaused || v.PausedReason != "idle" || v.IdleLimitMinutes != 30 || v.PausedAt == "" {
		t.Fatalf("view after idle pause = %s", rec.Body.String())
	}
	// Resume clears the reason.
	if rec := e.do(t, http.MethodPost, "/api/code/sessions/"+e.sid+"/resume", nil); rec.Code != http.StatusOK {
		t.Fatalf("resume = %d %s", rec.Code, rec.Body.String())
	}
	rec = e.do(t, http.MethodGet, "/api/code/sessions/"+e.sid, nil)
	if strings.Contains(rec.Body.String(), "pausedReason") {
		t.Fatalf("pausedReason after resume: %s", rec.Body.String())
	}
}

func TestCodeIdleResumeClearsReason(t *testing.T) {
	e := newIdleSweepEnv(t, time.Now().Add(-2*time.Hour))
	if _, err := CodeCloudIdleSweep(context.Background(), e.target(nil)); err != nil {
		t.Fatal(err)
	}
	if _, ok := codeIdlePaused.Load(e.sid); !ok {
		t.Fatal("no idle record")
	}
	// A manual pause after resume carries no idle reason.
	e.do(t, http.MethodPost, "/api/code/sessions/"+e.sid+"/resume", nil)
	e.do(t, http.MethodPost, "/api/code/sessions/"+e.sid+"/pause", nil)
	rec := e.do(t, http.MethodGet, "/api/code/sessions/"+e.sid, nil)
	if strings.Contains(rec.Body.String(), "pausedReason") {
		t.Fatalf("manual pause shows idle reason: %s", rec.Body.String())
	}
}

func TestCodeIdleSweepSkips(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *idleSweepEnv) CodeCloudIdleTarget
	}{
		{"recent activity", func(e *idleSweepEnv) CodeCloudIdleTarget {
			_ = e.store.Put(context.Background(), &store.SandboxSession{SessionID: e.sid, State: store.SandboxSessionStateRunning, LastActiveAt: time.Now().Add(-time.Minute)})
			return e.target(nil)
		}},
		{"agent turn running", func(e *idleSweepEnv) CodeCloudIdleTarget {
			runner := newChatRunner(e.sid, "u1", CodeCloudAppName, false)
			getChatRunnerRegistry().Register(e.sid, runner)
			t.Cleanup(func() { getChatRunnerRegistry().Unregister(e.sid) })
			return e.target(nil)
		}},
		{"startup in progress", func(e *idleSweepEnv) CodeCloudIdleTarget {
			codeStartup.begin(e.sid, []CodeStartupStep{{ID: CodeStartupContainer, Status: CodeStartupPending}})
			t.Cleanup(func() { codeStartup.forget(e.sid) })
			return e.target(nil)
		}},
		{"project job running", func(e *idleSweepEnv) CodeCloudIdleTarget {
			b, _ := e.projects.GetBinding(context.Background(), e.sid)
			if _, ok := codeJobStart(b.ProjectID, context.Background()); !ok {
				t.Fatal("job already running")
			}
			t.Cleanup(func() { codeJobDone(b.ProjectID) })
			return e.target(nil)
		}},
		{"not a Code Cloud session", func(e *idleSweepEnv) CodeCloudIdleTarget {
			return e.target(map[string]string{"other-session": "u1"})
		}},
		{"not running", func(e *idleSweepEnv) CodeCloudIdleTarget {
			_ = e.store.Put(context.Background(), &store.SandboxSession{SessionID: e.sid, State: store.SandboxSessionStateEvicted, LastActiveAt: time.Now().Add(-2 * time.Hour)})
			return e.target(nil)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newIdleSweepEnv(t, time.Now().Add(-2*time.Hour))
			n, err := CodeCloudIdleSweep(context.Background(), tc.setup(e))
			if err != nil || n != 0 || len(e.backend.StopSessionCalls()) != 0 {
				t.Fatalf("paused %d (stops %v) err %v", n, e.backend.StopSessionCalls(), err)
			}
		})
	}
}

func TestCodeReadOnlyRoutesDoNotTouchActivity(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, "understand").Session.ID
	codeServiceExecMock(e, `[{"name":"mk-build","status":"exited","command":"make build","target":"build","exitCode":0}]`)
	touched := codeTouchRecorder(t)
	for _, path := range []string{"", "/ports", "/git", "/make/targets", "/services", "/files", "/git/pr"} {
		e.do(t, http.MethodGet, "/api/code/sessions/"+sid+path, nil)
	}
	if got := touched(); len(got) != 0 {
		t.Fatalf("read-only routes touched activity: %v", got)
	}
	e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/services/mk-build/restart", nil)
	if got := touched(); len(got) != 1 || got[0] != sid {
		t.Fatalf("service action touches = %v", got)
	}
}

// fakeTermStream is an ExecStream with fixed output.
type fakeTermStream struct {
	out    *strings.Reader
	mu     sync.Mutex
	wrote  []byte
	closed chan struct{}
}

func (f *fakeTermStream) Read(p []byte) (int, error) {
	n, err := f.out.Read(p)
	if err == io.EOF {
		<-f.closed
	}
	return n, err
}
func (f *fakeTermStream) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wrote = append(f.wrote, p...)
	return len(p), nil
}
func (f *fakeTermStream) Close() error {
	select {
	case <-f.closed:
	default:
		close(f.closed)
	}
	return nil
}
func (f *fakeTermStream) Resize(int, int) error { return nil }
func (f *fakeTermStream) Wait() (int, error)    { return 0, nil }

func TestBridgeTerminalActivity(t *testing.T) {
	srvStream := &fakeTermStream{out: strings.NewReader("hello\n"), closed: make(chan struct{})}
	var mu sync.Mutex
	calls := 0
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := terminalUpgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		bridgeTerminalActivity(conn, srvStream, func() { mu.Lock(); calls++; mu.Unlock() })
		close(done)
	}))
	defer srv.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws.ReadMessage(); err != nil { // output chunk
		t.Fatal(err)
	}
	_ = ws.WriteMessage(websocket.BinaryMessage, []byte("ls\n")) // input frame
	time.Sleep(100 * time.Millisecond)
	_ = ws.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("bridge did not end")
	}
	mu.Lock()
	defer mu.Unlock()
	if calls < 2 || !strings.Contains(string(srvStream.wrote), "ls") {
		t.Fatalf("activity calls = %d, wrote %q", calls, srvStream.wrote)
	}
}

// The sweep may run in another replica (the Kubernetes worker): the idle
// pause is recorded on the sandbox row and the API view reads it from there.
func TestCodeIdlePauseRecordedOnSandboxRow(t *testing.T) {
	e := newIdleSweepEnv(t, time.Now().Add(-2*time.Hour))
	if _, err := CodeCloudIdleSweep(context.Background(), e.target(nil)); err != nil {
		t.Fatal(err)
	}
	rec, err := e.store.Get(context.Background(), e.sid)
	if err != nil || rec == nil || rec.IdlePausedAt == nil {
		t.Fatalf("idle pause not recorded on the row: %+v %v", rec, err)
	}
	codeIdlePaused.Delete(e.sid) // another replica has no in-memory record
	SetCodeCloudIdleLimit(30 * time.Minute)
	t.Cleanup(func() { SetCodeCloudIdleLimit(0) })
	resp := CodeSessionResponse{ID: e.sid, Status: CodeSessionPaused}
	codeApplyIdlePause(&resp, rec)
	if resp.PausedReason != "idle" || resp.IdleLimitMinutes != 30 || resp.PausedAt == "" {
		t.Fatalf("view from row = %+v", resp)
	}
	codeSetIdlePausedAt(context.Background(), e.store, e.sid, nil)
	if rec, _ = e.store.Get(context.Background(), e.sid); rec.IdlePausedAt != nil {
		t.Fatal("not cleared")
	}
}
