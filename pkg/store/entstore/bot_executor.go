package entstore

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	personalbot "github.com/SAP/astonish/ent/personal/bot"
	personalrun "github.com/SAP/astonish/ent/personal/botrun"
	teambot "github.com/SAP/astonish/ent/team/bot"
	teamrun "github.com/SAP/astonish/ent/team/botrun"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func validateBotExecutorControls(c botRunControl) error {
	if c.ExecutorControlVersion == 0 && len(c.Executors) == 0 && len(c.RestoredExecutorAdmissions) == 0 {
		return nil
	}
	if c.ExecutorControlVersion != 1 {
		return store.ErrBotUnsupported
	}
	for fence, a := range c.RestoredExecutorAdmissions {
		e, ok := c.Executors[fence]
		if !ok || e.State != store.BotExecutorRestoredHeld || !a.valid() || a.Source != e.Reservation.Home {
			return store.ErrBotInvalid
		}
	}
	for fence, e := range c.Executors {
		r := e.Reservation
		if fence < 1 || r.Fence != fence || r.BotID != c.BotID || r.RunID != c.ID || r.Generation == uuid.Nil || r.WorkerID == "" || r.CanonicalSessionID == "" {
			return store.ErrBotInvalid
		}
		switch e.State {
		case store.BotExecutorReserved, store.BotExecutorSubmitted, store.BotExecutorWithdrawn:
			if e.Identity != nil {
				return store.ErrBotInvalid
			}
		case store.BotExecutorBound, store.BotExecutorQuiesced:
			if e.Identity == nil {
				return store.ErrBotInvalid
			}
		case store.BotExecutorRevoking, store.BotExecutorRestoredHeld:
		default:
			return store.ErrBotUnsupported
		}
		if e.Identity != nil && (e.Identity.Reservation != r || e.Identity.Backend == "" || e.Identity.DeploymentLocator == "" || e.Identity.ResourceID == "" || e.Identity.ResourceName == "") {
			return store.ErrBotInvalid
		}
	}
	return nil
}

type botExecutorDB interface {
	readExecutorRecord(context.Context, store.BotID, store.RunID) (botRunRecord, map[string]any, error)
	saveExecutorRecord(context.Context, store.BotID, store.RunID, map[string]any, botRunRecord) error
	lockExecutorRoot(context.Context, botStoredRecord) error
	executorPredecessors(context.Context, store.BotID, store.RunID, int64, ...store.BotHomeBinding) error
}

