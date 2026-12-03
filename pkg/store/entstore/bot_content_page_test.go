package entstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"entgo.io/ent"
	personalent "github.com/SAP/astonish/ent/personal"
	teament "github.com/SAP/astonish/ent/team"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Count actual generated Ent Bot queries, not codec construction or JSON rows.
func countPageBotQueries(t *testing.T, db botDB) *atomic.Int64 {
	t.Helper()
	count := new(atomic.Int64)
	interceptor := ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
			switch query.(type) {
			case *personalent.BotQuery, *teament.BotQuery:
				count.Add(1)
			}
			return next.Query(ctx, query)
		})
	})
	switch d := db.(type) {
	case personalBotDB:
		d.client.Intercept(interceptor)
	case teamBotDB:
		d.client.Intercept(interceptor)
	}
	return count
}

func TestBotPageCodecValidatesEveryEnvelope(t *testing.T) {
	ctx := t.Context()
	owner, id := uuid.New(), uuid.New()
	base := newBotContentCodec(t.TempDir(), store.BotContentScope{OrgID: "org", TeamID: "team", OwnerID: owner.String()})
	calls := 0
	bound := bindBotContentCodec(base, func(ctx context.Context, requested store.BotID) (*botStoredRecord, error) {
		calls++
		return &botStoredRecord{Bot: store.Bot{ID: requested, OwnerID: owner}}, nil
	})
	a := activityContentFixture()
	a.BotID = id
	data, err := bound.encodeActivity(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	calls = 0
	page := pageBotContentCodec(bound, id)
	if _, err := page.decodeActivity(ctx, id, a.Sequence, a.Kind, a.CreatedAt, data); err != nil {
		t.Fatal(err)
	}
	var record botActivityRecord
	if err := decodeBotRecord(data, &record); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*botActivityRecord){
		"org":   func(r *botActivityRecord) { r.Scope.OrgID = "foreign" },
		"team":  func(r *botActivityRecord) { r.Scope.TeamID = "foreign" },
		"owner": func(r *botActivityRecord) { r.Scope.OwnerID = uuid.NewString() },
		"bot":   func(r *botActivityRecord) { r.Scope.BotID = uuid.New() },
	} {
		t.Run(name, func(t *testing.T) {
			changed := record
			mutate(&changed)
			raw, err := json.Marshal(changed)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := page.decodeActivity(ctx, id, a.Sequence, a.Kind, a.CreatedAt, map[string]any{"bot_record_v2": string(raw)}); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("foreign envelope accepted: %v", err)
			}
		})
	}
	if calls != 1 {
		t.Fatalf("page scope calls=%d", calls)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := page.decodeActivity(cancelCtx, id, a.Sequence, a.Kind, a.CreatedAt, data); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := page.RuntimeScope(ctx, uuid.New()); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal(err)
	}
	owner = uuid.New()
	if _, err := pageBotContentCodec(bound, id).decodeActivity(ctx, id, a.Sequence, a.Kind, a.CreatedAt, data); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatalf("new page retained old owner: %v", err)
	}
}

