package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Services are named long-running processes (servers, web UIs, watchers) in
// a Code Cloud session. A small POSIX helper pushed into the session owns
// them: each runs in its own session (setsid) with state under
// /tmp/astonish-proc/services/<name>/, so it outlives the one-shot node calls
// and the daemon can list, stop, start and restart it. The builder's
// `rm -rf /tmp/astonish-*` cleanup keeps service state out of environments.

const (
	codeServiceHelperPath = "/usr/local/bin/astonish-service"
	codeServiceExecTimout = 60 * time.Second
	codeServiceLogMax     = 2000
)

// CodeServiceStatus is the state of a session service.
type CodeServiceStatus string

const (
	CodeServiceRunning CodeServiceStatus = "running"
	CodeServiceExited  CodeServiceStatus = "exited"
	CodeServiceStopped CodeServiceStatus = "stopped"
)

// CodeService is one service as reported by the helper.
type CodeService struct {
	Name      string            `json:"name"`
	Status    CodeServiceStatus `json:"status"`
	Command   string            `json:"command"`
	PID       int               `json:"pid,omitempty"`
	Port      int               `json:"port,omitempty"`
	StartedAt string            `json:"startedAt,omitempty"`
	ExitCode  *int              `json:"exitCode,omitempty"`
	// FinishedAt is when an exited service ended (unix seconds).
	FinishedAt string `json:"finishedAt,omitempty"`
	// Target is the Makefile target a "make" service runs.
	Target string `json:"target,omitempty"`
	Kind   string `json:"kind,omitempty"`
}

var codeServiceNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// codeServiceScript is the astonish-service helper. ASTONISH_SERVICE_ROOT
// overrides the state root (tests).
func codeServiceScript() string {
	return `#!/bin/sh
# astonish-service: manage named long-running processes in this session.
#   start <name> [--port N] [--cwd DIR] [--target T] -- CMD...
#   stop <name> | restart <name> | list --json | logs <name> [--tail N]
#   mark-resume (remember running Makefile targets) | resume (restart them)
ROOT="${ASTONISH_SERVICE_ROOT:-/tmp/astonish-proc/services}"
die() { echo "astonish-service: $*" >&2; exit 2; }
valid() { printf '%s' "$1" | grep -Eq '^[a-z0-9][a-z0-9-]{0,31}$' || die "invalid service name: $1"; }
alive() { [ -n "$1" ] && kill -0 "$1" 2>/dev/null && ! grep -qs '^State:.Z' "/proc/$1/status"; }
# pstart prints a process's start time (clock ticks since boot): a pid file
# from before a container restart can name an unrelated process.
pstart() { sed 's/^.*) //' "/proc/$1/stat" 2>/dev/null | cut -d' ' -f20; }
svc_alive() { p=$(cat "$1/pid" 2>/dev/null); alive "$p" || return 1; [ ! -s "$1/pidstart" ] || [ "$(pstart "$p")" = "$(cat "$1/pidstart")" ]; }
jstr() { printf '"%s"' "$(printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' | tr -d '\n\r\t')"; }
quote() { printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"; }

launch() {
  dir="$ROOT/$1"
  rm -f "$dir/stopped" "$dir/exit"
  if [ -f "$dir/out.log" ] && [ "$(wc -c < "$dir/out.log")" -gt 5242880 ]; then : > "$dir/out.log"; fi
  date +%s > "$dir/started"
  D="$dir" setsid sh -c '[ -r /run/astonish/secrets.env ] && . /run/astonish/secrets.env; cd "$(cat "$D/cwd")" 2>/dev/null; sh -c "$(cat "$D/cmd")"; echo $? > "$D/exit"' </dev/null >>"$dir/out.log" 2>&1 &
  echo $! > "$dir/pid"
  pstart $! > "$dir/pidstart"
}

stop_svc() {
  dir="$ROOT/$1"
  pid=$(cat "$dir/pid" 2>/dev/null)
  if svc_alive "$dir"; then
    kill -TERM -"$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null
    i=0
    while [ $i -lt 80 ] && alive "$pid"; do i=$((i+1)); sleep 0.1; done
    kill -KILL -"$pid" 2>/dev/null
  fi
  touch "$dir/stopped"
}

cmd_start() {
  name="$1"; shift; valid "$name"
  port=""; cwd="$PWD"; target=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --port) port="$2"; shift 2 ;;
      --cwd) cwd="$2"; shift 2 ;;
      --target) target="$2"; shift 2 ;;
      --) shift; break ;;
      *) break ;;
    esac
  done
  dir="$ROOT/$name"
  mkdir -p "$dir"
  if svc_alive "$dir"; then echo "already running"; exit 0; fi
  if [ $# -gt 0 ]; then
    c=""
    if [ $# -eq 1 ]; then c="$1"; else for a in "$@"; do c="$c $(quote "$a")"; done; fi
    printf '%s' "$c" > "$dir/cmd"
    printf '%s' "$cwd" > "$dir/cwd"
    printf '%s' "$port" > "$dir/port"
    if [ -n "$target" ]; then printf '%s' "$target" > "$dir/target"; else rm -f "$dir/target"; fi
  fi
  [ -s "$dir/cmd" ] || die "no command for $name"
  launch "$name"
  echo "started $name"
}

cmd_list() {
  printf '['
  first=1
  for dir in "$ROOT"/*/; do
    [ -f "$dir/cmd" ] || continue
    name=$(basename "$dir")
    pid=$(cat "$dir/pid" 2>/dev/null)
    if svc_alive "$dir"; then st=running; elif [ -f "$dir/stopped" ]; then st=stopped; else st=exited; fi
    [ $first -eq 1 ] || printf ','
    first=0
    printf '{"name":%s,"status":"%s","command":%s' "$(jstr "$name")" "$st" "$(jstr "$(cat "$dir/cmd")")"
    [ -n "$pid" ] && printf ',"pid":%s' "$pid"
    p=$(cat "$dir/port" 2>/dev/null); [ -n "$p" ] && printf ',"port":%s' "$p"
    s=$(cat "$dir/started" 2>/dev/null); [ -n "$s" ] && printf ',"startedAt":%s' "$(jstr "$s")"
    if [ "$st" = exited ] && [ -f "$dir/exit" ]; then
      printf ',"exitCode":%s' "$(cat "$dir/exit")"
      f=$(date -r "$dir/exit" +%s 2>/dev/null || stat -c %Y "$dir/exit" 2>/dev/null); [ -n "$f" ] && printf ',"finishedAt":%s' "$(jstr "$f")"
    fi
    if [ -f "$dir/target" ]; then printf ',"target":%s,"kind":"make"' "$(jstr "$(cat "$dir/target")")"; fi
    printf '}'
  done
  printf ']\n'
}

cmd_mark_resume() {
  : > "$ROOT/.resume.tmp"
  for dir in "$ROOT"/*/; do
    [ -f "$dir/target" ] || continue
    svc_alive "$dir" && basename "$dir" >> "$ROOT/.resume.tmp"
  done
  mv "$ROOT/.resume.tmp" "$ROOT/.resume"
  echo "marked $(wc -l < "$ROOT/.resume" | tr -d ' ')"
}

cmd_resume() {
  [ -f "$ROOT/.resume" ] || { echo "nothing to resume"; exit 0; }
  while read -r name; do
    [ -n "$name" ] && [ -f "$ROOT/$name/cmd" ] || continue
    svc_alive "$ROOT/$name" && continue
    launch "$name"
    echo "resumed $name"
  done < "$ROOT/.resume"
  rm -f "$ROOT/.resume"
}

sub="$1"; [ $# -gt 0 ] && shift
mkdir -p "$ROOT"
case "$sub" in
  start) [ $# -ge 1 ] || die "usage: start <name> [--port N] [--cwd DIR] -- CMD"; cmd_start "$@" ;;
  stop) valid "$1"; [ -f "$ROOT/$1/cmd" ] || die "unknown service: $1"; stop_svc "$1"; echo "stopped $1" ;;
  restart) valid "$1"; [ -f "$ROOT/$1/cmd" ] || die "unknown service: $1"; stop_svc "$1"; launch "$1"; echo "restarted $1" ;;
  list) cmd_list ;;
  mark-resume) cmd_mark_resume ;;
  resume) cmd_resume ;;
  logs) valid "$1"; [ -f "$ROOT/$1/cmd" ] || die "unknown service: $1"; n=200; [ "$2" = "--tail" ] && n="$3"; tail -n "$n" "$ROOT/$1/out.log" 2>/dev/null ;;
  *) die "usage: start|stop|restart|list|logs" ;;
esac
`
}

// codeEnsureServiceHelper pushes the helper into the session (idempotent).
func codeEnsureServiceHelper(ctx context.Context, backend sandbox.Backend, id string) error {
	if backend == nil {
		return fmt.Errorf("no sandbox backend")
	}
	return backend.PushFile(ctx, id, codeServiceHelperPath, strings.NewReader(codeServiceScript()), 0o755)
}

