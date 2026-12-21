package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

const codeMakeTestHelp = "build: ## Build it\nserve: ## Serve the page\nhelp: ## Show help\n"

func TestParseMakeDatabase(t *testing.T) {
	raw, err := os.ReadFile("testdata/make_db.txt")
	if err != nil {
		t.Fatal(err)
	}
	got := parseMakeDatabase(string(raw), codeMakeTestHelp)
	var names []string
	descs := map[string]string{}
	for _, tg := range got {
		names = append(names, tg.Name)
		descs[tg.Name] = tg.Description
	}
	if strings.Join(names, ",") != "build,fail,help,serve" {
		t.Fatalf("targets %v", names)
	}
	if descs["build"] != "Build it" || descs["serve"] != "Serve the page" || descs["fail"] != "" {
		t.Fatalf("descriptions %v", descs)
	}
}

func TestParseMakefileTextWithoutMake(t *testing.T) {
	got := parseMakefileText("VAR := 1\nOTHER = 2\n.PHONY: a\nbuild: ## Build it\n\techo\nserve: build\n\ttrue\nx.o: x.c\n")
	if len(got) != 2 || got[0].Name != "build" || got[0].Description != "Build it" || got[1].Name != "serve" {
		t.Fatalf("targets %+v", got)
	}
}

func TestCodeMakeServiceName(t *testing.T) {
	seen := map[string]bool{}
	for _, target := range []string{"build", "build-all", "Build_All", "build.all", "docker-sandbox-base", strings.Repeat("x", 60), "_"} {
		n := codeMakeServiceName(target)
		if !codeServiceNameRE.MatchString(n) {
			t.Fatalf("%q -> %q is not a valid service name", target, n)
		}
		if seen[n] {
			t.Fatalf("collision %q", n)
		}
		seen[n] = true
	}
	if codeMakeServiceName("build") != "mk-build" {
		t.Fatalf("simple name %q", codeMakeServiceName("build"))
	}
}

// codeMakeExecMock answers the target listing with the sample database.
func codeMakeExecMock(e *codeSetupEnv, hasMakefile bool, listJSON string) *[]string {
	raw, _ := os.ReadFile("testdata/make_db.txt")
	cmds := codeServiceExecMock(e, listJSON)
	inner := e.backend.ExecResultFn
	e.backend.ExecResultFn = func(id string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		c := strings.Join(spec.Command, " ")
		if strings.Contains(c, "make -pRrq") {
			if !hasMakefile {
				return &sandbox.ExecResult{Stdout: []byte("NO-MAKEFILE\n")}, nil
			}
			return &sandbox.ExecResult{Stdout: []byte("FILE:Makefile\nMAKE:yes\n" + string(raw) + codeMakeListSep + "\n" + codeMakeTestHelp)}, nil
		}
		return inner(id, spec)
	}
	return cmds
}

