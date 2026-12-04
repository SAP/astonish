package entstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

type restoreTestPublisher struct {
	repo     *botRepository
	physical map[string]store.BotKnowledgeFileSummary
}

func (p restoreTestPublisher) PublishCommitted(c context.Context, l store.BotKnowledgeExtractionLease, r store.BotKnowledgeExtraction) error {
	var captured store.BotKnowledgeExtraction
	return PublishBotKnowledgeExtraction(c, p.repo, l, r.Revision, rotationTestPublish(p.physical, &captured), func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
		return nil
	})
}

type restoreFailOncePublisher struct {
	delegate restoreTestPublisher
	firstID  uuid.UUID
}

func (p *restoreFailOncePublisher) PublishCommitted(c context.Context, l store.BotKnowledgeExtractionLease, r store.BotKnowledgeExtraction) error {
	if p.firstID == uuid.Nil {
		p.firstID = r.ID
		return errors.New("transient publication failure")
	}
	if r.ID != p.firstID {
		return errors.New("retry duplicated owner action")
	}
	return p.delegate.PublishCommitted(c, l, r)
}

func TestBotKnowledgeRetentionUseTeardownTransitions(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, worker, run, lease, _ := botRunFixture(t, scope)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "lesson", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: "knowledge/use.md", Content: "lesson"}}}
			outcome := store.BotKnowledgeOutcome{Status: "succeeded", Answer: "lesson"}
			source := store.BotKnowledgeExtractionSource{BotID: run.BotID, RunID: run.ID, Version: 1, Sequence: 1, OutcomeDigest: store.BotKnowledgeDigest(outcome)}
			journal := store.BotKnowledgeExtraction{ID: uuid.New(), Input: store.BotKnowledgeExtractionInput{SchemaVersion: 1, OwnerMessage: "Learn lesson", Source: source, Outcome: outcome, Complete: true}, Revision: 3, State: store.BotKnowledgeExtractionCommitted, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)}
			priorID := candidateFixtureRun(t, r, owner, run, store.RunRunning, lease.ExpiresAt, false)
			prior, err := r.db.ReadRun(owner, run.BotID, priorID)
			must(err)
			priorSession := prior.Run.SessionID
			oldHead := store.BotKnowledgeEntryIdentity{Path: "knowledge/old.md", Digest: skillSHA("old"), ExtractionID: uuid.New(), Revision: 1}
			must(r.db.Transaction(owner, func(tx botDB) error {
				root, err := tx.GetBot(owner, run.BotID)
				if err != nil {
					return err
				}
				if err := tx.(botKnowledgeDB).saveKnowledge(owner, knowledgeEnvelope{ActorID: root.Bot.OwnerID, RootFence: root.Fence, Record: journal}, 0); err != nil {
					return err
				}
				if err := tx.(botKnowledgeDB).commitKnowledgeHeads(owner, journal); err != nil {
					return err
				}
				root, err = tx.GetBot(owner, run.BotID)
				if err != nil {
					return err
				}
				raw, _ := json.Marshal(botKnowledgeRetrievalRun{RunID: priorID, Heads: []store.BotKnowledgeEntryIdentity{oldHead}})
				root.Metadata[botKnowledgeRetrievalRunKey] = string(raw)
				return tx.(botKnowledgeRetentionDB).writeKnowledgeRetention(owner, *root, root.Metadata)
			}))
			readRefs := func() botKnowledgeRetrievalRun {
				t.Helper()
				root, err := r.db.GetBot(owner, run.BotID)
				must(err)
				refs, err := decodeKnowledgeRetrievalRun(root)
				must(err)
				return refs
			}
			file := store.BotKnowledgeRecallFile{Path: "knowledge/use.md", Digest: skillSHA("lesson"), ExtractionID: journal.ID, Revision: 1, Source: source}
			assertHeld := func(ctx context.Context) {
				t.Helper()
				if err := RecordBotKnowledgeRetrieval(ctx, r, lease, file); !errors.Is(err, store.ErrBotConflict) {
					t.Fatalf("unconfirmed prior replaced: %v", err)
				}
				refs := readRefs()
				if refs.RunID != priorID || len(refs.Heads) != 1 || refs.Heads[0] != oldHead {
					t.Fatalf("protection lost: %+v", refs)
				}
			}
			assertHeld(worker)
			// A detached client loses its context; durable protection must survive.
			detached, cancel := context.WithCancel(worker)
			cancel()
			if err := RecordBotKnowledgeRetrieval(detached, r, lease, file); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			assertHeld(worker)
			// A terminal outcome without physical teardown confirmation still retains refs.
			prior.Run.Status = store.RunCancelled
			switch db := r.db.(type) {
			case personalBotDB:
				data, err := db.contentCodec().encodeRun(owner, *prior)
				must(err)
				must(db.client.BotRun.UpdateOneID(priorID).SetData(data).SetStatus("cancelled").Exec(owner))
			case teamBotDB:
				data, err := db.contentCodec().encodeRun(owner, *prior)
				must(err)
				must(db.client.BotRun.UpdateOneID(priorID).SetData(data).SetStatus("cancelled").Exec(owner))
			}
			assertHeld(worker)
			prior.Run.Status = store.RunInterrupted
			switch db := r.db.(type) {
			case personalBotDB:
				data, err := db.contentCodec().encodeRun(owner, *prior)
				must(err)
				must(db.client.BotRun.UpdateOneID(priorID).SetData(data).SetStatus("interrupted").Exec(owner))
			case teamBotDB:
				data, err := db.contentCodec().encodeRun(owner, *prior)
				must(err)
				must(db.client.BotRun.UpdateOneID(priorID).SetData(data).SetStatus("interrupted").Exec(owner))
			}
			assertHeld(worker)
			proof := store.BotRunTeardownConfirmation{BotID: run.BotID, RunID: priorID, SessionID: priorSession, RunFence: prior.Run.Lease.Fence}
			wrong := proof
			wrong.RunFence++
			if err := r.db.(botRunTeardownDB).SaveRunTeardown(owner, wrong); err == nil {
				t.Fatal("wrong fence accepted")
			}
			assertHeld(worker)
			must(r.db.(botRunTeardownDB).SaveRunTeardown(owner, proof))
			confirmed, err := r.db.ReadRun(owner, run.BotID, priorID)
			must(err)
			if confirmed.TeardownConfirmedFence != confirmed.Run.Lease.Fence {
				t.Fatalf("bad teardown readback: fence=%d confirmed=%d", confirmed.Run.Lease.Fence, confirmed.TeardownConfirmedFence)
			}
			// Interrupted is resumable, not terminal: its proof alone cannot release refs.
			assertHeld(worker)
			confirmed.Run.Status = store.RunCancelled
			switch db := r.db.(type) {
			case personalBotDB:
				data, err := db.contentCodec().encodeRun(owner, *confirmed)
				must(err)
				must(db.client.BotRun.UpdateOneID(priorID).SetData(data).SetStatus("cancelled").Exec(owner))
			case teamBotDB:
				data, err := db.contentCodec().encodeRun(owner, *confirmed)
				must(err)
				must(db.client.BotRun.UpdateOneID(priorID).SetData(data).SetStatus("cancelled").Exec(owner))
			}
			// Terminal teardown does not authorize unsupported or malformed references.
			legacy, _ := json.Marshal(botKnowledgeRetrievalRun{RunID: priorID, Heads: []store.BotKnowledgeEntryIdentity{oldHead}})
			for _, raw := range []string{"{\"version\":2," + string(legacy[1:]), "{\"future\":true," + string(legacy[1:]), string(legacy) + " {}", string(legacy[:len(legacy)-1])} {
				must(r.db.Transaction(owner, func(tx botDB) error {
					root, err := tx.GetBot(owner, run.BotID)
					if err != nil {
						return err
					}
					root.Metadata[botKnowledgeRetrievalRunKey] = raw
					return tx.(botKnowledgeRetentionDB).writeKnowledgeRetention(owner, *root, root.Metadata)
				}))
				before, err := r.db.GetBot(owner, run.BotID)
				must(err)
				if err := RecordBotKnowledgeRetrieval(worker, r, lease, file); !errors.Is(err, store.ErrBotInvalid) {
					t.Fatalf("unsupported refs released after teardown: %v", err)
				}
				after, err := r.db.GetBot(owner, run.BotID)
				must(err)
				if store.BotKnowledgeDigest(before.Metadata) != store.BotKnowledgeDigest(after.Metadata) || before.Fence != after.Fence {
					t.Fatal("invalid refs changed accounting or root fence")
				}
			}
			must(r.db.Transaction(owner, func(tx botDB) error {
				root, err := tx.GetBot(owner, run.BotID)
				if err != nil {
					return err
				}
				root.Metadata[botKnowledgeRetrievalRunKey] = string(legacy)
				return tx.(botKnowledgeRetentionDB).writeKnowledgeRetention(owner, *root, root.Metadata)
			}))
			must(RecordBotKnowledgeRetrieval(worker, r, lease, file))
			refs := readRefs()
			if refs.RunID != run.ID || len(refs.Heads) != 1 || refs.Heads[0].Path != file.Path || refs.Heads[0].Digest != file.Digest {
				t.Fatalf("exact teardown did not replace protection: %+v", refs)
			}
		})
	}
}

