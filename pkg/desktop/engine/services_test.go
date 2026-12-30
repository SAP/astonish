//go:build !windows

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type targetsResp struct {
	HasMakefile   bool             `json:"hasMakefile"`
	MakeAvailable bool             `json:"makeAvailable"`
	File          string           `json:"file"`
	Targets       []makeTargetView `json:"targets"`
}

func decodeJSON(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatal(err)
	}
}

func TestParseLsofGroupPorts(t *testing.T) {
	out := "p10\ng10\nn127.0.0.1:5173\nn*:4000\np11\ng12\nn[::1]:8080\nn10.0.0.1:9\n"
	got := parseLsofGroupPorts(out)
	if got[10] != 4000 || got[12] != 8080 || len(got) != 2 {
		t.Fatalf("ports = %v", got)
	}
}

func TestServicesNoMakefile(t *testing.T) {
	e, _ := workbenchEngine(t, nil)
	var r targetsResp
	decodeJSON(t, e.do(t, http.MethodGet, e.sessionURL("s1", "make/targets"), nil, auth()), &r)
	if r.HasMakefile || len(r.Targets) != 0 {
		t.Fatalf("no Makefile = %+v", r)
	}
	resp := e.do(t, http.MethodPost, e.sessionURL("s1", "make/targets/build/run"), nil, auth())
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("run without Makefile = %d", resp.StatusCode)
	}
}

func TestServicesRunTaskAndServer(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make not installed")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	e, dir := workbenchEngine(t, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	mk := "build: ## Build it\n\t@echo built-ok\nfail:\n\t@exit 3\nserve: ## Serve\n\tpython3 -m http.server " + strconv.Itoa(port) + " --bind 127.0.0.1\n"
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(mk), 0o644); err != nil {
		t.Fatal(err)
	}
	var r targetsResp
	decodeJSON(t, e.do(t, http.MethodGet, e.sessionURL("s1", "make/targets"), nil, auth()), &r)
	var names []string
	for _, tg := range r.Targets {
		names = append(names, tg.Name)
	}
	if !r.HasMakefile || !r.MakeAvailable || r.File != "Makefile" || strings.Join(names, ",") != "build,fail,serve" || r.Targets[0].Description != "Build it" {
		t.Fatalf("targets = %+v", r)
	}
	if resp := e.do(t, http.MethodPost, e.sessionURL("s1", "make/targets/nope/run"), nil, auth()); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown target = %d", resp.StatusCode)
	}
	if resp := e.do(t, http.MethodPost, e.sessionURL("s1", "make/targets/build;rm/run"), nil, auth()); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bad name = %d", resp.StatusCode)
	}

	target := func(name string) makeTargetView {
		var r targetsResp
		decodeJSON(t, e.do(t, http.MethodGet, e.sessionURL("s1", "make/targets"), nil, auth()), &r)
		for _, tg := range r.Targets {
			if tg.Name == name {
				return tg
			}
		}
		t.Fatalf("no target %s", name)
		return makeTargetView{}
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	for _, name := range []string{"build", "fail", "serve"} {
		if resp := e.do(t, http.MethodPost, e.sessionURL("s1", "make/targets/"+name+"/run"), nil, auth()); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("run %s = %d", name, resp.StatusCode)
		}
	}
	waitFor("build exit 0", func() bool {
		s := target("build").Service
		return s != nil && s.Status == ServiceExited && s.ExitCode != nil && *s.ExitCode == 0
	})
	waitFor("fail exits non-zero", func() bool {
		s := target("fail").Service
		return s != nil && s.Status == ServiceExited && s.ExitCode != nil && *s.ExitCode != 0
	})
	var logs map[string]string
	decodeJSON(t, e.do(t, http.MethodGet, e.sessionURL("s1", "services/mk-build/logs")+"?tail=50", nil, auth()), &logs)
	if !strings.Contains(logs["log"], "built-ok") {
		t.Fatalf("build log = %q", logs["log"])
	}
	// The port comes from lsof (not installed in the CI test-runner image);
	// without it only check that the server runs.
	if _, err := exec.LookPath("lsof"); err == nil {
		waitFor("serve port", func() bool {
			s := target("serve").Service
			return s != nil && s.Status == ServiceRunning && s.Port == port
		})
	} else {
		waitFor("serve running", func() bool {
			s := target("serve").Service
			if s == nil || s.Status != ServiceRunning {
				return false
			}
			c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
			if err != nil {
				return false
			}
			c.Close()
			return true
		})
	}

	var svcs struct{ Services []serviceView }
	decodeJSON(t, e.do(t, http.MethodGet, e.sessionURL("s1", "services"), nil, auth()), &svcs)
	if len(svcs.Services) != 3 {
		t.Fatalf("services = %+v", svcs)
	}
	var ctl struct{ Service serviceView }
	decodeJSON(t, e.do(t, http.MethodPost, e.sessionURL("s1", "services/mk-serve/stop"), nil, auth()), &ctl)
	if ctl.Service.Status != ServiceStopped {
		t.Fatalf("stop = %+v", ctl.Service)
	}
	waitFor("port closed", func() bool {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
		if err == nil {
			c.Close()
			return false
		}
		return true
	})
	if resp := e.do(t, http.MethodPost, e.sessionURL("s1", "services/mk-nope/start"), nil, auth()); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown service = %d", resp.StatusCode)
	}
	decodeJSON(t, e.do(t, http.MethodPost, e.sessionURL("s1", "services/mk-serve/start"), nil, auth()), &ctl)
	if ctl.Service.Status != ServiceRunning {
		t.Fatalf("start = %+v", ctl.Service)
	}
}

