// code_recipe.go — a project's optional start script, stored in Astonish.
//
// Environments are snapshots of working sessions; the only configuration
// left is the start script (start-services.sh) that starts services in new
// sessions. It is versioned in code_recipe_revisions (recipe_yaml unused),
// never in the repository, lives in the session's recipe dir
// (envbuilder.RecipeDirFor, outside the checkout) and is pushed into every
// new session. A legacy .astonish/start-services.sh on the default branch is
// imported once and never written back.
package api

import (
	"bytes"
	"context"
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

// errCodeRecipeInvalid wraps a start script validation error (HTTP 400).
var errCodeRecipeInvalid = errors.New("invalid start script")

// codeRecipeDir is the session recipe dir for the pool's backend.
func codeRecipeDir(pool sandbox.ToolNodePool) string {
	return envbuilder.RecipeDirFor(codeWorkspace(pool))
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

// codeSaveStartScript stores script as the project's next start-script
// revision and makes it current. An unchanged script returns the current
// revision with changed=false; with no revision yet, an empty script stores
// nothing. Validation errors wrap errCodeRecipeInvalid.
func codeSaveStartScript(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject, script string, src store.CodeRecipeSource, sessionID, author, note string) (*store.CodeRecipeRevision, bool, error) {
	if len(script) > codeRecipeScriptLimit {
		return nil, false, fmt.Errorf("%w: start-services.sh is larger than 256 KiB", errCodeRecipeInvalid)
	}
	if strings.ContainsRune(script, 0) {
		return nil, false, fmt.Errorf("%w: start-services.sh must be text", errCodeRecipeInvalid)
	}
	if p.RecipeRevision > 0 {
		if cur, err := ps.GetRecipeRevision(ctx, p.ID, p.RecipeRevision); err == nil && cur.StartScript == script {
			return cur, false, nil
		}
	} else if strings.TrimSpace(script) == "" {
		return nil, false, nil
	}
	next, err := codeNextRecipeRevision(ctx, ps, p.ID)
	if err != nil {
		return nil, false, err
	}
	rev := &store.CodeRecipeRevision{
		ProjectID: p.ID, Revision: next, StartScript: script,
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

// codeStoredStartScript returns the project's current start-script
// revision, or nil when it has none. It never touches the network.
func codeStoredStartScript(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject) (*store.CodeRecipeRevision, error) {
	if p.RecipeRevision <= 0 {
		return nil, nil
	}
	rev, err := ps.GetRecipeRevision(ctx, p.ID, p.RecipeRevision)
	if errors.Is(err, store.ErrCodeProjectNotFound) {
		return nil, nil
	}
	return rev, err
}

// codeCurrentStartScript returns the project's current start-script
// revision. A project without one imports, once, a legacy
// .astonish/start-services.sh from its default branch (the repository is
// never written to); nil means the project has no start script.
func codeCurrentStartScript(ctx context.Context, ps store.CodeProjectStore, p *store.CodeProject, token string) (*store.CodeRecipeRevision, error) {
	if p.RecipeRevision > 0 || p.CloneURL == "" {
		return codeStoredStartScript(ctx, ps, p)
	}
	branch := p.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	bundle, sha, err := codeHostFetchBundleFn(ctx, p.CloneURL, branch, token)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", branch, err)
	}
	files, read, cleanup, err := codeBundleFilesFn(ctx, bundle)
	_ = os.Remove(bundle)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", branch, err)
	}
	defer cleanup()
	if !files[envbuilder.LegacyStartScript] {
		return nil, nil
	}
	b, err := read(envbuilder.LegacyStartScript)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", envbuilder.LegacyStartScript, err)
	}
	rev, _, err := codeSaveStartScript(ctx, ps, p, string(b), store.CodeRecipeImported, "", p.CreatedBy, "imported from "+branch+"@"+codeShortSHA(sha))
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

// codePushStartScriptToSession makes the session's start script match rev
// (Astonish is the source of truth): it is written (overwriting), or removed
// when rev's script is empty. rev == nil leaves the session alone.
func codePushStartScriptToSession(ctx context.Context, backend sandbox.Backend, sessionID, dir string, rev *store.CodeRecipeRevision) error {
	if backend == nil || rev == nil {
		return nil
	}
	start := path.Join(dir, envbuilder.StartScriptName)
	if strings.TrimSpace(rev.StartScript) == "" {
		_, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"rm", "-f", start}})
		return err
	}
	res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"mkdir", "-p", dir}})
	if err != nil {
		return err
	}
	if res != nil && res.ExitCode != 0 {
		return fmt.Errorf("create %s: %s", dir, strings.TrimSpace(string(res.Stderr)))
	}
	if err := backend.PushFile(ctx, sessionID, start, strings.NewReader(rev.StartScript), 0o755); err != nil {
		return fmt.Errorf("write %s: %w", start, err)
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

// codePullStartScript reads the session's start script; found is false
// when the file does not exist.
func codePullStartScript(ctx context.Context, backend sandbox.Backend, sessionID, dir string) (script string, found bool, err error) {
	return codePullSessionFile(ctx, backend, sessionID, path.Join(dir, envbuilder.StartScriptName), codeRecipeScriptLimit)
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
		if _, err := codeCurrentStartScript(ctx, ps, p, token); err != nil {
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
// {startScript, note}: any team member may edit the start script.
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
		StartScript string `json:"startScript"`
		Note        string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if p.RecipeRevision <= 0 && strings.TrimSpace(req.StartScript) == "" {
		respondError(w, http.StatusBadRequest, "start script is empty")
		return
	}
	rev, changed, err := codeSaveStartScript(r.Context(), ps, p, req.StartScript, store.CodeRecipeFromSettings, "", effectiveUserID(r), req.Note)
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
	rev, changed, err := codeSaveStartScript(r.Context(), ps, p, old.StartScript, store.CodeRecipeRestored, "", effectiveUserID(r), fmt.Sprintf("restored from r%d", n))
	if err == nil && rev == nil {
		rev, err = old, nil
	}
	codeRespondRecipeSave(w, rev, changed, err)
}

func registerCodeRecipeRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/projects/{id}/recipe", CodeProjectRecipeHandler).Methods("GET")
	router.HandleFunc("/api/code/projects/{id}/recipe", CodeProjectRecipeSaveHandler).Methods("PUT")
	router.HandleFunc("/api/code/projects/{id}/recipe/revisions/{rev}/restore", CodeProjectRecipeRestoreHandler).Methods("POST")
}
