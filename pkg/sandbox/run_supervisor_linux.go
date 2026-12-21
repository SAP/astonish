//go:build linux

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// RunSupervisorConfig is outer, trusted configuration. Neither its socket nor
// its cgroup hierarchy may be mounted in the workload root. WorkerBinary must
// be the immutable outer astonish executable, never an overlay executable.
type RunSupervisorConfig struct {
	Socket       string
	RootFS       string
	CgroupRoot   string
	WorkerBinary string
	Incarnation  ComputeIncarnation
	UID          uint32
	GID          uint32
	// RevokeAuthorities revokes only named, run-scoped grants owned by the caller.
	RevokeAuthorities func(context.Context, ComputeRunToken, []string) error
}

type RunSupervisorRequest struct {
	Operation    string            `json:"operation"`
	BootID       uuid.UUID         `json:"boot_id"`
	Token        ComputeRunToken   `json:"token"`
	Argv         []string          `json:"argv,omitempty"`
	Env          []string          `json:"env,omitempty"`
	Workdir      string            `json:"workdir,omitempty"`
	TTY          bool              `json:"tty,omitempty"`
	Rows         uint16            `json:"rows,omitempty"`
	Cols         uint16            `json:"cols,omitempty"`
	SecretFiles  map[string][]byte `json:"secret_files,omitempty"`
	AuthorityIDs []string          `json:"authority_ids,omitempty"`
	// Service and Viewport are used only by the session service operations.
	Service  SessionServiceID `json:"service,omitempty"`
	Viewport Viewport         `json:"viewport,omitempty"`
}

type RunSupervisorFrameType string

const (
	RunSupervisorFrameStdin  RunSupervisorFrameType = "stdin"
	RunSupervisorFrameEOF    RunSupervisorFrameType = "eof"
	RunSupervisorFrameResize RunSupervisorFrameType = "resize"
	RunSupervisorFrameStdout RunSupervisorFrameType = "stdout"
	RunSupervisorFrameStderr RunSupervisorFrameType = "stderr"
	RunSupervisorFrameExit   RunSupervisorFrameType = "exit"
	RunSupervisorFrameOK     RunSupervisorFrameType = "ok"
	RunSupervisorFrameError  RunSupervisorFrameType = "error"
)

// Receipt is deliberately local: it does not erase intentional workspace copies
// or revoke arbitrary external persistent API keys.
type RunSupervisorRevocationReceipt struct {
	BootID                   uuid.UUID       `json:"boot_id"`
	Token                    ComputeRunToken `json:"token"`
	ProcessesJoined          bool            `json:"processes_joined"`
	EphemeralGrantRemoved    bool            `json:"ephemeral_grant_removed"`
	ScopedAuthoritiesRevoked bool            `json:"scoped_authorities_revoked"`
}

type RunSupervisorFrame struct {
	Type     RunSupervisorFrameType          `json:"type"`
	Data     []byte                          `json:"data,omitempty"`
	Error    string                          `json:"error,omitempty"`
	BootID   uuid.UUID                       `json:"boot_id,omitempty"`
	ExitCode int                             `json:"exit_code,omitempty"`
	Rows     uint16                          `json:"rows,omitempty"`
	Cols     uint16                          `json:"cols,omitempty"`
	Receipt  *RunSupervisorRevocationReceipt `json:"receipt,omitempty"`
	// ServiceState answers service-status ("running" or "stopped").
	ServiceState string `json:"service_state,omitempty"`
}

const (
	RunSupervisorHello     = "hello"
	RunSupervisorOpen      = "open"
	RunSupervisorLaunch    = "launch"
	RunSupervisorSeal      = "seal"
	RunSupervisorTerminate = "terminate"
	runSupervisorWorker    = "worker"
)

var ErrRunSupervisorUnsupported = errors.New("sandbox: protected run supervisor unavailable")

type supervisorRun struct {
	token       ComputeRunToken
	sealed      bool
	path        string
	fd          *os.File
	workers     map[*exec.Cmd]chan struct{}
	grant       string
	authorities []string
}

// RunSupervisor serializes admission against sealing. A successful terminate
// certifies cgroup.events populated=0 AND every trusted worker has been joined.
// Tokens are identity, not authorization: Serve accepts only outer UID 0 peers.
type RunSupervisor struct {
	config   RunSupervisorConfig
	boot     uuid.UUID
	mu       sync.Mutex
	run      *supervisorRun
	previous ComputeRunToken
	// The session service is independent of runs: its own lock and cgroup.
	svcMu   sync.Mutex
	service *supervisorService
}

func NewRunSupervisor(c RunSupervisorConfig) (*RunSupervisor, error) {
	if os.Geteuid() != 0 || c.UID == 0 || c.GID == 0 {
		return nil, fmt.Errorf("%w: outer root and nonzero workload uid/gid required", ErrRunSupervisorUnsupported)
	}
	if err := c.Incarnation.Validate(); err != nil {
		return nil, err
	}
	for _, p := range []string{c.Socket, c.RootFS, c.CgroupRoot, c.WorkerBinary} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return nil, errors.New("sandbox: supervisor paths must be clean absolute paths")
		}
	}
	if c.RootFS == "/" {
		return nil, errors.New("sandbox: workload root cannot be outer root")
	}
	for _, p := range []string{c.Socket, c.CgroupRoot, c.WorkerBinary} {
		if insideRoot(c.RootFS, p) {
			return nil, errors.New("sandbox: supervisor authority inside workload root")
		}
	}
	// Walk outer configuration without accepting symlink aliases into the overlay.
	for _, p := range []string{c.RootFS, c.CgroupRoot, c.WorkerBinary, filepath.Dir(c.Socket)} {
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil || resolved != p {
			return nil, errors.New("sandbox: supervisor path missing or aliased")
		}
	}
	if err := trustedSupervisorPath(filepath.Dir(c.Socket), true); err != nil {
		return nil, err
	}
	if err := trustedSupervisorPath(c.WorkerBinary, false); err != nil {
		return nil, err
	}
	var st unix.Statfs_t
	if err := unix.Statfs(c.CgroupRoot, &st); err != nil || st.Type != unix.CGROUP2_SUPER_MAGIC {
		return nil, fmt.Errorf("%w: writable cgroup v2 required", ErrRunSupervisorUnsupported)
	}
	// An unrecognized surviving run is crash uncertainty; never silently adopt it.
	entries, err := os.ReadDir(c.CgroupRoot)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			return nil, errors.New("sandbox: preexisting supervisor cgroup requires physical teardown")
		}
	}
	return &RunSupervisor{config: c, boot: uuid.New()}, nil
}

