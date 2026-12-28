package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"google.golang.org/adk/session"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/sandbox"
)

// Deleting one work of a Bot: its tasks, handoffs, gates, its specialists'
// conversations for it and its outputs/<work>/ folder are removed for good.
// The library, MEMORY.md, skills, uploads and the other works stay.

// errBotWorkBusy is the 409 text for deleting a work an agent is on.
const errBotWorkBusy = "An agent is working on this work. Wait for its report or ask the Lead to stop it, then delete."

// botWorkFilesHeader tells the client whether the work's files were removed
// ("false": the removal failed; see the run's pendingWorkCleanups).
const botWorkFilesHeader = "X-Bot-Files-Removed"

// errBotWorkCleanupPermanent marks a removal failure that retrying cannot
// fix (an unsafe outputs folder or input): the cleanup is blocked and shown
// to the user instead of being retried.
var errBotWorkCleanupPermanent = errors.New("permanent")

// botWorkCleanupExitBlocked is the script's exit code for an outputs folder
// that is a symlink or outside the workspace.
const botWorkCleanupExitBlocked = 3

// BotWorkDeleteHandler handles DELETE /api/studio/bots/{id}/works/{work}.
//
// Order: one compare-and-set write removes the work from the run and records
// a WorkCleanup (the id stays reserved, so the Lead cannot reuse it while the
// files are removed); the sessions are deleted; the files are removed in the
// computer; the cleanup is then dropped. A failed removal is recorded with
// its error: a temporary one is retried in the background with a growing
// delay (botRetryWorkCleanups), a permanent one is blocked and shown.
func BotWorkDeleteHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	wk, err := process.NormalizeWork(mux.Vars(r)["work"])
	if err != nil || wk == "" {
		respondError(w, http.StatusBadRequest, "invalid work")
		return
	}
	rem, artifactsDir, err := botDeleteWork(r.Context(), t, wk)
	switch {
	case errors.Is(err, process.ErrUnknownWork):
		respondError(w, http.StatusNotFound, "work not found")
		return
	case errors.Is(err, process.ErrWorkBusy):
		respondError(w, http.StatusConflict, errBotWorkBusy)
		return
	case err != nil:
		botInternalError(w, "delete work", err)
		return
	}
	botDeleteWorkSessions(r, rem.Sessions)
	cleanup := process.WorkCleanup{Work: wk, Files: rem.Files, Keep: rem.Keep}
	// The request runs the cleanup itself, holding the work's cleanup lock;
	// a background retry skips it meanwhile (and the new record is not due
	// for WorkCleanupFirstDelay), so two removals never run on one folder.
	unlock := botLockWorkCleanup(t.bot.ID, wk)
	err = botRunWorkCleanup(r, t, artifactsDir, cleanup)
	unlock()
	if err != nil {
		slog.Warn("bot delete work: files", "bot", t.bot.ID, "work", wk, "error", err)
		w.Header().Set(botWorkFilesHeader, "false")
	} else {
		w.Header().Set(botWorkFilesHeader, "true")
	}
	botRespondTeam(w, r, t)
}

// BotWorkCleanupDismissHandler handles DELETE
// /api/studio/bots/{id}/works/{work}/cleanup: the user stops waiting for a
// deleted work's file removal (for example after fixing or removing the
// files by hand). The work's id is released.
func BotWorkCleanupDismissHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	wk, err := process.NormalizeWork(mux.Vars(r)["work"])
	if err != nil || wk == "" {
		respondError(w, http.StatusBadRequest, "invalid work")
		return
	}
	found := false
	if _, err := agentteam.Update(r.Context(), t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		found = run.FinishWorkCleanup(wk)
		return found, nil
	}); err != nil {
		botInternalError(w, "dismiss work cleanup", err)
		return
	}
	if !found {
		respondError(w, http.StatusNotFound, "no pending file removal for this work")
		return
	}
	botRespondTeam(w, r, t)
}

