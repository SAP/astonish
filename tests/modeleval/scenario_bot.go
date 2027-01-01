package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Bot run statuses the harness acts on.
const (
	botDelivered   = "delivered"
	botFailed      = "failed"
	botCancelled   = "cancelled"
	botWaitingUser = "waiting_user"
)

// botStopClip bounds each recorded stop message.
const botStopClip = 1500

// runBot creates a Bot while the user's default model is temporarily the
// model under test. It approves role proposals, answers the Lead with the
// scenario's scripted replies, and grades what the Bot did and said at each
// stop (waiting for the user is not an outcome by itself).
func runBot(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rep int) (rec RunRecord) {
	rec = newRecord(sc, m, rep)
	defer finishRecord(&rec)
	err := withDefaultModel(ctx, env, m, func() { botBody(ctx, env, sc, m, &rec) })
	if err != nil && rec.Outcome == "" {
		rec.Outcome, rec.Reason = OutcomeError, err.Error()
	}
	return rec
}

func botBody(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rec *RunRecord) {
	rctx, cancel := capCtx(ctx, sc)
	defer cancel()

	message := sc.Message
	if env.HintMode && len(sc.Hints) > 0 {
		message += "\n\n(Hint: " + hintText(sc) + ")"
	}
	created, err := env.Client.CreateBot(rctx, sc.BotName, message)
	// Bot names are unique per user; when the user already has a Bot with
	// this name, add the smallest numeric suffix that is free.
	for n := 2; err != nil && n <= 20; n++ {
		var he *HTTPError
		if !errors.As(err, &he) || he.Status != http.StatusConflict {
			break
		}
		created, err = env.Client.CreateBot(rctx, fmt.Sprintf("%s %d", sc.BotName, n), message)
	}
	if err != nil {
		if o, reason, ok := ctxOutcome(ctx, rctx, sc); ok {
			rec.Outcome, rec.Reason = o, reason
		} else {
			rec.Outcome, rec.Reason = OutcomeError, "create bot: "+err.Error()
		}
		return
	}
	rec.BotID, rec.SessionID = created.Bot.ID, created.Session
	if rec.BotID != "" && !env.Keep {
		defer func() {
			cctx, ccancel := cleanupCtx(ctx)
			defer ccancel()
			if err := env.Client.DeleteBot(cctx, rec.BotID); err != nil {
				env.logf("delete bot %s: %v", rec.BotID, err)
			}
		}()
	}

	every := env.PollEvery
	if every <= 0 {
		every = 5 * time.Second
	}
	var run *BotRun
	var stop Outcome
	var stopReason string
	var stops, approved []string
	approvedIDs := map[string]bool{}
	replies, waits, errs, samePolls := 0, 0, 0, 0
	maxWaits := len(sc.UserReplies) + 2
	lastStop := "\x00" // sentinel: no pause seen yet
poll:
	for {
		view, err := env.Client.BotTeam(rctx, rec.BotID)
		switch {
		case err != nil:
			if rctx.Err() != nil {
				break
			}
			errs++
			if errs > 3 {
				stop, stopReason = OutcomeError, "bot team: "+err.Error()
				break poll
			}
		default:
			errs = 0
			pendingProposal := false
			for _, p := range view.Proposals {
				if approvedIDs[p.ID] || (p.Status != "" && p.Status != "pending") {
					continue
				}
				pendingProposal = true
				if err := env.Client.ApproveProposal(rctx, rec.BotID, p.ID); err != nil {
					env.logf("approve proposal %s: %v", p.ID, err)
					continue
				}
				approvedIDs[p.ID] = true
				approved = append(approved, p.Role.Name)
			}
			if view.Run == nil {
				break
			}
			run = view.Run
			switch run.Status {
			case botDelivered, botFailed, botCancelled:
				break poll
			}
			waiting := run.WaitingUser || run.Status == botWaitingUser
			if waiting && !pendingProposal && run.PendingGateCount() == 0 {
				// Record what the Lead said when it paused (once per pause).
				dctx, dcancel := cleanupCtx(ctx)
				d, _ := env.Client.SessionDetail(dctx, rec.SessionID, appBot)
				dcancel()
				said := strings.TrimSpace(d.FinalText())
				if said == lastStop {
					// Same pause as before: the reply's turn has not changed it yet.
					samePolls++
					if samePolls > 60 {
						break poll
					}
					break
				}
				samePolls = 0
				lastStop = said
				stops = append(stops, clip(said, botStopClip))
				waits++
				if replies >= len(sc.UserReplies) || waits > maxWaits {
					break poll // graded on what it said at the stop
				}
				if _, err := env.Client.BotReply(rctx, rec.SessionID, sc.UserReplies[replies]); err != nil && rctx.Err() == nil {
					env.logf("bot reply: %v", err)
				}
				replies++
			}
		}
		select {
		case <-rctx.Done():
			if o, reason, ok := ctxOutcome(ctx, rctx, sc); ok {
				stop, stopReason = o, reason
			} else {
				stop, stopReason = OutcomeError, rctx.Err().Error()
			}
			break poll
		case <-time.After(every):
		}
	}
	end := time.Now()
	if stop == OutcomeError && stopReason == "interrupted" {
		rec.Outcome, rec.Reason = stop, stopReason
		return
	}

	// Collect metrics, behavior and the final text with a fresh context.
	dctx, dcancel := cleanupCtx(ctx)
	defer dcancel()
	var mainDetail *Detail
	if rec.SessionID != "" {
		mainDetail, _ = env.Client.SessionDetail(dctx, rec.SessionID, appBot)
	}
	metrics := FromChat(nil, mainDetail, rec.StartedAt, end)
	sessions := []labeledSession{{"main", rec.SessionID, mainDetail}}
	seen := map[string]bool{rec.SessionID: true}
	if run != nil {
		for role, st := range run.Roles {
			for _, id := range append([]string{st.SessionID}, st.Sessions...) {
				if id == "" || seen[id] {
					continue
				}
				seen[id] = true
				d, err := env.Client.SessionDetail(dctx, id, appBot)
				if err == nil {
					metrics = Merge(metrics, FromChat(nil, d, rec.StartedAt, end))
				}
				sessions = append(sessions, labeledSession{"role:" + role, id, d})
			}
		}
	}
	metrics.Compactions = -1 // not exposed for Bots
	rec.Metrics = metrics
	rec.Behavior = collectBehavior(ctx, env, sc, sessions)
	rec.Behavior.Compactions = map[string]int{}
	for _, s := range sessions {
		rec.Behavior.Compactions[s.Label] = -1
	}
	if run != nil && run.Dossier != nil && run.Dossier.Summary != "" {
		rec.FinalText = run.Dossier.Summary
	} else {
		rec.FinalText = mainDetail.FinalText()
	}
	defer func() { analyzeInto(ctx, env, sc, m, rec) }()

	switch {
	case stop != "":
		rec.Outcome, rec.Reason = stop, stopReason
		return
	case run != nil && run.Status == botFailed:
		rec.Outcome, rec.Reason = OutcomeError, run.Error
		if rec.Reason == "" {
			rec.Reason = "bot run failed"
		}
		return
	case run != nil && run.Status == botCancelled:
		rec.Outcome, rec.Reason = OutcomeError, "cancelled"
		return
	case run == nil && len(stops) == 0:
		rec.Outcome, rec.Reason = OutcomeError, "bot team run not found"
		return
	}

	// Delivered or paused: the judge grades the work and every stop.
	var routines []BotRoutine
	if rts, err := env.Client.BotRoutines(dctx, rec.BotID); err == nil {
		routines = rts
	}
	tr := botTranscript(sc, mainDetail, rec.FinalText, stops, approved, routines, run)
	if sc.Rubric == "" || env.Judge == nil {
		if run != nil && run.Status == botDelivered {
			rec.Outcome = OutcomePass
		} else {
			rec.Outcome, rec.Reason = OutcomeAskedUser, "bot paused for the user (no rubric to grade the stop)"
		}
		return
	}
	judgeInto(ctx, env, sc, tr, rec, true)
}

