package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"

	"github.com/SAP/astonish/pkg/maketargets"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Makefile targets are the session's services: the Services tab lists every
// target of the workspace Makefile and runs one as a managed astonish-service
// ("mk-<slug>"). A target that exits is a task (✓/✗ with its log); one that
// keeps running is a service with its port. Only listed targets can be run.

// CodeMakeTarget is one Makefile target and its last run.
type CodeMakeTarget struct {
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Pinned      bool         `json:"pinned"`
	Service     *CodeService `json:"service,omitempty"`
}

// CodeMakeTargetsResponse is GET /api/code/sessions/{id}/make/targets.
type CodeMakeTargetsResponse struct {
	HasMakefile bool `json:"hasMakefile"`
	// MakeAvailable is false when the environment has no make binary: the
	// targets are read from the file text and cannot be run.
	MakeAvailable bool             `json:"makeAvailable"`
	File          string           `json:"file,omitempty"`
	Targets       []CodeMakeTarget `json:"targets"`
}

var (
	codeMakeTargetNameRE = maketargets.NameRE
	errCodeNoMakefile    = errors.New("No Makefile in the workspace")
	errCodeNoMake        = errors.New("make is not installed in this environment — install it (e.g. apt-get install -y make) and save the environment")
	errCodeUnknownTarget = errors.New("unknown Makefile target")
)

const codeMakeListSep = "---ASTONISH-MAKE-HELP---"

// parseMakeDatabase extracts the runnable targets from `make -pRrq` output
// plus `## description` help lines (shared with the desktop engine).
func parseMakeDatabase(db, help string) []CodeMakeTarget {
	return fromMakeTargets(maketargets.ParseDatabase(db, help))
}

// parseMakefileText lists targets from the Makefile text (no make binary).
func parseMakefileText(text string) []CodeMakeTarget {
	return fromMakeTargets(maketargets.ParseText(text))
}

func fromMakeTargets(ts []maketargets.Target) []CodeMakeTarget {
	out := make([]CodeMakeTarget, 0, len(ts))
	for _, t := range ts {
		out = append(out, CodeMakeTarget{Name: t.Name, Description: t.Description})
	}
	return out
}

// codeMakeServiceName is the astonish-service name of a target.
func codeMakeServiceName(target string) string { return maketargets.ServiceName(target) }

// codeMakeListing is the workspace Makefile's target list.
type codeMakeListing struct {
	targets       []CodeMakeTarget
	hasMakefile   bool
	makeAvailable bool
	file          string
}

// codeListMakeTargets lists the workspace Makefile's targets (nothing runs).
func codeListMakeTargets(ctx context.Context, backend sandbox.Backend, id, ws string) (codeMakeListing, error) {
	script := "cd " + shellQuote(ws) + " 2>/dev/null || exit 0; f=''; for c in GNUmakefile makefile Makefile; do [ -f \"$c\" ] && { f=\"$c\"; break; }; done; " +
		"[ -n \"$f\" ] || { echo NO-MAKEFILE; exit 0; }; echo \"FILE:$f\"; " +
		"if command -v make >/dev/null 2>&1; then echo MAKE:yes; make -pRrq -f \"$f\" : 2>/dev/null; echo " + codeMakeListSep + "; grep -E '^[A-Za-z0-9_][A-Za-z0-9_.-]*[[:space:]]*:.*##' \"$f\" 2>/dev/null; " +
		"else echo MAKE:no; head -c 262144 \"$f\"; fi; true"
	cctx, cancel := context.WithTimeout(ctx, codeServiceExecTimout)
	defer cancel()
	res, err := backend.Exec(cctx, id, sandbox.ExecSpec{Command: []string{"sh", "-c", script}})
	if err != nil {
		return codeMakeListing{}, err
	}
	out := string(res.Stdout)
	if strings.HasPrefix(out, "NO-MAKEFILE") {
		return codeMakeListing{targets: []CodeMakeTarget{}}, nil
	}
	l := codeMakeListing{hasMakefile: true, makeAvailable: true}
	if line, rest, ok := strings.Cut(out, "\n"); ok && strings.HasPrefix(line, "FILE:") {
		l.file, out = strings.TrimPrefix(line, "FILE:"), rest
	}
	if line, rest, ok := strings.Cut(out, "\n"); ok && strings.HasPrefix(line, "MAKE:") {
		l.makeAvailable, out = line == "MAKE:yes", rest
	}
	if l.makeAvailable {
		db, help, _ := strings.Cut(out, codeMakeListSep)
		l.targets = parseMakeDatabase(db, help)
	} else {
		l.targets = parseMakefileText(out)
	}
	return l, nil
}

