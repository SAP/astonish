package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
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
// ("false": the removal failed and is retried before the Lead's next turn).
const botWorkFilesHeader = "X-Bot-Files-Removed"

// BotWorkDeleteHandler handles DELETE /api/studio/bots/{id}/works/{work}.
//
// Order: one compare-and-set write removes the work from the run and records
// a WorkCleanup (the id stays reserved, so the Lead cannot reuse it while the
// files are removed); the sessions are deleted; the files are removed in the
// computer; the cleanup is then dropped. A failed removal stays recorded and
// is retried before the Lead's next turn (botRetryWorkCleanups).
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
	if err := botRunWorkCleanup(r, t, artifactsDir, cleanup); err != nil {
		slog.Warn("bot delete work: files", "bot", t.bot.ID, "work", wk, "error", err)
		w.Header().Set(botWorkFilesHeader, "false")
	} else {
		w.Header().Set(botWorkFilesHeader, "true")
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
// its WorkCleanup from the run (releasing the work's id).
func botRunWorkCleanup(r *http.Request, t *botTeam, artifactsDir string, c process.WorkCleanup) error {
	if err := botRemoveWorkFilesFor(r, t, artifactsDir, c); err != nil {
		return err
	}
	_, err := agentteam.Update(r.Context(), t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		return run.FinishWorkCleanup(c.Work), nil
	})
	return err
}

// botRetryWorkCleanups retries the file removals of deleted works that did
// not finish (the computer was unavailable). It runs before a Lead turn.
func botRetryWorkCleanups(r *http.Request, t *botTeam, run *process.Run) {
	if run == nil || len(run.WorkCleanups) == 0 {
		return
	}
	dir := run.Pack.ArtifactsDir()
	for _, c := range append([]process.WorkCleanup(nil), run.WorkCleanups...) {
		if err := botRunWorkCleanup(r, t, dir, c); err != nil {
			slog.Warn("bot work cleanup: retry", "bot", t.bot.ID, "work", c.Work, "error", err)
		}
	}
}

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
		return err
	}
	out, code, err := codeExecScript(ctx, backend, sessionID, script)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(out))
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
	if len(keep) > 0 {
		// Shared files (regular files inside the work's real folder) are
		// moved aside, the folder is removed, then they are put back.
		lines = append(lines, `K=''`, `if [ -d "$D" ] && [ ! -L "$D" ]; then K=$(mktemp -d "$O"/.keep-XXXXXX) || exit 4; fi`)
		for i, rel := range keep {
			lines = append(lines, fmt.Sprintf(`[ -n "$K" ] && f=$(realpath -e -- "$D"/%s 2>/dev/null) && [ -f "$f" ] && case "$f" in "$D"/*) mv -- "$f" "$K"/%d;; esac`, shellQuote(rel), i))
		}
		lines = append(lines, removeDir)
		for i, rel := range keep {
			lines = append(lines, fmt.Sprintf(`if [ -n "$K" ] && [ -f "$K"/%d ]; then t="$D"/%s; mkdir -p -- "$(dirname -- "$t")" && mv -- "$K"/%d "$t"; fi`, i, shellQuote(rel), i))
		}
		lines = append(lines, `[ -z "$K" ] || rm -rf -- "$K"`)
	} else {
		lines = append(lines, removeDir)
	}
	for _, p := range c.Files {
		if !process.ValidArtifactPath(p) || strings.HasPrefix(p, wk+"/") {
			continue
		}
		lines = append(lines, `f=$(realpath -e -- "$O"/`+shellQuote(p)+` 2>/dev/null) && case "$f" in "$O"/*) [ -f "$f" ] && rm -f -- "$f";; esac`)
	}
	lines = append(lines, "exit 0")
	return strings.Join(lines, "\n") + "\n", nil
}
