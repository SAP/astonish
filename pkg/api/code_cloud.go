package api

import (
	"fmt"
	"strings"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/sandbox"
)

// Code Cloud: browser-driven astonish code sessions that execute inside an
// isolated sandbox container. A cloud session is an ordinary chat session
// (app CodeCloudAppName) bound to the sandbox session with the same ID.
// See docs/architecture/code-cloud.md.

// CodeCloudAppName is the session app namespace for Code Cloud sessions. It
// is distinct from Studio chat ("astonish") and local code mode
// ("astonish_code") so the three never share session state.
const CodeCloudAppName = "astonish_cloud"

// codeBootstrapScriptPath is the run contract: the start script in the
// session's recipe dir, outside the repository checkout. The agent writes
// idempotent start commands there; resume replays it; environment layers
// carry it.
func codeBootstrapScriptPath(workspace string) string {
	return envbuilder.RecipeDirFor(workspace) + "/" + envbuilder.StartScriptName
}

// IsCodeCloudApp reports whether app is the Code Cloud namespace.
func IsCodeCloudApp(app string) bool { return app == CodeCloudAppName }

// CodeCloudWorkspaceFor returns the project workspace inside the container.
func CodeCloudWorkspaceFor(kind sandbox.BackendKind) string {
	if kind == sandbox.BackendKindOpenShell {
		return "/sandbox/workspace"
	}
	return "/root/workspace"
}

// CodeSessionStatus is the user-facing lifecycle state of a cloud session.
type CodeSessionStatus string

const (
	CodeSessionStarting CodeSessionStatus = "starting"
	CodeSessionRunning  CodeSessionStatus = "running"
	CodeSessionPaused   CodeSessionStatus = "paused"
	CodeSessionError    CodeSessionStatus = "error"
	CodeSessionGone     CodeSessionStatus = "gone"
)

// codeStatusFromSandbox maps the backend-observed container state.
func codeStatusFromSandbox(state sandbox.SessionState) CodeSessionStatus {
	switch state {
	case sandbox.SessionStateRunning:
		return CodeSessionRunning
	case sandbox.SessionStateCreating, sandbox.SessionStateResuming:
		return CodeSessionStarting
	case sandbox.SessionStateStopped, sandbox.SessionStateEvicting:
		return CodeSessionPaused
	default:
		return CodeSessionGone
	}
}

// codeCloudSandboxRequiredMessage is the SSE error for a Code Cloud turn on a
// daemon without a sandbox pool / scoped runtime factory.
const codeCloudSandboxRequiredMessage = "Code Cloud requires the sandbox to be enabled"

// validateGraphPlanChatRequest enforces the per-turn mode contract:
// graphPlanMode is a Code Cloud capability, is mutually exclusive with
// planMode, and (like planMode) cannot carry plan decisions.
func validateGraphPlanChatRequest(req StudioChatRequest, effectiveApp string) error {
	if !req.GraphPlanMode {
		return nil
	}
	if req.PlanMode {
		return fmt.Errorf("planMode and graphPlanMode are mutually exclusive")
	}
	if !IsCodeCloudApp(effectiveApp) {
		return fmt.Errorf("graphPlanMode requires the Code Cloud app")
	}
	if req.PlanRevisionDecision != nil || req.ApprovedPlanExecution {
		return fmt.Errorf("plan decisions require an existing session and Normal mode")
	}
	return nil
}

// CodeCloudSystemContext is the server-owned per-turn context appended for
// every Code Cloud turn. It tells the code agent where it runs and the run
// contract that lets Astonish preview and resume the app it builds.
func CodeCloudSystemContext(workspace string) string {
	if workspace == "" {
		workspace = CodeCloudWorkspaceFor("")
	}
	return strings.Join([]string{
		"ASTONISH CODE CLOUD — you are running inside an isolated Linux container (Ubuntu) dedicated to this session; it is not the user's machine.",
		"- The project workspace is " + workspace + ". Create and edit all project files there; it starts empty for new standalone sessions and holds the repository checkout for project sessions.",
		"- Preinstalled: node 22 (npm/npx), python3, git, ripgrep. You may freely install anything else with apt-get, npm, or pip — the container is disposable and isolated.",
		"- Dev servers must bind 0.0.0.0 (not 127.0.0.1) on a fixed port and keep running in the background via the process tool (shell_command with background=true); never block the turn on a foreground server.",
		"- Astonish automatically detects listening ports and shows them to the user in the Preview tab — you do not need to expose or forward ports.",
		"- Before ending a turn that leaves an app running, write idempotent start command(s) that launch the background servers to " + codeBootstrapScriptPath(workspace) + " (create the directory if needed; e.g. `cd " + workspace + " && nohup npm run dev -- --host 0.0.0.0 --port 5173 >/tmp/dev.log 2>&1 &`). Astonish replays it when the paused session resumes.",
		"- Keep " + envbuilder.RecipeDirFor(workspace) + "/env.yaml in sync whenever you add dependencies or change how the app runs. Schema (version 1, no secrets): `version: 1`, `packages: [apt packages]`, `install: [commands]`, `build: [commands]`, `ready: [{port: 5173, path: /}]`, optional `env: {NON_SECRET: value}`. Astonish stores it (with start-services.sh next to it) as the project's environment recipe and rebuilds the environment from it in a clean container. These files live outside the repository: never copy them into " + workspace + " and never commit a .astonish/ folder.",
		"- Git: the workspace checkout is shared with the user's terminal and the session UI. When the session is published, `origin` is its GitHub repository, but the container has no GitHub credentials: never run `git push`, `git pull` or `git fetch origin` in the shell. Commit with normal git commands, then use the git_push tool (it commits pending changes when given a message) and git_pull to sync. If git_push reports the session is not published, tell the user to click Publish to GitHub (standalone sessions) — project sessions are already linked to their repository; do not ask for a repository name.",
		"- Verify a server really works with a readiness check (curl http://localhost:<port>) or browser_navigate http://localhost:<port> before telling the user it is ready.",
	}, "\n")
}