func TestBotKnowledgeRetentionUseMalformedReferences(t *testing.T) {
	identity := store.BotKnowledgeEntryIdentity{Path: "knowledge/use.md", Digest: skillSHA("lesson"), ExtractionID: uuid.New(), Revision: 1}
	duplicate, _ := json.Marshal(botKnowledgeRetrievalRun{RunID: uuid.New(), Heads: []store.BotKnowledgeEntryIdentity{identity, identity}})
	invalidHead, _ := json.Marshal(botKnowledgeRetrievalRun{RunID: uuid.New(), Heads: []store.BotKnowledgeEntryIdentity{{Path: "../escape", Digest: identity.Digest, ExtractionID: identity.ExtractionID, Revision: 1}}})
	valid, _ := json.Marshal(botKnowledgeRetrievalRun{RunID: uuid.New(), Heads: []store.BotKnowledgeEntryIdentity{identity}})
	for _, raw := range []any{123, "null", "{}", `{"run_id":"invalid"}`, string(duplicate), string(invalidHead), "{\"version\":0," + string(valid[1:]), "{\"version\":null," + string(valid[1:]), "{\"version\":2," + string(valid[1:]), "{\"unknown\":true," + string(valid[1:]), string(valid) + " {}", string(make([]byte, 32*1024+1))} {
		root := &botStoredRecord{Metadata: map[string]any{botKnowledgeRetrievalRunKey: raw}}
		if _, err := decodeKnowledgeRetrievalRun(root); !errors.Is(err, store.ErrBotInvalid) {
			t.Fatalf("malformed refs %v: %v", raw, err)
		}
	}
	for _, raw := range []string{string(valid), "{\"version\":1," + string(valid[1:])} {
		root := &botStoredRecord{Metadata: map[string]any{botKnowledgeRetrievalRunKey: raw}}
		refs, err := decodeKnowledgeRetrievalRun(root)
		if err != nil || refs.Version != 1 || len(refs.Heads) != 1 || refs.Heads[0] != identity {
			t.Fatalf("valid legacy/versioned refs rejected: %+v %v", refs, err)
		}
	}
}

func TestBotKnowledgeRetentionUseRotationRejectsUnsupportedReferences(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, _ := rotationPublicationFixture(t, scope, false)
			identity := store.BotKnowledgeEntryIdentity{Path: "knowledge/use.md", Digest: skillSHA("lesson"), ExtractionID: uuid.New(), Revision: 1}
			legacy, _ := json.Marshal(botKnowledgeRetrievalRun{RunID: prepared.Input.Source.RunID, Heads: []store.BotKnowledgeEntryIdentity{identity}})
			for _, raw := range []string{"{\"version\":2," + string(legacy[1:]), "{\"unknown\":true," + string(legacy[1:]), string(legacy) + " {}", string(legacy[:len(legacy)-1])} {
				err := r.db.Transaction(c, func(tx botDB) error {
					root, err := tx.GetBot(c, l.BotID)
					if err != nil {
						return err
					}
					root.Metadata[botKnowledgeRetrievalRunKey] = raw
					if err := tx.(botKnowledgeRetentionDB).writeKnowledgeRetention(c, *root, root.Metadata); err != nil {
						return err
					}
					v, err := tx.(botKnowledgeDB).readKnowledge(c, l.BotID, prepared.ID)
					if err != nil {
						return err
					}
					_, err = r.knowledgeRotationInput(c, tx, v, func(context.Context) ([]store.BotKnowledgeFileSummary, error) {
						t.Fatal("invalid refs reached physical snapshot")
						return nil, nil
					})
					if !errors.Is(err, store.ErrBotInvalid) {
						t.Fatalf("rotation accepted unsupported refs: %v", err)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestBotKnowledgeRetentionUseAccounting(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, worker, run, lease, _ := botRunFixture(t, scope)
			decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "lesson", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: "knowledge/use.md", Content: "lesson"}}}
			outcome := store.BotKnowledgeOutcome{Status: "succeeded", Answer: "lesson"}
			source := store.BotKnowledgeExtractionSource{BotID: run.BotID, RunID: run.ID, Version: 1, Sequence: 1, OutcomeDigest: store.BotKnowledgeDigest(outcome)}
			journal := store.BotKnowledgeExtraction{ID: uuid.New(), Input: store.BotKnowledgeExtractionInput{SchemaVersion: 1, OwnerMessage: "Learn lesson", Source: source, Outcome: outcome, Complete: true}, Revision: 3, State: store.BotKnowledgeExtractionCommitted, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)}
			if err := r.db.Transaction(owner, func(tx botDB) error {
				root, err := tx.GetBot(owner, run.BotID)
				if err != nil {
					return err
				}
				if err := tx.(botKnowledgeDB).saveKnowledge(owner, knowledgeEnvelope{ActorID: root.Bot.OwnerID, RootFence: root.Fence, Record: journal}, 0); err != nil {
					return err
				}
				return tx.(botKnowledgeDB).commitKnowledgeHeads(owner, journal)
			}); err != nil {
				t.Fatal(err)
			}
			file := store.BotKnowledgeRecallFile{Path: "knowledge/use.md", Digest: skillSHA("lesson"), ExtractionID: journal.ID, Revision: 1, Source: source}
			if err := RecordBotKnowledgeRetrieval(worker, r, lease, file); err != nil {
				t.Fatal(err)
			}
			m, err := r.ReadBotKnowledgeRetention(owner, run.BotID)
			if err != nil || len(m.Entries) != 1 || m.Entries[0].SuccessfulUses != 1 {
				t.Fatalf("use: %+v %v", m, err)
			}
			revived := &botRepository{db: r.db, auth: r.auth, now: r.now}
			if err := RecordBotKnowledgeRetrieval(worker, revived, lease, file); err != nil {
				t.Fatal(err)
			}
			after, err := revived.ReadBotKnowledgeRetention(owner, run.BotID)
			if err != nil || store.BotKnowledgeDigest(m) != store.BotKnowledgeDigest(after) {
				t.Fatal("durable retry changed counters", err)
			}
			cancelled, cancel := context.WithCancel(worker)
			cancel()
			if err := RecordBotKnowledgeRetrieval(cancelled, r, lease, file); !errors.Is(err, context.Canceled) {
				t.Fatal("cancelled callback", err)
			}
			r.auth.check = func(context.Context, string) (string, error) { return "", store.ErrBotForbidden }
			if err := RecordBotKnowledgeRetrieval(worker, r, lease, file); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("revoked callback", err)
			}
			r.auth.check = revived.auth.check
			// Replacement keeps the path, but exact head metadata must reset.
			journal.ID = uuid.New()
			journal.Input.Outcome.Answer = "replacement"
			journal.Input.Source.OutcomeDigest = store.BotKnowledgeDigest(journal.Input.Outcome)
			journal.Decision.Proposals[0].ExpectedDigest = skillSHA("lesson")
			journal.Decision.Proposals[0].Content = "replacement"
			journal.DecisionDigest = store.BotKnowledgeDigest(*journal.Decision)
			if err := r.db.Transaction(owner, func(tx botDB) error {
				root, err := tx.GetBot(owner, run.BotID)
				if err != nil {
					return err
				}
				if err := tx.(botKnowledgeDB).saveKnowledge(owner, knowledgeEnvelope{ActorID: root.Bot.OwnerID, RootFence: root.Fence, Record: journal}, 0); err != nil {
					return err
				}
				return tx.(botKnowledgeDB).commitKnowledgeHeads(owner, journal)
			}); err != nil {
				t.Fatal(err)
			}
			file.Digest = skillSHA("replacement")
			file.ExtractionID = journal.ID
			file.Revision++
			if err := RecordBotKnowledgeRetrieval(worker, r, lease, file); err != nil {
				t.Fatal(err)
			}
			after, err = r.ReadBotKnowledgeRetention(owner, run.BotID)
			if err != nil || len(after.Entries) != 1 || after.Entries[0].SuccessfulUses != 1 || after.Entries[0].Identity.ExtractionID != journal.ID {
				t.Fatal("replacement counter reset", after, err)
			}
			// Saturate actual persisted counters, then count a new exact head.
			if err := r.db.Transaction(owner, func(tx botDB) error {
				root, err := tx.GetBot(owner, run.BotID)
				if err != nil {
					return err
				}
				m, err := decodeKnowledgeRetention(root)
				if err != nil {
					return err
				}
				m.Entries[0].SuccessfulUses = store.BotKnowledgeRetentionMaxCounter
				raw, _ := json.Marshal(m)
				root.Metadata[botKnowledgeRetentionMetadataKey] = string(raw)
				delete(root.Metadata, botKnowledgeRetrievalRunKey)
				return tx.(botKnowledgeRetentionDB).writeKnowledgeRetention(owner, *root, root.Metadata)
			}); err != nil {
				t.Fatal(err)
			}
			if err := RecordBotKnowledgeRetrieval(worker, r, lease, file); err != nil {
				t.Fatal(err)
			}
			after, err = r.ReadBotKnowledgeRetention(owner, run.BotID)
			if err != nil || after.Entries[0].SuccessfulUses != store.BotKnowledgeRetentionMaxCounter {
				t.Fatal("counter overflow", after, err)
			}
			// A malformed run ID must not discard valid exact references.
			if err := r.db.Transaction(owner, func(tx botDB) error {
				root, err := tx.GetBot(owner, run.BotID)
				if err != nil {
					return err
				}
				data := root.Metadata
				data[botKnowledgeRetrievalRunKey] = `{"heads":[]}`
				return tx.(botKnowledgeRetentionDB).writeKnowledgeRetention(owner, *root, data)
			}); err != nil {
				t.Fatal(err)
			}
			if err := RecordBotKnowledgeRetrieval(worker, r, lease, file); !errors.Is(err, store.ErrBotInvalid) {
				t.Fatal("malformed refs did not fail closed", err)
			}
		})
	}
}

