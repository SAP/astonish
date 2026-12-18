// code_recipe.go — project environment recipes stored in Astonish.
//
// A project's recipe (env.yaml + start-services.sh) is versioned in
// code_recipe_revisions, never in the repository. Setup sessions edit it as
// files in the session's recipe dir (envbuilder.RecipeDirFor, outside the
// checkout); Save as environment stores the next revision and builds the
// default branch with it. Projects created before this keep their recipe in
// the repo: it is imported once as revision 1 and never written back.
package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// codeRecipeScriptLimit bounds a start script (256 KiB).
const codeRecipeScriptLimit = 256 << 10

// codeRecipeYAMLLimit bounds env.yaml (256 KiB).
const codeRecipeYAMLLimit = 256 << 10

// errCodeRecipeInvalid wraps a recipe validation error (HTTP 400).
var errCodeRecipeInvalid = errors.New("invalid recipe")

// codeRecipeDir is the session recipe dir for the pool's backend.
func codeRecipeDir(pool sandbox.ToolNodePool) string {
	return envbuilder.RecipeDirFor(codeWorkspace(pool))
}

// codeRecipeFingerprint identifies a recipe's content (canonical recipe hash
// plus the start script).
func codeRecipeFingerprint(r *envbuilder.Recipe, script string) string {
	sum := sha256.Sum256([]byte(r.Hash() + "\x00" + script))
	return hex.EncodeToString(sum[:])
}

// codeParseRevision parses a stored revision's recipe.
func codeParseRevision(rev *store.CodeRecipeRevision) (*envbuilder.Recipe, error) {
	r, err := envbuilder.ParseRecipe([]byte(rev.RecipeYAML))
	if err != nil {
		return nil, fmt.Errorf("recipe revision %d: %w", rev.Revision, err)
	}
	return r, nil
}

// codeNextRecipeRevision returns max+1 of the project's revisions.
func codeNextRecipeRevision(ctx context.Context, ps store.CodeProjectStore, projectID string) (int, error) {
	revs, err := ps.ListRecipeRevisions(ctx, projectID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range revs {
		if r.Revision > n {
			n = r.Revision
		}
	}
	return n + 1, nil
}

// codeSaveRecipeRevision validates yaml/script and stores them as the next
// revision, making it current. An unchanged recipe returns the current
// revision with changed=false. Validation errors wrap errCodeRecipeInvalid.
func codeSaveRecipeRevision(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject, yaml, script string, src store.CodeRecipeSource, sessionID, author, note string) (*store.CodeRecipeRevision, bool, error) {
	if len(yaml) > codeRecipeYAMLLimit {
		return nil, false, fmt.Errorf("%w: env.yaml is larger than 256 KiB", errCodeRecipeInvalid)
	}
	if len(script) > codeRecipeScriptLimit {
		return nil, false, fmt.Errorf("%w: start-services.sh is larger than 256 KiB", errCodeRecipeInvalid)
	}
	r, err := envbuilder.ParseRecipe([]byte(yaml))
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", errCodeRecipeInvalid, err)
	}
	if p.RecipeRevision > 0 {
		if cur, err := ps.GetRecipeRevision(ctx, p.ID, p.RecipeRevision); err == nil {
			if cr, err := codeParseRevision(cur); err == nil && codeRecipeFingerprint(cr, cur.StartScript) == codeRecipeFingerprint(r, script) {
				return cur, false, nil
			}
		}
	}
	next, err := codeNextRecipeRevision(ctx, ps, p.ID)
	if err != nil {
		return nil, false, err
	}
	rev := &store.CodeRecipeRevision{
		ProjectID: p.ID, Revision: next, RecipeYAML: yaml, StartScript: script,
		Source: src, SessionID: sessionID, Author: author, Note: strings.TrimSpace(note),
	}
	if len(rev.Note) > 500 {
		rev.Note = rev.Note[:500]
	}
	if err := ps.PutRecipeRevision(ctx, rev); err != nil {
		return nil, false, err
	}
	cur, err := ps.GetProject(ctx, p.ID)
	if err != nil {
		return nil, false, err
	}
	cur.RecipeRevision = rev.Revision
	if err := ps.UpdateProject(ctx, cur); err != nil {
		return nil, false, err
	}
	p.RecipeRevision = rev.Revision
	return rev, true, nil
}

