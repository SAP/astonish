//go:build linux

package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func supervisorFixture() (*RunSupervisor, RunSupervisorRequest) {
	token := computeTokenFixture()
	s := &RunSupervisor{config: RunSupervisorConfig{Incarnation: token.Incarnation}, boot: uuid.New()}
	return s, RunSupervisorRequest{BootID: s.boot, Token: token}
}
func TestRunSupervisorExactToken(t *testing.T) {
	s, req := supervisorFixture()
	s.run = &supervisorRun{token: req.Token}
	mutations := []func(*RunSupervisorRequest){
		func(r *RunSupervisorRequest) { r.BootID = uuid.New() },
		func(r *RunSupervisorRequest) { r.Token.Epoch++ },
		func(r *RunSupervisorRequest) { r.Token.RunID = uuid.New() },
		func(r *RunSupervisorRequest) { r.Token.Owner.OwnerID = "another" },
		func(r *RunSupervisorRequest) { r.Token.Recipe = RecipeDigest(strings.Repeat("b", 64)) },
		func(r *RunSupervisorRequest) { r.Token.Incarnation = ComputeIncarnation(uuid.New()) },
	}
	for i, mutate := range mutations {
		stale := req
		mutate(&stale)
		if err := s.Seal(stale); err == nil {
			t.Fatalf("mutation %d admitted", i)
		}
		if s.run.sealed {
			t.Fatal("stale callback sealed successor")
		}
		if _, err := s.Launch(context.Background(), stale, nil, io.Discard, io.Discard); err == nil {
			t.Fatalf("mutation %d launched", i)
		}
		if err := s.TerminateAndVerifyEmpty(context.Background(), stale); err == nil {
			t.Fatalf("mutation %d terminated", i)
		}
	}
	if err := s.Seal(req); err != nil {
		t.Fatal(err)
	}
	if !s.run.sealed {
		t.Fatal("exact token not sealed")
	}
	if _, err := s.Launch(context.Background(), req, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("sealed run launched")
	}
}
func TestRunSupervisorEmptyEvidence(t *testing.T) {
	for _, s := range []string{"", "populated 1\n", "populated 00\n", "junk populated 0\n"} {
		if cgroupEmpty([]byte(s)) {
			t.Fatalf("accepted %q", s)
		}
	}
	if !cgroupEmpty([]byte("populated 0\nfrozen 0\n")) {
		t.Fatal("empty not recognized")
	}
}
func TestRunSupervisorNativeInputCancellationJoined(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	reader, err := RunSupervisorInput(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	started, done := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		_, err := reader.Read(make([]byte, 1))
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("native descriptor read not joined")
	}
	if _, err := w.Write([]byte("x")); err != nil {
		t.Fatalf("caller-owned fd closed: %v", err)
	}
	buf := make([]byte, 1)
	if _, err := r.Read(buf); err != nil || string(buf) != "x" {
		t.Fatalf("caller input unusable: %q %v", buf, err)
	}
}

func TestRunSupervisorCallInputJoined(t *testing.T) {
	for _, mode := range []string{"exit", "cancel", "write-error"} {
		t.Run(mode, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "input.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			inputStarted := make(chan struct{})
			serverDone := make(chan struct{})
			go func() {
				defer close(serverDone)
				c, e := listener.Accept()
				if e != nil {
					return
				}
				defer c.Close()
				var req RunSupervisorRequest
				if json.NewDecoder(c).Decode(&req) != nil {
					return
				}
				<-inputStarted
				if mode == "cancel" {
					cancel()
					return
				}
				enc := json.NewEncoder(c)
				if mode == "write-error" {
					_ = enc.Encode(RunSupervisorFrame{Type: RunSupervisorFrameStdout, Data: []byte("output")})
				}
				_ = enc.Encode(RunSupervisorFrame{Type: RunSupervisorFrameExit, ExitCode: 37})
			}()
			r, w := io.Pipe()
			defer w.Close()
			input := &supervisorJoinedInput{PipeReader: r, started: inputStarted, done: make(chan struct{})}
			writer := io.Writer(io.Discard)
			if mode == "write-error" {
				writer = supervisorFailWriter{}
			}
			frame, err := CallRunSupervisor(ctx, socket, RunSupervisorRequest{Operation: RunSupervisorLaunch}, RunSupervisorOwnedInput{input}, writer, io.Discard)
			if mode == "exit" && (err != nil || frame.ExitCode != 37) {
				t.Fatalf("%+v %v", frame, err)
			}
			if mode != "exit" && err == nil {
				t.Fatal("failure lost")
			}
			select {
			case <-input.done:
			default:
				t.Fatal("input read not joined")
			}
			<-serverDone
		})
	}
}