func TestBotKnowledgeRestoreRetryExactAudit(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			p := restoreTestPublisher{r, physical}
			if err := p.PublishCommitted(c, l, prepared); err != nil {
				t.Fatal(err)
			}
			page, err := r.ListBotKnowledgeRetention(c, l.BotID, store.BotKnowledgeRetentionQuery{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			q := store.BotKnowledgeRetirementRestore{JournalID: page.Retired[0].JournalID, Identity: page.Retired[0].Identity, ExpectedPolicyRevision: page.Metadata.Revision, Reason: "reviewed restore", Confirmed: true}
			c = credentials.WithRedactor(c, credentials.NewRedactor())
			flaky := &restoreFailOncePublisher{delegate: p}
			if _, err := r.RestoreBotKnowledgeRetirement(c, l.BotID, q, flaky); err == nil {
				t.Fatal("expected transient failure")
			}
			// The pending action is beyond the first bounded history page.
			if err := r.db.Transaction(c, func(tx botDB) error {
				root, err := tx.GetBot(c, l.BotID)
				if err != nil {
					return err
				}
				for i := 0; i < 110; i++ {
					input := prepared.Input.Clone()
					input.Source.Sequence = 1
					input.Outcome.Answer = fmt.Sprintf("historical no change %d", i)
					input.Source.OutcomeDigest = store.BotKnowledgeDigest(input.Outcome)
					decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionNoChange, Reason: "no change"}
					v := knowledgeEnvelope{ActorID: root.Bot.OwnerID, RootFence: root.Fence, Record: store.BotKnowledgeExtraction{ID: uuid.New(), Input: input, State: store.BotKnowledgeExtractionNoChange, Revision: 1, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)}}
					if err := tx.(botKnowledgeDB).saveKnowledge(c, v, 0); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			result, err := r.RestoreBotKnowledgeRetirement(c, l.BotID, q, flaky)
			if err != nil || result.ExtractionID != flaky.firstID || result.State != store.BotKnowledgeExtractionCommitted {
				t.Fatal(result, err)
			}
		})
	}
}

func TestBotKnowledgeRetentionTeamReader(t *testing.T) {
	r, c, l, prepared, physical := rotationPublicationFixture(t, store.BotScopeTeam, false)
	if err := (restoreTestPublisher{r, physical}).PublishCommitted(c, l, prepared); err != nil {
		t.Fatal(err)
	}
	p, _ := execution.PrincipalFromContext(c)
	p.Subject = uuid.NewString()
	reader, err := execution.WithPrincipal(c, p)
	if err != nil {
		t.Fatal(err)
	}
	r.auth.check = func(context.Context, string) (string, error) { return "viewer", nil }
	page, err := r.ListBotKnowledgeRetention(reader, l.BotID, store.BotKnowledgeRetentionQuery{Limit: 100})
	if err != nil || len(page.Metadata.Entries) == 0 || len(page.Retired) == 0 {
		t.Fatal(page, err)
	}
	reader = credentials.WithRedactor(reader, credentials.NewRedactor())
	q := store.BotKnowledgeRetentionUpdate{Identity: page.Metadata.Entries[0].Identity, ExpectedPolicyRevision: page.Metadata.Revision, Action: store.BotKnowledgeRetentionPin, Reason: "protect", Confirmed: true}
	if err := r.UpdateBotKnowledgeRetention(reader, l.BotID, q); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("reader wrote", err)
	}
	r.auth.check = func(context.Context, string) (string, error) { return "admin", nil }
	if err := r.UpdateBotKnowledgeRetention(reader, l.BotID, q); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("foreign admin wrote owner policy", err)
	}
	r.auth.check = func(context.Context, string) (string, error) { return "", store.ErrBotForbidden }
	if _, err := r.ListBotKnowledgeRetention(reader, l.BotID, store.BotKnowledgeRetentionQuery{Limit: 100}); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("revoked reader", err)
	}
}

func TestBotKnowledgeRestoreNoFit(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			p := restoreTestPublisher{r, physical}
			if err := p.PublishCommitted(c, l, prepared); err != nil {
				t.Fatal(err)
			}
			page, err := r.ListBotKnowledgeRetention(c, l.BotID, store.BotKnowledgeRetentionQuery{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			m := page.Metadata.Clone()
			for i := range m.Entries {
				m.Entries[i].Protection = append(m.Entries[i].Protection, store.BotKnowledgeProtectionPinned)
			}
			m.Revision++
			if err := r.SetBotKnowledgeRetention(c, l.BotID, page.Metadata.Revision, m); err != nil {
				t.Fatal(err)
			}
			before := store.BotKnowledgeDigest(physical)
			q := store.BotKnowledgeRetirementRestore{JournalID: page.Retired[0].JournalID, Identity: page.Retired[0].Identity, ExpectedPolicyRevision: m.Revision, Reason: "reviewed restore", Confirmed: true}
			c = credentials.WithRedactor(c, credentials.NewRedactor())
			result, err := r.RestoreBotKnowledgeRetirement(c, l.BotID, q, p)
			if err != nil || result == nil || !result.NeedsReview || result.State != store.BotKnowledgeExtractionHeld {
				t.Fatal(result, err)
			}
			if before != store.BotKnowledgeDigest(physical) {
				t.Fatal("capacity refusal changed physical tree")
			}
			after, err := r.ReadBotKnowledgeRetention(c, l.BotID)
			if err != nil || store.BotKnowledgeDigest(*after) != store.BotKnowledgeDigest(m) {
				t.Fatal("capacity refusal changed active metadata", err)
			}
		})
	}
}

func TestBotKnowledgeRestoreStaleNewerHead(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			p := restoreTestPublisher{r, physical}
			if err := p.PublishCommitted(c, l, prepared); err != nil {
				t.Fatal(err)
			}
			page, err := r.ListBotKnowledgeRetention(c, l.BotID, store.BotKnowledgeRetentionQuery{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			retired := page.Retired[0]
			q := store.BotKnowledgeRetirementRestore{JournalID: retired.JournalID, Identity: retired.Identity, ExpectedPolicyRevision: page.Metadata.Revision, Reason: "reviewed", Confirmed: true}
			c = credentials.WithRedactor(c, credentials.NewRedactor())
			if _, err := r.RestoreBotKnowledgeRetirement(c, l.BotID, q, p); err != nil {
				t.Fatal(err)
			}
			if err := r.db.Transaction(c, func(tx botDB) error {
				root, err := tx.GetBot(c, l.BotID)
				if err != nil {
					return err
				}
				input := prepared.Input.Clone()
				input.Outcome.Answer = "newer lesson"
				input.Source.OutcomeDigest = store.BotKnowledgeDigest(input.Outcome)
				decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "new lesson", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: q.Identity.Path, Content: "newer lesson", ExpectedDigest: q.Identity.Digest}}}
				v := knowledgeEnvelope{ActorID: root.Bot.OwnerID, RootFence: root.Fence, Record: store.BotKnowledgeExtraction{ID: uuid.New(), Input: input, State: store.BotKnowledgeExtractionCommitted, Revision: 3, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)}}
				if err := tx.(botKnowledgeDB).saveKnowledge(c, v, 0); err != nil {
					return err
				}
				return tx.(botKnowledgeDB).commitKnowledgeHeads(c, v.Record)
			}); err != nil {
				t.Fatal(err)
			}
			physical[q.Identity.Path] = store.BotKnowledgeFileSummary{Path: q.Identity.Path, Digest: skillSHA("newer lesson"), Summary: "newer lesson"}
			c = credentials.WithRedactor(c, credentials.NewRedactor())
			if _, err := r.RestoreBotKnowledgeRetirement(c, l.BotID, q, p); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("stale restore accepted", err)
			}
			if physical[q.Identity.Path].Summary != "newer lesson" {
				t.Fatal("newer head overwritten")
			}
		})
	}
}

