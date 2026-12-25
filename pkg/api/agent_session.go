package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Shared agent-session helpers.
//
// Code Cloud sessions and Bot sessions are both chat sessions bound to a
// retained sandbox container whose workspace the agent team works in. These
// helpers are the parts both adapters use unchanged; Code-only behavior
// (git, pull requests, project secrets) stays in the code_* files.

// agentWorkspaceIO wires read/write/appendLine on env to the workspace ws of
// the session container.
func agentWorkspaceIO(env *codeProcessEnv, backend sandbox.Backend, ws, sessionID string) {
	abs := func(rel string) string { return strings.TrimRight(ws, "/") + "/" + strings.TrimLeft(rel, "/") }
	env.read = func(ctx context.Context, rel string) (string, bool) {
		out, code, err := codeExecScript(ctx, backend, sessionID, "f="+shellQuote(abs(rel))+`; [ -f "$f" ] || exit 3; head -c 65536 "$f"`)
		if err != nil || code != 0 {
			return "", false
		}
		return out, true
	}
	env.write = func(ctx context.Context, rel, content string) error {
		f := abs(rel)
		dir := f[:strings.LastIndex(f, "/")]
		out, code, err := codeExecScript(ctx, backend, sessionID, "mkdir -p "+shellQuote(dir)+" && printf '%s' "+shellQuote(content)+" > "+shellQuote(f))
		if err == nil && code != 0 {
			err = fmt.Errorf("write %s: %s", rel, strings.TrimSpace(out))
		}
		return err
	}
	env.appendLine = func(ctx context.Context, rel, line string) error {
		out, code, err := codeExecScript(ctx, backend, sessionID, "printf '%s\\n' "+shellQuote(line)+" >> "+shellQuote(abs(rel)))
		if err == nil && code != 0 {
			err = fmt.Errorf("append %s: %s", rel, strings.TrimSpace(out))
		}
		return err
	}
}
