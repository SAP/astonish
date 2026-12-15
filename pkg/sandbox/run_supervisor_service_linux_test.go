//go:build linux

package sandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// TestMain lets this test binary act as the trusted worker binary, so the
// session service is exercised through the real isolated worker path.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "run-supervisor" && len(os.Args) > 2 {
		var err error
		switch os.Args[2] {
		case runSupervisorWorker:
			err = RunSupervisorWorker()
		case "exec-worker":
			err = RunSupervisorExecWorker()
		default:
			err = errors.New("unknown worker entry")
		}
		if err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(125)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type serviceHarness struct {
	sup    *RunSupervisor
	req    RunSupervisorRequest
	cgroup string
}

// newServiceHarness builds a real supervisor: a read-only-ish bind of the
// runner's root as workload root, a private delegated cgroup v2 directory and
// this test binary copied to a root-owned path as the worker binary. It runs
// in the privileged Linux runner (scripts/go-test-linux.sh) and skips elsewhere.
func newServiceHarness(t *testing.T) *serviceHarness {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("requires root in a privileged Linux runner (scripts/go-test-linux.sh)")
	}
	var st unix.Statfs_t
	if err := unix.Statfs("/sys/fs/cgroup", &st); err != nil || st.Type != unix.CGROUP2_SUPER_MAGIC {
		t.Skip("requires a writable cgroup v2 hierarchy")
	}
	base, err := os.MkdirTemp("/root", "svc-")
	if err != nil {
		t.Skip("root-owned private directory unavailable: " + err.Error())
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(base, "private")
	rootfs := filepath.Join(base, "rootfs")
	bin := filepath.Join(base, "bin")
	for _, d := range []string{private, rootfs, bin} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(rootfs, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bin, 0755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	worker := filepath.Join(bin, "astonish")
	if err := os.WriteFile(worker, data, 0755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("/", rootfs, "", unix.MS_BIND, ""); err != nil {
		t.Skip("bind mount unavailable: " + err.Error())
	}
	t.Cleanup(func() { _ = unix.Unmount(rootfs, unix.MNT_DETACH) })
	cgroup := filepath.Join("/sys/fs/cgroup", "astonish-svc-"+strings.ReplaceAll(uuid.NewString(), "-", "")[:10])
	if err := os.Mkdir(cgroup, 0700); err != nil {
		t.Skip("cgroup v2 not writable: " + err.Error())
	}
	t.Cleanup(func() {
		entries, _ := os.ReadDir(cgroup)
		for _, e := range entries {
			if e.IsDir() {
				_ = os.WriteFile(filepath.Join(cgroup, e.Name(), "cgroup.kill"), []byte("1"), 0600)
				time.Sleep(200 * time.Millisecond)
				_ = os.Remove(filepath.Join(cgroup, e.Name()))
			}
		}
		_ = os.Remove(cgroup)
	})
	_, req := supervisorFixture()
	sup, err := NewRunSupervisor(RunSupervisorConfig{Socket: filepath.Join(private, "control.sock"), RootFS: rootfs, CgroupRoot: cgroup, WorkerBinary: worker, Incarnation: req.Token.Incarnation, UID: 1000, GID: 1000})
	if err != nil {
		t.Fatalf("supervisor: %v", err)
	}
	req.BootID = sup.BootID()
	old := serviceScriptOverride
	serviceScriptOverride = "echo 'DONE: browser ready'; exec sleep 300"
	t.Cleanup(func() { serviceScriptOverride = old })
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = sup.StopService(c, serviceReq(sup))
	})
	return &serviceHarness{sup: sup, req: req, cgroup: cgroup}
}

func serviceReq(s *RunSupervisor) RunSupervisorRequest {
	return RunSupervisorRequest{BootID: s.BootID(), Service: SessionServiceBrowser, Viewport: Viewport{W: 1280, H: 720}}
}

func (h *serviceHarness) populated(t *testing.T, name string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.cgroup, name, "cgroup.events"))
	if err != nil {
		return false
	}
	return !cgroupEmpty(b)
}

func TestSupervisorServiceSurvivesRunTerminate(t *testing.T) {
	h := newServiceHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := h.sup.Open(h.req); err != nil {
		t.Fatalf("open run: %v", err)
	}
	run := h.req
	run.Argv = []string{"/bin/sh", "-c", "sleep 300 & echo started"}
	run.Env = []string{"PATH=/usr/bin:/bin"}
	go func() { _, _ = h.sup.Launch(ctx, run, nil, io.Discard, io.Discard) }()
	if err := h.sup.StartService(ctx, serviceReq(h.sup)); err != nil {
		t.Fatalf("start service: %v", err)
	}
	if !h.populated(t, sessionServiceCgroup) {
		t.Fatal("service cgroup is empty after start")
	}
	if err := h.sup.TerminateAndVerifyEmpty(ctx, h.req); err != nil {
		t.Fatalf("terminate run: %v", err)
	}
	state, err := h.sup.ServiceStatus(serviceReq(h.sup))
	if err != nil || state != SessionServiceRunning {
		t.Fatalf("service after run terminate: %s %v", state, err)
	}
	if !h.populated(t, sessionServiceCgroup) {
		t.Fatal("run termination killed the session service")
	}
	if err := h.sup.StopService(ctx, serviceReq(h.sup)); err != nil {
		t.Fatalf("stop service: %v", err)
	}
	if state, _ := h.sup.ServiceStatus(serviceReq(h.sup)); state != SessionServiceStopped {
		t.Fatalf("service state after stop: %s", state)
	}
	if _, err := os.Stat(filepath.Join(h.cgroup, sessionServiceCgroup)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("service cgroup not removed: %v", err)
	}
}

func TestSupervisorServiceRejectsCallerArgv(t *testing.T) {
	s, _ := supervisorFixture()
	base := RunSupervisorRequest{BootID: s.BootID(), Service: SessionServiceBrowser}
	cases := map[string]RunSupervisorRequest{}
	r := base
	r.Argv = []string{"/bin/sh", "-c", "id"}
	cases["argv"] = r
	r = base
	r.Env = []string{"TOKEN=x"}
	cases["env"] = r
	r = base
	r.SecretFiles = map[string][]byte{"k": []byte("v")}
	cases["secret"] = r
	r = base
	r.AuthorityIDs = []string{"a"}
	cases["authority"] = r
	r = base
	r.Workdir = "/tmp"
	cases["workdir"] = r
	r = base
	r.Service = "shell"
	cases["service"] = r
	r = base
	r.BootID = uuid.New()
	cases["boot"] = r
	for name, req := range cases {
		if err := s.StartService(context.Background(), req); err == nil {
			t.Fatalf("%s: session service accepted caller authority", name)
		}
	}
}

func TestSupervisorServiceStopIdempotent(t *testing.T) {
	h := newServiceHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := h.sup.StopService(ctx, serviceReq(h.sup)); err != nil {
		t.Fatalf("stop when never started: %v", err)
	}
	if err := h.sup.StartService(ctx, serviceReq(h.sup)); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := h.sup.StartService(ctx, serviceReq(h.sup)); err != nil {
		t.Fatalf("second start: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := h.sup.StopService(ctx, serviceReq(h.sup)); err != nil {
			t.Fatalf("stop %d: %v", i, err)
		}
	}
	if err := h.sup.StartService(ctx, serviceReq(h.sup)); err != nil {
		t.Fatalf("restart after stop: %v", err)
	}
}