func TestBotKnowledgeRestore(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			p := restoreTestPublisher{r, physical}
			if err := p.PublishCommitted(c, l, prepared); err != nil {
				t.Fatal(err)
			}
			page, err := r.ListBotKnowledgeRetention(c, l.BotID, store.BotKnowledgeRetentionQuery{Limit: 100})
			if err != nil || len(page.Retired) != 1 {
				t.Fatal("audit", err)
			}
			retired := page.Retired[0]
			q := store.BotKnowledgeRetirementRestore{JournalID: retired.JournalID, Identity: retired.Identity, ExpectedPolicyRevision: page.Metadata.Revision, Reason: "restore reviewed lesson", Confirmed: true}
			if _, err := r.RestoreBotKnowledgeRetirement(c, l.BotID, q, p); !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatal("missing safety", err)
			}
			c = credentials.WithRedactor(c, credentials.NewRedactor())
			cancelled := q
			cancelled.Confirmed = false
			if _, err := r.RestoreBotKnowledgeRetirement(c, l.BotID, cancelled, p); !errors.Is(err, store.ErrBotInvalid) {
				t.Fatal("cancel", err)
			}
			stale := q
			stale.ExpectedPolicyRevision++
			if _, err := r.RestoreBotKnowledgeRetirement(c, l.BotID, stale, p); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("stale", err)
			}
			result, err := r.RestoreBotKnowledgeRetirement(c, l.BotID, q, p)
			if err != nil || result.State != store.BotKnowledgeExtractionCommitted {
				t.Fatal("restore", result, err)
			}
			page, err = r.ListBotKnowledgeRetention(c, l.BotID, store.BotKnowledgeRetentionQuery{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, entry := range page.Metadata.Entries {
				if entry.Identity.Path == q.Identity.Path {
					for _, protection := range entry.Protection {
						if protection == store.BotKnowledgeProtectionPinned {
							found = true
						}
					}
				}
			}
			if !found {
				t.Fatal("restore not protected atomically")
			}
			var restored store.BotKnowledgeEntryIdentity
			for _, entry := range page.Metadata.Entries {
				if entry.Identity.Path == q.Identity.Path {
					restored = entry.Identity
				}
			}
			unpin := store.BotKnowledgeRetentionUpdate{Identity: restored, ExpectedPolicyRevision: page.Metadata.Revision, Action: store.BotKnowledgeRetentionUnpin, Reason: "release restored lesson", Confirmed: true}
			if err := r.UpdateBotKnowledgeRetention(c, l.BotID, unpin); err != nil {
				t.Fatal(err)
			}
			if err := r.db.Transaction(c, func(tx botDB) error { return carryKnowledgeHeadProtection(c, tx, l.BotID) }); err != nil {
				t.Fatal(err)
			}
			m, err := r.ReadBotKnowledgeRetention(c, l.BotID)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range m.Entries {
				if entry.Identity == restored {
					for _, p := range entry.Protection {
						if p == store.BotKnowledgeProtectionPinned {
							t.Fatal("unrelated publication repinned restored identity")
						}
					}
				}
			}
			if _, err := r.RestoreBotKnowledgeRetirement(c, l.BotID, q, p); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("duplicate overwrote head", err)
			}
		})
	}
}

func TestBotKnowledgeRetentionConflictReview(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			if err := (restoreTestPublisher{r, physical}).PublishCommitted(c, l, prepared); err != nil {
				t.Fatal(err)
			}
			m, err := r.ReadBotKnowledgeRetention(c, l.BotID)
			if err != nil {
				t.Fatal(err)
			}
			m.Entries[0].Protection = append(m.Entries[0].Protection, store.BotKnowledgeProtectionPinned, store.BotKnowledgeProtectionAmbiguous)
			m.Revision++
			if err := r.SetBotKnowledgeRetention(c, l.BotID, m.Revision-1, *m); err != nil {
				t.Fatal(err)
			}
			c = credentials.WithRedactor(c, credentials.NewRedactor())
			q := store.BotKnowledgeRetentionUpdate{Identity: m.Entries[0].Identity, ExpectedPolicyRevision: m.Revision, Action: store.BotKnowledgeRetentionReviewConflict, Reason: "owner reviewed ambiguity", Confirmed: true}
			if err := r.UpdateBotKnowledgeRetention(c, l.BotID, q); err != nil {
				t.Fatal(err)
			}
			got, err := r.ReadBotKnowledgeRetention(c, l.BotID)
			if err != nil {
				t.Fatal(err)
			}
			var entry store.BotKnowledgeRetentionEntry
			for _, e := range got.Entries {
				if e.Identity == q.Identity {
					entry = e
				}
			}
			if entry.ReviewedPolicy == nil || !entry.ReviewedPolicy.ConflictReviewed {
				t.Fatal("review not persisted")
			}
			pinned := false
			for _, p := range entry.Protection {
				if p == store.BotKnowledgeProtectionAmbiguous {
					t.Fatal("ambiguity not reviewed")
				}
				pinned = pinned || p == store.BotKnowledgeProtectionPinned
			}
			if !pinned {
				t.Fatal("review released owner pin")
			}
			page, err := r.ListBotKnowledgeRetention(c, l.BotID, store.BotKnowledgeRetentionQuery{Limit: 100})
			if err != nil || len(page.OwnerActions) != 1 {
				t.Fatal("missing immutable review audit", err)
			}
			first := page.OwnerActions[0]
			q.ExpectedPolicyRevision = got.Revision
			q.Action = store.BotKnowledgeRetentionUnpin
			q.Reason = "release reviewed pin"
			if err := r.UpdateBotKnowledgeRetention(c, l.BotID, q); err != nil {
				t.Fatal(err)
			}
			page, err = r.ListBotKnowledgeRetention(c, l.BotID, store.BotKnowledgeRetentionQuery{Limit: 100})
			if err != nil || len(page.OwnerActions) != 2 {
				t.Fatal("owner action history overwritten", err)
			}
			preserved := false
			for _, action := range page.OwnerActions {
				preserved = preserved || action == first
			}
			if !preserved {
				t.Fatal("original audit changed")
			}
			// Fresh terminal no-change owner journals must not become model work,
			// block the next causal extraction, or rewrite its paid source evidence.
			pending, err := r.ListPendingBotKnowledgeExtractions(c, l.BotID, store.BotKnowledgeExtractionPendingQuery{Now: r.clock().Add(time.Hour), WorkerID: "next-model", Page: store.BotPage{Limit: 100}})
			if err != nil || len(pending) != 0 {
				t.Fatal("owner action queued model work", pending, err)
			}
			if err := r.db.Transaction(c, func(tx botDB) error {
				root, err := tx.GetBot(c, l.BotID)
				if err != nil {
					return err
				}
				next := prepared.Clone()
				next.ID = uuid.New()
				next.Input.Source.Sequence = root.LastSequence + 1
				blocked, err := tx.(botKnowledgeDB).earlierKnowledgeUnsettled(c, next)
				if err != nil {
					return err
				}
				if blocked {
					return errors.New("owner action blocked next model extraction")
				}
				history, err := tx.(botKnowledgeDB).readKnowledge(c, l.BotID, prepared.ID)
				if err != nil {
					return err
				}
				if store.BotKnowledgeDigest(history.Record.Input) != store.BotKnowledgeDigest(prepared.Input) || history.Record.DecisionDigest != prepared.DecisionDigest {
					return errors.New("owner action rewrote model evidence")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.UpdateBotKnowledgeRetention(c, l.BotID, q); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("stale review", err)
			}
		})
	}
}

func TestBotKnowledgeRetentionReasonSafety(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			if err := (restoreTestPublisher{r, physical}).PublishCommitted(c, l, prepared); err != nil {
				t.Fatal(err)
			}
			m, err := r.ReadBotKnowledgeRetention(c, l.BotID)
			if err != nil {
				t.Fatal(err)
			}
			q := store.BotKnowledgeRetentionUpdate{Identity: m.Entries[0].Identity, ExpectedPolicyRevision: m.Revision, Action: store.BotKnowledgeRetentionPin, Reason: "reviewed", Confirmed: true}
			if err := r.UpdateBotKnowledgeRetention(c, l.BotID, q); !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatal("missing safety context accepted")
			}
			redactor := credentials.NewRedactor()
			secret := uuid.NewString() + uuid.NewString()
			redactor.AddSecret("review-test", secret)
			q.Reason = "review " + secret
			if err := r.UpdateBotKnowledgeRetention(credentials.WithRedactor(c, redactor), l.BotID, q); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("credential review accepted")
			}
			got, err := r.ReadBotKnowledgeRetention(c, l.BotID)
			if err != nil || got.Revision != m.Revision {
				t.Fatal("unsafe review persisted")
			}
		})
	}
}

