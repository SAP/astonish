package entstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type artifactTestContent struct {
	store.BotContentStaging
	ref store.BotContentRef
	raw []byte
}

func (c *artifactTestContent) Open(ctx context.Context, ref store.BotContentRef, r store.BotFileRange) (*store.BotFileStream, error) {
	if ref == c.ref {
		return &store.BotFileStream{ReadCloser: io.NopCloser(bytes.NewReader(c.raw))}, nil
	}
	return c.BotContentStaging.Open(ctx, ref, r)
}
func artifactFixture(t *testing.T, scope store.BotScope) (*botRepository, context.Context, context.Context, store.BotArtifactCommit) {
	t.Helper()
	r, owner, worker, lease, home := executorFixture(t, scope)
	rec, err := r.db.GetBot(owner, lease.BotID)
	if err != nil {
		t.Fatal(err)
	}
	var selection botContentHomeSelection
	if err = decodeArtifactSelection(rec.Metadata[botContentHomeSelectionKey], &selection); err != nil {
		t.Fatal(err)
	}
	if scope == store.BotScopeTeam {
		selection.Binding.Scope.TeamID = r.auth.teamSlug
		rec.Metadata[botContentHomeSelectionKey], err = botJSONMap(selection)
		if err != nil {
			t.Fatal(err)
		}
		d := r.db.(teamBotDB)
		if err = d.client.Bot.UpdateOneID(lease.BotID).SetData(rec.Metadata).Exec(owner); err != nil {
			t.Fatal(err)
		}
	}
	raw := []byte("immutable image bytes")
	ref := botFileTestRef(store.BotContentScope{OrgID: selection.Binding.Scope.OrgID, TeamID: selection.Binding.Scope.TeamID, OwnerID: rec.Bot.OwnerID.String(), BotID: lease.BotID}, store.BotContentArtifact, raw, true)
	q := store.BotArtifactCommit{Lease: lease, Artifact: store.BotArtifact{ID: uuid.New(), HomeID: home.ID, ContentRef: &ref, SizeBytes: ref.SizeBytes, SHA256: ref.SHA256, MediaType: "image/png", Title: "Screenshot", RelativePath: "outputs/screenshot.png"}, Producer: "browser_screenshot", CallID: "capture-1"}
	install := func(c *botContentCodec) *botContentCodec {
		copy := *c
		copy.Open = func(ctx context.Context, id store.BotID) (store.BotContentStaging, error) {
			base, err := newBotDiskContent(t.TempDir(), ref.Scope)
			if err != nil {
				return nil, err
			}
			return &artifactTestContent{BotContentStaging: base, ref: ref, raw: raw}, nil
		}
		return &copy
	}
	switch d := r.db.(type) {
	case personalBotDB:
		d.content = install(d.content)
		r.db = d
	case teamBotDB:
		d.content = install(d.content)
		r.db = d
	}
	return r, owner, worker, q
}
func TestBotArtifactRegistryDurable(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, owner, worker, q := artifactFixture(t, scope)
			before, err := r.db.GetBot(owner, q.Lease.BotID)
			if err != nil {
				t.Fatal(err)
			}
			a, err := r.CommitArtifact(worker, q)
			if err != nil {
				t.Fatal(err)
			}
			var sessions store.BotTranscriptReader
			switch d := r.db.(type) {
			case personalBotDB:
				sessions = &personalSessionStore{client: d.client, content: d.content}
			case teamBotDB:
				sessions = &teamSessionStore{client: d.client, content: d.content}
			}
			rows, err := sessions.ReadBotTranscript(owner, a.HomeSessionID, 0, 200)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.Event.Actions.StateDelta[store.BotArtifactReadyKey] != nil {
					t.Fatal("worker save published an unaccepted Home artifact")
				}
			}
			if a.ReviewState != store.BotArtifactReviewPending || a.Ready().Validate() != nil {
				t.Fatal("invalid availability", a)
			}
			rec, err := r.db.GetBot(owner, q.Lease.BotID)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Metadata["create_hash"] == nil || rec.Metadata[botContentHomeSelectionKey] == nil {
				t.Fatal("metadata erased")
			}
			// Run bookkeeping must not advance the owner-visible Bot revision:
			// pending authorized schedule operations pin it as provenance.
			if rec.Bot.Revision != before.Bot.Revision {
				t.Fatalf("artifact commit advanced Bot revision %d -> %d", before.Bot.Revision, rec.Bot.Revision)
			}
			again, err := r.CommitArtifact(worker, q)
			if err != nil || again.ID != a.ID || again.Sequence != a.Sequence {
				t.Fatal("retry", err)
			}
			retry := q
			retry.Artifact.ID = uuid.New()
			if got, err := r.CommitArtifact(worker, retry); err != nil || got.ID != a.ID {
				t.Fatal("candidate UUID duplicated retry", err)
			}
			principal, _ := execution.PrincipalFromContext(owner)
			foreign := principal
			foreign.OrgSlug = "foreign-org"
			foreignContext, contextErr := execution.WithPrincipal(context.Background(), foreign)
			if contextErr != nil {
				t.Fatal(contextErr)
			}
			if _, err = r.GetArtifact(foreignContext, a.BotID, a.ID); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("cross-org", err)
			}
			foreign = principal
			if scope == store.BotScopeTeam {
				foreign.TeamSlug = "foreign-team"
			} else {
				foreign.Subject = uuid.NewString()
			}
			foreignContext, contextErr = execution.WithPrincipal(context.Background(), foreign)
			if contextErr != nil {
				t.Fatal(contextErr)
			}
			if _, err = r.ListArtifacts(foreignContext, a.BotID, store.BotPage{}); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("cross-scope", err)
			}
			forged := q
			ref := *q.Artifact.ContentRef
			ref.Scope.OwnerID = uuid.NewString()
			forged.Artifact.ContentRef = &ref
			if _, err = r.CommitArtifact(worker, forged); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("forged content scope", err)
			}
			conflict := q
			conflict.Artifact.Title = "Changed"
			if _, err = r.CommitArtifact(worker, conflict); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("conflict", err)
			}
			readRepo := &botRepository{auth: r.auth, db: r.db}
			restored, err := readRepo.GetArtifact(owner, q.Lease.BotID, a.ID)
			if err != nil || restored.SHA256 != a.SHA256 {
				t.Fatal("read", err)
			}
			page, err := r.ListArtifacts(owner, q.Lease.BotID, store.BotPage{Limit: 1})
			if err != nil || len(page.Artifacts) != 1 {
				t.Fatal("list", err)
			}
			if _, err = r.ListArtifacts(owner, q.Lease.BotID, store.BotPage{Limit: 101}); !errors.Is(err, store.ErrBotInvalid) {
				t.Fatal("unbounded list", err)
			}
			review, err := r.UpdateArtifactReview(worker, store.BotArtifactReviewUpdate{BotID: a.BotID, ArtifactID: a.ID, Lease: q.Lease, ExpectedRevision: 1, State: store.BotArtifactReviewAssessed, Summary: "Inspected exact bytes"})
			if err != nil || review.ReviewRevision != 2 || review.ContentRef.SHA256 != a.SHA256 {
				t.Fatal("review", err)
			}
			revision := q
			revision.Artifact.ID = uuid.New()
			revision.CallID = "capture-2"
			revision.SupersedesID = &a.ID
			newer, err := r.CommitArtifact(worker, revision)
			if err != nil || newer.ID == a.ID {
				t.Fatal("revision", err)
			}
			stale := q
			stale.Lease.Fence++
			if _, err = r.CommitArtifact(worker, stale); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("stale lease", err)
			}
			if _, err = r.GetArtifact(context.Background(), a.BotID, a.ID); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal("unauthenticated", err)
			}
			rec, _ = r.db.GetBot(owner, a.BotID)
			registry, err := readBotArtifacts(a.BotID, rec.Metadata)
			if err != nil {
				t.Fatal(err)
			}
			if len(registry.Entries) != 2 {
				t.Fatal("duplicate registry")
			}
		})
	}
}

