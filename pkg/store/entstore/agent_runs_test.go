package entstore

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// newAgentTeamTestStores provisions one org with team "alpha" and returns
// the agent-team stores of that team and of two users.
func newAgentTeamTestStores(t *testing.T) (context.Context, *store.AgentTeamStores, *store.AgentTeamStores, *store.AgentTeamStores) {
	t.Helper()
	ctx := context.Background()
	s := newSQLitePlatformStoreForSessionIDs(t, ctx)
	orgID := uuid.NewString()
	if err := s.Organizations().Create(ctx, &store.Organization{ID: orgID, Name: "Bots", Slug: "bots", Status: "active"}); err != nil {
		t.Fatalf("create organization: %v", err)
	}
	if err := s.ProvisionOrg(ctx, orgID, "bots"); err != nil {
		t.Fatalf("provision organization: %v", err)
	}
	orgStore, err := s.ForOrg("bots")
	if err != nil {
		t.Fatalf("open organization: %v", err)
	}
	team := &store.Team{ID: uuid.NewString(), Name: "alpha", Slug: "alpha", SchemaName: teamSchemaName("alpha")}
	if err := orgStore.Teams().CreateTeam(ctx, team); err != nil {
		t.Fatalf("create team: %v", err)
	}
	if err := orgStore.ProvisionTeam(ctx, "alpha"); err != nil {
		t.Fatalf("provision team: %v", err)
	}
	teamStores := store.AgentTeamStoresFor(orgStore.ForTeam("alpha"), store.BotScopeTeam)
	u1 := store.AgentTeamStoresFor(orgStore.ForUser("user-1"), store.BotScopePersonal)
	u2 := store.AgentTeamStoresFor(orgStore.ForUser("user-2"), store.BotScopePersonal)
	if teamStores == nil || u1 == nil || u2 == nil {
		t.Fatal("data stores do not implement store.AgentTeamDataStore")
	}
	return ctx, teamStores, u1, u2
}

func runJSON(t *testing.T, status string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{"version": 2, "status": status, "items": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBotRecordCRUDAndUniqueName(t *testing.T) {
	ctx, team, personal, _ := newAgentTeamTestStores(t)
	for name, st := range map[string]*store.AgentTeamStores{"team": team, "personal": personal} {
		t.Run(name, func(t *testing.T) {
			b, err := st.Bots.Create(ctx, &store.BotRecord{OwnerID: "user-1", Name: "Expenses", Description: "files expenses", SessionID: "sess-" + name})
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			if b.ID == "" || b.Status != store.BotStatusActive {
				t.Fatalf("created = %+v", b)
			}
			if _, err := st.Bots.Create(ctx, &store.BotRecord{OwnerID: "user-1", Name: "Expenses"}); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("duplicate name err = %v, want ErrBotConflict", err)
			}
			got, err := st.Bots.GetBySession(ctx, "sess-"+name)
			if err != nil || got.ID != b.ID {
				t.Fatalf("GetBySession = %+v, %v", got, err)
			}
			upd, err := st.Bots.Update(ctx, b.ID, b.UpdatedAt, func(r *store.BotRecord) { r.Pinned = true; r.Status = store.BotStatusPaused })
			if err != nil || !upd.Pinned || upd.Status != store.BotStatusPaused {
				t.Fatalf("update = %+v, %v", upd, err)
			}
			if _, err := st.Bots.Update(ctx, b.ID, b.UpdatedAt, func(r *store.BotRecord) { r.Pinned = false }); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("stale update err = %v, want ErrBotConflict", err)
			}
			list, err := st.Bots.List(ctx, "user-1")
			if err != nil || len(list) != 1 {
				t.Fatalf("list = %v, %v", list, err)
			}
			if _, err := st.Bots.Update(ctx, b.ID, time.Time{}, func(r *store.BotRecord) { r.Status = store.BotStatusDeleted }); err != nil {
				t.Fatalf("mark deleted: %v", err)
			}
			if list, _ := st.Bots.List(ctx, ""); len(list) != 0 {
				t.Fatalf("deleted bot still listed: %v", list)
			}
			if err := st.Bots.Delete(ctx, b.ID); err != nil {
				t.Fatalf("delete: %v", err)
			}
			if _, err := st.Bots.Get(ctx, b.ID); !errors.Is(err, store.ErrBotNotFound) {
				t.Fatalf("get after delete err = %v", err)
			}
		})
	}
}

