package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestCodeProjectProcessSettings(t *testing.T) {
	env, p := newCodeResourcesEnv(t)
	if p.Process.EffectiveBase != "docs" || p.Process.ArtifactsBase != "" || p.Process.DefaultBase != "docs" {
		t.Fatalf("initial process view %+v", p.Process)
	}
	for _, bad := range []string{"../out", "/abs", ".git/x", "a b", "."} {
		if rec := env.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/process", map[string]string{"artifactsBase": bad}); rec.Code != http.StatusBadRequest {
			t.Fatalf("folder %q = %d %s", bad, rec.Code, rec.Body.String())
		}
	}
	rec := env.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/process", map[string]string{"artifactsBase": "specs/features/"})
	if rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body.String())
	}
	var out CodeProjectResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Process.ArtifactsBase != "specs/features" || out.Process.EffectiveBase != "specs/features" {
		t.Fatalf("saved view %+v", out.Process)
	}
	// Persisted: a fresh GET shows it.
	rec = env.do(t, http.MethodGet, "/api/code/projects/"+p.ID, nil)
	var got CodeProjectResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Process.EffectiveBase != "specs/features" {
		t.Fatalf("get view %+v", got.Process)
	}
	// Clearing returns to the default.
	rec = env.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/process", map[string]string{"artifactsBase": ""})
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || out.Process.ArtifactsBase != "" || out.Process.EffectiveBase != "docs" {
		t.Fatalf("clear = %d %+v", rec.Code, out.Process)
	}
	if rec := env.do(t, http.MethodPut, "/api/code/projects/nope/process", map[string]string{"artifactsBase": "x"}); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown project = %d", rec.Code)
	}
	// Another (non-admin) team member may not redirect the project's runs.
	if rec := env.asUser(t, "intruder", http.MethodPut, "/api/code/projects/"+p.ID+"/process"); rec.Code != http.StatusForbidden {
		t.Fatalf("member update = %d %s", rec.Code, rec.Body.String())
	}
}