func insideRoot(root, path string) bool { return path == root || strings.HasPrefix(path, root+"/") }
func trustedSupervisorPath(path string, directory bool) error {
	for p := path; ; p = filepath.Dir(p) {
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		raw, ok := st.Sys().(*syscall.Stat_t)
		if !ok || raw.Uid != 0 || st.Mode()&0022 != 0 || st.Mode()&os.ModeSymlink != 0 {
			return errors.New("sandbox: supervisor path must be root owned and not group/world writable")
		}
		if p == path && directory && (!st.IsDir() || st.Mode().Perm()&0077 != 0) {
			return errors.New("sandbox: supervisor socket directory must be private")
		}
		if p == "/" {
			break
		}
	}
	return nil
}
func (s *RunSupervisor) BootID() uuid.UUID { return s.boot }
func (s *RunSupervisor) validate(req RunSupervisorRequest) error {
	if req.BootID != s.boot {
		return errors.New("sandbox: stale supervisor boot")
	}
	if err := req.Token.Validate(); err != nil {
		return err
	}
	if req.Token.Incarnation != s.config.Incarnation {
		return errors.New("sandbox: wrong physical incarnation")
	}
	return nil
}
func (s *RunSupervisor) exact(req RunSupervisorRequest) error {
	if err := s.validate(req); err != nil {
		return err
	}
	if s.run == nil || s.run.token != req.Token {
		return errors.New("sandbox: stale run token")
	}
	return nil
}
func (s *RunSupervisor) Open(req RunSupervisorRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.validate(req); err != nil {
		return err
	}
	if s.run != nil {
		return errors.New("sandbox: run already admitted")
	}
	if s.previous.Epoch != 0 && (req.Token.Owner != s.previous.Owner || req.Token.Recipe != s.previous.Recipe || req.Token.Epoch <= s.previous.Epoch) {
		return errors.New("sandbox: incompatible or stale successor")
	}
	p := filepath.Join(s.config.CgroupRoot, strconv.FormatUint(uint64(req.Token.Epoch), 10))
	if err := os.Mkdir(p, 0700); err != nil {
		return fmt.Errorf("%w: create run cgroup: %v", ErrRunSupervisorUnsupported, err)
	}
	fd, err := os.Open(p)
	if err != nil {
		return err
	}
	if _, err = os.Stat(filepath.Join(p, "cgroup.kill")); err != nil {
		fd.Close()
		os.Remove(p)
		return fmt.Errorf("%w: cgroup.kill required", ErrRunSupervisorUnsupported)
	}
	grant, err := s.stageGrant(req)
	if err != nil {
		fd.Close()
		os.Remove(p)
		return err
	}
	s.run = &supervisorRun{token: req.Token, path: p, fd: fd, workers: make(map[*exec.Cmd]chan struct{}), grant: grant, authorities: append([]string(nil), req.AuthorityIDs...)}
	s.previous = req.Token
	return nil
}
func (s *RunSupervisor) Seal(req RunSupervisorRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.exact(req); err != nil {
		return err
	}
	s.run.sealed = true
	return nil
}
func (s *RunSupervisor) TerminateAndVerifyEmpty(ctx context.Context, req RunSupervisorRequest) error {
	_, err := s.TerminateAndRevoke(ctx, req)
	return err
}
func (s *RunSupervisor) TerminateAndRevoke(ctx context.Context, req RunSupervisorRequest) (*RunSupervisorRevocationReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.exact(req); err != nil {
		return nil, err
	}
	r := s.run
	r.sealed = true
	if err := os.WriteFile(filepath.Join(r.path, "cgroup.kill"), []byte("1"), 0600); err != nil {
		return nil, err
	}
	for _, done := range r.workers {
		select {
		case <-done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		b, err := os.ReadFile(filepath.Join(r.path, "cgroup.events"))
		if err != nil {
			return nil, err
		}
		if cgroupEmpty(b) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
	if len(r.authorities) > 0 {
		if err := s.config.RevokeAuthorities(ctx, r.token, r.authorities); err != nil {
			return nil, err
		}
	}
	if err := unix.Unmount(r.grant, 0); err != nil {
		return nil, err
	}
	if err := os.Remove(r.grant); err != nil {
		return nil, err
	}
	r.grant = ""
	if err := r.fd.Close(); err != nil {
		return nil, err
	}
	if err := os.Remove(r.path); err != nil {
		return nil, err
	}
	s.run = nil
	return &RunSupervisorRevocationReceipt{BootID: s.boot, Token: req.Token, ProcessesJoined: true, EphemeralGrantRemoved: true, ScopedAuthoritiesRevoked: true}, nil
}
func cgroupEmpty(b []byte) bool {
	for _, line := range strings.Split(string(b), "\n") {
		if line == "populated 0" {
			return true
		}
	}
	return false
}

// Credentials are declared at Open, never stored in the reusable overlay. The
// staging mount lives in the outer private socket directory and is bind-mounted
// read-only in each isolated worker. A new epoch receives a different mount.
type supervisorWorkerPayload struct {
	Root       string
	UID, GID   uint32
	Argv, Env  []string
	Workdir    string
	TTY        bool
	Rows, Cols uint16
	Grant      string
}

func (s *RunSupervisor) stageGrant(req RunSupervisorRequest) (string, error) {
	if len(req.AuthorityIDs) > 0 && s.config.RevokeAuthorities == nil {
		return "", errors.New("sandbox: scoped authority revoker required")
	}
	total := 0
	for name, data := range req.SecretFiles {
		if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, "/\\\x00") {
			return "", errors.New("sandbox: secret name must be a single filename")
		}
		total += len(data)
		if total > 4<<20 {
			return "", errors.New("sandbox: grant too large")
		}
	}
	grant, err := os.MkdirTemp(filepath.Dir(s.config.Socket), "grant-")
	if err != nil {
		return "", err
	}
	mounted := false
	success := false
	defer func() {
		if !success {
			if mounted {
				_ = unix.Unmount(grant, 0)
			}
			_ = os.Remove(grant)
		}
	}()
	if err = unix.Mount("tmpfs", grant, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "size=8m,mode=0700"); err != nil {
		return "", fmt.Errorf("%w: grant tmpfs: %v", ErrRunSupervisorUnsupported, err)
	}
	mounted = true
	if err = os.Chown(grant, int(s.config.UID), int(s.config.GID)); err != nil {
		return "", err
	}
	for name, data := range req.SecretFiles {
		path := filepath.Join(grant, name)
		if err = os.WriteFile(path, data, 0400); err != nil {
			return "", err
		}
		if err = os.Chown(path, int(s.config.UID), int(s.config.GID)); err != nil {
			return "", err
		}
	}
	success = true
	return grant, nil
}

func supervisorPTY(rows, cols uint16) (*os.File, *os.File, error) {
	if rows == 0 || cols == 0 {
		return nil, nil, errors.New("sandbox: nonzero PTY size required")
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (*os.File, *os.File, error) { master.Close(); return nil, nil, err }
	if err = unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		return fail(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		return fail(err)
	}
	slave, err := os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return fail(err)
	}
	if err = unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols}); err != nil {
		slave.Close()
		return fail(err)
	}
	return master, slave, nil
}

