package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// gradeTimeout bounds download + hidden tests after a timed-out task turn.
var gradeTimeout = 3 * time.Minute

// runtimeBusyWait is the pause before resending a turn the daemon refused
// because the session's compute was still starting (tests shrink it).
var runtimeBusyWait = 10 * time.Second

// isRuntimeBusy reports a turn that never reached the model because the
// session runtime could not be built yet.
func isRuntimeBusy(res ChatResult) bool {
	return strings.Contains(res.Err, "construct scoped Chat runtime") || strings.Contains(res.Err, "compute lifecycle busy")
}

// tapCount matches `# pass N` (TAP) and `ℹ pass N` (spec reporter).
var tapCount = regexp.MustCompile(`(?m)^\s*(?:#|ℹ)\s*(pass|fail)\s+(\d+)\s*$`)

// tapFailed matches a failed top-level TAP test (`not ok N - name`);
// indented lines are subtests and are skipped.
var tapFailed = regexp.MustCompile(`(?m)^not ok \d+ - (.+?)\s*$`)

// maxHiddenFailed bounds the failed test names kept per record.
const maxHiddenFailed = 20

// parseTAPFailures returns the names of the failed top-level tests.
func parseTAPFailures(out string) []string {
	var names []string
	for _, m := range tapFailed.FindAllStringSubmatch(out, -1) {
		if len(names) == maxHiddenFailed {
			break
		}
		names = append(names, m[1])
	}
	return names
}

// hiddenReason is the fail reason for hidden tests, naming the failed ones.
func hiddenReason(prefix string, pass, total int, failed []string) string {
	r := fmt.Sprintf("%s %d/%d", prefix, pass, total)
	if len(failed) > 0 {
		r += " (failed: " + strings.Join(failed, "; ") + ")"
	}
	return r
}

// parseTAP reads node --test summary counts.
func parseTAP(out string) (pass, fail int) {
	for _, m := range tapCount.FindAllStringSubmatch(out, -1) {
		n, _ := strconv.Atoi(m[2])
		if m[1] == "pass" {
			pass = n
		} else {
			fail = n
		}
	}
	return pass, fail
}

