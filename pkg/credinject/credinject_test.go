package credinject

import (
	"context"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
)

type memCredStore struct {
	creds map[string]*store.Credential
}

func (m *memCredStore) Get(_ context.Context, name string) *store.Credential { return m.creds[name] }
func (m *memCredStore) Set(_ context.Context, name string, cred *store.Credential) error {
	m.creds[name] = cred
	return nil
}
func (m *memCredStore) Remove(_ context.Context, name string) error {
	delete(m.creds, name)
	return nil
}
func (m *memCredStore) List(_ context.Context) map[string]store.CredentialType {
	out := make(map[string]store.CredentialType, len(m.creds))
	for k, v := range m.creds {
		out[k] = v.Type
	}
	return out
}
func (m *memCredStore) Count(_ context.Context) int { return len(m.creds) }
func (m *memCredStore) Resolve(_ context.Context, name string) (string, string, error) {
	return store.ResolveCredentialHeader(name, m.Get(context.Background(), name), nil)
}
func (m *memCredStore) InvalidateToken(_ context.Context, _ string)                 {}
func (m *memCredStore) SetSecret(_ context.Context, _, _ string) error              { return nil }
func (m *memCredStore) SetSecretBatch(_ context.Context, _ map[string]string) error { return nil }
func (m *memCredStore) GetSecret(_ context.Context, _ string) string                { return "" }
func (m *memCredStore) RemoveSecret(_ context.Context, _ string) error              { return nil }
func (m *memCredStore) HasSecrets(_ context.Context) bool                           { return false }
func (m *memCredStore) SecretCount(_ context.Context) int                           { return 0 }
func (m *memCredStore) ListSecrets(_ context.Context) []string                      { return nil }
func (m *memCredStore) Reload(_ context.Context) error                              { return nil }

func TestBuildEnvGitHubDefault(t *testing.T) {
	creds := map[string]string{"github": "github-pat"}
	cs := &memCredStore{creds: map[string]*store.Credential{"github-pat": {Type: store.CredBearer, Token: "tok123"}}}
	resolved, err := ResolvePlatform(context.Background(), creds, cs)
	if err != nil {
		t.Fatal(err)
	}
	env, err := BuildEnv(context.Background(), creds, Normalize(creds, nil), resolved, cs, "suite")
	if err != nil {
		t.Fatal(err)
	}
	if env["GH_TOKEN"] != "tok123" {
		t.Fatalf("GH_TOKEN = %q, want tok123", env["GH_TOKEN"])
	}
}

func TestMaterializeFilesExecRawContent(t *testing.T) {
	content := "providers:\n  alpaca:\n    key: raw-secret\n"
	creds := map[string]string{"providers": "providers-file"}
	cs := &memCredStore{creds: map[string]*store.Credential{"providers-file": {Type: store.CredRawContent, Content: content}}}
	resolved, err := ResolvePlatform(context.Background(), creds, cs)
	if err != nil {
		t.Fatal(err)
	}
	inj := &CredentialInjection{Files: []FileInjection{{Credential: "providers", Path: "/root/app/providers.yaml", Field: "content"}}}
	var cmd string
	exec := func(command []string, _ map[string]string) ([]byte, []byte, int, error) {
		cmd = strings.Join(command, " ")
		return nil, nil, 0, nil
	}
	if err := MaterializeFilesExec(context.Background(), exec, creds, inj, resolved, cs, "suite"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cmd, "/root/app/providers.yaml") || !strings.Contains(cmd, "base64 -d") {
		t.Fatalf("unexpected command %q", cmd)
	}
}

func TestValidateFilePathsRejectsRelative(t *testing.T) {
	if err := ValidateFilePaths(CredentialInjection{Files: []FileInjection{{Path: "relative/path", Field: "value", Credential: "x"}}}); err == nil {
		t.Fatal("expected error for relative path")
	}
}

func TestParseCredentialInjectionMap(t *testing.T) {
	inj, err := ParseCredentialInjection(map[string]any{
		"env":   []any{map[string]any{"credential": "github", "var": "GH_TOKEN", "field": "token"}},
		"files": []any{map[string]any{"credential": "trading", "path": "/root/app/creds.yaml", "field": "value"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(inj.Env) != 1 || len(inj.Files) != 1 || inj.Files[0].Path != "/root/app/creds.yaml" {
		t.Fatalf("parsed = %+v", inj)
	}
}

func TestValidateSpecUnknownLogical(t *testing.T) {
	err := ValidateSpec(map[string]string{"github": "pat"}, &CredentialInjection{
		Files: []FileInjection{{Credential: "trading", Path: "/root/x.yaml", Field: "value"}},
	})
	if err == nil {
		t.Fatal("expected error for undeclared logical credential")
	}
}

func TestMissingCredentialFailsClosed(t *testing.T) {
	creds := map[string]string{"github": "absent"}
	cs := &memCredStore{creds: map[string]*store.Credential{}}
	if _, err := ResolvePlatform(context.Background(), creds, cs); err == nil {
		t.Fatal("expected error for missing credential")
	}
	inj := &CredentialInjection{Env: []EnvInjection{{Credential: "github", Field: "token", Var: "GH_TOKEN"}}}
	if _, err := BuildEnv(context.Background(), creds, inj, nil, cs, "s"); err == nil {
		t.Fatal("expected BuildEnv to fail closed")
	}
}

// A drill suite naming a daemon-only credential must not be able to
// materialize it into a sandbox.
func TestInjectionRefusesInternalCredential(t *testing.T) {
	name := store.InternalCredentialPrefix + "code-cloud-github"
	cs := &memCredStore{creds: map[string]*store.Credential{name: {Type: store.CredBearer, Token: "gho_internal_secret"}}}
	creds := map[string]string{"github": name}
	resolved, err := ResolvePlatform(context.Background(), creds, cs)
	if err == nil || resolved["github"] != nil {
		t.Fatalf("internal credential resolved for injection: %+v, %v", resolved, err)
	}
	inj := &CredentialInjection{Env: []EnvInjection{{Credential: "github", Field: "token", Var: "GH_TOKEN"}}}
	env, err := BuildEnv(context.Background(), creds, inj, resolved, cs, "p")
	if err == nil || env["GH_TOKEN"] != "" {
		t.Fatalf("internal credential injected into env: %v, %v", env, err)
	}
}
