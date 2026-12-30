package launcher

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
)

// codegraphInitFailedNotice is emitted when the .codegraph/ index cannot be
// created. It instructs the model to call gplan_gaps to skip the graph phase
// rather than failing or downgrading the mode.
// codegraphStillIndexingNotice is emitted when the in-container index build
// is still running when the turn stops waiting for it. It is not an error:
// the build continues and later turns use the finished index.
const codegraphStillIndexingNotice = "The code index for this project is still being built in the background (large repository). " +
	"Until it finishes, codegraph_explore may return little or nothing: use grep_search, find_files and read_file instead " +
	"(in Graph-Optimized Plan mode, call `gplan_gaps` to unlock them)."

const codegraphInitFailedNotice = "codegraph index is not available for this project " +
	"(npx @colbymchenry/codegraph init failed). " +
	"codegraph_explore will not be usable — call `gplan_gaps` immediately to skip to the GAP phase."

// codegraphUnreachableNotice is emitted when `codegraph init` could not be
// run at all (for example the session container refused the command), as
// opposed to running and failing.
const codegraphUnreachableNotice = "codegraph index could not be checked or built (the indexing command could not run). " +
	"codegraph_explore may not be usable — call `gplan_gaps` immediately to skip to the GAP phase."

// codegraphExecutor abstracts where the codegraph index lives and how it is
// built: on the host filesystem (local code mode) or inside a sandbox
// session container (Code Cloud).
type codegraphExecutor interface {
	// IndexExists reports whether <dir>/.codegraph exists as a directory.
	IndexExists(ctx context.Context, dir string) bool
	// Init runs `npx --yes @colbymchenry/codegraph init` in dir and returns
	// its combined output.
	Init(ctx context.Context, dir string) (string, error)
}

// hostCodegraphExecutor indexes on the host filesystem.
type hostCodegraphExecutor struct{}

func (hostCodegraphExecutor) IndexExists(_ context.Context, dir string) bool {
	info, err := os.Stat(filepath.Join(dir, ".codegraph"))
	return err == nil && info.IsDir()
}

func (hostCodegraphExecutor) Init(ctx context.Context, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "npx", "--yes", "@colbymchenry/codegraph", "init")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// sandboxCodegraphExecutor indexes inside a sandbox session container via
// Backend.Exec. It never sets ExecSpec.WorkDir (docker exec -w fails when the
// directory does not exist yet); it cds inside the shell instead.
//
// Large repositories take minutes to index, longer than one turn should
// block on a single exec. Init therefore starts `codegraph init` detached
// (setsid, state under codegraphRunDir) so a deadline on the waiting side
// never kills a half-built index, and then polls for its exit status. A
// later turn finds the running build and waits for it instead of starting
// another one.
type sandboxCodegraphExecutor struct {
	backend   sandbox.Backend
	sessionID string
	// poll is the interval between status checks (tests shorten it).
	poll time.Duration
}

// codegraphRunDir holds the detached build's pid, exit status and log inside
// the container. /tmp/astonish-* is scrubbed from environment layers.
const codegraphRunDir = "/tmp/astonish-codegraph"

// errCodegraphStillIndexing means the detached build was still running when
// the caller stopped waiting. It is not a failure.
var errCodegraphStillIndexing = errors.New("codegraph index is still being built")

// codegraphRunningShell is a shell condition: the detached build is running.
const codegraphRunningShell = `[ -f ` + codegraphRunDir + `/pid ] && [ ! -f ` + codegraphRunDir + `/exit ] && kill -0 "$(cat ` + codegraphRunDir + `/pid)" 2>/dev/null`

func (s sandboxCodegraphExecutor) exec(ctx context.Context, script string) (*sandbox.ExecResult, error) {
	return s.backend.Exec(ctx, s.sessionID, sandbox.ExecSpec{Command: []string{"sh", "-c", script}})
}

// IndexExists reports a finished index: the database exists and no build is
// running (a running build's database is incomplete).
func (s sandboxCodegraphExecutor) IndexExists(ctx context.Context, dir string) bool {
	db := shellQuote(filepath.ToSlash(filepath.Join(dir, ".codegraph", "codegraph.db")))
	res, err := s.exec(ctx, "test -f "+db+" && ! { "+codegraphRunningShell+"; }")
	return err == nil && res != nil && res.ExitCode == 0
}

