package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
	"github.com/SAP/astonish/pkg/store"
)

func TestCodeResourcesValidation(t *testing.T) {
	host := sandbox.HostCapacity{CPUs: 8, MemoryMiB: 16384}
	cases := []struct {
		name string
		req  store.CodeResources
		ok   bool
	}{
		{"default", store.CodeResources{}, true},
		{"4g3c", store.CodeResources{MemoryMiB: 4096, CPUs: 3}, true},
		{"max mem", store.CodeResources{MemoryMiB: 15872}, true},
		{"over mem", store.CodeResources{MemoryMiB: 16384}, false},
		{"too small", store.CodeResources{MemoryMiB: 512}, false},
		{"not multiple", store.CodeResources{MemoryMiB: 4000}, false},
		{"over cpu", store.CodeResources{CPUs: 9}, false},
		{"negative", store.CodeResources{CPUs: -1}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := codeValidateResources(c.req, host); (err == nil) != c.ok {
				t.Fatalf("validate %+v = %v, want ok=%v", c.req, err, c.ok)
			}
		})
	}
	// Unknown host: only the absolute ceiling applies.
	if err := codeValidateResources(store.CodeResources{MemoryMiB: 65536, CPUs: 64}, sandbox.HostCapacity{}); err != nil {
		t.Fatalf("unknown host: %v", err)
	}
	if err := codeValidateResources(store.CodeResources{MemoryMiB: 65792}, sandbox.HostCapacity{}); err == nil {
		t.Fatal("absolute ceiling not enforced")
	}
}

func newCodeResourcesEnv(t *testing.T) (*codeImportTestEnv, CodeProjectResponse) {
	t.Helper()
	env := newCodeImportTestEnv(t, map[string]string{"index.html": "hi"})
	env.backend.Caps.SupportsLiveResize = true
	env.backend.Capacity = sandbox.HostCapacity{CPUs: 8, MemoryMiB: 16384}
	p := env.importRepo(t)
	return env, p
}

func TestCodeResourcesAppliesToRunningSessions(t *testing.T) {
	env, p := newCodeResourcesEnv(t)
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("session = %d %s", rec.Code, rec.Body.String())
	}
	s := decodeCodeSession(t, rec)
	waitCodeSessionReady(t, env, s.ID)
	before := len(env.backend.ResizeCallsSnapshot())
	rec = env.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/resources", map[string]int{"memoryMiB": 4096, "cpus": 3})
	if rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body.String())
	}
	var out CodeProjectResourcesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Applied != 1 || out.Failed != 0 || !out.LiveResize {
		t.Fatalf("response %+v", out)
	}
	if out.Project.Resources.MemoryMiB != 4096 || out.Project.Resources.CPUs != 3 || out.Project.Resources.MaxCPUs != 8 || out.Project.Resources.MaxMemoryMiB != 15872 {
		t.Fatalf("view %+v", out.Project.Resources)
	}
	calls := env.backend.ResizeCallsSnapshot()[before:]
	if len(calls) != 1 || calls[0].SessionID != s.ID || calls[0].Limits.MemoryMiB != 4096 || calls[0].Limits.CPUs != 3 {
		t.Fatalf("resize calls %+v", calls)
	}
	if rec := env.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/resources", map[string]int{"memoryMiB": 163840}); rec.Code != http.StatusBadRequest {
		t.Fatalf("over capacity = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeResourcesNewSessionLimits(t *testing.T) {
	env, p := newCodeResourcesEnv(t)
	if rec := env.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/resources", map[string]int{"memoryMiB": 8192, "cpus": 4}); rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body.String())
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("session = %d %s", rec.Code, rec.Body.String())
	}
	s := decodeCodeSession(t, rec)
	waitCodeSessionReady(t, env, s.ID)
	var found bool
	for _, c := range env.backend.CreateSessionCalls() {
		if c.Spec.SessionID == s.ID {
			found = true
			if c.Spec.Limits.MemoryMiB != 8192 || c.Spec.Limits.CPUs != 4 {
				t.Fatalf("create limits %+v", c.Spec.Limits)
			}
		}
	}
	if !found {
		t.Fatal("session never created")
	}
}

func TestCodeEnvProveUsesProjectLimits(t *testing.T) {
	p := &store.CodeProject{Resources: store.CodeResources{MemoryMiB: 4096}}
	pool := sandbox.NewBackendPool(mock.New(), sandbox.ResourceLimits{CPUs: 2, MemoryMiB: 2048, PIDs: 100})
	j := &codeJob{pool: pool}
	o := j.proveOptions(p, &codePublishScratch{}, func(string) {})
	if o.Limits.MemoryMiB != 4096 || o.Limits.CPUs != 2 || o.Limits.PIDs != 100 {
		t.Fatalf("env prove limits %+v", o.Limits)
	}
}