// codeRecipeFromRepoFiles reads the legacy recipe files of a commit.
func codeRecipeFromRepoFiles(files map[string]bool, read func(string) ([]byte, error)) (yaml, script string, found bool, err error) {
	if files[envbuilder.LegacyStartScript] {
		if b, rerr := read(envbuilder.LegacyStartScript); rerr == nil {
			script = string(b)
		}
	}
	if !files[envbuilder.LegacyRecipePath] {
		return "", script, false, nil
	}
	b, err := read(envbuilder.LegacyRecipePath)
	if err != nil {
		return "", script, true, fmt.Errorf("read %s: %w", envbuilder.LegacyRecipePath, err)
	}
	return string(b), script, true, nil
}

// codeCurrentRecipe returns the project's current recipe revision. A
// project without one imports it once: the default branch's legacy
// .astonish/env.yaml (then the legacy setup branch), else a recipe detected
// from the files. The repository is never written to.
func codeCurrentRecipe(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject, token string) (*store.CodeRecipeRevision, error) {
	if p.RecipeRevision > 0 {
		rev, err := ps.GetRecipeRevision(ctx, p.ID, p.RecipeRevision)
		if err == nil {
			return rev, nil
		}
		if !errors.Is(err, store.ErrCodeProjectNotFound) {
			return nil, err
		}
	}
	if p.CloneURL == "" {
		return nil, errors.New("the project has no repository yet")
	}
	branches := []string{p.DefaultBranch}
	if branches[0] == "" {
		branches[0] = "main"
	}
	if b := strings.TrimSpace(p.Setup.EnvBranch); b != "" && b != branches[0] {
		branches = append(branches, b)
	}
	var detected *envbuilder.Recipe
	var detectedScript, detectedFrom string
	for i, branch := range branches {
		bundle, sha, err := codeHostFetchBundleFn(ctx, p.CloneURL, branch, token)
		if err != nil {
			if i == 0 {
				return nil, fmt.Errorf("fetch %s: %w", branch, err)
			}
			continue
		}
		files, read, cleanup, err := codeBundleFilesFn(ctx, bundle)
		_ = os.Remove(bundle)
		if err != nil {
			if i == 0 {
				return nil, fmt.Errorf("read %s: %w", branch, err)
			}
			continue
		}
		yaml, script, found, rerr := codeRecipeFromRepoFiles(files, read)
		if i == 0 {
			detected, detectedScript = envbuilder.Detect(files, read), script
			detectedFrom = branch + "@" + codeShortSHA(sha)
		}
		cleanup()
		if rerr != nil {
			return nil, rerr
		}
		if !found {
			continue
		}
		if _, err := envbuilder.ParseRecipe([]byte(yaml)); err != nil {
			return nil, fmt.Errorf("%s on %s is invalid: %w", envbuilder.LegacyRecipePath, branch, err)
		}
		rev, _, err := codeSaveRecipeRevision(ctx, ps, p, yaml, script, store.CodeRecipeImported, "", p.CreatedBy, "imported from "+branch+"@"+codeShortSHA(sha))
		return rev, err
	}
	raw, err := detected.Marshal()
	if err != nil {
		return nil, err
	}
	rev, _, err := codeSaveRecipeRevision(ctx, ps, p, string(raw), detectedScript, store.CodeRecipeDetected, "", p.CreatedBy, "detected from "+detectedFrom)
	return rev, err
}

func codeShortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// codeRecipeFileExists reports whether a file exists in the session.
func codeRecipeFileExists(ctx context.Context, backend sandbox.Backend, sessionID, p string) bool {
	res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"test", "-f", p}})
	return err == nil && res != nil && res.ExitCode == 0
}

// codePushRecipeToSession writes rev into the session's recipe dir. Files
// already present (the agent's edits) are left alone.
func codePushRecipeToSession(ctx context.Context, backend sandbox.Backend, sessionID, dir string, rev *store.CodeRecipeRevision) error {
	if backend == nil || rev == nil {
		return nil
	}
	res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"mkdir", "-p", dir}})
	if err != nil {
		return err
	}
	if res != nil && res.ExitCode != 0 {
		return fmt.Errorf("create %s: %s", dir, strings.TrimSpace(string(res.Stderr)))
	}
	env := path.Join(dir, envbuilder.RecipeFileName)
	if !codeRecipeFileExists(ctx, backend, sessionID, env) {
		if err := backend.PushFile(ctx, sessionID, env, strings.NewReader(rev.RecipeYAML), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", env, err)
		}
	}
	if strings.TrimSpace(rev.StartScript) != "" {
		start := path.Join(dir, envbuilder.StartScriptName)
		if !codeRecipeFileExists(ctx, backend, sessionID, start) {
			if err := backend.PushFile(ctx, sessionID, start, strings.NewReader(rev.StartScript), 0o755); err != nil {
				return fmt.Errorf("write %s: %w", start, err)
			}
		}
	}
	return nil
}

func codePullSessionFile(ctx context.Context, backend sandbox.Backend, sessionID, p string, limit int64) (string, bool, error) {
	if !codeRecipeFileExists(ctx, backend, sessionID, p) {
		return "", false, nil
	}
	rc, err := backend.PullFile(ctx, sessionID, p)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", true, err
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(rc, limit+1)); err != nil {
		return "", true, err
	}
	if int64(buf.Len()) > limit {
		return "", true, fmt.Errorf("%w: %s is larger than 256 KiB", errCodeRecipeInvalid, path.Base(p))
	}
	return buf.String(), true, nil
}

// codePullRecipeFromSession reads env.yaml and start-services.sh from the
// session's recipe dir.
func codePullRecipeFromSession(ctx context.Context, backend sandbox.Backend, sessionID, dir string) (yaml, script string, err error) {
	yaml, ok, err := codePullSessionFile(ctx, backend, sessionID, path.Join(dir, envbuilder.RecipeFileName), codeRecipeYAMLLimit)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "", "", fmt.Errorf("%w: No env.yaml in %s yet", errCodeRecipeInvalid, dir)
	}
	script, _, err = codePullSessionFile(ctx, backend, sessionID, path.Join(dir, envbuilder.StartScriptName), codeRecipeScriptLimit)
	if err != nil {
		return "", "", err
	}
	return yaml, script, nil
}

// CodeRecipeRevisionView is a recipe revision as shown in Studio.
type CodeRecipeRevisionView struct {
	Revision    int                    `json:"revision"`
	RecipeYAML  string                 `json:"recipeYaml"`
	StartScript string                 `json:"startScript"`
	Source      store.CodeRecipeSource `json:"source"`
	SessionID   string                 `json:"sessionId,omitempty"`
	Author      string                 `json:"author,omitempty"`
	Note        string                 `json:"note,omitempty"`
	CreatedAt   string                 `json:"createdAt"`
}

func codeRecipeView(r *store.CodeRecipeRevision) *CodeRecipeRevisionView {
	if r == nil {
		return nil
	}
	return &CodeRecipeRevisionView{
		Revision: r.Revision, RecipeYAML: r.RecipeYAML, StartScript: r.StartScript, Source: r.Source,
		SessionID: r.SessionID, Author: r.Author, Note: r.Note, CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339),
	}
}

// CodeProjectRecipeResponse is GET /api/code/projects/{id}/recipe.
type CodeProjectRecipeResponse struct {
	Current   *CodeRecipeRevisionView  `json:"current"`
	Revisions []CodeRecipeRevisionView `json:"revisions"`
}

