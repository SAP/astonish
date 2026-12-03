package daemon

import (
	"context"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// changeScheduleState exercises the production owner trigger API on the saved
// binding. It does not manufacture a provider result, work review or operation
// receipt. The representative Chat creation separately covers authorized capture.
func changeScheduleState(t *testing.T, ctx context.Context, repo store.BotStore, worker *BotWorker, id store.BotID, action store.BotTriggerAction, trigger store.TriggerSpec) store.TriggerSpec {
	t.Helper()
	// Finish prior real worker teardown before exercising the independent owner API.
	if err := worker.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	current, err := repo.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if trigger.ID == uuid.Nil {
		trigger.ID = uuid.New()
	}
	current, err = repo.(store.BotTriggerStore).ChangeTrigger(ctx, store.BotTriggerChange{BotID: id, TriggerID: trigger.ID, ExpectedRevision: current.Revision, Action: action, Reason: "Schedule state contract", Definition: trigger})
	if err != nil {
		t.Fatal(err)
	}
	if action == store.BotTriggerRemove {
		return trigger
	}
	version, err := repo.GetVersion(ctx, id, current.Version)
	if err != nil {
		t.Fatal(err)
	}
	for _, saved := range version.Triggers {
		if saved.ID == trigger.ID {
			return saved
		}
	}
	t.Fatal("saved binding absent")
	return store.TriggerSpec{}
}
