package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// newCodeLibraryEnv is a project env with an in-memory team library.
func newCodeLibraryEnv(t *testing.T) (*codeImportTestEnv, CodeProjectResponse, *process.MemPackStore) {
	t.Helper()
	env, p := newCodeResourcesEnv(t)
	mem := process.NewMemPackStore()
	saved := codeLibraryStore
	codeLibraryStore = func(*http.Request) process.PackStore { return mem }
	t.Cleanup(func() { codeLibraryStore = saved })
	return env, p, mem
}

func decodeLibraryDetail(t *testing.T, rec *httptest.ResponseRecorder) CodeLibraryDetail {
	t.Helper()
	var d CodeLibraryDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("decode %v: %s", err, rec.Body.String())
	}
	return d
}

// asMember sends body as a non-admin team member.
func asMember(t *testing.T, router http.Handler, userID, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req = req.WithContext(WithPlatformUser(req.Context(), &PlatformUser{ID: userID, Role: "member"}))
	req = req.WithContext(store.WithServices(req.Context(), &store.Services{Mode: store.ModePlatform}))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func forkSoftwareDev(t *testing.T, env *codeImportTestEnv, id string) CodeLibraryDetail {
	t.Helper()
	rec := env.do(t, http.MethodPost, "/api/code/processes", map[string]string{"from": process.DefaultPackID, "id": id})
	if rec.Code != http.StatusCreated {
		t.Fatalf("fork = %d %s", rec.Code, rec.Body.String())
	}
	return decodeLibraryDetail(t, rec)
}

func TestCodeLibraryForkEditDelete(t *testing.T) {
	env, _, _ := newCodeLibraryEnv(t)
	src, _ := process.Builtin(process.DefaultPackID)
	rec := env.do(t, http.MethodGet, "/api/code/processes", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"software-dev"`) || !strings.Contains(rec.Body.String(), `"builtin":true`) {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	d := forkSoftwareDev(t, env, "software-dev-copy")
	if d.View.Version != "1.0.0" || d.View.ForkedFrom != "software-dev@"+src.Version || !d.View.Editable || d.View.Builtin || d.View.CreatedBy == "" {
		t.Fatalf("fork view %+v", d.View)
	}
	old := d.View.Digest
	next := d.Pack.Clone()
	next.Roles[0].Name = "Product Lead"
	// A client cannot claim the pack: library metadata is the server's.
	next.Library = &process.LibraryInfo{CreatedBy: "mallory", ForkedFrom: "x@1"}
	rec = env.do(t, http.MethodPut, "/api/code/processes/software-dev-copy", map[string]any{"pack": next, "digest": old})
	if rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body.String())
	}
	d2 := decodeLibraryDetail(t, rec)
	if d2.View.Version != "1.0.1" || d2.Pack.Roles[0].Name != "Product Lead" || d2.View.CreatedBy != d.View.CreatedBy || d2.View.ForkedFrom != d.View.ForkedFrom {
		t.Fatalf("saved view %+v", d2.View)
	}
	if rec := env.do(t, http.MethodPut, "/api/code/processes/software-dev-copy", map[string]any{"pack": next, "digest": old}); rec.Code != http.StatusConflict {
		t.Fatalf("stale = %d %s", rec.Code, rec.Body.String())
	}
	bad := d2.Pack.Clone()
	bad.Rules[0].Needs = []process.KindID{"NOPE"}
	if rec := env.do(t, http.MethodPut, "/api/code/processes/software-dev-copy", map[string]any{"pack": bad, "digest": d2.View.Digest}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "rules[") {
		t.Fatalf("invalid = %d %s", rec.Code, rec.Body.String())
	}
	// No content change keeps the version.
	rec = env.do(t, http.MethodPut, "/api/code/processes/software-dev-copy", map[string]any{"yaml": d2.YAML, "digest": d2.View.Digest})
	if d3 := decodeLibraryDetail(t, rec); rec.Code != http.StatusOK || d3.View.Version != "1.0.1" {
		t.Fatalf("unchanged = %d %+v", rec.Code, d3.View)
	}
	rec = env.do(t, http.MethodGet, "/api/code/processes/software-dev-copy/yaml", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Disposition"), "software-dev-copy.yaml") || !strings.Contains(rec.Body.String(), "Product Lead") {
		t.Fatalf("yaml = %d %v", rec.Code, rec.Header())
	}
	rec = env.do(t, http.MethodPost, "/api/code/processes/_validate", map[string]any{"yaml": "schema: 1\nid: x\n"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":false`) {
		t.Fatalf("validate = %d %s", rec.Code, rec.Body.String())
	}
	cur := decodeLibraryDetail(t, env.do(t, http.MethodGet, "/api/code/processes/software-dev-copy", nil))
	if rec := env.do(t, http.MethodDelete, "/api/code/processes/software-dev-copy?digest=stale", nil); rec.Code != http.StatusConflict {
		t.Fatalf("stale delete = %d", rec.Code)
	}
	if rec := env.do(t, http.MethodDelete, "/api/code/processes/software-dev-copy?digest="+cur.View.Digest, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(t, http.MethodGet, "/api/code/processes/software-dev-copy", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("after delete = %d", rec.Code)
	}
}

func TestCodeLibraryPermissions(t *testing.T) {
	env, _, _ := newCodeLibraryEnv(t)
	d := forkSoftwareDev(t, env, "mine")
	rec := asMember(t, env.router, "intruder", http.MethodGet, "/api/code/processes/mine", nil)
	if v := decodeLibraryDetail(t, rec); rec.Code != http.StatusOK || v.View.Editable {
		t.Fatalf("member get = %d %+v", rec.Code, v.View)
	}
	if rec := asMember(t, env.router, "intruder", http.MethodPut, "/api/code/processes/mine", map[string]any{"yaml": d.YAML, "digest": d.View.Digest}); rec.Code != http.StatusForbidden {
		t.Fatalf("member put = %d", rec.Code)
	}
	if rec := asMember(t, env.router, "intruder", http.MethodDelete, "/api/code/processes/mine?digest="+d.View.Digest, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("member delete = %d", rec.Code)
	}
	// The creator (a member) may edit their own pack.
	rec = asMember(t, env.router, "alice", http.MethodPost, "/api/code/processes", map[string]string{"from": process.DefaultPackID, "id": "alices"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("member fork = %d %s", rec.Code, rec.Body.String())
	}
	a := decodeLibraryDetail(t, rec)
	if !a.View.Editable || a.View.CreatedBy != "alice" {
		t.Fatalf("alice view %+v", a.View)
	}
	if rec := asMember(t, env.router, "alice", http.MethodPut, "/api/code/processes/alices", map[string]any{"yaml": strings.Replace(a.YAML, "Product Owner", "PO", 1), "digest": a.View.Digest}); rec.Code != http.StatusOK {
		t.Fatalf("creator put = %d %s", rec.Code, rec.Body.String())
	}
	sd := decodeLibraryDetail(t, env.do(t, http.MethodGet, "/api/code/processes/software-dev", nil))
	if !sd.View.Builtin || sd.View.Editable {
		t.Fatalf("builtin view %+v", sd.View)
	}
	if rec := env.do(t, http.MethodPut, "/api/code/processes/software-dev", map[string]any{"yaml": sd.YAML, "digest": sd.View.Digest}); rec.Code != http.StatusForbidden {
		t.Fatalf("builtin put = %d", rec.Code)
	}
	if rec := env.do(t, http.MethodDelete, "/api/code/processes/software-dev?digest=x", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("builtin delete = %d", rec.Code)
	}
	for _, id := range []string{"software-dev", "Bad Id", strings.Repeat("a", 41)} {
		if rec := env.do(t, http.MethodPost, "/api/code/processes", map[string]string{"from": process.DefaultPackID, "id": id}); rec.Code != http.StatusBadRequest {
			t.Fatalf("id %q = %d", id, rec.Code)
		}
	}
}

func TestCodeLibraryImport(t *testing.T) {
	env, _, _ := newCodeLibraryEnv(t)
	sd := decodeLibraryDetail(t, env.do(t, http.MethodGet, "/api/code/processes/software-dev", nil))
	rec := env.do(t, http.MethodPost, "/api/code/processes", map[string]string{"yaml": sd.YAML, "id": "imported", "name": "Imported"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("import = %d %s", rec.Code, rec.Body.String())
	}
	d := decodeLibraryDetail(t, rec)
	if d.View.ID != "imported" || d.View.Name != "Imported" || d.View.ForkedFrom != "" || d.View.CreatedBy == "" {
		t.Fatalf("import view %+v", d.View)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/processes", map[string]string{"yaml": sd.YAML, "id": "imported"}); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate = %d", rec.Code)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/processes", map[string]string{"yaml": "nope: [", "id": "broken"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("broken = %d", rec.Code)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/processes", map[string]string{"id": "neither"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("neither = %d", rec.Code)
	}
}

func TestCodeLibraryNoTeam(t *testing.T) {
	env, _ := newCodeResourcesEnv(t)
	saved := codeLibraryStore
	codeLibraryStore = func(*http.Request) process.PackStore { return nil }
	t.Cleanup(func() { codeLibraryStore = saved })
	for _, path := range []string{"/api/code/processes", "/api/code/processes/software-dev"} {
		if rec := env.do(t, http.MethodGet, path, nil); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), codeLibraryNoTeam) {
			t.Fatalf("%s = %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestCodeProjectProcessesAvailableDefault(t *testing.T) {
	env, p, _ := newCodeLibraryEnv(t)
	forkSoftwareDev(t, env, "copy")
	put := func(body any) *httptest.ResponseRecorder {
		return env.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/process", body)
	}
	if rec := put(map[string]any{"packIds": []string{"copy"}}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "default process must be available") {
		t.Fatalf("default not offered = %d %s", rec.Code, rec.Body.String())
	}
	if rec := put(map[string]any{"packIds": []string{"copy", "ghost"}, "packId": "copy"}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "unknown process") {
		t.Fatalf("unknown = %d %s", rec.Code, rec.Body.String())
	}
	rec := put(map[string]any{"packIds": []string{"copy", "copy"}, "packId": "copy"})
	if rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body.String())
	}
	var out CodeProjectResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Process.PackIDs) != 1 || out.Process.PackID != "copy" || out.Process.EffectivePackID != "copy" {
		t.Fatalf("view %+v", out.Process)
	}
	// An artifactsBase-only body leaves the processes unchanged.
	rec = put(map[string]string{"artifactsBase": "specs"})
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || out.Process.ArtifactsBase != "specs" || out.Process.PackID != "copy" || len(out.Process.PackIDs) != 1 {
		t.Fatalf("artifacts only = %d %+v", rec.Code, out.Process)
	}
	rec = env.do(t, http.MethodGet, "/api/code/process/packs?projectId="+p.ID, nil)
	var packs struct {
		Packs         []codePackListInfo `json:"packs"`
		DefaultPackID string             `json:"defaultPackId"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &packs)
	if rec.Code != http.StatusOK || len(packs.Packs) != 1 || packs.Packs[0].ID != "copy" || packs.DefaultPackID != "copy" {
		t.Fatalf("packs = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.do(t, http.MethodGet, "/api/code/process/packs", nil)
	if !strings.Contains(rec.Body.String(), `"id":"copy"`) || !strings.Contains(rec.Body.String(), `"defaultPackId":"software-dev"`) {
		t.Fatalf("all packs = %s", rec.Body.String())
	}
	// Starting: the project only runs what it offers; the default is its copy.
	proj, _ := env.projects.GetProject(t.Context(), p.ID)
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	if _, err := codeResolvePack(req, process.DefaultPackID, proj); !errors.Is(err, errCodePackNotOffered) {
		t.Fatalf("not offered = %v", err)
	}
	if pk, err := codeResolvePack(req, "", proj); err != nil || pk.ID != "copy" {
		t.Fatalf("default = %v %v", pk, err)
	}
	d := decodeLibraryDetail(t, env.do(t, http.MethodGet, "/api/code/processes/copy", nil))
	if len(d.View.AvailableIn) != 1 || len(d.View.DefaultIn) != 1 {
		t.Fatalf("usage %+v", d.View)
	}
	if rec := env.do(t, http.MethodDelete, "/api/code/processes/copy?digest="+d.View.Digest, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Used by") {
		t.Fatalf("delete in use = %d %s", rec.Code, rec.Body.String())
	}
	if rec := put(map[string]any{"packIds": []string{}, "packId": ""}); rec.Code != http.StatusOK {
		t.Fatalf("reset = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(t, http.MethodDelete, "/api/code/processes/copy?digest="+d.View.Digest, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
}