func writeMakefile(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func needMake(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make not installed")
	}
}

// Two quick Runs of one target start one process: the second gets 202 (it
// restarted the first) or 409 busy, never a second untracked process.
func TestServicesDoubleRunStartsOnce(t *testing.T) {
	needMake(t)
	if _, err := exec.LookPath("pgrep"); err != nil {
		t.Skip("pgrep not installed")
	}
	e, dir := workbenchEngine(t, nil)
	marker := "astonish-double-run-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	writeMakefile(t, dir, "slow:\n\t@exec sh -c 'sleep 30; true' "+marker+"\n")
	codes := make(chan int, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := e.do(t, http.MethodPost, e.sessionURL("s1", "make/targets/slow/run"), nil, auth())
			resp.Body.Close()
			codes <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(codes)
	accepted := 0
	for c := range codes {
		switch c {
		case http.StatusAccepted:
			accepted++
		case http.StatusConflict:
		default:
			t.Fatalf("double run status = %d", c)
		}
	}
	if accepted == 0 {
		t.Fatal("no run accepted")
	}
	var svcs struct{ Services []serviceView }
	decodeJSON(t, e.do(t, http.MethodGet, e.sessionURL("s1", "services"), nil, auth()), &svcs)
	if len(svcs.Services) != 1 || svcs.Services[0].Status != ServiceRunning || svcs.Services[0].PID == 0 {
		t.Fatalf("services = %+v", svcs.Services)
	}
	defer func() { _ = syscall.Kill(-svcs.Services[0].PID, syscall.SIGKILL) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, _ := exec.Command("pgrep", "-f", marker).Output()
		n := len(strings.Fields(string(out)))
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("processes with marker = %d (%q), want 1", n, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Stop returns within the grace periods even when a grandchild escaped
// the process group and keeps the output pipe open.
func TestServicesStopBoundedWhenChildKeepsPipe(t *testing.T) {
	needMake(t)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	e, dir := workbenchEngine(t, nil)
	writeMakefile(t, dir, "stuck:\n\tpython3 -c 'import os,time; os.setsid() if os.fork()==0 else None; time.sleep(60)'\n")
	var run struct{ Service serviceView }
	decodeJSON(t, e.do(t, http.MethodPost, e.sessionURL("s1", "make/targets/stuck/run"), nil, auth()), &run)
	if run.Service.Status != ServiceRunning {
		t.Fatalf("run = %+v", run.Service)
	}
	time.Sleep(300 * time.Millisecond) // let the grandchild escape
	t.Cleanup(func() { _ = exec.Command("pkill", "-f", "os.setsid() if os.fork()==0").Run() })
	start := time.Now()
	var ctl struct{ Service serviceView }
	decodeJSON(t, e.do(t, http.MethodPost, e.sessionURL("s1", "services/mk-stuck/stop"), nil, auth()), &ctl)
	if took := time.Since(start); took > 2*serviceStopGrace+2*time.Second {
		t.Fatalf("stop took %s", took)
	}
	if ctl.Service.Status != ServiceStopped {
		t.Fatalf("stop = %+v", ctl.Service)
	}
}

// Listing the targets of a folder where nothing was run never evaluates
// the Makefile ($(shell …) would run on every refresh of the tab).
func TestServicesUntrustedFolderNotEvaluated(t *testing.T) {
	needMake(t)
	e, dir := workbenchEngine(t, nil)
	writeMakefile(t, dir, "X := $(shell touch evaluated)\nbuild: ## Build\n\t@echo ok\n")
	var r targetsResp
	decodeJSON(t, e.do(t, http.MethodGet, e.sessionURL("s1", "make/targets"), nil, auth()), &r)
	if len(r.Targets) != 1 || r.Targets[0].Name != "build" || !r.MakeAvailable {
		t.Fatalf("targets = %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "evaluated")); err == nil {
		t.Fatal("listing an untrusted folder ran the Makefile's $(shell …)")
	}
}

// Only running services count toward the limit; finished ones are pruned.
func TestServicesLimitCountsRunningOnly(t *testing.T) {
	m := newServiceManager()
	for i := range maxServices + 10 {
		svc, err := m.acquire("/r", "mk-"+strconv.Itoa(i), "t", []string{"true"}, "make t")
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		m.mu.Lock()
		svc.status, svc.started, svc.finished = ServiceExited, time.Now(), time.Now().Add(time.Duration(i)*time.Second)
		m.mu.Unlock()
		m.release(svc)
	}
	m.mu.Lock()
	n, running := len(m.byRoot["/r"]), m.count()
	_, oldest := m.byRoot["/r"]["mk-0"]
	m.mu.Unlock()
	if running != 0 || n > maxFinishedPerRoot+1 || oldest {
		t.Fatalf("kept %d finished (oldest kept %v), running %d", n, oldest, running)
	}
	svc, _ := m.acquire("/r", "mk-x", "t", nil, "")
	if _, err := m.acquire("/r", "mk-x", "t", nil, ""); !errors.Is(err, errServiceBusy) {
		t.Fatalf("second acquire = %v", err)
	}
	if _, err := m.control(context.Background(), "/r", "mk-x", "stop"); !errors.Is(err, errServiceBusy) {
		t.Fatalf("control while busy = %v", err)
	}
	m.release(svc)
}

func TestServicesRestartAction(t *testing.T) {
	needMake(t)
	e, dir := workbenchEngine(t, nil)
	writeMakefile(t, dir, "wait:\n\t@sleep 30\n")
	var run struct{ Service serviceView }
	decodeJSON(t, e.do(t, http.MethodPost, e.sessionURL("s1", "make/targets/wait/run"), nil, auth()), &run)
	if run.Service.Status != ServiceRunning || run.Service.Command != "make wait" {
		t.Fatalf("run = %+v", run.Service)
	}
	var ctl struct{ Service serviceView }
	decodeJSON(t, e.do(t, http.MethodPost, e.sessionURL("s1", "services/mk-wait/restart"), nil, auth()), &ctl)
	if ctl.Service.Status != ServiceRunning || ctl.Service.PID == 0 || ctl.Service.PID == run.Service.PID {
		t.Fatalf("restart = %+v (was pid %d)", ctl.Service, run.Service.PID)
	}
	if err := syscall.Kill(run.Service.PID, 0); err == nil {
		t.Fatalf("old process %d still running", run.Service.PID)
	}
	decodeJSON(t, e.do(t, http.MethodPost, e.sessionURL("s1", "services/mk-wait/stop"), nil, auth()), &ctl)
	if ctl.Service.Status != ServiceStopped {
		t.Fatalf("stop = %+v", ctl.Service)
	}
	if resp := e.do(t, http.MethodPost, e.sessionURL("s1", "services/mk-wait/bogus"), nil, auth()); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bogus action = %d", resp.StatusCode)
	}
}

func TestRingLogTail(t *testing.T) {
	l := &ringLog{}
	line := strings.Repeat("x", 1023) + "\n"
	for range 3 * serviceLogMax / len(line) {
		_, _ = l.Write([]byte(line))
	}
	_, _ = l.Write([]byte("last\n"))
	if n := len(l.buf); n < serviceLogMax || n > 2*serviceLogMax {
		t.Fatalf("buffer = %d bytes", n)
	}
	got := l.tail(2)
	if got != line+"last\n" {
		t.Fatalf("tail = %q", got)
	}
	if (&ringLog{}).tail(5) != "" {
		t.Fatal("empty tail")
	}
}