// Launch starts a trusted namespace worker atomically attached by clone3 to
// the run cgroup. No fallback to post-start migration or process groups exists.
// It returns the direct command result; the namespace worker stays (reaping)
// while detached descendants run inside the same run cgroup, and exits once
// its PID namespace is empty. Nothing joins that namespace afterwards.
func (s *RunSupervisor) Launch(ctx context.Context, req RunSupervisorRequest, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return s.launch(ctx, req, stdin, stdout, stderr, nil)
}
func (s *RunSupervisor) launch(ctx context.Context, req RunSupervisorRequest, stdin io.Reader, stdout, stderr io.Writer, resize <-chan RunSupervisorFrame) (int, error) {
	pumpCtx, stopPumps := context.WithCancel(ctx)
	defer stopPumps()
	var closeInput func() error
	if owned, ok := stdin.(RunSupervisorOwnedInput); ok {
		closeInput = owned.Close
	}
	stdin, inputErr := RunSupervisorInput(pumpCtx, stdin)
	if inputErr != nil {
		return -1, inputErr
	}
	s.mu.Lock()
	if err := s.exact(req); err != nil {
		s.mu.Unlock()
		return -1, err
	}
	r := s.run
	if r.sealed {
		s.mu.Unlock()
		return -1, errors.New("sandbox: run sealed")
	}
	if req.TTY && (req.Rows == 0 || req.Cols == 0) {
		s.mu.Unlock()
		return -1, errors.New("sandbox: nonzero PTY size required")
	}
	if len(req.Argv) == 0 || !filepath.IsAbs(req.Argv[0]) {
		s.mu.Unlock()
		return -1, errors.New("sandbox: absolute command required")
	}
	if req.Workdir == "" {
		req.Workdir = "/"
	}
	if !filepath.IsAbs(req.Workdir) {
		s.mu.Unlock()
		return -1, errors.New("sandbox: absolute workdir required")
	}
	statusRead, statusWrite, err := os.Pipe()
	if err != nil {
		s.mu.Unlock()
		return -1, err
	}
	// The worker receives execution data, never boot/run identity or socket path.
	payloadRead, payloadWrite, err := os.Pipe()
	if err != nil {
		statusRead.Close()
		statusWrite.Close()
		s.mu.Unlock()
		return -1, err
	}
	workerPayload := supervisorWorkerPayload{Root: s.config.RootFS, UID: s.config.UID, GID: s.config.GID, Argv: req.Argv, Env: req.Env, Workdir: req.Workdir, TTY: req.TTY, Rows: req.Rows, Cols: req.Cols, Grant: r.grant}
	payload, err := json.Marshal(workerPayload)
	if err != nil {
		s.mu.Unlock()
		return -1, err
	}
	cmd := exec.Command(s.config.WorkerBinary, "run-supervisor", runSupervisorWorker)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	// Give exec a real file for stdin, avoiding Wait waiting on an input-copy
	// goroutine after cgroup.kill. Closing the reader makes a blocked writer fail.
	inputRead, inputWrite, err := os.Pipe()
	if err != nil {
		s.mu.Unlock()
		return -1, err
	}
	cmd.Stdin = inputRead
	outputRead, outputWrite, err := os.Pipe()
	if err != nil {
		s.mu.Unlock()
		return -1, err
	}
	errorRead, errorWrite, err := os.Pipe()
	if err != nil {
		s.mu.Unlock()
		return -1, err
	}
	controlRead, controlWrite, err := os.Pipe()
	if err != nil {
		s.mu.Unlock()
		return -1, err
	}
	cmd.Stdout = outputWrite
	cmd.Stderr = errorWrite
	cmd.ExtraFiles = []*os.File{payloadRead, statusWrite, controlRead}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWIPC | unix.CLONE_NEWUTS, UseCgroupFD: true, CgroupFD: int(r.fd.Fd()), Pdeathsig: syscall.SIGKILL}
	err = cmd.Start()
	outputWrite.Close()
	errorWrite.Close()
	controlRead.Close()
	payloadRead.Close()
	statusWrite.Close()
	inputRead.Close()
	if err != nil {
		inputWrite.Close()
		outputRead.Close()
		errorRead.Close()
		controlWrite.Close()
		payloadWrite.Close()
		statusRead.Close()
		s.mu.Unlock()
		return -1, fmt.Errorf("%w: isolated clone: %v", ErrRunSupervisorUnsupported, err)
	}
	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		defer inputWrite.Close()
		if stdin != nil {
			_, _ = io.Copy(inputWrite, stdin)
		}
	}()
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); defer outputRead.Close(); _, _ = io.Copy(stdout, outputRead) }()
		go func() { defer wg.Done(); defer errorRead.Close(); _, _ = io.Copy(stderr, errorRead) }()
		wg.Wait()
	}()
	controlDone := make(chan struct{})
	go func() {
		defer close(controlDone)
		defer controlWrite.Close()
		enc := json.NewEncoder(controlWrite)
		for {
			select {
			case f, ok := <-resize:
				if !ok {
					return
				}
				if enc.Encode(f) != nil {
					return
				}
			case <-pumpCtx.Done():
				return
			case <-outputDone:
				return
			}
		}
	}()
	done := make(chan struct{})
	payloadDone := make(chan struct{})
	r.workers[cmd] = done
	go func() {
		_ = cmd.Wait()
		inputWrite.Close()
		controlWrite.Close()
		<-inputDone
		<-controlDone
		<-payloadDone
		<-outputDone
		close(done)
	}()
	s.mu.Unlock()
	go func() { defer close(payloadDone); defer payloadWrite.Close(); _, _ = payloadWrite.Write(payload) }()
	statusDone := make(chan struct{})
	defer func() {
		stopPumps()
		if closeInput != nil {
			_ = closeInput()
		}
		inputWrite.Close()
		controlWrite.Close()
		payloadWrite.Close()
		statusRead.Close()
		outputRead.Close()
		errorRead.Close()
		<-inputDone
		<-controlDone
		<-payloadDone
		<-statusDone
		<-outputDone
	}()
	result := make(chan struct {
		code int
		err  error
	}, 1)
	go func() {
		defer close(statusDone)
		var code int
		err := json.NewDecoder(statusRead).Decode(&code)
		result <- struct {
			code int
			err  error
		}{code, err}
	}()
	select {
	case v := <-result:
		select {
		case <-outputDone:
			return v.code, v.err
		case <-ctx.Done():
			return -1, ctx.Err()
		}
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

// RunSupervisorWorker is a private re-exec entry point. It executes only after
// pre-exec cgroup attachment, and never runs workload code with outer authority.
func RunSupervisorWorker() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if os.Getpid() != 1 || os.Geteuid() != 0 {
		return errors.New("sandbox: worker requires isolated PID namespace")
	}
	payloadFile := os.NewFile(3, "payload")
	status := os.NewFile(4, "status")
	var p supervisorWorkerPayload
	if err := json.NewDecoder(io.LimitReader(payloadFile, 4<<20)).Decode(&p); err != nil {
		return err
	}
	payloadFile.Close()
	if p.UID == 0 || p.GID == 0 || len(p.Argv) == 0 {
		return errors.New("sandbox: invalid isolated worker")
	}
	// Make inherited mounts private, then replace host proc/cgroup/sys views.
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return err
	}
	if err := rejectAuthorityMounts(p.Root); err != nil {
		return err
	}
	runTarget := filepath.Join(p.Root, "run")
	if st, err := os.Lstat(runTarget); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("sandbox: unsafe run mount target")
	}
	if err := unix.Mount("tmpfs", runTarget, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "size=1m,mode=0755"); err != nil {
		return err
	}
	grantTarget := filepath.Join(runTarget, "astonish-grant")
	if err := os.Mkdir(grantTarget, 0700); err != nil {
		return err
	}
	if err := unix.Mount(p.Grant, grantTarget, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	if err := unix.Mount("", grantTarget, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return err
	}
	if err := unix.Chroot(p.Root); err != nil {
		return err
	}
	if err := unix.Chdir("/"); err != nil {
		return err
	}
	// Refuse symlink mount targets and absent directories; no permissive fallback.
	for _, dir := range []string{"/proc", "/sys", "/dev"} {
		st, err := os.Lstat(dir)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return errors.New("sandbox: unsafe namespace mount target")
		}
	}
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return err
	}
	if err := unix.Mount("tmpfs", "/sys", "tmpfs", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "size=4096,mode=0555"); err != nil {
		return err
	}
	// Hide inherited devices, preventing block-device and host memory access.
	if err := unix.Mount("tmpfs", "/dev", "tmpfs", unix.MS_NOSUID|unix.MS_NOEXEC, "size=1m,mode=0755"); err != nil {
		return err
	}
	for _, d := range []struct {
		name         string
		major, minor uint32
	}{{"null", 1, 3}, {"zero", 1, 5}, {"random", 1, 8}, {"urandom", 1, 9}, {"tty", 5, 0}} {
		if err := unix.Mknod("/dev/"+d.name, unix.S_IFCHR|0666, int(unix.Mkdev(d.major, d.minor))); err != nil {
			return err
		}
		if err := unix.Chmod("/dev/"+d.name, 0666); err != nil {
			return err
		}
	}
	if err := os.Mkdir("/dev/pts", 0755); err != nil {
		return err
	}
	if err := unix.Mount("devpts", "/dev/pts", "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "newinstance,ptmxmode=0666,mode=0620,gid="+strconv.FormatUint(uint64(p.GID), 10)); err != nil {
		return err
	}
	if err := os.Symlink("pts/ptmx", "/dev/ptmx"); err != nil {
		return err
	}
	// Parent Go worker remains trusted PID1. User process is re-executed through
	// this entry point with credentials dropped by the kernel, not a Go thread.
	user := exec.Command("/proc/self/exe", "run-supervisor", "exec-worker")
	user.Env = []string{}
	user.Stdin = os.Stdin
	user.Stdout = os.Stdout
	user.Stderr = os.Stderr
	var master, slave *os.File
	var ttyDone chan struct{}
	if p.TTY {
		var err error
		master, slave, err = supervisorPTY(p.Rows, p.Cols)
		if err != nil {
			return err
		}
		defer master.Close()
		defer slave.Close()
		user.Stdin = slave
		user.Stdout = slave
		user.Stderr = slave
		ttyDone = make(chan struct{})
	}
	read, write, err := os.Pipe()
	if err != nil {
		return err
	}
	user.ExtraFiles = []*os.File{read}
	user.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: p.UID, Gid: p.GID, NoSetGroups: false}, Pdeathsig: syscall.SIGKILL}
	if p.TTY {
		user.SysProcAttr.Setsid = true
		user.SysProcAttr.Setctty = true
		user.SysProcAttr.Ctty = 0
	}
	// no-new-privileges is inherited across clone/exec. Drop bounding set before
	// user exec; setuid and file capabilities cannot restore workload authority.
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	for cap := 0; cap <= unix.CAP_LAST_CAP; cap++ {
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(cap), 0, 0, 0); err != nil {
			return err
		}
	}
	// Filter before the credential-dropping exec, not only in exec-worker:
	// a dynamic loader inside the writable rootfs is already untrusted code.
	// Its earliest instruction must inherit the namespace/kernel deny policy.
	if err := installWorkloadSeccomp(); err != nil {
		return err
	}
	if err := user.Start(); err != nil {
		read.Close()
		write.Close()
		return err
	}
	read.Close()
	ttyCtx, stopTTY := context.WithCancel(context.Background())
	var ttyPumps sync.WaitGroup
	defer func() {
		stopTTY()
		if master != nil {
			master.Close()
		}
		ttyPumps.Wait()
	}()
	if p.TTY {
		slave.Close()
		ttyPumps.Add(3)
		go func() {
			defer ttyPumps.Done()
			_, _ = io.Copy(master, supervisorFDInput{ctx: ttyCtx, file: os.Stdin, fd: int(os.Stdin.Fd())})
		}()
		go func() { defer ttyPumps.Done(); defer close(ttyDone); _, _ = io.Copy(os.Stdout, master) }()
		go func() {
			defer ttyPumps.Done()
			control := os.NewFile(5, "resize")
			defer control.Close()
			dec := json.NewDecoder(supervisorFDInput{ctx: ttyCtx, file: control, fd: int(control.Fd())})
			for {
				var f RunSupervisorFrame
				if dec.Decode(&f) != nil {
					return
				}
				if f.Type != RunSupervisorFrameResize || f.Rows == 0 || f.Cols == 0 {
					return
				}
				_ = unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: f.Rows, Col: f.Cols})
			}
		}()
	}
	b, _ := json.Marshal(p)
	_, err = write.Write(b)
	write.Close()
	if err != nil {
		return err
	}
	err = user.Wait()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else {
			code = 125
		}
	}
	if p.TTY {
		<-ttyDone
		stopTTY()
		master.Close()
		ttyPumps.Wait()
	}
	os.Stdout.Close()
	os.Stderr.Close()
	if code < 0 {
		if ws, ok := user.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
	}
	if err := json.NewEncoder(status).Encode(code); err != nil {
		return err
	}
	status.Close()
	// Keep the PID namespace alive while detached descendants (background
	// processes) run in it, reaping them; exit once none is left. A worker
	// that stayed after its namespace emptied held ~8 tasks against the
	// container's pids limit per tool call, exhausting it in long turns.
	// cgroup.kill still kills PID1 and everything left on termination.
	return reapNamespace(func() error {
		var ws unix.WaitStatus
		_, err := unix.Wait4(-1, &ws, 0, nil)
		return err
	})
}

