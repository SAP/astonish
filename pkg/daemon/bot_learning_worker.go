package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

const botLearningQueueLimit = 256

type botLearningKey struct {
	route BotSchedulerScope
	scope store.BotScope
	botID store.BotID
}
type botLearningHint struct {
	key    botLearningKey
	after  string
	queued time.Time
}
type botLearningMailbox struct {
	pending  map[botLearningKey]botLearningHint
	fifo     []botLearningKey
	active   *botLearningHint
	followup bool
	cancel   context.CancelFunc
	changed  chan struct{}
	// Overflow drops only hints. Resume refill at the first missed Bot on the
	// next traversal, rather than repeatedly favoring the first 256 Bots.
	resume                                                              *botLearningKey
	refillSerial                                                        uint64
	refillCaptured                                                      *botLearningKey
	refillFound                                                         bool
	skipping                                                            bool
	enqueued, coalesced, overflow, started, completed, failed, canceled atomic.Uint64
}

func (w *BotWorker) initLearningLocked() {
	if w.learning.pending == nil {
		w.learning.pending = make(map[botLearningKey]botLearningHint)
		w.learning.changed = make(chan struct{})
	}
}
func (w *BotWorker) wakeLearningLocked() {
	close(w.learning.changed)
	w.learning.changed = make(chan struct{})
}
func (w *BotWorker) enqueueLearning(h botLearningHint, refill bool) {
	w.lifecycleMu.Lock()
	defer w.lifecycleMu.Unlock()
	w.initLearningLocked()
	if w.activationStopped.Load() {
		return
	}
	q := &w.learning
	if refill && q.skipping && q.resume != nil {
		if h.key != *q.resume {
			return
		}
		q.skipping = false
		q.refillFound = true
		q.resume = nil
	}
	if q.active != nil && q.active.key == h.key {
		q.followup = true
		q.coalesced.Add(1)
		return
	}
	if _, ok := q.pending[h.key]; ok {
		q.coalesced.Add(1)
		return
	}
	if len(q.pending) >= botLearningQueueLimit {
		q.overflow.Add(1)
		if refill && q.resume == nil {
			key := h.key
			q.resume = &key
		}
		return
	}
	h.queued = time.Now()
	q.pending[h.key] = h
	q.fifo = append(q.fifo, h.key)
	q.enqueued.Add(1)
	w.wakeLearningLocked()
}
func (w *BotWorker) beginLearningRefill() uint64 {
	w.lifecycleMu.Lock()
	defer w.lifecycleMu.Unlock()
	w.initLearningLocked()
	q := &w.learning
	q.refillSerial++
	q.refillCaptured = nil
	if q.resume != nil {
		key := *q.resume
		q.refillCaptured = &key
	}
	q.refillFound = false
	q.skipping = q.resume != nil
	return q.refillSerial
}

// Only an exhausted traversal proves the captured key absent. A found key may
// create a newer overflow cursor; finishing must never erase that successor.
func (w *BotWorker) finishLearningRefill(token uint64, completed bool) {
	w.lifecycleMu.Lock()
	defer w.lifecycleMu.Unlock()
	q := &w.learning
	if token != q.refillSerial {
		return
	}
	if completed && !q.refillFound && q.refillCaptured != nil && q.resume != nil && *q.resume == *q.refillCaptured {
		q.resume = nil
	}
	q.skipping = false
	q.refillCaptured = nil
}

