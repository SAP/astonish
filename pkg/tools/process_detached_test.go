//go:build unix

package tools

import (
	"strings"
	"syscall"
	"testing"
	"time"
)

func waitRead(t *testing.T, d *detachedProcs, id, want string, timeout time.Duration) ProcessReadResult {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last ProcessReadResult
	for time.Now().Before(deadline) {
		r, err := d.Read(id, 0)
		if err != nil {
			t.Fatal(err)
		}
		last = r
		if strings.Contains(r.Output, want) {
			return r
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("output %q never contained %q", last.Output, want)
	return last
}

func TestDetachedSurvivesManagerLoss(t *testing.T) {
	root := t.TempDir()
	d := &detachedProcs{root: root}
	id, err := d.Start("echo hi; sleep 30", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = (&detachedProcs{root: root}).Kill(id) })
	// A fresh manager on the same root (a later node process) sees it.
	other := &detachedProcs{root: root}
	r := waitRead(t, other, id, "hi", 5*time.Second)
	if !r.Running {
		t.Fatalf("not running: %+v", r)
	}
}

func TestDetachedWriteAndExit(t *testing.T) {
	d := &detachedProcs{root: t.TempDir()}
	id, err := d.Start("read x; echo got:$x", "")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := d.Write(id, "abc\n"); err != nil {
		t.Fatal(err)
	}
	waitRead(t, d, id, "got:abc", 5*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, _ := d.Read(id, 0)
		if !r.Running {
			if r.ExitCode == nil || *r.ExitCode != 0 {
				t.Fatalf("exit %+v", r.ExitCode)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("process did not exit")
}

func TestDetachedKillGroup(t *testing.T) {
	d := &detachedProcs{root: t.TempDir()}
	id, err := d.Start("sleep 100 & sleep 100", "")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	dir, _ := d.dir(id)
	pid, running, _ := d.state(dir)
	if !running {
		t.Fatal("not running before kill")
	}
	res, err := d.Kill(id)
	if err != nil || res.Status != "killed" {
		t.Fatalf("kill %+v %v", res, err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(-pid, 0); err == nil {
		t.Fatalf("process group %d still alive", pid)
	}
	if res, _ := d.Kill(id); res.Status != "already_exited" {
		t.Fatalf("second kill %+v", res)
	}
}

func TestDetachedUnknown(t *testing.T) {
	d := &detachedProcs{root: t.TempDir()}
	for _, id := range []string{"nope", "../x", ""} {
		if _, err := d.Read(id, 0); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("%q: %v", id, err)
		}
	}
	if _, err := d.Kill("nope"); err == nil {
		t.Fatal("kill unknown")
	}
}

func TestDetachedListFilter(t *testing.T) {
	d := &detachedProcs{root: t.TempDir()}
	a, _ := d.Start("echo alpha", "")
	b, _ := d.Start("sleep 20 # beta", "")
	t.Cleanup(func() { _, _ = d.Kill(b) })
	waitRead(t, d, a, "alpha", 5*time.Second)
	if all := d.List(""); all.Count != 2 {
		t.Fatalf("list %+v", all)
	}
	only := d.List("beta")
	if only.Count != 1 || only.Sessions[0].SessionID != b || !only.Sessions[0].Running {
		t.Fatalf("filter %+v", only)
	}
}

func TestDetachedModeRoutesProcessTools(t *testing.T) {
	EnableDetachedProcesses(t.TempDir())
	t.Cleanup(func() { detachedMu.Lock(); detached = nil; detachedMu.Unlock() })
	res, err := ShellCommand(nil, ShellCommandArgs{Command: "echo bg-ok; sleep 20", Background: true})
	if err != nil || res.SessionID == "" {
		t.Fatalf("shell %+v %v", res, err)
	}
	if GetProcessManager().Get(res.SessionID) != nil {
		t.Fatal("background command went to the in-memory manager")
	}
	r, err := processRead(nil, ProcessReadArgs{SessionID: res.SessionID})
	if err != nil || !r.Running {
		t.Fatalf("read %+v %v", r, err)
	}
	if k, err := processKill(nil, ProcessKillArgs{SessionID: res.SessionID}); err != nil || k.Status != "killed" {
		t.Fatalf("kill %+v %v", k, err)
	}
}

func TestProjectEnvReachesDetached(t *testing.T) {
	SetProjectEnv(map[string]string{"ASTONISH_TEST_PROJECT_SECRET": "s3cr3t-value"})
	t.Cleanup(func() { SetProjectEnv(nil) })
	root := t.TempDir()
	d := &detachedProcs{root: root}
	id, err := d.Start("echo got=$ASTONISH_TEST_PROJECT_SECRET; sleep 5", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Kill(id) })
	waitRead(t, d, id, "got=s3cr3t-value", 5*time.Second)
}

func TestProjectEnvReachesProcessManager(t *testing.T) {
	SetProjectEnv(map[string]string{"ASTONISH_TEST_PROJECT_SECRET": "pm-value"})
	t.Cleanup(func() { SetProjectEnv(nil) })
	if got := ProjectEnv(); len(got) != 1 || got[0] != "ASTONISH_TEST_PROJECT_SECRET=pm-value" {
		t.Fatalf("project env %v", got)
	}
	SetProjectEnv(nil)
	if got := ProjectEnv(); len(got) != 0 {
		t.Fatalf("cleared env %v", got)
	}
}