// reapNamespace reaps children until there are none (ECHILD), then returns.
// In a PID namespace whose PID1 is the caller, ECHILD means the namespace
// holds no other process, so nothing can be orphaned into it later.
func reapNamespace(wait4 func() error) error {
	for {
		switch err := wait4(); err {
		case nil, unix.EINTR:
		case unix.ECHILD:
			return nil
		default:
			return err
		}
	}
}

// RunSupervisorExecWorker executes untrusted argv only with zero capabilities
// and inherited no-new-privileges. It has no outer descriptors or token.
func RunSupervisorExecWorker() error {
	if os.Geteuid() == 0 {
		return errors.New("sandbox: privileged exec worker")
	}
	var caps unix.CapUserData
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	// v3 needs two words; inspect both, including capabilities above bit 31.
	data := [2]unix.CapUserData{caps, caps}
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return err
	}
	for _, v := range data {
		if v.Effective != 0 || v.Permitted != 0 || v.Inheritable != 0 {
			return errors.New("sandbox: residual workload capabilities")
		}
	}
	nnp, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0, 0)
	if errno != 0 || nnp != 1 {
		return errors.New("sandbox: no-new-privileges missing")
	}
	f := os.NewFile(3, "execution")
	var p supervisorWorkerPayload
	if err := json.NewDecoder(io.LimitReader(f, 4<<20)).Decode(&p); err != nil {
		return err
	}
	f.Close()
	if err := unix.Chdir(p.Workdir); err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := installWorkloadSeccomp(); err != nil {
		return err
	}
	return syscall.Exec(p.Argv[0], p.Argv, p.Env)
}