// Both explicit Poll and the background loop use this single auxiliary slot.
// Waiting never holds lifecycleMu. Stop cancels Poll; graceful Drain cancels
// auxiliary learning without interrupting the Poll's settled run handoff.
func (w *BotWorker) acquireLearning(ctx context.Context, h botLearningHint) error {
	for {
		w.lifecycleMu.Lock()
		w.initLearningLocked()
		if w.activationStopped.Load() || ctx.Err() != nil {
			w.lifecycleMu.Unlock()
			return context.Canceled
		}
		if w.learning.active == nil {
			w.learning.active = &h
			w.learning.started.Add(1)
			w.lifecycleMu.Unlock()
			return nil
		}
		changed := w.learning.changed
		w.lifecycleMu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}
func (w *BotWorker) releaseLearning(err error, more bool) {
	w.lifecycleMu.Lock()
	q := &w.learning
	h := *q.active
	follow := q.followup
	q.active = nil
	q.followup = false
	q.cancel = nil
	if errors.Is(err, context.Canceled) {
		q.canceled.Add(1)
	} else if err != nil {
		q.failed.Add(1)
	} else {
		q.completed.Add(1)
	}
	w.wakeLearningLocked()
	w.lifecycleMu.Unlock()
	if more || follow {
		if follow && !more {
			h.after = ""
		}
		w.enqueueLearning(h, false)
	}
}
func (w *BotWorker) synchronousLearning(ctx context.Context, repo store.BotStore, ss store.SessionStore, b store.Bot) error {
	h := learningHint(ctx, b)
	if err := w.acquireLearning(ctx, h); err != nil {
		// Graceful Drain declines new learning without failing an admitted Poll
		// that has just persisted a settled run checkpoint.
		if ctx.Err() == nil && w.progressDrain.Load() {
			return nil
		}
		return err
	}
	pollCtx := ctx
	ctx, cancel := context.WithCancel(ctx)
	w.lifecycleMu.Lock()
	w.learning.cancel = cancel
	if w.activationStopped.Load() {
		cancel()
	}
	w.lifecycleMu.Unlock()
	err := w.reconcileKnowledge(ctx, repo, ss, b)
	cancel()
	w.releaseLearning(err, false)
	if errors.Is(err, context.Canceled) && pollCtx.Err() == nil && w.progressDrain.Load() {
		return nil
	}
	return err
}
func (w *BotWorker) learningLoop(ctx context.Context) {
	defer w.wg.Done()
	for {
		w.lifecycleMu.Lock()
		w.initLearningLocked()
		q := &w.learning
		if ctx.Err() != nil || w.activationStopped.Load() {
			w.lifecycleMu.Unlock()
			return
		}
		if q.active != nil || len(q.fifo) == 0 {
			changed := q.changed
			w.lifecycleMu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
			continue
		}
		key := q.fifo[0]
		q.fifo = q.fifo[1:]
		h := q.pending[key]
		delete(q.pending, key)
		q.active = &h
		q.started.Add(1)
		work, cancel := context.WithCancel(ctx)
		q.cancel = cancel
		w.lifecycleMu.Unlock()
		err, after, more := w.executeLearningHint(work, h)
		cancel()
		w.lifecycleMu.Lock()
		w.learning.active.after = after
		w.lifecycleMu.Unlock()
		w.releaseLearning(err, more)
	}
}
func (w *BotWorker) executeLearningHint(ctx context.Context, h botLearningHint) (error, string, bool) {
	owner, org, err := w.authenticateOwner(ctx, h.key.route)
	if err != nil {
		return err, "", false
	}
	var repo store.BotStore
	var ss store.SessionStore
	switch h.key.scope {
	case store.BotScopePersonal:
		if data := org.ForUser(h.key.route.UserID); data != nil {
			repo, ss = data.Bots(), data.Sessions()
		}
	case store.BotScopeTeam:
		if data := org.ForTeam(h.key.route.TeamSlug); data != nil {
			repo, ss = data.Bots(), data.Sessions()
		}
	}
	if repo == nil || ss == nil {
		return store.ErrBotUnsupported, "", false
	}
	b, err := repo.Get(owner, h.key.botID)
	if err != nil {
		return err, "", false
	}
	if b == nil || b.PermanentDelete || b.Scope != h.key.scope || b.OwnerID.String() != h.key.route.UserID {
		return store.ErrBotForbidden, "", false
	}
	end := entstore.ObserveBotExecutionStageSince(owner, entstore.BotStageLearningQueue, h.queued)
	end(nil)
	return w.reconcileKnowledgePage(owner, repo, ss, *b, h.after)
}

// Optional optimized stores must never fall back on errors. Older test/backend
// adapters retain their existing paged history behavior.
func (w *BotWorker) runCandidates(ctx context.Context, repo store.BotStore, id store.BotID, kind store.BotRunCandidateKind, page store.BotPage) ([]store.BotRun, error) {
	if candidates, ok := repo.(store.BotRunCandidateStore); ok {
		return candidates.ListBotRunCandidates(ctx, id, store.BotRunCandidateQuery{Kind: kind, Now: w.now(), Page: page})
	}
	return repo.ListRuns(ctx, id, page)
}
func learningHint(ctx context.Context, b store.Bot) botLearningHint {
	p, _ := execution.PrincipalFromContext(ctx)
	return botLearningHint{key: botLearningKey{route: BotSchedulerScope{p.OrgSlug, p.TeamSlug, p.Subject}, scope: b.Scope, botID: b.ID}}
}
