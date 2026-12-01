package entstore

import (
	"context"
	"entgo.io/ent/dialect/sql/sqljson"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	personalent "github.com/SAP/astonish/ent/personal"
	personalrun "github.com/SAP/astonish/ent/personal/botrun"
	teament "github.com/SAP/astonish/ent/team"
	teamrun "github.com/SAP/astonish/ent/team/botrun"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type botRunCandidateDB interface {
	ReadRunCandidates(context.Context, uuid.UUID, store.BotRunCandidateKind, time.Time, int, uuid.UUID) ([]store.BotRun, error)
}

func (s *personalBotStore) ListBotRunCandidates(ctx context.Context, id store.BotID, q store.BotRunCandidateQuery) ([]store.BotRun, error) {
	return s.repository().ListBotRunCandidates(ctx, id, q)
}
func (s *teamBotStore) ListBotRunCandidates(ctx context.Context, id store.BotID, q store.BotRunCandidateQuery) ([]store.BotRun, error) {
	return s.repository().ListBotRunCandidates(ctx, id, q)
}
func (r *botRepository) ListBotRunCandidates(ctx context.Context, id store.BotID, q store.BotRunCandidateQuery) ([]store.BotRun, error) {
	if _, err := r.Get(ctx, id); err != nil {
		return nil, err
	}
	if !q.Kind.Valid() || q.Now.IsZero() {
		return nil, store.ErrBotInvalid
	}
	limit, after, err := botPage(q.Page)
	if err != nil {
		return nil, err
	}
	db, ok := r.db.(botRunCandidateDB)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	return db.ReadRunCandidates(ctx, id, q.Kind, q.Now, limit, after)
}

// All predicates, the cursor and limit are applied before runtime body hydration.
// Status indexes narrow the scan; historical Interrupted rows still require a
// private-control JSON comparison. Missing markers are deliberately unconfirmed.
func botRunCandidatePredicate(s *sql.Selector, kind store.BotRunCandidateKind, now time.Time) {
	unconfirmed := sql.P(func(b *sql.Builder) {
		if s.Dialect() == dialect.Postgres {
			b.WriteString("COALESCE(((").Ident(s.C("data")).WriteString("->>'bot_record_v2')::jsonb->'control'->>'teardown_confirmed_fence')::bigint, 0)")
		} else {
			b.WriteString("COALESCE(json_extract(json_extract(").Ident(s.C("data")).WriteString(", '$.bot_record_v2'), '$.control.teardown_confirmed_fence'), 0)")
		}
		b.WriteString(" <> ").Ident(s.C("fence"))
	})
	unknownExecutorVersion := sql.P(func(b *sql.Builder) {
		if s.Dialect() == dialect.Postgres {
			b.WriteString("COALESCE(((").Ident(s.C("data")).WriteString("->>'bot_record_v2')::jsonb->'control'->>'executor_control_version')::bigint, 0) NOT IN (0, 1)")
		} else {
			b.WriteString("COALESCE(json_extract(json_extract(").Ident(s.C("data")).WriteString(", '$.bot_record_v2'), '$.control.executor_control_version'), 0) NOT IN (0, 1)")
		}
	})
	unresolvedExecutor := sql.Or(unknownExecutorVersion, sql.P(func(b *sql.Builder) {
		if s.Dialect() == dialect.Postgres {
			b.WriteString("EXISTS (SELECT 1 FROM jsonb_each(COALESCE((").Ident(s.C("data")).WriteString("->>'bot_record_v2')::jsonb->'control'->'executors', '{}'::jsonb)) AS executor WHERE executor.value->>'State' IS DISTINCT FROM 'quiesced')")
		} else {
			b.WriteString("EXISTS (SELECT 1 FROM json_each(json_extract(json_extract(").Ident(s.C("data")).WriteString(", '$.bot_record_v2'), '$.control.executors')) AS executor WHERE COALESCE(json_extract(executor.value, '$.State'), '') <> 'quiesced')")
		}
	}))
	interrupted := sql.And(sql.EQ(s.C("status"), string(store.RunInterrupted)), sql.Or(sql.LTE(s.C("fence"), 0), unconfirmed))
	running := sql.EQ(s.C("status"), string(store.RunRunning))
	if kind != store.BotRunCandidatePredecessors {
		running = sql.And(running, sql.Or(sql.IsNull(s.C("lease_expires_at")), sql.LTE(s.C("lease_expires_at"), now)))
	}
	switch kind {
	case store.BotRunCandidateDispatch:
		s.Where(sql.EQ(s.C("status"), string(store.RunQueued)))
	case store.BotRunCandidatePoll:
		s.Where(sql.Or(sql.In(s.C("status"), string(store.RunQueued), string(store.RunWaitingApproval)), running, interrupted, unresolvedExecutor))
	default:
		s.Where(sql.Or(running, interrupted, unresolvedExecutor))
	}
}
func (d personalBotDB) ReadRunCandidates(ctx context.Context, id uuid.UUID, kind store.BotRunCandidateKind, now time.Time, limit int, after uuid.UUID) ([]store.BotRun, error) {
	q := d.client.BotRun.Query().Where(personalrun.BotIDEQ(id), func(s *sql.Selector) { botRunCandidatePredicate(s, kind, now) }).Order(personalent.Asc(personalrun.FieldID)).Limit(limit)
	if after != uuid.Nil {
		q.Where(personalrun.IDGT(after))
	}
	rows, err := q.All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]store.BotRun, 0, len(rows))
	codec := pageBotContentCodec(d.contentCodec(), id)
	for _, row := range rows {
		r, err := decodePersonalBotRun(ctx, codec, row)
		if err != nil {
			return nil, err
		}
		out = append(out, r.Run)
	}
	return out, nil
}
func (d teamBotDB) ReadRunCandidates(ctx context.Context, id uuid.UUID, kind store.BotRunCandidateKind, now time.Time, limit int, after uuid.UUID) ([]store.BotRun, error) {
	q := d.client.BotRun.Query().Where(teamrun.BotIDEQ(id), func(s *sql.Selector) { botRunCandidatePredicate(s, kind, now) }).Order(teament.Asc(teamrun.FieldID)).Limit(limit)
	if after != uuid.Nil {
		q.Where(teamrun.IDGT(after))
	}
	rows, err := q.All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]store.BotRun, 0, len(rows))
	codec := pageBotContentCodec(d.contentCodec(), id)
	for _, row := range rows {
		r, err := decodeTeamBotRun(ctx, codec, row)
		if err != nil {
			return nil, err
		}
		out = append(out, r.Run)
	}
	return out, nil
}

