package launcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/SAP/astonish/pkg/sandbox"
)

// codegraphInitFailedNotice is emitted when the .codegraph/ index cannot be
// created. It instructs the model to call gplan_gaps to skip the graph phase
// rather than failing or downgrading the mode.
const codegraphInitFailedNotice = "codegraph index is not available for this project " +
	"(npx @colbymchenry/codegraph init failed). " +
	"codegraph_explore will not be usable — call `gplan_gaps` immediately to skip to the GAP phase."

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
type sandboxCodegraphExecutor struct {
	backend   sandbox.Backend
	sessionID string
}

func (s sandboxCodegraphExecutor) IndexExists(ctx context.Context, dir string) bool {
	res, err := s.backend.Exec(ctx, s.sessionID, sandbox.ExecSpec{
		Command: []string{"test", "-d", filepath.ToSlash(filepath.Join(dir, ".codegraph"))},
	})
	return err == nil && res != nil && res.ExitCode == 0
}

func (s sandboxCodegraphExecutor) Init(ctx context.Context, dir string) (string, error) {
	q := shellQuote(dir)
	res, err := s.backend.Exec(ctx, s.sessionID, sandbox.ExecSpec{
		Command: []string{"sh", "-lc", "mkdir -p " + q + " && cd " + q + " && npx --yes @colbymchenry/codegraph init"},
	})
	if err != nil {
		return "", err
	}
	out := string(res.Stdout) + string(res.Stderr)
	if res.ExitCode != 0 {
		return out, &codegraphExitError{code: res.ExitCode}
	}
	return out, nil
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
		detail := strings.TrimSpace(out)
		if detail != "" {
			return codegraphInitFailedNotice + " (detail: " + detail + ")"
		}
		return codegraphInitFailedNotice
	}

	if onProgress != nil {
		onProgress("Code intelligence index ready.")
	}
	return ""
}
