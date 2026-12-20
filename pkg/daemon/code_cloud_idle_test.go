package daemon

import (
	"context"
	"errors"
	"io"
	"log"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

func TestCodeCloudIdleLimit(t *testing.T) {
	cfg := &config.AppConfig{}
	cases := []struct {
		env, name string
		cfgMin    int
		want      time.Duration
	}{
		{"0", "env disables", 15, 0},
		{"45s", "env duration", 15, 45 * time.Second},
		{"", "default 60m", 0, 60 * time.Minute},
		{"", "config minutes", 15, 15 * time.Minute},
		{"nonsense", "invalid env falls back to config", 15, 15 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(codeCloudIdleEnvVar, tc.env)
			cfg.Sandbox.Prune.IdleTimeoutMinutes = tc.cfgMin
			if got := codeCloudIdleLimit(cfg); got != tc.want {
				t.Fatalf("limit = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestCodeCloudIdleSweepInterval(t *testing.T) {
	for limit, want := range map[time.Duration]time.Duration{
		30 * time.Second: 7500 * time.Millisecond,
		60 * time.Minute: 5 * time.Minute,
		10 * time.Second: 5 * time.Second,
	} {
		if got := codeCloudIdleSweepInterval(limit); got != want {
			t.Errorf("interval(%s) = %s, want %s", limit, got, want)
		}
	}
}

type idleFakeTeams struct {
	store.TeamManagementStore
	teams   []*store.Team
	members map[string][]*store.TeamMembership
}

func (f idleFakeTeams) ListTeams(context.Context) ([]*store.Team, error) { return f.teams, nil }
func (f idleFakeTeams) ListMembers(_ context.Context, id string) ([]*store.TeamMembership, error) {
	return f.members[id], nil
}

type idleFakeSessions struct {
	store.SessionStore
	metas []store.SessionMeta
}

func (f idleFakeSessions) ListSessionMetas(_ context.Context, app, _ string) ([]store.SessionMeta, error) {
	var out []store.SessionMeta
	for _, m := range f.metas {
		if m.AppName == app {
			out = append(out, m)
		}
	}
	return out, nil
}

type idleFakePersonal struct {
	store.PersonalDataStore
	sessions idleFakeSessions
}

func (f idleFakePersonal) Sessions() store.SessionStore { return f.sessions }

type idleFakeOrgStore struct {
	ccFakeOrgStore
	teamsStore idleFakeTeams
	users      map[string]idleFakePersonal
}

func (f idleFakeOrgStore) Teams() store.TeamManagementStore { return f.teamsStore }
func (f idleFakeOrgStore) ForUser(uid string) store.PersonalDataStore {
	if p, ok := f.users[uid]; ok {
		return p
	}
	return nil
}

type idleFakeBackend struct {
	ccFakeBackend
	org idleFakeOrgStore
}

func (f idleFakeBackend) ForOrg(slug string) (store.OrgDataStore, error) {
	if slug == "bad" {
		return nil, errors.New("no such org")
	}
	return f.org, nil
}

type idleFakeSandbox struct {
	store.SandboxSessionStore
	rows []*store.SandboxSession
}

func (f idleFakeSandbox) List(context.Context, store.SandboxSessionFilter) ([]*store.SandboxSession, error) {
	return f.rows, nil
}

func TestTickCodeCloudIdleBuildsTargets(t *testing.T) {
	base := newCCFakeBackend()
	org := idleFakeOrgStore{
		ccFakeOrgStore: base.orgStore["acme"],
		teamsStore: idleFakeTeams{
			teams:   []*store.Team{{ID: "t-gen", Slug: "general"}, {ID: "t-web", Slug: "web"}},
			members: map[string][]*store.TeamMembership{"t-gen": {{UserID: "alice"}}, "t-web": {{UserID: "bob"}}},
		},
		users: map[string]idleFakePersonal{
			"alice": {sessions: idleFakeSessions{metas: []store.SessionMeta{{ID: "code-a", AppName: api.CodeCloudAppName}, {ID: "chat-a", AppName: "astonish"}}}},
			"bob":   {sessions: idleFakeSessions{metas: []store.SessionMeta{{ID: "code-b", AppName: api.CodeCloudAppName}}}},
			"carol": {sessions: idleFakeSessions{metas: []store.SessionMeta{{ID: "code-c", AppName: api.CodeCloudAppName}}}},
		},
	}
	backend := idleFakeBackend{ccFakeBackend: base, org: org}
	targets := []entstore.TeamSandboxStoreTarget{
		{OrgSlug: "bad", TeamSlug: "x", Store: idleFakeSandbox{}},
		{OrgSlug: "acme", TeamSlug: "general", Store: idleFakeSandbox{rows: []*store.SandboxSession{{SessionID: "code-c", CreatedBy: "carol"}}}},
		{OrgSlug: "acme", TeamSlug: "web", Store: idleFakeSandbox{}},
		{OrgSlug: "", TeamSlug: "incomplete", Store: idleFakeSandbox{}},
	}
	var mu sync.Mutex
	seen := map[string][]string{}
	deps := codeCloudIdleDeps{
		teams:   func(context.Context) ([]entstore.TeamSandboxStoreTarget, error) { return targets, nil },
		backend: backend,
		sweep: func(ctx context.Context, tgt api.CodeCloudIdleTarget) (int, error) {
			tc := store.TenantContextFrom(ctx)
			if tc == nil || tc.OrgSlug != tgt.OrgSlug || tc.TeamSlug != tgt.TeamSlug || tgt.Sandbox == nil || tgt.Limit != time.Minute {
				t.Errorf("bad target %+v ctx %+v", tgt, tc)
			}
			ids, err := tgt.CodeSessionIDs(ctx)
			if err != nil {
				t.Error(err)
			}
			var list []string
			for id := range ids {
				list = append(list, id)
			}
			sort.Strings(list)
			mu.Lock()
			seen[tgt.OrgSlug+"/"+tgt.TeamSlug] = list
			mu.Unlock()
			if tgt.TeamSlug == "general" {
				return 0, errors.New("boom") // a failing team does not stop the next
			}
			return 1, nil
		},
	}
	tickCodeCloudIdle(context.Background(), deps, time.Minute, log.New(io.Discard, "", 0))
	if len(seen) != 2 {
		t.Fatalf("swept %v", seen)
	}
	if g := seen["acme/general"]; len(g) != 2 || g[0] != "code-a" || g[1] != "code-c" {
		t.Fatalf("general ids = %v (want Code Cloud sessions of members and sandbox owners only)", g)
	}
	if w := seen["acme/web"]; len(w) != 1 || w[0] != "code-b" {
		t.Fatalf("web ids = %v", w)
	}
}

func TestRunCodeCloudIdleDisabled(t *testing.T) {
	called := false
	deps := codeCloudIdleDeps{
		teams:   func(context.Context) ([]entstore.TeamSandboxStoreTarget, error) { called = true; return nil, nil },
		backend: newCCFakeBackend(),
		sweep:   func(context.Context, api.CodeCloudIdleTarget) (int, error) { return 0, nil },
	}
	done := make(chan struct{})
	go func() { runCodeCloudIdle(context.Background(), deps, 0, log.New(io.Discard, "", 0)); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("disabled loop did not return")
	}
	if called {
		t.Fatal("disabled loop swept")
	}
}
