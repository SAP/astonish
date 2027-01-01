package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/scheduler"
	"github.com/SAP/astonish/pkg/store"
)

// Bot routines: scheduled jobs (mode bot_routine) that wake a Bot's
// Lead with an instruction. A routine lives in the scheduler store of
// the Bot's scope; its payload binds it to the Bot (bot_id, bot_scope,
// bot_routine_id) and BotRoutineRun revalidates that binding on every run.
// Run history is kept on the team run (Run.Events, kind "routine").

// BotRoutineView is a routine in API responses.
type BotRoutineView struct {
	ID          string              `json:"id"`
	JobID       string              `json:"jobId"`
	Name        string              `json:"name"`
	Instruction string              `json:"instruction"`
	WhenText    string              `json:"whenText"`
	Cron        string              `json:"cron"`
	TZ          string              `json:"tz,omitempty"`
	Paused      bool                `json:"paused"`
	NextRun     *time.Time          `json:"nextRun,omitempty"`
	LastRun     *time.Time          `json:"lastRun,omitempty"`
	LastStatus  string              `json:"lastStatus,omitempty"`
	History     []BotRoutineHistory `json:"history"`
	// Results always go to the Bot's own session. Notify additionally sends
	// them to the owner's linked channels: NotifyChannels lists the channel
	// types (empty: every linked channel).
	Notify         bool     `json:"notify"`
	NotifyChannels []string `json:"notifyChannels"`
}

// BotRoutineHistory is one routine run.
type BotRoutineHistory struct {
	RunAt  time.Time `json:"runAt"`
	Status string    `json:"status"`
	Reason string    `json:"reason,omitempty"`
}

// botScheduler is the scheduler store of the Bot's scope.
func botScheduler(ctx context.Context, scope store.BotScope) store.SchedulerStore {
	svc := store.FromContext(ctx)
	if svc == nil {
		return nil
	}
	if scope == store.BotScopeTeam {
		return svc.Scheduler
	}
	return svc.PersonalScheduler
}

