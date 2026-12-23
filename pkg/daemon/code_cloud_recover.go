package daemon

import (
	"context"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

// Code Cloud process-run recovery loop: every API-serving process sweeps
// every team for process runs that are running but whose driver's lease
// expired (its pod died), and continues each as its owner through
// api.CodeProcessRecover (see docs/architecture/code-cloud.md, "Recovery").

const (
	codeCloudRecoverDefault  = 15 * time.Second
	codeCloudRecoverEnvVar   = "ASTONISH_CODE_PROCESS_RECOVER_INTERVAL"
	codeCloudRecoverBatch    = 50
	codeCloudRecoverLogTitle = "[code-cloud] recover:"
	codeCloudRecoverPath     = "/internal/code/process/recover"
)

// codeCloudRecoverInterval is 15 s; with test routes
// ASTONISH_CODE_PROCESS_RECOVER_INTERVAL overrides it ("0" disables).
func codeCloudRecoverInterval() time.Duration {
	if os.Getenv("ASTONISH_CODE_TEST_ROUTES") == "1" {
		if raw := strings.TrimSpace(os.Getenv(codeCloudRecoverEnvVar)); raw != "" {
			if raw == "0" {
				return 0
			}
			if d, err := time.ParseDuration(raw); err == nil && d > 0 {
				return d
			}
		}
	}
	return codeCloudRecoverDefault
}

// codeCloudRecoverJitter is a random delay in [0, interval/2).
func codeCloudRecoverJitter(interval time.Duration) time.Duration {
	if interval < 2 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(interval / 2))) // #nosec G404 -- scheduling jitter, not security
}

type codeCloudRecoverDeps struct {
	teams   func(context.Context) ([]entstore.TeamSandboxStoreTarget, error)
	backend codeCloudTenants
	// baseServices are the daemon's platform services; tenantMW turns them
	// into the owner's request-scoped services exactly as for a request.
	baseServices *store.Services
	tenantMW     func(http.Handler) http.Handler
	recover      func(*http.Request, string) api.CodeRecoverOutcome
}