// Teardown proofs alter only private SQL control. No runtime body, logical
// digest, root fence or predecessor barrier is rewritten by this operation.
type botRunTeardownDB interface {
	SaveRunTeardown(context.Context, store.BotRunTeardownConfirmation) error
}

func teardownControlData(data map[string]any, q store.BotRunTeardownConfirmation) (map[string]any, error) {
	var record botRunRecord
	if err := decodeBotRecord(data, &record); err != nil {
		return nil, err
	}
	c := record.Control
	if err := validateBotExecutorControls(c); err != nil {
		return nil, err
	}
	if c.ExecutorControlVersion != 0 {
		matched := false
		for fence, e := range c.Executors {
			if e.State != store.BotExecutorQuiesced || e.Identity == nil {
				return nil, store.ErrBotConflict
			}
			if fence == q.RunFence {
				matched = true
			}
		}
		if !matched {
			return nil, store.ErrBotConflict
		}
		// Only exact current fence can replace a historical marker.
		if c.Lease.Fence == q.RunFence {
			c.TeardownConfirmedFence = 0
		}
	}
	if c.BotID != q.BotID || c.ID != q.RunID || c.SessionID != q.SessionID || c.TeardownConfirmedFence < 0 || c.TeardownConfirmedFence != 0 && c.TeardownConfirmedFence != q.RunFence {
		return nil, store.ErrBotConflict
	}
	if err := validateRuntimePayload(record.botRuntimeInline); err != nil {
		return nil, err
	}
	record.Control.TeardownConfirmedFence = q.RunFence
	return encodeRuntimeRecord(record)
}
func (d personalBotDB) SaveRunTeardown(ctx context.Context, q store.BotRunTeardownConfirmation) error {
	row, err := d.client.BotRun.Query().Where(personalrun.BotIDEQ(q.BotID), personalrun.IDEQ(q.RunID), personalrun.SessionIDEQ(q.SessionID.String()), personalrun.FenceEQ(q.RunFence), personalrun.StatusEQ(personalrun.StatusInterrupted)).Only(ctx)
	if err != nil {
		return personalBotError(err)
	}
	data, err := teardownControlData(row.Data, q)
	if err != nil {
		return err
	}
	n, err := d.client.BotRun.Update().Where(personalrun.BotIDEQ(q.BotID), personalrun.IDEQ(q.RunID), personalrun.SessionIDEQ(q.SessionID.String()), personalrun.FenceEQ(q.RunFence), personalrun.StatusEQ(personalrun.StatusInterrupted), func(s *sql.Selector) {
		s.Where(sqljson.ValueEQ(s.C("data"), row.Data["bot_record_v2"], sqljson.Path("bot_record_v2")))
	}).SetData(data).Save(ctx)
	if err != nil {
		return personalBotError(err)
	}
	if n != 1 {
		return store.ErrBotConflict
	}
	return nil
}
func (d teamBotDB) SaveRunTeardown(ctx context.Context, q store.BotRunTeardownConfirmation) error {
	row, err := d.client.BotRun.Query().Where(teamrun.BotIDEQ(q.BotID), teamrun.IDEQ(q.RunID), teamrun.SessionIDEQ(q.SessionID.String()), teamrun.FenceEQ(q.RunFence), teamrun.StatusEQ(teamrun.StatusInterrupted)).Only(ctx)
	if err != nil {
		return teamBotError(err)
	}
	data, err := teardownControlData(row.Data, q)
	if err != nil {
		return err
	}
	n, err := d.client.BotRun.Update().Where(teamrun.BotIDEQ(q.BotID), teamrun.IDEQ(q.RunID), teamrun.SessionIDEQ(q.SessionID.String()), teamrun.FenceEQ(q.RunFence), teamrun.StatusEQ(teamrun.StatusInterrupted), func(s *sql.Selector) {
		s.Where(sqljson.ValueEQ(s.C("data"), row.Data["bot_record_v2"], sqljson.Path("bot_record_v2")))
	}).SetData(data).Save(ctx)
	if err != nil {
		return teamBotError(err)
	}
	if n != 1 {
		return store.ErrBotConflict
	}
	return nil
}