// botRoutineJobs lists the Bot's routine jobs.
func botRoutineJobs(ctx context.Context, t *botTeam) []*store.ScheduledJob {
	ss := botScheduler(ctx, t.stores.Scope)
	if ss == nil {
		return nil
	}
	var out []*store.ScheduledJob
	for _, j := range ss.List(ctx) {
		if j != nil && j.Mode == string(scheduler.ModeBotRoutine) && j.Payload.BotID == t.bot.ID {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// botWhenText describes a cron schedule in plain words (common shapes;
// anything else is shown as the expression).
func botWhenText(cron, tz string) string {
	f := strings.Fields(cron)
	suffix := ""
	if tz != "" {
		suffix = " (" + tz + ")"
	}
	if len(f) != 5 {
		return cron + suffix
	}
	min, hour, dom, mon, dow := f[0], f[1], f[2], f[3], f[4]
	at := func() string {
		if len(min) == 1 {
			min = "0" + min
		}
		if len(hour) == 1 {
			hour = "0" + hour
		}
		return hour + ":" + min
	}
	days := map[string]string{"0": "Sunday", "1": "Monday", "2": "Tuesday", "3": "Wednesday", "4": "Thursday", "5": "Friday", "6": "Saturday", "7": "Sunday",
		"1-5": "weekday"}
	numeric := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	switch {
	case cron == "* * * * *":
		return "Every minute" + suffix
	case strings.HasPrefix(min, "*/") && hour == "*" && dom == "*" && mon == "*" && dow == "*":
		return "Every " + strings.TrimPrefix(min, "*/") + " minutes" + suffix
	case numeric(min) && hour == "*" && dom == "*" && mon == "*" && dow == "*":
		return "Every hour at :" + fmt.Sprintf("%02s", min) + suffix
	case numeric(min) && numeric(hour) && dom == "*" && mon == "*" && dow == "*":
		return "Every day at " + at() + suffix
	case numeric(min) && numeric(hour) && dom == "*" && mon == "*" && days[dow] != "":
		return "Every " + days[dow] + " at " + at() + suffix
	case numeric(min) && numeric(hour) && numeric(dom) && mon == "*" && dow == "*":
		return "Every month on day " + dom + " at " + at() + suffix
	}
	return cron + suffix
}

func botRoutineView(j *store.ScheduledJob, run *process.Run) BotRoutineView {
	v := BotRoutineView{ID: j.Payload.BotRoutineID, JobID: j.ID, Name: j.Name, Instruction: j.Payload.Instructions,
		Cron: j.Schedule.Cron, TZ: j.Schedule.Timezone, WhenText: botWhenText(j.Schedule.Cron, j.Schedule.Timezone),
		Paused: !j.Enabled, NextRun: j.NextRun, LastRun: j.LastRun, LastStatus: j.LastStatus, History: []BotRoutineHistory{},
		NotifyChannels: []string{}}
	if botRoutineNotifies(j.Delivery) {
		v.Notify = true
		v.NotifyChannels = append(v.NotifyChannels, j.Delivery.ChannelFilter...)
	}
	if run != nil {
		for i := len(run.Events) - 1; i >= 0 && len(v.History) < 10; i-- {
			e := run.Events[i]
			if e.Kind == "routine" && e.Ref == v.ID {
				v.History = append(v.History, BotRoutineHistory{RunAt: e.At, Status: e.Status, Reason: e.Text})
			}
		}
	}
	return v
}

// A routine's result is always delivered in the Bot's own session (the
// scheduler never sends Bot routines to channels). The optional channel
// notification is kept in the job's delivery settings: mode owner, with the
// channel types in channel_filter (empty: every linked channel).
func botRoutineNotifies(d store.JobDelivery) bool {
	return d.Mode == string(scheduler.DeliveryModeOwner)
}

// botRoutineChannels are the channel types a routine may notify (the
// channels that support owner linking).
var botRoutineChannels = map[string]bool{"telegram": true, "slack": true, "email": true}

// errBotRoutineChannel reports an unknown channel in a notify request.
var errBotRoutineChannel = errors.New("unknown channel")

// botRoutineDelivery is the delivery setting of a routine. Channels are
// normalized and must be known channel types ("all" or none = every linked
// channel).
func botRoutineDelivery(notify bool, channels []string) (store.JobDelivery, error) {
	if !notify {
		return store.JobDelivery{}, nil
	}
	var cs []string
	seen := map[string]bool{}
	for _, c := range channels {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" || c == "all" || seen[c] {
			continue
		}
		if !botRoutineChannels[c] {
			return store.JobDelivery{}, fmt.Errorf("%w %q (use telegram, slack or email)", errBotRoutineChannel, c)
		}
		seen[c] = true
		cs = append(cs, c)
	}
	return store.JobDelivery{Mode: string(scheduler.DeliveryModeOwner), ChannelFilter: cs}, nil
}

// botRoutineTargets describes where a routine's result goes.
func botRoutineTargets(d store.JobDelivery) string {
	if !botRoutineNotifies(d) {
		return "this conversation"
	}
	if len(d.ChannelFilter) == 0 {
		return "this conversation and the user's linked channels"
	}
	return "this conversation and " + strings.Join(d.ChannelFilter, ", ")
}

// botSetRoutineNotify sets a routine's channel notification.
func botSetRoutineNotify(ctx context.Context, t *botTeam, id string, notify bool, channels []string) (*store.ScheduledJob, error) {
	j := botFindRoutine(ctx, t, id)
	if j == nil {
		return nil, errors.New("routine not found")
	}
	d, err := botRoutineDelivery(notify, channels)
	if err != nil {
		return nil, err
	}
	j.Delivery = d
	if err := botScheduler(ctx, t.stores.Scope).Update(ctx, j); err != nil {
		return nil, err
	}
	return j, nil
}

// botCreateRoutine adds a routine job for the Bot.
func botCreateRoutine(ctx context.Context, t *botTeam, name, cron, tz, instruction string) (*store.ScheduledJob, error) {
	name, instruction = strings.TrimSpace(name), strings.TrimSpace(instruction)
	if name == "" || instruction == "" {
		return nil, errors.New("name and instruction are required")
	}
	if err := scheduler.ValidateCron(strings.TrimSpace(cron)); err != nil {
		return nil, err
	}
	// An empty time zone is UTC, as the tool tells the Lead; it used to mean
	// the server's zone, so a routine "at 09:00 UTC" ran at the server's 09:00.
	if tz = strings.TrimSpace(tz); tz == "" {
		tz = "UTC"
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return nil, fmt.Errorf("unknown time zone %q", tz)
	}
	ss := botScheduler(ctx, t.stores.Scope)
	if ss == nil {
		return nil, errors.New("schedules are not available for this Bot")
	}
	job := &store.ScheduledJob{
		Name: t.bot.Name + " · " + name, Mode: string(scheduler.ModeBotRoutine),
		Schedule: store.JobSchedule{Cron: strings.TrimSpace(cron), Timezone: tz},
		Payload:  store.JobPayload{BotID: t.bot.ID, BotScope: string(t.stores.Scope), BotRoutineID: "rt-" + botNewID(), Instructions: instruction},
		Enabled:  true, CreatedAt: time.Now(), OwnerID: t.bot.OwnerID, Scope: string(t.stores.Scope), TeamSlug: store.TeamSlugFromContext(ctx),
		LastStatus: "pending",
	}
	job.NextRun = scheduler.ComputeNextRun(job.Schedule.Cron, job.Schedule.Timezone)
	if err := ss.Add(ctx, job); err != nil {
		return nil, err
	}
	return job, nil
}

// botFindRoutine returns the Bot's routine by routine id or job id.
func botFindRoutine(ctx context.Context, t *botTeam, id string) *store.ScheduledJob {
	for _, j := range botRoutineJobs(ctx, t) {
		if j.Payload.BotRoutineID == id || j.ID == id {
			return j
		}
	}
	return nil
}

// botSetRoutinePaused pauses or resumes a routine.
func botSetRoutinePaused(ctx context.Context, t *botTeam, id string, paused bool) (*store.ScheduledJob, error) {
	j := botFindRoutine(ctx, t, id)
	if j == nil {
		return nil, errors.New("routine not found")
	}
	j.Enabled = !paused
	if !paused {
		j.NextRun = scheduler.ComputeNextRun(j.Schedule.Cron, j.Schedule.Timezone)
	}
	if err := botScheduler(ctx, t.stores.Scope).Update(ctx, j); err != nil {
		return nil, err
	}
	return j, nil
}

// errBotRoutineNotFound reports an unknown routine id.
var errBotRoutineNotFound = errors.New("routine not found")

// botDeleteRoutine permanently removes one routine of the Bot. Its run
// history (Run.Events) stays on the team run.
func botDeleteRoutine(ctx context.Context, t *botTeam, id string) (*store.ScheduledJob, error) {
	j := botFindRoutine(ctx, t, id)
	if j == nil {
		return nil, errBotRoutineNotFound
	}
	ss := botScheduler(ctx, t.stores.Scope)
	if ss == nil {
		return nil, errors.New("schedules are not available for this Bot")
	}
	if err := ss.Remove(ctx, j.ID); err != nil {
		// Removed concurrently (another request or the Bot's own delete).
		if botFindRoutine(ctx, t, id) == nil {
			return nil, errBotRoutineNotFound
		}
		return nil, err
	}
	return j, nil
}

// botDeleteRoutines removes every routine of a Bot (Bot deletion).
func botDeleteRoutines(ctx context.Context, t *botTeam) {
	ss := botScheduler(ctx, t.stores.Scope)
	if ss == nil {
		return
	}
	for _, j := range botRoutineJobs(ctx, t) {
		if err := ss.Remove(ctx, j.ID); err != nil {
			slog.Warn("bot delete: routine", "bot", t.bot.ID, "job", j.ID, "error", err)
		}
	}
}

// botRoutineMessage is the Lead's input for a routine run.
func botRoutineMessage(name, instruction string) string {
	return "**Routine** " + strings.TrimSpace(name) + ": " + strings.TrimSpace(instruction)
}

// botRecordRoutine adds a routine run to the run's history.
func botRecordRoutine(ctx context.Context, t *botTeam, routineID, status, reason string) {
	_, _ = agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		run.AddEvent(process.RunEvent{At: time.Now(), Kind: "routine", Ref: routineID, Status: status, Text: reason})
		return true, nil
	})
}

