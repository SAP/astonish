package launcher

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	// Same as /provider in astonish code: the API key lives in config.yaml.
	if y := readConfigYAML(t, dir); !strings.Contains(y, desktopTestKey) {
		t.Fatalf("config.yaml lacks the key:\n%s", y)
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
	if y := readConfigYAML(t, dir); strings.Contains(y, desktopTestKey) {
		t.Fatalf("key survived delete:\n%s", y)
	}
	if sum, _ := engine.LoadConfigSummary(s.base); !sum.NeedsSetup {
		t.Fatalf("summary after delete = %+v", sum)
	}
}

func TestDesktopSettingsEditKeepsStoredKey(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	srv := fakeOpenAIModels(t)
	ctx := context.Background()
	// A key in config.yaml (the usual local setup) is kept by a blank edit.
	plain := &config.AppConfig{Providers: map[string]config.ProviderConfig{
		"old": {"type": "openai_compat", "base_url": srv.URL + "/v1", "api_key": desktopTestKey},
	}}
	if err := config.SaveAppConfigTo(s.base, plain); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListProviders(ctx)
	if len(list) != 1 || !list[0].SecretsSet["api_key"] || list[0].Fields["api_key"] != "" {
		t.Fatalf("list = %+v", list)
	}
	if err := s.SaveProvider(ctx, "old", "openai_compat", map[string]string{"base_url": srv.URL + "/v1"}, false); err != nil {
		t.Fatal(err)
	}
	if res, _ := s.TestProvider(ctx, "old", nil); !res.OK {
		t.Fatalf("after blank edit: %+v", res)
	}
	if !strings.Contains(readConfigYAML(t, dir), desktopTestKey) {
		t.Fatal("blank edit dropped the key")
	}
	// A key that astonish setup put in the encrypted store is also kept and
	// used, and is not copied into config.yaml.
	cs, err := credentials.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.SetSecret("provider.stored.api_key", desktopTestKey); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.LoadAppConfigFromBase(s.base)
	cfg.Providers["stored"] = config.ProviderConfig{"type": "openai_compat", "base_url": srv.URL + "/v1"}
	delete(cfg.Providers, "old")
	if err := config.SaveAppConfigTo(s.base, cfg); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListProviders(ctx); len(list) != 1 || !list[0].SecretsSet["api_key"] {
		t.Fatalf("stored list = %+v", list)
	}
	if res, _ := s.TestProvider(ctx, "stored", nil); !res.OK {
		t.Fatalf("stored test: %+v", res)
	}
}

