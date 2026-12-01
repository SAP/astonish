package daemon

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestBotLearningMailboxBoundedFIFO(t *testing.T) {
	w := &BotWorker{}
	keys := make([]botLearningKey, 300)
	for i := range keys {
		keys[i] = botLearningKey{botID: uuid.New(), scope: store.BotScopePersonal}
		w.enqueueLearning(botLearningHint{key: keys[i]}, true)
	}
	if len(w.learning.pending) != 256 || len(w.learning.fifo) != 256 || w.learning.overflow.Load() != 44 {
		t.Fatal("unbounded mailbox")
	}
	first := w.learning.pending[keys[0]]
	w.enqueueLearning(botLearningHint{key: keys[0], after: "changed"}, false)
	if w.learning.pending[keys[0]] != first || w.learning.coalesced.Load() != 1 {
		t.Fatal("duplicate replaced first enqueue")
	}
	if w.learning.resume == nil || *w.learning.resume != keys[256] {
		t.Fatal("refill must resume at first overflow")
	}
	// A drained mailbox's next refill starts beyond the previous first 256.
	w.lifecycleMu.Lock()
	w.learning.pending = make(map[botLearningKey]botLearningHint)
	w.learning.fifo = nil
	w.lifecycleMu.Unlock()
	w.beginLearningRefill()
	for _, key := range keys {
		w.enqueueLearning(botLearningHint{key: key}, true)
	}
	if len(w.learning.fifo) != 44 || w.learning.fifo[0] != keys[256] {
		t.Fatal("refill starved later Bots")
	}
}
func TestBotLearningOneSlotCoalescedFollowup(t *testing.T) {
	w := &BotWorker{}
	h := botLearningHint{key: botLearningKey{botID: uuid.New()}}
	if err := w.acquireLearning(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		w.enqueueLearning(h, false)
	}
	if !w.learning.followup || len(w.learning.pending) != 0 {
		t.Fatal("active duplicate admitted another slot")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.acquireLearning(ctx, botLearningHint{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	w.releaseLearning(nil, false)
	if len(w.learning.pending) != 1 || len(w.learning.fifo) != 1 {
		t.Fatal("followup lost or duplicated")
	}
}
func TestBotLearningConcurrentSlotWaitsAndCancels(t *testing.T) {
	w := &BotWorker{}
	first := botLearningHint{key: botLearningKey{botID: uuid.New()}}
	if err := w.acquireLearning(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- w.acquireLearning(ctx, botLearningHint{key: botLearningKey{botID: uuid.New()}}) }()
	select {
	case err := <-done:
		t.Fatalf("second slot admitted: %v", err)
	case <-time.After(10 * time.Millisecond):
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	w.releaseLearning(errors.New("failed extraction"), false)
	if w.learning.started.Load() != 1 || w.learning.failed.Load() != 1 || w.learning.completed.Load() != 0 {
		t.Fatal("slot counters incorrect")
	}
	if err := w.acquireLearning(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	w.releaseLearning(nil, false)
	if w.learning.started.Load() != 2 || w.learning.completed.Load() != 1 {
		t.Fatal("released slot not reusable")
	}
}
func TestBotLearningDrainPreservesAdmittedPollHandoff(t *testing.T) {
	w := &BotWorker{}
	pollCtx, cancelPoll := context.WithCancel(t.Context())
	defer cancelPoll()
	w.pollCancels = map[uint64]context.CancelFunc{1: cancelPoll}
	w.wg.Add(1)
	handoff := make(chan error, 1)
	go func() {
		defer w.wg.Done()
		// Observe the actual private yield signal before attempting a handoff.
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for !w.progressDrain.Load() {
			select {
			case <-pollCtx.Done():
				handoff <- pollCtx.Err()
				return
			case <-tick.C:
			}
		}
		if err := pollCtx.Err(); err != nil {
			handoff <- err
			return
		}
		// Learning after the checkpoint must be declined without failing Poll.
		handoff <- w.synchronousLearning(pollCtx, nil, nil, store.Bot{})
	}()
	deadline, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := w.Drain(deadline); err != nil {
		t.Fatal(err)
	}
	if err := <-handoff; err != nil {
		t.Fatalf("graceful handoff interrupted: %v", err)
	}
	if pollCtx.Err() == nil {
		t.Fatal("Stop did not release the completed Poll context")
	}
	if w.learning.started.Load() != 0 {
		t.Fatal("draining Poll admitted new learning")
	}
}

func TestBotLearningDrainCancelsAuxiliaryWithoutBacklog(t *testing.T) {
	w := &BotWorker{}
	h := botLearningHint{key: botLearningKey{botID: uuid.New()}}
	if err := w.acquireLearning(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	w.lifecycleMu.Lock()
	w.learning.cancel = cancel
	w.wg.Add(1)
	w.lifecycleMu.Unlock()
	go func() { defer w.wg.Done(); <-ctx.Done(); w.releaseLearning(ctx.Err(), true) }()
	w.enqueueLearning(botLearningHint{key: botLearningKey{botID: uuid.New()}}, false)
	deadline, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := w.Drain(deadline); err != nil {
		t.Fatal(err)
	}
	if w.learning.canceled.Load() != 1 || len(w.learning.pending) != 1 {
		t.Fatal("drain ran backlog or failed to join learner")
	}
}
