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

// BotWorkDeleteHandler handles DELETE /api/studio/bots/{id}/works/{work}.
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
	if err := botRemoveWorkFilesFor(r, t, artifactsDir, wk, rem.Files); err != nil {
		slog.Warn("bot delete work: files", "bot", t.bot.ID, "work", wk, "error", err)
		w.Header().Set("X-Bot-Files-Removed", "false")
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
		run.Notices = append(run.Notices, fmt.Sprintf("The user deleted the work %s (%s): its tasks, agent conversations and %s/%s/ files are gone; do not refer to them.",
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
var botRemoveWorkFilesFor = func(r *http.Request, t *botTeam, artifactsDir, wk string, files []string) error {
	pool, err := codeSandboxPool(r)
	if err != nil {
		return err
	}
	if err := botEnsureContainer(r, pool, t.bot.SessionID); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	return botRemoveWorkFiles(ctx, pool.GetBackend(), codeWorkspace(pool), t.bot.SessionID, artifactsDir, wk, files)
}

// botRemoveWorkFiles deletes outputs/<work>/ and the files only that work
// reported. It never touches anything outside the outputs folder: the work
// is a normalized slug, every reported path is re-validated and resolved
// with realpath, and only a regular file inside <ws>/<outputs>/ is removed.
func botRemoveWorkFiles(ctx context.Context, backend sandbox.Backend, ws, sessionID, artifactsDir, wk string, files []string) error {
	script := botRemoveWorkScript(ws, artifactsDir, wk, files)
	if script == "" {
		return errors.New("invalid work")
	}
	out, code, err := codeExecScript(ctx, backend, sessionID, script)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(out))
	}
	return err
}

// botRemoveWorkScript builds the removal script ("" when the input is unsafe).
func botRemoveWorkScript(ws, artifactsDir, wk string, files []string) string {
	norm, err := process.NormalizeWork(wk)
	if err != nil || norm == "" || norm != wk || !process.ValidArtifactPath(artifactsDir) || strings.Contains(artifactsDir, "/") {
		return ""
	}
	ws = strings.TrimRight(ws, "/")
	if ws == "" || !strings.HasPrefix(ws, "/") {
		return ""
	}
	var b strings.Builder
	b.WriteString("cd " + shellQuote(ws) + " || exit 0\n")
	b.WriteString("rm -rf -- " + shellQuote(artifactsDir+"/"+wk) + "\n")
	root := shellQuote(ws + "/" + artifactsDir + "/")
	for _, p := range files {
		if !process.ValidArtifactPath(p) {
			continue
		}
		b.WriteString("f=$(realpath -e -- " + shellQuote(artifactsDir+"/"+p) + " 2>/dev/null) && case \"$f\" in " + root + "*) [ -f \"$f\" ] && rm -f -- \"$f\";; esac\n")
	}
	b.WriteString("exit 0\n")
	return b.String()
}
