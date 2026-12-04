package launcher

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"io"
	"testing"
	"time"
)

type managerRetentionStore struct {
	store.BotStore
	owner *store.Bot
	calls int
}

func (s *managerRetentionStore) Get(context.Context, store.BotID) (*store.Bot, error) {
	s.calls++
	return s.owner, nil
}
func TestBotKnowledgeRetentionManagerForwardingGuards(t *testing.T) {
	actor := uuid.New()
	id := uuid.New()
	extraction := uuid.New()
	ctx, err := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, OrgSlug: "org", TeamSlug: "team", Subject: actor.String(), Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	s := &managerRetentionStore{owner: &store.Bot{ID: id, OwnerID: actor, Scope: store.BotScopePersonal}}
	m := &BotHomeManager{Bots: s, Scope: store.BotScopePersonal}
	l := store.BotKnowledgeExtractionLease{BotID: id, ExtractionID: extraction, WorkerID: "owner-restore", Fence: 1, ExpiresAt: time.Now().Add(time.Minute)}
	r := store.BotKnowledgeExtraction{ID: extraction, Input: store.BotKnowledgeExtractionInput{Source: store.BotKnowledgeExtractionSource{BotID: id}}}
	if err := m.PublishCommitted(context.Background(), l, r); !errors.Is(err, store.ErrBotForbidden) || s.calls != 0 {
		t.Fatal("anonymous forwarded", err)
	}
	if err := m.PublishCommitted(ctx, l, r); !errors.Is(err, store.ErrBotUnsupported) || s.calls != 1 {
		t.Fatal("owner check not forwarded", err, s.calls)
	}
	s.owner.OwnerID = uuid.New()
	if err := m.PublishCommitted(ctx, l, r); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("foreign owner forwarded", err)
	}
	s.owner.OwnerID = actor
	s.owner.Scope = store.BotScopeTeam
	if err := m.PublishCommitted(ctx, l, r); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("foreign scope forwarded", err)
	}
	for _, tc := range []struct {
		name    string
		manager *BotHomeManager
		ctx     context.Context
		want    error
	}{
		{"nil", nil, ctx, store.ErrBotUnsupported},
		{"missing-store", &BotHomeManager{}, ctx, store.ErrBotUnsupported},
		{"unset-scope", &BotHomeManager{Bots: s}, ctx, store.ErrBotForbidden},
		{"anonymous", m, context.Background(), store.ErrBotForbidden},
		{"foreign-scope", m, ctx, store.ErrBotForbidden},
	} {
		t.Run("read-"+tc.name, func(t *testing.T) {
			got, err := tc.manager.ReadCommitted(tc.ctx, id)
			if !errors.Is(err, tc.want) || len(got.Files) != 0 || got.Index != "" || got.HotContext != "" {
				t.Fatalf("read guard: %+v %v", got, err)
			}
		})
	}
	s.owner.Scope = store.BotScopePersonal
	if _, err := m.ReadCommitted(ctx, id); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatal("missing read backend", err)
	}
	s.owner.OwnerID = uuid.New()
	if _, err := m.ReadCommitted(ctx, id); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("foreign read owner", err)
	}
}

type retentionForwardingBackend struct {
	homeManagerBackend
	sandbox.BotHomeFilesBackend
	content                      map[string][]byte
	published, verified, checked int
	physical                     []store.BotKnowledgeFileSummary
}

