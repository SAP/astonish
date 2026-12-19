package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// codeStepsWith returns kind's pipeline with the given statuses applied in
// order (remaining steps pending).
func codeStepsWith(kind store.CodeJobKind, statuses ...store.CodeStepStatus) []store.CodePublishStep {
	steps := codePendingSteps(kind)
	for i, s := range statuses {
		steps[i].Status = s
	}
	return steps
}

func codePipeIndex(kind store.CodeJobKind, id store.CodeStepID) int {
	for i, s := range store.CodePipeline(kind) {
		if s == id {
			return i
		}
	}
	return -1
}

func TestCodeResumeIndexDependencies(t *testing.T) {
	const d, f = store.CodeStepDone, store.CodeStepFailed
	cases := []struct {
		name  string
		kind  store.CodeJobKind
		steps []store.CodePublishStep
		want  store.CodeStepID
	}{
		{"publish failure resumes at publish", store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, d, d, d, d, f), store.CodeStepPublish},
		{"legacy kind defaults to publish", "", codeStepsWith("", d, d, d, d, f), store.CodeStepPublish},
		{"prove failure re-snapshots", store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, d, d, d, f), store.CodeStepSnapshot},
		{"snapshot failure resumes at snapshot", store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, d, d, f), store.CodeStepSnapshot},
		{"create_repo failure starts over", store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, f), store.CodeStepCreateRepo},
		{"environment prove failure re-snapshots", store.CodeJobEnvironment, codeStepsWith(store.CodeJobEnvironment, d, f), store.CodeStepSnapshot},
		{"environment publish failure resumes at publish", store.CodeJobEnvironment, codeStepsWith(store.CodeJobEnvironment, d, d, f), store.CodeStepPublish},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := codeResumeIndex(c.kind, c.steps)
			if want := codePipeIndex(c.kind, c.want); got != want {
				t.Fatalf("resume index = %d (%s), want %d (%s)", got, store.CodePipeline(c.kind)[got], want, c.want)
			}
		})
	}
	if got := codeResumeIndex(store.CodeJobPublish, codeStepsWith(store.CodeJobPublish, d, d, d, d, d)); got != len(store.CodePipeline(store.CodeJobPublish)) {
		t.Fatalf("all done resume = %d", got)
	}
	if got := store.CodePipeline(store.CodeJobEnvironment); !reflect.DeepEqual(got, []store.CodeStepID{store.CodeStepSnapshot, store.CodeStepProve, store.CodeStepPublish}) {
		t.Fatalf("environment pipeline = %v", got)
	}
	if got := store.CodePipeline(store.CodeJobPublish); !reflect.DeepEqual(got, []store.CodeStepID{store.CodeStepCreateRepo, store.CodeStepPush, store.CodeStepSnapshot, store.CodeStepProve, store.CodeStepPublish}) {
		t.Fatalf("publish pipeline = %v", got)
	}
}

func (e *codeProjectTestEnv) getProject(t *testing.T, id string) CodeProjectResponse {
	t.Helper()
	rec := e.do(t, http.MethodGet, "/api/code/projects/"+id, nil)
	var p CodeProjectResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode project: %v %s", err, rec.Body.String())
	}
	return p
}

func (e *codeProjectTestEnv) publishReady(t *testing.T) CodeProjectResponse {
	t.Helper()
	_, p := e.publish(t)
	return e.waitProject(t, p.ID, store.CodeProjectReady)
}

func TestCodeRebuildIsGone(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := env.publishReady(t)
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/rebuild", nil)
	if rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), "Save as environment") {
		t.Fatalf("rebuild = %d %s", rec.Code, rec.Body.String())
	}
	if got := env.getProject(t, p.ID); got.CurrentEnv != 1 || codeJobRunning(p.ID) {
		t.Fatalf("rebuild must not start a job: %+v", got)
	}
}