func TestBotKnowledgeRetentionReview(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, _ := knowledgeStorageFixture(t, scope)
			id := input.Source.BotID
			page, err := r.ListBotKnowledgeRetention(c, id, store.BotKnowledgeRetentionQuery{Limit: 1})
			if err != nil || len(page.Metadata.Entries) != 0 || len(page.Retired) != 0 || page.Next != nil {
				t.Fatal("empty read", err)
			}
			root, _ := r.db.GetBot(c, id)
			if _, ok := root.Metadata[botKnowledgeRetentionMetadataKey]; ok {
				t.Fatal("GET wrote default")
			}
			if _, err := r.ListBotKnowledgeRetention(context.Background(), id, store.BotKnowledgeRetentionQuery{Limit: 1}); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("anonymous", err)
			}
			c = credentials.WithRedactor(c, credentials.NewRedactor())
			q := store.BotKnowledgeRetentionUpdate{Identity: store.BotKnowledgeEntryIdentity{Path: "knowledge/a.md", Digest: skillSHA("a"), ExtractionID: uuid.New(), Revision: 1}, ExpectedPolicyRevision: 1, Action: store.BotKnowledgeRetentionPin, Reason: "protect", Confirmed: true}
			if err := r.UpdateBotKnowledgeRetention(c, id, q); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("foreign identity", err)
			}
			q.Confirmed = false
			if err := r.UpdateBotKnowledgeRetention(c, id, q); !errors.Is(err, store.ErrBotInvalid) {
				t.Fatal("cancelled review", err)
			}
		})
	}
}

func TestBotKnowledgeRetentionOwnerScope(t *testing.T) {
	for _, text := range []any{`null`, `{}`, `{"policy":{"max_entries":1}}`, `{"version":99}`, `{"version":1,"revision":1,"policy":{"version":1,"name":"conservative_v1","max_entries":64,"max_bytes":1048576},"entries":[],"unknown":true}`, 7} {
		if _, err := decodeKnowledgeRetention(&botStoredRecord{Metadata: map[string]any{botKnowledgeRetentionMetadataKey: text}}); !errors.Is(err, store.ErrBotInvalid) {
			t.Fatal("malformed root retention accepted", err)
		}
	}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, _ := knowledgeStorageFixture(t, scope)
			id := input.Source.BotID
			m, err := r.ReadBotKnowledgeRetention(c, id)
			if err != nil || m.Revision != 1 || m.Policy != store.DefaultBotKnowledgeRetentionPolicy() {
				t.Fatal("defaults", err)
			}
			root, _ := r.db.GetBot(c, id)
			if _, exists := root.Metadata[botKnowledgeRetentionMetadataKey]; exists {
				t.Fatal("read wrote defaults")
			}
			m.Revision++
			if err := r.SetBotKnowledgeRetention(c, id, 1, *m); err != nil {
				t.Fatal(err)
			}
			got, err := r.ReadBotKnowledgeRetention(c, id)
			if err != nil || got.Revision != 2 {
				t.Fatal("persisted metadata", err)
			}
			if err := r.SetBotKnowledgeRetention(c, id, 1, *m); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("stale CAS", err)
			}
			if _, err := r.ReadBotKnowledgeRetention(context.Background(), id); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("unauthorized read", err)
			}
			m.Revision = 3
			if err := r.SetBotKnowledgeRetention(context.Background(), id, 2, *m); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("unauthorized write", err)
			}
			if _, err := r.ReadBotKnowledgeRetention(c, uuid.New()); !errors.Is(err, store.ErrBotNotFound) {
				t.Fatal("foreign bot", err)
			}
			m.Entries = []store.BotKnowledgeRetentionEntry{{Identity: store.BotKnowledgeEntryIdentity{Path: "knowledge/foreign.md", Digest: skillSHA("fact"), ExtractionID: uuid.New(), Revision: 1}}}
			if err := r.SetBotKnowledgeRetention(c, id, 2, *m); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("foreign identity", err)
			}
			m.Entries = nil
			cancelled, cancel := context.WithCancel(c)
			cancel()
			if err := r.SetBotKnowledgeRetention(cancelled, id, 2, *m); !errors.Is(err, context.Canceled) {
				t.Fatal("cancelled write", err)
			}
			oldCheck := r.auth.check
			r.auth.check = func(context.Context, string) (string, error) { return "", store.ErrBotForbidden }
			if err := r.SetBotKnowledgeRetention(c, id, 2, *m); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("revoked write", err)
			}
			r.auth.check = oldCheck
			// Both scoped stores write JSON through the transaction-bound adapter; rollback
			// must not leak metadata and must preserve unrelated root coordination.
			sentinel := errors.New("rollback")
			err = r.db.Transaction(c, func(tx botDB) error {
				root, err := tx.GetBot(c, id)
				if err != nil {
					return err
				}
				data := map[string]any{}
				for k, v := range root.Metadata {
					data[k] = v
				}
				data[botKnowledgeRetentionMetadataKey] = `{"version":99}`
				if err := tx.(botKnowledgeRetentionDB).writeKnowledgeRetention(c, *root, data); err != nil {
					return err
				}
				return sentinel
			})
			if !errors.Is(err, sentinel) {
				t.Fatal(err)
			}
			if got, err := r.ReadBotKnowledgeRetention(c, id); err != nil || got.Revision != 2 {
				t.Fatal("rollback leaked", err)
			}
		})
	}
}

func TestBotKnowledgeRetentionLegacyPublicationRejectsPlan(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, _ := knowledgeStorageFixture(t, scope)
			record, err := r.EnqueueBotKnowledgeExtraction(c, input)
			if err != nil {
				t.Fatal(err)
			}
			l, err := r.ClaimBotKnowledgeExtraction(c, input.Source, "publisher", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			begun, _, err := r.BeginBotKnowledgeExtraction(c, l, record.Revision)
			if err != nil {
				t.Fatal(err)
			}
			d := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "lesson", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: "knowledge/new.md", Content: "new"}}}
			prepared, err := r.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionPrepared, Decision: &d, DecisionDigest: store.BotKnowledgeDigest(d)})
			if err != nil {
				t.Fatal(err)
			}
			err = r.db.Transaction(c, func(tx botDB) error {
				v, err := tx.(botKnowledgeDB).readKnowledge(c, input.Source.BotID, record.ID)
				if err != nil {
					return err
				}
				p := store.BotKnowledgePublicationPlan{Version: 1, Policy: store.DefaultBotKnowledgeRetentionPolicy(), DecisionDigest: v.Record.DecisionDigest, Retirements: []store.BotKnowledgePlannedRetirement{}}
				v.Record.PublicationPlan, v.Record.PublicationPlanDigest = &p, store.BotKnowledgeDigest(p)
				return tx.(botKnowledgeDB).saveKnowledge(c, *v, v.Record.Revision)
			})
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			err = PublishBotKnowledgeExtraction(c, r, l, prepared.Revision, func(context.Context, store.BotKnowledgeExtraction, func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
				calls++
				return nil, nil
			}, func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
				calls++
				return nil
			})
			if !errors.Is(err, store.ErrBotUnsupported) || calls != 0 {
				t.Fatal("legacy publisher ignored plan", err, calls)
			}
			if _, err := r.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: prepared.Revision, From: prepared.State, To: store.BotKnowledgeExtractionFilesReady}); !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatal("legacy transition ignored plan", err)
			}
		})
	}
}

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
			// Physical readback accounts for all content, including unheaded files,
			// but path/digest metadata does not consume the 1 MiB content budget.
			boundaryFiles := append([]store.BotKnowledgeFileSummary{}, files[:2]...)
			boundaryFiles[1].Summary = strings.Repeat("x", store.BotKnowledgeRecallMaxSnapshotBytes-len(boundaryFiles[0].Summary))
			boundaryFiles[1].Digest = skillSHA(boundaryFiles[1].Summary)
			boundarySnapshot := func(context.Context) ([]store.BotKnowledgeFileSummary, error) { return boundaryFiles, nil }
			got, err = ReadCommittedBotKnowledge(c, r, input.Source.BotID, boundarySnapshot)
			if err != nil || len(got.Files) != 1 || got.Files[0].Content != decision.Proposals[0].Content {
				t.Fatalf("exact physical content boundary rejected: %v", err)
			}
			boundaryFiles[1].Summary += "x"
			boundaryFiles[1].Digest = skillSHA(boundaryFiles[1].Summary)
			if _, err = ReadCommittedBotKnowledge(c, r, input.Source.BotID, boundarySnapshot); !errors.Is(err, store.ErrBotKnowledgeRecallTooLarge) {
				t.Fatalf("physical content +1 accepted: %v", err)
			}
			boundaryFiles[1].Summary = strings.TrimSuffix(boundaryFiles[1].Summary, "x")
			boundaryFiles[1].Digest = strings.Repeat("a", store.BotKnowledgeRecallMaxEnvelopeBytes-len(boundaryFiles[0].Path)-len(boundaryFiles[0].Digest)-len(boundaryFiles[1].Path)-store.BotKnowledgeRecallMaxSnapshotBytes)
			if _, err = ReadCommittedBotKnowledge(c, r, input.Source.BotID, boundarySnapshot); err != nil {
				t.Fatalf("exact physical envelope boundary rejected: %v", err)
			}
			boundaryFiles[1].Digest += "a"
			if _, err = ReadCommittedBotKnowledge(c, r, input.Source.BotID, boundarySnapshot); !errors.Is(err, store.ErrBotKnowledgeRecallTooLarge) {
				t.Fatalf("physical envelope +1 accepted: %v", err)
			}
			metadata, err := r.ReadBotKnowledgeRetention(c, input.Source.BotID)
			if err != nil || len(metadata.Entries) != 1 || metadata.Entries[0].Identity.ExtractionID != prepared.ID || metadata.Entries[0].Protection[0] != store.BotKnowledgeProtectionPreference {
				t.Fatal("committed head defaults", err)
			}
			metadata.Entries[0].Protection = append(metadata.Entries[0].Protection, store.BotKnowledgeProtectionPinned)
			metadata.Entries[0].SuccessfulUses = 3
			metadata.Revision++
			if err := r.SetBotKnowledgeRetention(c, input.Source.BotID, metadata.Revision-1, *metadata); err != nil {
				t.Fatal(err)
			}
			metadataRead, err := r.ReadBotKnowledgeRetention(c, input.Source.BotID)
			if err != nil || metadataRead.Entries[0].SuccessfulUses != 3 || len(metadataRead.Entries[0].Protection) != 2 {
				t.Fatal("scoped entry persistence", err)
			}
			metadata.Entries[0].Identity.Revision++
			metadata.Revision++
			if err := r.SetBotKnowledgeRetention(c, input.Source.BotID, metadata.Revision-1, *metadata); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("stale entry identity", err)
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

