package entstore

import (
	"context"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestBotKnowledgeRecallSQLHeadLimit(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, _ := knowledgeStorageFixture(t, scope)
			for i := 0; i <= store.BotKnowledgeRecallMaxFiles; i++ {
				path := fmt.Sprintf("knowledge/%03d.md", i)
				var err error
				switch d := r.db.(type) {
				case personalBotDB:
					_, err = d.client.BotKnowledgeFileHead.Create().SetBotID(input.Source.BotID).SetPath(path).SetDigest(skillSHA("fact")).SetExtractionID(uuid.New()).Save(c)
				case teamBotDB:
					_, err = d.client.BotKnowledgeFileHead.Create().SetBotID(input.Source.BotID).SetPath(path).SetDigest(skillSHA("fact")).SetExtractionID(uuid.New()).Save(c)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			_, err := ReadCommittedBotKnowledge(c, r, input.Source.BotID, func(context.Context) ([]store.BotKnowledgeFileSummary, error) { calls++; return nil, nil })
			if !errors.Is(err, store.ErrBotKnowledgeRecallTooLarge) || calls != 0 {
				t.Fatalf("head overflow %v snapshot calls=%d", err, calls)
			}
		})
	}
}

func TestBotKnowledgeRecallCommittedOnly(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, _ := knowledgeStorageFixture(t, scope)
			empty, err := ReadCommittedBotKnowledge(c, r, input.Source.BotID, nil)
			if err != nil || len(empty.Files) != 0 {
				t.Fatalf("empty: %+v %v", empty, err)
			}
			record, err := r.EnqueueBotKnowledgeExtraction(c, input)
			if err != nil {
				t.Fatal(err)
			}
			lease, err := r.ClaimBotKnowledgeExtraction(c, input.Source, "recall", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			begun, _, err := r.BeginBotKnowledgeExtraction(c, lease, record.Revision)
			if err != nil {
				t.Fatal(err)
			}
			decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "preference", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalPreference, Path: "preferences/currency.md", Content: "Prefer EUR."}}}
			prepared, err := r.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: lease, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionPrepared, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)})
			if err != nil {
				t.Fatal(err)
			}
			files := []store.BotKnowledgeFileSummary{{Path: decision.Proposals[0].Path, Digest: skillSHA(decision.Proposals[0].Content), Summary: decision.Proposals[0].Content}, {Path: "knowledge/unheaded.md", Digest: skillSHA("PRIVATE"), Summary: "PRIVATE"}, {Path: ".receipts/private.md", Digest: skillSHA("RECEIPT"), Summary: "RECEIPT"}}
			calls := 0
			snapshot := func(context.Context) ([]store.BotKnowledgeFileSummary, error) { calls++; return files, nil }
			got, err := ReadCommittedBotKnowledge(c, r, input.Source.BotID, snapshot)
			if err != nil || len(got.Files) != 0 || calls != 0 {
				t.Fatalf("prepared recalled: %+v %v calls=%d", got, err, calls)
			}
			readback := []store.BotKnowledgeFileReadback{{Path: files[0].Path, Digest: files[0].Digest}}
			entered, release := make(chan struct{}), make(chan struct{})
			published := make(chan error, 1)
			go func() {
				published <- PublishBotKnowledgeExtraction(c, r, lease, prepared.Revision, func(context.Context, store.BotKnowledgeExtraction, func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
					close(entered)
					<-release
					return readback, nil
				}, func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
					return nil
				})
			}()
			<-entered
			recalled := make(chan error, 1)
			go func() {
				projection, e := ReadCommittedBotKnowledge(c, r, input.Source.BotID, func(context.Context) ([]store.BotKnowledgeFileSummary, error) { return files, nil })
				if e == nil && (len(projection.Files) != 1 || projection.Files[0].Content != "Prefer EUR.") {
					e = errors.New("mixed publication projection")
				}
				recalled <- e
			}()
			select {
			case e := <-recalled:
				close(release)
				t.Fatalf("recall escaped publication lock: %v", e)
			case <-time.After(30 * time.Millisecond):
			}
			close(release)
			if e := <-published; e != nil {
				t.Fatal(e)
			}
			if e := <-recalled; e != nil {
				t.Fatal(e)
			}
			got, err = ReadCommittedBotKnowledge(c, r, input.Source.BotID, snapshot)
			if err != nil || len(got.Files) != 1 || got.Files[0].Content != "Prefer EUR." {
				t.Fatalf("recall: %+v %v", got, err)
			}
			files[0].Summary = "Prefer USD."
			if _, err = ReadCommittedBotKnowledge(c, r, input.Source.BotID, snapshot); !errors.Is(err, store.ErrBotKnowledgeRecallInconsistent) {
				t.Fatalf("mismatch: %v", err)
			}
			files[0].Summary = decision.Proposals[0].Content
			if _, err = ReadCommittedBotKnowledge(c, r, input.Source.BotID, func(context.Context) ([]store.BotKnowledgeFileSummary, error) { return files[1:], nil }); !errors.Is(err, store.ErrBotKnowledgeRecallInconsistent) {
				t.Fatalf("head-only %v", err)
			}
			revoked := false
			oldCheck := r.auth.check
			r.auth.check = func(ctx context.Context, user string) (string, error) {
				if revoked {
					return "", store.ErrBotForbidden
				}
				return oldCheck(ctx, user)
			}
			if _, err = ReadCommittedBotKnowledge(c, r, input.Source.BotID, func(context.Context) ([]store.BotKnowledgeFileSummary, error) { revoked = true; return files, nil }); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("revoked during physical IO %v", err)
			}
			r.auth.check = oldCheck
			if _, err = ReadCommittedBotKnowledge(c, r, input.Source.BotID, nil); !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatalf("missing physical capability %v", err)
			}
			if _, err = ReadCommittedBotKnowledge(c, r, uuid.New(), snapshot); !errors.Is(err, store.ErrBotNotFound) {
				t.Fatalf("foreign Bot %v", err)
			}
			// A head pointing at a prepared journal is never authority, even when
			// physical bytes and digests happen to agree.
			err = r.db.Transaction(c, func(tx botDB) error {
				v, e := tx.(botKnowledgeDB).readKnowledge(c, input.Source.BotID, prepared.ID)
				if e != nil {
					return e
				}
				old := v.Record.Revision
				v.Record.State = store.BotKnowledgeExtractionPrepared
				v.Record.Revision++
				return tx.(botKnowledgeDB).saveKnowledge(c, *v, old)
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = ReadCommittedBotKnowledge(c, r, input.Source.BotID, snapshot); !errors.Is(err, store.ErrBotKnowledgeRecallInconsistent) {
				t.Fatalf("uncommitted head %v", err)
			}
			if _, err = ReadCommittedBotKnowledge(context.Background(), r, input.Source.BotID, snapshot); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("revoked: %v", err)
			}
		})
	}
}

