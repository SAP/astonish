package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/scheduler"
	"github.com/SAP/astonish/pkg/store"
)

// Bot team-run recovery loop: every API-serving process sweeps the Bots of
// every team (team scope) and of every org member (personal scope) for team
// runs that are running but whose driver's lease expired, and continues each
// as its owner through api.BotTeamRecover (docs/architecture/bots.md).

const (
	botTeamRecoverBatch    = 50
	botTeamRecoverLogTitle = "[bots] recover:"
	botTeamRecoverPath     = "/internal/bots/recover"
)

type botTeamRecoverDeps struct {
	backend      codeCloudTenants
	baseServices *store.Services
	tenantMW     func(http.Handler) http.Handler
	recover      func(*http.Request, store.BotScope, string) api.CodeRecoverOutcome
	// rearm re-arms the Code Cloud followers of a Bot (api.BotCodeRearm);
	// nil disables the Code Cloud follower sweep.
	rearm func(*http.Request, store.BotScope, string) api.CodeRecoverOutcome
}

// runBotTeamRecover sweeps after a startup delay and then every interval.
func runBotTeamRecover(ctx context.Context, deps botTeamRecoverDeps, interval time.Duration, logger *log.Logger) {
	if interval <= 0 || deps.backend == nil || deps.recover == nil || deps.tenantMW == nil {
		return
	}
	agentteam.RunSweep(ctx, interval, func(ctx context.Context) { tickBotTeamRecover(ctx, deps, logger) })
}

// runBotCodeRearm sweeps every interval for Bots with an open Code Cloud
// request that no process follows (its follower's lease ran out, e.g. the
// replica that watched a Factory run died) and re-arms their followers as
// the owner, so gate and failure reports resume without the Bot being woken.
func runBotCodeRearm(ctx context.Context, deps botTeamRecoverDeps, interval time.Duration, logger *log.Logger) {
	if interval <= 0 || deps.backend == nil || deps.rearm == nil || deps.tenantMW == nil {
		return
	}
	agentteam.RunSweep(ctx, interval, func(ctx context.Context) { tickBotCodeRearm(ctx, deps, logger) })
}

// tickBotCodeRearm re-arms every Bot with an unfollowed Code Cloud request once.
func tickBotCodeRearm(ctx context.Context, deps botTeamRecoverDeps, logger *log.Logger) {
	forEachBotScope(ctx, deps, logger, func(orgStore store.OrgDataStore, at *store.AgentTeamStores, org, team, user string) {
		bots, err := at.Bots.List(ctx, "")
		if err != nil {
			return
		}
		now := time.Now()
		for _, b := range bots {
			if ctx.Err() != nil {
				return
			}
			if b == nil || b.SessionID == "" || b.Status == store.BotStatusDeleted {
				continue
			}
			rec, err := at.Runs.Get(ctx, b.SessionID)
			if err != nil || rec == nil {
				continue
			}
			owner, ok := api.BotCodeRearmCandidate(rec, org, team, now)
			if !ok || (user != "" && owner.UserID != user) {
				continue
			}
			botTeamAsOwner(ctx, deps, orgStore, at.Scope, owner, b.SessionID, deps.rearm, logger)
		}
	})
}

// forEachBotScope calls fn for the team-scope Bot stores of every team and
// the personal-scope stores of every member of every active org.
func forEachBotScope(ctx context.Context, deps botTeamRecoverDeps, logger *log.Logger, fn func(orgStore store.OrgDataStore, at *store.AgentTeamStores, org, team, user string)) {
	orgs, err := deps.backend.Organizations().List(ctx)
	if err != nil {
		logger.Printf("%s list orgs: %v", botTeamRecoverLogTitle, err)
		return
	}
	for _, org := range orgs {
		if ctx.Err() != nil {
			return
		}
		if org == nil || org.Status != "active" {
			continue
		}
		orgStore, err := deps.backend.ForOrg(org.Slug)
		if err != nil || orgStore == nil {
			continue
		}
		if teams, err := orgStore.Teams().ListTeams(ctx); err == nil {
			for _, t := range teams {
				if t == nil {
					continue
				}
				if at := store.AgentTeamStoresFor(orgStore.ForTeam(t.Slug), store.BotScopeTeam); at != nil {
					fn(orgStore, at, org.Slug, t.Slug, "")
				}
			}
		}
		members, err := deps.backend.Organizations().ListMembers(ctx, org.ID)
		if err != nil {
			continue
		}
		for _, m := range members {
			if m == nil || m.ID == "" {
				continue
			}
			if at := store.AgentTeamStoresFor(orgStore.ForUser(m.ID), store.BotScopePersonal); at != nil {
				fn(orgStore, at, org.Slug, "", m.ID)
			}
		}
	}
}

// tickBotTeamRecover recovers every eligible Bot run once.
func tickBotTeamRecover(ctx context.Context, deps botTeamRecoverDeps, logger *log.Logger) {
	forEachBotScope(ctx, deps, logger, func(orgStore store.OrgDataStore, at *store.AgentTeamStores, org, team, user string) {
		botTeamRecoverScope(ctx, deps, orgStore, at, org, team, user, logger)
	})
}