// runCode seeds a fixture into a pinned Chat session's /workspace, lets the
// model implement it, downloads the result and grades it with hidden tests in
// a network-less container.
func runCode(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rep int) (rec RunRecord) {
	rec = newRecord(sc, m, rep)
	defer finishRecord(&rec)
	rctx, cancel := capCtx(ctx, sc)
	defer cancel()

	project := filepath.Base(sc.Fixture)
	wsDir := "/workspace/" + project

	// (1) Create the session with a cheap pinned turn.
	first, err := env.Client.Chat(rctx, ChatRequest{Message: "Reply with just ok.", Provider: m.Provider, Model: m.Model, AutoApprove: true}, nil)
	rec.SessionID = first.SessionID
	if rec.SessionID != "" && !env.Keep {
		defer func() {
			cctx, ccancel := cleanupCtx(ctx)
			defer ccancel()
			if err := env.Client.DeleteSession(cctx, rec.SessionID, appChat); err != nil {
				env.logf("delete session %s: %v", rec.SessionID, err)
			}
		}()
	}
	if err != nil || first.Err != "" || rec.SessionID == "" {
		if o, reason, ok := ctxOutcome(ctx, rctx, sc); ok {
			rec.Outcome, rec.Reason = o, reason
			return rec
		}
		msg := first.Err
		if err != nil {
			msg = err.Error()
		}
		if msg == "" {
			msg = "no session id"
		}
		rec.Outcome, rec.Reason = OutcomeError, "create session: "+msg
		return rec
	}

	// (2) Seed the fixture.
	fixRoot := filepath.Join(env.Root, sc.Fixture)
	err = filepath.WalkDir(fixRoot, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return werr
		}
		rel, err := filepath.Rel(fixRoot, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p) // #nosec G122 -- harness-owned fixture/hidden-test dirs
		if err != nil {
			return err
		}
		return env.Client.UploadFile(rctx, rec.SessionID, wsDir+"/"+filepath.ToSlash(rel), data)
	})
	if err != nil {
		rec.Outcome, rec.Reason = OutcomeError, fmt.Sprintf("code scenarios need a sandbox-enabled daemon (session file upload failed: %v)", err)
		return rec
	}

	// (3) The task turn.
	msg := sc.Message + "\n\nThe project is in " + wsDir + " (README.md has the full specification). When you are done, say so."
	taskReq := ChatRequest{SessionID: rec.SessionID, Message: msg, Provider: m.Provider, Model: m.Model, AutoApprove: true}
	if env.HintMode {
		taskReq.SystemContext = hintContext(sc)
	}
	res, taskErr := env.Client.Chat(rctx, taskReq, nil)
	// Right after the first turn the session's sandbox may still be starting
	// ("compute lifecycle busy" → "Failed to construct scoped Chat runtime");
	// the turn never reached the model, so wait and resend it.
	for attempt := 0; attempt < 6 && taskErr == nil && isRuntimeBusy(res); attempt++ {
		select {
		case <-rctx.Done():
		case <-time.After(runtimeBusyWait):
		}
		if rctx.Err() != nil {
			break
		}
		res, taskErr = env.Client.Chat(rctx, taskReq, nil)
	}
	end := time.Now()
	var taskOutcome Outcome
	var taskReason string
	if taskErr != nil {
		if o, reason, ok := ctxOutcome(ctx, rctx, sc); ok {
			taskOutcome, taskReason = o, reason
		} else {
			taskOutcome, taskReason = OutcomeError, taskErr.Error()
		}
	} else if res.Err != "" {
		taskOutcome, taskReason = OutcomeError, res.Err
	}
	if taskOutcome == OutcomeError && taskReason == "interrupted" {
		rec.Outcome, rec.Reason = taskOutcome, taskReason
		return rec
	}

	dctx, dcancel := cleanupCtx(ctx)
	detail, _ := env.Client.SessionDetail(dctx, rec.SessionID, appChat)
	dcancel()
	final := detail.FinalText()
	if final == "" {
		final = textFromEvents(res.Events)
	}
	rec.FinalText = final
	rec.Metrics = FromChat(res.Events, detail, rec.StartedAt, end)
	rec.Behavior = collectBehavior(ctx, env, sc, []labeledSession{{"main", rec.SessionID, detail}})
	rec.Behavior.Compactions = map[string]int{"main": rec.Metrics.Compactions}
	defer func() { analyzeInto(ctx, env, sc, m, &rec) }()

	// Grading uses the run ctx, or a fresh bounded ctx after a timeout.
	gctx := rctx
	if taskOutcome == OutcomeTimeout {
		var gcancel context.CancelFunc
		gctx, gcancel = context.WithTimeout(context.WithoutCancel(ctx), gradeTimeout)
		defer gcancel()
	}

	// (4) Download the project and add the hidden tests.
	// The directory is bind-mounted into the grading container, so it must be
	// under $HOME: Docker VMs (colima, Docker Desktop) share $HOME but not the
	// macOS $TMPDIR (/var/folders/...).
	tmpBase := ""
	if cache, cerr := os.UserCacheDir(); cerr == nil {
		tmpBase = filepath.Join(cache, "astonish-modeleval")
		_ = os.MkdirAll(tmpBase, 0o750)
	}
	tmp, err := os.MkdirTemp(tmpBase, "modeleval-code-")
	if err != nil {
		rec.Outcome, rec.Reason = OutcomeError, "temp dir: "+err.Error()
		return rec
	}
	defer os.RemoveAll(tmp)
	list, get := studioTree(env.Client, rec.SessionID)
	rels, err := downloadTree(gctx, list, get, wsDir, tmp)
	if err != nil {
		rec.Outcome, rec.Reason = pick(taskOutcome, OutcomeError), joinReason(taskReason, "download workspace: "+err.Error())
		return rec
	}
	for _, rel := range rels {
		if IsScratchPath(rel) && !scratchCounted(detail, rel) {
			rec.Metrics.ScratchFiles++
		}
	}
	if err := installHiddenTests(filepath.Join(env.Root, sc.HiddenTests), tmp); err != nil {
		rec.Outcome, rec.Reason = OutcomeError, "copy hidden tests: "+err.Error()
		return rec
	}

	// (5) Hidden tests, never on the host.
	execer := env.Exec
	if execer == nil {
		execer = osExec{}
	}
	out, _, err := execer.Run(gctx, tmp, "docker", hiddenTestDockerArgs(tmp)...)
	if err != nil {
		rec.Outcome, rec.Reason = OutcomeError, "docker is required to run hidden tests: "+err.Error()
		return rec
	}
	pass, fail := parseTAP(out)
	rec.HiddenPassed, rec.HiddenTotal = pass, pass+fail

	// (6) Outcome.
	switch {
	case taskOutcome != "":
		rec.Outcome, rec.Reason = taskOutcome, taskReason
	case rec.HiddenTotal == 0:
		rec.Outcome, rec.Reason = OutcomeFail, "hidden tests did not run: "+clip(strings.TrimSpace(out), 500)
	case fail == 0:
		rec.Outcome = OutcomePass
	default:
		rec.Outcome, rec.Reason = OutcomeFail, fmt.Sprintf("hidden tests: %d/%d passed", pass, rec.HiddenTotal)
	}
	if sc.Rubric != "" && env.Judge != nil && taskOutcome == "" {
		tr := transcriptFor(sc, detail, final) + fmt.Sprintf("\n\nHidden test result: %d/%d passed", pass, rec.HiddenTotal)
		judgeInto(gctx, env, sc, tr, &rec, false)
	}
	return rec
}

