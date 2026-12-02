package entstore

import (
	"context"
	"errors"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// pinTaskHead runs inside admission's transaction. Detached snapshots are recovery
// evidence only; the runtime subsequently verifies this exact bundle against Home.
func pinTaskHead(ctx context.Context, tx botDB, botID uuid.UUID, taskID *uuid.UUID) (*store.BotTaskRevision, error) {
	if taskID == nil {
		return nil, nil
	}
	if *taskID == uuid.Nil {
		return nil, store.ErrBotInvalid
	}
	db, ok := tx.(botTaskDB)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	task, err := db.readTask(ctx, botID, *taskID)
	if err != nil {
		return nil, err
	}
	if task.BotID != botID || task.Status == store.BotTaskArchived || task.Head == nil {
		return nil, store.ErrBotConflict
	}
	revision, err := db.readCommittedTaskRevision(ctx, botID, *task.Head)
	if err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return nil, store.ErrBotConflict
		}
		return nil, err
	}
	if err := revision.Validate(task.Status); err != nil {
		return nil, err
	}
	return revision, nil
}
