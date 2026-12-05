package entstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"sort"
	"strconv"
	"strings"

	personalbot "github.com/SAP/astonish/ent/personal/bot"
	teambot "github.com/SAP/astonish/ent/team/bot"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
)

type botArtifactRegistry struct {
	Version int                                `json:"version"`
	Entries map[string]store.BotArtifactRecord `json:"entries"`
}

func readBotArtifacts(id store.BotID, metadata map[string]any) (botArtifactRegistry, error) {
	registry := botArtifactRegistry{Version: store.BotArtifactRegistryVersion, Entries: map[string]store.BotArtifactRecord{}}
	value, ok := metadata[store.BotArtifactRegistryKey]
	if !ok {
		return registry, nil
	}
	raw, ok := value.(string)
	registry = botArtifactRegistry{}
	if !ok || botBackupDecodeValueJSON(raw, &registry) != nil || registry.Version != store.BotArtifactRegistryVersion || registry.Entries == nil {
		return registry, store.ErrBotInvalid
	}
	ids := map[uuid.UUID]bool{}
	for key, a := range registry.Entries {
		if a.Validate() != nil || a.BotID != id || key != store.BotArtifactDedupKey(a.RunID, a.Producer, a.CallID, a.OutputIndex) || ids[a.ID] {
			return registry, store.ErrBotInvalid
		}
		ids[a.ID] = true
	}
	for _, a := range registry.Entries {
		if a.SupersedesID != nil && !ids[*a.SupersedesID] {
			return registry, store.ErrBotInvalid
		}
	}
	return registry, nil
}
func decodeArtifactSelection(value any, out *botContentHomeSelection) error {
	data, ok := value.(map[string]any)
	if !ok {
		return store.ErrBotInvalid
	}
	return botDecode(data, out)
}

func botBackupDecodeValueJSON(raw string, out any) error {
	return botBackupDecode(strings.NewReader(raw), out)
}

type botArtifactDB interface {
	writeArtifacts(context.Context, botStoredRecord, map[string]any) error
	contentCodec() *botContentCodec
}