// botDeleteWork removes the work from the run in one compare-and-set write
// and queues a notice for the Lead.
func botDeleteWork(ctx context.Context, t *botTeam, wk string) (*process.WorkRemoval, string, error) {
	var rem *process.WorkRemoval
	var derr error
	artifactsDir := process.DefaultArtifactsDir
	_, err := agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		rem, derr = run.DeleteWork(wk, time.Now())
		artifactsDir = run.Pack.ArtifactsDir()
		if derr != nil {
			return false, nil
		}
		run.Notices = append(run.Notices, fmt.Sprintf("The user deleted the work %s (%s): its tasks and agent conversations are gone and its %s/%s/ files are being removed; do not refer to them.",
			rem.Work.ID, rem.Work.Title, artifactsDir, rem.Work.ID))
		return true, nil
	})
	if err != nil {
		return nil, "", err
	}
	if derr != nil {
		return nil, "", derr
	}
	if rem == nil {
		return nil, "", process.ErrUnknownWork
	}
	return rem, artifactsDir, nil
}

// botRunWorkCleanup removes a deleted work's files and, on success, drops
// its WorkCleanup from the run (releasing the work's id). On failure the
// attempt and its error are recorded (FailWorkCleanup).
func botRunWorkCleanup(r *http.Request, t *botTeam, artifactsDir string, c process.WorkCleanup) error {
	rmErr := botRemoveWorkFilesFor(r, t, artifactsDir, c)
	now := time.Now()
	_, err := agentteam.Update(r.Context(), t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		if rmErr == nil {
			return run.FinishWorkCleanup(c.Work), nil
		}
		return run.FailWorkCleanup(c.Work, botCleanupReason(rmErr), errors.Is(rmErr, errBotWorkCleanupPermanent), now), nil
	})
	if rmErr != nil {
		return rmErr
	}
	return err
}

// botCleanupReason is the user-facing text of a removal failure.
func botCleanupReason(err error) string {
	return strings.TrimPrefix(err.Error(), errBotWorkCleanupPermanent.Error()+": ")
}

// botCleanupRetrying holds the Bots whose cleanup retry is running, so turns
// never start a second one.
var botCleanupRetrying sync.Map

// botCleanupLocks serializes removals of one deleted work's files (the
// delete request and background retries) within this server. Across
// servers the first retry is delayed (process.WorkCleanupFirstDelay) and the
// run lease keeps a Bot's turns on one server.
var botCleanupLocks sync.Map

func botWorkCleanupKey(botID, work string) string { return botID + "\x00" + work }

// botLockWorkCleanup takes the work's cleanup lock and returns its release.
func botLockWorkCleanup(botID, work string) func() {
	m, _ := botCleanupLocks.LoadOrStore(botWorkCleanupKey(botID, work), &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// botTryLockWorkCleanup takes the lock only when it is free.
func botTryLockWorkCleanup(botID, work string) (func(), bool) {
	m, _ := botCleanupLocks.LoadOrStore(botWorkCleanupKey(botID, work), &sync.Mutex{})
	mu := m.(*sync.Mutex)
	if !mu.TryLock() {
		return nil, false
	}
	return mu.Unlock, true
}

// botCleanupRetryTimeout bounds one background retry pass (starting the
// computer plus the removal scripts).
const botCleanupRetryTimeout = 3 * time.Minute

// botRetryWorkCleanups retries, in the background, the file removals of
// deleted works that failed and are due again. It is called before a Lead
// turn but never makes the turn wait; one retry runs per Bot at a time, and
// blocked or not-yet-due cleanups are skipped.
func botRetryWorkCleanups(r *http.Request, t *botTeam, run *process.Run) {
	if run == nil {
		return
	}
	due := run.DueWorkCleanups(time.Now())
	if len(due) == 0 {
		return
	}
	if _, busy := botCleanupRetrying.LoadOrStore(t.bot.ID, true); busy {
		return
	}
	dir := run.Pack.ArtifactsDir()
	// The request's values (tenant stores, user) are kept, its cancellation
	// is not; the pass has its own deadline. This is the same pattern the
	// other background Bot work uses (botAfterUserTurn).
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), botCleanupRetryTimeout)
	r2 := r.Clone(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		defer botCleanupRetrying.Delete(t.bot.ID)
		for _, c := range due {
			unlock, ok := botTryLockWorkCleanup(t.bot.ID, c.Work)
			if !ok {
				continue // the delete request is removing it now
			}
			// Re-read under the lock: the request may have finished it.
			cur, _, err := t.runStore().Load(ctx, t.bot.SessionID)
			var rec *process.WorkCleanup
			if err == nil && cur != nil {
				rec = cur.WorkCleanup(c.Work)
			}
			if rec != nil && !rec.Blocked && (rec.NextAt == nil || !time.Now().Before(*rec.NextAt)) {
				if err := botRunWorkCleanup(r2, t, dir, *rec); err != nil {
					slog.Warn("bot work cleanup: retry", "bot", t.bot.ID, "work", c.Work, "error", err)
				}
			}
			unlock()
		}
	}()
	if botCleanupRetryWait != nil {
		botCleanupRetryWait(done)
	}
}

