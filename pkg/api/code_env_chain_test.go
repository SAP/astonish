package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
)

func codeEnvRequest() *http.Request {
	return httptest.NewRequest(http.MethodGet, "/", nil)
}

func TestCodeEnvChainUnprovenFailsClosed(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	ctx := context.Background()
	_ = env.projects.BindSession(ctx, &store.CodeSessionBinding{SessionID: "s1", ProjectID: "p1", EnvVersion: 1, Role: store.CodeSessionProject})
	_ = env.projects.PutEnvVersion(ctx, &store.CodeEnvVersion{ProjectID: "p1", Version: 1, LayerChain: []string{"@base", "l1"}, Status: store.CodeEnvBuilding})
	chain, err := codeEnvChain(codeEnvRequest(), "s1")
	if !errors.Is(err, errCodeEnvUnavailable) || chain != nil || !strings.Contains(err.Error(), "Env v1") {
		t.Fatalf("unproven env = %v %v", chain, err)
	}
	// Missing version is also an error.
	_ = env.projects.BindSession(ctx, &store.CodeSessionBinding{SessionID: "s2", ProjectID: "p1", EnvVersion: 7, Role: store.CodeSessionProject})
	if _, err := codeEnvChain(codeEnvRequest(), "s2"); !errors.Is(err, errCodeEnvUnavailable) {
		t.Fatalf("missing env = %v", err)
	}
	// A proven env returns its chain.
	_ = env.projects.PutEnvVersion(ctx, &store.CodeEnvVersion{ProjectID: "p1", Version: 1, LayerChain: []string{"@base", "l1"}, Status: store.CodeEnvProven})
	if chain, err := codeEnvChain(codeEnvRequest(), "s1"); err != nil || len(chain) != 2 {
		t.Fatalf("proven env = %v %v", chain, err)
	}
}

func TestCodeEnvChainStandaloneUnchanged(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	_ = env.projects.BindSession(context.Background(), &store.CodeSessionBinding{SessionID: "origin", ProjectID: "p1", EnvVersion: 0, Role: store.CodeSessionOrigin})
	for _, id := range []string{"unbound", "origin"} {
		if chain, err := codeEnvChain(codeEnvRequest(), id); err != nil || chain != nil {
			t.Fatalf("%s = %v %v", id, chain, err)
		}
	}
}

func TestCodeProjectSessionEnvUnavailableNoDefaultLaunch(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	_, p := env.publish(t)
	env.waitProject(t, p.ID, store.CodeProjectReady)
	ev, _ := env.projects.GetEnvVersion(context.Background(), p.ID, 1)
	ev.Status = store.CodeEnvBuilding
	_ = env.projects.PutEnvVersion(context.Background(), ev)
	before := len(env.backend.CreateSessionCalls())

	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code >= 500 {
		t.Fatalf("project session = %d %s", rec.Code, rec.Body.String())
	}
	s := decodeCodeSession(t, rec)
	waitCodeStartup(t, s.ID)
	s = decodeCodeSession(t, env.do(t, http.MethodGet, "/api/code/sessions/"+s.ID, nil))
	if s.Status != CodeSessionError || !strings.Contains(s.Error, "Env v1") || s.Startup == nil || s.Startup.FailedStep != CodeStartupContainer {
		t.Fatalf("session with unavailable env = %+v", s)
	}
	for _, c := range env.backend.CreateSessionCalls()[before:] {
		if c.Spec.SessionID == s.ID {
			t.Fatalf("container launched without the project env: %+v", c.Spec.LayerChain)
		}
	}
}