// codeMakeTargetsView lists targets with their pin and last run.
func codeMakeTargetsView(ctx context.Context, r *http.Request, backend sandbox.Backend, id, ws, token string) (CodeMakeTargetsResponse, error) {
	l, err := codeListMakeTargets(ctx, backend, id, ws)
	if err != nil {
		return CodeMakeTargetsResponse{}, err
	}
	resp := CodeMakeTargetsResponse{HasMakefile: l.hasMakefile, MakeAvailable: l.makeAvailable, File: l.file, Targets: l.targets}
	pins := map[string]bool{}
	if p := codeBoundProject(r, id); p != nil {
		for _, t := range p.Setup.PinnedTargets {
			pins[t] = true
		}
	}
	services, _ := codeListServices(ctx, backend, id, token)
	byTarget := map[string]*CodeService{}
	for i := range services {
		if services[i].Target != "" {
			byTarget[services[i].Target] = &services[i]
		}
	}
	for i := range resp.Targets {
		resp.Targets[i].Pinned = pins[resp.Targets[i].Name]
		resp.Targets[i].Service = byTarget[resp.Targets[i].Name]
	}
	// A serving target shows its port: read it from the sockets its process
	// tree listens on (make targets do not declare one).
	running := make([]*CodeService, 0, len(byTarget))
	for _, s := range byTarget {
		running = append(running, s)
	}
	codeFillMakePorts(ctx, backend, id, running)
	return resp, nil
}

// codeRunMakeTarget runs a listed target as a managed service; a running
// one is restarted.
func codeRunMakeTarget(ctx context.Context, backend sandbox.Backend, id, token, ws, target string) (*CodeService, error) {
	l, err := codeListMakeTargets(ctx, backend, id, ws)
	if err != nil {
		return nil, err
	}
	if !l.hasMakefile {
		return nil, errCodeNoMakefile
	}
	if !l.makeAvailable {
		return nil, errCodeNoMake
	}
	file := l.file
	found := false
	for _, t := range l.targets {
		found = found || t.Name == target
	}
	if !found {
		return nil, fmt.Errorf("%w %q", errCodeUnknownTarget, target)
	}
	name := codeMakeServiceName(target)
	if services, err := codeListServices(ctx, backend, id, token); err == nil {
		if s := codeFindService(services, name); s != nil && s.Status == CodeServiceRunning {
			if _, _, err := codeServiceExec(ctx, backend, id, token, "stop", name); err != nil {
				return nil, err
			}
		}
	}
	cmd := "make"
	if file != "" && file != "Makefile" {
		cmd += " -f " + shellQuote(file)
	}
	cmd += " " + shellQuote(target)
	return codeStartService(ctx, backend, id, token, name, cmd, ws, 0, target)
}

func init() {
	// Resume restarts the Makefile targets that were running at pause.
	codeResumeTargets = func(ctx context.Context, backend sandbox.Backend, id, token string) error {
		if err := codeEnsureServiceHelper(ctx, backend, id); err != nil {
			return err
		}
		out, code, err := codeServiceExec(ctx, backend, id, token, "resume")
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("resume targets: %s", strings.TrimSpace(out))
		}
		return nil
	}
}

// codeMarkResumeTargets remembers the running targets before a pause.
func codeMarkResumeTargets(ctx context.Context, backend sandbox.Backend, id, token string) {
	if _, code, err := codeServiceExec(ctx, backend, id, token, "mark-resume"); err != nil || code != 0 {
		slog.Info("code session pause: mark running targets", "session", id, "error", err, "code", code)
	}
}