// botCleanupRetryWait lets tests wait for the background retry.
var botCleanupRetryWait func(done <-chan struct{})

// botDeleteWorkSessions stops and deletes the work's role sessions.
func botDeleteWorkSessions(r *http.Request, sessions []string) {
	svc, _ := codeSessionServices(r)
	uid := effectiveUserID(r)
	for _, sid := range sessions {
		if runner := getChatRunnerRegistry().Get(sid); runner != nil && !runner.IsDone() {
			runner.Stop()
		}
		if svc != nil {
			if err := svc.Delete(r.Context(), &session.DeleteRequest{AppName: BotAppName, UserID: uid, SessionID: sid}); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "not found") {
				slog.Warn("bot delete work: session", "session", sid, "error", err)
			}
		}
		codeForgetActivity(sid)
	}
}

// botRemoveWorkFilesFor removes the work's files in the Bot's computer (tests
// replace it).
var botRemoveWorkFilesFor = func(r *http.Request, t *botTeam, artifactsDir string, c process.WorkCleanup) error {
	pool, err := codeSandboxPool(r)
	if err != nil {
		return err
	}
	if err := botEnsureContainer(r, pool, t.bot.SessionID); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	return botRemoveWorkFiles(ctx, pool.GetBackend(), codeWorkspace(pool), t.bot.SessionID, artifactsDir, c)
}

// botRemoveWorkFiles deletes the work's folder and the files only that work
// reported, in one script (botRemoveWorkScript).
func botRemoveWorkFiles(ctx context.Context, backend sandbox.Backend, ws, sessionID, artifactsDir string, c process.WorkCleanup) error {
	script, err := botRemoveWorkScript(ws, artifactsDir, c)
	if err != nil {
		return fmt.Errorf("%w: %v", errBotWorkCleanupPermanent, err)
	}
	out, code, err := codeExecScript(ctx, backend, sessionID, script)
	if err == nil && code != 0 {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = fmt.Sprintf("exit %d", code)
		}
		if code == botWorkCleanupExitBlocked {
			return fmt.Errorf("%w: %s", errBotWorkCleanupPermanent, msg)
		}
		return fmt.Errorf("file removal failed (exit %d): %s", code, msg)
	}
	return err
}