func (d personalBotDB) readExecutorRecord(ctx context.Context, id store.BotID, rid store.RunID) (botRunRecord, map[string]any, error) {
	row, err := d.client.BotRun.Query().Where(personalrun.BotIDEQ(id), personalrun.IDEQ(rid)).Only(ctx)
	if err != nil {
		return botRunRecord{}, nil, personalBotError(err)
	}
	return decodeExecutorRecord(row.Data)
}
func (d teamBotDB) readExecutorRecord(ctx context.Context, id store.BotID, rid store.RunID) (botRunRecord, map[string]any, error) {
	row, err := d.client.BotRun.Query().Where(teamrun.BotIDEQ(id), teamrun.IDEQ(rid)).Only(ctx)
	if err != nil {
		return botRunRecord{}, nil, teamBotError(err)
	}
	return decodeExecutorRecord(row.Data)
}
func decodeExecutorRecord(data map[string]any) (botRunRecord, map[string]any, error) {
	var rec botRunRecord
	err := decodeBotRecord(data, &rec)
	if err == nil {
		err = validateBotExecutorControls(rec.Control)
	}
	return rec, data, err
}
func (d personalBotDB) saveExecutorRecord(ctx context.Context, id store.BotID, rid store.RunID, old map[string]any, rec botRunRecord) error {
	if err := validateBotExecutorControls(rec.Control); err != nil {
		return err
	}
	data, err := encodeRuntimeRecord(rec)
	if err != nil {
		return err
	}
	n, err := d.client.BotRun.Update().Where(personalrun.BotIDEQ(id), personalrun.IDEQ(rid), func(s *sql.Selector) {
		s.Where(sqljson.ValueEQ(s.C("data"), old["bot_record_v2"], sqljson.Path("bot_record_v2")))
	}).SetData(data).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrBotConflict
	}
	return nil
}
func (d teamBotDB) saveExecutorRecord(ctx context.Context, id store.BotID, rid store.RunID, old map[string]any, rec botRunRecord) error {
	if err := validateBotExecutorControls(rec.Control); err != nil {
		return err
	}
	data, err := encodeRuntimeRecord(rec)
	if err != nil {
		return err
	}
	n, err := d.client.BotRun.Update().Where(teamrun.BotIDEQ(id), teamrun.IDEQ(rid), func(s *sql.Selector) {
		s.Where(sqljson.ValueEQ(s.C("data"), old["bot_record_v2"], sqljson.Path("bot_record_v2")))
	}).SetData(data).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrBotConflict
	}
	return nil
}
func (d personalBotDB) lockExecutorRoot(ctx context.Context, rec botStoredRecord) error {
	n, err := d.client.Bot.Update().Where(personalbot.IDEQ(rec.Bot.ID), personalbot.FenceEQ(rec.Fence), personalbot.RevisionEQ(rec.Bot.Revision)).SetFence(rec.Fence).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrBotConflict
	}
	return nil
}
func (d teamBotDB) lockExecutorRoot(ctx context.Context, rec botStoredRecord) error {
	n, err := d.client.Bot.Update().Where(teambot.IDEQ(rec.Bot.ID), teambot.FenceEQ(rec.Fence), teambot.RevisionEQ(rec.Bot.Revision)).SetFence(rec.Fence).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrBotConflict
	}
	return nil
}
func executorPredecessorRecord(rec botRunRecord, rid store.RunID, fence int64, homes ...store.BotHomeBinding) error {
	if err := validateBotExecutorControls(rec.Control); err != nil {
		return err
	}
	// A zero control version has no executor reservation. It cannot certify an
	// explicit physical teardown, but it is not an executor predecessor once the
	// generic cleanup path has fenced and released that logical attempt.
	if rec.Control.ExecutorControlVersion == 0 {
		return nil
	}
	for f, e := range rec.Control.Executors {
		if rec.Control.ID == rid && f == fence {
			continue
		}
		if e.State == store.BotExecutorRestoredHeld && len(homes) == 1 {
			a, ok := rec.Control.RestoredExecutorAdmissions[f]
			if ok && a.valid() && a.Source == e.Reservation.Home && a.Target == homes[0] {
				continue
			}
		}
		if e.State != store.BotExecutorQuiesced && e.State != store.BotExecutorWithdrawn {
			return store.ErrBotConflict
		}
	}
	// Legacy interrupted execution has no immutable proof and cannot be adopted.
	if rec.Control.Status == store.RunInterrupted && rec.Control.ID != rid && rec.Control.TeardownConfirmedFence != rec.Control.Lease.Fence {
		return store.ErrBotConflict
	}
	return nil
}
func legacyCleanupTeardownConfirmed(root *botStoredRecord, id store.BotID, runID store.RunID, fence int64) bool {
	if root == nil || root.Metadata == nil {
		return false
	}
	raw, ok := root.Metadata[botCleanupReceiptKey(store.BotCleanupRunTeardown)].(map[string]any)
	if !ok {
		return false
	}
	var receipt store.BotCleanupRequest
	return botDecode(raw, &receipt) == nil && receipt.Kind == store.BotCleanupRunTeardown && receipt.BotID == id && receipt.RunID == runID && receipt.RunFence == fence && receipt.Fence == fence+1
}