// botRunRoutine delivers one routine run to the Bot: its instruction is
// queued for the Lead and the team wakes.
func botRunRoutine(r *http.Request, t *botTeam, j *store.ScheduledJob) error {
	name := strings.TrimPrefix(j.Name, t.bot.Name+" · ")
	if t.bot.Status == store.BotStatusDeleted {
		return errors.New("the Bot was deleted")
	}
	if pool, err := codeSandboxPool(r); err == nil {
		if err := botEnsureContainer(r, pool, t.bot.SessionID); err != nil {
			botRecordRoutine(r.Context(), t, j.Payload.BotRoutineID, "failed", err.Error())
			return err
		}
	}
	var also func(*process.Run) bool
	if botRoutineNotifies(j.Delivery) {
		// The run tells this routine's channels its result (botNotifyRoutines).
		ref := process.ExternalRef{Type: process.ExternalRoutine, RoutineID: j.Payload.BotRoutineID, Name: name,
			Channels: append([]string(nil), j.Delivery.ChannelFilter...)}
		also = func(run *process.Run) bool {
			for _, rq := range run.Requesters {
				if rq.Type == process.ExternalRoutine && rq.RoutineID == ref.RoutineID {
					return true
				}
			}
			run.Requesters = append(run.Requesters, ref)
			return true
		}
	}
	if err := botInputWith(r, t, botRoutineMessage(name, j.Payload.Instructions), also); err != nil {
		botRecordRoutine(r.Context(), t, j.Payload.BotRoutineID, "failed", err.Error())
		return err
	}
	botRecordRoutine(r.Context(), t, j.Payload.BotRoutineID, "succeeded", "")
	return nil
}

