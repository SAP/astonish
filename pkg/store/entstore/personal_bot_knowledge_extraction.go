package entstore

import (
	"context"
	"fmt"
	personalent "github.com/SAP/astonish/ent/personal"
	bot "github.com/SAP/astonish/ent/personal/bot"
	kb "github.com/SAP/astonish/ent/personal/botknowledgeextraction"
	kh "github.com/SAP/astonish/ent/personal/botknowledgefilehead"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"time"
)

func (s *personalBotStore) RestoreBotKnowledgeRetirement(c context.Context, id store.BotID, q store.BotKnowledgeRetirementRestore, p store.BotKnowledgeCommittedPublisher) (*store.BotKnowledgeRestoreResult, error) {
	return s.repository().RestoreBotKnowledgeRetirement(c, id, q, p)
}

var _ store.BotKnowledgeRetirementRestoreStore = (*personalBotStore)(nil)
var _ store.BotKnowledgeRetentionReviewStore = (*personalBotStore)(nil)

func (s *personalBotStore) ListBotKnowledgeRetention(c context.Context, id store.BotID, q store.BotKnowledgeRetentionQuery) (*store.BotKnowledgeRetentionPage, error) {
	return s.repository().ListBotKnowledgeRetention(c, id, q)
}
func (s *personalBotStore) UpdateBotKnowledgeRetention(c context.Context, id store.BotID, q store.BotKnowledgeRetentionUpdate) error {
	return s.repository().UpdateBotKnowledgeRetention(c, id, q)
}
func (d personalBotDB) hasRetentionCapacityHold(c context.Context, id uuid.UUID) (bool, error) {
	// Held journals may be anywhere in history, not just the current page.
	rows, err := d.client.BotKnowledgeExtraction.Query().Where(kb.BotIDEQ(id), kb.StateEQ(kb.StateHeld)).Order(personalent.Desc(kb.FieldSourceSequence)).Limit(100).All(c)
	if err != nil {
		return false, personalBotError(err)
	}
	for _, row := range rows {
		v, err := d.decodePersonalKnowledge(c, row)
		if err != nil {
			return false, err
		}
		switch v.Record.HoldReason {
		case string(store.BotKnowledgeCapacityNoSafeRotation), string(store.BotKnowledgeCapacityQuota), string(store.BotKnowledgeCapacityOversizedIncoming):
			return true, nil
		}
	}
	return false, nil
}
func (d personalBotDB) readRetentionJournals(c context.Context, id uuid.UUID, q store.BotKnowledgeRetentionQuery) ([]store.BotKnowledgeExtraction, error) {
	query := d.client.BotKnowledgeExtraction.Query().Where(kb.BotIDEQ(id), kb.StateIn(kb.StateCommitted, kb.StateHeld, kb.StatePrepared, kb.StateFilesReady)).Order(personalent.Asc(kb.FieldSourceSequence), personalent.Asc(kb.FieldID)).Limit(q.Limit + 1)
	if q.AfterID != uuid.Nil {
		query.Where(kb.Or(kb.SourceSequenceGT(q.AfterSequence), kb.And(kb.SourceSequenceEQ(q.AfterSequence), kb.IDGT(q.AfterID))))
	}
	rows, err := query.All(c)
	if err != nil {
		return nil, personalBotError(err)
	}
	out := make([]store.BotKnowledgeExtraction, 0, len(rows))
	for _, row := range rows {
		v, err := d.decodePersonalKnowledge(c, row)
		if err != nil {
			return nil, err
		}
		out = append(out, v.Record.Clone())
	}
	return out, nil
}

var _ store.BotKnowledgeRetentionStore = (*personalBotStore)(nil)

