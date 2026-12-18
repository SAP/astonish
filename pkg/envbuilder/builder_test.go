package envbuilder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
)

const testToken = "gho_SuperSecretToken1234567890"

// aliasMock adds the optional Docker AliasLayer capability to the mock.
type aliasMock struct {
	*mock.MockBackend
	mu      sync.Mutex
	aliases map[string]string
}

func (a *aliasMock) AliasLayer(name, layerID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.aliases[name] = layerID
	return nil
}

type scripted struct {
	match  string
	result sandbox.ExecResult
}

// script makes the mock answer Exec calls whose script contains match.
func script(m *mock.MockBackend, rules ...scripted) {
	m.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		s := strings.Join(spec.Command, " ")
		for _, r := range rules {
			if strings.Contains(s, r.match) {
				res := r.result
				return &res, nil
			}
		}
		return &sandbox.ExecResult{}, nil
	}
}

func writeBundle(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "src.bundle")
	if err := os.WriteFile(p, []byte("bundle-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func testOptions(t *testing.T, b sandbox.Backend) Options {
	r, err := ParseRecipe([]byte(`version: 1
packages: [curl]
install: ["npm ci"]
build: ["npm run build"]
ready: [{port: 5173, timeout_sec: 5}]
env: {NODE_ENV: production}
`))
	if err != nil {
		t.Fatal(err)
	}
	return Options{
		Backend:      b,
		BaseChain:    []string{"@base"},
		Workspace:    "/root/workspace",
		BundlePath:   writeBundle(t),
		RepoHTTPSURL: "https://github.com/acme/app.git",
		Recipe:       r,
		Forbidden:    []string{testToken},
		Labels:       map[string]string{TemplateSlugLabel: "code-app-env-v1"},
		TeamSlug:     "general",
	}
}

func execScripts(m *mock.MockBackend) []string {
	var out []string
	for _, c := range m.ExecCalls() {
		out = append(out, strings.Join(c.Spec.Command, " "))
	}
	return out
}

func indexOf(cmds []string, sub string) int {
	for i, c := range cmds {
		if strings.Contains(c, sub) {
			return i
		}
	}
	return -1
}

func assertNoForbidden(t *testing.T, m *mock.MockBackend) {
	t.Helper()
	for _, c := range execScripts(m) {
		if strings.Contains(c, testToken) {
			t.Fatalf("forbidden substring in exec argv: %q", c)
		}
	}
}

func TestBuildRunsStepsAndCapturesAndDestroys(t *testing.T) {
	m := mock.New()
	am := &aliasMock{MockBackend: m, aliases: map[string]string{}}
	o := testOptions(t, am)
	var logged []string
	o.Log = func(step, line string) { logged = append(logged, step+": "+line) }

	res, err := Build(context.Background(), o)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	creates := m.CreateSessionCalls()
	if len(creates) != 1 {
		t.Fatalf("creates = %d", len(creates))
	}
	spec := creates[0].Spec
	id := spec.SessionID
	if !strings.HasPrefix(id, "envb-") || spec.Type != sandbox.SessionTypeChat || strings.Join(spec.LayerChain, ",") != "@base" {
		t.Errorf("bad builder spec: %+v", spec)
	}
	if spec.Labels[PurposeLabel] != "code-env-builder" || spec.TeamSlug != "general" {
		t.Errorf("labels/team: %+v", spec)
	}

	cmds := execScripts(m)
	order := []string{"git clone /tmp/astonish-src.bundle", "apt-get install -y --no-install-recommends 'curl'", "npm ci", "npm run build", "-name '.env*'", "grep -rIlF", "rm -rf /tmp/astonish-*"}
	last := -1
	for _, s := range order {
		i := indexOf(cmds, s)
		if i < 0 || i <= last {
			t.Fatalf("step %q missing or out of order (idx %d after %d)\n%v", s, i, last, cmds)
		}
		last = i
	}
	if !strings.Contains(cmds[indexOf(cmds, "git clone")], "remote set-url origin 'https://github.com/acme/app.git'") {
		t.Errorf("origin not set: %s", cmds[0])
	}
	if !strings.Contains(cmds[indexOf(cmds, "npm ci")], "export NODE_ENV='production'; cd '/root/workspace' && npm ci") {
		t.Errorf("install not env-exported/cd'd: %s", cmds[indexOf(cmds, "npm ci")])
	}
	assertNoForbidden(t, m)

	pushes := m.PushFileCalls()
	if len(pushes) != 3 || pushes[0].Path != "/tmp/astonish-src.bundle" || string(pushes[0].Content) != "bundle-bytes" {
		t.Fatalf("pushes = %+v", pushes)
	}
	if pushes[1].Path != "/root/.astonish/project/env.yaml" {
		t.Errorf("recipe not written to the recipe dir: %+v", pushes[1].Path)
	}
	if pushes[2].Path != "/tmp/astonish-scan.pat" || !strings.Contains(string(pushes[2].Content), testToken) {
		t.Errorf("pattern file not pushed: %+v", pushes[2])
	}
	if strings.Contains(cmds[indexOf(cmds, "grep -rIlF")], "rm -f /tmp/astonish-scan.pat") == false {
		t.Error("pattern file not removed after scan")
	}

	if got := m.SaveSessionAsTemplateCalls(); len(got) != 1 || got[0] != id {
		t.Errorf("save calls = %v", got)
	}
	layer := "mock-upper-" + id
	if res.Artifact.LayerID != layer || strings.Join(res.Chain, ",") != "@base,"+layer {
		t.Errorf("result chain = %v", res.Chain)
	}
	if am.aliases["code-app-env-v1"] != layer {
		t.Errorf("alias not applied: %v", am.aliases)
	}
	if d := m.DestroySessionCalls(); len(d) != 1 || d[0] != id {
		t.Errorf("builder not destroyed: %v", d)
	}
	if !strings.Contains(res.Log, "secret scan clean") || len(logged) == 0 {
		t.Errorf("log missing: %q", res.Log)
	}
}

func TestBuildFailsOnEnvFile(t *testing.T) {
	m := mock.New()
	script(m, scripted{match: "-name '.env*'", result: sandbox.ExecResult{Stdout: []byte("./.env\n")}})
	o := testOptions(t, m)
	res, err := Build(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "secret scan: .env files present") {
		t.Fatalf("expected env-file failure, got %v", err)
	}
	var se *StepError
	if !errors.As(err, &se) || se.Step != StepScan {
		t.Errorf("not a scan StepError: %#v", err)
	}
	if len(m.SaveSessionAsTemplateCalls()) != 0 {
		t.Error("captured despite failed scan")
	}
	if len(m.DestroySessionCalls()) != 1 {
		t.Error("builder not destroyed on failure")
	}
	if res == nil || res.Artifact != nil {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestBuildFailsOnForbiddenSubstring(t *testing.T) {
	m := mock.New()
	// The install step echoes the token (as a misbehaving tool might) and
	// the grep scan reports a hit.
	script(m,
		scripted{match: "npm ci", result: sandbox.ExecResult{Stdout: []byte("using " + testToken + "\n")}},
		scripted{match: "grep -rIlF", result: sandbox.ExecResult{Stdout: []byte("/root/workspace/config.js\n")}},
	)
	o := testOptions(t, m)
	res, err := Build(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "secret scan: credential material found") {
		t.Fatalf("expected credential failure, got %v", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatal("token leaked into error")
	}
	if res == nil || strings.Contains(res.Log, testToken) {
		t.Fatal("token leaked into log")
	}
	if !strings.Contains(res.Log, redactedMarker) {
		t.Errorf("expected redaction marker in log: %q", res.Log)
	}
	assertNoForbidden(t, m)
	if len(m.SaveSessionAsTemplateCalls()) != 0 || len(m.DestroySessionCalls()) != 1 {
		t.Error("must not capture and must destroy builder")
	}
}

func TestBuildStepErrorOnNonZeroExit(t *testing.T) {
	m := mock.New()
	script(m, scripted{match: "npm run build", result: sandbox.ExecResult{ExitCode: 2, Stderr: []byte("boom\n")}})
	_, err := Build(context.Background(), testOptions(t, m))
	var se *StepError
	if !errors.As(err, &se) || se.Step != StepBuild || se.ExitCode != 2 || !strings.Contains(se.Tail, "boom") {
		t.Fatalf("err = %#v", err)
	}
}

func TestProveRunsStartAndReadyChecks(t *testing.T) {
	m := mock.New()
	script(m, scripted{match: "curl", result: sandbox.ExecResult{Stdout: []byte("ready 200\n")}})
	o := testOptions(t, m)
	chain := []string{"@base", "layer-1"}
	log, err := Prove(context.Background(), o, chain)
	if err != nil {
		t.Fatalf("Prove: %v\n%s", err, log)
	}
	spec := m.CreateSessionCalls()[0].Spec
	if !strings.HasPrefix(spec.SessionID, "envp-") || strings.Join(spec.LayerChain, ",") != "@base,layer-1" {
		t.Errorf("prove spec: %+v", spec)
	}
	cmds := execScripts(m)
	si := indexOf(cmds, "exec sh /root/.astonish/project/start-services.sh")
	ri := indexOf(cmds, "http://127.0.0.1:5173/")
	if si < 0 || ri < 0 || si > ri {
		t.Fatalf("start/ready order wrong: %v", cmds)
	}
	if !strings.Contains(cmds[si], "test -f '/root/.astonish/project/start-services.sh'") {
		t.Errorf("start not guarded: %s", cmds[si])
	}
	if d := m.DestroySessionCalls(); len(d) != 1 || d[0] != spec.SessionID {
		t.Errorf("prover not destroyed: %v", d)
	}
	if !strings.Contains(log, "port 5173/ ready") {
		t.Errorf("log = %q", log)
	}
	if len(m.SaveSessionAsTemplateCalls()) != 0 {
		t.Error("prove must not capture")
	}
}

func TestProveFailsWhenPortNeverReady(t *testing.T) {
	m := mock.New()
	script(m,
		scripted{match: "curl", result: sandbox.ExecResult{ExitCode: 1, Stdout: []byte("not ready (last status 000)\n")}},
		scripted{match: "tail -n 40 /tmp/astonish-start-services.log", result: sandbox.ExecResult{Stdout: []byte("Error: listen EADDRINUSE\n")}},
	)
	o := testOptions(t, m)
	_, err := Prove(context.Background(), o, []string{"@base", "layer-1"})
	var se *StepError
	if !errors.As(err, &se) || se.Step != StepReady {
		t.Fatalf("err = %#v", err)
	}
	if !strings.Contains(se.Tail, "5173") || !strings.Contains(se.Tail, "EADDRINUSE") {
		t.Errorf("tail missing port or service log: %q", se.Tail)
	}
	if len(m.DestroySessionCalls()) != 1 {
		t.Error("prover not destroyed on failure")
	}
}

func TestProveMissingStartScriptFails(t *testing.T) {
	m := mock.New()
	script(m, scripted{match: "nohup sh", result: sandbox.ExecResult{ExitCode: 1}})
	_, err := Prove(context.Background(), testOptions(t, m), []string{"@base", "l"})
	var se *StepError
	if !errors.As(err, &se) || se.Step != StepStart || !strings.Contains(se.Tail, "missing") {
		t.Fatalf("err = %#v", err)
	}
}

func TestProveNoReadyChecksVerifiesCheckout(t *testing.T) {
	m := mock.New()
	o := testOptions(t, m)
	o.Recipe.Ready = nil
	log, err := Prove(context.Background(), o, []string{"@base", "l"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "no ready checks declared") || indexOf(execScripts(m), "rev-parse HEAD") < 0 {
		t.Errorf("log = %q", log)
	}
	if indexOf(execScripts(m), "nohup") >= 0 {
		t.Error("start should not run without ready checks")
	}
}

func TestProveSmokeFailureFailsProof(t *testing.T) {
	m := mock.New()
	// Smoke rule first: the smoke script also contains "curl".
	script(m,
		scripted{match: "-m 10", result: sandbox.ExecResult{Stdout: []byte("status 200\nexpect missing\n")}},
		scripted{match: "curl", result: sandbox.ExecResult{Stdout: []byte("ready 200\n")}},
	)
	o := testOptions(t, m)
	o.Recipe.Smoke = []Smoke{{Port: 5173, Path: "/", Expect: "Hello"}}
	res, err := ProveWith(context.Background(), o, []string{"@base", "l"})
	var se *StepError
	if !errors.As(err, &se) || se.Step != StepSmoke || !strings.Contains(se.Tail, "Hello") {
		t.Fatalf("err = %#v", err)
	}
	if !strings.Contains(res.Log, "port 5173/ ready") {
		t.Errorf("ready must run before smoke: %q", res.Log)
	}
	cmds := execScripts(m)
	if i := indexOf(cmds, "-m 10"); i < 0 || !strings.Contains(cmds[i], "'http://127.0.0.1:5173/'") || !strings.Contains(cmds[i], "'Hello'") {
		t.Fatalf("smoke script: %v", cmds)
	}

	// A >= 400 status also fails, even with the body matching.
	m2 := mock.New()
	script(m2,
		scripted{match: "-m 10", result: sandbox.ExecResult{Stdout: []byte("status 404\nexpect found\n")}},
		scripted{match: "curl", result: sandbox.ExecResult{Stdout: []byte("ready 200\n")}},
	)
	o2 := testOptions(t, m2)
	o2.Recipe.Smoke = []Smoke{{Port: 5173, Path: "/x", Expect: "Hello"}}
	if _, err := ProveWith(context.Background(), o2, []string{"@base", "l"}); !errors.As(err, &se) || se.Step != StepSmoke || !strings.Contains(se.Tail, "404") {
		t.Fatalf("404 err = %#v", err)
	}

	// Passing smoke logs ok.
	m3 := mock.New()
	script(m3,
		scripted{match: "-m 10", result: sandbox.ExecResult{Stdout: []byte("status 200\nexpect found\n")}},
		scripted{match: "curl", result: sandbox.ExecResult{Stdout: []byte("ready 200\n")}},
	)
	o3 := testOptions(t, m3)
	o3.Recipe.Smoke = []Smoke{{Port: 5173, Path: "/", Expect: "Hello"}}
	res3, err := ProveWith(context.Background(), o3, []string{"@base", "l"})
	if err != nil || !strings.Contains(res3.Log, "smoke 5173/ ok") {
		t.Fatalf("passing smoke: %v\n%s", err, res3.Log)
	}
}

func TestProveTestCommandRecordsBaselineWithoutFailing(t *testing.T) {
	m := mock.New()
	script(m,
		scripted{match: "npm test", result: sandbox.ExecResult{ExitCode: 3, Stdout: []byte("2 failing\n")}},
		scripted{match: "curl", result: sandbox.ExecResult{Stdout: []byte("ready 200\n")}},
	)
	o := testOptions(t, m)
	o.Recipe.Test = "npm test"
	res, err := ProveWith(context.Background(), o, []string{"@base", "l"})
	if err != nil {
		t.Fatalf("test failure must not fail proof: %v", err)
	}
	if res.TestBaseline != "exit 3\n2 failing" {
		t.Errorf("baseline = %q", res.TestBaseline)
	}
	cmds := execScripts(m)
	if i := indexOf(cmds, "npm test"); i < 0 || !strings.Contains(cmds[i], "cd '/root/workspace' && npm test") || i < indexOf(cmds, "http://127.0.0.1:5173/") {
		t.Errorf("test cmd: %v", cmds)
	}

	// No ready checks: checkout proof, then still the test command.
	m2 := mock.New()
	script(m2, scripted{match: "npm test", result: sandbox.ExecResult{Stdout: []byte("ok\n")}})
	o2 := testOptions(t, m2)
	o2.Recipe.Ready = nil
	o2.Recipe.Test = "npm test"
	res2, err := ProveWith(context.Background(), o2, []string{"@base", "l"})
	if err != nil || res2.TestBaseline != "exit 0\nok" || !strings.Contains(res2.Log, "no ready checks declared") {
		t.Fatalf("no-ready test: %v %+v", err, res2)
	}
}

func TestProveWrapperUnchanged(t *testing.T) {
	m := mock.New()
	script(m, scripted{match: "curl", result: sandbox.ExecResult{Stdout: []byte("ready 200\n")}})
	o := testOptions(t, m)
	o.Recipe.Test = "npm test"
	log, err := Prove(context.Background(), o, []string{"@base", "l"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "port 5173/ ready") || !strings.Contains(log, "[test]") {
		t.Errorf("log = %q", log)
	}
	if _, err := Prove(context.Background(), o, nil); err == nil {
		t.Error("empty chain must fail")
	}
	if len(m.DestroySessionCalls()) != 1 {
		t.Error("prover not destroyed")
	}
}

func dockerOptions(t *testing.T, b sandbox.Backend) Options {
	t.Helper()
	o := testOptions(t, b)
	r, err := ParseRecipe([]byte("version: 1\nrequires: [docker]\npackages: [curl]\ninstall: [\"npm ci\"]\nbuild: [\"npm run build\"]\nready: [{port: 5173, timeout_sec: 5}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	o.Recipe = r
	return o
}

func TestBuildRequiresDockerInstallsEngine(t *testing.T) {
	m := mock.New()
	m.Caps.SupportsNestedDocker = true
	res, err := Build(context.Background(), dockerOptions(t, m))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	cmds := execScripts(m)
	order := []string{"git clone", "command -v dockerd", "sh -lc " + DockerUpPath, "apt-get install -y --no-install-recommends 'curl'", "npm ci", "npm run build", DockerDownPath + "; rm -rf /tmp/astonish-*"}
	last := -1
	for _, s := range order {
		i := indexOf(cmds, s)
		if i < 0 || i <= last {
			t.Fatalf("step %q missing or out of order (idx %d after %d)\n%v", s, i, last, cmds)
		}
		last = i
	}
	id := m.CreateSessionCalls()[0].Spec.SessionID
	if calls := m.NestedDockerCallsSnapshot(); len(calls) != 1 || calls[0] != id {
		t.Fatalf("prepare calls %v, want [%s]", calls, id)
	}
	if len(m.SaveSessionAsTemplateCalls()) != 1 || !strings.Contains(res.Log, "[docker]") {
		t.Fatalf("capture/log: %q", res.Log)
	}
}

func TestProveRequiresDockerStartsEngineBeforeStart(t *testing.T) {
	m := mock.New()
	m.Caps.SupportsNestedDocker = true
	script(m, scripted{match: "http://127.0.0.1", result: sandbox.ExecResult{Stdout: []byte("ready 200\n")}})
	if _, err := Prove(context.Background(), dockerOptions(t, m), []string{"@base", "layer-1"}); err != nil {
		t.Fatalf("Prove: %v", err)
	}
	cmds := execScripts(m)
	up, start := indexOf(cmds, "sh -lc "+DockerUpPath), indexOf(cmds, "exec sh /root/.astonish/project/start-services.sh")
	if up < 0 || start < 0 || up > start {
		t.Fatalf("dockerd-up must precede the start script: %v", cmds)
	}
	if id := m.CreateSessionCalls()[0].Spec.SessionID; len(m.NestedDockerCallsSnapshot()) != 1 || m.NestedDockerCallsSnapshot()[0] != id {
		t.Fatalf("prover not prepared: %v", m.NestedDockerCallsSnapshot())
	}
}

func TestBuildRequiresDockerUnsupportedBackend(t *testing.T) {
	m := mock.New()
	_, err := Build(context.Background(), dockerOptions(t, m))
	var se *StepError
	if !errors.As(err, &se) || se.Step != StepDocker || !strings.Contains(err.Error(), "this sandbox backend cannot run Docker") {
		t.Fatalf("want docker StepError, got %v", err)
	}
	if indexOf(execScripts(m), "command -v dockerd") >= 0 || indexOf(execScripts(m), "npm ci") >= 0 {
		t.Fatal("nothing must be installed on an unsupported backend")
	}
	if _, err := Prove(context.Background(), dockerOptions(t, m), []string{"@base"}); err == nil || !strings.Contains(err.Error(), "cannot run Docker") {
		t.Fatalf("prove on unsupported backend: %v", err)
	}
}

func TestBuildWithoutDockerUnchanged(t *testing.T) {
	m := mock.New()
	m.Caps.SupportsNestedDocker = true
	if _, err := Build(context.Background(), testOptions(t, m)); err != nil {
		t.Fatal(err)
	}
	for _, c := range execScripts(m) {
		if strings.Contains(c, "dockerd") {
			t.Fatalf("docker step in a recipe without requires: %s", c)
		}
	}
	if len(m.NestedDockerCallsSnapshot()) != 0 {
		t.Fatal("prepare called without requires: [docker]")
	}
}

func TestBuildPassesLimits(t *testing.T) {
	m := mock.New()
	o := testOptions(t, m)
	o.Limits = sandbox.ResourceLimits{CPUs: 3, MemoryMiB: 4096}
	if _, err := Build(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	calls := m.CreateSessionCalls()
	if len(calls) == 0 {
		t.Fatal("no session created")
	}
	for _, c := range calls {
		if c.Spec.Limits.CPUs != 3 || c.Spec.Limits.MemoryMiB != 4096 {
			t.Fatalf("session %s limits = %+v", c.Spec.SessionID, c.Spec.Limits)
		}
	}
}

func TestBuildWritesRecipeDir(t *testing.T) {
	m := mock.New()
	o := testOptions(t, m)
	o.StartScript = "#!/bin/sh\necho start\n"
	if _, err := Build(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	var env, start bool
	for _, c := range m.PushFileCalls() {
		if strings.Contains(c.Path, "/workspace/.astonish") {
			t.Fatalf("recipe written into the workspace: %s", c.Path)
		}
		if c.Path == "/root/.astonish/project/env.yaml" {
			env = true
		}
		if c.Path == "/root/.astonish/project/start-services.sh" {
			start = c.Mode == 0o755
		}
	}
	if !env || !start {
		t.Fatalf("recipe dir not written: %+v", m.PushFileCalls())
	}
}

func TestBuildNeverAppliesSecrets(t *testing.T) {
	m := mock.New()
	o := testOptions(t, m)
	o.Secrets = &Secrets{Env: map[string]string{"STRIPE_API_KEY": "sk_test_buildleak"}, Files: []SecretFile{{Path: "~/.config/x.json", Content: "filesecret-buildleak"}}}
	if _, err := Build(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	for _, c := range m.PushFileCalls() {
		if strings.HasPrefix(c.Path, SecretDir) || c.Path == SecretProfilePath {
			t.Fatalf("builder received secret file %s", c.Path)
		}
	}
	for _, c := range execScripts(m) {
		if strings.Contains(c, "buildleak") {
			t.Fatalf("secret in builder exec: %s", c)
		}
	}
}

func TestProveAppliesSecretsAndRunsRecipeDirScript(t *testing.T) {
	m := mock.New()
	script(m, scripted{match: "curl", result: sandbox.ExecResult{Stdout: []byte("ready 200\n")}})
	o := testOptions(t, m)
	o.Secrets = &Secrets{Env: map[string]string{"STRIPE_API_KEY": "sk_test_provesecret"}, Files: []SecretFile{{Path: "~/.config/x/creds.json", Content: "{\"k\":\"filesecretvalue\"}", Mode: 0o600}}}
	log, err := Prove(context.Background(), o, []string{"@base", "l1"})
	if err != nil {
		t.Fatalf("Prove: %v\n%s", err, log)
	}
	paths := map[string]bool{}
	for _, c := range m.PushFileCalls() {
		paths[c.Path] = true
	}
	if !paths[SecretEnvPath] || !paths[SecretProfilePath] || !paths["/run/astonish/files/0-creds.json"] {
		t.Fatalf("secrets not pushed: %v", paths)
	}
	cmds := execScripts(m)
	if indexOf(cmds, "ln -sfn '/run/astonish/files/0-creds.json' '/root/.config/x/creds.json'") < 0 {
		t.Fatalf("file not symlinked: %v", cmds)
	}
	for _, c := range cmds {
		if strings.Contains(c, "sk_test_provesecret") || strings.Contains(c, "filesecretvalue") {
			t.Fatalf("secret value in exec argv: %s", c)
		}
	}
	if indexOf(cmds, "exec sh /root/.astonish/project/start-services.sh") < 0 {
		t.Fatalf("start script not run from recipe dir: %v", cmds)
	}
	if strings.Contains(log, "sk_test_provesecret") {
		t.Fatal("secret in proof log")
	}
}

func TestSecretEnvFileRoundTrip(t *testing.T) {
	env := map[string]string{"A": "plain", "B": "it's \"quoted\" $HOME", "C": "multi\nline\nvalue", "D": ""}
	got := ParseSecretEnvFile(SecretEnvFile(env) + "garbage line\n")
	if len(got) != len(env) {
		t.Fatalf("parsed %v", got)
	}
	for k, v := range env {
		if got[k] != v {
			t.Fatalf("%s = %q, want %q", k, got[k], v)
		}
	}
}
