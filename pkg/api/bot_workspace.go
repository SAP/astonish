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

func (w *botContainerWorkspace) ReadFile(ctx context.Context, rel string, max int) (string, bool, error) {
	f, err := w.abs(rel)
	if err != nil {
		return "", false, err
	}
	// Refuse symlinks so a skill file cannot point outside the workspace.
	out, code, err := codeExecScript(ctx, w.backend, w.sessionID, fmt.Sprintf(`f=%s; [ -L "$f" ] && exit 4; [ -f "$f" ] || exit 3; head -c %d "$f"`, shellQuote(f), max))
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
	tmp := f + ".astonish-tmp"
	out, code, err := codeExecScript(ctx, w.backend, w.sessionID, "mkdir -p "+shellQuote(dir)+" && printf '%s' "+shellQuote(content)+" > "+shellQuote(tmp)+" && mv -f "+shellQuote(tmp)+" "+shellQuote(f))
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
	out, code, err := codeExecScript(ctx, w.backend, w.sessionID, fmt.Sprintf(`d=%s; [ -d "$d" ] || exit 0; cd "$d" && find . -type f -not -path '*/.*' 2>/dev/null | head -n %d`, shellQuote(d), max))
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
