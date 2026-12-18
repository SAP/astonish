package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud refresh: keep every project's environment in step with its
// default branch without webhooks. A check reads the branch tip with
// `git ls-remote` (creator's token, on the host) and records it. When the tip
// moved, the commit's recipe and lockfiles are hashed; if either differs
// from the current env, a rebuild builds the next Env version. App-only
// commits just update the recorded tip (sessions fast-forward on boot).

const codeSessionRefreshTimeout = 2 * time.Minute

// codeRefreshEvaluated remembers, per project, the branch tip whose commit
// was fully evaluated, so app-only commits are fetched once, not every tick.
var codeRefreshEvaluated sync.Map // project ID -> sha

// CodeCloudTeam is one team the daemon refresh loop checks. The context
// passed with it must carry the team's Services and TenantContext.
type CodeCloudTeam struct {
	OrgSlug, TeamSlug string
	Projects          store.CodeProjectStore
	// TokenFor returns a user's Code Cloud GitHub token.
	TokenFor func(ctx context.Context, userID string) (string, error)
}

// codeRefreshPoolFn resolves the sandbox pool for background checks.
var codeRefreshPoolFn = codeSandboxPoolCtx

// CodeCloudRefreshTeam checks every idle project with an environment and
// rebuilds it when its recipe or lockfiles changed upstream.
func CodeCloudRefreshTeam(ctx context.Context, t CodeCloudTeam) error {
	if t.Projects == nil || t.TokenFor == nil {
		return nil
	}
	projects, err := t.Projects.ListProjects(ctx)
	if err != nil {
		return fmt.Errorf("list projects: %w", err)
	}
	var pool sandbox.ToolNodePool
	for _, p := range projects {
		if codeJobRunning(p.ID) || p.CreatedBy == "" {
			continue
		}
		if !codeRebuildable(p) {
			continue
		}
		token, err := t.TokenFor(ctx, p.CreatedBy)
		if err != nil || token == "" {
			continue
		}
		if pool == nil {
			if pool, err = codeRefreshPoolFn(ctx); err != nil {
				return err
			}
		}
		pctx, cancel := context.WithTimeout(ctx, codeShortStepTimeout)
		err = codeRefreshProject(pctx, t.Projects, pool, p, token)
		cancel()
		if err != nil && !errors.Is(err, errCodeJobRunning) {
			slog.Info("code refresh: project", "project", p.ID, "error", codeScrub(err.Error(), token))
		}
	}
	return nil
}

// codeRefreshProject records the default branch tip of p and starts a
// rebuild when the commit's recipe or lockfiles differ from the current env.
// A rebuild that failed for a commit is not retried for that same commit.
func codeRefreshProject(ctx context.Context, ps store.CodeProjectStore, pool sandbox.ToolNodePool, p *store.CodeProject, token string) error {
	if p.CloneURL == "" || !codeRebuildable(p) || codeJobRunning(p.ID) {
		return nil
	}
	branch := p.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	head, err := codeHostRemoteHeadFn(ctx, p.CloneURL, branch, token)
	if err != nil {
		return fmt.Errorf("read %s: %w", branch, err)
	}
	cur, err := ps.GetProject(ctx, p.ID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	cur.RemoteSHA, cur.CheckedAt = head, &now
	if err := ps.UpdateProject(ctx, cur); err != nil {
		return err
	}
	env, err := ps.GetEnvVersion(ctx, cur.ID, cur.CurrentEnv)
	if err != nil || env == nil {
		return nil
	}
	if last, ok := codeRefreshEvaluated.Load(cur.ID); head == env.CommitSHA || (ok && last.(string) == head) {
		return nil
	}
	if cur.Status == store.CodeProjectFailed && cur.Publish.SourceSHA == head {
		return nil
	}
	bundle, _, err := codeHostFetchBundleFn(ctx, cur.CloneURL, branch, token)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", branch, err)
	}
	defer os.Remove(bundle)
	files, read, cleanup, err := codeBundleFilesFn(ctx, bundle)
	if err != nil {
		return fmt.Errorf("read the commit: %w", err)
	}
	defer cleanup()
	// The environment follows the recipe on the default branch: without one
	// (e.g. it still lives on a setup branch) there is nothing to rebuild.
	onDefault := files[envbuilder.RecipePath]
	if onDefault != cur.Setup.RecipeOnDefault {
		cur.Setup.RecipeOnDefault = onDefault
		if err := ps.UpdateProject(ctx, cur); err != nil {
			return err
		}
	}
	if !onDefault {
		codeRefreshEvaluated.Store(cur.ID, head)
		return nil
	}
	reason := ""
	r, _, rerr := codeRecipeFromFiles(files, read)
	switch {
	case rerr != nil:
		// An invalid recipe is surfaced by a manual rebuild, not by a loop
		// that would fail the same commit over and over.
		codeRefreshEvaluated.Store(cur.ID, head)
		return nil
	case r.Hash() != env.EnvYAMLHash:
		reason = "env.yaml changed"
	case codeLockHashFromFiles(files, read) != env.LockHash:
		reason = "lockfile changed"
	default:
		codeRefreshEvaluated.Store(cur.ID, head)
		return nil
	}
	slog.Info("code refresh: rebuilding", "project", cur.ID, "commit", head, "reason", reason)
	if err := codeStartRebuild(ctx, ps, pool, cur, token, cur.CreatedBy, reason, head); err != nil {
		return err
	}
	codeRefreshEvaluated.Store(cur.ID, head)
	return nil
}

// codeSessionStartRefresh checks p in the background when a project
// session starts, so a changed environment is rebuilt without waiting for
// the next refresh tick.
func codeSessionStartRefresh(ctx context.Context, ps store.CodeProjectStore, pool sandbox.ToolNodePool, p *store.CodeProject, token string) {
	if token == "" || !codeRebuildable(p) {
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, codeSessionRefreshTimeout)
		defer cancel()
		if err := codeRefreshProject(ctx, ps, pool, p, token); err != nil && !errors.Is(err, errCodeJobRunning) {
			slog.Info("code refresh: session start", "project", p.ID, "error", codeScrub(err.Error(), token))
		}
	}()
}