type supervisorJoinedInput struct {
	*io.PipeReader
	started chan struct{}
	done    chan struct{}
}

func (r *supervisorJoinedInput) Read(p []byte) (int, error) {
	close(r.started)
	defer close(r.done)
	return r.PipeReader.Read(p)
}

type supervisorFailWriter struct{}

func (supervisorFailWriter) Write([]byte) (int, error) { return 0, errors.New("output failed") }

func TestRunSupervisorRejectUnownedInput(t *testing.T) {
	input := &supervisorUnownedInput{}
	_, err := CallRunSupervisor(context.Background(), "/nonexistent/control.sock", RunSupervisorRequest{Operation: RunSupervisorLaunch}, input, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "cancellable input") {
		t.Fatalf("unowned blocking input was not rejected before launch: %v", err)
	}
	if input.read || input.closed {
		t.Fatal("caller-owned reader was touched")
	}
}

type supervisorUnownedInput struct{ read, closed bool }

func (r *supervisorUnownedInput) Read([]byte) (int, error) { r.read = true; return 0, io.EOF }
func (r *supervisorUnownedInput) Close() error             { r.closed = true; return nil }

func TestRunSupervisorRejectUnsafeConfig(t *testing.T) {
	s, req := supervisorFixture()
	c := RunSupervisorConfig{Socket: "/sandbox/rootfs/socket", RootFS: "/sandbox/rootfs", CgroupRoot: "/sys/fs/cgroup", WorkerBinary: "/usr/local/bin/astonish", Incarnation: req.Token.Incarnation, UID: 1000, GID: 1000}
	if _, err := NewRunSupervisor(c); err == nil {
		t.Fatal("overlay authority accepted")
	}
	c.UID = 0
	if _, err := NewRunSupervisor(c); !errors.Is(err, ErrRunSupervisorUnsupported) {
		t.Fatalf("root workload accepted: %v", err)
	}
	c.UID = 1000
	c.RootFS = "/"
	if _, err := NewRunSupervisor(c); err == nil {
		t.Fatal("outer root accepted")
	}
	if err := s.Open(RunSupervisorRequest{}); err == nil {
		t.Fatal("invalid token accepted")
	}
	if err := RunSupervisorWorker(); err == nil {
		t.Fatal("worker ran outside PID namespace")
	}
}
func TestRunSupervisorRootPeerAndFrames(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root peer authorization test")
	}
	s, req := supervisorFixture()
	s.run = &supervisorRun{token: req.Token}
	socket := filepath.Join(t.TempDir(), "control.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, e := l.AcceptUnix()
			if e != nil {
				return
			}
			go s.serveConnection(context.Background(), c)
		}
	}()
	frame, err := CallRunSupervisor(context.Background(), socket, RunSupervisorRequest{Operation: RunSupervisorHello}, nil, nil, nil)
	if err != nil || frame.BootID != s.boot {
		t.Fatalf("hello: %+v %v", frame, err)
	}
	req.Operation = RunSupervisorSeal
	if _, err := CallRunSupervisor(context.Background(), socket, req, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	req.Token.Epoch++
	if _, err := CallRunSupervisor(context.Background(), socket, req, nil, nil, nil); err == nil {
		t.Fatal("stale wire request accepted")
	}
}

func TestRunSupervisorAuthorityMountEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, path, fs string
		allow          bool
	}{
		{"canonical-proc", "/sandbox/rootfs/proc", "proc", true},
		{"canonical-cgroup", "/sandbox/rootfs/sys/fs/cgroup", "cgroup2", true},
		{"ordinary-workspace", "/sandbox/rootfs/workspace", "ext4", true},
		{"outer-cgroup", "/sys/fs/cgroup", "cgroup2", true},
		{"hidden-proc", "/sandbox/rootfs/workspace/host-proc", "proc", false},
		{"hidden-cgroup", "/sandbox/rootfs/workspace/cgroup", "cgroup2", false},
		{"hidden-sysfs", "/sandbox/rootfs/workspace/sys", "sysfs", false},
		{"hidden-device-tree", "/sandbox/rootfs/workspace/dev", "devtmpfs", false},
		{"escaped-path", `/sandbox/rootfs/workspace/host\040proc`, "proc", false},
		{"escaped-outer-bind", `/mnt/astonish\040layers`, "fuse.sshfs", true},
		{"escaped-ordinary-inside", `/sandbox/rootfs/workspace/my\040files`, "ext4", true},
		{"malformed-escape", `/sandbox/rootfs/workspace/bad\04`, "ext4", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateAuthorityMounts("/sandbox/rootfs", "10 1 0:1 / "+tc.path+" rw - "+tc.fs+" none rw\n")
			if (err == nil) != tc.allow {
				t.Fatalf("allow=%v: %v", tc.allow, err)
			}
		})
	}
	if validateAuthorityMounts("/sandbox/rootfs", "broken mount evidence") == nil {
		t.Fatal("malformed evidence accepted")
	}
}

// Install the irreversible filter in a disposable process, not the test runner.
func TestRunSupervisorSeccomp(t *testing.T) {
	if os.Getenv("ASTONISH_SECCOMP_HELPER") == "1" {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		if err := installWorkloadSeccomp(); err != nil {
			t.Fatal(err)
		}
		if err := unix.Unshare(unix.CLONE_NEWUSER); err != unix.EPERM {
			t.Fatalf("user namespace not denied: %v", err)
		}
		_, _, errno := unix.RawSyscall(unix.SYS_CLONE, uintptr(unix.CLONE_NEWUSER|unix.SIGCHLD), 0, 0)
		if errno != unix.EPERM {
			t.Fatalf("clone namespace not denied: %v", errno)
		}
		_, _, errno = unix.RawSyscall(unix.SYS_CLONE3, 0, 0, 0)
		if errno != unix.ENOSYS {
			t.Fatalf("clone3 fallback not enforced: %v", errno)
		}
		if output, err := exec.Command("/bin/sh", "-c", "printf ordinary-fork").CombinedOutput(); err != nil || string(output) != "ordinary-fork" {
			t.Fatalf("ordinary fork/exec broken: %q %v", output, err)
		}
		// Workspace downloads open files with openat2 RESOLVE_BENEATH and
		// refuse when it is unavailable: the workload filter must allow it.
		how := unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS}
		if fd, err := unix.Openat2(unix.AT_FDCWD, ".", &how); err != nil && err != unix.ENOSYS {
			t.Fatalf("openat2 denied under the workload filter: %v", err)
		} else if err == nil {
			unix.Close(fd)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunSupervisorSeccomp$", "-test.v")
	cmd.Env = append(os.Environ(), "ASTONISH_SECCOMP_HELPER=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seccomp helper: %s %v", output, err)
	}
}

