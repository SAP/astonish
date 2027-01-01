package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// Continue in Cloud: the engine pushes a local session's work to a branch on
// origin with the user's own git, and asks the session child for a handoff
// summary written by the session's model.

// handoffCommitMessage is the commit created for uncommitted changes.
const handoffCommitMessage = "astonish: continue in cloud"

// maxHandoffBody bounds the handoff request bodies ({branch}).
const maxHandoffBody = 4 << 10

// handoffBranchRe is the only branch shape a handoff may push to.
var handoffBranchRe = regexp.MustCompile(`^astonish/[a-z0-9][a-z0-9._-]{0,80}$`)

// handoffPushResult is the push route's reply.
type handoffPushResult struct {
	Branch    string `json:"branch"`
	Head      string `json:"head"`
	Committed bool   `json:"committed"`
}

// validHandoffBranch reports whether branch is an astonish/<slug> branch git
// accepts as a ref name.
func validHandoffBranch(branch string) bool {
	if !handoffBranchRe.MatchString(branch) {
		return false
	}
	return !strings.Contains(branch, "..") && !strings.HasSuffix(branch, ".") &&
		!strings.HasSuffix(branch, ".lock") && !strings.Contains(branch, "/.")
}

// handoffPush commits the uncommitted changes under the root (if any) and
// pushes HEAD to refs/heads/<branch> on origin. The local branch, its
// checkout and its upstream are left as they are.
func (g gitRunner) handoffPush(ctx context.Context, branch string) (handoffPushResult, error) {
	res := handoffPushResult{Branch: branch}
	if err := g.requireRepo(ctx); err != nil {
		return res, err
	}
	if _, err := g.run(ctx, []string{"symbolic-ref", "-q", "HEAD"}); err != nil {
		return res, &gitError{msg: "Check out a branch first"}
	}
	if !g.remoteExists(ctx, "origin") {
		return res, &gitError{msg: "This repository has no origin remote"}
	}
	status, err := g.run(ctx, []string{"status", "--porcelain=v1", "--untracked-files=all", "--", "."})
	if err != nil {
		return res, err
	}
	if strings.TrimSpace(status) != "" {
		if _, err := g.run(ctx, []string{"add", "-A", "--", "."}); err != nil {
			return res, err
		}
		// Commit only the session folder's paths, even when other paths of
		// the repository are staged.
		if _, err := g.run(ctx, []string{"commit", "-q", "-m", handoffCommitMessage, "--", "."}); err != nil {
			return res, err
		}
		res.Committed = true
	}
	head, err := g.run(ctx, []string{"rev-parse", "-q", "--verify", "HEAD"})
	if err != nil {
		return res, &gitError{msg: "This branch has no commits to push"}
	}
	res.Head = strings.TrimSpace(head)
	if _, err := g.run(ctx, []string{"push", "origin", "HEAD:refs/heads/" + branch}); err != nil {
		return res, err
	}
	return res, nil
}

// handleHandoffPush is POST …/sessions/{sid}/handoff/push {branch}.
func (s *server) handleHandoffPush(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	var req struct {
		Branch string `json:"branch"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxHandoffBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	branch := strings.TrimSpace(req.Branch)
	if !validHandoffBranch(branch) {
		writeError(w, http.StatusBadRequest, "invalid branch: use astonish/<name>")
		return
	}
	s.sessions.waitRestart(r.Context(), sid)
	if c := s.repoChild(repo, sid); c != nil {
		st, err := c.status(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, "session is not responding")
			return
		}
		if st.Running {
			writeError(w, http.StatusConflict, "Wait for the agent to finish")
			return
		}
	} else if s.store != nil && s.sessions.get(sid) == nil && !s.sessions.startingNow(sid) && s.store.Locked(sid) {
		writeReadOnly(w)
		return
	}
	root, ok := s.sessionRoot(w, r, repo, sid)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), gitSyncTimeout)
	defer cancel()
	unlock := gitLock(root)
	defer unlock()
	res, err := newGitRunner(ctx, root).handoffPush(ctx, branch)
	if err != nil {
		writeGitError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleHandoffSummary is POST …/sessions/{sid}/handoff-summary {branch}: it
// checks the branch like the push route, resumes the session if needed and
// relays the child's answer.
func (s *server) handleHandoffSummary(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxHandoffBody+1))
	if err != nil || len(body) > maxHandoffBody {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var req struct {
		Branch string `json:"branch"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !validHandoffBranch(strings.TrimSpace(req.Branch)) {
		writeError(w, http.StatusBadRequest, "invalid branch: use astonish/<name>")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	s.sessions.waitRestart(r.Context(), r.PathValue("sid"))
	c := s.ensureChild(w, r, repo, r.PathValue("sid"))
	if c == nil {
		return
	}
	c.serve(w, r, "handoff-summary")
}
