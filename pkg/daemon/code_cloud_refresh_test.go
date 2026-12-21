package daemon

import (
	"context"
	"io"
	"log"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/store"
)

// Fakes embed the store interfaces so only the methods the loop uses are
// implemented; anything else panics, flagging an unexpected dependency.

type ccFakeOrgs struct {
	store.OrganizationStore
	orgs []*store.Organization
}

func (f ccFakeOrgs) List(context.Context) ([]*store.Organization, error) { return f.orgs, nil }

type ccFakeTeams struct {
	store.TeamManagementStore
	teams []*store.Team
}

func (f ccFakeTeams) ListTeams(context.Context) ([]*store.Team, error) { return f.teams, nil }

type ccFakeTeamStore struct {
	store.TeamDataStore
	projects store.CodeProjectStore
}

func (f ccFakeTeamStore) CodeProjects() store.CodeProjectStore { return f.projects }
func (f ccFakeTeamStore) Settings() store.SettingsStore        { return nil }
func (f ccFakeTeamStore) Credentials() store.CredentialStore   { return nil }

type ccFakeCodeProjects struct{ store.CodeProjectStore }

type ccFakeOrgStore struct {
	store.OrgDataStore
	teams []*store.Team
	ts    map[string]ccFakeTeamStore
}

func (f ccFakeOrgStore) Teams() store.TeamManagementStore        { return ccFakeTeams{teams: f.teams} }
func (f ccFakeOrgStore) ForTeam(slug string) store.TeamDataStore { return f.ts[slug] }
func (f ccFakeOrgStore) ForUser(string) store.PersonalDataStore  { return nil }

type ccFakeBackend struct {
	orgs     []*store.Organization
	orgStore map[string]ccFakeOrgStore
}

func (f ccFakeBackend) ForOrg(slug string) (store.OrgDataStore, error) { return f.orgStore[slug], nil }
func (f ccFakeBackend) ProvisionOrg(context.Context, string, string) error {
	return nil
}
func (f ccFakeBackend) DecommissionOrg(context.Context, string) error { return nil }
func (f ccFakeBackend) Organizations() store.OrganizationStore        { return ccFakeOrgs{orgs: f.orgs} }
func (f ccFakeBackend) PlatformSettings() store.PlatformSettingsStore {
	return nil
}
func (f ccFakeBackend) OrgSettings(string) store.OrgSettingsStore { return nil }

func newCCFakeBackend() ccFakeBackend {
	mk := func(slugs ...string) ccFakeOrgStore {
		o := ccFakeOrgStore{ts: map[string]ccFakeTeamStore{}}
		for _, s := range slugs {
			o.teams = append(o.teams, &store.Team{Slug: s})
			o.ts[s] = ccFakeTeamStore{projects: ccFakeCodeProjects{}}
		}
		return o
	}
	return ccFakeBackend{
		orgs: []*store.Organization{{Slug: "acme", Status: "active"}, {Slug: "old", Status: "suspended"}},
		orgStore: map[string]ccFakeOrgStore{
			"acme": mk("general", "web"),
			"old":  mk("legacy"),
		},
	}
}

func TestCodeCloudRefreshWalksActiveOrgsAndTeams(t *testing.T) {
	backend := newCCFakeBackend()
	var mu sync.Mutex
	var seen []string
	refresh := func(ctx context.Context, team api.CodeCloudTeam) error {
		tc := store.TenantContextFrom(ctx)
		svc := store.FromContext(ctx)
		if tc == nil || svc == nil || svc.CodeProjects == nil || svc.Mode != store.ModePlatform || team.Projects == nil || team.TokenFor == nil {
			t.Errorf("team %s/%s: missing tenant context or services", team.OrgSlug, team.TeamSlug)
			return nil
		}
		if tc.OrgSlug != team.OrgSlug || tc.TeamSlug != team.TeamSlug {
			t.Errorf("tenant context %+v for team %s/%s", tc, team.OrgSlug, team.TeamSlug)
		}
		if tok, err := team.TokenFor(ctx, "u1", ""); tok != "" || err != nil {
			t.Errorf("token for unknown user = %q %v", tok, err)
		}
		mu.Lock()
		seen = append(seen, team.OrgSlug+"/"+team.TeamSlug)
		mu.Unlock()
		return nil
	}
	tickCodeCloud(context.Background(), backend, refresh, log.New(io.Discard, "", 0))
	sort.Strings(seen)
	if len(seen) != 2 || seen[0] != "acme/general" || seen[1] != "acme/web" {
		t.Fatalf("refreshed %v", seen)
	}
}

func TestCodeCloudRefreshLoopRunsAndStops(t *testing.T) {
	backend := newCCFakeBackend()
	calls := make(chan struct{}, 16)
	refresh := func(context.Context, api.CodeCloudTeam) error {
		calls <- struct{}{}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runCodeCloudRefresh(ctx, backend, 10*time.Millisecond, refresh, log.New(io.Discard, "", 0))
	}()
	select {
	case <-calls:
	case <-time.After(3 * time.Second):
		t.Fatal("loop never refreshed")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("loop did not stop")
	}
}

func TestCodeCloudRefreshIntervalParsing(t *testing.T) {
	for raw, want := range map[string]time.Duration{
		"": 5 * time.Minute, "0": 0, "0s": 0, "1s": 5 * time.Second, "10s": 10 * time.Second,
		"2m": 2 * time.Minute, "bogus": 5 * time.Minute, "-1m": 5 * time.Minute,
	} {
		t.Setenv(codeCloudRefreshEnvVar, raw)
		if got := codeCloudRefreshInterval(); got != want {
			t.Fatalf("%q -> %v, want %v", raw, got, want)
		}
	}
}