// Opt-in live drill. Use an isolated privileged container with a delegated,
// writable cgroup v2 hierarchy and a fresh rootfs, not an existing session.
// Missing enforcement is a FAILURE when opted in, never a passing skip.
func TestRunSupervisorLiveContainment(t *testing.T) {
	if os.Getenv("ASTONISH_SUPERVISOR_LIVE") != "1" {
		t.Skip("opt-in isolated live containment drill")
	}
	root := os.Getenv("ASTONISH_SUPERVISOR_ROOTFS")
	binary := os.Getenv("ASTONISH_SUPERVISOR_BINARY")
	cgroup := os.Getenv("ASTONISH_SUPERVISOR_CGROUP")
	private := os.Getenv("ASTONISH_SUPERVISOR_PRIVATE")
	_, req := supervisorFixture()
	service, err := NewRunSupervisor(RunSupervisorConfig{Socket: filepath.Join(private, "control.sock"), RootFS: root, WorkerBinary: binary, CgroupRoot: cgroup, Incarnation: req.Token.Incarnation, UID: 1000, GID: 1000})
	if err != nil {
		t.Fatal(err)
	}
	req.BootID = service.BootID()
	if err := service.Open(req); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var out, stderr bytes.Buffer
	req.Argv = []string{"/bin/sh", "-c", `set -eu
[ "$(id -u)" = 1000 ]
[ ! -e /sys/fs/cgroup/cgroup.procs ]
[ ! -e /run/astonish-supervisor/control.sock ]
grep -q 'NoNewPrivs:[[:space:]]*1' /proc/self/status
grep -q 'CapEff:[[:space:]]*0000000000000000' /proc/self/status
if mount -t tmpfs tmpfs /sys 2>/dev/null; then exit 31; fi
if sh -c 'echo 0 > /sys/fs/cgroup/cgroup.procs' 2>/dev/null; then exit 32; fi
if kill -9 1 2>/dev/null; then exit 33; fi
if unshare -Ur true 2>/dev/null; then exit 34; fi
if [ -x /setuid-id ]; then [ "$(/setuid-id -u)" = 1000 ]; fi
setsid sh -c 'sh -c "sleep 300 >/dev/null 2>&1 &"' >/dev/null 2>&1
printf 'contained\n'
`}
	req.Env = []string{"PATH=/usr/bin:/bin"}
	req.Workdir = "/"
	code, err := service.Launch(ctx, req, nil, &out, &stderr)
	if err != nil || code != 0 || out.String() != "contained\n" {
		t.Fatalf("launch code=%d out=%q stderr=%q err=%v", code, out.String(), stderr.String(), err)
	}
	if err := service.Seal(req); err != nil {
		t.Fatal(err)
	}
	old := req
	if err := service.TerminateAndVerifyEmpty(ctx, req); err != nil {
		t.Fatal(err)
	}
	req.Token.Epoch++
	req.Token.RunID = uuid.New()
	if err := service.Open(req); err != nil {
		t.Fatal(err)
	}
	if err := service.TerminateAndVerifyEmpty(ctx, old); err == nil {
		t.Fatal("stale termination revoked successor")
	}
	if _, err := service.Launch(ctx, old, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("stale launch accepted")
	}
	if err := service.TerminateAndVerifyEmpty(ctx, req); err != nil {
		t.Fatal(err)
	}
}

func TestRunSupervisorGrantValidation(t *testing.T) {
	s, req := supervisorFixture()
	req.AuthorityIDs = []string{"scoped-token"}
	if _, err := s.stageGrant(req); err == nil {
		t.Fatal("missing scoped revoker admitted")
	}
	req.AuthorityIDs = nil
	for _, name := range []string{"", ".", "..", "../secret", "nested/secret", "bad\x00name"} {
		req.SecretFiles = map[string][]byte{name: []byte("credential")}
		if _, err := s.stageGrant(req); err == nil {
			t.Fatalf("unsafe filename %q", name)
		}
	}
	req.SecretFiles = map[string][]byte{"token": make([]byte, (4<<20)+1)}
	if _, err := s.stageGrant(req); err == nil {
		t.Fatal("oversize grant")
	}
}

