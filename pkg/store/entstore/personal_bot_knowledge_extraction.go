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

var _ store.BotKnowledgeRecallStore = (*personalBotStore)(nil)

func (s *personalBotStore) ReadCommittedBotKnowledge(c context.Context, id store.BotID, snapshot store.BotKnowledgeRecallSnapshot) (store.BotKnowledgeRecallProjection, error) {
	return s.repository().ReadCommittedBotKnowledge(c, id, snapshot)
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
		_, e = d.client.BotKnowledgeExtraction.Create().SetID(r.ID).SetBotID(s.BotID).SetRunID(s.RunID).SetOutcomeDigest(s.OutcomeDigest).SetSourceSequence(s.Sequence).SetSourceVersion(s.Version).SetRevision(r.Revision).SetState(kb.State(r.State)).SetFence(v.Lease.Fence).SetWorkerID(v.Lease.WorkerID).SetData(data).Save(c)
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
	for _, p := range r.Decision.Proposals {
		digest := skillSHA(p.Content)
		if p.ExpectedDigest == "" {
			_, e := d.client.BotKnowledgeFileHead.Create().SetBotID(r.Input.Source.BotID).SetPath(p.Path).SetDigest(digest).SetExtractionID(r.ID).Save(c)
			if e != nil {
				return personalBotError(e)
			}
			continue
		}
		n, e := d.client.BotKnowledgeFileHead.Update().Where(kh.BotIDEQ(r.Input.Source.BotID), kh.PathEQ(p.Path), kh.DigestEQ(p.ExpectedDigest)).SetDigest(digest).SetExtractionID(r.ID).AddRevision(1).Save(c)
		if e != nil {
			return personalBotError(e)
		}
		if n != 1 {
			return store.ErrBotConflict
		}
	}
	return nil
}
func (d personalBotDB) purgeKnowledge(c context.Context, b uuid.UUID) error {
	if _, e := d.client.BotKnowledgeFileHead.Delete().Where(kh.BotIDEQ(b)).Exec(c); e != nil {
		return e
	}
	_, e := d.client.BotKnowledgeExtraction.Delete().Where(kb.BotIDEQ(b)).Exec(c)
	return e
}