// codeServiceExec runs the helper with shell-quoted args.
func codeServiceExec(ctx context.Context, backend sandbox.Backend, id, token string, args ...string) (string, int, error) {
	q := make([]string, 0, len(args)+1)
	q = append(q, codeServiceHelperPath)
	for _, a := range args {
		q = append(q, shellQuote(a))
	}
	cctx, cancel := context.WithTimeout(ctx, codeServiceExecTimout)
	defer cancel()
	res, err := backend.Exec(cctx, id, sandbox.ExecSpec{Command: []string{"sh", "-c", strings.Join(q, " ")}})
	if err != nil {
		return "", -1, fmt.Errorf("%s", codeScrub(err.Error(), token))
	}
	out := codeScrub(strings.TrimSpace(string(res.Stdout)+"\n"+string(res.Stderr)), token)
	if res.ExitCode == 0 {
		out = codeScrub(string(res.Stdout), token)
	}
	return out, res.ExitCode, nil
}

// codeListServices returns the session's services (empty when the helper is
// missing or nothing was started).
func codeListServices(ctx context.Context, backend sandbox.Backend, id, token string) ([]CodeService, error) {
	out, code, err := codeServiceExec(ctx, backend, id, token, "list", "--json")
	if err != nil {
		return nil, err
	}
	if code == 127 || strings.Contains(out, "not found") {
		return []CodeService{}, nil
	}
	if code != 0 {
		return nil, fmt.Errorf("list services: %s", strings.TrimSpace(out))
	}
	services := []CodeService{}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &services); err != nil {
		return nil, fmt.Errorf("list services: bad output %q", codeServiceTrunc(out))
	}
	return services, nil
}

func codeServiceTrunc(s string) string {
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}

func codeFindService(services []CodeService, name string) *CodeService {
	for i := range services {
		if services[i].Name == name {
			return &services[i]
		}
	}
	return nil
}

// codeServiceStartArgs builds helper args for start.
func codeServiceStartArgs(name, command, cwd string, port int, target ...string) []string {
	args := []string{"start", name}
	if len(target) > 0 && target[0] != "" {
		args = append(args, "--target", target[0])
	}
	if port > 0 {
		args = append(args, "--port", strconv.Itoa(port))
	}
	if cwd != "" {
		args = append(args, "--cwd", cwd)
	}
	return append(args, "--", command)
}

// codeStartService registers (or restarts with a new command) and starts a service.
func codeStartService(ctx context.Context, backend sandbox.Backend, id, token, name, command, cwd string, port int, target ...string) (*CodeService, error) {
	if !codeServiceNameRE.MatchString(name) {
		return nil, fmt.Errorf("invalid service name %q (lowercase letters, digits and -, up to 32)", name)
	}
	if strings.TrimSpace(command) == "" {
		return nil, fmt.Errorf("command is required")
	}
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("port %d out of range", port)
	}
	if err := codeEnsureServiceHelper(ctx, backend, id); err != nil {
		return nil, err
	}
	services, err := codeListServices(ctx, backend, id, token)
	if err != nil {
		return nil, err
	}
	if s := codeFindService(services, name); s != nil && s.Status == CodeServiceRunning && s.Command != command {
		// A new command replaces the old process.
		if _, _, err := codeServiceExec(ctx, backend, id, token, "stop", name); err != nil {
			return nil, err
		}
	}
	out, code, err := codeServiceExec(ctx, backend, id, token, codeServiceStartArgs(name, command, cwd, port, target...)...)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("start %s: %s", name, strings.TrimSpace(out))
	}
	return codeServiceAfter(ctx, backend, id, token, name)
}

func codeServiceAfter(ctx context.Context, backend sandbox.Backend, id, token, name string) (*CodeService, error) {
	time.Sleep(300 * time.Millisecond)
	services, err := codeListServices(ctx, backend, id, token)
	if err != nil {
		return nil, err
	}
	if s := codeFindService(services, name); s != nil {
		return s, nil
	}
	return nil, fmt.Errorf("service %q not found", name)
}

// codeControlService runs start|stop|restart on an existing service.
func codeControlService(ctx context.Context, backend sandbox.Backend, id, token, name, action string) (*CodeService, error) {
	services, err := codeListServices(ctx, backend, id, token)
	if err != nil {
		return nil, err
	}
	if codeFindService(services, name) == nil {
		return nil, errCodeServiceNotFound
	}
	args := []string{action, name}
	out, code, err := codeServiceExec(ctx, backend, id, token, args...)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("%s %s: %s", action, name, strings.TrimSpace(out))
	}
	return codeServiceAfter(ctx, backend, id, token, name)
}