// runCodeCloudRecover sweeps after a startup delay and then every interval
// until ctx ends. Sweeps never overlap.
func runCodeCloudRecover(ctx context.Context, deps codeCloudRecoverDeps, interval time.Duration, logger *log.Logger) {
	if interval <= 0 || deps.teams == nil || deps.backend == nil || deps.recover == nil || deps.tenantMW == nil {
		return
	}
	var busy atomic.Bool
	tick := func() {
		if !busy.CompareAndSwap(false, true) {
			return
		}
		defer busy.Store(false)
		tickCodeCloudRecover(ctx, deps, logger)
	}
	// A random start offset spreads the pods' sweeps (they all start
	// together after a deploy); the lease decides who takes a run anyway.
	select {
	case <-ctx.Done():
		return
	case <-time.After(min(5*time.Second, interval) + codeCloudRecoverJitter(interval)):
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

// tickCodeCloudRecover recovers every eligible run of every team once.
func tickCodeCloudRecover(ctx context.Context, deps codeCloudRecoverDeps, logger *log.Logger) {
	targets, err := deps.teams(ctx)
	if err != nil {
		logger.Printf("%s list team stores: %v", codeCloudRecoverLogTitle, err)
		return
	}
	for _, target := range targets {
		if ctx.Err() != nil {
			return
		}
		if target.OrgSlug == "" || target.TeamSlug == "" {
			continue
		}
		orgStore, err := deps.backend.ForOrg(target.OrgSlug)
		if err != nil || orgStore == nil {
			continue
		}
		ts := orgStore.ForTeam(target.TeamSlug)
		if ts == nil || ts.CodeProjects() == nil {
			continue
		}
		ps := ts.CodeProjects()
		now := time.Now()
		bindings, err := ps.ListRecoverableProcesses(ctx, now, codeCloudRecoverBatch)
		if err != nil {
			logger.Printf("%s list %s/%s: %v", codeCloudRecoverLogTitle, target.OrgSlug, target.TeamSlug, err)
			continue
		}
		for _, b := range bindings {
			if ctx.Err() != nil {
				return
			}
			rec, err := ps.GetProcess(ctx, b.SessionID)
			if err != nil || rec == nil {
				continue
			}
			owner, ok := api.CodeProcessRecoverCandidate(rec, b, target.OrgSlug, target.TeamSlug, now)
			if !ok {
				continue
			}
			out := codeCloudRecoverCandidate(ctx, deps, orgStore, ps, target, owner, b.SessionID, logger)
			if out == api.CodeRecoverBusy {
				// This pod is preparing as many runs as it allows; the rest
				// wait for the next sweep (here or on another pod).
				continue
			}
			if out != api.CodeRecoverSkipped && out != api.CodeRecoverLeased {
				logger.Printf("%s %s in %s/%s: %s", codeCloudRecoverLogTitle, b.SessionID, owner.OrgSlug, owner.TeamSlug, out)
			}
		}
	}
}

// codeCloudRecoverCandidate re-authorizes one candidate and recovers it. A
// panic is contained to this run (it would otherwise crash every pod that
// sweeps the same row).
func codeCloudRecoverCandidate(ctx context.Context, deps codeCloudRecoverDeps, orgStore store.OrgDataStore, ps store.CodeProjectStore,
	target entstore.TeamSandboxStoreTarget, owner api.CodeRecoveryOwner, sessionID string, logger *log.Logger) (out api.CodeRecoverOutcome) {
	defer func() {
		if p := recover(); p != nil {
			logger.Printf("%s %s: panic: %v", codeCloudRecoverLogTitle, sessionID, p)
			out = api.CodeRecoverFailed
		}
	}()
	// Re-authorize on every pickup: the owner must still belong to the
	// team the run lives in. A refusal is written under the run's lease.
	if owner.OrgSlug != target.OrgSlug || owner.TeamSlug != target.TeamSlug {
		return api.CodeProcessRefuseRecovery(ctx, ps, sessionID, "recovery refused: the run belongs to another team")
	}
	if teams := orgStore.Teams(); teams != nil {
		member, err := teams.IsTeamMember(ctx, owner.UserID, owner.TeamSlug)
		if err != nil {
			logger.Printf("%s %s: team membership check failed: %v", codeCloudRecoverLogTitle, sessionID, err)
			return api.CodeRecoverFailed
		}
		if !member {
			logger.Printf("%s %s: owner is no longer a team member", codeCloudRecoverLogTitle, sessionID)
			return api.CodeProcessRefuseRecovery(ctx, ps, sessionID, "recovery refused: the owner is no longer a member of the team")
		}
	}
	return codeCloudRecoverOne(ctx, deps, owner, sessionID)
}

// codeCloudRecoverOne builds the owner-scoped request (through the same
// tenant middleware as a real request) and recovers one run with it.
func codeCloudRecoverOne(ctx context.Context, deps codeCloudRecoverDeps, owner api.CodeRecoveryOwner, sessionID string) api.CodeRecoverOutcome {
	base := ctx
	if deps.baseServices != nil {
		base = store.WithServices(ctx, deps.baseServices)
	}
	rctx, err := api.CodeProcessRecoveryContext(base, owner)
	if err != nil {
		return api.CodeRecoverSkipped
	}
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, codeCloudRecoverPath, nil)
	if err != nil {
		return api.CodeRecoverFailed
	}
	out := api.CodeRecoverFailed
	deps.tenantMW(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		out = deps.recover(r, sessionID)
	})).ServeHTTP(discardResponse{}, req)
	return out
}

// discardResponse is the ResponseWriter of the in-process recovery request.
type discardResponse struct{}

func (discardResponse) Header() http.Header         { return http.Header{} }
func (discardResponse) Write(p []byte) (int, error) { return len(p), nil }
func (discardResponse) WriteHeader(int)             {}