func (d personalBotDB) executorPredecessors(ctx context.Context, id store.BotID, rid store.RunID, fence int64, homes ...store.BotHomeBinding) error {
	root, err := d.GetBot(ctx, id)
	if err != nil {
		return err
	}
	if !trustedRestoredHomeAdmission(root) {
		homes = nil
	}
	rows, err := d.client.BotRun.Query().Where(personalrun.BotIDEQ(id), func(s *sql.Selector) {
		// Select only actionable SQL controls, never hydrate historic bodies.
		botRunCandidatePredicate(s, store.BotRunCandidatePredecessors, time.Time{})
	}).All(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		rec, _, err := decodeExecutorRecord(row.Data)
		if err != nil {
			if _, legacy := row.Data["bot_document"]; !legacy || !legacyCleanupTeardownConfirmed(root, id, row.ID, row.Fence) {
				return err
			}
			continue
		}
		if err := executorPredecessorRecord(rec, rid, fence, homes...); err != nil {
			if rec.Control.ExecutorControlVersion != 0 || !legacyCleanupTeardownConfirmed(root, id, rec.Control.ID, rec.Control.Lease.Fence) {
				return err
			}
		}
	}
	return nil
}
func (d teamBotDB) executorPredecessors(ctx context.Context, id store.BotID, rid store.RunID, fence int64, homes ...store.BotHomeBinding) error {
	root, err := d.GetBot(ctx, id)
	if err != nil {
		return err
	}
	if !trustedRestoredHomeAdmission(root) {
		homes = nil
	}
	rows, err := d.client.BotRun.Query().Where(teamrun.BotIDEQ(id), func(s *sql.Selector) { botRunCandidatePredicate(s, store.BotRunCandidatePredecessors, time.Time{}) }).All(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		rec, _, err := decodeExecutorRecord(row.Data)
		if err != nil {
			if _, legacy := row.Data["bot_document"]; !legacy || !legacyCleanupTeardownConfirmed(root, id, row.ID, row.Fence) {
				return err
			}
			continue
		}
		if err := executorPredecessorRecord(rec, rid, fence, homes...); err != nil {
			if rec.Control.ExecutorControlVersion != 0 || !legacyCleanupTeardownConfirmed(root, id, rec.Control.ID, rec.Control.Lease.Fence) {
				return err
			}
		}
	}
	return nil
}

