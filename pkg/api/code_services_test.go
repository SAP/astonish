package api

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
)

func TestCodeServiceScriptLifecycle(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not available on this host")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "astonish-service")
	if err := os.WriteFile(script, []byte(codeServiceScript()), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(script, args...)
		cmd.Env = append(os.Environ(), "ASTONISH_SERVICE_ROOT="+filepath.Join(dir, "state"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	list := func() []CodeService {
		var s []CodeService
		if err := json.Unmarshal([]byte(run("list", "--json")), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	run("start", "web", "--port", "8765", "--cwd", dir, "--", "echo hello-svc; sleep 60")
	time.Sleep(300 * time.Millisecond)
	s := list()
	if len(s) != 1 || s[0].Status != CodeServiceRunning || s[0].Port != 8765 || s[0].PID == 0 {
		t.Fatalf("after start %+v", s)
	}
	pid := s[0].PID
	run("restart", "web")
	time.Sleep(300 * time.Millisecond)
	if s = list(); s[0].Status != CodeServiceRunning || s[0].PID == pid {
		t.Fatalf("after restart %+v (old pid %d)", s, pid)
	}
	run("stop", "web")
	if s = list(); s[0].Status != CodeServiceStopped {
		t.Fatalf("after stop %+v", s)
	}
	if out := run("logs", "web", "--tail", "5"); !strings.Contains(out, "hello-svc") {
		t.Fatalf("logs %q", out)
	}
}

func codeServiceExecMock(e *codeSetupEnv, listJSON string) *[]string {
	var cmds []string
	inner := e.backend.ExecResultFn
	e.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		c := strings.Join(spec.Command, " ")
		if strings.Contains(c, codeServiceHelperPath) {
			cmds = append(cmds, c)
			switch {
			case strings.Contains(c, "'list'"):
				return &sandbox.ExecResult{Stdout: []byte(listJSON)}, nil
			case strings.Contains(c, "'logs'"):
				return &sandbox.ExecResult{Stdout: []byte("line1\nline2\n")}, nil
			}
			return &sandbox.ExecResult{Stdout: []byte("ok\n")}, nil
		}
		return inner(id, spec)
	}
	return &cmds
}

func TestCodeServiceRoutesListParse(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, "understand").Session.ID
	codeServiceExecMock(e, `[{"name":"web","status":"running","command":"python3 -m http.server","pid":42,"port":8765,"startedAt":"1700000000"}]`)
	rec := e.do(t, http.MethodGet, "/api/code/sessions/"+sid+"/services", nil)
	var out struct{ Services []CodeService }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || len(out.Services) != 1 || out.Services[0].Port != 8765 || out.Services[0].Status != CodeServiceRunning {
		t.Fatalf("list %d %s", rec.Code, rec.Body.String())
	}
	rec = e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/services/web/restart", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("restart %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/services/nope/stop", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown = %d", rec.Code)
	}
	rec = e.do(t, http.MethodGet, "/api/code/sessions/"+sid+"/services/web/logs?tail=99999", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "line2") {
		t.Fatalf("logs %d %s", rec.Code, rec.Body.String())
	}
}

func TestCodeServiceStartValidation(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, "understand").Session.ID
	cmds := codeServiceExecMock(e, `[{"name":"web","status":"running","command":"x","pid":7}]`)
	for _, body := range []map[string]any{{"name": "Bad Name", "command": "x"}, {"name": "web", "command": " "}, {"name": "web", "command": "x", "port": 70000}} {
		if rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/services", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v = %d", body, rec.Code)
		}
	}
	rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/services", map[string]any{"name": "web", "command": "x", "port": 8765})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %d %s", rec.Code, rec.Body.String())
	}
	found := false
	for _, c := range *cmds {
		found = found || (strings.Contains(c, "'start' 'web' '--port' '8765'") && strings.Contains(c, "'--' 'x'"))
	}
	if !found {
		t.Fatalf("start not issued: %v", *cmds)
	}
}

func TestCodeServiceRoutesOwnerOnly(t *testing.T) {
	e, _ := newCodeSetupEnv(t)
	for _, path := range []string{"/api/code/sessions/someone-else/services", "/api/code/sessions/someone-else/services/web/logs"} {
		if rec := e.do(t, http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("%s = %d", path, rec.Code)
		}
	}
}

func TestCodeProvisionPushesServiceHelper(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, "understand").Session.ID
	for _, c := range e.backend.PushFileCalls() {
		if c.SessionID == sid && c.Path == codeServiceHelperPath && strings.Contains(string(c.Content), "astonish-service") {
			return
		}
	}
	t.Fatalf("helper not pushed: %+v", e.backend.PushFileCalls())
}

var _ = io.Discard