func knowledgeStorageFixture(t *testing.T, scope store.BotScope) (*botRepository, context.Context, store.BotKnowledgeExtractionInput, *time.Time) {
	t.Helper()
	r, owner, worker, run, lease, now := botRunFixture(t, scope)
	report := finishedAgentWorkReport(t, r, worker, lease, "Source unavailable", store.AgentWorkBlocked)
	report.Unverified = []string{"source unavailable"}
	if e := r.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunPartial, Report: report}); e != nil {
		t.Fatal(e)
	}
	saved, e := r.db.ReadRun(owner, run.BotID, run.ID)
	if e != nil {
		t.Fatal(e)
	}
	a, e := r.db.FindActivity(owner, run.BotID, "result:"+run.ID.String()+":"+knowledgeFenceString(lease.Fence))
	if e != nil {
		t.Fatal(e)
	}
	outcome := store.BotKnowledgeOutcome{Status: string(saved.Run.Status), Answer: saved.Run.Report.Summary}
	input := store.BotKnowledgeExtractionInput{SchemaVersion: 1, Complete: true, OwnerMessage: saved.Instructions, Outcome: outcome, Source: store.BotKnowledgeExtractionSource{BotID: run.BotID, RunID: run.ID, Version: run.Version, Sequence: a.Sequence, OutcomeDigest: store.BotKnowledgeDigest(outcome)}}
	owner = WithBotKnowledgeSourceVerifier(owner, func(_ context.Context, candidate store.BotKnowledgeExtractionInput) error {
		if candidate.Source != input.Source || candidate.Conversation != "" || len(candidate.Outcome.Tools) != 0 || len(candidate.PriorFiles) != 0 {
			return store.ErrBotForbidden
		}
		return nil
	})
	return r, owner, input, now
}
func TestBotKnowledgeStaleCASAndTransientPublication(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		for _, mode := range []string{"sql", "physical", "transient", "conflict"} {
			t.Run(string(scope)+"/"+mode, func(t *testing.T) {
				r, c, input, _ := knowledgeStorageFixture(t, scope)
				record, e := r.EnqueueBotKnowledgeExtraction(c, input)
				if e != nil {
					t.Fatal(e)
				}
				lease, e := r.ClaimBotKnowledgeExtraction(c, input.Source, "publisher", time.Minute)
				if e != nil {
					t.Fatal(e)
				}
				begun, _, e := r.BeginBotKnowledgeExtraction(c, lease, record.Revision)
				if e != nil {
					t.Fatal(e)
				}
				decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "correction", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: "knowledge/source.md", Content: "new"}}}
				prepared, e := r.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: lease, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionPrepared, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)})
				if e != nil {
					t.Fatal(e)
				}
				if mode == "sql" {
					if e := r.db.Transaction(c, func(tx botDB) error { return tx.(botKnowledgeDB).commitKnowledgeHeads(c, *prepared) }); e != nil {
						t.Fatal(e)
					}
				}
				calls := 0
				failure := errors.New("transport unavailable")
				if mode == "physical" {
					failure = store.ErrBotKnowledgeStaleCAS
				}
				if mode == "conflict" {
					failure = store.ErrBotConflict
				}
				e = PublishBotKnowledgeExtraction(c, r, lease, prepared.Revision, func(context.Context, store.BotKnowledgeExtraction, func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
					calls++
					return nil, failure
				}, func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
					return nil
				})
				got, err := r.ReadBotKnowledgeExtraction(c, input.Source)
				if err != nil {
					t.Fatal(err)
				}
				stale := mode == "sql" || mode == "physical"
				if stale {
					if !errors.Is(e, store.ErrBotKnowledgeStaleCAS) || got.State != store.BotKnowledgeExtractionHeld || got.HoldReason != store.BotKnowledgeHoldStaleCAS || got.DecisionDigest != prepared.DecisionDigest || got.Revision != prepared.Revision+1 {
						t.Fatalf("stale not durable: %+v error=%v", got, e)
					}
					pending, err := r.ListPendingBotKnowledgeExtractions(c, input.Source.BotID, store.BotKnowledgeExtractionPendingQuery{Now: r.clock().Add(time.Hour), WorkerID: "restart", Page: store.BotPage{Limit: 10}})
					if err != nil || len(pending) != 0 {
						t.Fatalf("held retry: %v %v", pending, err)
					}
				} else if !errors.Is(e, failure) || got.State != store.BotKnowledgeExtractionPrepared || got.Revision != prepared.Revision {
					t.Fatalf("transient became terminal: %+v %v", got, e)
				}
				if mode == "sql" && calls != 0 {
					t.Fatal("physical called for stale SQL head")
				}
			})
		}
	}
}