func (s *personalBotStore) ReadBotKnowledgeRetention(c context.Context, id store.BotID) (*store.BotKnowledgeRetentionMetadata, error) {
	return s.repository().ReadBotKnowledgeRetention(c, id)
}
func (s *personalBotStore) SetBotKnowledgeRetention(c context.Context, id store.BotID, expected int64, m store.BotKnowledgeRetentionMetadata) error {
	return s.repository().SetBotKnowledgeRetention(c, id, expected, m)
}
func (d personalBotDB) writeKnowledgeRetention(c context.Context, root botStoredRecord, data map[string]any) error {
	n, err := d.client.Bot.Update().Where(bot.IDEQ(root.Bot.ID), bot.RevisionEQ(root.Bot.Revision), bot.LastSeqEQ(root.LastSequence), bot.FenceEQ(root.Fence)).SetData(data).AddRevision(1).Save(c)
	if err != nil {
		return personalBotError(err)
	}
	if n != 1 {
		return store.ErrBotConflict
	}
	return nil
}

var _ store.BotKnowledgeRecallStore = (*personalBotStore)(nil)

func (s *personalBotStore) ReadCommittedBotKnowledge(c context.Context, id store.BotID, snapshot store.BotKnowledgeRecallSnapshot) (store.BotKnowledgeRecallProjection, error) {
	return s.repository().ReadCommittedBotKnowledge(c, id, snapshot)
}

func (d personalBotDB) unsettledKnowledgePublication(c context.Context, id uuid.UUID) (bool, error) {
	rows, err := d.client.BotKnowledgeExtraction.Query().Where(kb.BotIDEQ(id), kb.StateIn(kb.StatePrepared, kb.StateFilesReady)).All(c)
	if err != nil {
		return false, personalBotError(err)
	}
	for _, row := range rows {
		v, err := d.decodePersonalKnowledge(c, row)
		if err != nil {
			return false, err
		}
		if v.Record.PublicationPlan != nil || v.Record.PublicationPlanDigest != "" || v.Record.Input.Outcome.Status == "owner_restore" {
			return true, nil
		}
	}
	return false, nil
}

func (d personalBotDB) readKnowledgeRecallHeads(c context.Context, id uuid.UUID) ([]knowledgeRecallHead, error) {
	rows, err := d.client.BotKnowledgeFileHead.Query().Where(kh.BotIDEQ(id)).Order(personalent.Asc(kh.FieldPath)).Limit(store.BotKnowledgeRecallMaxFiles + 1).All(c)
	if err != nil {
		return nil, personalBotError(err)
	}
	out := make([]knowledgeRecallHead, 0, len(rows))
	for _, row := range rows {
		out = append(out, knowledgeRecallHead{Path: row.Path, Digest: row.Digest, ExtractionID: row.ExtractionID, Revision: row.Revision})
	}
	return out, nil
}

var _ store.BotKnowledgeExtractionStore = (*personalBotStore)(nil)
var _ store.BotKnowledgeExtractionPendingStore = (*personalBotStore)(nil)

func (s *personalBotStore) ListPendingBotKnowledgeExtractions(c context.Context, id store.BotID, q store.BotKnowledgeExtractionPendingQuery) ([]store.BotKnowledgeExtraction, error) {
	return s.repository().ListPendingBotKnowledgeExtractions(c, id, q)
}

func (d personalBotDB) readPendingKnowledge(c context.Context, id uuid.UUID, query store.BotKnowledgeExtractionPendingQuery, limit int, after uuid.UUID) ([]store.BotKnowledgeExtraction, error) {
	expired := kb.Or(kb.LeaseExpiresAtIsNil(), kb.LeaseExpiresAtLTE(query.Now))
	q := d.client.BotKnowledgeExtraction.Query().Where(kb.BotIDEQ(id), kb.Or(
		kb.And(kb.StateIn(kb.StatePending, kb.StateExtracting), expired),
		kb.And(kb.StateIn(kb.StatePrepared, kb.StateFilesReady), kb.Or(expired, kb.WorkerIDEQ(query.WorkerID))),
	)).Order(personalent.Asc(kb.FieldSourceSequence), personalent.Asc(kb.FieldID)).Limit(limit)
	if after != uuid.Nil {
		seq := query.AfterSequence
		if seq == 0 {
			cursor, err := d.client.BotKnowledgeExtraction.Query().Where(kb.BotIDEQ(id), kb.IDEQ(after)).Only(c)
			if err != nil {
				return nil, personalBotError(err)
			}
			seq = cursor.SourceSequence
		}
		q.Where(kb.Or(kb.SourceSequenceGT(seq), kb.And(kb.SourceSequenceEQ(seq), kb.IDGT(after))))
	}
	rows, e := q.All(c)
	if e != nil {
		return nil, personalBotError(e)
	}
	out := make([]store.BotKnowledgeExtraction, 0, len(rows))
	for _, row := range rows {
		v, e := d.decodePersonalKnowledge(c, row)
		if e != nil {
			return nil, e
		}
		out = append(out, v.Record.Clone())
	}
	return out, nil
}