func (r *botRepository) ReserveBotRunExecutor(ctx context.Context, lease store.BotLease, home store.BotHomeBinding) (*store.BotExecutorReservation, error) {
	var out store.BotExecutorReservation
	err := r.db.Transaction(ctx, func(tx botDB) error {
		db, ok := tx.(botExecutorDB)
		if !ok {
			return store.ErrBotUnsupported
		}
		rec, err := r.checkLease(ctx, tx, lease, r.clock())
		if err != nil {
			return err
		}
		if err = db.lockExecutorRoot(ctx, *rec); err != nil {
			return err
		}
		if rec.Bot.Home != home || home.ID == uuid.Nil || home.BotID != lease.BotID || rec.Bot.HomeSessionID == uuid.Nil {
			return store.ErrBotConflict
		}
		var selection botContentHomeSelection
		saved, ok := rec.Metadata[botContentHomeSelectionKey]
		if !ok {
			return store.ErrBotUnsupported
		}
		data, ok := saved.(map[string]any)
		if !ok {
			return store.ErrBotInvalid
		}
		if err = botDecode(data, &selection); err != nil {
			return err
		}
		if selection.Home != home || selection.Binding.Validate() != nil {
			return store.ErrBotConflict
		}
		if err = db.executorPredecessors(ctx, lease.BotID, lease.RunID, lease.Fence, home); err != nil {
			return err
		}
		run, old, err := db.readExecutorRecord(ctx, lease.BotID, lease.RunID)
		if err != nil {
			return err
		}
		if e, ok := run.Control.Executors[lease.Fence]; ok {
			if e.State != store.BotExecutorReserved || e.Reservation.WorkerID != lease.WorkerID || e.Reservation.Home != home {
				return store.ErrBotConflict
			}
			out = e.Reservation
			return nil
		}
		s := selection.Binding.Scope
		out = store.BotExecutorReservation{BotID: lease.BotID, RunID: lease.RunID, Fence: lease.Fence, WorkerID: lease.WorkerID, Home: home, Generation: uuid.New(), CanonicalSessionID: rec.Bot.HomeSessionID.String(), HomeScope: store.BotExecutorHomeScope{OrgID: s.OrgID, TeamID: s.TeamID, UserID: s.UserID, BotID: s.BotID}}
		run.Control.ExecutorControlVersion = 1
		if run.Control.Executors == nil {
			run.Control.Executors = map[int64]store.BotExecutorControl{}
		}
		run.Control.Executors[lease.Fence] = store.BotExecutorControl{Reservation: out, State: store.BotExecutorReserved}
		return db.saveExecutorRecord(ctx, lease.BotID, lease.RunID, old, run)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Two transactions are intentional: even a failed identity-recording commit
// leaves a durable Submitted record. Never roll back submission with backend work.
func (r *botRepository) WithBotRunExecutorCommit(ctx context.Context, reservation store.BotExecutorReservation, callback func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	if callback == nil {
		return nil, store.ErrBotInvalid
	}
	lease := store.BotLease{BotID: reservation.BotID, RunID: reservation.RunID, Fence: reservation.Fence, WorkerID: reservation.WorkerID}
	admission := func(tx botDB, expected store.BotExecutorState) (botExecutorDB, botRunRecord, map[string]any, error) {
		db, ok := tx.(botExecutorDB)
		if !ok {
			return nil, botRunRecord{}, nil, store.ErrBotUnsupported
		}
		rec, err := r.checkLease(ctx, tx, lease, r.clock())
		if err != nil {
			return nil, botRunRecord{}, nil, err
		}
		if err = db.lockExecutorRoot(ctx, *rec); err != nil {
			return nil, botRunRecord{}, nil, err
		}
		if rec.Bot.Home != reservation.Home || rec.Bot.HomeSessionID.String() != reservation.CanonicalSessionID {
			return nil, botRunRecord{}, nil, store.ErrBotConflict
		}
		run, old, err := db.readExecutorRecord(ctx, reservation.BotID, reservation.RunID)
		if err != nil {
			return nil, run, old, err
		}
		e, ok := run.Control.Executors[reservation.Fence]
		if !ok || e.Reservation != reservation || e.State != expected {
			return nil, run, old, store.ErrBotConflict
		}
		return db, run, old, nil
	}
	if err := r.db.Transaction(ctx, func(tx botDB) error {
		db, run, old, err := admission(tx, store.BotExecutorReserved)
		if err != nil {
			return err
		}
		e := run.Control.Executors[reservation.Fence]
		e.State = store.BotExecutorSubmitted
		run.Control.Executors[reservation.Fence] = e
		return db.saveExecutorRecord(ctx, reservation.BotID, reservation.RunID, old, run)
	}); err != nil {
		return nil, err
	}
	var out *store.BotExecutorIdentity
	err := r.db.Transaction(ctx, func(tx botDB) error {
		db, run, old, err := admission(tx, store.BotExecutorSubmitted)
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		identity, err := callback()
		if err != nil {
			return err
		}
		if identity == nil || identity.Reservation != reservation {
			return store.ErrBotConflict
		}
		e := run.Control.Executors[reservation.Fence]
		e.State, e.Identity = store.BotExecutorBound, identity
		run.Control.Executors[reservation.Fence] = e
		if err = db.saveExecutorRecord(ctx, reservation.BotID, reservation.RunID, old, run); err != nil {
			return err
		}
		out = identity
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
func (r *botRepository) GetBotRunExecutor(ctx context.Context, id store.BotID, rid store.RunID, fence int64) (*store.BotExecutorControl, error) {
	if fence < 1 {
		return nil, store.ErrBotInvalid
	}
	root, err := r.db.GetBot(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.executorCleanupAuth(ctx) != nil {
		if _, err := r.auth.authorize(ctx, root.Bot.OwnerID, false); err != nil {
			return nil, err
		}
	} else if r.auth.scope == store.BotScopePersonal && root.Bot.OwnerID.String() != r.auth.userID {
		return nil, store.ErrBotForbidden
	}
	db, ok := r.db.(botExecutorDB)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	run, _, err := db.readExecutorRecord(ctx, id, rid)
	if err != nil {
		return nil, err
	}
	e, ok := run.Control.Executors[fence]
	if !ok {
		return nil, store.ErrBotNotFound
	}
	return &e, nil
}
func (r *botRepository) executorCleanupAuth(ctx context.Context) error {
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Validate() != nil || p.Kind != execution.PrincipalKindService || p.Subject != "" || p.Surface != execution.SurfaceCode || !p.HasScope(store.BotCleanupScope) || p.OrgSlug != r.auth.orgSlug || r.auth.teamSlug != "" && p.TeamSlug != r.auth.teamSlug {
		return store.ErrBotForbidden
	}
	return nil
}
func (r *botRepository) BeginBotRunExecutorRevocation(ctx context.Context, id store.BotID, rid store.RunID, fence int64) (*store.BotExecutorControl, error) {
	if err := r.executorCleanupAuth(ctx); err != nil {
		return nil, err
	}
	var out store.BotExecutorControl
	err := r.db.Transaction(ctx, func(tx botDB) error {
		db, ok := tx.(botExecutorDB)
		if !ok {
			return store.ErrBotUnsupported
		}
		rec, err := tx.GetBot(ctx, id)
		if err != nil {
			return err
		}
		if r.auth.scope == store.BotScopePersonal && rec.Bot.OwnerID.String() != r.auth.userID {
			return store.ErrBotForbidden
		}
		if err = db.lockExecutorRoot(ctx, *rec); err != nil {
			return err
		}
		// SQL exclusion must already have invalidated the leased writer.
		if rec.Fence <= fence {
			return store.ErrBotConflict
		}
		run, old, err := db.readExecutorRecord(ctx, id, rid)
		if err != nil {
			return err
		}
		e, ok := run.Control.Executors[fence]
		if !ok {
			return store.ErrBotNotFound
		}
		switch e.State {
		case store.BotExecutorReserved:
			if e.Identity != nil {
				return store.ErrBotConflict
			}
			e.State = store.BotExecutorWithdrawn
		case store.BotExecutorSubmitted, store.BotExecutorBound:
			e.State = store.BotExecutorRevoking
		case store.BotExecutorRevoking, store.BotExecutorQuiesced, store.BotExecutorWithdrawn:
		case store.BotExecutorRestoredHeld:
			return store.ErrBotConflict
		default:
			return store.ErrBotUnsupported
		}
		run.Control.Executors[fence] = e
		out = e
		return db.saveExecutorRecord(ctx, id, rid, old, run)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}
func (r *botRepository) ConfirmBotRunExecutorQuiesced(ctx context.Context, identity store.BotExecutorIdentity) error {
	if err := r.executorCleanupAuth(ctx); err != nil {
		return err
	}
	verify, ok := store.BotExecutorQuiescenceVerifierFromContext(ctx)
	if !ok {
		return store.ErrBotForbidden
	}
	q := identity.Reservation
	check := func(tx botDB) (botExecutorDB, botRunRecord, map[string]any, error) {
		db, ok := tx.(botExecutorDB)
		if !ok {
			return nil, botRunRecord{}, nil, store.ErrBotUnsupported
		}
		root, err := tx.GetBot(ctx, q.BotID)
		if err != nil {
			return nil, botRunRecord{}, nil, err
		}
		if r.auth.scope == store.BotScopePersonal && root.Bot.OwnerID.String() != r.auth.userID {
			return nil, botRunRecord{}, nil, store.ErrBotForbidden
		}
		rec, old, err := db.readExecutorRecord(ctx, q.BotID, q.RunID)
		if err != nil {
			return nil, rec, old, err
		}
		e, ok := rec.Control.Executors[q.Fence]
		if !ok || e.Reservation != q || e.Identity == nil || !reflect.DeepEqual(*e.Identity, identity) || (e.State != store.BotExecutorRevoking && e.State != store.BotExecutorQuiesced) {
			return nil, rec, old, store.ErrBotConflict
		}
		return db, rec, old, nil
	}
	if _, _, _, err := check(r.db); err != nil {
		return err
	}
	if err := verify(ctx, identity); err != nil {
		return fmt.Errorf("verify executor quiescence: %w", err)
	}
	return r.db.Transaction(ctx, func(tx botDB) error {
		db, rec, old, err := check(tx)
		if err != nil {
			return err
		}
		e := rec.Control.Executors[q.Fence]
		e.State = store.BotExecutorQuiesced
		rec.Control.Executors[q.Fence] = e
		return db.saveExecutorRecord(ctx, q.BotID, q.RunID, old, rec)
	})
}

var _ store.BotRunExecutorStore = (*personalBotStore)(nil)
var _ store.BotRunExecutorStore = (*teamBotStore)(nil)

func (s *personalBotStore) ReserveBotRunExecutor(c context.Context, l store.BotLease, h store.BotHomeBinding) (*store.BotExecutorReservation, error) {
	return s.repository().ReserveBotRunExecutor(c, l, h)
}
func (s *teamBotStore) ReserveBotRunExecutor(c context.Context, l store.BotLease, h store.BotHomeBinding) (*store.BotExecutorReservation, error) {
	return s.repository().ReserveBotRunExecutor(c, l, h)
}
func (s *personalBotStore) WithBotRunExecutorCommit(c context.Context, r store.BotExecutorReservation, f func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	return s.repository().WithBotRunExecutorCommit(c, r, f)
}
func (s *teamBotStore) WithBotRunExecutorCommit(c context.Context, r store.BotExecutorReservation, f func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	return s.repository().WithBotRunExecutorCommit(c, r, f)
}
func (s *personalBotStore) GetBotRunExecutor(c context.Context, b store.BotID, r store.RunID, f int64) (*store.BotExecutorControl, error) {
	return s.repository().GetBotRunExecutor(c, b, r, f)
}
func (s *teamBotStore) GetBotRunExecutor(c context.Context, b store.BotID, r store.RunID, f int64) (*store.BotExecutorControl, error) {
	return s.repository().GetBotRunExecutor(c, b, r, f)
}
func (s *personalBotStore) BeginBotRunExecutorRevocation(c context.Context, b store.BotID, r store.RunID, f int64) (*store.BotExecutorControl, error) {
	return s.repository().BeginBotRunExecutorRevocation(c, b, r, f)
}
func (s *teamBotStore) BeginBotRunExecutorRevocation(c context.Context, b store.BotID, r store.RunID, f int64) (*store.BotExecutorControl, error) {
	return s.repository().BeginBotRunExecutorRevocation(c, b, r, f)
}
func (s *personalBotStore) ConfirmBotRunExecutorQuiesced(c context.Context, i store.BotExecutorIdentity) error {
	return s.repository().ConfirmBotRunExecutorQuiesced(c, i)
}
func (s *teamBotStore) ConfirmBotRunExecutorQuiesced(c context.Context, i store.BotExecutorIdentity) error {
	return s.repository().ConfirmBotRunExecutorQuiesced(c, i)
}

// Retain immutable source locators as evidence, never transfer deletion authority.
func holdRestoredExecutorRow(row map[string]any) error {
	data, err := restoredBotDocument(row["data"])
	if err != nil {
		return err
	}
	if _, ok := data["bot_record_v2"]; !ok {
		return nil
	}
	rec, _, err := decodeExecutorRecord(data)
	if err != nil {
		return err
	}
	if err = holdRestoredBotExecutors(&rec.Control); err != nil {
		return err
	}
	row["data"], err = encodeRuntimeRecord(rec)
	return err
}

// Retain immutable source locators as evidence, never transfer deletion authority.
func holdRestoredBotExecutors(c *botRunControl) error {
	if err := validateBotExecutorControls(*c); err != nil {
		return err
	}
	c.TeardownConfirmedFence = 0
	c.RestoredExecutorAdmissions = nil
	for fence, e := range c.Executors {
		e.State = store.BotExecutorRestoredHeld
		c.Executors[fence] = e
	}
	return nil
}