// botRemoveWorkScript builds the removal script. It never touches anything
// outside <ws>/<outputs>:
//   - the workspace and the outputs folder are resolved with realpath; the
//     outputs folder must be the real <ws>/<outputs> directory (not a
//     symlink), else the script fails (exit 3) and nothing is removed;
//   - the work's folder is removed only when it is a real directory directly
//     in it (a symlink there is unlinked, never followed);
//   - paths other works still report (Keep) are moved aside first and put
//     back afterwards, so a shared file survives;
//   - every other reported path is re-validated, resolved with realpath and
//     removed only when it is a regular file inside the outputs folder.
//
// A missing workspace fails (exit 2) so the cleanup is retried.
func botRemoveWorkScript(ws, artifactsDir string, c process.WorkCleanup) (string, error) {
	wk := c.Work
	norm, err := process.NormalizeWork(wk)
	if err != nil || norm == "" || norm != wk {
		return "", fmt.Errorf("invalid work %q", wk)
	}
	if !process.ValidArtifactPath(artifactsDir) || strings.Contains(artifactsDir, "/") {
		return "", fmt.Errorf("invalid outputs folder %q", artifactsDir)
	}
	ws = strings.TrimRight(ws, "/")
	if ws == "" || !strings.HasPrefix(ws, "/") {
		return "", fmt.Errorf("invalid workspace %q", ws)
	}
	out := shellQuote(artifactsDir)
	lines := []string{
		"set -u",
		"W=$(realpath -e -- " + shellQuote(ws) + " 2>/dev/null) || { echo 'workspace missing' >&2; exit 2; }",
		`[ -e "$W"/` + out + ` ] || [ -L "$W"/` + out + ` ] || exit 0`,
		`[ -L "$W"/` + out + ` ] && { echo 'outputs folder is a symlink' >&2; exit 3; }`,
		`O=$(realpath -e -- "$W"/` + out + `) || exit 3`,
		`{ [ "$O" = "$W"/` + out + ` ] && [ -d "$O" ]; } || { echo 'outputs folder is outside the workspace' >&2; exit 3; }`,
		`D="$O"/` + shellQuote(wk),
	}
	removeDir := `if [ -L "$D" ]; then rm -f -- "$D"; elif [ -d "$D" ]; then rm -rf -- "$D"; fi`
	var keep []string
	for _, p := range c.Keep {
		if process.ValidArtifactPath(p) && strings.HasPrefix(p, wk+"/") {
			keep = append(keep, strings.TrimPrefix(p, wk+"/"))
		}
	}
	// Shared files (regular files inside the work's real folder) are moved
	// aside into a fixed folder per work (.keep-<work>, so a retry after an
	// interrupted run finds them), the work's folder is removed, then they
	// are put back. Each kept file is stored under its index; a file already
	// there from an earlier run is restored, not overwritten. The holding
	// folder is removed only when every restore succeeded, else the script
	// fails (exit 5) and the cleanup is retried.
	lines = append(lines, `K="$O"/`+shellQuote(".keep-"+wk))
	lines = append(lines, `if [ -L "$K" ]; then echo 'holding folder is a symlink' >&2; exit 3; fi`)
	if len(keep) > 0 {
		lines = append(lines, `if [ -d "$D" ] && [ ! -L "$D" ]; then mkdir -p -- "$K" || exit 4; fi`)
		for i, rel := range keep {
			lines = append(lines, fmt.Sprintf(`[ -d "$K" ] && [ ! -e "$K"/%d ] && f=$(realpath -e -- "$D"/%s 2>/dev/null) && [ -f "$f" ] && case "$f" in "$D"/*) mv -- "$f" "$K"/%d || exit 4;; esac`, i, shellQuote(rel), i))
		}
	}
	lines = append(lines, removeDir)
	lines = append(lines, `R=0`)
	for i, rel := range keep {
		lines = append(lines, fmt.Sprintf(`if [ -f "$K"/%d ] && [ ! -L "$K"/%d ]; then t="$D"/%s; { mkdir -p -- "$(dirname -- "$t")" && mv -- "$K"/%d "$t"; } || R=1; fi`, i, i, shellQuote(rel), i))
	}
	// A holding folder left by an earlier run with files this cleanup no
	// longer lists keeps them (R=1) rather than losing them silently.
	lines = append(lines,
		`if [ -d "$K" ]; then if [ "$R" = 0 ] && [ -z "$(ls -A -- "$K")" ]; then rmdir -- "$K"; else echo 'shared files could not be restored' >&2; exit 5; fi; fi`)
	for _, p := range c.Files {
		if !process.ValidArtifactPath(p) || strings.HasPrefix(p, wk+"/") {
			continue
		}
		lines = append(lines, `f=$(realpath -e -- "$O"/`+shellQuote(p)+` 2>/dev/null) && case "$f" in "$O"/*) [ -f "$f" ] && rm -f -- "$f";; esac`)
	}
	lines = append(lines, "exit 0")
	return strings.Join(lines, "\n") + "\n", nil
}