// BotRoutineRun is the scheduler callback for bot_routine jobs. ctx must
// carry the owner-scoped services of the job's scope; the binding is
// revalidated against the Bot store of that scope.
func BotRoutineRun(ctx context.Context, job *scheduler.Job) (string, error) {
	scope, err := botScopeOf(job.Payload.BotScope)
	if err != nil {
		return "", err
	}
	st := botStoresCtx(ctx, scope)
	if st == nil {
		return "", errors.New("the Bot's store is not available")
	}
	b, err := st.Bots.Get(ctx, job.Payload.BotID)
	if err != nil {
		return "", fmt.Errorf("bot routine %q: %w", job.Name, err)
	}
	// Fail closed: every routine records its Bot's owner at creation.
	if job.OwnerID == "" || b.OwnerID != job.OwnerID {
		return "", errors.New("the routine does not belong to the Bot's owner")
	}
	t := &botTeam{bot: b, stores: st}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/internal/bots/routine", nil)
	if err != nil {
		return "", err
	}
	j := &store.ScheduledJob{ID: job.ID, Name: job.Name, Payload: store.JobPayload{BotID: job.Payload.BotID, BotRoutineID: job.Payload.BotRoutineID, Instructions: job.Payload.Instructions},
		Delivery: store.JobDelivery{Mode: string(job.Delivery.Mode), ChannelFilter: job.Delivery.ChannelFilter}}
	if err := botRunRoutine(req, t, j); err != nil {
		return "", err
	}
	return "Routine sent to " + b.Name, nil
}

// --- HTTP ----------------------------------------------------------------------

func registerBotRoutineRoutes(router *mux.Router) {
	router.HandleFunc("/api/studio/bots/{id}/routines", BotRoutinesListHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{id}/routines/{rid}", BotRoutineDeleteHandler).Methods(http.MethodDelete)
	router.HandleFunc("/api/studio/bots/{id}/routines/{rid}/test", BotRoutineTestHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/routines/{rid}/pause", BotRoutinePauseHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/routines/{rid}/resume", BotRoutinePauseHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/routines/{rid}/notify", BotRoutineNotifyHandler).Methods(http.MethodPut)
	if codeTestRoutesEnabled() {
		// Test-only stand-in for the Lead's routine_create tool.
		router.HandleFunc("/api/studio/bots/{id}/routines/_create", BotRoutineTestCreateHandler).Methods(http.MethodPost)
	}
}

func botRoutineRun(ctx context.Context, t *botTeam) *process.Run {
	run, _, _ := t.runStore().Load(ctx, t.bot.SessionID)
	return run
}

// BotRoutinesListHandler handles GET /api/studio/bots/{id}/routines.
func BotRoutinesListHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	run := botRoutineRun(r.Context(), t)
	out := []BotRoutineView{}
	for _, j := range botRoutineJobs(r.Context(), t) {
		out = append(out, botRoutineView(j, run))
	}
	respondJSON(w, http.StatusOK, out)
}

// BotRoutineDeleteHandler handles DELETE .../routines/{rid}: removes the
// routine for good (it no longer runs) and answers 204.
func BotRoutineDeleteHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	j, err := botDeleteRoutine(r.Context(), t, mux.Vars(r)["rid"])
	if errors.Is(err, errBotRoutineNotFound) {
		respondError(w, http.StatusNotFound, "routine not found")
		return
	}
	if err != nil {
		botInternalError(w, "delete routine", err)
		return
	}
	botNoticeRoutineDeleted(r.Context(), t, j)
	w.WriteHeader(http.StatusNoContent)
}