func TestAgentRunCASConflict(t *testing.T) {
	ctx, team, _, _ := newAgentTeamTestStores(t)
	runs := team.Runs
	if got, err := runs.Get(ctx, "main-1"); got != nil || err != nil {
		t.Fatalf("absent Get = %v, %v; want nil, nil", got, err)
	}
	if err := runs.Create(ctx, &store.AgentRunRecord{ID: "main-1", OwnerKind: store.AgentRunOwnerBot, OwnerID: "bot-1", UserID: "user-1", Run: runJSON(t, "running")}); err != nil {
		t.Fatalf("create: %v", err)
	}
	cur, err := runs.Get(ctx, "main-1")
	if err != nil || cur == nil || cur.Rev != 0 || cur.Status != "running" {
		t.Fatalf("get = %+v, %v", cur, err)
	}
	var hist []json.RawMessage
	for i := 0; i < 12; i++ {
		hist = append(hist, json.RawMessage(`{"n":1}`))
	}
	rev, err := runs.CAS(ctx, "main-1", 0, store.AgentRunRecord{Run: runJSON(t, "done"), History: hist})
	if err != nil || rev != 1 {
		t.Fatalf("CAS = %d, %v", rev, err)
	}
	if _, err := runs.CAS(ctx, "main-1", 0, store.AgentRunRecord{Run: runJSON(t, "running")}); !errors.Is(err, store.ErrAgentRunConflict) {
		t.Fatalf("stale CAS err = %v, want ErrAgentRunConflict", err)
	}
	cur, _ = runs.Get(ctx, "main-1")
	if cur.Rev != 1 || cur.Status != "done" || len(cur.History) != store.AgentRunHistoryLimit {
		t.Fatalf("after CAS = rev %d status %q history %d", cur.Rev, cur.Status, len(cur.History))
	}
	if list, err := runs.ListByOwner(ctx, store.AgentRunOwnerBot, "bot-1"); err != nil || len(list) != 1 {
		t.Fatalf("ListByOwner = %v, %v", list, err)
	}
	if err := runs.Delete(ctx, "main-1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got, _ := runs.Get(ctx, "main-1"); got != nil {
		t.Fatal("run still present after delete")
	}
}