// Reject inherited kernel authority mounted at noncanonical paths. Canonical
// /proc, /sys and /dev are replaced before credentials are dropped.
func rejectAuthorityMounts(root string) error {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	return validateAuthorityMounts(root, string(b))
}

func validateAuthorityMounts(root, evidence string) error {
	for _, line := range strings.Split(evidence, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 7 {
			return errors.New("sandbox: malformed mount evidence")
		}
		// mountinfo encodes whitespace and backslashes as \ooo. Decode the
		// mountpoint before comparing it with root so an encoded name cannot hide
		// an authority mount. The root field (fields[3]) is the source path within
		// its filesystem (e.g. a host bind source with a space) and grants no
		// authority by itself, so it is not a reason to reject.
		mountpoint, ok := decodeMountinfoPath(fields[4])
		if !ok {
			return errors.New("sandbox: escaped mount path cannot be certified")
		}
		if !insideRoot(root, mountpoint) {
			continue
		}
		split := strings.Index(line, " - ")
		if split < 0 {
			return errors.New("sandbox: malformed mount evidence")
		}
		fs := strings.Fields(line[split+3:])
		if len(fs) == 0 {
			return errors.New("sandbox: missing mount filesystem")
		}
		rel := strings.TrimPrefix(mountpoint, root)
		switch fs[0] {
		case "proc":
			if rel != "/proc" && !insideRoot("/proc", rel) {
				return errors.New("sandbox: noncanonical proc authority")
			}
		case "devtmpfs", "devpts":
			if rel != "/dev" && !insideRoot("/dev", rel) {
				return errors.New("sandbox: noncanonical device authority")
			}
		case "cgroup", "cgroup2", "sysfs", "securityfs", "debugfs", "tracefs", "bpf":
			if rel != "/sys" && !insideRoot("/sys", rel) {
				return errors.New("sandbox: noncanonical kernel authority")
			}
		}
	}
	return nil
}

