package entstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/SAP/astonish/pkg/store"
)

var _ store.BotHomePrerequisiteFailureStore = (*personalBotStore)(nil)
var _ store.BotHomePrerequisiteFailureStore = (*teamBotStore)(nil)

func (s *personalBotStore) RecordHomePrerequisiteFailure(ctx context.Context, q store.BotHomePrerequisiteFailure) (*store.BotRun, error) {
	return s.repository().RecordHomePrerequisiteFailure(ctx, q)
}
func (s *teamBotStore) RecordHomePrerequisiteFailure(ctx context.Context, q store.BotHomePrerequisiteFailure) (*store.BotRun, error) {
	return s.repository().RecordHomePrerequisiteFailure(ctx, q)
}

// RecordHomePrerequisiteFailure uses the same scoped queued CAS as cancellation,
// but never revokes/consumes approvals or fences an unrelated active attempt.
// Counts are durable, bounded exact activity-key lookups, not an in-memory retry map.
func (r *botRepository) RecordHomePrerequisiteFailure(ctx context.Context, q store.BotHomePrerequisiteFailure) (*store.BotRun, error) {
	if q.Version < 1 || q.Fence < 0 {
		return nil, store.ErrBotInvalid
	}
	if _, err := r.auth.authorize(ctx, store.BotID{}, true); err != nil {
		return nil, err
	}
	var result *store.BotRun
	err := r.db.Transaction(ctx, func(tx botDB) error {
		rec, err := tx.GetBot(ctx, q.BotID)
		if err != nil {
			return err
		}
		saved, err := tx.ReadRun(ctx, q.BotID, q.RunID)
		if err != nil {
			return err
		}
		if err = r.authorizeWorker(ctx, q.BotID, q.RunID, q.Version, rec.Bot.OwnerID); err != nil {
			return err
		}
		if rec.Bot.Version != q.Version || saved.Run.Version != q.Version || saved.Run.Status != store.RunQueued || saved.Run.Lease.Fence != q.Fence || saved.Run.StateSequence != q.StateSequence || rec.ActiveRunID != nil && *rec.ActiveRunID == q.RunID {
			return store.ErrBotConflict
		}
		attempt := 1
		for ; attempt <= store.BotHomePrerequisiteMaxAttempts; attempt++ {
			a, e := tx.FindActivity(ctx, q.BotID, fmt.Sprintf("home-prerequisite:%s:%d", q.RunID, attempt))
			if errors.Is(e, store.ErrBotNotFound) {
				break
			}
			if e != nil {
				return e
			}
			if a == nil {
				break
			}
		}
		if attempt > store.BotHomePrerequisiteMaxAttempts {
			return store.ErrBotConflict
		}
		terminal := q.Definitive || attempt == store.BotHomePrerequisiteMaxAttempts
		now := r.clock()
		reason := "bot_home_prerequisite_retry"
		summary := "Home preparation failed before execution; a bounded retry is pending."
		if terminal {
			saved.Run.Status = store.RunFailed
			saved.Run.FinishedAt = &now
			reason = "bot_home_prerequisite_failed"
			summary = "Home preparation failed before execution. Repair Home storage, then submit a new request; this assignment will not be replayed."
		}
		saved.Run.Report.Failure = &store.BotReportFailure{Kind: store.BotReportFailureHomePrerequisite, TechnicalDetails: fmt.Sprintf("%s; attempt=%d; limit=%d", reason, attempt, store.BotHomePrerequisiteMaxAttempts)}
		saved.Run.Report.Summary = summary
		db, ok := tx.(botRunCancellationDB)
		if !ok {
			return store.ErrBotUnsupported
		}
		if err = db.SaveRunCancellation(ctx, *rec, *saved, store.RunQueued, now); err != nil {
			return err
		}
		payload, err := json.Marshal(map[string]any{"run_id": q.RunID, "status": saved.Run.Status, "reason": reason, "attempt": attempt, "limit": store.BotHomePrerequisiteMaxAttempts})
		if err != nil {
			return err
		}
		if err = insertBotRunStateActivity(ctx, tx, store.BotActivity{BotID: q.BotID, RunID: &q.RunID, Sequence: rec.LastSequence + 1, Kind: store.BotActivityRun, Payload: payload, CreatedAt: now}, fmt.Sprintf("home-prerequisite:%s:%d", q.RunID, attempt)); err != nil {
			return err
		}
		result = &saved.Run
		return nil
	})
	return result, err
}