func TestCodeMakeRoutes(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, "understand").Session.ID
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	cur.Setup.PinnedTargets = []string{"serve"}
	_ = e.projects.UpdateProject(context.Background(), cur)
	cmds := codeMakeExecMock(e, true, `[{"name":"mk-build","status":"exited","command":"make 'build'","exitCode":0,"target":"build","kind":"make"}]`)
	rec := e.do(t, http.MethodGet, "/api/code/sessions/"+sid+"/make/targets", nil)
	var out CodeMakeTargetsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || !out.HasMakefile || out.File != "Makefile" || len(out.Targets) != 4 {
		t.Fatalf("list %d %s", rec.Code, rec.Body.String())
	}
	for _, tg := range out.Targets {
		if tg.Name == "serve" && !tg.Pinned || tg.Name != "serve" && tg.Pinned {
			t.Fatalf("pinned %+v", tg)
		}
		if tg.Name == "build" && (tg.Service == nil || tg.Service.ExitCode == nil || *tg.Service.ExitCode != 0) {
			t.Fatalf("build service %+v", tg.Service)
		}
	}
	rec = e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/make/targets/build/run", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("run %d %s", rec.Code, rec.Body.String())
	}
	found := false
	for _, c := range *cmds {
		found = found || strings.Contains(c, `'start' 'mk-build' '--target' 'build' '--cwd' '/root/workspace' '--' 'make '\''build'\'''`)
	}
	if !found {
		t.Fatalf("run not issued: %v", *cmds)
	}
	if rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/make/targets/deploy/run", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown target = %d", rec.Code)
	}
	if rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/make/targets/rm%20-rf/run", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("invalid target = %d", rec.Code)
	}
	codeMakeExecMock(e, false, `[]`)
	rec = e.do(t, http.MethodGet, "/api/code/sessions/"+sid+"/make/targets", nil)
	out = CodeMakeTargetsResponse{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || out.HasMakefile || len(out.Targets) != 0 {
		t.Fatalf("no makefile %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/make/targets/build/run", nil); rec.Code != http.StatusConflict {
		t.Fatalf("run without makefile = %d", rec.Code)
	}
}

func TestCodePinnedTargets(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	for _, body := range []map[string]any{{"targets": []string{"rm -rf"}}, {"targets": make([]string, 21)}} {
		if rec := e.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/pinned-targets", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v = %d", body, rec.Code)
		}
	}
	rec := e.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/pinned-targets", map[string]any{"targets": []string{"daemon", "test", "daemon"}})
	var view CodeProjectResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if rec.Code != http.StatusOK || strings.Join(view.PinnedTargets, ",") != "daemon,test" {
		t.Fatalf("pin %d %s", rec.Code, rec.Body.String())
	}
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	if strings.Join(cur.Setup.PinnedTargets, ",") != "daemon,test" {
		t.Fatalf("stored %v", cur.Setup.PinnedTargets)
	}
	_ = store.CodeSetupState{}
}

func TestCodePauseMarksResumeAndResumeRestarts(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, "understand").Session.ID
	cmds := codeServiceExecMock(e, `[]`)
	if rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/pause", nil); rec.Code != http.StatusOK {
		t.Fatalf("pause = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/resume", nil); rec.Code != http.StatusOK {
		t.Fatalf("resume = %d %s", rec.Code, rec.Body.String())
	}
	mark, resume := -1, -1
	for i, c := range *cmds {
		if strings.HasSuffix(c, "'mark-resume'") {
			mark = i
		}
		if strings.HasSuffix(c, "'resume'") {
			resume = i
		}
	}
	if mark < 0 || resume < mark {
		t.Fatalf("mark=%d resume=%d %v", mark, resume, *cmds)
	}
}

func TestCodeServiceScriptTargetsAndResume(t *testing.T) {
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
	list := func() map[string]CodeService {
		var s []CodeService
		if err := json.Unmarshal([]byte(run("list", "--json")), &s); err != nil {
			t.Fatal(err)
		}
		m := map[string]CodeService{}
		for _, x := range s {
			m[x.Name] = x
		}
		return m
	}
	run("start", "mk-serve", "--target", "serve", "--cwd", dir, "--", "sleep 60")
	run("start", "mk-build", "--target", "build", "--cwd", dir, "--", "exit 0")
	run("start", "web", "--cwd", dir, "--", "sleep 60")
	time.Sleep(400 * time.Millisecond)
	s := list()
	if s["mk-serve"].Target != "serve" || s["mk-serve"].Kind != "make" || s["web"].Target != "" {
		t.Fatalf("list %+v", s)
	}
	if b := s["mk-build"]; b.Status != CodeServiceExited || b.ExitCode == nil || *b.ExitCode != 0 || b.FinishedAt == "" {
		t.Fatalf("finished task %+v", b)
	}
	run("mark-resume")
	pid := s["mk-serve"].PID
	run("stop", "mk-serve")
	run("stop", "web")
	run("resume")
	time.Sleep(300 * time.Millisecond)
	s = list()
	if s["mk-serve"].Status != CodeServiceRunning || s["mk-serve"].PID == pid {
		t.Fatalf("marked target not resumed %+v", s["mk-serve"])
	}
	if s["web"].Status != CodeServiceStopped || s["mk-build"].Status != CodeServiceExited {
		t.Fatalf("resume touched unmarked services %+v", s)
	}
	run("stop", "mk-serve")
}
