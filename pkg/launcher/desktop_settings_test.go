package launcher

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/engine"
)

const desktopTestKey = "sk-desktop-secret-42"

// fakeOpenAIModels serves /v1/models and requires the test key.
func fakeOpenAIModels(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+desktopTestKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"fake-b","object":"model"},{"id":"fake-a","object":"model"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newDesktopSettingsForTest(t *testing.T) (*DesktopSettings, string) {
	t.Helper()
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	dir, err := config.ConfigDirFromBase(base)
	if err != nil {
		t.Fatal(err)
	}
	return NewDesktopSettings(base, nil), dir
}

func readConfigYAML(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDesktopSettingsProviderTypes(t *testing.T) {
	s := NewDesktopSettings(t.TempDir(), nil)
	auth := map[string]engine.ProviderAuthKind{}
	rec := map[string]bool{}
	for _, ty := range s.ProviderTypes() {
		auth[ty.ID] = ty.Auth
		rec[ty.ID] = ty.Recommended
	}
	for id, want := range map[string]engine.ProviderAuthKind{
		"copilot_oauth": engine.ProviderAuthDeviceCode, "xai_oauth": engine.ProviderAuthDeviceCode,
		"ollama": engine.ProviderAuthNone, "openai": engine.ProviderAuthAPIKey, "openai_compat": engine.ProviderAuthAPIKey,
	} {
		if auth[id] != want {
			t.Errorf("%s auth = %q, want %q", id, auth[id], want)
		}
	}
	if !rec["anthropic"] || rec["poe"] {
		t.Errorf("recommended = %v", rec)
	}
}

func TestDesktopSettingsProviderLifecycle(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	srv := fakeOpenAIModels(t)
	ctx := context.Background()

	if err := s.SaveProvider(ctx, "fake", "openai_compat", map[string]string{"base_url": srv.URL + "/v1", "api_key": desktopTestKey}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProvider(ctx, "fake", "openai_compat", map[string]string{"base_url": srv.URL + "/v1", "api_key": "x"}, true); !errors.Is(err, engine.ErrProviderExists) {
		t.Fatalf("duplicate = %v", err)
	}
	if y := readConfigYAML(t, dir); strings.Contains(y, desktopTestKey) || strings.Contains(y, "api_key") {
		t.Fatalf("config.yaml holds the key:\n%s", y)
	}
	list, err := s.ListProviders(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v %v", list, err)
	}
	e := list[0]
	if e.Fields["api_key"] != "" || !e.SecretsSet["api_key"] || e.Fields["base_url"] == "" || e.Type != "openai_compat" {
		t.Fatalf("entry = %+v", e)
	}

	res, err := s.TestProvider(ctx, "fake", nil)
	if err != nil || !res.OK {
		t.Fatalf("test = %+v %v", res, err)
	}
	bad, err := s.TestProvider(ctx, "", &engine.ProviderDraft{Type: "openai_compat", Fields: map[string]string{"base_url": srv.URL + "/v1", "api_key": "wrong"}})
	if err != nil || bad.OK {
		t.Fatalf("bad test = %+v %v", bad, err)
	}
	if strings.Contains(bad.Message, "wrong") {
		t.Fatalf("message echoes the key: %q", bad.Message)
	}
	models, err := s.ListModels(ctx, "fake")
	if err != nil || len(models) != 2 || models[0].ID != "fake-a" {
		t.Fatalf("models = %+v %v", models, err)
	}

	// Edit with a blank key keeps the stored key.
	if err := s.SaveProvider(ctx, "fake", "openai_compat", map[string]string{"base_url": srv.URL + "/v1", "api_key": ""}, false); err != nil {
		t.Fatal(err)
	}
	if res, _ := s.TestProvider(ctx, "fake", nil); !res.OK {
		t.Fatalf("after blank edit: %+v", res)
	}
	if err := s.SaveProvider(ctx, "ghost", "openai", map[string]string{"api_key": "x"}, false); !errors.Is(err, engine.ErrProviderNotFound) {
		t.Fatalf("edit unknown = %v", err)
	}

	if err := s.SetDefault(ctx, "nope", "m"); !errors.Is(err, engine.ErrProviderNotFound) {
		t.Fatalf("default unknown = %v", err)
	}
	if err := s.SetDefault(ctx, "fake", "fake-a"); err != nil {
		t.Fatal(err)
	}
	sum, err := engine.LoadConfigSummary(s.base)
	if err != nil || !sum.Configured || sum.NeedsSetup || sum.DefaultProviderType != "openai_compat" {
		t.Fatalf("summary = %+v %v", sum, err)
	}

	if err := s.DeleteProvider(ctx, "fake"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProvider(ctx, "fake"); !errors.Is(err, engine.ErrProviderNotFound) {
		t.Fatalf("delete again = %v", err)
	}
	cs, err := credentials.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cs.GetSecret("provider.fake.api_key") != "" {
		t.Fatal("secret survived delete")
	}
	if sum, _ := engine.LoadConfigSummary(s.base); !sum.NeedsSetup {
		t.Fatalf("summary after delete = %+v", sum)
	}
}

func TestDesktopSettingsMigratesPlaintextKeyOnEdit(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	srv := fakeOpenAIModels(t)
	legacy := &config.AppConfig{Providers: map[string]config.ProviderConfig{
		"old": {"type": "openai_compat", "base_url": srv.URL + "/v1", "api_key": desktopTestKey},
	}}
	if err := config.SaveAppConfigTo(s.base, legacy); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListProviders(context.Background())
	if len(list) != 1 || !list[0].SecretsSet["api_key"] || list[0].Fields["api_key"] != "" {
		t.Fatalf("legacy list = %+v", list)
	}
	if err := s.SaveProvider(context.Background(), "old", "openai_compat", map[string]string{"base_url": srv.URL + "/v1"}, false); err != nil {
		t.Fatal(err)
	}
	if y := readConfigYAML(t, dir); strings.Contains(y, desktopTestKey) {
		t.Fatalf("plaintext key not migrated:\n%s", y)
	}
	cs, _ := credentials.Open(dir)
	if cs.GetSecret("provider.old.api_key") != desktopTestKey {
		t.Fatal("key not in store")
	}
}

func TestDesktopSettingsDeviceAuthInjected(t *testing.T) {
	s, _ := newDesktopSettingsForTest(t)
	s.startDevice = func(context.Context, engine.DeviceAuthKind, string) (engine.DevicePending, error) {
		return engine.DevicePending{UserCode: "ABCD-1234", VerificationURL: "https://example.com/device"}, nil
	}
	s.waitDevice = func(context.Context, engine.DeviceAuthKind, engine.DevicePending) (map[string]string, error) {
		return map[string]string{"github_token": "gho_x", "client_id": "cid"}, nil
	}
	p, err := s.StartDeviceAuth(context.Background(), engine.DeviceAuthCopilot, "")
	if err != nil || p.UserCode != "ABCD-1234" {
		t.Fatalf("start = %+v %v", p, err)
	}
	fields, err := s.WaitDeviceAuth(context.Background(), engine.DeviceAuthCopilot, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProvider(context.Background(), "gh", "copilot_oauth", fields, true); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListProviders(context.Background())
	if len(list) != 1 || !list[0].SecretsSet["github_token"] || list[0].Fields["github_token"] != "" {
		t.Fatalf("list = %+v", list)
	}
	// Without tokens, a device-code provider cannot be added directly.
	if err := s.SaveProvider(context.Background(), "gh2", "copilot_oauth", nil, true); !errors.Is(err, engine.ErrInvalidProvider) {
		t.Fatalf("no tokens = %v", err)
	}
}