func rotationPublicationFixture(t *testing.T, scope store.BotScope, protected bool) (*botRepository, context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, map[string]store.BotKnowledgeFileSummary) {
	t.Helper()
	r, c, input, _ := knowledgeStorageFixture(t, scope)
	physical := map[string]store.BotKnowledgeFileSummary{}
	old := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "older derived lessons"}
	for i := 0; i < 64; i++ {
		path := fmt.Sprintf("knowledge/%03d.md", i)
		kind := store.BotKnowledgeProposalKnowledge
		if protected {
			path = fmt.Sprintf("preferences/%03d.md", i)
			kind = store.BotKnowledgeProposalPreference
		}
		content := fmt.Sprintf("lesson %03d", i)
		old.Proposals = append(old.Proposals, store.BotKnowledgeProposal{Kind: kind, Path: path, Content: content})
		physical[path] = store.BotKnowledgeFileSummary{Path: path, Digest: skillSHA(content), Summary: content}
	}
	oldInput := input.Clone()
	oldInput.Source.Sequence--
	oldInput.Outcome.Answer = "old lessons"
	oldInput.Source.OutcomeDigest = store.BotKnowledgeDigest(oldInput.Outcome)
	v := knowledgeEnvelope{Record: store.BotKnowledgeExtraction{ID: uuid.New(), Input: oldInput, State: store.BotKnowledgeExtractionCommitted, Revision: 3, Decision: &old, DecisionDigest: store.BotKnowledgeDigest(old)}}
	root, err := r.db.GetBot(c, input.Source.BotID)
	if err != nil {
		t.Fatal(err)
	}
	v.ActorID = root.Bot.OwnerID
	v.RootFence = root.Fence
	if err := r.db.Transaction(c, func(tx botDB) error {
		// Each model decision is bounded to 32 proposals. Capacity comes from
		// two historical decisions, not an invalid oversized model response.
		for start := 0; start < len(old.Proposals); start += 32 {
			chunk := old
			chunk.Proposals = old.Proposals[start : start+32]
			journal := v
			journal.Record.ID = uuid.New()
			journal.Record.Input = oldInput.Clone()
			journal.Record.Input.Outcome.Answer = fmt.Sprintf("old lessons batch %d", start)
			journal.Record.Input.Source.OutcomeDigest = store.BotKnowledgeDigest(journal.Record.Input.Outcome)
			journal.Record.Decision = &chunk
			journal.Record.DecisionDigest = store.BotKnowledgeDigest(chunk)
			if err := tx.(botKnowledgeDB).saveKnowledge(c, journal, 0); err != nil {
				return err
			}
			if err := tx.(botKnowledgeDB).commitKnowledgeHeads(c, journal.Record); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	record, err := r.EnqueueBotKnowledgeExtraction(c, input)
	if err != nil {
		t.Fatal("rotation enqueue", err)
	}
	lease, err := r.ClaimBotKnowledgeExtraction(c, input.Source, "rotation", time.Minute)
	if err != nil {
		t.Fatal("rotation claim", err)
	}
	begun, _, err := r.BeginBotKnowledgeExtraction(c, lease, record.Revision)
	if err != nil {
		t.Fatal("rotation begin", err)
	}
	decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "new lesson", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: "knowledge/new.md", Content: "new lesson"}}}
	prepared, err := r.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: lease, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionPrepared, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)})
	if err != nil {
		t.Fatal("rotation prepare", err)
	}
	c = WithBotKnowledgeRotationSnapshot(c, func(context.Context) ([]store.BotKnowledgeFileSummary, error) {
		out := []store.BotKnowledgeFileSummary{}
		for _, file := range physical {
			out = append(out, file)
		}
		return out, nil
	})
	return r, c, lease, *prepared, physical
}

func rotationTestPublish(physical map[string]store.BotKnowledgeFileSummary, captured *store.BotKnowledgeExtraction) func(context.Context, store.BotKnowledgeExtraction, func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
	return func(c context.Context, record store.BotKnowledgeExtraction, check func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
		if err := record.ValidateRotationPublication(); err != nil {
			return nil, err
		}
		if err := check(c); err != nil {
			return nil, err
		}
		*captured = record.Clone()
		fresh := map[string]store.BotKnowledgeFileSummary{}
		for path, file := range physical {
			fresh[path] = file
		}
		for _, retirement := range record.PublicationPlan.Retirements {
			delete(fresh, retirement.Identity.Path)
		}
		readback := []store.BotKnowledgeFileReadback{}
		for _, proposal := range record.Decision.Proposals {
			file := store.BotKnowledgeFileSummary{Path: proposal.Path, Digest: skillSHA(proposal.Content), Summary: proposal.Content}
			fresh[file.Path] = file
			readback = append(readback, store.BotKnowledgeFileReadback{Path: file.Path, Digest: file.Digest})
		}
		for path := range physical {
			delete(physical, path)
		}
		for path, file := range fresh {
			physical[path] = file
		}
		return readback, nil
	}
}