func (d personalBotDB) writeArtifacts(ctx context.Context, rec botStoredRecord, data map[string]any) error {
	n, err := d.client.Bot.Update().Where(personalbot.IDEQ(rec.Bot.ID), personalbot.OwnerIDEQ(rec.Bot.OwnerID), personalbot.RevisionEQ(rec.Bot.Revision), personalbot.LastSeqEQ(rec.LastSequence), personalbot.FenceEQ(rec.Fence)).SetData(data).AddRevision(1).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrBotConflict
	}
	return nil
}
func (d teamBotDB) writeArtifacts(ctx context.Context, rec botStoredRecord, data map[string]any) error {
	n, err := d.client.Bot.Update().Where(teambot.IDEQ(rec.Bot.ID), teambot.OwnerIDEQ(rec.Bot.OwnerID), teambot.RevisionEQ(rec.Bot.Revision), teambot.LastSeqEQ(rec.LastSequence), teambot.FenceEQ(rec.Fence)).SetData(data).AddRevision(1).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrBotConflict
	}
	return nil
}
func saveBotArtifacts(ctx context.Context, tx botDB, rec *botStoredRecord, registry botArtifactRegistry) error {
	db, ok := tx.(botArtifactDB)
	if !ok {
		return store.ErrBotUnsupported
	}
	raw, err := json.Marshal(registry)
	if err != nil {
		return err
	}
	data := make(map[string]any, len(rec.Metadata)+1)
	for k, v := range rec.Metadata {
		data[k] = v
	}
	data[store.BotArtifactRegistryKey] = string(raw)
	return db.writeArtifacts(ctx, *rec, data)
}
func (r *botRepository) CommitArtifact(ctx context.Context, q store.BotArtifactCommit) (*store.BotArtifactRecord, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	var result *store.BotArtifactRecord
	err := r.db.Transaction(ctx, func(tx botDB) error {
		now := r.clock()
		rec, err := r.checkLease(ctx, tx, q.Lease, now)
		if err != nil {
			return err
		}
		if _, err = r.auth.authorize(ctx, rec.Bot.OwnerID, true); err != nil {
			return err
		}
		db, ok := tx.(botArtifactDB)
		if !ok {
			return store.ErrBotUnsupported
		}
		publication, ok := tx.(botPublicationDB)
		if !ok {
			return store.ErrBotUnsupported
		}
		var selection botContentHomeSelection
		if decodeArtifactSelection(rec.Metadata[botContentHomeSelectionKey], &selection) != nil || selection.Home != rec.Bot.Home || selection.Binding.Validate() != nil || selection.Binding.Scope.OrgID != r.auth.orgSlug || string(selection.Binding.Backend) != rec.Bot.Home.Backend || selection.Binding.Ref != rec.Bot.Home.StorageKey || (rec.Bot.Scope == store.BotScopeTeam && selection.Binding.Scope.TeamID != r.auth.teamSlug) || q.Artifact.HomeID != rec.Bot.Home.ID || rec.Bot.Home.ID == uuid.Nil {
			return store.ErrBotConflict
		}
		scope := store.BotContentScope{OrgID: selection.Binding.Scope.OrgID, TeamID: selection.Binding.Scope.TeamID, OwnerID: rec.Bot.OwnerID.String(), BotID: rec.Bot.ID}
		if selection.Binding.Scope.UserID != rec.Bot.OwnerID.String() || selection.Binding.Scope.BotID != rec.Bot.ID.String() || q.Artifact.ContentRef.Scope != scope {
			return store.ErrBotForbidden
		}
		registry, err := readBotArtifacts(rec.Bot.ID, rec.Metadata)
		if err != nil {
			return err
		}
		key := store.BotArtifactDedupKey(q.Lease.RunID, q.Producer, q.CallID, q.OutputIndex)
		if prior, ok := registry.Entries[key]; ok {
			// The producer retry identity is run/call/output, not its newly
			// allocated candidate UUID. Preserve the first immutable public ID.
			candidate := q.Artifact
			candidate.ID = prior.ID
			if !reflect.DeepEqual(prior.BotArtifact, candidate) || !reflect.DeepEqual(prior.SupersedesID, q.SupersedesID) {
				return store.ErrBotConflict
			}
			result = &prior
			return nil
		}
		foundSuper := q.SupersedesID == nil
		for _, a := range registry.Entries {
			if a.ID == q.Artifact.ID {
				return store.ErrBotConflict
			}
			if q.SupersedesID != nil && a.ID == *q.SupersedesID {
				foundSuper = true
			}
		}
		if !foundSuper {
			return store.ErrBotNotFound
		}
		codec := db.contentCodec()
		if codec == nil {
			return store.ErrBotUnsupported
		}
		content, err := codec.Open(ctx, rec.Bot.ID)
		if err != nil {
			return err
		}
		stream, err := content.Open(ctx, *q.Artifact.ContentRef, store.BotFileRange{})
		if err != nil {
			return errors.Join(err, content.Close())
		}
		hash := sha256.New()
		n, readErr := io.Copy(hash, io.LimitReader(stream, q.Artifact.SizeBytes+1))
		closeErr := errors.Join(stream.Close(), content.Close())
		if err := errors.Join(readErr, closeErr); err != nil {
			return err
		}
		if n != q.Artifact.SizeBytes || hex.EncodeToString(hash.Sum(nil)) != q.Artifact.SHA256 {
			return store.ErrBotConflict
		}
		if err = tx.AdvanceLeaseSequence(ctx, q.Lease, rec.LastSequence, now); err != nil {
			return err
		}
		rec.LastSequence++
		record := store.BotArtifactRecord{SchemaVersion: store.BotArtifactRegistryVersion, BotArtifact: q.Artifact, BotID: rec.Bot.ID, RunID: q.Lease.RunID, HomeSessionID: rec.Bot.HomeSessionID, Producer: q.Producer, CallID: q.CallID, OutputIndex: q.OutputIndex, ReadyAt: now, Sequence: rec.LastSequence, SupersedesID: q.SupersedesID, ReviewState: store.BotArtifactReviewPending, ReviewRevision: 1}
		registry.Entries[key] = record
		if err = saveBotArtifacts(ctx, tx, rec, registry); err != nil {
			return err
		}
		ready := record.Ready()
		payload, err := json.Marshal(ready)
		if err != nil {
			return err
		}
		if err = tx.InsertActivity(ctx, store.BotActivity{BotID: rec.Bot.ID, RunID: &record.RunID, Sequence: record.Sequence, Kind: store.BotActivityReport, Payload: payload, CreatedAt: now}, ready.EventID); err != nil {
			return err
		}
		event := &adksession.Event{ID: ready.EventID, InvocationID: ready.EventID, Author: "assistant", Timestamp: now, LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: "File ready: " + record.Title}}}}}
		event.Actions.StateDelta = map[string]any{store.BotArtifactReadyKey: ready}
		if err = publication.AppendHomeReport(ctx, rec.Bot, event); err != nil {
			return err
		}
		var callbacks *[]func()
		switch d := tx.(type) {
		case personalBotDB:
			callbacks = d.afterCommit
		case teamBotDB:
			callbacks = d.afterCommit
		}
		if notify := store.BotArtifactReadyNotifierFromContext(ctx); notify != nil && callbacks != nil {
			*callbacks = append(*callbacks, func() { notify(ctx, ready) })
		}
		result = &record
		return nil
	})
	return result, err
}
func (r *botRepository) artifactRegistry(ctx context.Context, id store.BotID) (botArtifactRegistry, error) {
	if _, err := r.auth.authorize(ctx, uuid.Nil, false); err != nil {
		return botArtifactRegistry{}, err
	}
	rec, err := r.db.GetBot(ctx, id)
	if err != nil {
		return botArtifactRegistry{}, err
	}
	if _, err = r.auth.authorize(ctx, rec.Bot.OwnerID, false); err != nil {
		return botArtifactRegistry{}, err
	}
	if rec.Bot.Status == store.BotDeleted {
		return botArtifactRegistry{}, store.ErrBotNotFound
	}
	return readBotArtifacts(id, rec.Metadata)
}
func (r *botRepository) GetArtifact(ctx context.Context, id store.BotID, artifact uuid.UUID) (*store.BotArtifactRecord, error) {
	registry, err := r.artifactRegistry(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, a := range registry.Entries {
		if a.ID == artifact {
			return &a, nil
		}
	}
	return nil, store.ErrBotNotFound
}
func (r *botRepository) ListArtifacts(ctx context.Context, id store.BotID, p store.BotPage) (*store.BotArtifactPage, error) {
	limit := p.Limit
	if limit == 0 {
		limit = 50
	}
	after := int64(0)
	if p.After != "" {
		var err error
		after, err = strconv.ParseInt(p.After, 10, 64)
		if err != nil || after < 0 {
			return nil, store.ErrBotInvalid
		}
	}
	if limit < 1 || limit > 100 {
		return nil, store.ErrBotInvalid
	}
	registry, err := r.artifactRegistry(ctx, id)
	if err != nil {
		return nil, err
	}
	page := &store.BotArtifactPage{Artifacts: []store.BotArtifactRecord{}}
	for _, a := range registry.Entries {
		if a.Sequence > after {
			page.Artifacts = append(page.Artifacts, a)
		}
	}
	sort.Slice(page.Artifacts, func(i, j int) bool { return page.Artifacts[i].Sequence < page.Artifacts[j].Sequence })
	if len(page.Artifacts) > limit {
		page.Artifacts = page.Artifacts[:limit]
		page.Next = strconv.FormatInt(page.Artifacts[limit-1].Sequence, 10)
	}
	return page, nil
}
func (r *botRepository) UpdateArtifactReview(ctx context.Context, q store.BotArtifactReviewUpdate) (*store.BotArtifactRecord, error) {
	if q.BotID != q.Lease.BotID || q.ExpectedRevision < 1 || len(q.Summary) > 4096 {
		return nil, store.ErrBotInvalid
	}
	switch q.State {
	case store.BotArtifactReviewAssessed, store.BotArtifactReviewFailed, store.BotArtifactReviewUnverified:
	default:
		return nil, store.ErrBotInvalid
	}
	var result *store.BotArtifactRecord
	err := r.db.Transaction(ctx, func(tx botDB) error {
		now := r.clock()
		rec, err := r.checkLease(ctx, tx, q.Lease, now)
		if err != nil {
			return err
		}
		if _, err = r.auth.authorize(ctx, rec.Bot.OwnerID, true); err != nil {
			return err
		}
		registry, err := readBotArtifacts(q.BotID, rec.Metadata)
		if err != nil {
			return err
		}
		for key, a := range registry.Entries {
			if a.ID == q.ArtifactID {
				if a.ReviewRevision != q.ExpectedRevision || a.ReviewState != store.BotArtifactReviewPending {
					return store.ErrBotConflict
				}
				if err = tx.AdvanceLeaseSequence(ctx, q.Lease, rec.LastSequence, now); err != nil {
					return err
				}
				rec.LastSequence++
				a.ReviewState = q.State
				a.ReviewSummary = q.Summary
				a.ReviewRevision++
				a.ReviewedAt = &now
				registry.Entries[key] = a
				if err = saveBotArtifacts(ctx, tx, rec, registry); err != nil {
					return err
				}
				result = &a
				return nil
			}
		}
		return store.ErrBotNotFound
	})
	return result, err
}

var _ store.BotArtifactStore = (*personalBotStore)(nil)
var _ store.BotArtifactStore = (*teamBotStore)(nil)

func (s *personalBotStore) CommitArtifact(c context.Context, q store.BotArtifactCommit) (*store.BotArtifactRecord, error) {
	return s.repository().CommitArtifact(c, q)
}
func (s *teamBotStore) CommitArtifact(c context.Context, q store.BotArtifactCommit) (*store.BotArtifactRecord, error) {
	return s.repository().CommitArtifact(c, q)
}
func (s *personalBotStore) GetArtifact(c context.Context, id store.BotID, a uuid.UUID) (*store.BotArtifactRecord, error) {
	return s.repository().GetArtifact(c, id, a)
}
func (s *teamBotStore) GetArtifact(c context.Context, id store.BotID, a uuid.UUID) (*store.BotArtifactRecord, error) {
	return s.repository().GetArtifact(c, id, a)
}
func (s *personalBotStore) ListArtifacts(c context.Context, id store.BotID, p store.BotPage) (*store.BotArtifactPage, error) {
	return s.repository().ListArtifacts(c, id, p)
}
func (s *teamBotStore) ListArtifacts(c context.Context, id store.BotID, p store.BotPage) (*store.BotArtifactPage, error) {
	return s.repository().ListArtifacts(c, id, p)
}
func (s *personalBotStore) UpdateArtifactReview(c context.Context, q store.BotArtifactReviewUpdate) (*store.BotArtifactRecord, error) {
	return s.repository().UpdateArtifactReview(c, q)
}
func (s *teamBotStore) UpdateArtifactReview(c context.Context, q store.BotArtifactReviewUpdate) (*store.BotArtifactRecord, error) {
	return s.repository().UpdateArtifactReview(c, q)
}