// botNoticeRoutineDeleted tells the Lead (next turn) that the user removed
// a routine, so it does not refer to it or recreate it unasked.
func botNoticeRoutineDeleted(ctx context.Context, t *botTeam, j *store.ScheduledJob) {
	name := strings.TrimPrefix(j.Name, t.bot.Name+" · ")
	_, err := agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		run.Notices = append(run.Notices, fmt.Sprintf("The user deleted the routine %q (%s); it no longer runs.", name, j.Payload.BotRoutineID))
		return true, nil
	})
	if err != nil {
		slog.Warn("bot routine delete: notice", "bot", t.bot.ID, "error", err)
	}
}

// BotRoutineTestHandler handles POST .../routines/{rid}/test: runs it once now.
func BotRoutineTestHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	j := botFindRoutine(r.Context(), t, mux.Vars(r)["rid"])
	if j == nil {
		respondError(w, http.StatusNotFound, "routine not found")
		return
	}
	if err := botRunRoutine(r, t, j); err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, botRoutineView(j, botRoutineRun(r.Context(), t)))
}

// BotRoutinePauseHandler handles POST .../routines/{rid}/{pause|resume}.
func BotRoutinePauseHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	paused := strings.HasSuffix(r.URL.Path, "/pause")
	j, err := botSetRoutinePaused(r.Context(), t, mux.Vars(r)["rid"], paused)
	if err != nil {
		respondError(w, http.StatusNotFound, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, botRoutineView(j, botRoutineRun(r.Context(), t)))
}

