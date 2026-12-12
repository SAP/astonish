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
			b.WriteString("COALESCE(((").Ident(s.C("data")).WriteString("->>'bot_record_v2')::jsonb->'control'->>'executor_control_version')::bigint, 0) NOT IN (0, 1, 2)")
		} else {
			b.WriteString("COALESCE(json_extract(json_extract(").Ident(s.C("data")).WriteString(", '$.bot_record_v2'), '$.control.executor_control_version'), 0) NOT IN (0, 1, 2)")
		}
	})
	// V2 is deliberately selected conservatively: Go validates the complete
	// receipt/owner/epoch tuple before admission. Never exclude a row solely by
	// adding released to a NOT IN list (malformed release must remain blocking).
	v2Executor := sql.P(func(b *sql.Builder) {
		if s.Dialect() == dialect.Postgres {
			b.WriteString("COALESCE(((").Ident(s.C("data")).WriteString("->>'bot_record_v2')::jsonb->'control'->>'executor_control_version')::bigint, 0) = 2")
		} else {
			b.WriteString("COALESCE(json_extract(json_extract(").Ident(s.C("data")).WriteString(", '$.bot_record_v2'), '$.control.executor_control_version'), 0) = 2")
		}
	})
	unresolvedExecutor := sql.Or(unknownExecutorVersion, v2Executor, sql.P(func(b *sql.Builder) {
		if s.Dialect() == dialect.Postgres {
			b.WriteString("EXISTS (SELECT 1 FROM jsonb_each(COALESCE((").Ident(s.C("data")).WriteString("->>'bot_record_v2')::jsonb->'control'->'executors', '{}'::jsonb)) AS executor WHERE COALESCE(executor.value->>'State', '') NOT IN ('quiesced', 'withdrawn') AND NOT COALESCE((executor.value->>'State' = 'restored_held' AND EXISTS (SELECT 1 FROM bots AS root WHERE root.id = ").Ident(s.C("bot_id")).WriteString(" AND root.data->'bot_restored_home_admission'->>'Version' = '1' AND root.data->'bot_restored_home_admission'->'Target' = root.home_binding::jsonb AND executor.value->'Reservation'->'Home'->>'id' = root.home_binding::jsonb->>'id' AND executor.value->'Reservation'->'Home'->>'bot_id' = root.home_binding::jsonb->>'bot_id' AND executor.value->'Reservation'->'Home'->>'scope' = root.home_binding::jsonb->>'scope' AND executor.value->'Reservation'->'Home'->>'backend' = root.home_binding::jsonb->>'backend' AND executor.value->'Reservation'->'Home'->>'storage_key' <> '' AND executor.value->'Reservation'->'Home'->>'storage_key' <> root.home_binding::jsonb->>'storage_key' AND (executor.value->'Reservation'->'Home'->>'revision')::bigint > 0 AND (executor.value->'Reservation'->'Home'->>'revision')::bigint < (root.home_binding::jsonb->>'revision')::bigint AND (").Ident(s.C("data")).WriteString("->>'bot_record_v2')::jsonb->'control'->'restored_executor_admissions'->executor.key->>'Version' = '1' AND (").Ident(s.C("data")).WriteString("->>'bot_record_v2')::jsonb->'control'->'restored_executor_admissions'->executor.key->'Source' = executor.value->'Reservation'->'Home' AND (").Ident(s.C("data")).WriteString("->>'bot_record_v2')::jsonb->'control'->'restored_executor_admissions'->executor.key->'Target' = root.home_binding::jsonb)), false))")
		} else {
			b.WriteString("EXISTS (SELECT 1 FROM json_each(json_extract(json_extract(").Ident(s.C("data")).WriteString(", '$.bot_record_v2'), '$.control.executors')) AS executor WHERE COALESCE(json_extract(executor.value, '$.State'), '') NOT IN ('quiesced', 'withdrawn') AND NOT COALESCE((json_extract(executor.value, '$.State') = 'restored_held' AND EXISTS (SELECT 1 FROM bots AS root WHERE root.id = ").Ident(s.C("bot_id")).WriteString(" AND json_extract(root.data, '$.bot_restored_home_admission.Version') = 1 AND json_extract(root.home_binding, '$.id') IS NOT NULL AND json_extract(root.home_binding, '$.storage_key') <> '' AND NOT EXISTS (SELECT 1 FROM json_each(root.home_binding) AS homefield WHERE json_extract(root.data, '$.bot_restored_home_admission.Target.' || homefield.key) IS NOT homefield.value) AND json_extract(executor.value, '$.Reservation.Home.id') = json_extract(root.home_binding, '$.id') AND json_extract(executor.value, '$.Reservation.Home.bot_id') = json_extract(root.home_binding, '$.bot_id') AND json_extract(executor.value, '$.Reservation.Home.scope') = json_extract(root.home_binding, '$.scope') AND json_extract(executor.value, '$.Reservation.Home.backend') = json_extract(root.home_binding, '$.backend') AND json_extract(executor.value, '$.Reservation.Home.storage_key') <> '' AND json_extract(executor.value, '$.Reservation.Home.storage_key') <> json_extract(root.home_binding, '$.storage_key') AND json_extract(executor.value, '$.Reservation.Home.revision') > 0 AND json_extract(executor.value, '$.Reservation.Home.revision') < json_extract(root.home_binding, '$.revision') AND json_extract(json_extract(").Ident(s.C("data")).WriteString(", '$.bot_record_v2'), '$.control.restored_executor_admissions.' || '\"' || executor.key || '\"' || '.Version') = 1 AND json_extract(json_extract(").Ident(s.C("data")).WriteString(", '$.bot_record_v2'), '$.control.restored_executor_admissions.' || '\"' || executor.key || '\"' || '.Source') = json_extract(executor.value, '$.Reservation.Home') AND json_extract(json_extract(").Ident(s.C("data")).WriteString(", '$.bot_record_v2'), '$.control.restored_executor_admissions.' || '\"' || executor.key || '\"' || '.Target') = json_extract(root.data, '$.bot_restored_home_admission.Target'))), 0))")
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

// botRunCandidateControl keeps SQL selection conservative while excluding only
// fully validated historical release evidence before content hydration. SQL may
// over-select v2 rows; readers scan onward so those rows cannot consume a page.
func botRunCandidateControl(data map[string]any, kind store.BotRunCandidateKind, now time.Time) (bool, error) {
	if _, ok := data["bot_record_v2"]; !ok {
		return true, nil // Preserve the explicit legacy decoder path.
	}
	var rec botRunRecord
	if err := decodeBotRecord(data, &rec); err != nil {
		return false, err
	}
	c := rec.Control
	if err := validateBotExecutorControls(c); err != nil {
		return false, err
	}
	if c.ExecutorControlVersion != 2 || kind == store.BotRunCandidateDispatch {
		return true, nil
	}
	if kind == store.BotRunCandidatePoll && (c.Status == store.RunQueued || c.Status == store.RunWaitingApproval) {
		return true, nil
	}
	if c.Status == store.RunRunning && (kind == store.BotRunCandidatePredecessors || c.Lease.ExpiresAt.IsZero() || !c.Lease.ExpiresAt.After(now)) {
		return true, nil
	}
	return executorPredecessorRecord(rec, uuid.Nil, 0) != nil, nil
}

func (d personalBotDB) ReadRunCandidates(ctx context.Context, id uuid.UUID, kind store.BotRunCandidateKind, now time.Time, limit int, after uuid.UUID) ([]store.BotRun, error) {
	out := make([]store.BotRun, 0, limit)
	codec := pageBotContentCodec(d.contentCodec(), id)
	for len(out) < limit {
		q := d.client.BotRun.Query().Where(personalrun.BotIDEQ(id), func(s *sql.Selector) { botRunCandidatePredicate(s, kind, now) }).Order(personalent.Asc(personalrun.FieldID)).Limit(limit)
		if after != uuid.Nil {
			q.Where(personalrun.IDGT(after))
		}
		rows, err := q.All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			after = row.ID
			actionable, err := botRunCandidateControl(row.Data, kind, now)
			if err != nil {
				return nil, err
			}
			if !actionable {
				continue
			}
			r, err := decodePersonalBotRun(ctx, codec, row)
			if err != nil {
				return nil, err
			}
			out = append(out, r.Run)
			if len(out) == limit {
				return out, nil
			}
		}
		if len(rows) < limit {
			break
		}
	}
	return out, nil
}
func (d teamBotDB) ReadRunCandidates(ctx context.Context, id uuid.UUID, kind store.BotRunCandidateKind, now time.Time, limit int, after uuid.UUID) ([]store.BotRun, error) {
	out := make([]store.BotRun, 0, limit)
	codec := pageBotContentCodec(d.contentCodec(), id)
	for len(out) < limit {
		q := d.client.BotRun.Query().Where(teamrun.BotIDEQ(id), func(s *sql.Selector) { botRunCandidatePredicate(s, kind, now) }).Order(teament.Asc(teamrun.FieldID)).Limit(limit)
		if after != uuid.Nil {
			q.Where(teamrun.IDGT(after))
		}
		rows, err := q.All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			after = row.ID
			actionable, err := botRunCandidateControl(row.Data, kind, now)
			if err != nil {
				return nil, err
			}
			if !actionable {
				continue
			}
			r, err := decodeTeamBotRun(ctx, codec, row)
			if err != nil {
				return nil, err
			}
			out = append(out, r.Run)
			if len(out) == limit {
				return out, nil
			}
		}
		if len(rows) < limit {
			break
		}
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
			if e.State != store.BotExecutorWithdrawn && (e.State != store.BotExecutorQuiesced || e.Identity == nil) {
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
