package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// blockWorkspaceExec makes the provision's workspace mkdir wait on release.
func blockWorkspaceExec(env *codeImportTestEnv) (release func()) {
	ch := make(chan struct{})
	var once sync.Once
	inner := env.backend.ExecResultFn
	env.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		if strings.Contains(strings.Join(spec.Command, " "), "mkdir -p '/root/workspace/.astonish'") {
			<-ch
		}
		if inner != nil {
			return inner(id, spec)
		}
		return &sandbox.ExecResult{}, nil
	}
	return func() { once.Do(func() { close(ch) }) }
}

func TestCodeProjectSessionCreateReturnsStarting(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
	p := env.importRepo(t)
	release := blockWorkspaceExec(env)
	defer release()
	start := time.Now()
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	var s CodeSessionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &s)
	if time.Since(start) > 2*time.Second || s.Status != CodeSessionStarting || s.Startup == nil || s.Startup.Done {
		t.Fatalf("create did not return a starting session at once: %+v", s)
	}
	ids := []CodeStartupStepID{}
	for _, st := range s.Startup.Steps {
		ids = append(ids, st.ID)
	}
	if strings.Join(stepStrings(ids), ",") != "container,code,secrets,ready" {
		t.Fatalf("steps %v", ids)
	}
	// While blocked, GET still says starting with the container step running
	// (the background start marks it running shortly after create returns).
	var got CodeSessionResponse
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got = decodeCodeSessionRaw(t, env.do(t, http.MethodGet, "/api/code/sessions/"+s.ID, nil))
		if got.Status != CodeSessionStarting || got.Startup == nil || got.Startup.Done {
			t.Fatalf("while starting %+v %+v", got.Status, got.Startup)
		}
		if got.Startup.Current == CodeStartupContainer {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("container step never ran %+v", got.Startup)
		}
	}
	release()
	waitCodeSessionReady(t, env, s.ID)
	got = decodeCodeSessionRaw(t, env.do(t, http.MethodGet, "/api/code/sessions/"+s.ID, nil))
	if got.Status != CodeSessionRunning || !got.Startup.Done {
		t.Fatalf("after startup %+v %+v", got.Status, got.Startup)
	}
	for _, st := range got.Startup.Steps {
		if st.Status != CodeStartupDone {
			t.Fatalf("step %s = %s", st.ID, st.Status)
		}
	}
}

func stepStrings(ids []CodeStartupStepID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string(id)
	}
	return out
}

// decodeCodeSessionRaw decodes without waiting for the startup.
func decodeCodeSessionRaw(t *testing.T, rec interface{ Result() *http.Response }) CodeSessionResponse {
	t.Helper()
	var out CodeSessionResponse
	if err := json.NewDecoder(rec.Result().Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCodeStartupFailureShowsStepAndRetry(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
	p := env.importRepo(t)
	orig := codeSeedCheckoutFn
	t.Cleanup(func() { codeSeedCheckoutFn = orig })
	fail := true
	codeSeedCheckoutFn = func(ctx context.Context, b sandbox.Backend, ws string, p *store.CodeProject, id, token, branch string) error {
		if fail {
			return errors.New("clone failed for " + token)
		}
		return nil
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	var s CodeSessionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &s)
	v := waitCodeStartup(t, s.ID)
	if v.FailedStep != CodeStartupCode || strings.Contains(v.Error, codeProjectTestToken) || v.Error == "" {
		t.Fatalf("failure view %+v", v)
	}
	got := decodeCodeSessionRaw(t, env.do(t, http.MethodGet, "/api/code/sessions/"+s.ID, nil))
	if got.Status != CodeSessionError || got.Error == "" {
		t.Fatalf("failed session %+v", got)
	}
	fail = false
	rec = env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/startup/retry", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
	waitCodeSessionReady(t, env, s.ID)
	if rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/startup/retry", nil); rec.Code != http.StatusConflict {
		t.Fatalf("retry of a running session = %d", rec.Code)
	}
}

func TestCodeStartupRunsNoStartScript(t *testing.T) {
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi", "Makefile": "build:\n\techo built\n"})
	p := env.importRepo(t)
	var mu sync.Mutex
	var cmds []string
	inner := env.backend.ExecResultFn
	env.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		mu.Lock()
		cmds = append(cmds, strings.Join(spec.Command, " "))
		mu.Unlock()
		if inner != nil {
			return inner(id, spec)
		}
		return &sandbox.ExecResult{}, nil
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	var s CodeSessionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &s)
	waitCodeSessionReady(t, env, s.ID)
	mu.Lock()
	defer mu.Unlock()
	for _, c := range cmds {
		if strings.Contains(c, "start-services.sh") || strings.Contains(c, "make ") {
			t.Fatalf("startup ran %q", c)
		}
	}
}

func TestCodeSetupStartIsAsync(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/setup/"+string(store.CodeSetupEnvironment), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	var out CodeSetupStartResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Session.Startup == nil || out.Kickoff == "" {
		t.Fatalf("setup start %+v", out)
	}
	waitCodeSessionReady(t, e, out.Session.ID)
}