// BotRoutineNotifyHandler handles PUT .../routines/{rid}/notify
// {notify, channels}: whether the routine's result is also sent to the
// owner's linked channels (it always reaches the Bot's session).
func BotRoutineNotifyHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	var body struct {
		Notify   bool     `json:"notify"`
		Channels []string `json:"channels"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		return
	}
	j, err := botSetRoutineNotify(r.Context(), t, mux.Vars(r)["rid"], body.Notify, body.Channels)
	if errors.Is(err, errBotRoutineChannel) {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		respondError(w, http.StatusNotFound, "routine not found")
		return
	}
	respondJSON(w, http.StatusOK, botRoutineView(j, botRoutineRun(r.Context(), t)))
}

// BotRoutineTestCreateHandler handles POST .../routines/_create (test routes).
func BotRoutineTestCreateHandler(w http.ResponseWriter, r *http.Request) {
	if !codeTestRoutesEnabled() {
		http.NotFound(w, r)
		return
	}
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	var body BotRoutineArgs
	if err := decodeJSONBody(w, r, &body); err != nil {
		return
	}
	j, err := botCreateRoutine(r.Context(), t, body.Name, body.Cron, body.TZ, body.Instruction)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.Notify != nil && *body.Notify {
		if j, err = botSetRoutineNotify(r.Context(), t, j.Payload.BotRoutineID, true, body.NotifyChannels); err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	respondJSON(w, http.StatusCreated, botRoutineView(j, nil))
}

// --- Lead tools ------------------------------------------------------------

// BotRoutineArgs creates or changes a routine.
type BotRoutineArgs struct {
	ID          string `json:"id,omitempty" jsonschema:"routine_update/routine_pause/routine_delete: the routine id (rt-...)."`
	Name        string `json:"name" jsonschema:"Short name, e.g. Weekly competitor scan."`
	Cron        string `json:"cron" jsonschema:"When, as a 5-field cron expression (minute hour day-of-month month day-of-week), e.g. 0 9 * * 1 for Mondays at 09:00."`
	TZ          string `json:"tz,omitempty" jsonschema:"IANA time zone, e.g. Europe/Berlin: the user's if known (empty: UTC)."`
	Instruction string `json:"instruction" jsonschema:"What you should do each time, as you would write it to yourself."`
	Paused      *bool  `json:"paused,omitempty" jsonschema:"routine_pause: true pauses, false resumes."`
	// Results always arrive in this conversation. Notify also sends them to
	// the user's linked channels; set it only when the user asks for that.
	Notify         *bool    `json:"notify,omitempty" jsonschema:"Also send each result to the user's linked channels (Telegram, Slack, email). Only when the user asks for it; results always arrive in this conversation."`
	NotifyChannels []string `json:"notify_channels,omitempty" jsonschema:"With notify: only these channel types, e.g. telegram (default: every linked channel)."`
}

func botRoutineTools(t *botTeam) []tool.Tool {
	var out []tool.Tool
	add := func(tl tool.Tool, err error) {
		if err != nil {
			slog.Warn("bot routine tool", "error", err)
			return
		}
		out = append(out, tl)
	}
	add(functiontool.New(functiontool.Config{
		Name: "routine_create",
		Description: "Create a routine: an instruction you get on a schedule (you then do it with your team). " +
			"Its result is posted here, in your conversation with the user. When the user already gave the schedule (\"every Monday at 9:00\"), create it right away and tell them; " +
			"otherwise confirm it with ask_user first. A missing time zone is not a reason to ask: use one the user or MEMORY.md named, else UTC, and say which you used.",
	}, func(ctx tool.Context, args BotRoutineArgs) (map[string]any, error) {
		if args.Notify != nil && *args.Notify {
			if _, err := botRoutineDelivery(true, args.NotifyChannels); err != nil {
				return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
			}
		}
		j, err := botCreateRoutine(ctx, t, args.Name, args.Cron, args.TZ, args.Instruction)
		if err != nil {
			return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
		}
		if args.Notify != nil && *args.Notify {
			if nj, err := botSetRoutineNotify(ctx, t, j.Payload.BotRoutineID, true, args.NotifyChannels); err == nil {
				j = nj
			}
		}
		return map[string]any{"ok": true, "routine": j.Payload.BotRoutineID, "when": botWhenText(j.Schedule.Cron, j.Schedule.Timezone), "nextRun": j.NextRun,
			"deliversTo": botRoutineTargets(j.Delivery)}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name:        "routine_update",
		Description: "Change a routine's name, schedule, instruction or channel notification (notify) when the user asks.",
	}, func(ctx tool.Context, args BotRoutineArgs) (map[string]any, error) {
		j := botFindRoutine(ctx, t, args.ID)
		if j == nil {
			return map[string]any{"ok": false, "refused": true, "reason": "unknown routine"}, nil
		}
		if strings.TrimSpace(args.Cron) != "" {
			if err := scheduler.ValidateCron(strings.TrimSpace(args.Cron)); err != nil {
				return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
			}
			j.Schedule.Cron = strings.TrimSpace(args.Cron)
		}
		if args.TZ != "" {
			j.Schedule.Timezone = args.TZ
		}
		if strings.TrimSpace(args.Name) != "" {
			j.Name = t.bot.Name + " · " + strings.TrimSpace(args.Name)
		}
		if strings.TrimSpace(args.Instruction) != "" {
			j.Payload.Instructions = strings.TrimSpace(args.Instruction)
		}
		if args.Notify != nil {
			d, err := botRoutineDelivery(*args.Notify, args.NotifyChannels)
			if err != nil {
				return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
			}
			j.Delivery = d
		}
		j.NextRun = scheduler.ComputeNextRun(j.Schedule.Cron, j.Schedule.Timezone)
		if err := botScheduler(ctx, t.stores.Scope).Update(ctx, j); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		return map[string]any{"ok": true, "routine": j.Payload.BotRoutineID, "when": botWhenText(j.Schedule.Cron, j.Schedule.Timezone),
			"deliversTo": botRoutineTargets(j.Delivery)}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name:        "routine_pause",
		Description: "Pause (paused=true) or resume (paused=false) a routine.",
	}, func(ctx tool.Context, args BotRoutineArgs) (map[string]any, error) {
		paused := args.Paused == nil || *args.Paused
		j, err := botSetRoutinePaused(ctx, t, args.ID, paused)
		if err != nil {
			return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
		}
		return map[string]any{"ok": true, "routine": j.Payload.BotRoutineID, "paused": !j.Enabled}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name: "routine_delete",
		Description: "Delete a routine for good. Only when the user asked to remove it, and confirm first with ask_user (name the routine and its schedule); " +
			"to stop it for a while use routine_pause instead.",
	}, func(ctx tool.Context, args BotRoutineArgs) (map[string]any, error) {
		j, err := botDeleteRoutine(ctx, t, args.ID)
		if err != nil {
			return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
		}
		return map[string]any{"ok": true, "routine": j.Payload.BotRoutineID, "deleted": true}, nil
	}))
	return out
}
