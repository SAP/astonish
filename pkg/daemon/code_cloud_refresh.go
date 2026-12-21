package daemon

import (
	"context"
	"log"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud refresh loop: every ASTONISH_CODE_REFRESH_INTERVAL the daemon
// walks every active org and team (like MultiTenantScheduler) and checks
// their Code Cloud projects against GitHub. See docs/architecture/code-cloud.md.

const (
	codeCloudRefreshDefault  = 5 * time.Minute
	codeCloudRefreshMinimum  = 5 * time.Second
	codeCloudRefreshStartup  = 20 * time.Second
	codeCloudRefreshEnvVar   = "ASTONISH_CODE_REFRESH_INTERVAL"
	codeCloudRefreshLogTitle = "[code-cloud]"
)

// codeCloudRefreshInterval reads ASTONISH_CODE_REFRESH_INTERVAL: a Go
// duration (default 5m); "0" disables the loop; values below 5s are raised.
func codeCloudRefreshInterval() time.Duration {
	raw := strings.TrimSpace(os.Getenv(codeCloudRefreshEnvVar))
	if raw == "" {
		return codeCloudRefreshDefault
	}
	if raw == "0" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return codeCloudRefreshDefault
	}
	if d == 0 {
		return 0
	}
	if d < codeCloudRefreshMinimum {
		return codeCloudRefreshMinimum
	}
	return d
}

type codeCloudRefreshFunc func(context.Context, api.CodeCloudTeam) error

// codeCloudTenants is the slice of store.PlatformBackend the loop needs.
type codeCloudTenants interface {
	store.TenantRouter
	Organizations() store.OrganizationStore
	PlatformSettings() store.PlatformSettingsStore
	OrgSettings(orgSlug string) store.OrgSettingsStore
}

// runCodeCloudRefresh runs tickCodeCloud after a startup delay and then on
// every interval until ctx ends. Ticks never overlap.
func runCodeCloudRefresh(ctx context.Context, backend codeCloudTenants, interval time.Duration, refresh codeCloudRefreshFunc, logger *log.Logger) {
	if interval <= 0 || backend == nil || refresh == nil {
		return
	}
	var busy atomic.Bool
	tick := func() {
		if !busy.CompareAndSwap(false, true) {
			return
		}
		defer busy.Store(false)
		tickCodeCloud(ctx, backend, refresh, logger)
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

// tickCodeCloud calls refresh once per team of every active org, with the
// team's stores and tenant identity on the context.
func tickCodeCloud(ctx context.Context, backend codeCloudTenants, refresh codeCloudRefreshFunc, logger *log.Logger) {
	orgs, err := backend.Organizations().List(ctx)
	if err != nil {
		logger.Printf("%s list organizations: %v", codeCloudRefreshLogTitle, err)
		return
	}
	for _, org := range orgs {
		if org.Status != "active" {
			continue
		}
		orgStore, err := backend.ForOrg(org.Slug)
		if err != nil {
			logger.Printf("%s resolve org %q: %v", codeCloudRefreshLogTitle, org.Slug, err)
			continue
		}
		teams, err := orgStore.Teams().ListTeams(ctx)
		if err != nil {
			logger.Printf("%s list teams of %q: %v", codeCloudRefreshLogTitle, org.Slug, err)
			continue
		}
		for _, team := range teams {
			if ctx.Err() != nil {
				return
			}
			ts := orgStore.ForTeam(team.Slug)
			if ts == nil || ts.CodeProjects() == nil {
				continue
			}
			svc := &store.Services{
				Mode: store.ModePlatform, TenantRouter: backend,
				CodeProjects: ts.CodeProjects(), Settings: ts.Settings(), Credentials: ts.Credentials(),
				PlatformSettings: backend.PlatformSettings(), OrgSettings: backend.OrgSettings(org.Slug),
			}
			tctx := store.WithTenantContext(store.WithServices(ctx, svc), &store.TenantContext{OrgSlug: org.Slug, TeamSlug: team.Slug})
			orgDS := orgStore
			t := api.CodeCloudTeam{
				OrgSlug: org.Slug, TeamSlug: team.Slug, Projects: ts.CodeProjects(),
				TokenFor: func(ctx context.Context, userID, host string) (string, error) {
					personal := orgDS.ForUser(userID)
					if personal == nil {
						return "", nil
					}
					return api.CodeGitHubTokenFromHost(ctx, personal.Credentials(), host)
				},
			}
			if err := refresh(tctx, t); err != nil {
				logger.Printf("%s refresh %s/%s: %v", codeCloudRefreshLogTitle, org.Slug, team.Slug, err)
			}
		}
	}
}