type artifactRollbackDB struct{ botDB }

func (d artifactRollbackDB) Transaction(ctx context.Context, fn func(botDB) error) error {
	return d.botDB.Transaction(ctx, func(tx botDB) error {
		if err := fn(tx); err != nil {
			return err
		}
		return errors.New("injected rollback")
	})
}
func TestBotArtifactRegistryAtomicRollback(t *testing.T) {
	r, owner, worker, q := artifactFixture(t, store.BotScopePersonal)
	notifications := 0
	worker = store.WithBotArtifactReadyNotifier(worker, func(ctx context.Context, ready store.BotArtifactReady) {
		notifications++
		if _, err := r.GetArtifact(owner, ready.BotID, ready.ArtifactID); err != nil {
			t.Fatal("notification before commit", err)
		}
	})
	db := r.db
	r.db = artifactRollbackDB{db}
	if _, err := r.CommitArtifact(worker, q); err == nil {
		t.Fatal("expected rollback")
	}
	if notifications != 0 {
		t.Fatal("rollback notified")
	}
	r.db = db
	page, err := r.ListArtifacts(owner, q.Lease.BotID, store.BotPage{})
	if err != nil || len(page.Artifacts) != 0 {
		t.Fatal("registry escaped rollback", err)
	}
	a, err := r.CommitArtifact(worker, q)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.CommitArtifact(worker, q); err != nil {
		t.Fatal(err)
	}
	if notifications != 1 {
		t.Fatalf("notifications=%d", notifications)
	}
	activities, err := db.ReadActivity(owner, q.Lease.BotID, a.Sequence-1, 100)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, activity := range activities {
		var ready store.BotArtifactReady
		if json.Unmarshal(activity.Payload, &ready) == nil && ready.ArtifactID == a.ID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("ready activities=%d", count)
	}
}
func TestBotArtifactRegistryReviewTransitions(t *testing.T) {
	for _, state := range []store.BotArtifactReviewState{store.BotArtifactReviewAssessed, store.BotArtifactReviewFailed, store.BotArtifactReviewUnverified} {
		t.Run(string(state), func(t *testing.T) {
			r, owner, worker, q := artifactFixture(t, store.BotScopePersonal)
			a, err := r.CommitArtifact(worker, q)
			if err != nil {
				t.Fatal(err)
			}
			update := store.BotArtifactReviewUpdate{BotID: a.BotID, ArtifactID: a.ID, Lease: q.Lease, ExpectedRevision: 1, State: state, Summary: "Exact-byte inspection"}
			got, err := r.UpdateArtifactReview(worker, update)
			if err != nil || got.ReviewState != state {
				t.Fatal("review transition", err)
			}
			if _, err = r.UpdateArtifactReview(worker, update); !errors.Is(err, store.ErrBotConflict) {
				t.Fatal("review replay", err)
			}
			got, err = r.GetArtifact(owner, a.BotID, a.ID)
			if err != nil || got.SHA256 != a.SHA256 || got.Sequence != a.Sequence {
				t.Fatal("review changed availability", err)
			}
		})
	}
}

func TestBotArtifactRegistryMalformedVersion(t *testing.T) {
	id := uuid.New()
	for _, raw := range []any{nil, "{}", `{"version":99,"entries":{}}`, `{"version":1,"entries":null}`} {
		if _, err := readBotArtifacts(id, map[string]any{store.BotArtifactRegistryKey: raw}); err == nil {
			t.Fatal("malformed accepted", raw)
		}
	}
}