func (s *personalBotStore) PrepareBotKnowledgeExtraction(c context.Context, l store.BotKnowledgeExtractionLease, v int64, i store.BotKnowledgeExtractionInput) (*store.BotKnowledgeExtraction, error) {
	return s.repository().PrepareBotKnowledgeExtraction(c, l, v, i)
}
func (d personalBotDB) earlierKnowledgeUnsettled(c context.Context, r store.BotKnowledgeExtraction) (bool, error) {
	return d.client.BotKnowledgeExtraction.Query().Where(kb.BotIDEQ(r.Input.Source.BotID), kb.StateIn(kb.StatePending, kb.StateExtracting, kb.StatePrepared, kb.StateFilesReady), kb.Or(kb.SourceSequenceLT(r.Input.Source.Sequence), kb.And(kb.SourceSequenceEQ(r.Input.Source.Sequence), kb.IDLT(r.ID)))).Exist(c)
}

var _ botKnowledgeDB = personalBotDB{}

func knowledgeFenceString(f int64) string { return fmt.Sprint(f) }
func (s *personalBotStore) EnqueueBotKnowledgeExtraction(c context.Context, i store.BotKnowledgeExtractionInput) (*store.BotKnowledgeExtraction, error) {
	return s.repository().EnqueueBotKnowledgeExtraction(c, i)
}
func (s *personalBotStore) ReadBotKnowledgeExtraction(c context.Context, i store.BotKnowledgeExtractionSource) (*store.BotKnowledgeExtraction, error) {
	return s.repository().ReadBotKnowledgeExtraction(c, i)
}
func (s *personalBotStore) ClaimBotKnowledgeExtraction(c context.Context, i store.BotKnowledgeExtractionSource, w string, t time.Duration) (store.BotKnowledgeExtractionLease, error) {
	return s.repository().ClaimBotKnowledgeExtraction(c, i, w, t)
}
func (s *personalBotStore) BeginBotKnowledgeExtraction(c context.Context, l store.BotKnowledgeExtractionLease, v int64) (*store.BotKnowledgeExtraction, bool, error) {
	return s.repository().BeginBotKnowledgeExtraction(c, l, v)
}
func (s *personalBotStore) TransitionBotKnowledgeExtraction(c context.Context, q store.BotKnowledgeExtractionTransition) (*store.BotKnowledgeExtraction, error) {
	return s.repository().TransitionBotKnowledgeExtraction(c, q)
}
func (d personalBotDB) lockKnowledgeRoot(c context.Context, id uuid.UUID) error {
	n, e := d.client.Bot.Update().Where(bot.IDEQ(id)).AddRevision(0).Save(c)
	if e != nil {
		return personalBotError(e)
	}
	if n != 1 {
		return store.ErrBotNotFound
	}
	return nil
}
func (d personalBotDB) decodePersonalKnowledge(c context.Context, row *personalent.BotKnowledgeExtraction) (*knowledgeEnvelope, error) {
	v, e := d.contentCodec().decodeKnowledge(c, row.BotID, row.ID, row.Data)
	if e != nil {
		return nil, e
	}
	s := v.Record.Input.Source
	if s.Validate() != nil || v.Record.ID != row.ID || s.BotID != row.BotID || s.RunID != row.RunID || s.OutcomeDigest != row.OutcomeDigest || s.Sequence != row.SourceSequence || s.Version != row.SourceVersion || v.Record.Revision != row.Revision || v.Record.State != store.BotKnowledgeExtractionState(row.State) || !validKnowledgeRetainedInput(v.Record) || v.Lease.Fence != row.Fence || v.Lease.WorkerID != row.WorkerID {
		return nil, store.ErrBotInvalid
	}
	if (row.LeaseExpiresAt == nil && !v.Lease.ExpiresAt.IsZero()) || (v.Lease.Fence > 0 && (v.Lease.BotID != row.BotID || v.Lease.ExtractionID != row.ID)) || (row.LeaseExpiresAt != nil && !v.Lease.ExpiresAt.Equal(*row.LeaseExpiresAt)) {
		return nil, store.ErrBotInvalid
	}
	return v, nil
}
func (d personalBotDB) readKnowledge(c context.Context, b, id uuid.UUID) (*knowledgeEnvelope, error) {
	v, e := d.client.BotKnowledgeExtraction.Query().Where(kb.BotIDEQ(b), kb.IDEQ(id)).Only(c)
	if e != nil {
		return nil, personalBotError(e)
	}
	return d.decodePersonalKnowledge(c, v)
}
func (d personalBotDB) findKnowledge(c context.Context, s store.BotKnowledgeExtractionSource) (*knowledgeEnvelope, error) {
	v, e := d.client.BotKnowledgeExtraction.Query().Where(kb.BotIDEQ(s.BotID), kb.RunIDEQ(s.RunID), kb.OutcomeDigestEQ(s.OutcomeDigest), kb.SourceSequenceEQ(s.Sequence), kb.SourceVersionEQ(s.Version)).Only(c)
	if e != nil {
		return nil, personalBotError(e)
	}
	return d.decodePersonalKnowledge(c, v)
}
func (d personalBotDB) saveKnowledge(c context.Context, v knowledgeEnvelope, expected int64) error {
	data, e := d.contentCodec().encodeKnowledge(c, v)
	if e != nil {
		return e
	}
	r := v.Record
	s := r.Input.Source
	if expected == 0 {
		_, e = d.client.BotKnowledgeExtraction.Create().SetID(r.ID).SetBotID(s.BotID).SetRunID(s.RunID).SetOutcomeDigest(s.OutcomeDigest).SetSourceSequence(s.Sequence).SetSourceVersion(s.Version).SetRevision(r.Revision).SetState(kb.State(r.State)).SetFence(v.Lease.Fence).SetWorkerID(v.Lease.WorkerID).SetNillableLeaseExpiresAt(func() *time.Time {
			if v.Lease.ExpiresAt.IsZero() {
				return nil
			}
			return &v.Lease.ExpiresAt
		}()).SetData(data).Save(c)
		return personalBotError(e)
	}
	n, e := d.client.BotKnowledgeExtraction.Update().Where(kb.IDEQ(r.ID), kb.BotIDEQ(s.BotID), kb.RevisionEQ(expected)).SetRevision(r.Revision).SetState(kb.State(r.State)).SetFence(v.Lease.Fence).SetWorkerID(v.Lease.WorkerID).SetLeaseExpiresAt(v.Lease.ExpiresAt).SetData(data).Save(c)
	if e != nil {
		return personalBotError(e)
	}
	if n != 1 {
		return store.ErrBotConflict
	}
	return nil
}
func (d personalBotDB) validateKnowledgeHeads(c context.Context, r store.BotKnowledgeExtraction) error {
	if r.PublicationPlan != nil || r.PublicationPlanDigest != "" {
		if err := r.ValidateRotationPublication(); err != nil {
			return err
		}
		heads, err := d.readKnowledgeRecallHeads(c, r.Input.Source.BotID)
		if err != nil {
			return err
		}
		if len(heads) != len(r.PublicationPlan.PreTree) {
			return store.ErrBotKnowledgeStaleCAS
		}
		for i, head := range heads {
			if (store.BotKnowledgeEntryIdentity{Path: head.Path, Digest: head.Digest, ExtractionID: head.ExtractionID, Revision: head.Revision}) != r.PublicationPlan.PreTree[i] {
				return store.ErrBotKnowledgeStaleCAS
			}
		}
	}
	if r.Decision == nil {
		return store.ErrBotInvalid
	}
	for _, p := range r.Decision.Proposals {
		head, e := d.client.BotKnowledgeFileHead.Query().Where(kh.BotIDEQ(r.Input.Source.BotID), kh.PathEQ(p.Path)).Only(c)
		if personalent.IsNotFound(e) {
			if p.ExpectedDigest != "" {
				return store.ErrBotKnowledgeStaleCAS
			}
			continue
		}
		if e != nil {
			return personalBotError(e)
		}
		provenance, err := d.client.BotKnowledgeExtraction.Query().Where(kb.BotIDEQ(r.Input.Source.BotID), kb.IDEQ(head.ExtractionID)).Only(c)
		if err != nil {
			return personalBotError(err)
		}
		if provenance.SourceSequence > r.Input.Source.Sequence {
			return store.ErrBotKnowledgeStaleCAS
		}
		if p.ExpectedDigest == "" || head.Digest != p.ExpectedDigest {
			return store.ErrBotKnowledgeStaleCAS
		}
	}
	return nil
}
func (d personalBotDB) commitKnowledgeHeads(c context.Context, r store.BotKnowledgeExtraction) error {
	if e := d.validateKnowledgeHeads(c, r); e != nil {
		return e
	}
	if r.PublicationPlan != nil {
		for _, retirement := range r.PublicationPlan.Retirements {
			identity := retirement.Identity
			n, err := d.client.BotKnowledgeFileHead.Delete().Where(kh.BotIDEQ(r.Input.Source.BotID), kh.PathEQ(identity.Path), kh.DigestEQ(identity.Digest), kh.ExtractionIDEQ(identity.ExtractionID), kh.RevisionEQ(identity.Revision)).Exec(c)
			if err != nil {
				return personalBotError(err)
			}
			if n != 1 {
				return store.ErrBotKnowledgeStaleCAS
			}
		}
	}
	for _, p := range r.Decision.Proposals {
		digest := skillSHA(p.Content)
		if p.ExpectedDigest == "" {
			_, e := d.client.BotKnowledgeFileHead.Create().SetBotID(r.Input.Source.BotID).SetPath(p.Path).SetDigest(digest).SetExtractionID(r.ID).Save(c)
			if e != nil {
				return personalBotError(e)
			}
			continue
		}
		update := d.client.BotKnowledgeFileHead.Update().Where(kh.BotIDEQ(r.Input.Source.BotID), kh.PathEQ(p.Path), kh.DigestEQ(p.ExpectedDigest))
		if r.PublicationPlan != nil {
			for _, identity := range r.PublicationPlan.PreTree {
				if identity.Path == p.Path {
					update.Where(kh.ExtractionIDEQ(identity.ExtractionID), kh.RevisionEQ(identity.Revision))
				}
			}
		}
		n, e := update.SetDigest(digest).SetExtractionID(r.ID).AddRevision(1).Save(c)
		if e != nil {
			return personalBotError(e)
		}
		if n != 1 {
			return store.ErrBotConflict
		}
	}
	return carryKnowledgeHeadProtection(c, d, r.Input.Source.BotID)
}
func (d personalBotDB) purgeKnowledge(c context.Context, b uuid.UUID) error {
	if _, e := d.client.BotKnowledgeFileHead.Delete().Where(kh.BotIDEQ(b)).Exec(c); e != nil {
		return e
	}
	_, e := d.client.BotKnowledgeExtraction.Delete().Where(kb.BotIDEQ(b)).Exec(c)
	return e
}