// decodeMountinfoPath reverses the kernel's \ooo octal escaping. Any other use
// of a backslash is malformed and cannot be certified.
func decodeMountinfoPath(s string) (string, bool) {
	if !strings.Contains(s, "\\") {
		return s, true
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		if i+3 >= len(s) {
			return "", false
		}
		v := 0
		for _, c := range s[i+1 : i+4] {
			if c < '0' || c > '7' {
				return "", false
			}
			v = v*8 + int(c-'0')
		}
		if v > 0xff {
			return "", false
		}
		b.WriteByte(byte(v))
		i += 3
	}
	return b.String(), true
}

// Deny acquiring namespace/cgroup/kernel authority even on hosts permitting
// unprivileged user namespaces. TSYNC applies the filter to all Go threads.
// clone3 returns ENOSYS so libc may use ordinary clone; clone namespace flags
// are denied. The filter also rejects alternate syscall ABIs.
func installWorkloadSeccomp() error {
	arch := uint32(0)
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		return ErrRunSupervisorUnsupported
	}
	stmt := func(code uint16, k uint32) unix.SockFilter { return unix.SockFilter{Code: code, K: k} }
	jump := func(k uint32, jt, jf uint8) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: k, Jt: jt, Jf: jf}
	}
	filter := []unix.SockFilter{stmt(unix.BPF_LD|unix.BPF_W|unix.BPF_ABS, 4), jump(arch, 1, 0), stmt(unix.BPF_RET|unix.BPF_K, unix.SECCOMP_RET_KILL_PROCESS), stmt(unix.BPF_LD|unix.BPF_W|unix.BPF_ABS, 0)}
	if runtime.GOARCH == "amd64" {
		filter = append(filter, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, K: 0x40000000, Jt: 0, Jf: 1}, stmt(unix.BPF_RET|unix.BPF_K, unix.SECCOMP_RET_KILL_PROCESS))
	}
	for _, nr := range []uint32{unix.SYS_UNSHARE, unix.SYS_SETNS, unix.SYS_MOUNT, unix.SYS_UMOUNT2, unix.SYS_PIVOT_ROOT, unix.SYS_CHROOT, unix.SYS_PTRACE, unix.SYS_PROCESS_VM_WRITEV, unix.SYS_PROCESS_VM_READV, unix.SYS_BPF, unix.SYS_OPEN_BY_HANDLE_AT, unix.SYS_KEXEC_LOAD, unix.SYS_INIT_MODULE, unix.SYS_FINIT_MODULE, unix.SYS_DELETE_MODULE, unix.SYS_REBOOT, unix.SYS_IO_URING_SETUP} {
		filter = append(filter, jump(nr, 0, 1), stmt(unix.BPF_RET|unix.BPF_K, unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM)))
	}
	filter = append(filter, jump(unix.SYS_CLONE3, 0, 1), stmt(unix.BPF_RET|unix.BPF_K, unix.SECCOMP_RET_ERRNO|uint32(unix.ENOSYS)))
	namespaceFlags := uint32(unix.CLONE_NEWUSER | unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWNET | unix.CLONE_NEWIPC | unix.CLONE_NEWUTS | unix.CLONE_NEWCGROUP)
	filter = append(filter, jump(unix.SYS_CLONE, 0, 3), stmt(unix.BPF_LD|unix.BPF_W|unix.BPF_ABS, 16), unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, K: namespaceFlags, Jt: 0, Jf: 1}, stmt(unix.BPF_RET|unix.BPF_K, unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM)), stmt(unix.BPF_RET|unix.BPF_K, unix.SECCOMP_RET_ALLOW))
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	result, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&prog))) // #nosec G103 -- seccomp(2) requires the filter program address.
	runtime.KeepAlive(filter)
	if errno != 0 {
		return errno
	}
	// TSYNC reports the TID of an unsynchronizable thread as a positive return
	// value, not errno. Never exec unless every thread has the filter.
	if result != 0 {
		return errors.New("sandbox: seccomp thread synchronization failed")
	}
	return nil
}

