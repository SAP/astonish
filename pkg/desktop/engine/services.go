package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/maketargets"
)

// The Services tab of a local session: the folder's Makefile targets, each
// run on this computer as a managed process ("mk-<slug>") whose output, exit
// status and listening port the tab shows. It mirrors Code Cloud's Services
// tab (pkg/api/code_make.go, code_services.go) with the same JSON shapes.

const (
	// serviceLogMax bounds the output kept per service.
	serviceLogMax = 512 << 10
	// serviceStopGrace is how long a stopped service gets before SIGKILL.
	serviceStopGrace = 3 * time.Second
	// makeListTimeout bounds `make -pRrq`.
	makeListTimeout = 10 * time.Second
	// maxServices bounds the running managed processes of one engine.
	maxServices = 64
	// maxFinishedPerRoot bounds the finished services a folder keeps; the
	// oldest are forgotten first.
	maxFinishedPerRoot = 32
)

// Service statuses (Code Cloud CodeServiceStatus).
const (
	ServiceRunning = "running"
	ServiceExited  = "exited"
	ServiceStopped = "stopped"
)

var (
	errNoMakefile      = errors.New("No Makefile in this folder")
	errNoMake          = errors.New("make is not installed on this computer (install the Xcode Command Line Tools: xcode-select --install)")
	errUnknownTarget   = errors.New("unknown Makefile target")
	errUnknownService  = errors.New("unknown service")
	errTooManyServices = errors.New("too many services are running")
	// errServiceBusy: another request is starting or stopping the service.
	errServiceBusy  = errors.New("busy")
	errShuttingDown = errors.New("the engine is shutting down")
)