// botTeamRecoverScope recovers the eligible runs of one scope. For team
// Bots the owner must still be a member of the team.
func botTeamRecoverScope(ctx context.Context, deps botTeamRecoverDeps, orgStore store.OrgDataStore, at *store.AgentTeamStores, org, team, user string, logger *log.Logger) {
	now := time.Now()
	recs, err := at.Runs.ListRecoverable(ctx, now, botTeamRecoverBatch)
	if err != nil {
		logger.Printf("%s list %s: %v", botTeamRecoverLogTitle, org, err)
		return
	}
	for _, rec := range recs {
		if ctx.Err() != nil {
			return
		}
		owner, ok := api.BotTeamRecoverCandidate(rec, org, team, now)
		if !ok {
			continue
		}
		if user != "" && owner.UserID != user {
			// A personal store only ever holds its user's runs.
			continue
		}
		out := botTeamAsOwner(ctx, deps, orgStore, at.Scope, owner, rec.ID, deps.recover, logger)
		if out != api.CodeRecoverSkipped && out != api.CodeRecoverLeased && out != api.CodeRecoverBusy {
			logger.Printf("%s %s in %s: %s", botTeamRecoverLogTitle, rec.ID, org, out)
		}
	}
}

// botTeamAsOwner runs handle for the Bot run mainID as its owner, through
// the tenant middleware (recovery and the Code Cloud follower re-arm).
func botTeamAsOwner(ctx context.Context, deps botTeamRecoverDeps, orgStore store.OrgDataStore, scope store.BotScope, owner api.BotRecoveryOwner, mainID string, handle func(*http.Request, store.BotScope, string) api.CodeRecoverOutcome, logger *log.Logger) (out api.CodeRecoverOutcome) {
	defer func() {
		if p := recover(); p != nil {
			logger.Printf("%s %s: panic: %v", botTeamRecoverLogTitle, mainID, p)
			out = api.CodeRecoverFailed
		}
	}()
	if scope == store.BotScopeTeam && owner.TeamSlug != "" {
		if teams := orgStore.Teams(); teams != nil {
			member, err := teams.IsTeamMember(ctx, owner.UserID, owner.TeamSlug)
			if err != nil {
				return api.CodeRecoverFailed
			}
			if !member {
				logger.Printf("%s %s: owner is no longer a team member", botTeamRecoverLogTitle, mainID)
				return api.CodeRecoverRevoked
			}
		}
	}
	base := ctx
	if deps.baseServices != nil {
		base = store.WithServices(ctx, deps.baseServices)
	}
	if owner.TeamSlug == "" {
		// Personal Bots need a team context for the tenant middleware;
		// use the owner's first team.
		if teams := orgStore.Teams(); teams != nil {
			if all, err := teams.ListTeams(ctx); err == nil {
				for _, t := range all {
					if t == nil {
						continue
					}
					if ok, _ := teams.IsTeamMember(ctx, owner.UserID, t.Slug); ok {
						owner.TeamSlug = t.Slug
						break
					}
				}
			}
		}
	}
	rctx, err := api.CodeProcessRecoveryContext(base, owner)
	if err != nil {
		return api.CodeRecoverSkipped
	}
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, botTeamRecoverPath, nil)
	if err != nil {
		return api.CodeRecoverFailed
	}
	out = api.CodeRecoverFailed
	deps.tenantMW(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		out = handle(r, scope, mainID)
	})).ServeHTTP(discardResponse{}, req)
	return out
}

// botRoutineRunner is the scheduler callback of bot_routine jobs: it builds
// the job owner's request-scoped services through the tenant middleware
// (exactly as for a request) and hands the job to api.BotRoutineRun, which
// revalidates the binding against the Bot store of the job's scope.
func botRoutineRunner(base *store.Services, tenantMW func(http.Handler) http.Handler) func(context.Context, *scheduler.Job) (string, error) {
	return func(ctx context.Context, job *scheduler.Job) (string, error) {
		org, team := store.OrgSlugFromContext(ctx), store.TeamSlugFromContext(ctx)
		if job.OwnerID == "" || org == "" {
			return "", errors.New("bot routine: no owner or organization")
		}
		bctx := ctx
		if base != nil {
			bctx = store.WithServices(ctx, base)
		}
		rctx, err := api.CodeProcessRecoveryContext(bctx, api.CodeRecoveryOwner{UserID: job.OwnerID, OrgSlug: org, TeamSlug: team})
		if err != nil {
			return "", fmt.Errorf("bot routine: %w", err)
		}
		req, err := http.NewRequestWithContext(rctx, http.MethodPost, "/internal/bots/routine", nil)
		if err != nil {
			return "", err
		}
		var out string
		runErr := errors.New("bot routine: not run")
		tenantMW(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			out, runErr = api.BotRoutineRun(r.Context(), job)
		})).ServeHTTP(discardResponse{}, req)
		return out, runErr
	}
}