// The publish pipeline snapshots the origin session; the version records
// the base chain plus the layer, the default branch tip and the proof.
func TestCodePublishSnapshotsOriginSession(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	s, p := env.publish(t)
	env.waitProject(t, p.ID, store.CodeProjectReady)
	calls := env.backend.SnapshotCalls()
	if len(calls) != 1 || calls[0].SessionID != s.ID {
		t.Fatalf("snapshot calls = %+v", calls)
	}
	ev, _ := env.projects.GetEnvVersion(context.Background(), p.ID, 1)
	if !reflect.DeepEqual(ev.LayerChain, []string{"@base", "layer-1"}) || ev.CommitSHA != strings.Repeat("d", 40) {
		t.Fatalf("env v1 = %+v", ev)
	}
	if !strings.Contains(ev.ProofLog, "Ports: 5173") || strings.Contains(ev.ProofLog, codeProjectTestToken) {
		t.Fatalf("proof log = %q", ev.ProofLog)
	}
}

func TestCodeProjectViewListsEnvs(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := env.publishReady(t)
	got := env.getProject(t, p.ID)
	if got.Source != store.CodeSourcePublish || got.Pipeline != store.CodeJobPublish || got.RemoteSHA == "" {
		t.Fatalf("view = %+v", got)
	}
	if len(got.Envs) != 1 || got.Envs[0].Version != 1 || got.Envs[0].Status != store.CodeEnvProven ||
		got.Envs[0].Reason != "Initial (published from session)" || !strings.Contains(got.Envs[0].ProofLog, "Ports: 5173") || got.Envs[0].CreatedAt == "" {
		t.Fatalf("envs = %+v", got.Envs)
	}
	// A project without env versions lists an empty (non-nil) array.
	np := &store.CodeProject{Slug: "empty", Name: "e", RepoOwner: "o", RepoName: "e", Status: store.CodeProjectFailed}
	if err := env.projects.CreateProject(context.Background(), np); err != nil {
		t.Fatal(err)
	}
	rec := env.do(t, http.MethodGet, "/api/code/projects/"+np.ID, nil)
	if !strings.Contains(rec.Body.String(), `"envs":[]`) || !strings.Contains(rec.Body.String(), `"source":"publish"`) {
		t.Fatalf("empty project view = %s", rec.Body.String())
	}
}

func TestCodeSessionCreateAllowedWithoutEnv(t *testing.T) {
	env := newCodeProjectTestEnv(t)
	p := &store.CodeProject{Slug: "imp", Name: "imp", RepoOwner: "o", RepoName: "imp", Status: store.CodeProjectReady,
		Source: store.CodeSourceImport, CloneURL: "https://gh.example/o/imp.git", DefaultBranch: "main"}
	if err := env.projects.CreateProject(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	env.backend.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		if strings.Contains(strings.Join(spec.Command, " "), "rev-parse -q --verify HEAD") {
			return &sandbox.ExecResult{ExitCode: 1}, nil
		}
		return &sandbox.ExecResult{}, nil
	}
	rec := env.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("session without env = %d %s", rec.Code, rec.Body.String())
	}
	if s := decodeCodeSession(t, rec); s.EnvVersion != 0 || s.Error != "" {
		t.Fatalf("session %+v", s)
	}
	// A project whose repository is not created yet still refuses.
	np := &store.CodeProject{Slug: "pub", Name: "pub", RepoOwner: "o", RepoName: "pub", Status: store.CodeProjectPublishing}
	if err := env.projects.CreateProject(context.Background(), np); err != nil {
		t.Fatal(err)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/projects/"+np.ID+"/sessions", nil); rec.Code != http.StatusConflict {
		t.Fatalf("session before repo = %d", rec.Code)
	}
}

// Save as environment stops running Makefile-target services around the
// snapshot and restarts them after.
func TestCodeEnvironmentSaveRestartsMakeServices(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	e.withServices("mk-serve")
	e.saveEnv(t, p.ID, sid)
	e.waitProject(t, p.ID, store.CodeProjectReady)
	e.mu.Lock()
	defer e.mu.Unlock()
	stop, restart := -1, -1
	for i, c := range e.cmds {
		if strings.Contains(c, "'stop' 'mk-serve'") {
			stop = i
		}
		if strings.Contains(c, "'restart' 'mk-serve'") {
			restart = i
		}
	}
	if stop < 0 || restart < stop {
		t.Fatalf("mk-serve stop=%d restart=%d", stop, restart)
	}
}
