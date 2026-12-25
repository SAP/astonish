package daemon

import (
	"context"
	"log"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

// Code Cloud idle pause loop: on every sweep the daemon walks every team's
// sandbox session store and pauses the Code Cloud sessions idle longer than
// the limit (see api.CodeCloudIdleSweep and docs/architecture/code-cloud.md).

const (
	codeCloudIdleEnvVar   = "ASTONISH_CODE_IDLE_PAUSE"
	codeCloudIdleMinSweep = 5 * time.Second
	codeCloudIdleMaxSweep = 5 * time.Minute
	codeCloudIdleLogTitle = "[code-cloud] idle:"
)

// codeCloudIdleLimit resolves the idle limit: ASTONISH_CODE_IDLE_PAUSE (a Go
// duration; "0" disables) or sandbox.prune.idle_timeout_minutes (default
// 60 minutes).
func codeCloudIdleLimit(appCfg *config.AppConfig) time.Duration {
	if raw := strings.TrimSpace(os.Getenv(codeCloudIdleEnvVar)); raw != "" {
		if raw == "0" {
			return 0
		}
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	if appCfg == nil {
		return sandbox.EffectiveIdleTimeout(&config.SandboxConfig{})
	}
	return sandbox.EffectiveIdleTimeout(&appCfg.Sandbox)
}

// codeCloudIdleSweepInterval is limit/4 clamped to [5s, 5m].
func codeCloudIdleSweepInterval(limit time.Duration) time.Duration {
	d := limit / 4
	if d < codeCloudIdleMinSweep {
		return codeCloudIdleMinSweep
	}
	if d > codeCloudIdleMaxSweep {
		return codeCloudIdleMaxSweep
	}
	return d
}

type codeCloudIdleDeps struct {
	teams   func(context.Context) ([]entstore.TeamSandboxStoreTarget, error)
	backend codeCloudTenants
	sweep   func(context.Context, api.CodeCloudIdleTarget) (int, error)
}

// runCodeCloudIdle sweeps after a startup delay and then every interval
// until ctx ends. Sweeps never overlap.
func runCodeCloudIdle(ctx context.Context, deps codeCloudIdleDeps, limit time.Duration, logger *log.Logger) {
	if limit <= 0 || deps.teams == nil || deps.backend == nil || deps.sweep == nil {
		return
	}
	interval := codeCloudIdleSweepInterval(limit)
	var busy atomic.Bool
	tick := func() {
		if !busy.CompareAndSwap(false, true) {
			return
		}
		defer busy.Store(false)
		tickCodeCloudIdle(ctx, deps, limit, logger)
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(min(codeCloudRefreshStartup, interval)):
	}
	tick()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}

// tickCodeCloudIdle runs the sweep once per team, with the team's stores
// and tenant identity on the context.
func tickCodeCloudIdle(ctx context.Context, deps codeCloudIdleDeps, limit time.Duration, logger *log.Logger) {
	targets, err := deps.teams(ctx)
	if err != nil {
		logger.Printf("%s list team sandbox stores: %v", codeCloudIdleLogTitle, err)
		return
	}
	for _, target := range targets {
		if ctx.Err() != nil {
			return
		}
		if target.OrgSlug == "" || target.TeamSlug == "" || target.Store == nil {
			continue
		}
		orgStore, err := deps.backend.ForOrg(target.OrgSlug)
		if err != nil || orgStore == nil {
			logger.Printf("%s resolve org %q: %v", codeCloudIdleLogTitle, target.OrgSlug, err)
			continue
		}
		ts := orgStore.ForTeam(target.TeamSlug)
		if ts == nil {
			continue
		}
		org, team, st := target.OrgSlug, target.TeamSlug, target.Store
		ids := func(ctx context.Context) (map[string]string, error) {
			return codeCloudIdleSessionIDs(ctx, orgStore, team, st)
		}
		svc := &store.Services{
			Mode: store.ModePlatform, TenantRouter: deps.backend,
			CodeProjects: ts.CodeProjects(), Settings: ts.Settings(), Credentials: ts.Credentials(),
			PlatformSettings: deps.backend.PlatformSettings(), OrgSettings: deps.backend.OrgSettings(org),
		}
		tctx := store.WithTenantContext(store.WithServices(ctx, svc), &store.TenantContext{OrgSlug: org, TeamSlug: team})
		n, err := deps.sweep(tctx, api.CodeCloudIdleTarget{
			OrgSlug: org, TeamSlug: team, Sandbox: st, Projects: ts.CodeProjects(),
			CodeSessionIDs: ids, Limit: limit,
		})
		if n > 0 {
			logger.Printf("%s paused %d session(s) in %s/%s", codeCloudIdleLogTitle, n, org, team)
		}
		if err != nil {
			logger.Printf("%s sweep %s/%s: %v", codeCloudIdleLogTitle, org, team, err)
		}
	}
}

// codeCloudIdleSessionIDs lists the Code Cloud chat sessions of the team's
// members and of the users who own running sandbox sessions in the team.
func codeCloudIdleSessionIDs(ctx context.Context, orgStore store.OrgDataStore, team string, st store.SandboxSessionStore) (map[string]string, error) {
	users := map[string]bool{}
	if teams := orgStore.Teams(); teams != nil {
		if all, err := teams.ListTeams(ctx); err == nil {
			for _, t := range all {
				if t == nil || t.Slug != team {
					continue
				}
				if members, err := teams.ListMembers(ctx, t.ID); err == nil {
					for _, m := range members {
						if m != nil && m.UserID != "" {
							users[m.UserID] = true
						}
					}
				}
			}
		}
	}
	if rows, err := st.List(ctx, store.SandboxSessionFilter{State: store.SandboxSessionStateRunning}); err == nil {
		for _, r := range rows {
			if r != nil && r.CreatedBy != "" {
				users[r.CreatedBy] = true
			}
		}
	}
	out := map[string]string{}
	for uid := range users {
		personal := orgStore.ForUser(uid)
		if personal == nil || personal.Sessions() == nil {
			continue
		}
		metas, err := personal.Sessions().ListSessionMetas(ctx, api.CodeCloudAppName, uid)
		if err != nil {
			continue
		}
		for _, m := range metas {
			if m.AppName == "" || m.AppName == api.CodeCloudAppName {
				out[m.ID] = uid
			}
		}
		// Bot sessions pause like Code Cloud sessions (role sessions have
		// no container of their own and are skipped).
		if bots, err := personal.Sessions().ListSessionMetas(ctx, api.BotAppName, uid); err == nil {
			for _, m := range bots {
				if m.AppName == api.BotAppName && m.ParentID == "" {
					out[m.ID] = uid
				}
			}
		}
	}
	return out, nil
}
