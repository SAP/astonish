package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
	persistent "github.com/SAP/astonish/pkg/session"
)

type codeTestEnv struct {
	backend *mock.MockBackend
	router  *mux.Router
	mu      sync.Mutex
	execs   []string
	scripts map[string]bool // sessionID -> start-services.sh exists
}

func newCodeTestEnv(t *testing.T, withPool bool) *codeTestEnv {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	fs, err := persistent.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := &codeTestEnv{backend: mock.New(), router: mux.NewRouter(), scripts: map[string]bool{}}
	env.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		cmd := strings.Join(spec.Command, " ")
		env.mu.Lock()
		env.execs = append(env.execs, cmd)
		has := env.scripts[id]
		env.mu.Unlock()
		if strings.Contains(cmd, "start-services.sh") {
			if has {
				return &sandbox.ExecResult{Stdout: []byte("ran\n")}, nil
			}
			return &sandbox.ExecResult{Stdout: []byte("absent\n")}, nil
		}
		return &sandbox.ExecResult{}, nil
	}
	comps := &StudioChatComponents{SessionService: fs, ChatAgent: &agent.ChatAgent{}}
	if withPool {
		comps.SandboxPool = sandbox.NewBackendPool(env.backend, sandbox.ResourceLimits{})
	}
	cm := GetChatManager()
	cm.mu.Lock()
	old := cm.components
	cm.components = comps
	cm.mu.Unlock()
	t.Cleanup(func() { cm.mu.Lock(); cm.components = old; cm.mu.Unlock() })
	registerCodeRoutes(env.router)
	return env
}

func (e *codeTestEnv) do(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

// waitCodeSessionReady waits for a session's background startup to finish
// and fails the test when it failed.
func waitCodeSessionReady(t *testing.T, _ any, id string) CodeStartupView {
	t.Helper()
	v := waitCodeStartup(t, id)
	if v.Error != "" {
		t.Fatalf("startup of %s failed at %s: %s", id, v.FailedStep, v.Error)
	}
	return v
}

// waitCodeStartup waits for a session's background startup to end (ok or failed).
func waitCodeStartup(t *testing.T, id string) CodeStartupView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		v, running, ok := codeStartup.get(id)
		if !ok {
			return v
		}
		if !running {
			return v
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("startup of %s did not finish", id)
	return CodeStartupView{}
}

func decodeCodeSession(t *testing.T, rec *httptest.ResponseRecorder) CodeSessionResponse {
	t.Helper()
	var out CodeSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	// Creates return at once with a background startup; let it end so the
	// test sees the provisioned container (the returned view is unchanged).
	if out.Startup != nil && !out.Startup.Done && out.Startup.Error == "" {
		waitCodeStartup(t, out.ID)
	}
	return out
}

func TestCodeSessionCreateListDelete(t *testing.T) {
	env := newCodeTestEnv(t, true)
	rec := env.do(t, http.MethodPost, "/api/code/sessions", map[string]string{"title": "Todo app"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	s := decodeCodeSession(t, rec)
	// Provisioning starts in the background; on the mock backend it can
	// finish before the response is built, so running is also valid here.
	if (s.Status != CodeSessionStarting && s.Status != CodeSessionRunning) || s.Startup == nil {
		t.Fatalf("create should return a starting session: %+v", s)
	}
	waitCodeSessionReady(t, env, s.ID)
	s = decodeCodeSession(t, env.do(t, http.MethodGet, "/api/code/sessions/"+s.ID, nil))
	if s.ID == "" || s.Status != CodeSessionRunning || s.Title != "Todo app" || s.Workspace != "/root/workspace" {
		t.Fatalf("unexpected session %+v", s)
	}
	if len(env.backend.CreateSessionCalls()) != 1 {
		t.Fatalf("expected one container, got %d", len(env.backend.CreateSessionCalls()))
	}
	rec = env.do(t, http.MethodGet, "/api/code/sessions", nil)
	var list []CodeSessionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != http.StatusOK || len(list) != 1 || list[0].ID != s.ID {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	// Studio chat namespace must not see the cloud session.
	if metas, _ := GetChatManager().fileStore().ListSessionMetas(studioChatAppName, studioChatUserID); len(metas) != 0 {
		t.Fatalf("cloud session leaked into Studio chat list: %+v", metas)
	}
	rec = env.do(t, http.MethodDelete, "/api/code/sessions/"+s.ID, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if got := env.backend.DestroySessionCalls(); len(got) == 0 || got[0] != s.ID {
		t.Fatalf("container not destroyed: %v", got)
	}
	if rec = env.do(t, http.MethodGet, "/api/code/sessions/"+s.ID, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get after delete = %d", rec.Code)
	}
}

func TestCodeSessionPauseResumeRunsNoStartScript(t *testing.T) {
	env := newCodeTestEnv(t, true)
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	waitCodeSessionReady(t, env, s.ID)
	rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/pause", nil)
	if rec.Code != http.StatusOK || decodeCodeSession(t, rec).Status != CodeSessionPaused {
		t.Fatalf("pause = %d %s", rec.Code, rec.Body.String())
	}
	var resumed struct {
		Status    CodeSessionStatus `json:"status"`
		Bootstrap string            `json:"bootstrap"`
	}
	env.mu.Lock()
	env.scripts[s.ID] = true
	env.mu.Unlock()
	rec = env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/resume", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &resumed)
	if rec.Code != http.StatusOK || resumed.Status != CodeSessionRunning || resumed.Bootstrap != "none" {
		t.Fatalf("resume = %d %s", rec.Code, rec.Body.String())
	}
	env.mu.Lock()
	defer env.mu.Unlock()
	for _, c := range env.execs {
		if strings.Contains(c, "start-services.sh") {
			t.Fatalf("resume ran a start script: %s", c)
		}
	}
}

func TestCodeSessionOwnership(t *testing.T) {
	env := newCodeTestEnv(t, true)
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	// A session of another app namespace is not a cloud session.
	fs := GetChatManager().fileStore()
	if err := fs.SetSessionTitle(t.Context(), s.ID, "x"); err != nil {
		t.Fatal(err)
	}
	if rec := env.do(t, http.MethodGet, "/api/code/sessions/does-not-exist", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown = %d", rec.Code)
	}
	if rec := env.do(t, http.MethodGet, "/api/code/sessions/bad$id", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("invalid id = %d", rec.Code)
	}
	// Another principal must not see it.
	req := httptest.NewRequest(http.MethodGet, "/api/code/sessions/"+s.ID, nil)
	req = req.WithContext(WithPlatformUser(req.Context(), &PlatformUser{ID: "intruder", OrgSlug: "o", TeamSlug: "t"}))
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("foreign get = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeSessionRequiresSandbox(t *testing.T) {
	env := newCodeTestEnv(t, false)
	rec := env.do(t, http.MethodPost, "/api/code/sessions", nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "sandbox") {
		t.Fatalf("create without sandbox = %d %s", rec.Code, rec.Body.String())
	}
}

func TestSessionTerminalRequiresRunning(t *testing.T) {
	env := newCodeTestEnv(t, true)
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/pause", nil)
	if rec := env.do(t, http.MethodGet, "/api/code/sessions/"+s.ID+"/terminal", nil); rec.Code != http.StatusConflict {
		t.Fatalf("terminal while paused = %d %s", rec.Code, rec.Body.String())
	}
}