func TestBotKnowledgeRotationFreshAuthority(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		for _, mode := range []string{"policy", "head", "cancel", "revoked", "transient", "quota", "active"} {
			t.Run(string(scope)+"/"+mode, func(t *testing.T) {
				r, c, l, prepared, _ := rotationPublicationFixture(t, scope, false)
				calls := 0
				failure := errors.New("deferred transport")
				err := PublishBotKnowledgeExtraction(c, r, l, prepared.Revision, func(context.Context, store.BotKnowledgeExtraction, func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
					calls++
					return nil, failure
				}, func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
					return nil
				})
				if !errors.Is(err, failure) {
					t.Fatal(err)
				}
				saved, err := r.ReadBotKnowledgeExtraction(c, prepared.Input.Source)
				if err != nil || saved.PublicationPlan == nil {
					t.Fatal(err)
				}
				switch mode {
				case "policy":
					metadata, err := r.ReadBotKnowledgeRetention(c, l.BotID)
					if err != nil {
						t.Fatal(err)
					}
					metadata.Revision++
					metadata.Entries[0].Protection = append(metadata.Entries[0].Protection, store.BotKnowledgeProtectionPinned)
					if err := r.SetBotKnowledgeRetention(c, l.BotID, metadata.Revision-1, *metadata); !errors.Is(err, store.ErrBotConflict) {
						t.Fatal("changed protection after immutable planning", err)
					}
					// Simulate out-of-band stale metadata to retain the dispatch guard check.
					if err := r.db.Transaction(c, func(tx botDB) error {
						root, err := tx.GetBot(c, l.BotID)
						if err != nil {
							return err
						}
						raw, err := json.Marshal(metadata)
						if err != nil {
							return err
						}
						root.Metadata[botKnowledgeRetentionMetadataKey] = string(raw)
						return tx.(botKnowledgeRetentionDB).writeKnowledgeRetention(c, *root, root.Metadata)
					}); err != nil {
						t.Fatal(err)
					}
				case "head":
					switch db := r.db.(type) {
					case personalBotDB:
						err = db.client.BotKnowledgeFileHead.Update().AddRevision(1).Exec(c)
					case teamBotDB:
						err = db.client.BotKnowledgeFileHead.Update().AddRevision(1).Exec(c)
					}
					if err != nil {
						t.Fatal(err)
					}
				case "cancel":
					var cancel context.CancelFunc
					c, cancel = context.WithCancel(c)
					cancel()
				case "revoked":
					r.auth.check = func(context.Context, string) (string, error) { return "", store.ErrBotForbidden }
				case "active":
					active := uuid.New()
					switch db := r.db.(type) {
					case personalBotDB:
						err = db.client.Bot.UpdateOneID(l.BotID).SetActiveRunID(active).Exec(c)
					case teamBotDB:
						err = db.client.Bot.UpdateOneID(l.BotID).SetActiveRunID(active).Exec(c)
					}
					if err != nil {
						t.Fatal(err)
					}
				case "quota":
					failure = store.ErrBotKnowledgeQuota
				}
				calls = 0
				err = PublishBotKnowledgeExtraction(c, r, l, saved.Revision, func(context.Context, store.BotKnowledgeExtraction, func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
					calls++
					return nil, failure
				}, func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
					return nil
				})
				if err == nil {
					t.Fatal("accepted stale authority")
				}
				if mode != "transient" && mode != "quota" && calls != 0 {
					t.Fatal("dispatched stale plan")
				}
				if mode == "transient" || mode == "quota" {
					got, e := r.ReadBotKnowledgeExtraction(c, prepared.Input.Source)
					if e != nil || got.PublicationPlanDigest != saved.PublicationPlanDigest {
						t.Fatal("lost immutable plan", e)
					}
					if mode == "transient" && got.State != store.BotKnowledgeExtractionPrepared || mode == "quota" && (got.State != store.BotKnowledgeExtractionHeld || got.HoldReason != string(store.BotKnowledgeCapacityQuota)) {
						t.Fatal(got.State, got.HoldReason)
					}
				}
			})
		}
	}
}

func TestBotKnowledgeRotationPublicationCAS(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			var published store.BotKnowledgeExtraction
			if err := PublishBotKnowledgeExtraction(c, r, l, prepared.Revision, rotationTestPublish(physical, &published), func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(published.PublicationPlan.Retirements) != 1 || len(physical) != 64 {
				t.Fatal("not rotated", published.PublicationPlan)
			}
			heads, err := r.db.(botKnowledgeRecallDB).readKnowledgeRecallHeads(c, l.BotID)
			if err != nil || len(heads) != 64 {
				t.Fatal(err, len(heads))
			}
			for _, head := range heads {
				if head.Path == published.PublicationPlan.Retirements[0].Identity.Path {
					t.Fatal("retired SQL head survived")
				}
			}
			got, err := r.ReadBotKnowledgeExtraction(c, prepared.Input.Source)
			if err != nil || got.State != store.BotKnowledgeExtractionCommitted || got.PublicationPlanDigest != published.PublicationPlanDigest {
				t.Fatal(err, got)
			}
		})
	}
}

// Fail at the SQL commit boundary after the callback has written both retired
// and incoming heads. The underlying transaction must roll all of them back.
type rotationCommitFailureDB struct {
	botDB
	transactions int
	failure      error
}

func (d *rotationCommitFailureDB) Transaction(c context.Context, f func(botDB) error) error {
	d.transactions++
	return d.botDB.Transaction(c, func(tx botDB) error {
		if err := f(tx); err != nil {
			return err
		}
		if d.transactions == 2 {
			return d.failure
		}
		return nil
	})
}

func TestBotKnowledgeRotationPhysicalCommitSQLRollback(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			var published store.BotKnowledgeExtraction
			failure := errors.New("SQL transaction failed after physical commit")
			baseDB := r.db
			r.db = &rotationCommitFailureDB{botDB: baseDB, failure: failure}
			err := PublishBotKnowledgeExtraction(c, r, l, prepared.Revision, rotationTestPublish(physical, &published), func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
				return nil
			})
			r.db = baseDB
			if !errors.Is(err, failure) {
				t.Fatal(err)
			}
			got, err := r.ReadBotKnowledgeExtraction(c, prepared.Input.Source)
			if err != nil || got.State != store.BotKnowledgeExtractionPrepared || got.PublicationPlanDigest != published.PublicationPlanDigest || got.Revision != prepared.Revision+1 {
				t.Fatal("plan not independently durable", err, got)
			}
			heads, err := r.db.(botKnowledgeRecallDB).readKnowledgeRecallHeads(c, l.BotID)
			if err != nil || len(heads) != 64 {
				t.Fatal("SQL rollback lost old heads", err)
			}
			retiredPresent := false
			for _, head := range heads {
				if head.Path == "knowledge/new.md" {
					t.Fatal("incoming head escaped rollback")
				}
				if head.Path == published.PublicationPlan.Retirements[0].Identity.Path {
					retiredPresent = true
				}
			}
			if !retiredPresent {
				t.Fatal("retirement escaped rollback")
			}
			if _, err := ReadCommittedBotKnowledge(c, r, l.BotID, func(context.Context) ([]store.BotKnowledgeFileSummary, error) {
				out := []store.BotKnowledgeFileSummary{}
				for _, file := range physical {
					out = append(out, file)
				}
				return out, nil
			}); !errors.Is(err, store.ErrBotKnowledgeRecallInconsistent) {
				t.Fatal("inconsistent physical bytes recalled", err)
			}
			metadata, err := r.ReadBotKnowledgeRetention(c, l.BotID)
			if err != nil {
				t.Fatal(err)
			}
			metadata.Revision++
			metadata.Entries[0].Protection = append(metadata.Entries[0].Protection, store.BotKnowledgeProtectionPinned)
			if err := r.SetBotKnowledgeRetention(c, l.BotID, metadata.Revision-1, *metadata); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("policy update stranded durable recovery", err)
			}
			snapshots := 0
			retryContext := WithBotKnowledgeRotationSnapshot(c, func(context.Context) ([]store.BotKnowledgeFileSummary, error) {
				snapshots++
				return nil, errors.New("must not replan")
			})
			err = PublishBotKnowledgeExtraction(retryContext, r, l, got.Revision, func(c context.Context, current store.BotKnowledgeExtraction, check func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
				if current.PublicationPlanDigest != published.PublicationPlanDigest {
					return nil, store.ErrBotConflict
				}
				if err := check(c); err != nil {
					return nil, err
				}
				return []store.BotKnowledgeFileReadback{{Path: "knowledge/new.md", Digest: skillSHA("new lesson")}}, nil
			}, func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
				return nil
			})
			if err != nil || snapshots != 0 {
				t.Fatal("recovery replayed planner", err, snapshots)
			}
			projection, err := ReadCommittedBotKnowledge(c, r, l.BotID, func(context.Context) ([]store.BotKnowledgeFileSummary, error) {
				files := []store.BotKnowledgeFileSummary{}
				for _, file := range physical {
					files = append(files, file)
				}
				return files, nil
			})
			if err != nil || len(projection.Files) != 64 {
				t.Fatal("recovery did not restore consistent recall", err)
			}
			for _, file := range projection.Files {
				if file.Path == published.PublicationPlan.Retirements[0].Identity.Path {
					t.Fatal("recovered retired head")
				}
			}
			committed, err := r.ReadBotKnowledgeExtraction(c, prepared.Input.Source)
			if err != nil || committed.State != store.BotKnowledgeExtractionCommitted || committed.PublicationPlanDigest != published.PublicationPlanDigest {
				t.Fatal("recovery lost saved plan", err)
			}
		})
	}
}

func TestBotKnowledgeRotationFirstPublicationRollback(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			switch db := r.db.(type) {
			case personalBotDB:
				if _, err := db.client.BotKnowledgeFileHead.Delete().Exec(c); err != nil {
					t.Fatal(err)
				}
			case teamBotDB:
				if _, err := db.client.BotKnowledgeFileHead.Delete().Exec(c); err != nil {
					t.Fatal(err)
				}
			}
			clear(physical)
			base := r.db
			failure := errors.New("first publication SQL rollback")
			r.db = &rotationCommitFailureDB{botDB: base, failure: failure}
			var published store.BotKnowledgeExtraction
			err := PublishBotKnowledgeExtraction(c, r, l, prepared.Revision, rotationTestPublish(physical, &published), func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
				return nil
			})
			r.db = base
			if !errors.Is(err, failure) {
				t.Fatal(err)
			}
			snapshot := func(context.Context) ([]store.BotKnowledgeFileSummary, error) {
				out := []store.BotKnowledgeFileSummary{}
				for _, f := range physical {
					out = append(out, f)
				}
				return out, nil
			}
			if _, err := ReadCommittedBotKnowledge(c, r, l.BotID, snapshot); !errors.Is(err, store.ErrBotKnowledgeRecallInconsistent) {
				t.Fatal("uncommitted first publication reported as empty", err)
			}
			got, err := r.ReadBotKnowledgeExtraction(c, prepared.Input.Source)
			if err != nil {
				t.Fatal(err)
			}
			if err := PublishBotKnowledgeExtraction(c, r, l, got.Revision, rotationTestPublish(physical, &published), func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			projection, err := ReadCommittedBotKnowledge(c, r, l.BotID, snapshot)
			if err != nil || len(projection.Files) != 1 {
				t.Fatal(err, projection)
			}
		})
	}
}

