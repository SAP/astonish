package tools

import (
	"context"

	"github.com/SAP/astonish/pkg/store"
)

// botGuardedScheduler is the model-facing scheduler store: it cannot create,
// change or remove Bot routines (including changing a routine's mode to
// disguise its ownership). Routines are managed only from their Bot, which
// checks the owner. The durable scheduler itself is unchanged.
type botGuardedScheduler struct{ store.SchedulerStore }

func guardBotSchedules(s store.SchedulerStore) store.SchedulerStore {
	if s == nil {
		return nil
	}
	return botGuardedScheduler{s}
}

func (s botGuardedScheduler) Add(ctx context.Context, j *store.ScheduledJob) error {
	if store.BotOwnedSchedule(j) {
		return store.ErrBotForbidden
	}
	return s.SchedulerStore.Add(ctx, j)
}

func (s botGuardedScheduler) Update(ctx context.Context, j *store.ScheduledJob) error {
	if j == nil {
		return s.SchedulerStore.Update(ctx, j)
	}
	if store.BotOwnedSchedule(j) || store.BotOwnedSchedule(s.Get(ctx, j.ID)) {
		return store.ErrBotForbidden
	}
	return s.SchedulerStore.Update(ctx, j)
}

func (s botGuardedScheduler) Remove(ctx context.Context, id string) error {
	if store.BotOwnedSchedule(s.Get(ctx, id)) {
		return store.ErrBotForbidden
	}
	return s.SchedulerStore.Remove(ctx, id)
}
