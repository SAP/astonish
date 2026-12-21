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

func TestProveSnapshotListsMakeTargets(t *testing.T) {
	m := mock.New()
	script(m, scripted{match: "make -pRrq", result: sandbox.ExecResult{Stdout: []byte("4\n")}})
	res, err := ProveSnapshot(context.Background(), testOptions(m), []string{"@base", "l1"})
	if err != nil {
		t.Fatalf("ProveSnapshot: %v\n%s", err, res.Log)
	}
	if !strings.Contains(res.Log, "makefile: 4 targets") || len(res.Warnings) != 0 || len(res.Ports) != 0 {
		t.Fatalf("res = %+v", res)
	}
	if len(m.DestroySessionCalls()) != 1 {
		t.Fatal("prover not destroyed")
	}
}

func TestProveSnapshotNoMakefile(t *testing.T) {
	m := mock.New()
	script(m, scripted{match: "make -pRrq", result: sandbox.ExecResult{Stdout: []byte("none\n")}})
	res, err := ProveSnapshot(context.Background(), testOptions(m), []string{"@base"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Log, "no Makefile") {
		t.Fatalf("res = %+v", res)
	}
}

func TestProveSnapshotRunsNoTargets(t *testing.T) {
	m := mock.New()
	if _, err := ProveSnapshot(context.Background(), testOptions(m), []string{"@base"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range execScripts(m) {
		if strings.Contains(c, "start-services.sh") {
			t.Fatalf("ran a start script: %s", c)
		}
		rest := strings.NewReplacer("make -pRrq", "", "command -v make", "").Replace(c)
		if strings.Contains(rest, "make ") {
			t.Fatalf("ran a make target: %s", c)
		}
	}
	for _, c := range m.PushFileCalls() {
		if strings.Contains(c.Path, "start-services.sh") {
			t.Fatalf("pushed a start script: %s", c.Path)
		}
	}
}

func TestProveSnapshotPushesSecretsNotInArgv(t *testing.T) {
	m := mock.New()
	o := testOptions(m)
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
	if i, j := indexOf(cmds, "ln -sfn"), indexOf(cmds, "make -pRrq"); i < 0 || j < 0 || i > j {
		t.Fatalf("secrets must be applied before the Makefile is read: %v", cmds)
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