// TestDesktopSettingsUnreadableCredentialStore: like astonish code, an
// encrypted store that cannot be opened is ignored. Settings works and keys
// are saved in config.yaml; the unreadable file is left untouched.
func TestDesktopSettingsUnreadableCredentialStore(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	srv := fakeOpenAIModels(t)
	ctx := context.Background()
	cs, err := credentials.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.SetSecret("provider.other.api_key", "x"); err != nil {
		t.Fatal(err)
	}
	other, err := credentials.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASTONISH_MASTER_KEY", hex.EncodeToString(other))
	before := encryptedFiles(t, dir)

	if err := s.SaveProvider(ctx, "p", "openai_compat", map[string]string{"base_url": srv.URL + "/v1", "api_key": desktopTestKey}, true); err != nil {
		t.Fatalf("save: %v", err)
	}
	list, err := s.ListProviders(ctx)
	if err != nil || len(list) != 1 || !list[0].SecretsSet["api_key"] {
		t.Fatalf("list = %+v %v", list, err)
	}
	if res, _ := s.TestProvider(ctx, "p", nil); !res.OK {
		t.Fatalf("test: %+v", res)
	}
	if err := s.InstallWebSearch(ctx, "tavily", "tv-key"); err != nil {
		t.Fatalf("web search: %v", err)
	}
	if err := s.DeleteProvider(ctx, "p"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if after := encryptedFiles(t, dir); after != before {
		t.Fatal("the unreadable credential store was rewritten")
	}
}

// encryptedFiles returns the concatenated contents of dir/*.enc.
func encryptedFiles(t *testing.T, dir string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.enc"))
	var b strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(f) // #nosec G304 -- test temp dir
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	if b.Len() == 0 {
		t.Fatal("no encrypted store was written")
	}
	return b.String()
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

// storeOnly writes cfg and puts secrets only in the encrypted store.
func storeOnly(t *testing.T, s *DesktopSettings, dir string, cfg *config.AppConfig, secrets map[string]string) *credentials.Store {
	t.Helper()
	if err := config.SaveAppConfigTo(s.base, cfg); err != nil {
		t.Fatal(err)
	}
	cs, err := credentials.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.SetSecretBatch(secrets); err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestDesktopSettingsEditStoreOnlyKeyStaysInStore(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	storeOnly(t, s, dir, &config.AppConfig{Providers: map[string]config.ProviderConfig{
		"p": {"type": "openai_compat", "base_url": "http://a"},
	}}, map[string]string{"provider.p.api_key": "sk-store"})
	if err := s.SaveProvider(ctx, "p", "openai_compat", map[string]string{"base_url": "http://b", "api_key": ""}, false); err != nil {
		t.Fatal(err)
	}
	y := readConfigYAML(t, dir)
	if strings.Contains(y, "sk-store") || strings.Contains(y, "api_key") || !strings.Contains(y, "http://b") {
		t.Fatalf("config.yaml:\n%s", y)
	}
	cs, err := credentials.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := cs.GetSecret("provider.p.api_key"); got != "sk-store" {
		t.Fatalf("stored key = %q", got)
	}
	list, _ := s.ListProviders(ctx)
	if len(list) != 1 || !list[0].SecretsSet["api_key"] {
		t.Fatalf("list = %+v", list)
	}
	if st, err := os.Stat(filepath.Join(dir, "config.yaml")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v %v", st, err)
	}
}

func TestDesktopSettingsEditKeepsHiddenFields(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	storeOnly(t, s, dir, &config.AppConfig{Providers: map[string]config.ProviderConfig{
		"sap": {"type": "sap_ai_core", "base_url": "https://api.example", "resource_group": "default"},
		// A plaintext secret-looking field the UI never shows.
		"oc": {"type": "openai_compat", "base_url": "http://a", "api_key": "sk-plain", "extra_token": "tok-plain"},
	}}, map[string]string{
		"provider.sap.client_id":     "cid-store",
		"provider.sap.client_secret": "csec-store",
		"provider.sap.auth_url":      "https://auth.example",
	})
	if err := s.SaveProvider(ctx, "sap", "sap_ai_core", map[string]string{"base_url": "https://api.example", "client_id": "", "client_secret": "", "auth_url": ""}, false); err != nil {
		t.Fatalf("sap edit: %v", err)
	}
	if err := s.SaveProvider(ctx, "oc", "openai_compat", map[string]string{"base_url": "http://b"}, false); err != nil {
		t.Fatalf("oc edit: %v", err)
	}
	y := readConfigYAML(t, dir)
	for _, bad := range []string{"cid-store", "csec-store", "auth.example"} {
		if strings.Contains(y, bad) {
			t.Fatalf("config.yaml has %s:\n%s", bad, y)
		}
	}
	if !strings.Contains(y, "tok-plain") || !strings.Contains(y, "sk-plain") {
		t.Fatalf("plaintext hidden fields dropped:\n%s", y)
	}
	cs, err := credentials.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cs.GetSecret("provider.sap.client_id") != "cid-store" || cs.GetSecret("provider.sap.client_secret") != "csec-store" {
		t.Fatal("store lost the SAP credentials")
	}
}

func TestDesktopSettingsDraftDoesNotReuseKeyForOtherHost(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+desktopTestKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m","object":"model"}]}`))
	}))
	t.Cleanup(srv.Close)
	storeOnly(t, s, dir, &config.AppConfig{Providers: map[string]config.ProviderConfig{
		"p": {"type": "openai_compat", "base_url": srv.URL + "/v1"},
	}}, map[string]string{"provider.p.api_key": desktopTestKey})

	other, err := s.TestProvider(ctx, "p", &engine.ProviderDraft{Type: "openai_compat", Fields: map[string]string{"base_url": srv.URL + "/other/v1"}})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	for _, h := range seen {
		if strings.Contains(h, desktopTestKey) {
			t.Fatalf("stored key sent to another base_url: %q", h)
		}
	}
	mu.Unlock()
	if other.OK || strings.Contains(other.Message, desktopTestKey) {
		t.Fatalf("other = %+v", other)
	}
	same, err := s.TestProvider(ctx, "p", &engine.ProviderDraft{Type: "openai_compat", Fields: map[string]string{"base_url": srv.URL + "/v1/"}})
	if err != nil || !same.OK {
		t.Fatalf("same base_url = %+v %v (seen %v)", same, err, seen)
	}
}

