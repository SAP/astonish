package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

// TestBotTeamRecoverSweepPicksExpiredRuns proves the Bot recovery sweep
// finds running team runs whose lease expired, in both scopes, and recovers
// each as its owner through the tenant middleware; runs with a live lease,
// paused runs and team runs of removed members are not recovered.
func TestBotTeamRecoverSweepPicksExpiredRuns(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: "file:" + filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	orgID := uuid.NewString()
	if err := db.Organizations().Create(ctx, &store.Organization{ID: orgID, Name: "Acme", Slug: "acme", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ProvisionOrg(ctx, orgID, "acme"); err != nil {
		t.Fatal(err)
	}
	orgStore, _ := db.ForOrg("acme")
	if err := orgStore.ProvisionTeam(ctx, "general"); err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Name: "General", Slug: "general", SchemaName: "team_general"}
	if err := orgStore.Teams().CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	member, gone := uuid.NewString(), uuid.NewString()
	for _, u := range []string{member, gone} {
		if err := db.Users().Create(ctx, &store.User{ID: u, Email: u + "@example.invalid", DisplayName: "U", Status: "active"}); err != nil {
			t.Fatal(err)
		}
		if err := db.Organizations().AddMember(ctx, u, orgID, "member"); err != nil {
			t.Fatal(err)
		}
	}
	if err := orgStore.Teams().AddMember(ctx, &store.TeamMembership{TeamID: team.ID, UserID: member, Role: "member"}); err != nil {
		t.Fatal(err)
	}
	pack, _ := process.Builtin("assistant")
	runJSON := func(status process.RunStatus, owner string) json.RawMessage {
		r := process.NewRun(pack, "r", "x", "request", nil, "bot", time.Now())
		r.Status, r.Owner = status, &process.RunOwner{UserID: owner, OrgSlug: "acme"}
		raw, _ := json.Marshal(r)
		return raw
	}
	personal := store.AgentTeamStoresFor(orgStore.ForUser(member), store.BotScopePersonal)
	teamStores := store.AgentTeamStoresFor(orgStore.ForTeam("general"), store.BotScopeTeam)
	add := func(at *store.AgentTeamStores, id, owner string, status process.RunStatus, until time.Time) {
		t.Helper()
		if err := at.Runs.Create(ctx, &store.AgentRunRecord{ID: id, OwnerID: "bot-" + id, UserID: owner, Run: runJSON(status, owner)}); err != nil {
			t.Fatal(err)
		}
		if err := at.Runs.AcquireLease(ctx, id, "dead-pod", until); err != nil {
			t.Fatal(err)
		}
	}
	past, future := time.Now().Add(-time.Minute), time.Now().Add(time.Minute)
	add(personal, "p-expired", member, process.RunRunning, past)
	add(personal, "p-live", member, process.RunRunning, future)
	add(personal, "p-paused", member, process.RunPaused, past)
	add(teamStores, "t-expired", member, process.RunRunning, past)
	add(teamStores, "t-removed", gone, process.RunRunning, past)

	var mu sync.Mutex
	got := map[string]string{}
	deps := botTeamRecoverDeps{
		backend: db, baseServices: &store.Services{Mode: store.ModePlatform},
		tenantMW: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if store.TenantContextFrom(r.Context()) == nil {
					t.Error("recovery request lacks a tenant")
				}
				next.ServeHTTP(w, r)
			})
		},
		recover: func(r *http.Request, scope store.BotScope, id string) api.CodeRecoverOutcome {
			p, _ := execution.PrincipalFromContext(r.Context())
			mu.Lock()
			got[id] = string(scope) + "/" + p.Subject + "/" + string(p.Authentication)
			mu.Unlock()
			return api.CodeRecoverRecovered
		},
	}
	tickBotTeamRecover(ctx, deps, log.New(io.Discard, "", 0))
	// The Code Cloud follower sweep visits only Bots with an unfollowed
	// Code Cloud request (none here), as their owner.
	rearmed := 0
	deps.rearm = func(*http.Request, store.BotScope, string) api.CodeRecoverOutcome {
		rearmed++
		return api.CodeRecoverRecovered
	}
	tickBotCodeRearm(ctx, deps, log.New(io.Discard, "", 0))
	if rearmed != 0 {
		t.Fatalf("re-armed %d Bots without Code Cloud requests", rearmed)
	}
	// A Bot whose Code Cloud request lost its follower is re-armed as its
	// owner; one whose follower is live is not.
	codeRun := func(until time.Time) json.RawMessage {
		r := process.NewRun(pack, "r", "x", "request", nil, "bot", time.Now())
		r.Owner = &process.RunOwner{UserID: member, OrgSlug: "acme"}
		u := until
		if _, err := r.TrackExternal(r.Pack.Kinds[0].ID, "Code Cloud · x", process.ExternalRef{Type: process.ExternalCode, SessionID: "cs", Mode: process.ExternalModeFactory, Follower: "dead-pod", FollowUntil: &u}, time.Now()); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(r)
		return raw
	}
	for id, until := range map[string]time.Time{"orphan": past, "followed": future} {
		b, err := personal.Bots.Create(ctx, &store.BotRecord{OwnerID: member, Name: id, SessionID: "main-" + id, Status: store.BotStatusActive})
		if err != nil {
			t.Fatal(err)
		}
		if err := personal.Runs.Create(ctx, &store.AgentRunRecord{ID: b.SessionID, OwnerID: b.ID, UserID: member, Run: codeRun(until)}); err != nil {
			t.Fatal(err)
		}
	}
	var seen []string
	deps.rearm = func(r *http.Request, scope store.BotScope, id string) api.CodeRecoverOutcome {
		p, _ := execution.PrincipalFromContext(r.Context())
		seen = append(seen, string(scope)+"/"+id+"/"+p.Subject)
		return api.CodeRecoverRecovered
	}
	tickBotCodeRearm(ctx, deps, log.New(io.Discard, "", 0))
	if len(seen) != 1 || seen[0] != "personal/main-orphan/"+member {
		t.Fatalf("re-armed %v, want only main-orphan as %s", seen, member)
	}
	want := map[string]string{
		"p-expired": "personal/" + member + "/" + string(execution.AuthMethodCodeRecovery),
		"t-expired": "team/" + member + "/" + string(execution.AuthMethodCodeRecovery),
	}
	if len(got) != len(want) {
		t.Fatalf("recovered %v, want %v", got, want)
	}
	for id, w := range want {
		if got[id] != w {
			t.Fatalf("%s: %q, want %q", id, got[id], w)
		}
	}
}