var errCodeServiceNotFound = fmt.Errorf("service not found")

func codeServiceLogs(ctx context.Context, backend sandbox.Backend, id, token, name string, tail int) (string, error) {
	if !codeServiceNameRE.MatchString(name) {
		return "", errCodeServiceNotFound
	}
	if tail <= 0 {
		tail = 200
	}
	if tail > codeServiceLogMax {
		tail = codeServiceLogMax
	}
	out, code, err := codeServiceExec(ctx, backend, id, token, "logs", name, "--tail", strconv.Itoa(tail))
	if err != nil {
		return "", err
	}
	if code != 0 {
		if strings.Contains(out, "unknown service") {
			return "", errCodeServiceNotFound
		}
		return "", fmt.Errorf("logs %s: %s", name, strings.TrimSpace(out))
	}
	return out, nil
}

// codeServiceRequest resolves the owned session and its backend.
func codeServiceRequest(w http.ResponseWriter, r *http.Request) (string, sandbox.Backend, string, bool) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return "", nil, "", false
	}
	pool, err := codeSandboxPool(r)
	if err != nil || pool.GetBackend() == nil {
		respondError(w, http.StatusServiceUnavailable, "sandbox unavailable")
		return "", nil, "", false
	}
	token := codeSessionToken(r, m.ID)
	return m.ID, pool.GetBackend(), token, true
}

// CodeServicesListHandler handles GET /api/code/sessions/{id}/services.
func CodeServicesListHandler(w http.ResponseWriter, r *http.Request) {
	id, backend, token, ok := codeServiceRequest(w, r)
	if !ok {
		return
	}
	services, err := codeListServices(r.Context(), backend, id, token)
	if err != nil {
		respondError(w, http.StatusBadGateway, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"services": services})
}

