package entstore

import (
	"errors"
	"testing"
	"time"

	pk "github.com/SAP/astonish/ent/personal/botknowledgeextraction"
	tk "github.com/SAP/astonish/ent/team/botknowledgeextraction"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestBotKnowledgePreparationCausalLeaseFence(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, _ := knowledgeStorageFixture(t, scope)
			first, err := r.EnqueueBotKnowledgeExtraction(c, input)
			if err != nil {
				t.Fatal(err)
			}
			d := r.db.(botKnowledgeDB)
			v, err := d.readKnowledge(c, input.Source.BotID, first.ID)
			if err != nil {
				t.Fatal(err)
			}
			v.Record.ID = uuid.MustParse("00000000-0000-0000-0000-000000000001")
			v.Record.Input.Source.Sequence++
			if err = d.saveKnowledge(c, *v, 0); err != nil {
				t.Fatal(err)
			}
			if _, err = r.ClaimBotKnowledgeExtraction(c, v.Record.Input.Source, "successor", time.Minute); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("crossed Pending: %v", err)
			}
			lease, err := r.ClaimBotKnowledgeExtraction(c, input.Source, "predecessor", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			prepared := input.Clone()
			prepared.PriorFiles = []store.BotKnowledgeFileSummary{{Path: "knowledge/current.md", Digest: skillSHA("current"), Summary: "current"}}
			wrong := lease
			wrong.WorkerID = "foreign"
			if _, err = r.PrepareBotKnowledgeExtraction(c, wrong, first.Revision, prepared); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("foreign preparation: %v", err)
			}
			got, err := r.PrepareBotKnowledgeExtraction(c, lease, first.Revision, prepared)
			if err != nil || got.PreparedInput == nil || got.ValidatePreparedInput() != nil {
				t.Fatalf("prepare: %+v %v", got, err)
			}
			prepared.OwnerMessage += " rewritten"
			again, err := r.PrepareBotKnowledgeExtraction(c, lease, got.Revision, prepared)
			if err != nil || again.PreparedInputDigest != got.PreparedInputDigest {
				t.Fatalf("reprepared: %v", err)
			}
			if _, _, err = r.BeginBotKnowledgeExtraction(c, lease, first.Revision); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("old revision: %v", err)
			}
			begun, started, err := r.BeginBotKnowledgeExtraction(c, lease, got.Revision)
			if err != nil || !started {
				t.Fatalf("begin: %v", err)
			}
			if _, err = r.ClaimBotKnowledgeExtraction(c, v.Record.Input.Source, "successor", time.Minute); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("crossed Extracting: %v", err)
			}
			if _, err = r.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: lease, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionHeld, Reason: "model_uncertain"}); err != nil {
				t.Fatal(err)
			}
			if _, err = r.ClaimBotKnowledgeExtraction(c, v.Record.Input.Source, "successor", time.Minute); err != nil {
				t.Fatalf("Held failed to settle: %v", err)
			}
		})
	}
}