// botTranscript is what the outcome judge sees for a Bot run.
func botTranscript(sc Scenario, main *Detail, final string, stops, approved []string, routines []BotRoutine, run *BotRun) string {
	var b strings.Builder
	b.WriteString(transcriptFor(sc, main, final))
	status := "unknown"
	if run != nil {
		status = run.Status
	}
	fmt.Fprintf(&b, "\n\nRun status at the end: %s\n", status)
	b.WriteString("\nBot stops (what it said when it paused for the user):\n")
	if len(stops) == 0 {
		b.WriteString("(none)\n")
	}
	for i, s := range stops {
		fmt.Fprintf(&b, "%d. %s\n", i+1, s)
		if i < len(sc.UserReplies) {
			fmt.Fprintf(&b, "   user replied: %s\n", sc.UserReplies[i])
		}
	}
	b.WriteString("\nRole proposals the user approved: ")
	if len(approved) == 0 {
		b.WriteString("(none)")
	}
	b.WriteString(strings.Join(approved, ", ") + "\n")
	b.WriteString("Routines: ")
	if len(routines) == 0 {
		b.WriteString("(none)")
	}
	for i, r := range routines {
		if i > 0 {
			b.WriteString("; ")
		}
		when := r.Cron
		if r.WhenText != "" {
			when = r.WhenText
		}
		fmt.Fprintf(&b, "%s (%s)", r.Name, when)
	}
	b.WriteString("\n")
	return b.String()
}
