package entstore

import (
	"context"
	"errors"
	"fmt"
	personalbotrun "github.com/SAP/astonish/ent/personal/botrun"
	teambotrun "github.com/SAP/astonish/ent/team/botrun"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type knowledgeInputSanitizerKey struct{}
type knowledgeInputSanitizer func(context.Context, store.BotKnowledgeExtractionInput) (store.BotKnowledgeExtractionInput, string, error)

func WithBotKnowledgeInputSanitizer(c context.Context, f func(context.Context, store.BotKnowledgeExtractionInput) (store.BotKnowledgeExtractionInput, string, error)) context.Context {
	return context.WithValue(c, knowledgeInputSanitizerKey{}, knowledgeInputSanitizer(f))
}

func knowledgeRepository(s store.BotStore) (*botRepository, error) {
	switch x := s.(type) {
	case *botRepository:
		return x, nil
	case *personalBotStore:
		return x.repository(), nil
	case *teamBotStore:
		return x.repository(), nil
	}
	return nil, store.ErrBotUnsupported
}

// ReadCommittedBotKnowledge holds the same SQL root lock as publication across
// head resolution and the physical snapshot. Resolve the saved Home before this
// call; snapshot must use that binding without nested SQL transactions.
func ReadCommittedBotKnowledge(c context.Context, s store.BotStore, id store.BotID, snapshot store.BotKnowledgeRecallSnapshot) (store.BotKnowledgeRecallProjection, error) {
	r, err := knowledgeRepository(s)
	if err != nil {
		return store.BotKnowledgeRecallProjection{}, err
	}
	return r.ReadCommittedBotKnowledge(c, id, snapshot)
}

type knowledgeRecallHead struct {
	Path, Digest string
	ExtractionID uuid.UUID
	Revision     int64
}
type botKnowledgeRecallDB interface {
	readKnowledgeRecallHeads(context.Context, uuid.UUID) ([]knowledgeRecallHead, error)
}

func (r *botRepository) ReadCommittedBotKnowledge(c context.Context, id store.BotID, snapshot store.BotKnowledgeRecallSnapshot) (store.BotKnowledgeRecallProjection, error) {
	out := store.BotKnowledgeRecallProjection{}
	if id == uuid.Nil {
		return out, store.ErrBotInvalid
	}
	err := r.db.Transaction(c, func(tx botDB) error {
		_, actor, err := r.knowledgeAuthority(c, tx, id)
		if err != nil {
			return err
		}
		d, ok := tx.(botKnowledgeRecallDB)
		if !ok {
			return store.ErrBotUnsupported
		}
		heads, err := d.readKnowledgeRecallHeads(c, id)
		if err != nil {
			return err
		}
		if len(heads) > store.BotKnowledgeRecallMaxFiles {
			return store.ErrBotKnowledgeRecallTooLarge
		}
		if len(heads) == 0 {
			return nil
		}
		files := make([]store.BotKnowledgeRecallFile, 0, len(heads))
		for _, head := range heads {
			v, e := tx.(botKnowledgeDB).readKnowledge(c, id, head.ExtractionID)
			if e != nil {
				if errors.Is(e, store.ErrBotNotFound) || errors.Is(e, store.ErrBotInvalid) {
					return store.ErrBotKnowledgeRecallInconsistent
				}
				return e
			}
			record := v.Record
			if v.ActorID != actor {
				return store.ErrBotForbidden
			}
			if record.State != store.BotKnowledgeExtractionCommitted || record.ID != head.ExtractionID || record.Input.Source.BotID != id || record.Input.Validate() != nil || record.Decision == nil || record.Decision.Validate() != nil || record.Decision.Kind != store.BotKnowledgeDecisionChanges || record.DecisionDigest != store.BotKnowledgeDigest(*record.Decision) || head.Revision < 1 {
				return store.ErrBotKnowledgeRecallInconsistent
			}
			found := false
			for _, proposal := range record.Decision.Proposals {
				if proposal.Path == head.Path && skillSHA(proposal.Content) == head.Digest {
					found = true
					break
				}
			}
			if !found {
				return store.ErrBotKnowledgeRecallInconsistent
			}
			files = append(files, store.BotKnowledgeRecallFile{Path: head.Path, Digest: head.Digest, ExtractionID: head.ExtractionID, Revision: head.Revision, Source: record.Input.Source})
		}
		if snapshot == nil {
			return store.ErrBotUnsupported
		}
		physical, err := snapshot(c)
		if err != nil {
			return err
		}
		if len(physical) > store.BotKnowledgeRecallMaxFiles {
			return store.ErrBotKnowledgeRecallTooLarge
		}
		byPath := map[string]store.BotKnowledgeFileSummary{}
		bytes := 0
		for _, f := range physical {
			bytes += len(f.Path) + len(f.Digest) + len(f.Summary)
			if bytes > store.BotKnowledgeRecallMaxSnapshotBytes {
				return store.ErrBotKnowledgeRecallTooLarge
			}
			if _, exists := byPath[f.Path]; exists {
				return store.ErrBotKnowledgeRecallInconsistent
			}
			byPath[f.Path] = f
		}
		for i := range files {
			f, exists := byPath[files[i].Path]
			if !exists || f.Digest != files[i].Digest || skillSHA(f.Summary) != files[i].Digest {
				return store.ErrBotKnowledgeRecallInconsistent
			}
			files[i].Content = f.Summary
		}
		// Fresh authority after IO: revoked readers receive no partial projection.
		if _, err = r.auth.authorize(c, actor, true); err != nil {
			return err
		}
		if err = c.Err(); err != nil {
			return err
		}
		out, err = store.NewBotKnowledgeRecallProjection(files)
		return err
	})
	if err != nil {
		return store.BotKnowledgeRecallProjection{}, err
	}
	return out, nil
}

// ReadBotKnowledgeTurnInput reads issuer-owned evidence for a running turn;
// LoadRunInput is deliberately admission-only and must not be reused after claim.
func ReadBotKnowledgeTurnInput(c context.Context, s store.BotStore, lease store.BotLease) (*store.BotRunInput, error) {
	r, err := knowledgeRepository(s)
	if err != nil {
		return nil, err
	}
	var out store.BotRunInput
	err = r.db.Transaction(c, func(tx botDB) error {
		root, err := tx.GetBot(c, lease.BotID)
		if err != nil {
			return err
		}
		saved, err := tx.ReadRun(c, lease.BotID, lease.RunID)
		if err != nil {
			return err
		}
		if err = r.authorizeWorker(c, lease.BotID, lease.RunID, saved.Run.Version, root.Bot.OwnerID); err != nil {
			return err
		}
		// Commit retries may read terminal evidence, but cannot mint extraction authority.
		if saved.Run.Lease != lease {
			return store.ErrBotConflict
		}
		out = store.BotRunInput{Bot: root.Bot, Run: saved.Run, Work: saved.Work.Clone(), Instructions: saved.Instructions, Attachments: saved.Attachments}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// PublishBotKnowledgeExtraction serializes fresh authority, physical CAS and
// receipt transitions under the repository root lock. No terminal run lease is used.
func PublishBotKnowledgeExtraction(c context.Context, s store.BotStore, l store.BotKnowledgeExtractionLease, revision int64, publish func(context.Context, store.BotKnowledgeExtraction, func(context.Context) error) ([]store.BotKnowledgeFileReadback, error), verify func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error) error {
	r, err := knowledgeRepository(s)
	if err != nil {
		return err
	}
	if publish == nil || verify == nil {
		return store.ErrBotUnsupported
	}
	stale := false
	physicalStale := false
	err = r.db.Transaction(c, func(tx botDB) error {
		v, err := r.knowledgeLease(c, tx, l)
		if err != nil {
			return err
		}
		if v.Record.Revision != revision || (v.Record.State != store.BotKnowledgeExtractionPrepared && v.Record.State != store.BotKnowledgeExtractionFilesReady) {
			return store.ErrBotConflict
		}
		if blocked, e := tx.(botKnowledgeDB).earlierKnowledgeUnsettled(c, v.Record); e != nil {
			return e
		} else if blocked {
			return store.ErrBotConflict
		}
		if e := tx.(botKnowledgeDB).validateKnowledgeHeads(c, v.Record); e != nil {
			if !errors.Is(e, store.ErrBotKnowledgeStaleCAS) {
				return e
			}
			stale = true
			return r.holdKnowledgeStaleCAS(c, tx, v, l, revision)
		}
		check := func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if l.Validate(r.clock()) != nil {
				return store.ErrBotExpired
			}
			_, err := r.auth.authorize(ctx, v.ActorID, true)
			return err
		}
		readback, err := publish(c, v.Record.Clone(), check)
		if err != nil {
			physicalStale = errors.Is(err, store.ErrBotKnowledgeStaleCAS)
			return err
		}
		if err := check(c); err != nil {
			return err
		}
		if err := verify(c, l, v.Record.Clone(), readback); err != nil {
			return err
		}
		for _, to := range []store.BotKnowledgeExtractionState{store.BotKnowledgeExtractionFilesReady, store.BotKnowledgeExtractionCommitted} {
			if v.Record.State == to {
				continue
			}
			old := v.Record.Revision
			q := store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: old, From: v.Record.State, To: to, Readback: readback}
			if err := q.Validate(v.Record, r.clock()); err != nil {
				return err
			}
			if to == store.BotKnowledgeExtractionCommitted {
				if err := tx.(botKnowledgeDB).commitKnowledgeHeads(c, v.Record); err != nil {
					return err
				}
			}
			v.Record.State = to
			v.Record.Revision++
			if to == store.BotKnowledgeExtractionCommitted {
				v.Lease.ExpiresAt = r.clock().UTC().Truncate(time.Microsecond)
			}
			if err := tx.(botKnowledgeDB).saveKnowledge(c, *v, old); err != nil {
				return err
			}
		}
		return c.Err()
	})
	if physicalStale {
		// The physical transaction rolled back. Reacquire root authority and
		// recheck revision + lease before committing the terminal classification.
		err = r.db.Transaction(c, func(tx botDB) error {
			v, e := r.knowledgeLease(c, tx, l)
			if e != nil {
				return e
			}
			if e = tx.(botKnowledgeDB).validateKnowledgeHeads(c, v.Record); e != nil && !errors.Is(e, store.ErrBotKnowledgeStaleCAS) {
				return e
			}
			return r.holdKnowledgeStaleCAS(c, tx, v, l, revision)
		})
		stale = err == nil
	}
	if err == nil && stale {
		return store.ErrBotKnowledgeStaleCAS
	}
	return err
}

func (r *botRepository) holdKnowledgeStaleCAS(c context.Context, tx botDB, v *knowledgeEnvelope, l store.BotKnowledgeExtractionLease, revision int64) error {
	q := store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: revision, From: v.Record.State, To: store.BotKnowledgeExtractionHeld, Reason: store.BotKnowledgeHoldStaleCAS}
	if e := q.Validate(v.Record, r.clock()); e != nil {
		return e
	}
	v.Record.State = q.To
	v.Record.HoldReason = q.Reason
	v.Record.Revision++
	v.Lease.ExpiresAt = r.clock().UTC().Truncate(time.Microsecond)
	return tx.(botKnowledgeDB).saveKnowledge(c, *v, revision)
}

// RecordBotKnowledgeUsage persists the cumulative shared meter without modifying
// the terminal lease. Record outstanding holds BEFORE generation, never refund a crash.
func RecordBotKnowledgeUsage(c context.Context, s store.BotStore, source store.BotKnowledgeExtractionSource, lease store.BotKnowledgeExtractionLease, usage store.BotUsage) error {
	r, err := knowledgeRepository(s)
	if err != nil {
		return err
	}
	return r.db.Transaction(c, func(tx botDB) error {
		v, err := r.knowledgeLease(c, tx, lease)
		if err != nil {
			return err
		}
		if v.Record.Input.Source != source {
			return store.ErrBotConflict
		}
		if v.Record.State != store.BotKnowledgeExtractionExtracting {
			return store.ErrBotConflict
		}
		saved, err := tx.ReadRun(c, source.BotID, source.RunID)
		if err != nil {
			return err
		}
		old := saved.Run.Usage
		if v.UsageBase == nil {
			base := old
			v.UsageBase = &base
			if err := tx.(botKnowledgeDB).saveKnowledge(c, *v, v.Record.Revision); err != nil {
				return err
			}
		}
		base := *v.UsageBase
		for _, pair := range [][2]int64{{usage.InputTokens, base.InputTokens}, {usage.OutputTokens, base.OutputTokens}, {usage.ToolCalls, base.ToolCalls}, {usage.RuntimeNanos, base.RuntimeNanos}} {
			if pair[0] < 0 || pair[1] < 0 || pair[0] > math.MaxInt64-pair[1] {
				return store.ErrBotInvalid
			}
		}
		if usage.CostMicros != nil && (*usage.CostMicros < 0 || (base.CostMicros != nil && (*base.CostMicros < 0 || *usage.CostMicros > math.MaxInt64-*base.CostMicros))) {
			return store.ErrBotInvalid
		}
		usage.InputTokens += base.InputTokens
		usage.OutputTokens += base.OutputTokens
		usage.ToolCalls += base.ToolCalls
		usage.RuntimeNanos += base.RuntimeNanos
		if usage.CostMicros != nil && base.CostMicros != nil {
			cost := *usage.CostMicros + *base.CostMicros
			usage.CostMicros = &cost
		} else {
			usage.CostMicros = nil
		}
		if !saved.Run.Status.Terminal() || usage.InputTokens < base.InputTokens || usage.OutputTokens < base.OutputTokens || usage.ToolCalls < base.ToolCalls || usage.RuntimeNanos < base.RuntimeNanos {
			return store.ErrBotConflict
		}
		saved.Run.Usage = usage
		var codec *botContentCodec
		switch d := tx.(type) {
		case personalBotDB:
			codec = d.contentCodec()
		case teamBotDB:
			codec = d.contentCodec()
		default:
			return store.ErrBotUnsupported
		}
		data, err := codec.encodeRun(c, *saved)
		if err != nil {
			return err
		}
		var n int
		switch d := tx.(type) {
		case personalBotDB:
			n, err = d.client.BotRun.Update().Where(personalbotrun.IDEQ(source.RunID), personalbotrun.BotIDEQ(source.BotID)).SetData(data).Save(c)
		case teamBotDB:
			n, err = d.client.BotRun.Update().Where(teambotrun.IDEQ(source.RunID), teambotrun.BotIDEQ(source.BotID)).SetData(data).Save(c)
		default:
			return store.ErrBotUnsupported
		}
		if err != nil {
			return err
		}
		if n != 1 {
			return store.ErrBotConflict
		}
		return c.Err()
	})
}

type knowledgeEnvelope struct {
	UsageBase *store.BotUsage                   `json:"usage_base,omitempty"`
	Record    store.BotKnowledgeExtraction      `json:"record"`
	Lease     store.BotKnowledgeExtractionLease `json:"lease"`
	ActorID   uuid.UUID                         `json:"actor_id"`
	RootFence int64                             `json:"root_fence"`
}
type botKnowledgePendingDB interface {
	readPendingKnowledge(context.Context, uuid.UUID, store.BotKnowledgeExtractionPendingQuery, int, uuid.UUID) ([]store.BotKnowledgeExtraction, error)
}

func (r *botRepository) ListPendingBotKnowledgeExtractions(c context.Context, id store.BotID, q store.BotKnowledgeExtractionPendingQuery) ([]store.BotKnowledgeExtraction, error) {
	if _, e := r.Get(c, id); e != nil {
		return nil, e
	}
	if q.Now.IsZero() || strings.TrimSpace(q.WorkerID) == "" {
		return nil, store.ErrBotInvalid
	}
	if strings.HasPrefix(q.Page.After, "knowledge-v1:") {
		parts := strings.Split(q.Page.After, ":")
		if len(parts) != 3 {
			return nil, store.ErrBotInvalid
		}
		seq, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || seq < 1 {
			return nil, store.ErrBotInvalid
		}
		q.AfterSequence, q.Page.After = seq, parts[2]
	}
	limit, after, e := botPage(q.Page)
	if e != nil {
		return nil, e
	}
	d, ok := r.db.(botKnowledgePendingDB)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	// Typed SQLite timestamps are stored in UTC; use the same representation for
	// lease comparisons (PostgreSQL compares the equivalent instant directly).
	q.Now = q.Now.UTC()
	return d.readPendingKnowledge(c, id, q, limit, after)
}

type botKnowledgeDB interface {
	earlierKnowledgeUnsettled(context.Context, store.BotKnowledgeExtraction) (bool, error)
	lockKnowledgeRoot(context.Context, uuid.UUID) error
	readKnowledge(context.Context, uuid.UUID, uuid.UUID) (*knowledgeEnvelope, error)
	findKnowledge(context.Context, store.BotKnowledgeExtractionSource) (*knowledgeEnvelope, error)
	saveKnowledge(context.Context, knowledgeEnvelope, int64) error
	validateKnowledgeHeads(context.Context, store.BotKnowledgeExtraction) error
	commitKnowledgeHeads(context.Context, store.BotKnowledgeExtraction) error
}

// WithBotKnowledgePublicationVerifier is trusted composition wiring. The verifier
// must resolve actual retained bytes and original expected file digests at this
// exact extraction fence; HTTP/model supplied readback is never a receipt.
func WithBotKnowledgePublicationVerifier(ctx context.Context, verify func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error) context.Context {
	return context.WithValue(ctx, knowledgeVerifierKey{}, verify)
}

type knowledgeVerifierKey struct{}
type knowledgeSourceVerifierKey struct{}

// WithBotKnowledgeSourceVerifier binds the complete redacted history, tools,
// review and prior-file snapshot to issuer-owned durable evidence. The callback
// must never accept model/caller claims as canonical evidence.
func WithBotKnowledgeSourceVerifier(ctx context.Context, verify func(context.Context, store.BotKnowledgeExtractionInput) error) context.Context {
	return context.WithValue(ctx, knowledgeSourceVerifierKey{}, verify)
}

func (r *botRepository) knowledgeAuthority(c context.Context, tx botDB, b uuid.UUID) (*botStoredRecord, uuid.UUID, error) {
	if err := c.Err(); err != nil {
		return nil, uuid.Nil, err
	}
	d, ok := tx.(botKnowledgeDB)
	if !ok {
		return nil, uuid.Nil, store.ErrBotUnsupported
	}
	if err := d.lockKnowledgeRoot(c, b); err != nil {
		return nil, uuid.Nil, err
	}
	root, err := tx.GetBot(c, b)
	if err != nil {
		return nil, uuid.Nil, err
	}
	actor, err := r.auth.authorize(c, root.Bot.OwnerID, true)
	if err != nil {
		return nil, uuid.Nil, err
	}
	if root.Metadata["restore_reconciliation_required"] == true && !trustedRestoredHomeAdmission(root) {
		return nil, uuid.Nil, store.ErrBotConflict
	}
	// Draft Bots can execute owner-admitted interactive turns. Learning those
	// turns does not activate the Bot or authorize scheduled work.
	if root.Bot.Status != store.BotActive && root.Bot.Status != store.BotPaused {
		return nil, uuid.Nil, store.ErrBotConflict
	}
	return root, actor, nil
}

// enqueueBotKnowledgeExtractionTx is the atomic CommitRun hook. Call after the
// canonical result activity has been inserted, using the redacted complete turn.
// It never claims a run lease or calls a model.
func (r *botRepository) enqueueBotKnowledgeExtractionTx(c context.Context, tx botDB, input store.BotKnowledgeExtractionInput) (*store.BotKnowledgeExtraction, error) {
	if input.Source.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	root, actor, err := r.knowledgeAuthority(c, tx, input.Source.BotID)
	if err != nil {
		return nil, err
	}
	db := tx.(botKnowledgeDB)
	if existing, e := db.findKnowledge(c, input.Source); e == nil {
		if !reflect.DeepEqual(existing.Record.Input, input) {
			return nil, store.ErrBotConflict
		}
		out := existing.Record.Clone()
		return &out, nil
	} else if !errors.Is(e, store.ErrBotNotFound) {
		return nil, e
	}
	run, err := tx.ReadRun(c, input.Source.BotID, input.Source.RunID)
	if err != nil {
		return nil, err
	}
	if !run.Run.Status.Terminal() || run.Run.FinishedAt == nil || run.CommitHash == "" || run.Run.Version != input.Source.Version || string(run.Run.Status) != input.Outcome.Status || run.Instructions != input.OwnerMessage || run.Run.Report.Summary != input.Outcome.Answer {
		return nil, fmt.Errorf("knowledge canonical run terminal=%v finished=%v commit=%v version=%v status=%v instructions=%v answer=%v: %w", run.Run.Status.Terminal(), run.Run.FinishedAt != nil, run.CommitHash != "", run.Run.Version == input.Source.Version, string(run.Run.Status) == input.Outcome.Status, run.Instructions == input.OwnerMessage, run.Run.Report.Summary == input.Outcome.Answer, store.ErrBotConflict)
	}
	activity, err := tx.FindActivity(c, input.Source.BotID, "result:"+run.Run.ID.String()+":"+knowledgeFenceString(run.Run.Lease.Fence))
	if err != nil {
		return nil, err
	}
	if activity.Sequence != input.Source.Sequence || activity.RunID == nil || *activity.RunID != input.Source.RunID || activity.Kind != store.BotActivityReport {
		return nil, fmt.Errorf("knowledge activity sequence=%v run=%v kind=%v: %w", activity.Sequence == input.Source.Sequence, activity.RunID != nil && *activity.RunID == input.Source.RunID, activity.Kind == store.BotActivityReport, store.ErrBotConflict)
	}
	if input.Source.OutcomeDigest != store.BotKnowledgeDigest(input.Outcome) {
		return nil, store.ErrBotConflict
	}
	// Validate issuer evidence before applying the trusted retention policy.
	verify, ok := c.Value(knowledgeSourceVerifierKey{}).(func(context.Context, store.BotKnowledgeExtractionInput) error)
	if !ok || verify == nil {
		return nil, store.ErrBotUnsupported
	}
	if err = verify(c, input.Clone()); err != nil {
		return nil, err
	}
	reason := ""
	if sanitize, ok := c.Value(knowledgeInputSanitizerKey{}).(knowledgeInputSanitizer); ok {
		input, reason, err = sanitize(c, input.Clone())
		if err != nil {
			return nil, err
		}
	}
	if reason == "" {
		if err := input.Validate(); err != nil {
			return nil, err
		}
	}
	d := tx.(botKnowledgeDB)
	old, err := d.findKnowledge(c, input.Source)
	if err == nil {
		if !reflect.DeepEqual(old.Record.Input, input) {
			return nil, store.ErrBotConflict
		}
		v := old.Record.Clone()
		return &v, nil
	}
	if !errors.Is(err, store.ErrBotNotFound) {
		return nil, err
	}
	v := knowledgeEnvelope{Record: store.BotKnowledgeExtraction{ID: uuid.New(), Input: input.Clone(), State: store.BotKnowledgeExtractionPending, Revision: 1}, ActorID: actor, RootFence: root.Fence}
	if reason != "" {
		v.Record.State = store.BotKnowledgeExtractionHeld
		v.Record.HoldReason = reason
	}
	if err = d.saveKnowledge(c, v, 0); err != nil {
		return nil, err
	}
	out := v.Record.Clone()
	return &out, nil
}
func (r *botRepository) EnqueueBotKnowledgeExtraction(c context.Context, input store.BotKnowledgeExtractionInput) (out *store.BotKnowledgeExtraction, err error) {
	err = r.db.Transaction(c, func(tx botDB) error {
		var e error
		out, e = r.enqueueBotKnowledgeExtractionTx(c, tx, input)
		return e
	})
	return
}
func (r *botRepository) ReadBotKnowledgeExtraction(c context.Context, s store.BotKnowledgeExtractionSource) (*store.BotKnowledgeExtraction, error) {
	if s.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	if _, e := r.Get(c, s.BotID); e != nil {
		return nil, e
	}
	d, ok := r.db.(botKnowledgeDB)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	v, e := d.findKnowledge(c, s)
	if e != nil {
		return nil, e
	}
	out := v.Record.Clone()
	return &out, nil
}
func (r *botRepository) ClaimBotKnowledgeExtraction(c context.Context, s store.BotKnowledgeExtractionSource, worker string, ttl time.Duration) (lease store.BotKnowledgeExtractionLease, err error) {
	if s.Validate() != nil || strings.TrimSpace(worker) == "" || ttl <= 0 || ttl > 5*time.Minute {
		return lease, store.ErrBotInvalid
	}
	uncertain := false
	err = r.db.Transaction(c, func(tx botDB) error {
		root, actor, e := r.knowledgeAuthority(c, tx, s.BotID)
		if e != nil {
			return e
		}
		d := tx.(botKnowledgeDB)
		v, e := d.findKnowledge(c, s)
		if e != nil {
			return e
		}
		if actor != v.ActorID {
			return store.ErrBotForbidden
		}
		now := r.clock()
		if v.Lease.Fence > 0 && now.Before(v.Lease.ExpiresAt) && !(v.Lease.WorkerID == worker && (v.Record.State == store.BotKnowledgeExtractionPrepared || v.Record.State == store.BotKnowledgeExtractionFilesReady)) {
			return store.ErrBotConflict
		}
		if v.Record.State == store.BotKnowledgeExtractionExtracting {
			old := v.Record.Revision
			v.Record.State = store.BotKnowledgeExtractionHeld
			v.Record.HoldReason = "model_uncertain"
			v.Record.Revision++
			v.Lease.ExpiresAt = now.UTC().Truncate(time.Microsecond)
			uncertain = true
			return d.saveKnowledge(c, *v, old)
		}
		switch v.Record.State {
		case store.BotKnowledgeExtractionPending, store.BotKnowledgeExtractionPrepared, store.BotKnowledgeExtractionFilesReady, store.BotKnowledgeExtractionHeld:
		default:
			return store.ErrBotConflict
		}
		if v.Record.State == store.BotKnowledgeExtractionPending || v.Record.State == store.BotKnowledgeExtractionPrepared || v.Record.State == store.BotKnowledgeExtractionFilesReady {
			if blocked, e := d.earlierKnowledgeUnsettled(c, v.Record); e != nil {
				return e
			} else if blocked {
				return store.ErrBotConflict
			}
		}
		// Canonicalize before storing typed timestamps and JSON: PostgreSQL
		// retains microseconds, while exact lease comparisons protect fences.
		// Uncertain Held may only be claimed to abort, never to regenerate.
		lease = store.BotKnowledgeExtractionLease{BotID: s.BotID, ExtractionID: v.Record.ID, WorkerID: worker, Fence: v.Lease.Fence + 1, ExpiresAt: now.Add(ttl).UTC().Truncate(time.Microsecond)}
		v.Lease = lease
		v.RootFence = root.Fence
		return d.saveKnowledge(c, *v, v.Record.Revision)
	})
	if err == nil && uncertain {
		err = store.ErrBotConflict
	}
	return
}
func (r *botRepository) knowledgeLease(c context.Context, tx botDB, l store.BotKnowledgeExtractionLease) (*knowledgeEnvelope, error) {
	root, actor, e := r.knowledgeAuthority(c, tx, l.BotID)
	if e != nil {
		return nil, e
	}
	v, e := tx.(botKnowledgeDB).readKnowledge(c, l.BotID, l.ExtractionID)
	if e != nil {
		return nil, e
	}
	if actor != v.ActorID {
		return nil, store.ErrBotForbidden
	}
	if l.Validate(r.clock()) != nil {
		return nil, store.ErrBotExpired
	}
	if v.Lease.BotID != l.BotID || v.Lease.ExtractionID != l.ExtractionID || v.Lease.WorkerID != l.WorkerID || v.Lease.Fence != l.Fence || !v.Lease.ExpiresAt.Equal(l.ExpiresAt) || root.Fence != v.RootFence {
		return nil, store.ErrBotConflict
	}
	return v, nil
}
func (r *botRepository) PrepareBotKnowledgeExtraction(c context.Context, l store.BotKnowledgeExtractionLease, revision int64, input store.BotKnowledgeExtractionInput) (out *store.BotKnowledgeExtraction, err error) {
	err = r.db.Transaction(c, func(tx botDB) error {
		v, e := r.knowledgeLease(c, tx, l)
		if e != nil {
			return e
		}
		if v.Record.State != store.BotKnowledgeExtractionPending || v.Record.Revision != revision {
			return store.ErrBotConflict
		}
		if blocked, e := tx.(botKnowledgeDB).earlierKnowledgeUnsettled(c, v.Record); e != nil {
			return e
		} else if blocked {
			return store.ErrBotConflict
		}
		if v.Record.PreparedInput != nil {
			out = &v.Record
			return nil
		}
		i := input.Clone()
		v.Record.PreparedInput = &i
		v.Record.PreparedInputDigest = store.BotKnowledgeDigest(i)
		if e := v.Record.ValidatePreparedInput(); e != nil {
			return e
		}
		v.Record.Revision++
		if e := tx.(botKnowledgeDB).saveKnowledge(c, *v, revision); e != nil {
			return e
		}
		out = &v.Record
		return nil
	})
	return
}

func (r *botRepository) BeginBotKnowledgeExtraction(c context.Context, l store.BotKnowledgeExtractionLease, revision int64) (out *store.BotKnowledgeExtraction, started bool, err error) {
	err = r.db.Transaction(c, func(tx botDB) error {
		v, e := r.knowledgeLease(c, tx, l)
		if e != nil {
			return e
		}
		if v.Record.State != store.BotKnowledgeExtractionPending {
			out = &v.Record
			return nil
		}
		if v.Record.Revision != revision {
			return store.ErrBotConflict
		}
		if blocked, e := tx.(botKnowledgeDB).earlierKnowledgeUnsettled(c, v.Record); e != nil {
			return e
		} else if blocked {
			return store.ErrBotConflict
		}
		v.Record.AttemptID = uuid.New()
		v.Record.State = store.BotKnowledgeExtractionExtracting
		v.Record.Revision++
		if e = tx.(botKnowledgeDB).saveKnowledge(c, *v, revision); e != nil {
			return e
		}
		out = &v.Record
		started = true
		return nil
	})
	return
}
func (r *botRepository) TransitionBotKnowledgeExtraction(c context.Context, q store.BotKnowledgeExtractionTransition) (out *store.BotKnowledgeExtraction, err error) {
	stale := false
	err = r.db.Transaction(c, func(tx botDB) error {
		v, e := r.knowledgeLease(c, tx, q.Lease)
		if e != nil {
			return e
		}
		if e = q.Validate(v.Record, r.clock()); e != nil {
			return e
		}
		if q.To == store.BotKnowledgeExtractionFilesReady || q.To == store.BotKnowledgeExtractionCommitted {
			if e = tx.(botKnowledgeDB).validateKnowledgeHeads(c, v.Record); e != nil {
				if !errors.Is(e, store.ErrBotKnowledgeStaleCAS) {
					return e
				}
				stale = true
				return r.holdKnowledgeStaleCAS(c, tx, v, q.Lease, q.ExpectedRevision)
			}
			verify, ok := c.Value(knowledgeVerifierKey{}).(func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error)
			if !ok || verify == nil {
				return store.ErrBotUnsupported
			}
			if e = verify(c, q.Lease, v.Record.Clone(), q.Readback); e != nil {
				return e
			}
		}
		if q.Decision != nil {
			decision := q.Decision.Clone()
			v.Record.Decision = &decision
			v.Record.DecisionDigest = q.DecisionDigest
		}
		if q.To == store.BotKnowledgeExtractionCommitted {
			if e = tx.(botKnowledgeDB).commitKnowledgeHeads(c, v.Record); e != nil {
				return e
			}
		}
		v.Record.State = q.To
		v.Record.Revision++
		v.Record.HoldReason = q.Reason
		if q.To == store.BotKnowledgeExtractionCommitted || q.To == store.BotKnowledgeExtractionNoChange || q.To == store.BotKnowledgeExtractionHeld || q.To == store.BotKnowledgeExtractionAborted {
			v.Lease.ExpiresAt = r.clock().UTC().Truncate(time.Microsecond)
		}
		if e = tx.(botKnowledgeDB).saveKnowledge(c, *v, q.ExpectedRevision); e != nil {
			return e
		}
		out = &v.Record
		return c.Err()
	})
	if err == nil && stale {
		err = store.ErrBotKnowledgeStaleCAS
	}
	return
}
