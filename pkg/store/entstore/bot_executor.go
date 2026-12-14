package entstore

import (
	"context"
	"encoding/json"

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
	if c.ExecutorControlVersion == 0 && len(c.Executors) == 0 && len(c.RestoredExecutorAdmissions) == 0 && len(c.Compute) == 0 {
		return nil
	}
	if c.ExecutorControlVersion != 1 && c.ExecutorControlVersion != 2 {
		return store.ErrBotUnsupported
	}
	if err := validateBotComputeSlots(c); err != nil {
		return err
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
		if c.ExecutorControlVersion != 2 && e.State == botExecutorReleased {
			return store.ErrBotInvalid
		}
		switch e.State {
		case store.BotExecutorReserved, store.BotExecutorSubmitted, store.BotExecutorWithdrawn:
			if e.Identity != nil {
				return store.ErrBotInvalid
			}
		case store.BotExecutorBound, store.BotExecutorQuiesced, botExecutorReleased:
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
	// A version-zero record has no immutable executor identity. It is therefore
	// a predecessor until its exact generic teardown receipt is durably recorded
	// on the root; missing executor metadata is never proof of no compute.
	for f, e := range rec.Control.Executors {
		if rec.Control.ID == rid && f == fence {
			continue
		}
		if e.State == store.BotExecutorRestoredHeld && len(homes) == 1 && rec.Control.Compute[f].Intent == nil {
			a, ok := rec.Control.RestoredExecutorAdmissions[f]
			if ok && a.valid() && a.Source == e.Reservation.Home && a.Target == homes[0] {
				continue
			}
		}
		if e.State == botExecutorReleased && cValidRelease(rec.Control, f) {
			continue
		}
		if e.State != store.BotExecutorQuiesced && e.State != store.BotExecutorWithdrawn {
			return store.ErrBotConflict
		}
	}
	// Legacy interrupted execution has no immutable proof and cannot be adopted.
	if rec.Control.Status == store.RunInterrupted && rec.Control.ID != rid && rec.Control.TeardownConfirmedFence != rec.Control.Lease.Fence && !cValidRelease(rec.Control, rec.Control.Lease.Fence) {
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
		if run.Control.ExecutorControlVersion == 0 {
			run.Control.ExecutorControlVersion = 1
		}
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
		prior, err := readBotComputeControl(rec)
		if err != nil {
			return nil, run, old, err
		}
		if ownership, ok := ctx.Value(botComputeOwnershipKey{}).(store.BotExecutorOwnership); ok {
			owner := reservation.HomeScope.UserID
			if ownership.Scope == store.BotScopeTeam {
				owner = reservation.HomeScope.TeamID
			}
			if ownership.Scope != reservation.Home.Scope || ownership.OrgID != reservation.HomeScope.OrgID || ownership.OwnerID != owner {
				return nil, run, old, store.ErrBotForbidden
			}
			if expected == store.BotExecutorSubmitted {
				if prior == nil || prior.State != store.BotExecutorSubmitted || prior.Slot.Ownership != ownership || prior.Slot.Reservation != reservation {
					return nil, run, old, store.ErrBotConflict
				}
			} else if prior != nil && (prior.State != botExecutorReleased || prior.Slot.Ownership != ownership || prior.Slot.Release == nil || prior.Slot.Epoch == ^uint64(0)) {
				return nil, run, old, store.ErrBotConflict
			}
		} else if prior != nil {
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
		if ownership, ok := ctx.Value(botComputeOwnershipKey{}).(store.BotExecutorOwnership); ok {
			root, err := tx.GetBot(ctx, reservation.BotID)
			if err != nil {
				return err
			}
			prior, err := readBotComputeControl(root)
			if err != nil {
				return err
			}
			slot := botComputeSlot{Ownership: ownership, Epoch: 1, Reservation: reservation, OperationID: uuid.New()}
			if prior != nil {
				slot.Epoch = prior.Slot.Epoch + 1
				slot.PreviousRelease = prior.Slot.Release
			}
			run.Control.ExecutorControlVersion = 2
			if run.Control.Compute == nil {
				run.Control.Compute = map[int64]botComputeSlot{}
			}
			run.Control.Compute[reservation.Fence] = slot
			if err = saveBotComputeControl(ctx, tx, root, botComputeControl{Version: 2, State: store.BotExecutorSubmitted, Slot: slot}); err != nil {
				return err
			}
		}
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
		if ownership, ok := ctx.Value(botComputeOwnershipKey{}).(store.BotExecutorOwnership); ok {
			root, err := tx.GetBot(ctx, reservation.BotID)
			if err != nil {
				return err
			}
			owner := reservation.HomeScope.UserID
			if ownership.Scope == store.BotScopeTeam {
				owner = reservation.HomeScope.TeamID
			}
			if ownership.Scope != reservation.Home.Scope || ownership.OrgID != reservation.HomeScope.OrgID || ownership.OwnerID != owner {
				return store.ErrBotForbidden
			}
			prior, err := readBotComputeControl(root)
			if err != nil {
				return err
			}
			if prior == nil || prior.State != store.BotExecutorSubmitted || prior.Slot.Ownership != ownership || prior.Slot.Reservation != reservation {
				return store.ErrBotConflict
			}
			slot := prior.Slot
			run.Control.ExecutorControlVersion = 2
			if run.Control.Compute == nil {
				run.Control.Compute = map[int64]botComputeSlot{}
			}
			run.Control.Compute[reservation.Fence] = slot
			if err = saveBotComputeControl(ctx, tx, root, botComputeControl{Version: 2, State: store.BotExecutorBound, Slot: slot}); err != nil {
				return err
			}
		} else {
			root, err := tx.GetBot(ctx, reservation.BotID)
			if err != nil {
				return err
			}
			prior, err := readBotComputeControl(root)
			if err != nil {
				return err
			}
			if prior != nil {
				return store.ErrBotConflict
			}
		}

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
		case store.BotExecutorRestoredHeld, botExecutorReleased:
			return store.ErrBotConflict
		default:
			return store.ErrBotUnsupported
		}
		if slot, ok := run.Control.Compute[fence]; ok && e.State == store.BotExecutorRevoking {
			compute, err := readBotComputeControl(rec)
			if err != nil {
				return err
			}
			if compute == nil || compute.State == store.BotExecutorRestoredHeld || !reflect.DeepEqual(compute.Slot, slot) {
				return store.ErrBotConflict
			}
			compute.State = store.BotExecutorRevoking
			if err = saveBotComputeControl(ctx, tx, rec, *compute); err != nil {
				return err
			}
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
		if slot, present := rec.Control.Compute[q.Fence]; present && e.State != store.BotExecutorQuiesced {
			compute, err := readBotComputeControl(root)
			if err != nil {
				return nil, rec, old, err
			}
			if compute == nil || compute.State != store.BotExecutorRevoking || !reflect.DeepEqual(compute.Slot, slot) {
				return nil, rec, old, store.ErrBotConflict
			}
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
		if slot, ok := rec.Control.Compute[q.Fence]; ok && e.State != store.BotExecutorQuiesced {
			root, err := tx.GetBot(ctx, q.BotID)
			if err != nil {
				return err
			}
			prior, err := readBotComputeControl(root)
			if err != nil {
				return err
			}
			if prior == nil || !reflect.DeepEqual(prior.Slot, slot) {
				return store.ErrBotConflict
			}
			if err = db.lockExecutorRoot(ctx, *root); err != nil {
				return err
			}
			// Remove only the exact destroyed incarnation; retained files are untouched.
			data := make(map[string]any, len(root.Metadata))
			for k, v := range root.Metadata {
				if k != botComputeControlKey {
					data[k] = v
				}
			}
			switch d := tx.(type) {
			case personalBotDB:
				err = d.client.Bot.UpdateOneID(q.BotID).SetData(data).Exec(ctx)
			case teamBotDB:
				err = d.client.Bot.UpdateOneID(q.BotID).SetData(data).Exec(ctx)
			}
			if err != nil {
				return err
			}
			slot.OperationID = uuid.Nil
			slot.IdleSince, slot.IdleDeadline = time.Time{}, time.Time{}
			rec.Control.Compute[q.Fence] = slot
		}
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

// ConfirmBotRunExecutorSubmissionAbsent settles one SQL-excluded, identityless
// Revoking submission. The trusted backend verifier observes (never deletes)
// that no object for the exact persisted intent exists; only then is the
// exact slot withdrawn. Name-only or unverified uncertainty stays fenced.
func (r *botRepository) ConfirmBotRunExecutorSubmissionAbsent(ctx context.Context, q store.BotExecutorReservation) error {
	if err := r.executorCleanupAuth(ctx); err != nil {
		return err
	}
	verify, ok := store.BotExecutorSubmissionAbsenceVerifierFromContext(ctx)
	if !ok {
		return store.ErrBotForbidden
	}
	check := func(tx botDB) (botExecutorDB, *botStoredRecord, botRunRecord, map[string]any, botComputeSlot, error) {
		db, ok := tx.(botExecutorDB)
		if !ok {
			return nil, nil, botRunRecord{}, nil, botComputeSlot{}, store.ErrBotUnsupported
		}
		root, err := tx.GetBot(ctx, q.BotID)
		if err != nil {
			return nil, nil, botRunRecord{}, nil, botComputeSlot{}, err
		}
		if r.auth.scope == store.BotScopePersonal && root.Bot.OwnerID.String() != r.auth.userID {
			return nil, nil, botRunRecord{}, nil, botComputeSlot{}, store.ErrBotForbidden
		}
		// SQL exclusion must already have invalidated the submitting writer.
		if root.Fence <= q.Fence {
			return nil, nil, botRunRecord{}, nil, botComputeSlot{}, store.ErrBotConflict
		}
		rec, old, err := db.readExecutorRecord(ctx, q.BotID, q.RunID)
		if err != nil {
			return nil, nil, rec, old, botComputeSlot{}, err
		}
		e, ok := rec.Control.Executors[q.Fence]
		slot, present := rec.Control.Compute[q.Fence]
		if !ok || e.Reservation != q || e.State != store.BotExecutorRevoking || e.Identity != nil || !present || slot.Intent == nil || slot.Reservation != q {
			return nil, nil, rec, old, slot, store.ErrBotConflict
		}
		compute, err := readBotComputeControl(root)
		if err != nil {
			return nil, nil, rec, old, slot, err
		}
		if compute != nil && compute.Slot.Reservation == q && (compute.State != store.BotExecutorRevoking || !reflect.DeepEqual(compute.Slot, slot)) {
			return nil, nil, rec, old, slot, store.ErrBotConflict
		}
		return db, root, rec, old, slot, nil
	}
	_, _, _, _, slot, err := check(r.db)
	if err != nil {
		return err
	}
	if err := verify(ctx, q, *slot.Intent); err != nil {
		return fmt.Errorf("verify executor submission absence: %w", err)
	}
	return r.db.Transaction(ctx, func(tx botDB) error {
		db, root, rec, old, current, err := check(tx)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, slot) {
			return store.ErrBotConflict
		}
		if err = db.lockExecutorRoot(ctx, *root); err != nil {
			return err
		}
		if compute, err := readBotComputeControl(root); err != nil {
			return err
		} else if compute != nil && compute.Slot.Reservation == q {
			// Remove only this exact uncertain slot; retained files are untouched.
			data := make(map[string]any, len(root.Metadata))
			for k, v := range root.Metadata {
				if k != botComputeControlKey {
					data[k] = v
				}
			}
			switch d := tx.(type) {
			case personalBotDB:
				err = d.client.Bot.UpdateOneID(q.BotID).SetData(data).Exec(ctx)
			case teamBotDB:
				err = d.client.Bot.UpdateOneID(q.BotID).SetData(data).Exec(ctx)
			default:
				err = store.ErrBotUnsupported
			}
			if err != nil {
				return err
			}
		}
		delete(rec.Control.Compute, q.Fence)
		e := rec.Control.Executors[q.Fence]
		e.State = store.BotExecutorWithdrawn
		rec.Control.Executors[q.Fence] = e
		return db.saveExecutorRecord(ctx, q.BotID, q.RunID, old, rec)
	})
}
func (s *personalBotStore) ConfirmBotRunExecutorSubmissionAbsent(c context.Context, q store.BotExecutorReservation) error {
	return s.repository().ConfirmBotRunExecutorSubmissionAbsent(c, q)
}
func (s *teamBotStore) ConfirmBotRunExecutorSubmissionAbsent(c context.Context, q store.BotExecutorReservation) error {
	return s.repository().ConfirmBotRunExecutorSubmissionAbsent(c, q)
}

var _ store.BotExecutorSubmissionAbsenceStore = (*personalBotStore)(nil)
var _ store.BotExecutorSubmissionAbsenceStore = (*teamBotStore)(nil)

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
	for f, slot := range c.Compute {
		slot.OperationID = uuid.Nil
		slot.IdleSince = time.Time{}
		slot.IdleDeadline = time.Time{}
		c.Compute[f] = slot
	}
	for fence, e := range c.Executors {
		e.State = store.BotExecutorRestoredHeld
		c.Executors[fence] = e
	}
	return nil
}

// Released is historical run-join evidence, never physical teardown authority.
const botExecutorReleased store.BotExecutorState = "released"
const botComputeControlKey = "bot_compute_control"

type botComputeSlot struct {
	Intent          *store.BotExecutorSubmissionIntent `json:"intent,omitempty"`
	Ownership       store.BotExecutorOwnership         `json:"ownership"`
	Epoch           uint64                             `json:"epoch"`
	Reservation     store.BotExecutorReservation       `json:"reservation"`
	PreviousRelease *store.BotExecutorReleaseProof     `json:"previous_release,omitempty"`
	Release         *store.BotExecutorReleaseProof     `json:"release,omitempty"`
	IdleSince       time.Time                          `json:"idle_since,omitempty"`
	IdleDeadline    time.Time                          `json:"idle_deadline,omitempty"`
	OperationID     uuid.UUID                          `json:"operation_id,omitempty"`
}
type botComputeOwnershipKey struct{}
type botComputeControl struct {
	State   store.BotExecutorState `json:"state"`
	Version int                    `json:"version"`
	Slot    botComputeSlot         `json:"slot"`
}

func cValidRelease(c botRunControl, f int64) bool {
	s, ok := c.Compute[f]
	e := c.Executors[f]
	return c.ExecutorControlVersion == 2 && e.State == botExecutorReleased && ok && s.Release != nil && s.Release.Validate() == nil && s.Release.Ownership == s.Ownership && s.Release.Epoch == s.Epoch && s.Release.RunID == e.Reservation.RunID && s.Release.RunFence == f && s.Release.Generation == e.Reservation.Generation
}
func validateBotComputeSlot(s botComputeSlot) error {
	if s.Intent != nil {
		i := *s.Intent
		if i.Validate() != nil || s.Ownership != (store.BotExecutorOwnership{}) || s.Release != nil || !s.IdleSince.IsZero() || !s.IdleDeadline.IsZero() {
			return store.ErrBotInvalid
		}
		// Validate the same owner/reservation/epoch tuple without granting physical
		// identity. Reuse must match the predecessor's exact incarnation and ID.
		resourceID := "intent-validation-only"
		if s.PreviousRelease != nil {
			resourceID = s.PreviousRelease.Ownership.ResourceID
		}
		o, err := i.Bind(store.BotExecutorIdentity{Reservation: s.Reservation, Backend: i.Backend, DeploymentLocator: i.DeploymentLocator, ResourceName: i.ResourceName, ResourceID: resourceID, Namespace: i.Namespace})
		if err != nil {
			return err
		}
		s.Intent = nil
		s.Ownership = o
	}
	q := s.Reservation
	o := s.Ownership
	owner := q.HomeScope.UserID
	if o.Scope == store.BotScopeTeam {
		owner = q.HomeScope.TeamID
	}
	if o.Validate() != nil || s.Epoch == 0 || q.BotID != o.BotID || q.RunID == uuid.Nil || q.Fence < 1 || q.Generation == uuid.Nil || q.WorkerID == "" || q.CanonicalSessionID == "" || q.Home.BotID != o.BotID || q.Home.Scope != o.Scope || q.Home.Backend != o.Backend || q.HomeScope.OrgID != o.OrgID || q.HomeScope.BotID != o.BotID.String() || owner != o.OwnerID {
		return store.ErrBotInvalid
	}
	if (s.Epoch == 1) != (s.PreviousRelease == nil) {
		return store.ErrBotInvalid
	}
	if p := s.PreviousRelease; p != nil && (p.Validate() != nil || p.Ownership != o || p.Epoch == ^uint64(0) || p.Epoch+1 != s.Epoch || (p.RunID == q.RunID && p.RunFence == q.Fence)) {
		return store.ErrBotInvalid
	}
	if p := s.Release; p != nil && (p.Validate() != nil || p.Ownership != o || p.Epoch != s.Epoch || p.RunID != q.RunID || p.RunFence != q.Fence || p.Generation != q.Generation) {
		return store.ErrBotInvalid
	}
	if s.IdleSince.IsZero() != s.IdleDeadline.IsZero() || (!s.IdleSince.IsZero() && (s.Release == nil || !s.IdleDeadline.After(s.IdleSince))) {
		return store.ErrBotInvalid
	}
	return nil
}
func botComputeSlotBotID(s botComputeSlot) store.BotID {
	if s.Intent != nil {
		return s.Intent.BotID
	}
	return s.Ownership.BotID
}
func validateBotComputeSlots(c botRunControl) error {
	if c.ExecutorControlVersion != 2 {
		if len(c.Compute) != 0 {
			return store.ErrBotInvalid
		}
		return nil
	}
	for f, s := range c.Compute {
		e, ok := c.Executors[f]
		if !ok || validateBotComputeSlot(s) != nil || botComputeSlotBotID(s) != c.BotID || s.Reservation != e.Reservation {
			return store.ErrBotInvalid
		}
		if e.Identity == nil && e.State != store.BotExecutorSubmitted && e.State != store.BotExecutorRevoking && e.State != store.BotExecutorRestoredHeld {
			return store.ErrBotInvalid
		}
		if e.Identity != nil && (e.Identity.Backend != s.Ownership.Backend || e.Identity.ResourceID != s.Ownership.ResourceID || e.Identity.ResourceName != s.Ownership.ResourceName || e.Identity.DeploymentLocator != s.Ownership.DeploymentLocator || e.Identity.Namespace != s.Ownership.Namespace) {
			return store.ErrBotInvalid
		}
		if s.Intent != nil {
			if e.Identity != nil || (e.State != store.BotExecutorSubmitted && e.State != store.BotExecutorRevoking && e.State != store.BotExecutorRestoredHeld) {
				return store.ErrBotInvalid
			}
		} else if s.PreviousRelease != nil && (s.PreviousRelease.Validate() != nil || s.PreviousRelease.Ownership != s.Ownership || s.PreviousRelease.Epoch+1 != s.Epoch) {
			return store.ErrBotInvalid
		}
		if e.State == botExecutorReleased && !cValidRelease(c, f) {
			return store.ErrBotInvalid
		}
		if s.Release != nil && e.State != botExecutorReleased && e.State != store.BotExecutorRestoredHeld {
			return store.ErrBotInvalid
		}
		switch e.State {
		case store.BotExecutorSubmitted, store.BotExecutorBound, store.BotExecutorRevoking:
			if s.OperationID == uuid.Nil || !s.IdleSince.IsZero() || !s.IdleDeadline.IsZero() {
				return store.ErrBotInvalid
			}
		case botExecutorReleased:
			if s.OperationID != uuid.Nil {
				return store.ErrBotInvalid
			}
		case store.BotExecutorRestoredHeld, store.BotExecutorQuiesced:
			if s.OperationID != uuid.Nil || !s.IdleSince.IsZero() || !s.IdleDeadline.IsZero() {
				return store.ErrBotInvalid
			}
		default:
			return store.ErrBotInvalid
		}
	}
	for f, e := range c.Executors {
		if e.State == botExecutorReleased {
			if _, ok := c.Compute[f]; !ok {
				return store.ErrBotInvalid
			}
		}
	}
	return nil
}
func readBotComputeControl(root *botStoredRecord) (*botComputeControl, error) {
	raw, ok := root.Metadata[botComputeControlKey]
	if !ok {
		return nil, nil
	}
	var c botComputeControl
	if botBackupDecodeValue(raw, &c) != nil || c.Version != 2 || validateBotComputeSlot(c.Slot) != nil || botComputeSlotBotID(c.Slot) != root.Bot.ID {
		return nil, store.ErrBotInvalid
	}
	if c.Slot.Intent != nil && c.State != store.BotExecutorSubmitted && c.State != store.BotExecutorRevoking && c.State != store.BotExecutorRestoredHeld {
		return nil, store.ErrBotInvalid
	}
	switch c.State {
	case store.BotExecutorSubmitted, store.BotExecutorBound, store.BotExecutorRevoking:
		if c.Slot.Release != nil || c.Slot.OperationID == uuid.Nil {
			return nil, store.ErrBotInvalid
		}
	case botExecutorReleased:
		if c.Slot.Release == nil || c.Slot.OperationID != uuid.Nil {
			return nil, store.ErrBotInvalid
		}
	case store.BotExecutorRestoredHeld:
		if c.Slot.OperationID != uuid.Nil || !c.Slot.IdleSince.IsZero() || !c.Slot.IdleDeadline.IsZero() {
			return nil, store.ErrBotInvalid
		}
	default:
		return nil, store.ErrBotUnsupported
	}
	if c.Slot.Release != nil {
		p := c.Slot.Release
		if p.Validate() != nil || p.Ownership != c.Slot.Ownership || p.Epoch != c.Slot.Epoch || p.RunID != c.Slot.Reservation.RunID || p.RunFence != c.Slot.Reservation.Fence || p.Generation != c.Slot.Reservation.Generation {
			return nil, store.ErrBotInvalid
		}
	}
	return &c, nil
}
func holdRestoredBotComputeRoot(data map[string]any) error {
	raw, ok := data[botComputeControlKey]
	if !ok {
		return nil
	}
	var c botComputeControl
	if botBackupDecodeValue(raw, &c) != nil || c.Version != 2 || validateBotComputeSlot(c.Slot) != nil {
		return store.ErrBotInvalid
	}
	parsed, err := readBotComputeControl(&botStoredRecord{Bot: store.Bot{ID: botComputeSlotBotID(c.Slot)}, Metadata: data})
	if err != nil || parsed == nil {
		return store.ErrBotInvalid
	}
	c.State = store.BotExecutorRestoredHeld
	c.Slot.OperationID = uuid.Nil
	c.Slot.IdleSince, c.Slot.IdleDeadline = time.Time{}, time.Time{}
	data[botComputeControlKey] = c
	return nil
}

// SQLite json() only normalizes whitespace, not object key order. Compare the
// complete typed JSON tree in both directions, including containers and array
// indices, so re-encoding metadata cannot cause a false CAS miss. A changed
// value, missing key, or reordered array still fails the fence.
func appendBotComputeMetadataCAS(b *sql.Builder, s *sql.Selector, expected string) {
	if s.Dialect() == "postgres" {
		b.Ident(s.C("data")).WriteString("::jsonb = ").Arg(expected).WriteString("::jsonb")
		return
	}
	b.WriteString("NOT EXISTS (SELECT fullkey, type, atom FROM json_tree(").Ident(s.C("data")).WriteString(") EXCEPT SELECT fullkey, type, atom FROM json_tree(").Arg(expected).WriteString(")) AND NOT EXISTS (SELECT fullkey, type, atom FROM json_tree(").Arg(expected).WriteString(") EXCEPT SELECT fullkey, type, atom FROM json_tree(").Ident(s.C("data")).WriteString("))")
}

func saveBotComputeControl(ctx context.Context, tx botDB, root *botStoredRecord, c botComputeControl) error {
	data := make(map[string]any, len(root.Metadata)+1)
	for k, v := range root.Metadata {
		data[k] = v
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		return err
	}
	var raw map[string]any
	if err = json.Unmarshal(encoded, &raw); err != nil {
		return err
	}
	data[botComputeControlKey] = raw
	oldJSON, err := json.Marshal(root.Metadata)
	if err != nil {
		return err
	}
	var n int
	switch d := tx.(type) {
	case personalBotDB:
		n, err = d.client.Bot.Update().Where(personalbot.IDEQ(root.Bot.ID), personalbot.FenceEQ(root.Fence), func(s *sql.Selector) {
			s.Where(sql.P(func(b *sql.Builder) {
				appendBotComputeMetadataCAS(b, s, string(oldJSON))
			}))
		}).SetData(data).Save(ctx)
	case teamBotDB:
		n, err = d.client.Bot.Update().Where(teambot.IDEQ(root.Bot.ID), teambot.FenceEQ(root.Fence), func(s *sql.Selector) {
			s.Where(sql.P(func(b *sql.Builder) {
				appendBotComputeMetadataCAS(b, s, string(oldJSON))
			}))
		}).SetData(data).Save(ctx)
	default:
		return store.ErrBotUnsupported
	}
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("save compute root CAS: %w", store.ErrBotConflict)
	}
	return nil
}

// Ownership is installed by trusted lifecycle composition, not a caller-supplied
// release. Submission still commits before any physical operation.
func (r *botRepository) WithBotRunExecutorOwnershipCommit(ctx context.Context, q store.BotExecutorReservation, o store.BotExecutorOwnership, callback func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	if o.Validate() != nil || o.BotID != q.BotID || callback == nil {
		return nil, store.ErrBotInvalid
	}
	return r.WithBotRunExecutorCommit(context.WithValue(ctx, botComputeOwnershipKey{}, o), q, callback)
}

func (r *botRepository) ConfirmBotRunExecutorReleased(ctx context.Context, proof store.BotExecutorReleaseProof) error {
	if err := r.executorCleanupAuth(ctx); err != nil {
		return err
	}
	if err := proof.Validate(); err != nil {
		return err
	}
	check := func(tx botDB) (botExecutorDB, *botStoredRecord, botRunRecord, map[string]any, error) {
		db, ok := tx.(botExecutorDB)
		if !ok {
			return nil, nil, botRunRecord{}, nil, store.ErrBotUnsupported
		}
		root, err := tx.GetBot(ctx, proof.Ownership.BotID)
		if err != nil {
			return nil, nil, botRunRecord{}, nil, err
		}
		if r.auth.scope == store.BotScopePersonal && root.Bot.OwnerID.String() != r.auth.userID {
			return nil, nil, botRunRecord{}, nil, store.ErrBotForbidden
		}
		if root.Fence <= proof.RunFence {
			return nil, nil, botRunRecord{}, nil, store.ErrBotConflict
		}
		c, err := readBotComputeControl(root)
		if err != nil {
			return nil, nil, botRunRecord{}, nil, err
		}
		rec, old, err := db.readExecutorRecord(ctx, proof.Ownership.BotID, proof.RunID)
		if err != nil {
			return nil, nil, rec, old, err
		}
		e := rec.Control.Executors[proof.RunFence]
		slot, ok := rec.Control.Compute[proof.RunFence]
		if c == nil || c.State != store.BotExecutorRevoking || root.ActiveRunID != nil && *root.ActiveRunID != proof.RunID || !ok || !reflect.DeepEqual(c.Slot, slot) || slot.Ownership != proof.Ownership || slot.Epoch != proof.Epoch || slot.Reservation.RunID != proof.RunID || slot.Reservation.Fence != proof.RunFence || slot.Reservation.Generation != proof.Generation || e.State != store.BotExecutorRevoking || e.Identity == nil || slot.Release != nil {
			return nil, nil, rec, old, store.ErrBotConflict
		}
		return db, root, rec, old, nil
	}
	if _, _, _, _, err := check(r.db); err != nil {
		return err
	}
	if err := store.VerifyBotExecutorRelease(ctx, proof); err != nil {
		return err
	}
	return r.db.Transaction(ctx, func(tx botDB) error {
		db, root, rec, old, err := check(tx)
		if err != nil {
			return err
		}
		if err = db.lockExecutorRoot(ctx, *root); err != nil {
			return err
		}
		s := rec.Control.Compute[proof.RunFence]
		s.Release = &proof
		s.OperationID = uuid.Nil
		s.IdleSince = r.clock()
		s.IdleDeadline = s.IdleSince.Add(5 * time.Minute)
		rec.Control.Compute[proof.RunFence] = s
		e := rec.Control.Executors[proof.RunFence]
		e.State = botExecutorReleased
		rec.Control.Executors[proof.RunFence] = e
		if err = db.saveExecutorRecord(ctx, proof.Ownership.BotID, proof.RunID, old, rec); err != nil {
			return err
		}
		if err = saveBotComputeControl(ctx, tx, root, botComputeControl{Version: 2, State: botExecutorReleased, Slot: s}); err != nil {
			return err
		}
		if root.ActiveRunID != nil {
			if *root.ActiveRunID != proof.RunID {
				return store.ErrBotConflict
			}
			switch d := tx.(type) {
			case personalBotDB:
				err = d.client.Bot.UpdateOneID(proof.Ownership.BotID).ClearActiveRunID().ClearLeaseExpiresAt().Exec(ctx)
			case teamBotDB:
				err = d.client.Bot.UpdateOneID(proof.Ownership.BotID).ClearActiveRunID().ClearLeaseExpiresAt().Exec(ctx)
			}
		}
		return err
	})
}
func (s *personalBotStore) ConfirmBotRunExecutorReleased(c context.Context, p store.BotExecutorReleaseProof) error {
	return s.repository().ConfirmBotRunExecutorReleased(c, p)
}
func (s *teamBotStore) ConfirmBotRunExecutorReleased(c context.Context, p store.BotExecutorReleaseProof) error {
	return s.repository().ConfirmBotRunExecutorReleased(c, p)
}
func (s *personalBotStore) WithBotRunExecutorOwnershipCommit(c context.Context, q store.BotExecutorReservation, o store.BotExecutorOwnership, f func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	return s.repository().WithBotRunExecutorOwnershipCommit(c, q, o, f)
}
func (s *teamBotStore) WithBotRunExecutorOwnershipCommit(c context.Context, q store.BotExecutorReservation, o store.BotExecutorOwnership, f func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	return s.repository().WithBotRunExecutorOwnershipCommit(c, q, o, f)
}

// Bootstrap persists typed intent before effects. Neither transaction can replay
// an uncertain submission; immutable ownership exists only after successful bind.
func (r *botRepository) WithBotRunExecutorAdmissionCommit(ctx context.Context, q store.BotExecutorReservation, intent store.BotExecutorSubmissionIntent, callback func(store.BotExecutorAdmission) (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	if callback == nil || intent.Validate() != nil || intent.BotID != q.BotID {
		return nil, store.ErrBotInvalid
	}
	owner := q.HomeScope.UserID
	if intent.Scope == store.BotScopeTeam {
		owner = q.HomeScope.TeamID
	}
	if intent.OrgID != q.HomeScope.OrgID || intent.Scope != q.Home.Scope || intent.OwnerID != owner || intent.Backend != q.Home.Backend {
		return nil, store.ErrBotForbidden
	}
	lease := store.BotLease{BotID: q.BotID, RunID: q.RunID, Fence: q.Fence, WorkerID: q.WorkerID}
	check := func(tx botDB, state store.BotExecutorState) (botExecutorDB, *botStoredRecord, botRunRecord, map[string]any, error) {
		db, ok := tx.(botExecutorDB)
		if !ok {
			return nil, nil, botRunRecord{}, nil, store.ErrBotUnsupported
		}
		root, err := r.checkLease(ctx, tx, lease, r.clock())
		if err != nil {
			return nil, nil, botRunRecord{}, nil, err
		}
		if err = db.lockExecutorRoot(ctx, *root); err != nil {
			return nil, nil, botRunRecord{}, nil, err
		}
		if root.Bot.Home != q.Home || root.Bot.HomeSessionID.String() != q.CanonicalSessionID {
			return nil, nil, botRunRecord{}, nil, store.ErrBotConflict
		}
		run, old, err := db.readExecutorRecord(ctx, q.BotID, q.RunID)
		if err != nil {
			return nil, nil, run, old, err
		}
		e, ok := run.Control.Executors[q.Fence]
		if !ok || e.Reservation != q || e.State != state {
			return nil, nil, run, old, store.ErrBotConflict
		}
		return db, root, run, old, nil
	}
	err := r.db.Transaction(ctx, func(tx botDB) error {
		db, root, run, old, err := check(tx, store.BotExecutorReserved)
		if err != nil {
			return err
		}
		prior, err := readBotComputeControl(root)
		if err != nil {
			return err
		}
		slot := botComputeSlot{Intent: &intent, Epoch: 1, Reservation: q, OperationID: uuid.New()}
		if prior != nil {
			// A released resource is reusable only as that exact physical incarnation.
			// Replacement has no trusted stopped/destroyed admission capability here,
			// therefore it fails closed rather than treating release as destruction.
			if prior.State != botExecutorReleased || prior.Slot.Release == nil || prior.Slot.Epoch == ^uint64(0) {
				return store.ErrBotConflict
			}
			o, err := intent.Bind(store.BotExecutorIdentity{Reservation: q, Backend: intent.Backend, DeploymentLocator: intent.DeploymentLocator, ResourceName: intent.ResourceName, ResourceID: prior.Slot.Ownership.ResourceID, Namespace: intent.Namespace})
			if err != nil || o != prior.Slot.Ownership {
				return store.ErrBotConflict
			}
			slot.Epoch = prior.Slot.Epoch + 1
			slot.PreviousRelease = prior.Slot.Release
		}
		if err = validateBotComputeSlot(slot); err != nil {
			return err
		}
		run.Control.ExecutorControlVersion = 2
		if run.Control.Compute == nil {
			run.Control.Compute = map[int64]botComputeSlot{}
		}
		run.Control.Compute[q.Fence] = slot
		e := run.Control.Executors[q.Fence]
		e.State = store.BotExecutorSubmitted
		run.Control.Executors[q.Fence] = e
		if err = saveBotComputeControl(ctx, tx, root, botComputeControl{Version: 2, State: store.BotExecutorSubmitted, Slot: slot}); err != nil {
			return err
		}
		return db.saveExecutorRecord(ctx, q.BotID, q.RunID, old, run)
	})
	if err != nil {
		return nil, err
	}
	var out *store.BotExecutorIdentity
	err = r.db.Transaction(ctx, func(tx botDB) error {
		db, root, run, old, err := check(tx, store.BotExecutorSubmitted)
		if err != nil {
			return err
		}
		prior, err := readBotComputeControl(root)
		if err != nil {
			return err
		}
		slot, ok := run.Control.Compute[q.Fence]
		if !ok || prior == nil || prior.State != store.BotExecutorSubmitted || slot.Intent == nil || *slot.Intent != intent || prior.Slot.Intent == nil || *prior.Slot.Intent != intent || prior.Slot.Reservation != q || prior.Slot.Epoch != slot.Epoch || prior.Slot.OperationID != slot.OperationID {
			return store.ErrBotConflict
		}
		if runDigest, err := runContentDigest(slot); err != nil {
			return err
		} else if rootDigest, err := runContentDigest(prior.Slot); err != nil || rootDigest != runDigest {
			return store.ErrBotConflict
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		// Copy pointer-bearing evidence: callback cannot mutate persisted slot data.
		a := admissionFromSlot(slot)
		identity, err := callback(a)
		if err != nil {
			return err
		}
		if identity == nil || identity.Reservation != q {
			return store.ErrBotConflict
		}
		ownership, err := intent.Bind(*identity)
		if err != nil {
			return err
		}
		if slot.PreviousRelease != nil && ownership != slot.PreviousRelease.Ownership {
			return store.ErrBotConflict
		}
		slot.Intent = nil
		slot.Ownership = ownership
		run.Control.Compute[q.Fence] = slot
		e := run.Control.Executors[q.Fence]
		e.State = store.BotExecutorBound
		copyIdentity := *identity
		e.Identity = &copyIdentity
		run.Control.Executors[q.Fence] = e
		if err = saveBotComputeControl(ctx, tx, root, botComputeControl{Version: 2, State: store.BotExecutorBound, Slot: slot}); err != nil {
			return err
		}
		if err = db.saveExecutorRecord(ctx, q.BotID, q.RunID, old, run); err != nil {
			return err
		}
		out = &copyIdentity
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
func admissionFromSlot(s botComputeSlot) store.BotExecutorAdmission {
	var i store.BotExecutorSubmissionIntent
	if s.Intent != nil {
		i = *s.Intent
	} else {
		o := s.Ownership
		i = store.BotExecutorSubmissionIntent{BotID: o.BotID, OrgID: o.OrgID, Scope: o.Scope, OwnerID: o.OwnerID, Backend: o.Backend, DeploymentLocator: o.DeploymentLocator, ResourceName: o.ResourceName, Namespace: o.Namespace, RecipeDigest: o.RecipeDigest, Incarnation: o.Incarnation}
	}
	a := store.BotExecutorAdmission{Reservation: s.Reservation, Epoch: s.Epoch, OperationID: s.OperationID, Intent: i}
	if s.PreviousRelease != nil {
		p := *s.PreviousRelease
		a.PreviousRelease = &p
	}
	return a
}

// Scoped lookup is audit unless the returned slot is still active. RestoredHeld
// has zero operation ID and can never supply runtime/adoption authority.
func (r *botRepository) GetBotRunExecutorAdmission(ctx context.Context, b store.BotID, rid store.RunID, f int64) (*store.BotExecutorAdmission, error) {
	e, err := r.GetBotRunExecutor(ctx, b, rid, f)
	if err != nil {
		return nil, err
	}
	db, ok := r.db.(botExecutorDB)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	run, _, err := db.readExecutorRecord(ctx, b, rid)
	if err != nil {
		return nil, err
	}
	s, ok := run.Control.Compute[f]
	if !ok || s.Reservation != e.Reservation {
		return nil, store.ErrBotNotFound
	}
	a := admissionFromSlot(s)
	return &a, nil
}
func (s *personalBotStore) WithBotRunExecutorAdmissionCommit(c context.Context, q store.BotExecutorReservation, i store.BotExecutorSubmissionIntent, f func(store.BotExecutorAdmission) (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	return s.repository().WithBotRunExecutorAdmissionCommit(c, q, i, f)
}
func (s *teamBotStore) WithBotRunExecutorAdmissionCommit(c context.Context, q store.BotExecutorReservation, i store.BotExecutorSubmissionIntent, f func(store.BotExecutorAdmission) (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
	return s.repository().WithBotRunExecutorAdmissionCommit(c, q, i, f)
}
func (s *personalBotStore) GetBotRunExecutorAdmission(c context.Context, b store.BotID, r store.RunID, f int64) (*store.BotExecutorAdmission, error) {
	return s.repository().GetBotRunExecutorAdmission(c, b, r, f)
}
func (s *teamBotStore) GetBotRunExecutorAdmission(c context.Context, b store.BotID, r store.RunID, f int64) (*store.BotExecutorAdmission, error) {
	return s.repository().GetBotRunExecutorAdmission(c, b, r, f)
}

var _ store.BotExecutorAdmissionStore = (*personalBotStore)(nil)
var _ store.BotExecutorAdmissionStore = (*teamBotStore)(nil)