// CodeServicesCreateHandler handles POST /api/code/sessions/{id}/services.
func CodeServicesCreateHandler(w http.ResponseWriter, r *http.Request) {
	id, backend, token, ok := codeServiceRequest(w, r)
	if !ok {
		return
	}
	codeTouchActivity(r, id)
	var body struct {
		Name    string `json:"name"`
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
		Port    int    `json:"port"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		respondError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if !codeServiceNameRE.MatchString(body.Name) || strings.TrimSpace(body.Command) == "" || body.Port < 0 || body.Port > 65535 {
		respondError(w, http.StatusBadRequest, "name (lowercase letters, digits, -) and command are required")
		return
	}
	if body.Cwd == "" {
		if pool, err := codeSandboxPool(r); err == nil {
			body.Cwd = codeWorkspace(pool)
		}
	}
	svc, err := codeStartService(r.Context(), backend, id, token, body.Name, body.Command, body.Cwd, body.Port)
	if err != nil {
		respondError(w, http.StatusBadGateway, err.Error())
		return
	}
	respondJSON(w, http.StatusCreated, map[string]any{"service": svc})
}

// CodeServiceActionHandler handles POST .../services/{name}/{action}.
func CodeServiceActionHandler(w http.ResponseWriter, r *http.Request) {
	id, backend, token, ok := codeServiceRequest(w, r)
	if !ok {
		return
	}
	codeTouchActivity(r, id)
	vars := mux.Vars(r)
	name := vars["name"]
	if !codeServiceNameRE.MatchString(name) {
		respondError(w, http.StatusNotFound, "service not found")
		return
	}
	svc, err := codeControlService(r.Context(), backend, id, token, name, vars["action"])
	if err == errCodeServiceNotFound {
		respondError(w, http.StatusNotFound, "service not found")
		return
	}
	if err != nil {
		respondError(w, http.StatusBadGateway, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"service": svc})
}

// CodeServiceLogsHandler handles GET .../services/{name}/logs?tail=N.
func CodeServiceLogsHandler(w http.ResponseWriter, r *http.Request) {
	id, backend, token, ok := codeServiceRequest(w, r)
	if !ok {
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	log, err := codeServiceLogs(r.Context(), backend, id, token, mux.Vars(r)["name"], tail)
	if err == errCodeServiceNotFound {
		respondError(w, http.StatusNotFound, "service not found")
		return
	}
	if err != nil {
		respondError(w, http.StatusBadGateway, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"log": log})
}

func registerCodeServiceRoutes(router *mux.Router) {
	registerCodeMakeRoutes(router)
	router.HandleFunc("/api/code/sessions/{id}/services", CodeServicesListHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}/services", CodeServicesCreateHandler).Methods("POST")
	router.HandleFunc("/api/code/sessions/{id}/services/{name}/logs", CodeServiceLogsHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}/services/{name}/{action:start|stop|restart}", CodeServiceActionHandler).Methods("POST")
}

// Agent tool arguments.
type codeServiceStartArgsT struct {
	Name    string `json:"name" jsonschema:"Service name: lowercase letters, digits and -, e.g. web, daemon, vite"`
	Command string `json:"command" jsonschema:"Shell command that runs the process in the foreground (do not add & or nohup)"`
	Cwd     string `json:"cwd,omitempty" jsonschema:"Working directory (default: the workspace)"`
	Port    int    `json:"port,omitempty" jsonschema:"Port the service listens on, if any"`
}

type codeServiceNameArgs struct {
	Name string `json:"name" jsonschema:"Service name"`
}

type codeServiceLogsArgs struct {
	Name string `json:"name" jsonschema:"Service name"`
	Tail int    `json:"tail,omitempty" jsonschema:"Number of log lines (default 200)"`
}

// codeServiceTools returns the service_* tools for project-bound sessions.
func codeServiceTools(r *http.Request, pool sandbox.ToolNodePool, sessionID string) []tool.Tool {
	ps := codeProjectStore(r)
	if ps == nil || pool == nil || pool.GetBackend() == nil || sessionID == "" {
		return nil
	}
	if b, err := ps.GetBinding(r.Context(), sessionID); err != nil || b == nil || b.ProjectID == "" {
		return nil
	}
	backend := pool.GetBackend()
	token := codeSessionToken(r, sessionID)
	ws := codeWorkspace(pool)
	errMap := func(err error) map[string]any { return map[string]any{"ok": false, "error": err.Error()} }
	var out []tool.Tool
	add := func(t tool.Tool, err error) {
		if err != nil {
			slog.Warn("code service tool", "session", sessionID, "error", err)
			return
		}
		out = append(out, t)
	}
	add(functiontool.New(functiontool.Config{
		Name:        "service_start",
		Description: "Start a named long-running process (server, web UI, dev server, watcher, database) in this session and keep it managed: the user sees it in the Services tab and can stop or restart it. Use this for EVERY long-running process instead of nohup or &. The command must run in the foreground. Calling it again with a new command replaces the service. Start scripts can do the same with: astonish-service start <name> --port N -- <cmd>.",
	}, func(ctx tool.Context, a codeServiceStartArgsT) (map[string]any, error) {
		cwd := a.Cwd
		if cwd == "" {
			cwd = ws
		}
		svc, err := codeStartService(ctx, backend, sessionID, token, a.Name, a.Command, cwd, a.Port)
		if err != nil {
			return errMap(err), nil
		}
		return map[string]any{"ok": true, "service": svc}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name:        "service_list",
		Description: "List the managed services in this session with their status (running, exited, stopped), pid, port and exit code.",
	}, func(ctx tool.Context, _ CodeSetupCompleteArgs) (map[string]any, error) {
		services, err := codeListServices(ctx, backend, sessionID, token)
		if err != nil {
			return errMap(err), nil
		}
		return map[string]any{"ok": true, "services": services}, nil
	}))
	for _, action := range []string{"stop", "restart"} {
		action := action
		add(functiontool.New(functiontool.Config{
			Name:        "service_" + action,
			Description: strings.ToUpper(action[:1]) + action[1:] + " a managed service in this session by name.",
		}, func(ctx tool.Context, a codeServiceNameArgs) (map[string]any, error) {
			svc, err := codeControlService(ctx, backend, sessionID, token, a.Name, action)
			if err != nil {
				return errMap(err), nil
			}
			return map[string]any{"ok": true, "service": svc}, nil
		}))
	}
	add(functiontool.New(functiontool.Config{
		Name:        "service_logs",
		Description: "Show the last lines of a managed service's combined output.",
	}, func(ctx tool.Context, a codeServiceLogsArgs) (map[string]any, error) {
		log, err := codeServiceLogs(ctx, backend, sessionID, token, a.Name, a.Tail)
		if err != nil {
			return errMap(err), nil
		}
		return map[string]any{"ok": true, "log": log}, nil
	}))
	codeMakeTools(backend, r, sessionID, ws, token, add)
	return out
}