func (s *RunSupervisor) Serve(ctx context.Context) error {
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: s.config.Socket, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	defer os.Remove(s.config.Socket)
	if err := os.Chmod(s.config.Socket, 0600); err != nil {
		return err
	}
	serveCtx, cancel := context.WithCancel(ctx)
	var connections sync.WaitGroup
	watchDone := make(chan struct{})
	go func() { defer close(watchDone); <-serveCtx.Done(); listener.Close() }()
	defer func() { cancel(); listener.Close(); <-watchDone; connections.Wait() }()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		connections.Add(1)
		go func() { defer connections.Done(); s.serveConnection(serveCtx, conn) }()
	}
}
func outerRootPeer(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	allowed := false
	err = raw.Control(func(fd uintptr) {
		cred, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		allowed = e == nil && cred.Uid == 0
	})
	return err == nil && allowed
}
func (s *RunSupervisor) serveConnection(ctx context.Context, c *net.UnixConn) {
	defer c.Close()
	watchDone := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(watchDone); c.Close() })
	defer func() {
		if !stop() {
			<-watchDone
		}
	}()
	if !outerRootPeer(c) {
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	dec := json.NewDecoder(bufio.NewReader(c))
	var req RunSupervisorRequest
	if err := dec.Decode(&req); err != nil {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	var writeMu sync.Mutex
	send := func(f RunSupervisorFrame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return json.NewEncoder(c).Encode(f)
	}
	var err error
	switch req.Operation {
	case RunSupervisorHello:
		_ = send(RunSupervisorFrame{Type: RunSupervisorFrameOK, BootID: s.boot})
		return
	case RunSupervisorOpen:
		err = s.Open(req)
	case RunSupervisorSeal:
		err = s.Seal(req)
	case RunSupervisorTerminate:
		timeout, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		var receipt *RunSupervisorRevocationReceipt
		receipt, err = s.TerminateAndRevoke(timeout, req)
		if err == nil {
			_ = send(RunSupervisorFrame{Type: RunSupervisorFrameOK, BootID: s.boot, Receipt: receipt})
			return
		}
	case RunSupervisorServiceStart:
		err = s.StartService(ctx, req)
	case RunSupervisorServiceStop:
		timeout, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		err = s.StopService(timeout, req)
	case RunSupervisorServiceStatus:
		var state SessionServiceState
		state, err = s.ServiceStatus(req)
		if err == nil {
			_ = send(RunSupervisorFrame{Type: RunSupervisorFrameOK, BootID: s.boot, ServiceState: string(state)})
			return
		}
	case RunSupervisorLaunch:
		inR, inW := io.Pipe()
		defer inR.Close()
		defer inW.Close()
		resize := make(chan RunSupervisorFrame, 8)
		inputDone := make(chan struct{})
		stopInput := func() {
			_ = c.SetReadDeadline(time.Now())
			_ = inR.Close()
			_ = inW.Close()
			<-inputDone
		}
		defer stopInput()
		go func() {
			defer close(inputDone)
			defer close(resize)
			defer inW.Close()
			for {
				var f RunSupervisorFrame
				if dec.Decode(&f) != nil {
					return
				}
				if f.Type == RunSupervisorFrameResize {
					if !req.TTY || f.Rows == 0 || f.Cols == 0 {
						return
					}
					select {
					case resize <- f:
					default:
					}
					continue
				}
				if f.Type == RunSupervisorFrameEOF {
					return
				}
				if f.Type != RunSupervisorFrameStdin {
					return
				}
				if _, e := inW.Write(f.Data); e != nil {
					return
				}
			}
		}()
		launchCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		out := supervisorOutput{kind: RunSupervisorFrameStdout, send: send, cancel: cancel}
		stderr := supervisorOutput{kind: RunSupervisorFrameStderr, send: send, cancel: cancel}
		code, e := s.launch(launchCtx, req, RunSupervisorOwnedInput{supervisorReadCloser{Reader: inR, close: func() error { stopInput(); return nil }}}, out, stderr, resize)
		stopInput()
		if e != nil {
			err = e
		} else {
			_ = send(RunSupervisorFrame{Type: RunSupervisorFrameExit, ExitCode: code})
			return
		}
	default:
		err = errors.New("sandbox: unknown supervisor operation")
	}
	if err != nil {
		_ = send(RunSupervisorFrame{Type: RunSupervisorFrameError, Error: err.Error()})
	} else {
		_ = send(RunSupervisorFrame{Type: RunSupervisorFrameOK, BootID: s.boot})
	}
}

type supervisorOutput struct {
	kind   RunSupervisorFrameType
	send   func(RunSupervisorFrame) error
	cancel context.CancelFunc
}

func (w supervisorOutput) Write(p []byte) (int, error) {
	err := w.send(RunSupervisorFrame{Type: w.kind, Data: p})
	if err != nil {
		w.cancel()
		return 0, err
	}
	return len(p), nil
}

// RunSupervisorContextReader explicitly guarantees that ReadContext returns when
// its context is cancelled. Implementors retain ownership of their reader and
// must not return while an internal asynchronous read is still running.
// RunSupervisorOwnedInput transfers cancellation ownership of ReadCloser. Close
// MUST promptly unblock Read and itself return; use only transports with that
// contract (for example io.PipeReader). Never wrap a borrowed arbitrary reader.
type supervisorReadCloser struct {
	io.Reader
	close func() error
}

func (r supervisorReadCloser) Close() error { return r.close() }

// RunSupervisorOwnedInput explicitly transfers input cleanup to the pump owner.
// Close must be idempotent, return promptly, and unblock any concurrent Read.
// Cleanup joins that read before publishing a result; an arbitrary ReadCloser
// without this wrapper remains caller-owned and is not implicitly closed.
type RunSupervisorOwnedInput struct{ io.ReadCloser }

func (r RunSupervisorOwnedInput) ReadContext(ctx context.Context, p []byte) (int, error) {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(done); _ = r.Close() })
	defer func() {
		if !stop() {
			<-done
		}
	}()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return r.Read(p)
}

