package tools

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/SAP/astonish/pkg/scheduler"
	"github.com/SAP/astonish/pkg/store"
)

// The model-facing scheduler tools must not create, change or remove Bot
// routines in either scope, by ID or by name, and a denied personal match
// must not fall through to a team job with the same ID or name.
func TestSchedulerRouting_DeniesBotMutationsWithoutCrossScopeFallback(t *testing.T) {
	ownership := []struct {
		name string
		job  store.ScheduledJob
	}{
		{"mode", store.ScheduledJob{Mode: string(scheduler.ModeBotRoutine)}},
		{"bot-binding", store.ScheduledJob{Mode: string(scheduler.ModeAdaptive), Payload: store.JobPayload{BotID: "bot-1"}}},
		{"routine-binding", store.ScheduledJob{Mode: string(scheduler.ModeAdaptive), Payload: store.JobPayload{BotRoutineID: "routine-1"}}},
	}
	for _, scope := range []string{store.JobScopePersonal, store.JobScopeTeam} {
		for _, tc := range ownership {
			t.Run(scope+"/"+tc.name, func(t *testing.T) {
				personal, team := newMemSchedulerStore(), newMemSchedulerStore()
				ctx := store.WithPersonalSchedulerStore(context.Background(), personal)
				ctx = store.WithSchedulerStore(ctx, team)
				selected, other := personal, team
				if scope == store.JobScopeTeam {
					selected, other = team, personal
				}
				bot := tc.job
				bot.ID, bot.Name = "bot-job", "Bot schedule"
				if err := selected.Add(ctx, &bot); err != nil {
					t.Fatal(err)
				}
				ordinary := &store.ScheduledJob{ID: "ordinary", Name: "ordinary", Mode: string(scheduler.ModeAdaptive)}
				if err := selected.Add(ctx, ordinary); err != nil {
					t.Fatal(err)
				}
				if scope == store.JobScopePersonal {
					if err := other.Add(ctx, &store.ScheduledJob{ID: bot.ID, Name: bot.Name, Mode: string(scheduler.ModeAdaptive)}); err != nil {
						t.Fatal(err)
					}
				}
				resolved, _ := resolveSchedulerStore(ctx, scope)
				for _, route := range []string{"resolve", "id", "name"} {
					t.Run(route, func(t *testing.T) {
						ss := resolved
						if route != "resolve" {
							lookup := bot.ID
							if route == "name" {
								lookup = bot.Name
							}
							job, foundStore, foundScope := findJobAcrossScopes(ctx, lookup)
							if job == nil || foundStore == nil || foundScope != scope {
								t.Fatalf("Bot lookup changed scope: job=%v scope=%q", job, foundScope)
							}
							ss = foundStore
						}
						before := *selected.Get(ctx, bot.ID)
						created, promoted := bot, bot
						created.ID, promoted.ID = "new-bot", ordinary.ID
						disguised := &store.ScheduledJob{ID: bot.ID, Mode: string(scheduler.ModeAdaptive), Enabled: true}
						for operation, err := range map[string]error{
							"add Bot":          ss.Add(ctx, &created),
							"update Bot":       ss.Update(ctx, &bot),
							"disguise Bot":     ss.Update(ctx, disguised),
							"promote ordinary": ss.Update(ctx, &promoted),
							"remove Bot":       ss.Remove(ctx, bot.ID),
						} {
							if !errors.Is(err, store.ErrBotForbidden) {
								t.Errorf("%s: got %v, want ErrBotForbidden", operation, err)
							}
						}
						if got := selected.Get(ctx, bot.ID); got == nil || !reflect.DeepEqual(*got, before) {
							t.Fatalf("denied mutation changed Bot job: %v", got)
						}
						if selected.Get(ctx, created.ID) != nil || !reflect.DeepEqual(selected.Get(ctx, ordinary.ID), ordinary) {
							t.Fatal("denied mutation created or promoted a job")
						}
						if scope == store.JobScopePersonal {
							got := other.Get(ctx, bot.ID)
							if got == nil || got.Name != bot.Name || got.Enabled || store.BotOwnedSchedule(got) || len(other.List(ctx)) != 1 {
								t.Fatalf("denied mutation fell through to other scope: %v", got)
							}
						} else if len(other.List(ctx)) != 0 {
							t.Fatal("denied mutation wrote to other scope")
						}
					})
				}
			})
		}
	}
}

// Ordinary jobs are unaffected by the guard.
func TestSchedulerGuard_AllowsOrdinaryJobs(t *testing.T) {
	team := newMemSchedulerStore()
	ctx := store.WithSchedulerStore(context.Background(), team)
	ss := getEffectiveSchedulerStore(ctx)
	j := &store.ScheduledJob{ID: "j1", Name: "daily", Mode: string(scheduler.ModeAdaptive)}
	if err := ss.Add(ctx, j); err != nil {
		t.Fatal(err)
	}
	j.Enabled = true
	if err := ss.Update(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err := ss.Remove(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if getEffectiveSchedulerStore(context.Background()) != nil {
		t.Fatal("no store must stay nil")
	}
}