func TestRunSupervisorJoinedFrameProtocol(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "stream.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	serverDone := make(chan error, 1)
	go func() {
		c, e := listener.Accept()
		if e != nil {
			serverDone <- e
			return
		}
		defer c.Close()
		dec := json.NewDecoder(c)
		var req RunSupervisorRequest
		if e = dec.Decode(&req); e != nil {
			serverDone <- e
			return
		}
		enc := json.NewEncoder(c)
		for _, kind := range []RunSupervisorFrameType{RunSupervisorFrameStdin, RunSupervisorFrameResize, RunSupervisorFrameEOF} {
			var f RunSupervisorFrame
			if e = dec.Decode(&f); e != nil {
				serverDone <- e
				return
			}
			if f.Type != kind {
				serverDone <- errors.New("wrong input frame")
				return
			}
		}
		_ = enc.Encode(RunSupervisorFrame{Type: RunSupervisorFrameStdout, Data: []byte("output")})
		_ = enc.Encode(RunSupervisorFrame{Type: RunSupervisorFrameStderr, Data: []byte("diagnostic")})
		serverDone <- enc.Encode(RunSupervisorFrame{Type: RunSupervisorFrameExit, ExitCode: 37})
	}()
	input := make(chan RunSupervisorFrame, 3)
	input <- RunSupervisorFrame{Type: RunSupervisorFrameStdin, Data: []byte("hello")}
	input <- RunSupervisorFrame{Type: RunSupervisorFrameResize, Rows: 42, Cols: 91}
	input <- RunSupervisorFrame{Type: RunSupervisorFrameEOF}
	close(input)
	var out, stderr bytes.Buffer
	f, err := CallRunSupervisorFrames(context.Background(), socket, RunSupervisorRequest{Operation: RunSupervisorLaunch, TTY: true, Rows: 24, Cols: 80}, input, &out, &stderr)
	if err != nil || f.ExitCode != 37 || out.String() != "output" || stderr.String() != "diagnostic" {
		t.Fatalf("%+v %q %q %v", f, out.String(), stderr.String(), err)
	}
	if err = <-serverDone; err != nil {
		t.Fatal(err)
	}
}