// RunSupervisorContextReader must return promptly when its context is canceled.
// The supervisor joins each ReadContext call and never closes caller-owned input.
type RunSupervisorContextReader interface {
	ReadContext(context.Context, []byte) (int, error)
}

// RunSupervisorInput accepts native descriptors (sole-reader ownership for the
// duration of the call), finite in-memory input, or explicitly cancellable input.
// Arbitrary io.ReadClosers are not owned by this API and are never closed.
func RunSupervisorInput(ctx context.Context, in io.Reader) (io.Reader, error) {
	if in == nil {
		return bytes.NewReader(nil), nil
	}
	if r, ok := in.(RunSupervisorContextReader); ok {
		return supervisorContextInput{ctx: ctx, reader: r}, nil
	}
	switch r := in.(type) {
	case *bytes.Buffer, *bytes.Reader, *strings.Reader:
		return in, nil
	case *os.File:
		return supervisorFDInput{ctx: ctx, file: r, fd: int(r.Fd())}, nil
	default:
		return nil, errors.New("sandbox: cancellable input required (native fd, memory buffer, or ReadContext)")
	}
}

type supervisorContextInput struct {
	ctx    context.Context
	reader RunSupervisorContextReader
}

func (r supervisorContextInput) Read(p []byte) (int, error) { return r.reader.ReadContext(r.ctx, p) }

type supervisorFDInput struct {
	ctx  context.Context
	file *os.File
	fd   int
}

func (r supervisorFDInput) Read(p []byte) (int, error) {
	for {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		fds := []unix.PollFd{{Fd: int32(r.fd), Events: unix.POLLIN}}
		_, err := unix.Poll(fds, 50)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if fds[0].Revents == 0 {
			continue
		}
		if fds[0].Revents&unix.POLLNVAL != 0 {
			return 0, os.ErrClosed
		}
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		n, err := unix.Read(r.fd, p)
		if err == unix.EINTR || err == unix.EAGAIN {
			continue
		}
		if n == 0 && err == nil {
			err = io.EOF
		}
		runtime.KeepAlive(r.file)
		return n, err
	}
}

// CallRunSupervisor supports buffered and streaming clients through the same
// framed protocol. Callers must supply explicit workload environment; the
// client's inherited environment and authorization identity are never forwarded.
func CallRunSupervisor(ctx context.Context, socket string, req RunSupervisorRequest, stdin io.Reader, stdout, stderr io.Writer) (RunSupervisorFrame, error) {
	frames := make(chan RunSupervisorFrame)
	inputCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var closeInput func() error
	if owned, ok := stdin.(RunSupervisorOwnedInput); ok {
		closeInput = owned.Close
	}
	inputDone := make(chan struct{})
	if req.Operation == RunSupervisorLaunch {
		var err error
		stdin, err = RunSupervisorInput(inputCtx, stdin)
		if err != nil {
			return RunSupervisorFrame{}, err
		}
		defer func() {
			cancel()
			if closeInput != nil {
				_ = closeInput()
			}
			<-inputDone
		}()
		go func() {
			defer close(inputDone)
			defer close(frames)
			if stdin != nil {
				b := make([]byte, 32<<10)
				for {
					n, e := stdin.Read(b)
					if n > 0 {
						f := RunSupervisorFrame{Type: RunSupervisorFrameStdin, Data: append([]byte(nil), b[:n]...)}
						select {
						case frames <- f:
						case <-inputCtx.Done():
							return
						}
					}
					if e != nil {
						break
					}
				}
			}
			select {
			case frames <- RunSupervisorFrame{Type: RunSupervisorFrameEOF}:
			case <-inputCtx.Done():
			}
		}()
	} else {
		close(frames)
	}
	return CallRunSupervisorFrames(ctx, socket, req, frames, stdout, stderr)
}

// CallRunSupervisorFrames permits joined callers to own their input/resize pump.
// A result frame is delivered only after command stdout/stderr have drained.
func CallRunSupervisorFrames(ctx context.Context, socket string, req RunSupervisorRequest, input <-chan RunSupervisorFrame, stdout, stderr io.Writer) (RunSupervisorFrame, error) {
	var zero RunSupervisorFrame
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return zero, err
	}
	done := make(chan struct{})
	var pumps sync.WaitGroup
	defer func() { close(done); conn.Close(); pumps.Wait() }()
	pumps.Add(1)
	go func() {
		defer pumps.Done()
		select {
		case <-ctx.Done():
			conn.Close()
		case <-done:
		}
	}()
	enc := json.NewEncoder(conn)
	if err := enc.Encode(req); err != nil {
		return zero, err
	}
	if req.Operation == RunSupervisorLaunch {
		pumps.Add(1)
		go func() {
			defer pumps.Done()
			for {
				select {
				case f, ok := <-input:
					if !ok {
						return
					}
					if f.Type != RunSupervisorFrameStdin && f.Type != RunSupervisorFrameEOF && f.Type != RunSupervisorFrameResize {
						conn.Close()
						return
					}
					if enc.Encode(f) != nil {
						return
					}
				case <-done:
					return
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	dec := json.NewDecoder(conn)
	for {
		var f RunSupervisorFrame
		if err := dec.Decode(&f); err != nil {
			return zero, err
		}
		switch f.Type {
		case RunSupervisorFrameStdout:
			if stdout != nil {
				if _, err := stdout.Write(f.Data); err != nil {
					return zero, err
				}
			}
		case RunSupervisorFrameStderr:
			if stderr != nil {
				if _, err := stderr.Write(f.Data); err != nil {
					return zero, err
				}
			}
		case RunSupervisorFrameError:
			return f, errors.New(f.Error)
		case RunSupervisorFrameExit, RunSupervisorFrameOK:
			return f, nil
		default:
			return zero, errors.New("sandbox: invalid supervisor frame")
		}
	}
}