// CodeMakeTargetsHandler handles GET /api/code/sessions/{id}/make/targets.
func CodeMakeTargetsHandler(w http.ResponseWriter, r *http.Request) {
	id, backend, token, ok := codeServiceRequest(w, r)
	if !ok {
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	resp, err := codeMakeTargetsView(r.Context(), r, backend, id, codeWorkspace(pool), token)
	if err != nil {
		respondError(w, http.StatusBadGateway, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, resp)
}

// CodeMakeTargetRunHandler handles POST /api/code/sessions/{id}/make/targets/{target}/run.
func CodeMakeTargetRunHandler(w http.ResponseWriter, r *http.Request) {
	id, backend, token, ok := codeServiceRequest(w, r)
	if !ok {
		return
	}
	codeTouchActivity(r, id)
	target := mux.Vars(r)["target"]
	if !codeMakeTargetNameRE.MatchString(target) {
		respondError(w, http.StatusNotFound, "unknown Makefile target")
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	svc, err := codeRunMakeTarget(r.Context(), backend, id, token, codeWorkspace(pool), target)
	switch {
	case errors.Is(err, errCodeNoMakefile), errors.Is(err, errCodeNoMake):
		respondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errCodeUnknownTarget):
		respondError(w, http.StatusNotFound, err.Error())
	case err != nil:
		respondError(w, http.StatusBadGateway, err.Error())
	default:
		respondJSON(w, http.StatusAccepted, map[string]any{"service": svc})
	}
}

// CodeProjectPinnedTargetsHandler handles PUT /api/code/projects/{id}/pinned-targets.
func CodeProjectPinnedTargetsHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	var req struct {
		Targets []string `json:"targets"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.Targets) > 20 {
		respondError(w, http.StatusBadRequest, "at most 20 pinned targets")
		return
	}
	seen := map[string]bool{}
	targets := []string{}
	for _, t := range req.Targets {
		if !codeMakeTargetNameRE.MatchString(t) {
			respondError(w, http.StatusBadRequest, fmt.Sprintf("invalid target name %q", t))
			return
		}
		if !seen[t] {
			seen[t] = true
			targets = append(targets, t)
		}
	}
	cur, err := ps.GetProject(r.Context(), p.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cur.Setup.PinnedTargets = targets
	if err := ps.UpdateProject(r.Context(), cur); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, codeProjectView(r.Context(), ps, cur, effectiveUserID(r)))
}

func registerCodeMakeRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/sessions/{id}/make/targets", CodeMakeTargetsHandler).Methods("GET")
	router.HandleFunc("/api/code/sessions/{id}/make/targets/{target}/run", CodeMakeTargetRunHandler).Methods("POST")
	router.HandleFunc("/api/code/projects/{id}/pinned-targets", CodeProjectPinnedTargetsHandler).Methods("PUT")
}

type codeMakeRunArgs struct {
	Target string `json:"target" jsonschema:"Makefile target to run, as listed by make_targets"`
}

// codeMakeTools are the agent's make_targets / make_run tools.
func codeMakeTools(backend sandbox.Backend, r *http.Request, sessionID, ws, token string, add func(tool.Tool, error)) {
	add(functiontool.New(functiontool.Config{
		Name:        "make_targets",
		Description: "List the project's Makefile targets with their ## descriptions and the status of their last run (running, exited with code, stopped). These are the session's runnable tasks and services.",
	}, func(ctx tool.Context, _ CodeSetupCompleteArgs) (map[string]any, error) {
		resp, err := codeMakeTargetsView(ctx, r, backend, sessionID, ws, token)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		out := map[string]any{"ok": true, "hasMakefile": resp.HasMakefile, "makeAvailable": resp.MakeAvailable, "file": resp.File, "targets": resp.Targets}
		if resp.HasMakefile && !resp.MakeAvailable {
			out["note"] = errCodeNoMake.Error()
		}
		return out, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name:        "make_run",
		Description: "Run a Makefile target in the background as a managed task or service (shows in the Services tab). Use the project's Makefile targets instead of inventing commands; start servers only when the user asks. Running a target that is already running restarts it. Follow it with service_logs (service mk-<target>).",
	}, func(ctx tool.Context, a codeMakeRunArgs) (map[string]any, error) {
		svc, err := codeRunMakeTarget(ctx, backend, sessionID, token, ws, a.Target)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		time.Sleep(200 * time.Millisecond)
		return map[string]any{"ok": true, "service": svc}, nil
	}))
}

// codePinnedTargets returns a project's pinned targets.
func codePinnedTargets(p *store.CodeProject) []string {
	if p == nil {
		return nil
	}
	return p.Setup.PinnedTargets
}

// codeMakePortsScript prints "<root-pid> <hex-port>" for every LISTEN socket
// owned by a process in the tree of each given root pid.
const codeMakePortsScript = `roots="$*"
tree=$(awk '/^Pid:/{p=$2} /^PPid:/{print p, $2}' /proc/[0-9]*/status 2>/dev/null)
listen=$(cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | awk '$4=="0A"{n=split($2,a,":"); print $10, a[n]}')
for root in $roots; do
  pids=$(printf '%s\n' "$tree" | awk -v r="$root" '{par[$1]=$2} END{keep[r]=1; ch=1; while(ch){ch=0; for(p in par){ if(!(p in keep) && (par[p] in keep)){keep[p]=1; ch=1} } } for(p in keep) print p}')
  for p in $pids; do
    for fd in /proc/$p/fd/*; do
      l=$(readlink "$fd" 2>/dev/null) || continue
      case "$l" in socket:\[*\]) ino=${l#socket:[}; ino=${ino%]}; printf '%s\n' "$listen" | awk -v i="$ino" -v r="$root" '$1==i{print r, $2}' ;; esac
    done
  done
done
true`

// codeFillMakePorts sets the port of running make services that did not
// declare one, from the sockets their process tree listens on.
func codeFillMakePorts(ctx context.Context, backend sandbox.Backend, id string, services []*CodeService) {
	var roots []string
	byPID := map[int]*CodeService{}
	for _, s := range services {
		if s != nil && s.Status == CodeServiceRunning && s.Port == 0 && s.PID > 0 {
			roots = append(roots, fmt.Sprint(s.PID))
			byPID[s.PID] = s
		}
	}
	if len(roots) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := backend.Exec(cctx, id, sandbox.ExecSpec{Command: append([]string{"sh", "-c", codeMakePortsScript, "sh"}, roots...)})
	if err != nil || res == nil {
		return
	}
	for _, line := range strings.Split(string(res.Stdout), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		var pid int
		var port uint64
		if _, err := fmt.Sscan(f[0], &pid); err != nil {
			continue
		}
		if _, err := fmt.Sscanf(f[1], "%x", &port); err != nil || port == 0 || codeCloudReservedPort(int(port)) {
			continue
		}
		if s := byPID[pid]; s != nil && (s.Port == 0 || int(port) < s.Port) {
			s.Port = int(port)
		}
	}
}
