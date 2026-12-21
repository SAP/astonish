package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud refresh: record every project's default branch tip without
// webhooks. A check reads the tip with `git ls-remote` (creator's token, on
// the host) and stores it as RemoteSHA. It never rebuilds: environments are
// snapshots of sessions, new sessions align their checkout to the tip, and
// the project view reports "behind" when the tip differs from the current
// environment's commit.

const codeSessionRefreshTimeout = 2 * time.Minute

// CodeCloudTeam is one team the daemon refresh loop checks. The context
// passed with it must carry the team's Services and TenantContext.
type CodeCloudTeam struct {
	OrgSlug, TeamSlug string
	Projects          store.CodeProjectStore
	// TokenFor returns a user's Code Cloud token for a GitHub host
	// (normalized web URL; empty = the server's default host).
	TokenFor func(ctx context.Context, userID, host string) (string, error)
}

// codeRefreshPoolFn resolves the sandbox pool for background checks.
var codeRefreshPoolFn = codeSandboxPoolCtx

// CodeCloudRefreshTeam records the default branch tip of every idle
// project with an environment.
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
		token, err := t.TokenFor(ctx, p.CreatedBy, codeProjectGitHost(p))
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

// codeRefreshProject records the default branch tip of p. It never starts
// a job.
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
	// Write only remote_sha/checked_at: a full UpdateProject here would
	// overwrite setup or publish changes made while the head was read.
	return ps.SetProjectRemote(ctx, p.ID, head, time.Now().UTC())
}

// codeSessionStartRefresh records p's branch tip in the background when a
// project session starts.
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