func TestBotKnowledgeRotationDecisionReferences(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			for _, channel := range []string{"inventory", "owner", "conversation", "answer", "failure", "review", "tool_arguments", "tool_result", "tool_failure", "reason", "content", "omitted_source"} {
				t.Run(channel, func(t *testing.T) {
					err := r.db.Transaction(c, func(tx botDB) error {
						v, err := tx.(botKnowledgeDB).readKnowledge(c, l.BotID, prepared.ID)
						if err != nil {
							return err
						}
						v.Record = v.Record.Clone()
						files := []store.BotKnowledgeFileSummary{}
						for _, file := range physical {
							files = append(files, file)
						}
						v.Record.Input.PriorFiles = files
						path := "knowledge/000.md"
						reference := "Keep using `" + path + "`."
						switch channel {
						case "owner", "omitted_source":
							v.Record.Input.OwnerMessage = reference
						case "conversation":
							v.Record.Input.Conversation = reference
						case "answer":
							v.Record.Input.Outcome.Answer = reference
						case "failure":
							v.Record.Input.Outcome.Failure = reference
						case "review":
							v.Record.Input.Outcome.Review = reference
						case "tool_arguments", "tool_result", "tool_failure":
							tool := store.BotKnowledgeToolEvidence{ID: "ref", Name: "read"}
							if channel == "tool_arguments" {
								tool.Arguments = reference
							}
							if channel == "tool_result" {
								tool.Result = reference
							}
							if channel == "tool_failure" {
								tool.Failure = reference
							}
							v.Record.Input.Outcome.Tools = []store.BotKnowledgeToolEvidence{tool}
						case "reason":
							v.Record.Decision.Reason = reference
						case "content":
							v.Record.Decision.Proposals[0].Content = reference
						}
						v.Record.Input.Source.OutcomeDigest = store.BotKnowledgeDigest(v.Record.Input.Outcome)
						preparedInput := v.Record.Input.Clone()
						if channel == "omitted_source" {
							preparedInput.OwnerMessage = "selected owner evidence"
						}
						v.Record.PreparedInput = &preparedInput
						v.Record.PreparedInputDigest = store.BotKnowledgeDigest(preparedInput)
						v.Record.DecisionDigest = store.BotKnowledgeDigest(v.Record.Decision)
						before := store.BotKnowledgeDigest(v.Record)
						in, err := r.knowledgeRotationInput(c, tx, v, func(context.Context) ([]store.BotKnowledgeFileSummary, error) { return files, nil })
						if err != nil {
							return err
						}
						if before != store.BotKnowledgeDigest(v.Record) {
							t.Fatal("reference selection mutated immutable digests")
						}
						wantRefs := 1
						if channel == "inventory" {
							wantRefs = 0
						}
						if len(in.References) != wantRefs {
							t.Fatalf("%s: references=%d, want %d", channel, len(in.References), wantRefs)
						}
						if wantRefs == 1 && (in.References[0].Path != path || in.References[0].Digest != physical[path].Digest) {
							t.Fatal("not exact current identity", in.References)
						}
						planned, err := store.PlanBotKnowledgeRotation(in)
						if err != nil {
							return err
						}
						if len(planned.Plan.Retirements) != 1 {
							t.Fatal("quota pressure did not rotate", planned.Plan)
						}
						retired := planned.Plan.Retirements[0].Identity.Path
						if channel == "inventory" && retired != path {
							t.Fatal("inventory blocked deterministic oldest retirement", retired)
						}
						if channel != "inventory" && retired == path {
							t.Fatal("explicitly referenced path retired")
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

func TestBotKnowledgeRotationReplacementPreservesPin(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, physical := rotationPublicationFixture(t, scope, false)
			metadata, err := r.ReadBotKnowledgeRetention(c, l.BotID)
			if err != nil {
				t.Fatal(err)
			}
			metadata.Revision++
			metadata.Entries[0].Protection = append(metadata.Entries[0].Protection, store.BotKnowledgeProtectionPinned)
			old := metadata.Entries[0].Identity
			if err := r.SetBotKnowledgeRetention(c, l.BotID, metadata.Revision-1, *metadata); err != nil {
				t.Fatal(err)
			}
			decision := *prepared.Decision
			decision.Proposals = []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: old.Path, ExpectedDigest: old.Digest, Content: "corrected lesson"}}
			if err := r.db.Transaction(c, func(tx botDB) error {
				v, e := tx.(botKnowledgeDB).readKnowledge(c, l.BotID, l.ExtractionID)
				if e != nil {
					return e
				}
				v.Record.Decision = &decision
				v.Record.DecisionDigest = store.BotKnowledgeDigest(decision)
				return tx.(botKnowledgeDB).saveKnowledge(c, *v, v.Record.Revision)
			}); err != nil {
				t.Fatal(err)
			}
			var published store.BotKnowledgeExtraction
			if err := PublishBotKnowledgeExtraction(c, r, l, prepared.Revision, rotationTestPublish(physical, &published), func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			metadata, err = r.ReadBotKnowledgeRetention(c, l.BotID)
			if err != nil {
				t.Fatal(err)
			}
			pinned := false
			for _, entry := range metadata.Entries {
				if entry.Identity.Path == old.Path {
					for _, p := range entry.Protection {
						if p == store.BotKnowledgeProtectionPinned {
							pinned = true
						}
					}
					if entry.Identity.Digest != skillSHA("corrected lesson") {
						t.Fatal(entry)
					}
				}
			}
			if !pinned {
				t.Fatal("same-path correction lost owner pin")
			}
			if metadata.Revision != published.PublicationPlan.PolicyRevision {
				t.Fatal("head replacement changed policy revision")
			}
			if err := r.db.Transaction(c, func(tx botDB) error {
				v, err := tx.(botKnowledgeDB).readKnowledge(c, l.BotID, l.ExtractionID)
				if err != nil {
					return err
				}
				v.Record.ID = uuid.New()
				v.Record.Input.Source.Sequence++
				d := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "next lesson", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: "knowledge/next.md", Content: "next lesson"}}}
				v.Record.Decision = &d
				in, err := r.knowledgeRotationInput(c, tx, v, func(context.Context) ([]store.BotKnowledgeFileSummary, error) {
					files := []store.BotKnowledgeFileSummary{}
					for _, f := range physical {
						files = append(files, f)
					}
					return files, nil
				})
				if err != nil {
					return err
				}
				planned, err := store.PlanBotKnowledgeRotation(in)
				if err != nil {
					return err
				}
				for _, retired := range planned.Plan.Retirements {
					if retired.Identity.Path == old.Path {
						t.Fatal("capacity evicted corrected pinned path")
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBotKnowledgeRotationQuotaDoesNotBlockLaterCorrection(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, l, prepared, _ := rotationPublicationFixture(t, scope, true)
			calls := 0
			err := PublishBotKnowledgeExtraction(c, r, l, prepared.Revision, func(context.Context, store.BotKnowledgeExtraction, func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
				calls++
				return nil, nil
			}, func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
				return nil
			})
			if !errors.Is(err, store.ErrBotKnowledgeNoSafeRotation) || calls != 0 {
				t.Fatal(err, calls)
			}
			got, err := r.ReadBotKnowledgeExtraction(c, prepared.Input.Source)
			if err != nil || got.State != store.BotKnowledgeExtractionHeld || got.HoldReason != string(store.BotKnowledgeCapacityNoSafeRotation) {
				t.Fatal(err, got)
			}
			pending, err := r.ListPendingBotKnowledgeExtractions(c, l.BotID, store.BotKnowledgeExtractionPendingQuery{Now: r.clock().Add(time.Hour), WorkerID: "restart", Page: store.BotPage{Limit: 10}})
			if err != nil || len(pending) != 0 {
				t.Fatal("Held replayed", err, pending)
			}
			later := prepared.Clone()
			later.ID = uuid.New()
			later.Input.Source.Sequence++
			err = r.db.Transaction(c, func(tx botDB) error {
				blocked, err := tx.(botKnowledgeDB).earlierKnowledgeUnsettled(c, later)
				if err != nil {
					return err
				}
				if blocked {
					return store.ErrBotConflict
				}
				return nil
			})
			if err != nil {
				t.Fatal("terminal capacity still blocks causal correction", err)
			}
		})
	}
}