func TestBotKnowledgeUsageReservationDurable(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, _ := knowledgeStorageFixture(t, scope)
			record, e := r.EnqueueBotKnowledgeExtraction(c, input)
			if e != nil {
				t.Fatal(e)
			}
			lease, e := r.ClaimBotKnowledgeExtraction(c, input.Source, "usage", time.Minute)
			if e != nil {
				t.Fatal(e)
			}
			if _, _, e := r.BeginBotKnowledgeExtraction(c, lease, record.Revision); e != nil {
				t.Fatal(e)
			}
			baseline, e := r.GetRun(c, input.Source.BotID, input.Source.RunID)
			if e != nil {
				t.Fatal(e)
			}
			for _, u := range []store.BotUsage{{InputTokens: 1000, OutputTokens: 2000}, {InputTokens: 10, OutputTokens: 20}} {
				if e := RecordBotKnowledgeUsage(c, r, input.Source, lease, u); e != nil {
					t.Fatal(e)
				}
				got, e := r.GetRun(c, input.Source.BotID, input.Source.RunID)
				if e != nil {
					t.Fatal(e)
				}
				if got.Usage.InputTokens != baseline.Usage.InputTokens+u.InputTokens || got.Usage.OutputTokens != baseline.Usage.OutputTokens+u.OutputTokens || got.Lease != baseline.Lease {
					t.Fatalf("usage or lease drift: %+v", got)
				}
			}
		})
	}
}