func TestAgentRunLeaseExpiry(t *testing.T) {
	ctx, _, personal, _ := newAgentTeamTestStores(t)
	runs := personal.Runs
	if err := runs.AcquireLease(ctx, "missing", "a", time.Now().Add(time.Minute)); !errors.Is(err, store.ErrAgentRunNotFound) {
		t.Fatalf("lease on missing run err = %v", err)
	}
	if err := runs.Create(ctx, &store.AgentRunRecord{ID: "main-l", OwnerID: "bot-1", Run: runJSON(t, "running")}); err != nil {
		t.Fatal(err)
	}
	if err := runs.AcquireLease(ctx, "main-l", "pod-a", time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if err := runs.AcquireLease(ctx, "main-l", "pod-a", time.Now().Add(2*time.Minute)); err != nil {
		t.Fatalf("renew by owner: %v", err)
	}
	if err := runs.AcquireLease(ctx, "main-l", "pod-b", time.Now().Add(time.Minute)); !errors.Is(err, store.ErrAgentRunLeased) {
		t.Fatalf("takeover of live lease err = %v, want ErrAgentRunLeased", err)
	}
	// Expire the lease by having the owner shorten it into the past.
	if err := runs.AcquireLease(ctx, "main-l", "pod-a", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := runs.AcquireLease(ctx, "main-l", "pod-b", time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("takeover of expired lease: %v", err)
	}
	if err := runs.ReleaseLease(ctx, "main-l", "pod-a"); err != nil {
		t.Fatal(err)
	}
	cur, _ := runs.Get(ctx, "main-l")
	if cur.LeaseOwner != "pod-b" {
		t.Fatalf("release by non-owner cleared lease: %+v", cur)
	}
	if err := runs.ReleaseLease(ctx, "main-l", "pod-b"); err != nil {
		t.Fatal(err)
	}
	cur, _ = runs.Get(ctx, "main-l")
	if cur.LeaseOwner != "" || cur.LeaseUntil != nil {
		t.Fatalf("lease not released: %+v", cur)
	}
}

func TestAgentRunListRecoverableSkipsLiveLease(t *testing.T) {
	ctx, team, _, _ := newAgentTeamTestStores(t)
	runs := team.Runs
	for id, status := range map[string]string{"free": "running", "live": "running", "expired": "running", "done": "done", "paused": "paused"} {
		if err := runs.Create(ctx, &store.AgentRunRecord{ID: id, OwnerID: "bot-" + id, Run: runJSON(t, status)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := runs.AcquireLease(ctx, "live", "pod-a", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := runs.AcquireLease(ctx, "expired", "pod-a", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	list, err := runs.ListRecoverable(ctx, time.Now(), 10)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range list {
		got[r.ID] = true
	}
	if len(got) != 2 || !got["free"] || !got["expired"] {
		t.Fatalf("recoverable = %v, want free and expired", got)
	}
}

func TestAgentRunPersonalTeamIsolation(t *testing.T) {
	ctx, team, u1, u2 := newAgentTeamTestStores(t)
	if err := u1.Runs.Create(ctx, &store.AgentRunRecord{ID: "main-x", OwnerID: "bot-x", Run: runJSON(t, "running")}); err != nil {
		t.Fatal(err)
	}
	if _, err := u1.Bots.Create(ctx, &store.BotRecord{OwnerID: "user-1", Name: "Mine", SessionID: "main-x"}); err != nil {
		t.Fatal(err)
	}
	for name, other := range map[string]*store.AgentTeamStores{"team": team, "other-user": u2} {
		if got, err := other.Runs.Get(ctx, "main-x"); got != nil || err != nil {
			t.Fatalf("%s sees run: %v, %v", name, got, err)
		}
		if list, _ := other.Runs.ListRecoverable(ctx, time.Now(), 10); len(list) != 0 {
			t.Fatalf("%s recovers foreign run: %v", name, list)
		}
		if _, err := other.Bots.GetBySession(ctx, "main-x"); !errors.Is(err, store.ErrBotNotFound) {
			t.Fatalf("%s resolves foreign bot: %v", name, err)
		}
		if _, err := other.Runs.CAS(ctx, "main-x", 0, store.AgentRunRecord{Run: runJSON(t, "done")}); !errors.Is(err, store.ErrAgentRunConflict) {
			t.Fatalf("%s CAS on foreign run err = %v", name, err)
		}
	}
	svc := &store.Services{PersonalBots: u1.Bots, PersonalAgentRuns: u1.Runs, PersonalAgentPacks: u1.Packs}
	if svc.AgentTeams(store.BotScopeTeam) != nil {
		t.Fatal("team scope fell back to personal stores")
	}
	if svc.AgentTeams(store.BotScopePersonal) == nil {
		t.Fatal("personal scope unavailable")
	}
}

func TestAgentPackDigestCAS(t *testing.T) {
	ctx, team, personal, _ := newAgentTeamTestStores(t)
	pack, err := process.BuiltinSource{}.Pack(ctx, "assistant")
	if err != nil {
		t.Fatalf("assistant pack: %v", err)
	}
	src := process.StoreSource{Store: team.Packs, ScopeKey: "bot:1"}
	if err := process.SavePack(ctx, team.Packs, "bot:1", pack, ""); err != nil {
		t.Fatalf("create pack: %v", err)
	}
	if err := process.SavePack(ctx, team.Packs, "bot:1", pack, ""); !errors.Is(err, process.ErrPackConflict) {
		t.Fatalf("second create err = %v, want ErrPackConflict", err)
	}
	stored, err := src.Pack(ctx, "assistant")
	if err != nil {
		t.Fatalf("load stored pack: %v", err)
	}
	digest := stored.Digest()
	next, err := stored.WithRole(process.RoleSpec{ID: "researcher", Name: "Researcher", Instructions: "Research things."})
	if err != nil {
		t.Fatalf("WithRole: %v", err)
	}
	if err := process.SavePack(ctx, team.Packs, "bot:1", next, "stale"); !errors.Is(err, process.ErrPackConflict) {
		t.Fatalf("stale digest err = %v, want ErrPackConflict", err)
	}
	if err := process.SavePack(ctx, team.Packs, "bot:1", next, digest); err != nil {
		t.Fatalf("update pack: %v", err)
	}
	if err := team.Packs.PutPack(ctx, "bot:1", "assistant", []byte("not: [valid"), next.Digest()); err == nil {
		t.Fatal("invalid YAML stored")
	}
	ids, err := team.Packs.ListPacks(ctx, "bot:1")
	if err != nil || len(ids) != 1 || ids[0] != "assistant" {
		t.Fatalf("ListPacks = %v, %v", ids, err)
	}
	if ids, _ := personal.Packs.ListPacks(ctx, "bot:1"); len(ids) != 0 {
		t.Fatalf("pack leaked to personal scope: %v", ids)
	}
	if ids, _ := team.Packs.ListPacks(ctx, "bot:2"); len(ids) != 0 {
		t.Fatalf("pack leaked to another scope key: %v", ids)
	}
}

func TestTeamAgentPackDeletePack(t *testing.T) {
	ctx, team, _, _ := newAgentTeamTestStores(t)
	src, err := process.Builtin(process.DefaultPackID)
	if err != nil {
		t.Fatal(err)
	}
	copyPack, err := process.ForkPack(src, "copy", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := process.SavePack(ctx, team.Packs, "code:library", copyPack, ""); err != nil {
		t.Fatal(err)
	}
	if err := process.SavePack(ctx, team.Packs, "bot:1", copyPack, ""); err != nil {
		t.Fatal(err)
	}
	del, ok := team.Packs.(process.PackDeleter)
	if !ok {
		t.Fatal("team pack store does not implement PackDeleter")
	}
	data, _ := team.Packs.GetPack(ctx, "code:library", "copy")
	digest := process.StoredDigest(data)
	if err := del.DeletePack(ctx, "code:library", "copy", "stale"); !errors.Is(err, process.ErrPackConflict) {
		t.Fatalf("stale: %v", err)
	}
	if err := del.DeletePack(ctx, "code:library", "copy", digest); err != nil {
		t.Fatal(err)
	}
	if err := del.DeletePack(ctx, "code:library", "copy", digest); !errors.Is(err, process.ErrUnknownPack) {
		t.Fatalf("second delete: %v", err)
	}
	if ids, _ := team.Packs.ListPacks(ctx, "bot:1"); len(ids) != 1 {
		t.Fatalf("other scope touched: %v", ids)
	}
}

func TestCodeLibraryPacksStayInTheirTeam(t *testing.T) {
	ctx := context.Background()
	s := newSQLitePlatformStoreForSessionIDs(t, ctx)
	orgID := uuid.NewString()
	if err := s.Organizations().Create(ctx, &store.Organization{ID: orgID, Name: "Lib", Slug: "lib", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ProvisionOrg(ctx, orgID, "lib"); err != nil {
		t.Fatal(err)
	}
	orgStore, err := s.ForOrg("lib")
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"alpha", "beta"} {
		if err := orgStore.Teams().CreateTeam(ctx, &store.Team{ID: uuid.NewString(), Name: slug, Slug: slug, SchemaName: teamSchemaName(slug)}); err != nil {
			t.Fatal(err)
		}
		if err := orgStore.ProvisionTeam(ctx, slug); err != nil {
			t.Fatal(err)
		}
	}
	alpha := store.AgentTeamStoresFor(orgStore.ForTeam("alpha"), store.BotScopeTeam)
	beta := store.AgentTeamStoresFor(orgStore.ForTeam("beta"), store.BotScopeTeam)
	src, _ := process.Builtin(process.DefaultPackID)
	p, _ := process.ForkPack(src, "alpha-copy", "", "")
	if err := process.SavePack(ctx, alpha.Packs, "code:library", p, ""); err != nil {
		t.Fatal(err)
	}
	if ids, _ := beta.Packs.ListPacks(ctx, "code:library"); len(ids) != 0 {
		t.Fatalf("beta sees alpha's library: %v", ids)
	}
	if _, err := (process.StoreSource{Store: beta.Packs, ScopeKey: "code:library"}).Pack(ctx, "alpha-copy"); !errors.Is(err, process.ErrUnknownPack) {
		t.Fatalf("beta resolves alpha's pack: %v", err)
	}
	data, _ := alpha.Packs.GetPack(ctx, "code:library", "alpha-copy")
	if err := beta.Packs.(process.PackDeleter).DeletePack(ctx, "code:library", "alpha-copy", process.StoredDigest(data)); !errors.Is(err, process.ErrUnknownPack) {
		t.Fatalf("beta deletes alpha's pack: %v", err)
	}
}