// Fresh isolated container only: native PTY with controlling-terminal resize,
// actual tmpfs credentials, detached identity cleanup and scoped revocation.
func TestRunSupervisorLivePTYGrant(t *testing.T) {
	if os.Getenv("ASTONISH_SUPERVISOR_LIVE") != "1" {
		t.Skip("opt-in isolated PTY/grant drill")
	}
	// Exercise the production CLI rather than merely inspecting its error type.
	cliSocket := filepath.Join(os.Getenv("ASTONISH_SUPERVISOR_PRIVATE"), "cli.sock")
	listener, e := net.Listen("unix", cliSocket)
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	cliDone := make(chan struct{})
	go func() {
		defer close(cliDone)
		c, e := listener.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		var request RunSupervisorRequest
		if json.NewDecoder(c).Decode(&request) != nil {
			return
		}
		enc := json.NewEncoder(c)
		_ = enc.Encode(RunSupervisorFrame{Type: RunSupervisorFrameStdout, Data: []byte("exact-output")})
		_ = enc.Encode(RunSupervisorFrame{Type: RunSupervisorFrameExit, ExitCode: 37})
	}()
	_, cliReq := supervisorFixture()
	tokenJSON, _ := json.Marshal(cliReq.Token)
	cli := exec.Command(os.Getenv("ASTONISH_SUPERVISOR_BINARY"), "run-supervisor", "launch", "--socket", cliSocket, "--boot-id", cliReq.BootID.String(), "--token-json", string(tokenJSON), "--", "/bin/sh")
	output, e := cli.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(e, &exit) || exit.ExitCode() != 37 || string(output) != "exact-output" {
		t.Fatalf("CLI status/output %q %v", output, e)
	}
	<-cliDone

	root := os.Getenv("ASTONISH_SUPERVISOR_ROOTFS")
	binary := os.Getenv("ASTONISH_SUPERVISOR_BINARY")
	cgroup := os.Getenv("ASTONISH_SUPERVISOR_CGROUP")
	private := os.Getenv("ASTONISH_SUPERVISOR_PRIVATE")
	_, req := supervisorFixture()
	var revoked []ComputeRunToken
	service, err := NewRunSupervisor(RunSupervisorConfig{Socket: filepath.Join(private, "control.sock"), RootFS: root, WorkerBinary: binary, CgroupRoot: cgroup, Incarnation: req.Token.Incarnation, UID: 1000, GID: 1000, RevokeAuthorities: func(_ context.Context, token ComputeRunToken, ids []string) error {
		if len(ids) != 1 || ids[0] != "per-run-network" {
			return errors.New("wrong authority")
		}
		revoked = append(revoked, token)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	req.BootID = service.BootID()
	req.SecretFiles = map[string][]byte{"token": []byte("epoch-one")}
	req.AuthorityIDs = []string{"per-run-network"}
	if err = service.Open(req); err != nil {
		t.Fatal(err)
	}
	grant := service.run.grant
	var st unix.Statfs_t
	if err = unix.Statfs(grant, &st); err != nil || st.Type != unix.TMPFS_MAGIC {
		t.Fatalf("grant not tmpfs %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resize := make(chan RunSupervisorFrame, 1)
	resize <- RunSupervisorFrame{Type: RunSupervisorFrameResize, Rows: 41, Cols: 93}
	close(resize)
	req.TTY = true
	req.Rows = 25
	req.Cols = 81
	req.Env = []string{"PATH=/usr/bin:/bin", "RUN_SECRET=process-local"}
	req.Workdir = "/"
	req.Argv = []string{"/bin/sh", "-c", `set -eu
 [ -t 0 ] && [ -t 1 ] && [ -t 2 ]
 [ "$(cat /run/astonish-grant/token)" = epoch-one ]
 [ "$RUN_SECRET" = process-local ]
 if echo leaked > /run/astonish-grant/new 2>/dev/null; then exit 51; fi
 stty -echo
 printf ready
 read reply
 [ "$reply" = hello ]
 sleep .2
 stty size
 setsid sh -c 'while :; do cat /run/astonish-grant/token >/dev/null; sleep 1; done' >/dev/null 2>&1 &
 printf done
 exit 37`}
	var out lockedSupervisorBuffer
	var stderr bytes.Buffer
	inR, inW := io.Pipe()
	defer inR.Close()
	defer inW.Close()
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if strings.Contains(out.String(), "ready") {
					_, _ = inW.Write([]byte("hello\n"))
					inW.Close()
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	code, err := service.launch(ctx, req, RunSupervisorOwnedInput{inR}, &out, &stderr, resize)
	if err != nil || code != 37 || !strings.Contains(out.String(), "41 93") || !strings.Contains(out.String(), "done") {
		t.Fatalf("PTY code=%d out=%q stderr=%q %v", code, out.String(), stderr.String(), err)
	}
	old := req
	receipt, err := service.TerminateAndRevoke(ctx, req)
	if err != nil || receipt == nil || !receipt.ProcessesJoined || !receipt.EphemeralGrantRemoved || !receipt.ScopedAuthoritiesRevoked {
		t.Fatalf("receipt %+v %v", receipt, err)
	}
	if _, err = os.Stat(grant); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("grant survives: %v", err)
	}
	if len(revoked) != 1 || revoked[0] != old.Token {
		t.Fatal("scoped revoker not exact")
	}
	req.Token.Epoch++
	req.Token.RunID = uuid.New()
	req.SecretFiles = map[string][]byte{"token": []byte("epoch-two")}
	if err = service.Open(req); err != nil {
		t.Fatal(err)
	}
	if service.run.grant == grant {
		t.Fatal("grant reused")
	}
	if _, err = service.TerminateAndRevoke(ctx, old); err == nil {
		t.Fatal("stale revoke admitted")
	}
	if len(revoked) != 1 {
		t.Fatal("stale revoke reached scoped revoker")
	}
	req.TTY = false
	req.Env = []string{"PATH=/usr/bin:/bin"}
	req.Argv = []string{"/bin/sh", "-c", `[ -z "${RUN_SECRET:-}" ] && [ "$(cat /run/astonish-grant/token)" = epoch-two ] && printf fresh`}
	var fresh bytes.Buffer
	code, err = service.Launch(ctx, req, nil, &fresh, io.Discard)
	if err != nil || code != 0 || fresh.String() != "fresh" {
		t.Fatalf("successor %d %q %v", code, fresh.String(), err)
	}
	if _, err = service.TerminateAndRevoke(ctx, req); err != nil {
		t.Fatal(err)
	}
}

type lockedSupervisorBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedSupervisorBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *lockedSupervisorBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}
