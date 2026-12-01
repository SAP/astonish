package entstore

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	personalent "github.com/SAP/astonish/ent/personal"
	teament "github.com/SAP/astonish/ent/team"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// ApprovalReopenFixture is test-only: controlled activation is never exported by
// the production store. Reopen closes every DB connection and recreates stores.
func ApprovalReopenFixture(t *testing.T) (context.Context, store.BotID, store.RunID, store.BotHomeBinding, func() (store.BotStore, store.SessionStore)) {
	return ApprovalScopeReopenFixture(t, store.BotScopePersonal)
}

func ApprovalScopeReopenFixture(t *testing.T, scope store.BotScope, protocols ...store.BotWorkProtocol) (context.Context, store.BotID, store.RunID, store.BotHomeBinding, func() (store.BotStore, store.SessionStore)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "approval.db")
	owner := uuid.New()
	ctx, err := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	content := newBotContentCodec(t.TempDir(), store.BotContentScope{OrgID: "org", TeamID: "team", OwnerID: owner.String()})
	auth := botRepositoryAuth{orgSlug: "org", teamSlug: "team", userID: owner.String(), scope: scope, check: func(context.Context, string) (string, error) { return "member", nil }}
	var client *personalent.Client
	var teamClient *teament.Client
	closeDB := func() {
		if client != nil {
			if err := client.Close(); err != nil {
				t.Fatal(err)
			}
			client = nil
		}
		if teamClient != nil {
			if err := teamClient.Close(); err != nil {
				t.Fatal(err)
			}
			teamClient = nil
		}
	}
	reopen := func() (store.BotStore, store.SessionStore) {
		closeDB()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		for _, q := range []string{"PRAGMA journal_mode=WAL", "PRAGMA foreign_keys=ON"} {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		if scope == store.BotScopeTeam {
			teamClient = teament.NewClient(teament.Driver(entsql.OpenDB(dialect.SQLite, db)))
			if err := teamClient.Schema.Create(ctx); err != nil {
				t.Fatal(err)
			}
			return &teamBotStore{client: teamClient, content: content, auth: auth}, &teamSessionStore{client: teamClient, content: content}
		}
		client = personalent.NewClient(personalent.Driver(entsql.OpenDB(dialect.SQLite, db)))
		if err := client.Schema.Create(ctx); err != nil {
			t.Fatal(err)
		}
		return &personalBotStore{client: client, content: content, auth: auth}, &personalSessionStore{client: client, content: content}
	}
	scoped, _ := reopen()
	t.Cleanup(closeDB)
	version := store.DefaultBotVersion()
	version.Charter = "Read once, send exact approved action once, report."
	b, err := scoped.Create(ctx, store.BotCreateRequest{Name: "Resume", OwnerID: owner, Version: version, IdempotencyKey: "resume"})
	if err != nil {
		t.Fatal(err)
	}
	home := store.BotHomeBinding{ID: uuid.New(), BotID: b.ID, Scope: b.Scope, Backend: "controlled", StorageKey: "opaque", Revision: 1}
	data, err := botJSONMap(home)
	if err != nil {
		t.Fatal(err)
	}
	// Only a test fixture bypasses unavailable production activation/readiness.
	if scope == store.BotScopeTeam {
		err = teamClient.Bot.UpdateOneID(b.ID).SetStatus("active").SetHomeBinding(data).Exec(ctx)
	} else {
		err = client.Bot.UpdateOneID(b.ID).SetStatus("active").SetHomeBinding(data).Exec(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	// Pin the trusted controlled locator as production provisioning now does.
	// These protocol fixtures retain staging IO; they do not claim physical storage.
	selection, err := botJSONMap(botContentHomeSelection{Home: home, Binding: sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: owner.String(), BotID: b.ID.String()}, Backend: "controlled", Ref: home.StorageKey}})
	if err != nil {
		t.Fatal(err)
	}
	var metadata map[string]any
	if scope == store.BotScopeTeam {
		row, e := teamClient.Bot.Get(ctx, b.ID)
		if e != nil {
			t.Fatal(e)
		}
		metadata = row.Data
	} else {
		row, e := client.Bot.Get(ctx, b.ID)
		if e != nil {
			t.Fatal(e)
		}
		metadata = row.Data
	}
	metadata[botContentHomeSelectionKey] = selection
	if scope == store.BotScopeTeam {
		err = teamClient.Bot.UpdateOneID(b.ID).SetData(metadata).Exec(ctx)
	} else {
		err = client.Bot.UpdateOneID(b.ID).SetData(metadata).Exec(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	run, err := scoped.RequestRun(ctx, store.BotRunRequest{BotID: b.ID, Version: 1, Trigger: store.TriggerManual, IdempotencyKey: "run", Instructions: "Read once, then send body exact."})
	if err != nil {
		t.Fatal(err)
	}
	protocol := store.BotWorkProtocolAgentLedV1
	if len(protocols) > 1 {
		t.Fatal("at most one fixture protocol is supported")
	}
	if len(protocols) == 1 {
		protocol = protocols[0]
	}
	switch protocol {
	case store.BotWorkProtocolAgentLedV1:
		if len(protocols) == 1 {
			var saved *botStoredRun
			if scope == store.BotScopeTeam {
				saved, err = (teamBotDB{client: teamClient, content: content}).ReadRun(ctx, b.ID, run.ID)
			} else {
				saved, err = (personalBotDB{client: client, content: content}).ReadRun(ctx, b.ID, run.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			saved.Work = store.NewBotAgentWorkState(store.BotWorkContract{BotID: b.ID, RunID: run.ID, Version: run.Version, AdmissionEventID: saved.Run.UserEventID, Instructions: saved.Instructions, Charter: version.Charter})
			data, err := content.encodeRun(ctx, *saved)
			if err != nil {
				t.Fatal(err)
			}
			if scope == store.BotScopeTeam {
				err = teamClient.BotRun.UpdateOneID(run.ID).SetData(data).Exec(ctx)
			} else {
				err = client.BotRun.UpdateOneID(run.ID).SetData(data).Exec(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	case store.BotWorkProtocolLegacyAssessment:
		// Simulate a persisted pre-agent attempt before the runtime claims it.
		// Production APIs must never downgrade an in-flight work protocol.
		var saved *botStoredRun
		if scope == store.BotScopeTeam {
			saved, err = (teamBotDB{client: teamClient, content: content}).ReadRun(ctx, b.ID, run.ID)
		} else {
			saved, err = (personalBotDB{client: client, content: content}).ReadRun(ctx, b.ID, run.ID)
		}
		if err != nil {
			t.Fatal(err)
		}
		saved.Work = store.NewBotWorkState(store.BotWorkContract{BotID: b.ID, RunID: run.ID, Version: run.Version, Instructions: saved.Instructions, Charter: version.Charter})
		data, err := content.encodeRun(ctx, *saved)
		if err != nil {
			t.Fatal(err)
		}
		if scope == store.BotScopeTeam {
			err = teamClient.BotRun.UpdateOneID(run.ID).SetData(data).Exec(ctx)
		} else {
			err = client.BotRun.UpdateOneID(run.ID).SetData(data).Exec(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown fixture protocol %q", protocol)
	}
	return ctx, b.ID, run.ID, home, reopen
}
