package envbuilder

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
)

const testToken = "gho_SuperSecretToken1234567890"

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

func init() {
	proveSettle = 0
}

func testOptions(b sandbox.Backend) Options {
	return Options{
		Backend:   b,
		Workspace: "/root/workspace",
		Forbidden: []string{testToken},
		TeamSlug:  "general",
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

const procTCP = "  sl  local_address rem_address   st\n" +
	"   0: 00000000:1435 00000000:0000 0A 00000000:00000000\n" + // 5173
	"   1: 00000000:1A0D 00000000:0000 0A 00000000:00000000\n" + // 6669
	"   2: 00000000:1AF5 00000000:0000 0A 00000000:00000000\n" + // 6901 reserved
	"   3: 00000000:0016 00000000:0000 0A 00000000:00000000\n" + // 22 reserved
	"   4: 00000000:1F90 00000000:0000 01 00000000:00000000\n" // 8080 not LISTEN

func TestProveSnapshotWarnsButSucceeds(t *testing.T) {
	m := mock.New()
	script(m,
		scripted{match: "start-services.sh' >", result: sandbox.ExecResult{ExitCode: 1, Stdout: []byte("boom " + testToken + "\n")}},
		scripted{match: "/proc/net/tcp", result: sandbox.ExecResult{Stdout: []byte(procTCP)}},
	)
	o := testOptions(m)
	o.StartScript = "#!/bin/sh\nexit 1\n"
	res, err := ProveSnapshot(context.Background(), o, []string{"@base", "l1"})
	if err != nil {
		t.Fatalf("ProveSnapshot: %v\n%s", err, res.Log)
	}
	if len(res.Warnings) != 1 || res.Warnings[0] != "start script exited 1" {
		t.Fatalf("warnings = %v", res.Warnings)
	}
	if len(res.Ports) != 2 || res.Ports[0] != 5173 || res.Ports[1] != 6669 {
		t.Fatalf("ports = %v", res.Ports)
	}
	if strings.Contains(res.Log, testToken) {
		t.Fatal("token in proof log")
	}
	pushed := false
	for _, c := range m.PushFileCalls() {
		if c.Path == "/root/.astonish/project/start-services.sh" {
			pushed = true
		}
	}
	if !pushed {
		t.Fatal("start script not pushed to the recipe dir")
	}
	if len(m.DestroySessionCalls()) != 1 {
		t.Fatal("prover not destroyed")
	}
}

func TestProveSnapshotNoStartScript(t *testing.T) {
	m := mock.New()
	res, err := ProveSnapshot(context.Background(), testOptions(m), []string{"@base"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Log, "no start script") || len(res.Warnings) != 0 || len(res.Ports) != 0 {
		t.Fatalf("res = %+v", res)
	}
	if indexOf(execScripts(m), "start-services.sh") >= 0 {
		t.Fatal("ran a start script that does not exist")
	}
}

func TestProveSnapshotPushesSecretsNotInArgv(t *testing.T) {
	m := mock.New()
	o := testOptions(m)
	o.StartScript = "echo hi\n"
	o.Secrets = &Secrets{Env: map[string]string{"STRIPE_API_KEY": "sk_test_provesecret"}, Files: []SecretFile{{Path: "~/.config/x/creds.json", Content: "{\"k\":\"filesecretvalue\"}", Mode: 0o600}}}
	res, err := ProveSnapshot(context.Background(), o, []string{"@base", "l1"})
	if err != nil {
		t.Fatalf("ProveSnapshot: %v\n%s", err, res.Log)
	}
	paths := map[string]bool{}
	for _, c := range m.PushFileCalls() {
		paths[c.Path] = true
	}
	if !paths[SecretEnvPath] || !paths[SecretProfilePath] || !paths["/run/astonish/files/0-creds.json"] {
		t.Fatalf("secrets not pushed: %v", paths)
	}
	cmds := execScripts(m)
	for _, c := range cmds {
		if strings.Contains(c, "sk_test_provesecret") || strings.Contains(c, "filesecretvalue") {
			t.Fatalf("secret value in exec argv: %s", c)
		}
	}
	if i, j := indexOf(cmds, "ln -sfn"), indexOf(cmds, "sh '/root/.astonish/project/start-services.sh'"); i < 0 || j < 0 || i > j {
		t.Fatalf("secrets must be applied before the start script: %v", cmds)
	}
}

func TestProveSnapshotFailsOnBootError(t *testing.T) {
	m := mock.New()
	m.ErrForMethod = func(method string) error {
		if method == "CreateSession" {
			return errors.New("no space left")
		}
		return nil
	}
	if _, err := ProveSnapshot(context.Background(), testOptions(m), []string{"@base"}); err == nil {
		t.Fatal("boot failure must fail the proof")
	}
	if _, err := ProveSnapshot(context.Background(), testOptions(m), nil); err == nil {
		t.Fatal("empty chain accepted")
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