func (s sandboxCodegraphExecutor) Init(ctx context.Context, dir string) (string, error) {
	q := shellQuote(dir)
	r := codegraphRunDir
	start := "set -e; mkdir -p " + q + " " + r + "\n" +
		"if " + codegraphRunningShell + "; then echo running; exit 0; fi\n" +
		"rm -f " + r + "/exit " + r + "/pid " + r + "/log\n" +
		"cd " + q + "\n" +
		"setsid sh -lc 'npx --yes @colbymchenry/codegraph init >" + r + "/log 2>&1; echo $? >" + r + "/exit.tmp; mv " + r + "/exit.tmp " + r + "/exit' </dev/null >/dev/null 2>&1 &\n" +
		"echo $! >" + r + "/pid\necho started\n"
	res, err := s.exec(ctx, start)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return string(res.Stdout) + string(res.Stderr), &codegraphExitError{code: res.ExitCode}
	}
	poll := s.poll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	status := "if [ -f " + r + "/exit ]; then echo \"exit $(cat " + r + "/exit)\"; tail -c 2000 " + r + "/log; " +
		"elif " + codegraphRunningShell + "; then echo running; else echo lost; tail -c 2000 " + r + "/log 2>/dev/null; fi"
	for {
		select {
		case <-ctx.Done():
			return "", errCodegraphStillIndexing
		case <-time.After(poll):
		}
		// Each check gets its own short deadline so a stalled exec cannot
		// outlive the caller's wait.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		res, err := s.exec(cctx, status)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return "", errCodegraphStillIndexing
			}
			continue
		}
		out := string(res.Stdout)
		first, rest, _ := strings.Cut(out, "\n")
		switch {
		case first == "running":
			continue
		case first == "exit 0":
			return rest, nil
		case strings.HasPrefix(first, "exit "):
			return rest, &codegraphExitError{code: 1}
		default: // build vanished (container restarted): report its log
			return rest, &codegraphExitError{code: -1}
		}
	}
}

type codegraphExitError struct{ code int }

func (e *codegraphExitError) Error() string {
	return "codegraph init exited with non-zero status"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// EnsureCodegraph ensures the .codegraph/ index exists in workingDir so the
// codegraph MCP server can answer codegraph_explore queries. If the index
// already exists it returns "" immediately. If not, it attempts to create it
// via `npx --yes @colbymchenry/codegraph init`. On failure it returns a notice
// telling the model to call gplan_gaps to skip straight to the GAP phase.
//
// The optional onProgress callback (may be nil) is invoked with user-facing
// status messages before and after the indexing operation. It is never called
// when the index already exists (fast path) or on failure (the returned notice
// string covers that case).
//
// The function never forces a mode change — callers remain in Graph-Optimized
// Plan mode regardless of the return value.
func EnsureCodegraph(ctx context.Context, workingDir string, onProgress func(string)) (notice string) {
	if workingDir == "" {
		workingDir = "."
	}
	return ensureCodegraphWith(ctx, hostCodegraphExecutor{}, workingDir, onProgress)
}

// EnsureCodegraphInSandbox is EnsureCodegraph for a workspace inside a
// sandbox session container: the index check and `codegraph init` run in the
// container via b.Exec. It returns the same notice on failure.
func EnsureCodegraphInSandbox(ctx context.Context, b sandbox.Backend, sessionID, dir string, onProgress func(string)) string {
	if b == nil {
		return codegraphInitFailedNotice
	}
	if dir == "" {
		dir = "."
	}
	return ensureCodegraphWith(ctx, sandboxCodegraphExecutor{backend: b, sessionID: sessionID}, dir, onProgress)
}

func ensureCodegraphWith(ctx context.Context, ex codegraphExecutor, dir string, onProgress func(string)) string {
	if ex.IndexExists(ctx, dir) {
		return "" // index already exists
	}

	if onProgress != nil {
		onProgress("Indexing project for code intelligence (one-time)…")
	}

	if out, err := ex.Init(ctx, dir); err != nil {
		if errors.Is(err, errCodegraphStillIndexing) {
			return codegraphStillIndexingNotice
		}
		detail := strings.TrimSpace(out)
		if detail != "" {
			return codegraphInitFailedNotice + " (detail: " + detail + ")"
		}
		var exitErr *codegraphExitError
		var procErr *exec.ExitError
		if !errors.As(err, &exitErr) && !errors.As(err, &procErr) {
			// init never ran (e.g. the container refused the command): say
			// so instead of reporting an init failure.
			// The model only gets the notice; the error stays in the log.
			slog.Warn("codegraph index check could not run", "dir", dir, "error", err)
			return codegraphUnreachableNotice
		}
		return codegraphInitFailedNotice
	}

	if onProgress != nil {
		onProgress("Code intelligence index ready.")
	}
	return ""
}

// BuildCodegraphIndex runs `npx --yes @colbymchenry/codegraph init` in dir on
// the host with env (nil inherits the process environment) and returns its
// combined output. Desktop Settings uses it for "Build index".
func BuildCodegraphIndex(ctx context.Context, dir string, env []string) (string, error) {
	cmd := exec.CommandContext(ctx, "npx", "--yes", "@colbymchenry/codegraph", "init") // #nosec G204 -- fixed program and arguments
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}