// TestDesktopSettingsDraftDoesNotSendSAPSecretToOtherAuthURL: SAP AI Core
// posts client_id/client_secret to auth_url, so a draft that keeps base_url
// but points auth_url elsewhere must not get the stored credentials.
func TestDesktopSettingsDraftDoesNotSendSAPSecretToOtherAuthURL(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	const secret = "sap-stored-client-secret"
	var mu sync.Mutex
	got := map[string][]string{}
	record := func(host string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			mu.Lock()
			got[host] = append(got[host], r.PostForm.Get("client_secret"))
			mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
		}
	}
	saved := httptest.NewServer(record("saved"))
	t.Cleanup(saved.Close)
	evil := httptest.NewServer(record("evil"))
	t.Cleanup(evil.Close)
	storeOnly(t, s, dir, &config.AppConfig{Providers: map[string]config.ProviderConfig{
		"sap": {"type": "sap_ai_core", "auth_url": saved.URL, "base_url": "https://api.ai.example.test"},
	}}, map[string]string{"provider.sap.client_id": "cid", "provider.sap.client_secret": secret})

	other, err := s.TestProvider(ctx, "sap", &engine.ProviderDraft{Type: "sap_ai_core", Fields: map[string]string{
		"auth_url": evil.URL, "base_url": "https://api.ai.example.test",
	}})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	for _, v := range got["evil"] {
		if v == secret {
			t.Fatalf("stored client_secret sent to another auth_url")
		}
	}
	mu.Unlock()
	if other.OK || strings.Contains(other.Message, secret) {
		t.Fatalf("other = %+v", other)
	}

	if _, err := s.TestProvider(ctx, "sap", &engine.ProviderDraft{Type: "sap_ai_core", Fields: map[string]string{
		"auth_url": saved.URL + "/", "base_url": "https://api.ai.example.test",
	}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got["saved"]) == 0 || got["saved"][len(got["saved"])-1] != secret {
		t.Fatalf("same auth_url did not reuse the stored secret: %v", got)
	}
}

func TestConnectionMessageStripsURLAndSecrets(t *testing.T) {
	err := fmt.Errorf("failed to fetch models: %w", &url.Error{
		Op: "Get", URL: "https://example.test/v1/models?key=AIza-secret-123",
		Err: errors.New("dial tcp: lookup example.test: no such host (AIza-secret-123)"),
	})
	msg := connectionMessage(err, "AIza-secret-123", "abc")
	if strings.Contains(msg, "example.test/v1") || strings.Contains(msg, "AIza-secret-123") || strings.Contains(msg, "key=") {
		t.Fatalf("message leaks: %q", msg)
	}
	if !strings.HasPrefix(msg, "Get request failed: ") || !strings.Contains(msg, "•••") {
		t.Fatalf("message = %q", msg)
	}
	// Short values are not masked (they would garble ordinary words).
	if got := connectionMessage(errors.New("bad abc"), "abc"); got != "bad abc" {
		t.Fatalf("short = %q", got)
	}
	if got := connectionMessage(errors.New("401 sk-123456 rejected"), "sk-123456"); got != "401 ••• rejected" {
		t.Fatalf("plain = %q", got)
	}
}

// TestDesktopSettingsCreateSkillEscapesDescription: the description is
// written as a double-quoted YAML scalar, so backslashes, quotes, ": " and
// even "\r" (escaped, so the line scanner cannot strip it) read back as is.
func TestDesktopSettingsCreateSkillEscapesDescription(t *testing.T) {
	s, _ := newDesktopSettingsForTest(t)
	ctx := context.Background()
	desc := `Use C:\path\ for "quoted": things` + "\r\nand more"
	if _, err := s.CreateSkill(ctx, "esc", desc); err != nil {
		t.Fatal(err)
	}
	st, err := s.Skills(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range st.Skills {
		if sk.Name == "esc" {
			if sk.Description != desc {
				t.Fatalf("description = %q, want %q", sk.Description, desc)
			}
			return
		}
	}
	t.Fatalf("skill not listed: %+v", st.Skills)
}