func (b *retentionForwardingBackend) PutBotContent(c context.Context, h *sandbox.BotHomeBinding, kind store.BotContentKind, size int64, body io.Reader, revision int64, guard func(func() error) error) (*store.BotContentRef, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size {
		return nil, store.ErrBotInvalid
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	ref := &store.BotContentRef{Format: store.BotContentFormatVersion, Scope: store.BotContentScope{OrgID: h.Scope.OrgID, TeamID: h.Scope.TeamID, OwnerID: h.Scope.UserID, BotID: uuid.MustParse(h.Scope.BotID)}, Kind: kind, Key: "content-v1/" + digest, SHA256: digest, SizeBytes: size, Revision: revision}
	if b.content == nil {
		b.content = map[string][]byte{}
	}
	err = guard(func() error { b.content[ref.Key] = data; return nil })
	return ref, err
}
func (b *retentionForwardingBackend) OpenBotContent(c context.Context, h *sandbox.BotHomeBinding, ref store.BotContentRef, r store.BotFileRange) (*store.BotFileStream, error) {
	data, ok := b.content[ref.Key]
	if !ok {
		return nil, store.ErrBotNotFound
	}
	return &store.BotFileStream{ReadCloser: io.NopCloser(bytes.NewReader(data))}, nil
}

func (b *retentionForwardingBackend) CheckBotKnowledgeRotation(context.Context, *sandbox.BotHomeBinding) error {
	b.checked++
	return nil
}
func (b *retentionForwardingBackend) SnapshotBotKnowledge(context.Context, *sandbox.BotHomeBinding) ([]store.BotKnowledgeFileSummary, error) {
	return b.physical, nil
}
func (b *retentionForwardingBackend) PublishBotKnowledge(c context.Context, h *sandbox.BotHomeBinding, l store.BotKnowledgeExtractionLease, r store.BotKnowledgeExtraction, check func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
	if *h != b.binding || r.ValidateRotationPublication() != nil {
		return nil, store.ErrBotConflict
	}
	if err := check(c); err != nil {
		return nil, err
	}
	b.published++
	out := []store.BotKnowledgeFileReadback{}
	for _, p := range r.Decision.Proposals {
		digest := (sandbox.BotHomeWorkspaceFile{Data: []byte(p.Content)}).Digest()
		b.physical = append(b.physical, store.BotKnowledgeFileSummary{Path: p.Path, Digest: digest, Summary: p.Content})
		out = append(out, store.BotKnowledgeFileReadback{Path: p.Path, Digest: digest})
	}
	return out, nil
}
func (b *retentionForwardingBackend) VerifyBotKnowledge(context.Context, *sandbox.BotHomeBinding, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error {
	b.verified++
	return nil
}

// Exercise the production manager and scoped SQL publisher with existing registered
// storage. The controlled backend cannot provision compute and returns exact bytes.
func TestBotKnowledgeRetentionManagerForwardingSuccess(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			f, repo := scheduleFixture(t, scope)
			c := f.ctx
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			b, err := repo.Get(c, f.req.Bot.ID)
			must(err)
			p := f.req.Principal
			home := store.BotHomeBinding{ID: uuid.New(), BotID: b.ID, Scope: scope, Backend: "docker", StorageKey: "retained-forwarding", Revision: 1}
			service, err := execution.WithPrincipal(c, execution.Principal{Kind: execution.PrincipalKindService, ClientID: "forwarding-test", Authentication: execution.AuthMethod("internal"), Surface: execution.SurfaceCode, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug, Authenticated: true, Scopes: []string{entstore.BotHomeRegistrationScope}})
			must(err)
			must(entstore.RegisterBotHomeBinding(service, repo, entstore.BotHomeRegistration{BotID: b.ID, ExpectedRevision: b.Revision, Home: home}, func(context.Context, entstore.BotHomeRegistration) error { return nil }))
			backend := &retentionForwardingBackend{homeManagerBackend: homeManagerBackend{binding: sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: p.OrgSlug, TeamID: p.TeamSlug, UserID: p.Subject, BotID: b.ID.String()}, Backend: "docker", Ref: home.StorageKey}}}
			must(f.services.Platform.(*entstore.Store).InstallBotContentHomeBackend(backend))
			must(entstore.SelectBotHomeConfiguration(c, repo, backend.binding, backend))
			run, err := repo.RequestRun(c, store.BotRunRequest{BotID: b.ID, Version: b.Version, Trigger: store.TriggerManual, IdempotencyKey: "source", Instructions: "Teach a factual lesson"})
			must(err)
			worker := execution.WithBotRunIdentity(c, execution.BotRunIdentity{BotID: b.ID, RunID: run.ID, Version: b.Version, ActorID: p.Subject, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug})
			lease, err := repo.ClaimRun(worker, store.BotClaimRequest{BotID: b.ID, RunID: run.ID, WorkerID: "source", ExpiresAt: time.Now().Add(time.Minute)})
			must(err)
			work, err := repo.(store.BotWorkStore).LoadWork(worker, lease)
			must(err)
			must(repo.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunCancelled, Report: store.BotReport{Summary: "Controlled source ended", Work: store.BuildBotWorkProjection(work)}}))
			activities, err := repo.ListActivity(c, b.ID, 0, 100)
			must(err)
			var sequence int64
			for _, a := range activities {
				if a.Kind == store.BotActivityReport && a.RunID != nil && *a.RunID == run.ID {
					sequence = a.Sequence
				}
			}
			outcome := store.BotKnowledgeOutcome{Status: string(store.RunCancelled), Answer: "Controlled source ended"}
			input := store.BotKnowledgeExtractionInput{SchemaVersion: 1, Complete: true, OwnerMessage: "Teach a factual lesson", Outcome: outcome, Source: store.BotKnowledgeExtractionSource{BotID: b.ID, RunID: run.ID, Version: b.Version, Sequence: sequence, OutcomeDigest: store.BotKnowledgeDigest(outcome)}}
			c = entstore.WithBotKnowledgeSourceVerifier(c, func(_ context.Context, v store.BotKnowledgeExtractionInput) error {
				if store.BotKnowledgeDigest(v) != store.BotKnowledgeDigest(input) {
					return store.ErrBotForbidden
				}
				return nil
			})
			ks := repo.(store.BotKnowledgeExtractionStore)
			r, err := ks.EnqueueBotKnowledgeExtraction(c, input)
			must(err)
			l, err := ks.ClaimBotKnowledgeExtraction(c, input.Source, "owner-restore", time.Minute)
			must(err)
			begun, _, err := ks.BeginBotKnowledgeExtraction(c, l, r.Revision)
			must(err)
			decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "controlled lesson", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: "knowledge/fact.md", Content: "A factual lesson"}}}
			prepared, err := ks.TransitionBotKnowledgeExtraction(c, store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionPrepared, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)})
			must(err)
			manager := &BotHomeManager{Bots: repo, Backend: backend, Scope: scope}
			must(manager.PublishCommitted(c, l, *prepared))
			saved, err := ks.ReadBotKnowledgeExtraction(c, input.Source)
			must(err)
			if saved.State != store.BotKnowledgeExtractionCommitted || backend.published != 1 || backend.verified < 1 || backend.checked != 1 {
				t.Fatalf("not forwarded: state=%s publish=%d verify=%d check=%d", saved.State, backend.published, backend.verified, backend.checked)
			}
			projection, err := manager.ReadCommitted(c, b.ID)
			must(err)
			if len(projection.Files) != 1 || projection.Files[0].Content != "A factual lesson" || projection.Files[0].Digest != (sandbox.BotHomeWorkspaceFile{Data: []byte("A factual lesson")}).Digest() {
				t.Fatalf("committed bytes missing: %+v", projection)
			}
			backend.physical[0].Summary = "corrupt preference must not escape"
			projection, err = manager.ReadCommitted(c, b.ID)
			if !errors.Is(err, store.ErrBotKnowledgeRecallInconsistent) || len(projection.Files) != 0 || projection.Index != "" || projection.HotContext != "" {
				t.Fatalf("corrupt committed bytes escaped: %+v %v", projection, err)
			}
		})
	}
}

func TestBotKnowledgeWorkspaceNoHostFallback(t *testing.T) {
	w := &BotKnowledgeWorkspace{}
	if _, e := w.Snapshot(context.Background(), store.BotID{}); !errors.Is(e, store.ErrBotUnsupported) {
		t.Fatalf("snapshot fallback %v", e)
	}
	if _, e := w.Publish(context.Background(), store.BotKnowledgeExtractionLease{}, store.BotKnowledgeExtraction{}, func(context.Context) error { return nil }); !errors.Is(e, store.ErrBotUnsupported) {
		t.Fatalf("publish fallback %v", e)
	}
	if e := w.Verify(context.Background(), store.BotKnowledgeExtractionLease{}, store.BotKnowledgeExtraction{}, nil); !errors.Is(e, store.ErrBotUnsupported) {
		t.Fatalf("verify fallback %v", e)
	}
}
