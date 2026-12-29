//go:build !windows

package engine

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
	waitFor("build exit 0", func() bool { s := target("build").Service; return s != nil && s.Status == ServiceExited && s.ExitCode != nil && *s.ExitCode == 0 })
	waitFor("fail exits non-zero", func() bool { s := target("fail").Service; return s != nil && s.Status == ServiceExited && s.ExitCode != nil && *s.ExitCode != 0 })
	var logs map[string]string
	decodeJSON(t, e.do(t, http.MethodGet, e.sessionURL("s1", "services/mk-build/logs")+"?tail=50", nil, auth()), &logs)
	if !strings.Contains(logs["log"], "built-ok") {
		t.Fatalf("build log = %q", logs["log"])
	}
	waitFor("serve port", func() bool { s := target("serve").Service; return s != nil && s.Status == ServiceRunning && s.Port == port })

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