func pick(o, def Outcome) Outcome {
	if o != "" {
		return o
	}
	return def
}

func joinReason(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// scratchCounted reports whether FromChat already counted rel as a scratch
// write_file.
func scratchCounted(d *Detail, rel string) bool {
	for _, c := range callsFromDetail(d) {
		if n, args := effective(c); n == "write_file" {
			if p, _ := args["path"].(string); p != "" && (p == rel || strings.HasSuffix(p, "/"+rel)) {
				return true
			}
		}
	}
	return false
}

// downloadTree copies a workspace directory into dst (skipping node_modules
// and .git) and returns the downloaded paths relative to dir.
// treeLister lists a workspace directory; treeGetter downloads one file.
type (
	treeLister func(ctx context.Context, dir string) ([]FileEntry, error)
	treeGetter func(ctx context.Context, p string) ([]byte, error)
)

// studioTree returns the Studio session file closures.
func studioTree(c *Client, sessionID string) (treeLister, treeGetter) {
	return func(ctx context.Context, d string) ([]FileEntry, error) { return c.ListFiles(ctx, sessionID, d) },
		func(ctx context.Context, p string) ([]byte, error) { return c.DownloadFile(ctx, sessionID, p) }
}

func downloadTree(ctx context.Context, list treeLister, get treeGetter, dir, dst string) ([]string, error) {
	var rels []string
	seen := map[string]bool{}
	var walk func(d string, depth int) error
	walk = func(d string, depth int) error {
		if depth > 20 {
			return nil
		}
		entries, err := list(ctx, d)
		if err != nil {
			return fmt.Errorf("list %s: %w", d, err)
		}
		for _, e := range entries {
			p := e.Path
			if !strings.HasPrefix(p, "/") {
				// Relative to /workspace when that lands inside d, else to d.
				if ws := path.Clean("/workspace/" + strings.TrimPrefix(p, "workspace/")); strings.HasPrefix(ws, d+"/") {
					p = ws
				} else {
					p = path.Join(d, p)
				}
			} else if !strings.HasPrefix(p, "/workspace") {
				p = "/workspace" + p
			}
			p = path.Clean(p)
			if p == d || !strings.HasPrefix(p, dir+"/") || seen[p] {
				continue
			}
			seen[p] = true
			base := path.Base(p)
			if base == "node_modules" || base == ".git" {
				continue
			}
			if e.IsDir {
				if err := walk(p, depth+1); err != nil {
					return err
				}
				continue
			}
			data, err := get(ctx, p)
			if err != nil {
				return fmt.Errorf("download %s: %w", p, err)
			}
			rel := strings.TrimPrefix(p, dir+"/")
			target := filepath.Join(dst, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(target, data, 0o644); err != nil {
				return err
			}
			rels = append(rels, rel)
		}
		return nil
	}
	if err := walk(dir, 0); err != nil {
		return rels, err
	}
	return rels, nil
}

// copyDir copies the regular files of src into dst recursively.
// hiddenTestImage is the grading image, pinned by digest so a moving tag
// cannot change results between runs (node:24-alpine, multi-arch index).
const hiddenTestImage = "node:24-alpine@sha256:deb5d6677935319519001805859a80efb24b45a7e9e291f574809f3b938eba6f"

// hiddenTestDockerArgs runs the hidden tests on model-written code: no
// network, no capabilities, bounded pids and memory, and the host user so
// files written into the bind mount stay removable.
func hiddenTestDockerArgs(dir string) []string {
	args := []string{"run", "--rm", "--network", "none", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--pids-limit", "256", "--memory", "1g"}
	if uid, gid := os.Getuid(), os.Getgid(); uid >= 0 && gid >= 0 {
		args = append(args, "--user", fmt.Sprintf("%d:%d", uid, gid), "-e", "HOME=/tmp")
	}
	return append(args, "-v", dir+":/w", "-w", "/w", hiddenTestImage,
		"node", "--test", "--test-reporter=tap", "hidden/**/*.test.mjs")
}

// installHiddenTests replaces <workspace>/hidden with the harness's hidden
// tests. The directory is cleared first: a model-written hidden/*.test.mjs
// must not be graded as one of ours. (The tests import ../src/..., so they
// have to sit inside the workspace.)
func installHiddenTests(src, workspace string) error {
	dst := filepath.Join(workspace, "hidden")
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return copyDir(src, dst)
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p) // #nosec G122 -- harness-owned fixture/hidden-test dirs
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}