func TestBotPageCodecUsesTransactionLookup(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, ctx, b := activeBotFixture(t, scope)
			err := r.db.Transaction(ctx, func(tx botDB) error {
				id := uuid.New()
				switch d := tx.(type) {
				case personalBotDB:
					if _, err := d.client.Bot.Create().SetID(id).SetOwnerID(b.OwnerID).SetName("tx-only").SetHomeSessionID(uuid.NewString()).SetCreateKey(uuid.NewString()).Save(ctx); err != nil {
						return err
					}
				case teamBotDB:
					if _, err := d.client.Bot.Create().SetID(id).SetOwnerID(b.OwnerID).SetName("tx-only").SetHomeSessionID(uuid.NewString()).SetCreateKey(uuid.NewString()).Save(ctx); err != nil {
						return err
					}
				}
				if err := tx.InsertActivity(ctx, store.BotActivity{BotID: id, Sequence: 1, Kind: store.BotActivityReport, CreatedAt: r.clock(), Payload: json.RawMessage(`{"report":"transaction"}`)}, "tx"); err != nil {
					return err
				}
				rows, err := tx.ReadActivity(ctx, id, 0, 20)
				if err == nil && len(rows) != 1 {
					return fmt.Errorf("transaction rows=%d", len(rows))
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBotPageDecoderBoundedScopeQueries(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, ctx, b := activeBotFixture(t, scope)
			var publication interface {
				ListBotPublicationActivity(context.Context, store.BotID, int64, int) ([]store.BotActivity, error)
			}
			switch d := r.db.(type) {
			case personalBotDB:
				publication = &personalBotStore{client: d.client, content: d.content, auth: r.auth}
			case teamBotDB:
				publication = &teamBotStore{client: d.client, content: d.content, auth: r.auth}
			}
			var runID uuid.UUID
			for i := 1; i <= 20; i++ {
				run := botStoredRun{RequestHash: fmt.Sprintf("%064d", i), Run: store.BotRun{ID: uuid.New(), BotID: b.ID, Version: 1, SessionID: uuid.New(), IdempotencyKey: fmt.Sprint(i), Status: store.RunQueued, ExecutionMode: execution.BotExecutionModeChatInteractive, CreatedAt: r.clock()}}
				runID = run.Run.ID
				if err := r.db.InsertRun(ctx, run, b.OwnerID); err != nil {
					t.Fatal(err)
				}
				if err := r.db.InsertActivity(ctx, store.BotActivity{BotID: b.ID, Sequence: int64(i + 1), Kind: store.BotActivityReport, Payload: json.RawMessage(`{"report":"retained"}`), CreatedAt: r.clock()}, fmt.Sprint(i)); err != nil {
					t.Fatal(err)
				}
			}
			count := countPageBotQueries(t, r.db)
			reads := map[string]func(context.Context, int) (int, error){
				"runs": func(ctx context.Context, n int) (int, error) {
					rows, err := r.db.ReadRuns(ctx, b.ID, n, uuid.Nil)
					return len(rows), err
				},
				"activity": func(ctx context.Context, n int) (int, error) {
					rows, err := r.db.ReadActivity(ctx, b.ID, 1, n)
					return len(rows), err
				},
				"publication": func(ctx context.Context, n int) (int, error) {
					rows, err := publication.ListBotPublicationActivity(ctx, b.ID, 1, n)
					return len(rows), err
				},
			}
			for name, read := range reads {
				t.Run(name, func(t *testing.T) {
					var first int64
					for _, n := range []int{1, 20} {
						count.Store(0)
						got, err := read(ctx, n)
						if err != nil || got != n {
							t.Fatalf("page %d: got %d, %v", n, got, err)
						}
						calls := count.Load()
						if n == 1 {
							first = calls
						}
						if calls != first || calls > 2 {
							t.Fatalf("page %d made %d Bot queries; page 1 made %d (bound 2)", n, calls, first)
						}
						t.Logf("page=%d Bot queries=%d", n, calls)
					}
				})
			}
			// Cancellation after the first decoded row must still stop this page.
			cancelCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			cancelCtx = store.WithBotActivityProfiler(cancelCtx, func(v store.BotActivityTiming) {
				if v.Stage == "activity_row_total" {
					cancel()
				}
			})
			if _, err := r.db.ReadActivity(cancelCtx, b.ID, 1, 20); !errors.Is(err, context.Canceled) {
				t.Fatalf("page ignored cancellation between rows: %v", err)
			}
			// Each independent page and each single-record read must see changed scope.
			switch d := r.db.(type) {
			case personalBotDB:
				d.content.RuntimeScope = func(context.Context, store.BotID) (store.BotContentScope, error) {
					return store.BotContentScope{OrgID: "foreign", TeamID: "team"}, nil
				}
			case teamBotDB:
				d.content.RuntimeScope = func(context.Context, store.BotID) (store.BotContentScope, error) {
					return store.BotContentScope{OrgID: "foreign", TeamID: "team"}, nil
				}
			}
			for name, read := range reads {
				if _, err := read(ctx, 20); !errors.Is(err, store.ErrBotForbidden) {
					t.Fatalf("%s retained stale scope: %v", name, err)
				}
			}
			if _, err := r.db.ReadRun(ctx, b.ID, runID); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("single reader retained stale scope: %v", err)
			}
		})
	}
}