func codeRecipeResponse(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject) (CodeProjectRecipeResponse, error) {
	out := CodeProjectRecipeResponse{Revisions: []CodeRecipeRevisionView{}}
	revs, err := ps.ListRecipeRevisions(ctx, p.ID)
	if err != nil {
		return out, err
	}
	for _, r := range revs {
		out.Revisions = append(out.Revisions, *codeRecipeView(r))
		if r.Revision == p.RecipeRevision {
			out.Current = codeRecipeView(r)
		}
	}
	return out, nil
}

// CodeProjectRecipeHandler handles GET /api/code/projects/{id}/recipe.
func CodeProjectRecipeHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	if p.RecipeRevision <= 0 && p.CloneURL != "" {
		token, _ := codeGitHubTokenFn(r)
		ctx, cancel := context.WithTimeout(r.Context(), codeShortStepTimeout)
		if _, err := codeCurrentRecipe(ctx, ps, p, token); err != nil {
			cancel()
			respondError(w, http.StatusBadGateway, codeScrub(err.Error(), token))
			return
		}
		cancel()
	}
	out, err := codeRecipeResponse(r.Context(), ps, p)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, out)
}

// CodeProjectRecipeSaveResponse is the PUT/restore response.
type CodeProjectRecipeSaveResponse struct {
	Revision CodeRecipeRevisionView `json:"revision"`
	Changed  bool                   `json:"changed"`
}

func codeRespondRecipeSave(w http.ResponseWriter, rev *store.CodeRecipeRevision, changed bool, err error) {
	switch {
	case errors.Is(err, errCodeRecipeInvalid):
		respondError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), errCodeRecipeInvalid.Error()+": "))
	case err != nil:
		respondError(w, http.StatusInternalServerError, err.Error())
	default:
		respondJSON(w, http.StatusOK, CodeProjectRecipeSaveResponse{Revision: *codeRecipeView(rev), Changed: changed})
	}
}

// CodeProjectRecipeSaveHandler handles PUT /api/code/projects/{id}/recipe
// {recipeYaml, startScript, note}: any team member may edit the recipe.
func CodeProjectRecipeSaveHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	var req struct {
		RecipeYAML  string `json:"recipeYaml"`
		StartScript string `json:"startScript"`
		Note        string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	rev, changed, err := codeSaveRecipeRevision(r.Context(), ps, p, req.RecipeYAML, req.StartScript, store.CodeRecipeFromSettings, "", effectiveUserID(r), req.Note)
	codeRespondRecipeSave(w, rev, changed, err)
}

// CodeProjectRecipeRestoreHandler handles POST
// /api/code/projects/{id}/recipe/revisions/{rev}/restore.
func CodeProjectRecipeRestoreHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	n, err := strconv.Atoi(mux.Vars(r)["rev"])
	if err != nil || n <= 0 {
		respondError(w, http.StatusBadRequest, "invalid revision")
		return
	}
	old, err := ps.GetRecipeRevision(r.Context(), p.ID, n)
	if errors.Is(err, store.ErrCodeProjectNotFound) {
		respondError(w, http.StatusNotFound, "Revision not found")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rev, changed, err := codeSaveRecipeRevision(r.Context(), ps, p, old.RecipeYAML, old.StartScript, store.CodeRecipeRestored, "", effectiveUserID(r), fmt.Sprintf("restored from r%d", n))
	codeRespondRecipeSave(w, rev, changed, err)
}

func registerCodeRecipeRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/projects/{id}/recipe", CodeProjectRecipeHandler).Methods("GET")
	router.HandleFunc("/api/code/projects/{id}/recipe", CodeProjectRecipeSaveHandler).Methods("PUT")
	router.HandleFunc("/api/code/projects/{id}/recipe/revisions/{rev}/restore", CodeProjectRecipeRestoreHandler).Methods("POST")
}
