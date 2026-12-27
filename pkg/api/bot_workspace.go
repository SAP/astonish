package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/tools"
)

// botContainerWorkspace is tools.BotWorkspace over the Bot's container: the
// files live in the workspace of the Bot's main session. Paths are relative
// and must not escape the workspace.
type botContainerWorkspace struct {
	backend   sandbox.Backend
	sessionID string // the Bot's main session (the container owner)
	root      string // absolute workspace path inside the container
}

func newBotContainerWorkspace(pool sandbox.ToolNodePool, mainSessionID string) tools.BotWorkspace {
	if pool == nil || pool.GetBackend() == nil || mainSessionID == "" {
		return nil
	}
	return &botContainerWorkspace{backend: pool.GetBackend(), sessionID: mainSessionID, root: strings.TrimRight(codeWorkspace(pool), "/")}
}

// WorkspaceKey identifies the Bot computer (its main session): every
// workspace value of one Bot shares the MEMORY.md write lock.
func (w *botContainerWorkspace) WorkspaceKey() string { return w.sessionID }

// abs maps a workspace-relative path to its absolute path; it refuses
// absolute paths and any ".." segment.
func (w *botContainerWorkspace) abs(rel string) (string, error) {
	rel = strings.Trim(strings.TrimSpace(rel), "/")
	if rel == "" || strings.HasPrefix(rel, "~") {
		return "", fmt.Errorf("invalid workspace path %q", rel)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid workspace path %q", rel)
		}
	}
	return w.root + "/" + rel, nil
}

// confined runs body with $P set to target resolved (symlinks included)
// only when it stays inside the workspace; otherwise it exits 3.
func (w *botContainerWorkspace) confined(target, body string) string {
	return codeConfinedPathScript(w.root, target, body)
}

func (w *botContainerWorkspace) ReadFile(ctx context.Context, rel string, max int) (string, bool, error) {
	f, err := w.abs(rel)
	if err != nil {
		return "", false, err
	}
	// Refuse symlinks, and resolve every component: a file (or a folder on
	// its path) that points outside the workspace is not read.
	out, code, err := codeExecScript(ctx, w.backend, w.sessionID, fmt.Sprintf(`f=%s; [ -e "$f" ] || [ -L "$f" ] || exit 3; [ -L "$f" ] && exit 4; %s`,
		shellQuote(f), w.confined(f, fmt.Sprintf(`[ -f "$P" ] || exit 3; head -c %d -- "$P"`, max))))
	switch {
	case err != nil:
		return "", false, err
	case code == 3:
		return "", false, nil
	case code == 4:
		return "", false, fmt.Errorf("%s is a symbolic link", rel)
	case code != 0:
		return "", false, fmt.Errorf("read %s: exit %d", rel, code)
	}
	return out, true, nil
}

func (w *botContainerWorkspace) WriteFile(ctx context.Context, rel, content string) error {
	f, err := w.abs(rel)
	if err != nil {
		return err
	}
	dir := f[:strings.LastIndex(f, "/")]
	// The folder must resolve inside the workspace; the target must not be
	// a symlink; the content goes to an exclusively created temp file in
	// that folder and replaces the target in one rename.
	body := fmt.Sprintf(`[ -L %[1]s ] && exit 4; T=$(mktemp "$P/.astonish-XXXXXX") || exit 5; printf '%%s' %[2]s > "$T" && mv -f -- "$T" %[1]s || { rm -f -- "$T"; exit 5; }`,
		shellQuote(f), shellQuote(content))
	out, code, err := codeExecScript(ctx, w.backend, w.sessionID, "mkdir -p -- "+shellQuote(dir)+" && "+w.confined(dir, body))
	if err == nil && code != 0 {
		err = fmt.Errorf("write %s: %s", rel, strings.TrimSpace(out))
	}
	return err
}

func (w *botContainerWorkspace) ListFiles(ctx context.Context, dir string, max int) ([]string, error) {
	d, err := w.abs(dir)
	if err != nil {
		return nil, err
	}
	out, code, err := codeExecScript(ctx, w.backend, w.sessionID, fmt.Sprintf(`d=%s; [ -d "$d" ] || exit 0; %s`,
		shellQuote(d), w.confined(d, fmt.Sprintf(`cd "$P" && find . -type f -not -path '*/.*' 2>/dev/null | head -n %d`, max))))
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("list %s: exit %d", dir, code)
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimPrefix(strings.TrimSpace(line), "./"); line != "" {
			files = append(files, line)
		}
	}
	return files, nil
}
