package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/scheduler"
	"github.com/SAP/astonish/pkg/store"
)

type routineNotifySpy struct {
	mu   sync.Mutex
	jobs []*scheduler.Job
	text []string
}

func (s *routineNotifySpy) install(t *testing.T) {
	t.Helper()
	old := getBotChannelNotifier()
	SetBotChannelNotifier(func(_ context.Context, job *scheduler.Job, text string) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.jobs = append(s.jobs, job)
		s.text = append(s.text, text)
		return nil
	})
	t.Cleanup(func() { SetBotChannelNotifier(old) })
}

func (s *routineNotifySpy) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.jobs)
}

func botRoutineFixture(t *testing.T) (*botFixture, *botTeam) {
	t.Helper()
	f := newBotFixture(t)
	bt := f.newBot(store.BotScopePersonal, "Scout", false, nil)
	old := botDrive
	botDrive = func(codeTurnContext, string) {}
	t.Cleanup(func() { botDrive = old })
	_, _ = agentteam.Update(f.ctx, bt.runStore(), bt.bot.SessionID, func(run *process.Run) (bool, error) {
		run.OrchPending = false
		return true, run.WaitUser()
	})
	return f, bt
}

// By default a routine's result goes to the Bot's session only: no channel
// notification is requested or sent.
func TestBotRoutineDefaultsToBotSessionOnly(t *testing.T) {
	spy := &routineNotifySpy{}
	spy.install(t)
	f, bt := botRoutineFixture(t)
	ctx := f.request(f.user).Context()
	j, err := botCreateRoutine(ctx, bt, "Weekly scan", "0 9 * * 1", "", "Scan competitors.")
	if err != nil {
		t.Fatal(err)
	}
	if v := botRoutineView(j, nil); v.Notify || botRoutineTargets(j.Delivery) != "this conversation" {
		t.Fatalf("a new routine notifies channels: %+v", v)
	}
	if _, err := BotRoutineRun(ctx, storeJobToSchedulerJob(j)); err != nil {
		t.Fatal(err)
	}
	run := f.run(bt)
	if len(run.Requesters) != 0 {
		t.Fatalf("requesters %+v", run.Requesters)
	}
	run.DeliverSummary = "Two new features found."
	botNotifyRoutines(ctx, bt, run, "Two new features found.")
	if spy.count() != 0 {
		t.Fatal("a routine without notify reached the channels")
	}
}

// With notify on, the routine's result is sent once to the owner's linked
// channels (filtered to the chosen types), in addition to the Bot session.
func TestBotRoutineNotifyChannelsOnDelivery(t *testing.T) {
	spy := &routineNotifySpy{}
	spy.install(t)
	f, bt := botRoutineFixture(t)
	ctx := f.request(f.user).Context()
	j, err := botCreateRoutine(ctx, bt, "Weekly scan", "0 9 * * 1", "", "Scan competitors.")
	if err != nil {
		t.Fatal(err)
	}
	if j, err = botSetRoutineNotify(ctx, bt, j.Payload.BotRoutineID, true, []string{"Telegram", " telegram "}); err != nil {
		t.Fatal(err)
	}
	if v := botRoutineView(j, nil); !v.Notify || len(v.NotifyChannels) != 1 || v.NotifyChannels[0] != "telegram" {
		t.Fatalf("view %+v", v)
	}
	if _, err := BotRoutineRun(ctx, storeJobToSchedulerJob(j)); err != nil {
		t.Fatal(err)
	}
	run := f.run(bt)
	if len(run.Requesters) != 1 || run.Requesters[0].Type != process.ExternalRoutine || run.Requesters[0].RoutineID != j.Payload.BotRoutineID {
		t.Fatalf("requesters %+v", run.Requesters)
	}
	// The team delivers: one notification, then the requester is gone.
	run.DeliverSummary = "Two new features found."
	botNotifyRoutines(ctx, bt, run, botDeliverySummary(run))
	botNotifyRoutines(ctx, bt, f.run(bt), "again")
	if spy.count() != 1 {
		t.Fatalf("%d notifications, want 1", spy.count())
	}
	got := spy.jobs[0]
	if got.OwnerID != f.user || got.Delivery.Mode != scheduler.DeliveryModeOwner || len(got.Delivery.ChannelFilter) != 1 || got.Delivery.ChannelFilter[0] != "telegram" ||
		!strings.Contains(got.Name, "Weekly scan") || spy.text[0] != "Two new features found." {
		t.Fatalf("notification %+v %q", got, spy.text[0])
	}
	if len(f.run(bt).Requesters) != 0 {
		t.Fatal("the routine requester was not cleared")
	}
	// Unknown channels are refused and leave the routine unchanged.
	if _, err := botSetRoutineNotify(ctx, bt, j.Payload.BotRoutineID, true, []string{"telegram", "pager"}); !errors.Is(err, errBotRoutineChannel) {
		t.Fatalf("unknown channel accepted: %v", err)
	}
	if cur := botFindRoutine(ctx, bt, j.Payload.BotRoutineID); len(cur.Delivery.ChannelFilter) != 1 || cur.Delivery.ChannelFilter[0] != "telegram" {
		t.Fatalf("refused change altered the routine: %+v", cur.Delivery)
	}
	// Turning notify off restores session-only delivery.
	if j, err = botSetRoutineNotify(ctx, bt, j.Payload.BotRoutineID, false, nil); err != nil || botRoutineNotifies(j.Delivery) {
		t.Fatalf("notify off: %+v %v", j.Delivery, err)
	}
}

// A routine answered directly by the Employee (no team work) notifies with
// the Employee's reply; one still waiting for the team does not yet.
func TestBotRoutineNotifyAtRest(t *testing.T) {
	spy := &routineNotifySpy{}
	spy.install(t)
	f, bt := botRoutineFixture(t)
	ctx := f.request(f.user).Context()
	j, _ := botCreateRoutine(ctx, bt, "Daily quote", "0 8 * * *", "", "Send me a quote.")
	j, _ = botSetRoutineNotify(ctx, bt, j.Payload.BotRoutineID, true, nil)
	if _, err := BotRoutineRun(ctx, storeJobToSchedulerJob(j)); err != nil {
		t.Fatal(err)
	}
	// Work in flight: no notification yet.
	_, _ = agentteam.Update(ctx, bt.runStore(), bt.bot.SessionID, func(run *process.Run) (bool, error) {
		it, err := run.CreateItem("TASK", "Find a quote", "", "generalist", "", f.run(bt).StartedAt)
		if err != nil {
			return false, err
		}
		_, err = run.Assign("generalist", []string{it.ID}, "go", f.run(bt).StartedAt)
		return true, err
	})
	botNotifyRoutinesAtRest(ctx, bt, "Working on it.")
	if spy.count() != 0 {
		t.Fatal("notified while the team was still working")
	}
	_, _ = agentteam.Update(ctx, bt.runStore(), bt.bot.SessionID, func(run *process.Run) (bool, error) {
		run.Handoffs = nil
		return true, nil
	})
	botNotifyRoutinesAtRest(ctx, bt, "“Simplicity is prerequisite for reliability.”")
	if spy.count() != 1 || !strings.Contains(spy.text[0], "Simplicity") {
		t.Fatalf("notifications %v", spy.text)
	}
}