// serviceView mirrors the Code Cloud CodeService.
type serviceView struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Command    string `json:"command"`
	PID        int    `json:"pid,omitempty"`
	Port       int    `json:"port,omitempty"`
	StartedAt  string `json:"startedAt,omitempty"`
	ExitCode   *int   `json:"exitCode,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
	Target     string `json:"target,omitempty"`
	Kind       string `json:"kind,omitempty"`
}

// makeTargetView mirrors the Code Cloud CodeMakeTarget.
type makeTargetView struct {
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Pinned      bool         `json:"pinned"`
	Service     *serviceView `json:"service,omitempty"`
}

// ringLog keeps (at least) the last serviceLogMax bytes written to it. It
// trims only once the buffer is twice that, so a chatty service does not
// copy the whole buffer on every write.
type ringLog struct {
	mu  sync.Mutex
	buf []byte
}

func (l *ringLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	if len(l.buf) > 2*serviceLogMax {
		l.buf = append([]byte(nil), l.buf[len(l.buf)-serviceLogMax:]...)
	}
	return len(p), nil
}

// tail returns the last n lines.
func (l *ringLog) tail(n int) string {
	l.mu.Lock()
	text := string(l.buf)
	l.mu.Unlock()
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n") + "\n"
}

// localService is one managed process of a folder.
type localService struct {
	name, target, root string
	log                *ringLog

	// guarded by serviceManager.mu
	args     []string // program and arguments
	command  string   // display form
	busy     bool     // a run/start/stop/restart request owns the service
	status   string
	pid      int
	started  time.Time
	finished time.Time
	exitCode *int
	stopping bool
	done     chan struct{}
}

// serviceManager owns the managed processes, keyed by folder then name.
type serviceManager struct {
	mu     sync.Mutex
	byRoot map[string]map[string]*localService
	// trusted holds the folders where the user has run a target: only their
	// Makefile is evaluated by make (`make -p` runs its $(shell …)).
	trusted map[string]bool
	closed  bool
	env     func(context.Context) []string

	cacheMu  sync.Mutex
	listings map[string]cachedListing
}

// cachedListing is the last listing of a folder and what it was made from.
type cachedListing struct {
	key     listingKey
	listing makeListing
}

type listingKey struct {
	file, make string
	modTime    time.Time
	size       int64
	trusted    bool
}

func newServiceManager() *serviceManager {
	return &serviceManager{
		byRoot: map[string]map[string]*localService{}, trusted: map[string]bool{},
		listings: map[string]cachedListing{}, env: LoginEnv,
	}
}

func (m *serviceManager) view(svc *localService) serviceView {
	v := serviceView{Name: svc.name, Status: svc.status, Command: svc.command, Target: svc.target}
	if svc.target != "" {
		v.Kind = "make"
	}
	if !svc.started.IsZero() {
		v.StartedAt = strconv.FormatInt(svc.started.Unix(), 10)
	}
	if svc.status == ServiceRunning {
		v.PID = svc.pid
	}
	if svc.status == ServiceExited {
		v.ExitCode = svc.exitCode
		if !svc.finished.IsZero() {
			v.FinishedAt = strconv.FormatInt(svc.finished.Unix(), 10)
		}
	}
	return v
}

// list returns the services of root, sorted by name.
func (m *serviceManager) list(root string) []serviceView {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []serviceView{}
	for _, svc := range m.byRoot[root] {
		out = append(out, m.view(svc))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *serviceManager) get(root, name string) *localService {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byRoot[root][name]
}

// count returns the number of running services (m.mu held).
func (m *serviceManager) count() int {
	n := 0
	for _, svcs := range m.byRoot {
		for _, svc := range svcs {
			if svc.status == ServiceRunning {
				n++
			}
		}
	}
	return n
}

// acquire returns root's service name, creating it, and marks it busy for
// the caller (release it with release). A service another request owns is
// errServiceBusy, so two quick Runs never start two processes.
func (m *serviceManager) acquire(root, name, target string, args []string, command string) (*localService, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errShuttingDown
	}
	svc := m.byRoot[root][name]
	if svc == nil {
		m.pruneLocked(root)
		svc = &localService{name: name, target: target, root: root, log: &ringLog{}, status: ServiceStopped}
		if m.byRoot[root] == nil {
			m.byRoot[root] = map[string]*localService{}
		}
		m.byRoot[root][name] = svc
	}
	if svc.busy {
		return nil, errServiceBusy
	}
	svc.busy = true
	svc.args, svc.command = args, command
	return svc, nil
}

// acquireExisting marks a known service busy for the caller.
func (m *serviceManager) acquireExisting(root, name string) (*localService, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	svc := m.byRoot[root][name]
	if svc == nil {
		return nil, errUnknownService
	}
	if svc.busy {
		return nil, errServiceBusy
	}
	svc.busy = true
	return svc, nil
}

func (m *serviceManager) release(svc *localService) {
	m.mu.Lock()
	svc.busy = false
	m.mu.Unlock()
}

// forgetIfUnstarted drops a service that never ran (its first start failed).
func (m *serviceManager) forgetIfUnstarted(svc *localService) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if svc.started.IsZero() && m.byRoot[svc.root][svc.name] == svc {
		delete(m.byRoot[svc.root], svc.name)
	}
}

// pruneLocked forgets the oldest finished services of root beyond
// maxFinishedPerRoot (m.mu held).
func (m *serviceManager) pruneLocked(root string) {
	var idle []*localService
	for _, svc := range m.byRoot[root] {
		if svc.status != ServiceRunning && !svc.busy {
			idle = append(idle, svc)
		}
	}
	if len(idle) <= maxFinishedPerRoot {
		return
	}
	sort.Slice(idle, func(i, j int) bool { return idle[i].finished.Before(idle[j].finished) })
	for _, svc := range idle[:len(idle)-maxFinishedPerRoot] {
		delete(m.byRoot[root], svc.name)
	}
}

// start launches svc's command (svc must not be running).
func (m *serviceManager) start(ctx context.Context, svc *localService) error {
	env := m.env(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errShuttingDown
	}
	if svc.status == ServiceRunning {
		return nil
	}
	if m.count() >= maxServices {
		return errTooManyServices
	}
	args := append([]string(nil), svc.args...)
	if len(args) == 0 {
		return errUnknownService
	}
	cmd := exec.Command(args[0], args[1:]...) // #nosec G204 -- make with a listed target, no shell
	cmd.Dir = svc.root
	cmd.Env = env
	cmd.Stdout = svc.log
	cmd.Stderr = svc.log
	// A grandchild that keeps the output pipe open must not keep Wait (and
	// so Stop) waiting after make exited.
	cmd.WaitDelay = subprocessWaitDelay
	startInGroup(cmd)
	_, _ = svc.log.Write([]byte("$ " + svc.command + "\n"))
	if err := cmd.Start(); err != nil {
		return err
	}
	svc.status, svc.pid, svc.started, svc.finished, svc.exitCode, svc.stopping = ServiceRunning, cmd.Process.Pid, time.Now(), time.Time{}, nil, false
	done := make(chan struct{})
	svc.done = done
	go func() {
		err := cmd.Wait()
		m.mu.Lock()
		defer m.mu.Unlock()
		defer close(done)
		if svc.done != done {
			return // a bounded stop gave up on this run and a new one started
		}
		if svc.status != ServiceRunning {
			return // a bounded stop already marked it stopped
		}
		svc.finished = time.Now()
		if svc.stopping {
			svc.status = ServiceStopped
		} else {
			svc.status = ServiceExited
			code := 0
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else if err != nil {
				code = -1
			}
			svc.exitCode = &code
		}
	}()
	return nil
}

// stop terminates a running service's process group and waits for it.
func (m *serviceManager) stop(svc *localService) {
	m.mu.Lock()
	if svc.status != ServiceRunning {
		m.mu.Unlock()
		return
	}
	svc.stopping = true
	pid, done := svc.pid, svc.done
	m.mu.Unlock()
	signalGroup(pid, false)
	select {
	case <-done:
	case <-time.After(serviceStopGrace):
		signalGroup(pid, true)
		select {
		case <-done:
		case <-time.After(serviceStopGrace):
			// Never hang Stop or engine shutdown on a process that ignores
			// SIGKILL (or a Wait stuck on its pipes).
			log.Printf("desktop-engine: service %s (pid %d) did not exit after SIGKILL; marking it stopped", svc.name, pid)
			m.mu.Lock()
			if svc.done == done && svc.status == ServiceRunning {
				svc.status, svc.finished = ServiceStopped, time.Now()
			}
			m.mu.Unlock()
		}
	}
	_, _ = svc.log.Write([]byte("[stopped]\n"))
}

// stopRoot stops every service of root (in parallel) and forgets the
// folder: its session is gone.
func (m *serviceManager) stopRoot(root string) {
	m.mu.Lock()
	var all []*localService
	for _, svc := range m.byRoot[root] {
		all = append(all, svc)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, svc := range all {
		wg.Add(1)
		go func(svc *localService) { defer wg.Done(); m.stop(svc) }(svc)
	}
	wg.Wait()
	m.mu.Lock()
	for name, svc := range m.byRoot[root] {
		if svc.status != ServiceRunning && !svc.busy {
			delete(m.byRoot[root], name)
		}
	}
	if len(m.byRoot[root]) == 0 {
		delete(m.byRoot, root)
		delete(m.trusted, root)
	}
	m.mu.Unlock()
	m.cacheMu.Lock()
	delete(m.listings, root)
	m.cacheMu.Unlock()
}

// stopAll stops every service; the manager accepts no new ones.
func (m *serviceManager) stopAll() {
	m.mu.Lock()
	m.closed = true
	var all []*localService
	for _, svcs := range m.byRoot {
		for _, svc := range svcs {
			all = append(all, svc)
		}
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, svc := range all {
		wg.Add(1)
		go func(svc *localService) { defer wg.Done(); m.stop(svc) }(svc)
	}
	wg.Wait()
}

// makeListing is a folder's Makefile and its targets.
type makeListing struct {
	file, make string
	targets    []maketargets.Target
}

// listMakeTargets reads root's Makefile; file is "" when there is none and
// make is "" when no make binary is on the login PATH. Until the user has
// run a target in root, the Makefile is only parsed as text: `make -p`
// would evaluate the repository's $(shell …) on every refresh of the tab.
// Listings are cached by the file's modification time and size.
func (m *serviceManager) listMakeTargets(ctx context.Context, root string) (makeListing, error) {
	var l makeListing
	// Match the real entry names: macOS folders are case-insensitive, so a
	// Stat of "makefile" would also find "Makefile".
	names := map[string]bool{}
	if entries, err := os.ReadDir(root); err == nil {
		for _, e := range entries {
			names[e.Name()] = true
		}
	}
	for _, f := range maketargets.Files {
		if !names[f] {
			continue
		}
		if st, err := os.Stat(filepath.Join(root, f)); err == nil && st.Mode().IsRegular() {
			l.file = f
			break
		}
	}
	if l.file == "" {
		return l, nil
	}
	st, err := os.Stat(filepath.Join(root, l.file))
	if err != nil {
		return l, err
	}
	env := m.env(ctx)
	if p, ok := lookPathIn(env, "make"); ok {
		l.make = p
	}
	m.mu.Lock()
	trusted := m.trusted[root]
	m.mu.Unlock()
	key := listingKey{file: l.file, make: l.make, modTime: st.ModTime(), size: st.Size(), trusted: trusted}
	m.cacheMu.Lock()
	c, ok := m.listings[root]
	m.cacheMu.Unlock()
	if ok && c.key == key {
		return c.listing, nil
	}
	text, err := readCapped(filepath.Join(root, l.file), 256<<10)
	if err != nil {
		return l, err
	}
	if l.make == "" || !trusted {
		l.targets = maketargets.ParseText(text)
	} else {
		l.targets = m.parseWithMake(ctx, root, env, l, text)
	}
	m.cacheMu.Lock()
	m.listings[root] = cachedListing{key: key, listing: l}
	m.cacheMu.Unlock()
	return l, nil
}

// parseWithMake lists the targets from make's database (trusted folders).
func (m *serviceManager) parseWithMake(ctx context.Context, root string, env []string, l makeListing, text string) []maketargets.Target {
	cctx, cancel := context.WithTimeout(ctx, makeListTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, l.make, "-pRrq", "-f", l.file, ":") // #nosec G204 -- fixed program and file name
	cmd.Dir = root
	cmd.Env = env
	killGroupOnCancel(cmd)
	cmd.WaitDelay = subprocessWaitDelay
	var out bytes.Buffer
	cmd.Stdout = &out
	_ = cmd.Run() // -q exits 1 when targets are out of date
	targets := maketargets.ParseDatabase(out.String(), text)
	if len(targets) == 0 {
		// An unreadable database (old or BSD make): fall back to the text.
		targets = maketargets.ParseText(text)
	}
	return targets
}

func readCapped(path string, limit int64) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- a Makefile inside the session folder
	if err != nil {
		return "", err
	}
	defer f.Close()
	var b bytes.Buffer
	if _, err := b.ReadFrom(&cappedReader{f: f, n: limit}); err != nil {
		return "", err
	}
	return b.String(), nil
}

type cappedReader struct {
	f *os.File
	n int64
}

func (r *cappedReader) Read(p []byte) (int, error) {
	if r.n <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.n {
		p = p[:r.n]
	}
	n, err := r.f.Read(p)
	r.n -= int64(n)
	return n, err
}

// runTarget runs a listed target; a running one is restarted.
func (m *serviceManager) runTarget(ctx context.Context, root, target string) (serviceView, error) {
	l, err := m.listMakeTargets(ctx, root)
	if err != nil {
		return serviceView{}, err
	}
	if l.file == "" {
		return serviceView{}, errNoMakefile
	}
	if l.make == "" {
		return serviceView{}, errNoMake
	}
	found := false
	for _, t := range l.targets {
		found = found || t.Name == target
	}
	if !found {
		return serviceView{}, errUnknownTarget
	}
	name := maketargets.ServiceName(target)
	var opts []string
	if l.file != "Makefile" {
		opts = append(opts, "-f", l.file)
	}
	// "--" so a target can never be read as a make option.
	args := append(append([]string{l.make}, opts...), "--", target)
	command := "make " + strings.Join(append(opts, target), " ")
	svc, err := m.acquire(root, name, target, args, command)
	if err != nil {
		return serviceView{}, err
	}
	defer m.release(svc)
	m.stop(svc)
	if err := m.start(ctx, svc); err != nil {
		m.forgetIfUnstarted(svc)
		return serviceView{}, err
	}
	m.mu.Lock()
	m.trusted[root] = true
	m.mu.Unlock()
	return m.snapshot(svc), nil
}

func (m *serviceManager) snapshot(svc *localService) serviceView {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.view(svc)
}

// control starts, stops or restarts a known service.
func (m *serviceManager) control(ctx context.Context, root, name, action string) (serviceView, error) {
	switch action {
	case "stop", "start", "restart":
	default:
		return serviceView{}, errUnknownService
	}
	svc, err := m.acquireExisting(root, name)
	if err != nil {
		return serviceView{}, err
	}
	defer m.release(svc)
	switch action {
	case "stop":
		m.stop(svc)
	case "start":
		if err := m.start(ctx, svc); err != nil {
			return serviceView{}, err
		}
	case "restart":
		m.stop(svc)
		if err := m.start(ctx, svc); err != nil {
			return serviceView{}, err
		}
	default:
		return serviceView{}, errUnknownService
	}
	return m.snapshot(svc), nil
}

// fillPorts sets the port of running services from the sockets their
// process group listens on (one lsof run).
func (s *server) fillPorts(ctx context.Context, views []serviceView) {
	groups := map[int]*serviceView{}
	var pgids []string
	for i := range views {
		if views[i].Status == ServiceRunning && views[i].PID > 0 {
			groups[views[i].PID] = &views[i]
			pgids = append(pgids, strconv.Itoa(views[i].PID))
		}
	}
	if len(pgids) == 0 {
		return
	}
	env := LoginEnv(ctx)
	lsof, found := lookPathIn(env, "lsof")
	if !found {
		for _, p := range []string{"/usr/sbin/lsof", "/usr/bin/lsof"} {
			if _, err := os.Stat(p); err == nil {
				lsof, found = p, true
				break
			}
		}
	}
	if !found {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, portScanTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, lsof, "-nP", "-a", "-g", strings.Join(pgids, ","), "-iTCP", "-sTCP:LISTEN", "-Fgpn") // #nosec G204 -- fixed program, numeric ids
	cmd.Env = env
	killGroupOnCancel(cmd)
	cmd.WaitDelay = subprocessWaitDelay
	out, _ := cmd.Output()
	for pgid, port := range parseLsofGroupPorts(string(out)) {
		if v := groups[pgid]; v != nil && port != s.port && !s.hiddenPorts[port] {
			v.Port = port
		}
	}
}

// parseLsofGroupPorts parses `lsof -Fgpn` listener output into process
// group -> lowest local listening port.
func parseLsofGroupPorts(out string) map[int]int {
	res := map[int]int{}
	pgid := 0
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pgid = 0
		case 'g':
			pgid, _ = strconv.Atoi(line[1:])
		case 'n':
			for _, l := range parseLsofListen("p1\n" + line) {
				if pgid > 0 && (res[pgid] == 0 || l.port < res[pgid]) {
					res[pgid] = l.port
				}
			}
		}
	}
	return res
}

func (s *server) handleMakeTargets(w http.ResponseWriter, r *http.Request, root string) {
	l, err := s.services.listMakeTargets(r.Context(), root)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	views := s.services.list(root)
	s.fillPorts(r.Context(), views)
	byTarget := map[string]*serviceView{}
	for i := range views {
		if views[i].Target != "" {
			byTarget[views[i].Target] = &views[i]
		}
	}
	targets := []makeTargetView{}
	for _, t := range l.targets {
		targets = append(targets, makeTargetView{Name: t.Name, Description: t.Description, Service: byTarget[t.Name]})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"hasMakefile": l.file != "", "makeAvailable": l.make != "", "file": l.file, "targets": targets,
	})
}

func (s *server) handleRunMakeTarget(w http.ResponseWriter, r *http.Request, root string) {
	target := r.PathValue("target")
	if !maketargets.NameRE.MatchString(target) {
		writeError(w, http.StatusNotFound, errUnknownTarget.Error())
		return
	}
	svc, err := s.services.runTarget(r.Context(), root, target)
	switch {
	case errors.Is(err, errNoMakefile), errors.Is(err, errNoMake), errors.Is(err, errTooManyServices), errors.Is(err, errServiceBusy):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errUnknownTarget):
		writeError(w, http.StatusNotFound, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"service": svc})
	}
}

func (s *server) handleListServices(w http.ResponseWriter, r *http.Request, root string) {
	views := s.services.list(root)
	s.fillPorts(r.Context(), views)
	writeJSON(w, http.StatusOK, map[string]any{"services": views})
}

func (s *server) handleControlService(w http.ResponseWriter, r *http.Request, root string) {
	svc, err := s.services.control(r.Context(), root, r.PathValue("name"), r.PathValue("action"))
	switch {
	case errors.Is(err, errUnknownService):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errTooManyServices), errors.Is(err, errServiceBusy):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]any{"service": svc})
	}
}

func (s *server) handleServiceLogs(w http.ResponseWriter, r *http.Request, root string) {
	svc := s.services.get(root, r.PathValue("name"))
	if svc == nil {
		writeError(w, http.StatusNotFound, errUnknownService.Error())
		return
	}
	n, err := strconv.Atoi(r.URL.Query().Get("tail"))
	if err != nil || n <= 0 || n > 2000 {
		n = 200
	}
	writeJSON(w, http.StatusOK, map[string]string{"log": svc.log.tail(n)})
}

func (s *server) registerServiceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+pathRepoSession+"/make/targets", s.withSessionRoot(s.handleMakeTargets))
	mux.HandleFunc("POST "+pathRepoSession+"/make/targets/{target}/run", s.withSessionRoot(s.handleRunMakeTarget))
	mux.HandleFunc("GET "+pathRepoSession+"/services", s.withSessionRoot(s.handleListServices))
	mux.HandleFunc("POST "+pathRepoSession+"/services/{name}/{action}", s.withSessionRoot(s.handleControlService))
	mux.HandleFunc("GET "+pathRepoSession+"/services/{name}/logs", s.withSessionRoot(s.handleServiceLogs))
}