func TestBotKnowledgePendingPersonalTeamStatesLeaseOwnership(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, now := knowledgeStorageFixture(t, scope)
			record, e := r.EnqueueBotKnowledgeExtraction(c, input)
			if e != nil {
				t.Fatal(e)
			}
			d := r.db.(botKnowledgeDB)
			states := []store.BotKnowledgeExtractionState{store.BotKnowledgeExtractionPending, store.BotKnowledgeExtractionExtracting, store.BotKnowledgeExtractionPrepared, store.BotKnowledgeExtractionFilesReady, store.BotKnowledgeExtractionCommitted, store.BotKnowledgeExtractionNoChange, store.BotKnowledgeExtractionHeld, store.BotKnowledgeExtractionAborted}
			for _, state := range states {
				for _, leaseKind := range []string{"null", "expired", "own", "other"} {
					v, e := d.readKnowledge(c, input.Source.BotID, record.ID)
					if e != nil {
						t.Fatal(e)
					}
					v.Record.State = state
					v.Lease = store.BotKnowledgeExtractionLease{}
					if leaseKind != "null" {
						expiry := now.Add(time.Minute)
						if leaseKind == "expired" {
							expiry = *now
						}
						worker := "worker"
						if leaseKind == "other" {
							worker = "other"
						}
						v.Lease = store.BotKnowledgeExtractionLease{BotID: input.Source.BotID, ExtractionID: record.ID, Fence: 1, WorkerID: worker, ExpiresAt: expiry}
					}
					if e = d.saveKnowledge(c, *v, v.Record.Revision); e != nil {
						t.Fatal(e)
					}
					// saveKnowledge sets timestamps on updates; null represents an initial journal.
					if leaseKind == "null" {
						switch db := r.db.(type) {
						case personalBotDB:
							_, e = db.client.BotKnowledgeExtraction.UpdateOneID(record.ID).ClearLeaseExpiresAt().Save(c)
						case teamBotDB:
							_, e = db.client.BotKnowledgeExtraction.UpdateOneID(record.ID).ClearLeaseExpiresAt().Save(c)
						}
						if e != nil {
							t.Fatal(e)
						}
					}
					rows, e := r.ListPendingBotKnowledgeExtractions(c, input.Source.BotID, store.BotKnowledgeExtractionPendingQuery{Now: now.In(time.FixedZone("owner", -5*60*60)), WorkerID: "worker"})
					if e != nil {
						t.Fatalf("%s/%s: %v", state, leaseKind, e)
					}
					actionable := state == store.BotKnowledgeExtractionPending || state == store.BotKnowledgeExtractionExtracting || state == store.BotKnowledgeExtractionPrepared || state == store.BotKnowledgeExtractionFilesReady
					want := actionable && (leaseKind == "null" || leaseKind == "expired" || (leaseKind == "own" && (state == store.BotKnowledgeExtractionPrepared || state == store.BotKnowledgeExtractionFilesReady)))
					if (len(rows) == 1) != want {
						t.Fatalf("%s/%s rows=%d want=%v", state, leaseKind, len(rows), want)
					}
					if len(rows) > 0 {
						rows[0].Input.OwnerMessage = "mutated"
						fresh, e := r.ReadBotKnowledgeExtraction(c, input.Source)
						if e != nil || fresh.Input.OwnerMessage == "mutated" {
							t.Fatal("not cloned", e)
						}
					}
				}
			}
			if _, e := r.ListPendingBotKnowledgeExtractions(c, uuid.New(), store.BotKnowledgeExtractionPendingQuery{Now: now.In(time.FixedZone("owner", -5*60*60)), WorkerID: "worker"}); e == nil {
				t.Fatal("foreign root allowed")
			}
		})
	}
}

func TestBotKnowledgePendingPaginationBeforeHydration(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, now := knowledgeStorageFixture(t, scope)
			first, e := r.EnqueueBotKnowledgeExtraction(c, input)
			if e != nil {
				t.Fatal(e)
			}
			d := r.db.(botKnowledgeDB)
			v, e := d.readKnowledge(c, input.Source.BotID, first.ID)
			if e != nil {
				t.Fatal(e)
			}
			// Reverse UUID order deliberately: causal age, not UUID, controls pages.
			v.Record.ID = uuid.MustParse("00000000-0000-0000-0000-000000000001")
			v.Record.Input.Source.Sequence++
			if e = d.saveKnowledge(c, *v, 0); e != nil {
				t.Fatal(e)
			}
			corrupt := func(id uuid.UUID, state string) {
				t.Helper()
				switch db := r.db.(type) {
				case personalBotDB:
					_, e = db.client.BotKnowledgeExtraction.UpdateOneID(id).SetState(pk.State(state)).SetData(map[string]any{"broken": true}).Save(c)
				case teamBotDB:
					_, e = db.client.BotKnowledgeExtraction.UpdateOneID(id).SetState(tk.State(state)).SetData(map[string]any{"broken": true}).Save(c)
				}
				if e != nil {
					t.Fatal(e)
				}
			}
			corrupt(v.Record.ID, "committed")
			q := store.BotKnowledgeExtractionPendingQuery{Now: *now, WorkerID: "worker", Page: store.BotPage{Limit: 1}}
			rows, e := r.ListPendingBotKnowledgeExtractions(c, input.Source.BotID, q)
			if e != nil || len(rows) != 1 || rows[0].ID != first.ID {
				t.Fatal("settled history hydrated", rows, e)
			}
			corrupt(v.Record.ID, "pending")
			rows, e = r.ListPendingBotKnowledgeExtractions(c, input.Source.BotID, q)
			if e != nil || len(rows) != 1 {
				t.Fatal("limit not before decode", e)
			}
			q.Page.After = first.ID.String()
			if _, e = r.ListPendingBotKnowledgeExtractions(c, input.Source.BotID, q); e == nil {
				t.Fatal("selected corruption hidden")
			}
			q.Page.After = "not-a-cursor"
			if _, e = r.ListPendingBotKnowledgeExtractions(c, input.Source.BotID, q); !errors.Is(e, store.ErrBotInvalid) {
				t.Fatal(e)
			}
		})
	}
}
