package daemon

import (
	"context"
	"errors"
	"fmt"
	"github.com/SAP/astonish/internal/testutil/botfiles"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type refillFailingDirectory struct{ store.PlatformBackend }
type refillFailingOrganizations struct{ store.OrganizationStore }

func (b refillFailingDirectory) Organizations() store.OrganizationStore {
	return refillFailingOrganizations{b.PlatformBackend.Organizations()}
}
func (refillFailingOrganizations) List(context.Context) ([]*store.Organization, error) {
	return nil, errors.New("directory list failed")
}

func TestBotLearningRefillDeletedCursorStartedWorker(t *testing.T) {
	c := t.Context()
	dir := t.TempDir()
	_, db, err := entstore.NewPlatformServices(c, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	botfiles.InstallForTest(t, db)
	defer db.Close()
	org := &store.Organization{ID: uuid.NewString(), Slug: "refill", Name: "Refill", Status: "active"}
	if err = db.Organizations().Create(c, org); err != nil {
		t.Fatal(err)
	}
	if err = db.ProvisionOrg(c, org.ID, org.Slug); err != nil {
		t.Fatal(err)
	}
	ods, err := db.ForOrg(org.Slug)
	if err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Slug: "team", Name: "Team", SchemaName: "team_team"}
	if err = ods.Teams().CreateTeam(c, team); err != nil {
		t.Fatal(err)
	}
	owner := uuid.New()
	if err = db.Users().Create(c, &store.User{ID: owner.String(), DisplayName: "Owner", Email: owner.String() + "@test.invalid", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err = db.Organizations().AddMember(c, owner.String(), org.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err = ods.Teams().AddMember(c, &store.TeamMembership{UserID: owner.String(), TeamID: team.ID, Role: "member"}); err != nil {
		t.Fatal(err)
	}
	home := newRegressionHomeBackend(t)
	w, err := NewBotWorker(BotWorkerConfig{Backend: db, Sandbox: home, Pool: workerTestPool{}, WorkerID: "refill-worker", PollInterval: time.Hour, Prepare: func(context.Context, bot.RunRequest, *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
		return nil, store.ErrBotUnsupported
	}, ResolveModel: func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
		return nil, store.ErrBotUnsupported
	}})
	if err != nil {
		t.Fatal(err)
	}
	auth, _, err := w.authenticateOwner(c, BotSchedulerScope{org.Slug, team.Slug, owner.String()})
	if err != nil {
		t.Fatal(err)
	}
	repo := ods.ForUser(owner.String()).Bots()
	keys := make([]botLearningKey, 300)
	version := store.DefaultBotVersion()
	version.Charter = "Retain learning"
	for i := range keys {
		b, e := repo.Create(auth, store.BotCreateRequest{Name: fmt.Sprintf("Bot %d", i), OwnerID: owner, Version: version, IdempotencyKey: fmt.Sprintf("bot-%d", i)})
		if e != nil {
			t.Fatal(e)
		}
		keys[i] = botLearningKey{route: BotSchedulerScope{org.Slug, team.Slug, owner.String()}, scope: store.BotScopePersonal, botID: b.ID}
	}
	// Use the repository's real traversal order, not creation/UUID order.
	var ordered []store.Bot
	page := store.BotPage{Limit: 200}
	for {
		bots, e := repo.List(auth, page)
		if e != nil {
			t.Fatal(e)
		}
		ordered = append(ordered, bots...)
		if len(bots) < page.Limit {
			break
		}
		page.After = bots[len(bots)-1].ID.String()
	}
	for i, b := range ordered {
		keys[i].botID = b.ID
		w.enqueueLearning(botLearningHint{key: keys[i]}, true)
	}
	if w.learning.resume == nil || *w.learning.resume != keys[256] {
		t.Fatal("missing overflow")
	}
	// Delete the exact overflow Bot through the scoped lifecycle store. Its
	// permanent-deletion route is no longer offered to the learning mailbox.
	cursorBot := ordered[256]
	if _, err := repo.(store.BotPermanentDeleteStore).BeginPermanentDelete(auth, store.BotPermanentDeleteRequest{BotID: cursorBot.ID, ActorID: owner, ExpectedRevision: cursorBot.Revision, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	var tailSeen atomic.Bool
	// Observe the real auxiliary admission, not merely aggregate completions.
	w.config.ObserveExecution = func(event entstore.BotExecutionTiming) {
		if event.Stage == entstore.BotStageLearningQueue {
			w.lifecycleMu.Lock()
			if w.learning.active != nil && w.learning.active.key.botID == keys[len(keys)-1].botID {
				tailSeen.Store(true)
			}
			w.lifecycleMu.Unlock()
		}
	}
	// Start the actual auxiliary loop and let it execute scoped repository reads.
	loop, cancel := context.WithCancel(c)
	defer cancel()
	w.wg.Add(1)
	go w.learningLoop(loop)
	wait := func(n uint64) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for w.learning.completed.Load() < n {
			if time.Now().After(deadline) {
				t.Fatalf("auxiliary did not process: started=%d completed=%d failed=%d", w.learning.started.Load(), w.learning.completed.Load(), w.learning.failed.Load())
			}
			time.Sleep(time.Millisecond)
		}
	}
	wait(256)
	// A canceled directory traversal cannot prove that the resume key is absent.
	interrupted, stop := context.WithCancel(c)
	stop()
	if err := w.scan(interrupted, botScanMaintenance); err == nil {
		t.Fatal("canceled traversal unexpectedly succeeded")
	}
	w.lifecycleMu.Lock()
	preserved := w.learning.resume != nil && *w.learning.resume == keys[256] && !w.learning.skipping
	w.lifecycleMu.Unlock()
	if !preserved {
		t.Fatal("canceled traversal erased resume")
	}
	failedScan := &BotWorker{config: w.config}
	failedScan.config.Backend = refillFailingDirectory{db}
	failedScan.initLearningLocked()
	failedKey := keys[256]
	failedScan.learning.resume = &failedKey
	if err := failedScan.scan(c, botScanMaintenance); err == nil {
		t.Fatal("failed directory traversal succeeded")
	}
	if failedScan.learning.resume == nil || *failedScan.learning.resume != failedKey || failedScan.learning.skipping {
		t.Fatal("list failure erased resume")
	}
	if err := w.scan(c, botScanMaintenance); err != nil {
		t.Fatal(err)
	}
	w.lifecycleMu.Lock()
	absent := w.learning.resume == nil
	w.lifecycleMu.Unlock()
	if !absent {
		t.Fatal("absent cursor persisted")
	}
	// The following traversal now starts normally; a final pass follows any
	// newer overflow cursor rather than erasing it at the prior finish.
	if err := w.scan(c, botScanMaintenance); err != nil {
		t.Fatal(err)
	}
	wait(512)
	if err := w.scan(c, botScanMaintenance); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !tailSeen.Load() {
		if time.Now().After(deadline) {
			t.Fatal("later overflow Bot was never processed")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	w.wg.Wait()
}

func TestBotLearningRefillIncompletePreservesCursor(t *testing.T) {
	w := &BotWorker{}
	key := botLearningKey{botID: uuid.New()}
	w.initLearningLocked()
	w.learning.resume = &key
	token := w.beginLearningRefill()
	w.finishLearningRefill(token, false)
	if w.learning.resume == nil || w.learning.skipping {
		t.Fatal("incomplete traversal erased resume")
	}
	token = w.beginLearningRefill()
	w.learning.resume = nil
	w.learning.refillFound = true
	newer := botLearningKey{botID: uuid.New()}
	w.learning.resume = &newer
	w.finishLearningRefill(token, true)
	if w.learning.resume == nil || *w.learning.resume != newer {
		t.Fatal("new overflow erased")
	}
}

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
