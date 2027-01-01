package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
)

func botRoutineDelete(f *botFixture, user, botID, rid string) *httptest.ResponseRecorder {
	base := f.request(user)
	r := httptest.NewRequest(http.MethodDelete, "/api/studio/bots/"+botID+"/routines/"+rid, nil).WithContext(base.Context())
	r = mux.SetURLVars(r, map[string]string{"id": botID, "rid": rid})
	w := httptest.NewRecorder()
	BotRoutineDeleteHandler(w, r)
	return w
}

// Deleting a routine removes only that routine's job, tells the Lead, and
// an unknown id answers 404.
func TestBotRoutineDelete(t *testing.T) {
	f, bt := botRoutineFixture(t)
	ctx := f.request(f.user).Context()
	keep, err := botCreateRoutine(ctx, bt, "Daily quote", "0 8 * * *", "", "Send me a quote.")
	if err != nil {
		t.Fatal(err)
	}
	gone, err := botCreateRoutine(ctx, bt, "Weekly scan", "0 9 * * 1", "", "Scan competitors.")
	if err != nil {
		t.Fatal(err)
	}
	if w := botRoutineDelete(f, f.user, bt.bot.ID, gone.Payload.BotRoutineID); w.Code != http.StatusNoContent {
		t.Fatalf("delete %d %s", w.Code, w.Body.String())
	}
	jobs := botRoutineJobs(ctx, bt)
	if len(jobs) != 1 || jobs[0].ID != keep.ID {
		t.Fatalf("routines after delete %+v", jobs)
	}
	run := f.run(bt)
	if n := len(run.Notices); n == 0 || !strings.Contains(run.Notices[n-1], `deleted the routine "Weekly scan"`) {
		t.Fatalf("notices %v", run.Notices)
	}
	if w := botRoutineDelete(f, f.user, bt.bot.ID, gone.Payload.BotRoutineID); w.Code != http.StatusNotFound {
		t.Fatalf("second delete %d", w.Code)
	}
}

// The Lead's routine_delete tool removes the routine; an unknown id is
// refused without error.
func TestBotRoutineDeleteTool(t *testing.T) {
	f, bt := botRoutineFixture(t)
	ctx := f.request(f.user).Context()
	j, err := botCreateRoutine(ctx, bt, "Weekly scan", "0 9 * * 1", "", "Scan competitors.")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tl := range botRoutineTools(bt) {
		if tl.Name() == "routine_delete" {
			found = true
		}
	}
	if !found {
		t.Fatal("routine_delete tool missing")
	}
	if _, err := botDeleteRoutine(ctx, bt, j.Payload.BotRoutineID); err != nil {
		t.Fatal(err)
	}
	if len(botRoutineJobs(ctx, bt)) != 0 {
		t.Fatal("routine still listed")
	}
	if _, err := botDeleteRoutine(ctx, bt, "rt-missing"); err != errBotRoutineNotFound {
		t.Fatalf("unknown id: %v", err)
	}
}

// routine_create tells the Lead that an empty time zone is UTC; the stored
// routine must run in UTC too, not in the server's zone.
func TestBotRoutineEmptyTimezoneIsUTC(t *testing.T) {
	f, bt := botRoutineFixture(t)
	ctx := f.request(f.user).Context()
	j, err := botCreateRoutine(ctx, bt, "Weekly scan", "0 9 * * 1", "", "Scan competitors.")
	if err != nil {
		t.Fatal(err)
	}
	if j.Schedule.Timezone != "UTC" {
		t.Fatalf("timezone = %q, want UTC", j.Schedule.Timezone)
	}
	if j, err = botCreateRoutine(ctx, bt, "Daily", "0 8 * * *", "Europe/Berlin", "x"); err != nil || j.Schedule.Timezone != "Europe/Berlin" {
		t.Fatalf("explicit zone = %+v %v", j, err)
	}
	if _, err := botCreateRoutine(ctx, bt, "Bad", "0 8 * * *", "Mars/Olympus", "x"); err == nil {
		t.Fatal("unknown zone accepted")
	}
}
