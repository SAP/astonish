package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/store"
)

func codeGetRecipe(t *testing.T, e *codeImportTestEnv, id string) CodeProjectRecipeResponse {
	t.Helper()
	rec := e.do(t, http.MethodGet, "/api/code/projects/"+id+"/recipe", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get recipe = %d %s", rec.Code, rec.Body.String())
	}
	var out CodeProjectRecipeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func codePutRecipe(t *testing.T, e *codeImportTestEnv, id, script string) (int, CodeProjectRecipeSaveResponse, string) {
	t.Helper()
	rec := e.do(t, http.MethodPut, "/api/code/projects/"+id+"/recipe", map[string]string{"startScript": script, "note": "tweak"})
	var out CodeProjectRecipeSaveResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Body.String()
}

func TestCodeStartScriptImportsLegacyRepoScriptOnce(t *testing.T) {
	e := newCodeImportTestEnv(t, map[string]string{
		envbuilder.LegacyRecipePath:  "version: 1\ninstall:\n  - npm ci\n",
		envbuilder.LegacyStartScript: "npm run dev &\n",
		"package.json":               "{}",
	})
	p := e.importRepo(t)
	got := codeGetRecipe(t, e, p.ID)
	if got.Current == nil || got.Current.Revision != 1 || got.Current.Source != store.CodeRecipeImported || !strings.Contains(got.Current.StartScript, "npm run dev") || got.Current.RecipeYAML != "" || !strings.Contains(got.Current.Note, "imported from main@") {
		t.Fatalf("imported = %+v", got.Current)
	}
	fetches := e.fetches
	if again := codeGetRecipe(t, e, p.ID); again.Current.Revision != 1 || len(again.Revisions) != 1 || e.fetches != fetches {
		t.Fatalf("second read %+v fetches %d->%d", again, fetches, e.fetches)
	}
	if len(e.pushes) != 0 {
		t.Fatalf("import wrote to the repo: %v", e.pushes)
	}
}

func TestCodeStartScriptEmptyWithoutRepoScript(t *testing.T) {
	e := newCodeImportTestEnv(t, map[string]string{"package.json": `{"scripts":{"dev":"vite"}}`})
	p := e.importRepo(t)
	if got := codeGetRecipe(t, e, p.ID); got.Current != nil || len(got.Revisions) != 0 {
		t.Fatalf("no script = %+v", got)
	}
}

func TestCodeStartScriptSaveAndRestore(t *testing.T) {
	e := newCodeImportTestEnv(t, map[string]string{envbuilder.LegacyStartScript: "echo one\n"})
	p := e.importRepo(t)
	codeGetRecipe(t, e, p.ID)
	code, out, body := codePutRecipe(t, e, p.ID, "echo two\n")
	if code != http.StatusOK || !out.Changed || out.Revision.Revision != 2 || out.Revision.Source != store.CodeRecipeFromSettings || out.Revision.Note != "tweak" {
		t.Fatalf("save = %d %s", code, body)
	}
	if code, out, _ := codePutRecipe(t, e, p.ID, "echo two\n"); code != http.StatusOK || out.Changed || out.Revision.Revision != 2 {
		t.Fatalf("unchanged = %d %+v", code, out)
	}
	if code, _, body := codePutRecipe(t, e, p.ID, strings.Repeat("x", codeRecipeScriptLimit+1)); code != http.StatusBadRequest || !strings.Contains(body, "256 KiB") {
		t.Fatalf("big script = %d %s", code, body)
	}
	rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/recipe/revisions/1/restore", nil)
	var res CodeProjectRecipeSaveResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != http.StatusOK || res.Revision.Revision != 3 || res.Revision.Source != store.CodeRecipeRestored || res.Revision.StartScript != "echo one\n" {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/recipe/revisions/42/restore", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("restore missing = %d", rec.Code)
	}
	// An empty script is a revision too (sessions start without services).
	if code, out, body := codePutRecipe(t, e, p.ID, ""); code != http.StatusOK || out.Revision.Revision != 4 {
		t.Fatalf("empty = %d %s", code, body)
	}
	if len(e.pushes) != 0 {
		t.Fatalf("script edits pushed %v", e.pushes)
	}
}

func TestCodeStartScriptPutWithoutRevisionNeedsContent(t *testing.T) {
	e := newCodeImportTestEnv(t, map[string]string{})
	p := e.importRepo(t)
	if code, _, body := codePutRecipe(t, e, p.ID, "  "); code != http.StatusBadRequest {
		t.Fatalf("empty first script = %d %s", code, body)
	}
}

func TestCodeRecipeNoRepoIsNull(t *testing.T) {
	e := newCodeImportTestEnv(t, map[string]string{})
	p := e.importRepo(t)
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	cur.CloneURL = ""
	_ = e.projects.UpdateProject(context.Background(), cur)
	if got := codeGetRecipe(t, e, p.ID); got.Current != nil || len(got.Revisions) != 0 {
		t.Fatalf("no repo = %+v", got)
	}
}

func TestCodeStartScriptPushOverwritesAndRemoves(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	const start = "/root/.astonish/project/start-services.sh"
	if err := codePushStartScriptToSession(context.Background(), e.backend, sid, "/root/.astonish/project", &store.CodeRecipeRevision{StartScript: "echo start\n"}); err != nil {
		t.Fatal(err)
	}
	pushed := false
	for _, c := range e.backend.PushFileCalls() {
		if c.SessionID == sid && c.Path == start {
			pushed = c.Mode == 0o755
		}
	}
	if !pushed {
		t.Fatal("start script not pushed with mode 0755")
	}
	if err := codePushStartScriptToSession(context.Background(), e.backend, sid, "/root/.astonish/project", &store.CodeRecipeRevision{}); err != nil {
		t.Fatal(err)
	}
	removed := false
	for _, c := range e.backend.ExecCalls() {
		if c.SessionID == sid && strings.Join(c.Spec.Command, " ") == "rm -f "+start {
			removed = true
		}
	}
	if !removed {
		t.Fatal("empty script did not remove the session file")
	}
}