func TestBotKnowledgeExtractionStorage(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, now := knowledgeStorageFixture(t, scope)
			*now = now.Add(123 * time.Nanosecond)
			record, e := r.EnqueueBotKnowledgeExtraction(c, input)
			if e != nil {
				t.Fatal(e)
			}
			envelope, e := r.db.(botKnowledgeDB).readKnowledge(c, input.Source.BotID, record.ID)
			if e != nil {
				t.Fatal(e)
			}
			duplicate := *envelope
			duplicate.Record.ID = uuid.New()
			if e = r.db.Transaction(c, func(tx botDB) error {
				return tx.(botKnowledgeDB).saveKnowledge(c, duplicate, 0)
			}); !errors.Is(e, store.ErrBotConflict) {
				t.Fatalf("database source uniqueness missing: %v", e)
			}
			again, e := r.EnqueueBotKnowledgeExtraction(c, input)
			if e != nil || again.ID != record.ID {
				t.Fatalf("dedup %+v %v", again, e)
			}
			changed := input
			changed.Conversation = "forged"
			if _, e = r.EnqueueBotKnowledgeExtraction(c, changed); !errors.Is(e, store.ErrBotConflict) {
				t.Fatalf("mutated source %v", e)
			}
			changed = input
			changed.Source.Sequence++
			if _, e = r.EnqueueBotKnowledgeExtraction(c, changed); !errors.Is(e, store.ErrBotConflict) {
				t.Fatalf("forged sequence %v", e)
			}
			l, e := r.ClaimBotKnowledgeExtraction(c, input.Source, "extractor", time.Minute)
			if e != nil {
				t.Fatal(e)
			}
			if l.ExpiresAt.Nanosecond()%1000 != 0 {
				t.Fatalf("lease timestamp loses PostgreSQL precision: %v", l.ExpiresAt)
			}
			if _, e = r.ClaimBotKnowledgeExtraction(c, input.Source, "other", time.Minute); !errors.Is(e, store.ErrBotConflict) {
				t.Fatalf("concurrent claim %v", e)
			}
			begun, started, e := r.BeginBotKnowledgeExtraction(c, l, record.Revision)
			if e != nil || !started || begun.AttemptID == uuid.Nil {
				t.Fatalf("begin %+v %v", begun, e)
			}
			replay, started, e := r.BeginBotKnowledgeExtraction(c, l, record.Revision)
			if e != nil || started || replay.AttemptID != begun.AttemptID {
				t.Fatalf("begin replay %+v %v", replay, e)
			}
			d := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionNoChange, Reason: "Nothing new"}
			done, e := r.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionNoChange, Decision: &d, DecisionDigest: store.BotKnowledgeDigest(d)})
			if e != nil || done.State != store.BotKnowledgeExtractionNoChange {
				t.Fatalf("no change %+v %v", done, e)
			}
			if _, e = r.ClaimBotKnowledgeExtraction(c, input.Source, "other", time.Minute); !errors.Is(e, store.ErrBotConflict) {
				t.Fatalf("terminal reclaimed %v", e)
			}
			foreign := input.Source
			foreign.BotID = uuid.New()
			if _, e = r.ReadBotKnowledgeExtraction(c, foreign); e == nil {
				t.Fatal("foreign Bot read")
			}
		})
	}
}
func TestBotKnowledgeExtractionUncertainRecovery(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, now := knowledgeStorageFixture(t, scope)
			record, e := r.EnqueueBotKnowledgeExtraction(c, input)
			if e != nil {
				t.Fatal(e)
			}
			l, e := r.ClaimBotKnowledgeExtraction(c, input.Source, "extractor", time.Minute)
			if e != nil {
				t.Fatal(e)
			}
			begun, _, e := r.BeginBotKnowledgeExtraction(c, l, record.Revision)
			if e != nil {
				t.Fatal(e)
			}
			*now = now.Add(2 * time.Minute)
			if _, e = r.ClaimBotKnowledgeExtraction(c, input.Source, "recovery", time.Minute); !errors.Is(e, store.ErrBotConflict) {
				t.Fatalf("uncertain recovered %v", e)
			}
			held, e := r.ReadBotKnowledgeExtraction(c, input.Source)
			if e != nil || held.State != store.BotKnowledgeExtractionHeld || held.AttemptID != begun.AttemptID {
				t.Fatalf("held %+v %v", held, e)
			}
			l, e = r.ClaimBotKnowledgeExtraction(c, input.Source, "recovery", time.Minute)
			if e != nil {
				t.Fatal(e)
			}
			again, started, e := r.BeginBotKnowledgeExtraction(c, l, held.Revision)
			if e != nil || started || again.State != store.BotKnowledgeExtractionHeld {
				t.Fatalf("uncertain model replay %+v %v", again, e)
			}
			if _, e = r.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: held.Revision, From: held.State, To: store.BotKnowledgeExtractionPrepared}); e == nil {
				t.Fatal("uncertain retry")
			}
			if _, e = r.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: held.Revision, From: held.State, To: store.BotKnowledgeExtractionAborted}); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestBotKnowledgeExtractionPublicationCAS(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, now := knowledgeStorageFixture(t, scope)
			record, e := r.EnqueueBotKnowledgeExtraction(c, input)
			if e != nil {
				t.Fatal(e)
			}
			l, e := r.ClaimBotKnowledgeExtraction(c, input.Source, "extractor", time.Minute)
			if e != nil {
				t.Fatal(e)
			}
			begun, _, e := r.BeginBotKnowledgeExtraction(c, l, record.Revision)
			if e != nil {
				t.Fatal(e)
			}
			decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "Honest limitation", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalFailure, Path: "failures/source.md", Content: "# Source\nUnavailable."}}}
			prepared, e := r.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionPrepared, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)})
			if e != nil {
				t.Fatal(e)
			}
			*now = now.Add(2 * time.Minute)
			fresh, e := r.ClaimBotKnowledgeExtraction(c, input.Source, "publisher", time.Minute)
			if e != nil || fresh.Fence <= l.Fence {
				t.Fatalf("fresh %+v %v", fresh, e)
			}
			q := store.BotKnowledgeExtractionTransition{Lease: fresh, ExpectedRevision: prepared.Revision, From: prepared.State, To: store.BotKnowledgeExtractionFilesReady, Readback: []store.BotKnowledgeFileReadback{{Path: "failures/source.md", Digest: skillSHA(decision.Proposals[0].Content)}}}
			if _, e = r.TransitionBotKnowledgeExtraction(c, q); !errors.Is(e, store.ErrBotUnsupported) {
				t.Fatalf("forged readback %v", e)
			}
			trusted := WithBotKnowledgePublicationVerifier(c, func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
				return nil
			})
			ready, e := r.TransitionBotKnowledgeExtraction(trusted, q)
			if e != nil {
				t.Fatal(e)
			}
			q.ExpectedRevision = ready.Revision
			q.From = ready.State
			q.To = store.BotKnowledgeExtractionCommitted
			committed, e := r.TransitionBotKnowledgeExtraction(trusted, q)
			if e != nil || committed.State != store.BotKnowledgeExtractionCommitted {
				t.Fatalf("commit %+v %v", committed, e)
			}
			if e = r.db.Transaction(c, func(tx botDB) error { return tx.(botKnowledgeDB).commitKnowledgeHeads(c, *prepared) }); !errors.Is(e, store.ErrBotKnowledgeStaleCAS) {
				t.Fatalf("overwrite without expected head %v", e)
			}
		})
	}
}
func TestBotKnowledgeExtractionAuthorityCancellationPurge(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, _ := knowledgeStorageFixture(t, scope)
			record, e := r.EnqueueBotKnowledgeExtraction(c, input)
			if e != nil {
				t.Fatal(e)
			}
			l, e := r.ClaimBotKnowledgeExtraction(c, input.Source, "extractor", time.Minute)
			if e != nil {
				t.Fatal(e)
			}
			old := r.auth.check
			r.auth.check = func(context.Context, string) (string, error) { return "viewer", nil }
			if _, _, e = r.BeginBotKnowledgeExtraction(c, l, record.Revision); !errors.Is(e, store.ErrBotForbidden) {
				t.Fatalf("revoked %v", e)
			}
			r.auth.check = old
			cancelled, cancel := context.WithCancel(c)
			cancel()
			if _, _, e = r.BeginBotKnowledgeExtraction(cancelled, l, record.Revision); !errors.Is(e, context.Canceled) {
				t.Fatalf("cancelled %v", e)
			}
			if e = r.db.Transaction(c, func(tx botDB) error {
				switch d := tx.(type) {
				case personalBotDB:
					return d.purgeKnowledge(c, input.Source.BotID)
				case teamBotDB:
					return d.purgeKnowledge(c, input.Source.BotID)
				}
				return store.ErrBotUnsupported
			}); e != nil {
				t.Fatal(e)
			}
			if _, e = r.ReadBotKnowledgeExtraction(c, input.Source); !errors.Is(e, store.ErrBotNotFound) {
				t.Fatalf("purge %v", e)
			}
		})
	}
}
