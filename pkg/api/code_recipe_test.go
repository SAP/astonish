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

func codePutRecipe(t *testing.T, e *codeImportTestEnv, id, yaml, script string) (int, CodeProjectRecipeSaveResponse, string) {
	t.Helper()
	rec := e.do(t, http.MethodPut, "/api/code/projects/"+id+"/recipe", map[string]string{"recipeYaml": yaml, "startScript": script, "note": "tweak"})
	var out CodeProjectRecipeSaveResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Body.String()
}

func TestCodeRecipeImportsLegacyRepoRecipeOnce(t *testing.T) {
	e := newCodeImportTestEnv(t, map[string]string{
		envbuilder.LegacyRecipePath:  "version: 1\ninstall:\n  - npm ci\n",
		envbuilder.LegacyStartScript: "npm run dev &\n",
		"package.json":               "{}",
	})
	p := e.importRepo(t)
	got := codeGetRecipe(t, e, p.ID)
	if got.Current == nil || got.Current.Revision != 1 || got.Current.Source != store.CodeRecipeImported || !strings.Contains(got.Current.StartScript, "npm run dev") || !strings.Contains(got.Current.Note, "imported from main@") {
		t.Fatalf("imported = %+v", got.Current)
	}
	fetches := e.fetches
	// Imported once: later reads do not fetch again.
	if again := codeGetRecipe(t, e, p.ID); again.Current.Revision != 1 || len(again.Revisions) != 1 || e.fetches != fetches {
		t.Fatalf("second read %+v fetches %d->%d", again, fetches, e.fetches)
	}
	if len(e.pushes) != 0 {
		t.Fatalf("import wrote to the repo: %v", e.pushes)
	}
}

func TestCodeRecipeDetectsWithoutRepoRecipe(t *testing.T) {
	e := newCodeImportTestEnv(t, map[string]string{"package.json": `{"scripts":{"dev":"vite"}}`, "package-lock.json": "{}"})
	p := e.importRepo(t)
	got := codeGetRecipe(t, e, p.ID)
	if got.Current == nil || got.Current.Source != store.CodeRecipeDetected || !strings.Contains(got.Current.RecipeYAML, "npm ci") {
		t.Fatalf("detected = %+v", got.Current)
	}
}

func TestCodeRecipeInvalidLegacyNotStored(t *testing.T) {
	e := newCodeImportTestEnv(t, map[string]string{envbuilder.LegacyRecipePath: "version: 7\n"})
	p := e.importRepo(t)
	rec := e.do(t, http.MethodGet, "/api/code/projects/"+p.ID+"/recipe", nil)
	if rec.Code == http.StatusOK || !strings.Contains(rec.Body.String(), envbuilder.LegacyRecipePath) {
		t.Fatalf("invalid legacy recipe = %d %s", rec.Code, rec.Body.String())
	}
	if revs, _ := e.projects.ListRecipeRevisions(context.Background(), p.ID); len(revs) != 0 {
		t.Fatalf("stored %+v", revs)
	}
}

func TestCodeRecipeSaveValidateAndRestore(t *testing.T) {
	e := newCodeImportTestEnv(t, map[string]string{envbuilder.LegacyRecipePath: "version: 1\ninstall:\n  - npm ci\n"})
	p := e.importRepo(t)
	codeGetRecipe(t, e, p.ID)
	code, out, body := codePutRecipe(t, e, p.ID, "version: 1\ninstall:\n  - npm ci\n  - npm run build\n", "echo hi\n")
	if code != http.StatusOK || !out.Changed || out.Revision.Revision != 2 || out.Revision.Source != store.CodeRecipeFromSettings || out.Revision.Note != "tweak" {
		t.Fatalf("save = %d %s", code, body)
	}
	// Unchanged content keeps the revision.
	if code, out, _ := codePutRecipe(t, e, p.ID, "version: 1\ninstall:\n  - npm ci\n  - npm run build\n", "echo hi\n"); code != http.StatusOK || out.Changed || out.Revision.Revision != 2 {
		t.Fatalf("unchanged = %d %+v", code, out)
	}
	// Invalid YAML is a 400 with the parse message, nothing stored.
	if code, _, body := codePutRecipe(t, e, p.ID, "version: 99\n", ""); code != http.StatusBadRequest || !strings.Contains(body, "version") {
		t.Fatalf("invalid = %d %s", code, body)
	}
	if code, _, body := codePutRecipe(t, e, p.ID, "version: 1\n", strings.Repeat("x", codeRecipeScriptLimit+1)); code != http.StatusBadRequest || !strings.Contains(body, "256 KiB") {
		t.Fatalf("big script = %d %s", code, body)
	}
	// Restore r1 creates r3 with the old content.
	rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/recipe/revisions/1/restore", nil)
	var res CodeProjectRecipeSaveResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != http.StatusOK || res.Revision.Revision != 3 || res.Revision.Source != store.CodeRecipeRestored || res.Revision.Note != "restored from r1" || strings.Contains(res.Revision.RecipeYAML, "build") {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/recipe/revisions/42/restore", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("restore missing = %d", rec.Code)
	}
	got := codeGetRecipe(t, e, p.ID)
	if got.Current.Revision != 3 || len(got.Revisions) != 3 || got.Revisions[0].Revision != 3 {
		t.Fatalf("history %+v", got)
	}
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	if cur.RecipeRevision != 3 {
		t.Fatalf("current revision %d", cur.RecipeRevision)
	}
	if len(e.pushes) != 0 {
		t.Fatalf("recipe edits pushed %v", e.pushes)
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

func TestCodeRecipePushPullSession(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	// The agent's own edits are not overwritten by a later push.
	e.writeRecipe(sid, "version: 1\ninstall:\n  - make\n", "")
	rev := &store.CodeRecipeRevision{RecipeYAML: "version: 1\n", StartScript: "echo start\n"}
	if err := codePushRecipeToSession(context.Background(), e.backend, sid, "/root/.astonish/project", rev); err != nil {
		t.Fatal(err)
	}
	yaml, script, err := codePullRecipeFromSession(context.Background(), e.backend, sid, "/root/.astonish/project")
	if err != nil || !strings.Contains(yaml, "make") || script != "echo start\n" {
		t.Fatalf("pull = %q %q %v", yaml, script, err)
	}
	for _, c := range e.backend.PushFileCalls() {
		if c.Path == "/root/.astonish/project/start-services.sh" && c.Mode != 0o755 {
			t.Fatalf("start script mode %o", c.Mode)
		}
	}
	if _, _, err := codePullRecipeFromSession(context.Background(), e.backend, sid, "/root/elsewhere"); err == nil || !strings.Contains(err.Error(), "No env.yaml in /root/elsewhere yet") {
		t.Fatalf("missing = %v", err)
	}
}
