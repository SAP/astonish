package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const fakeSecret = "sk-fake-secret-value"

// fakeSettings is an in-memory SettingsService.
type fakeSettings struct {
	mu        sync.Mutex
	providers map[string]ProviderEntry
	secrets   map[string]string
	def       [2]string
	start     func(DeviceAuthKind) (DevicePending, error)
	wait      func(ctx context.Context) (map[string]string, error)
	saves     int
}

func newFakeSettings() *fakeSettings {
	return &fakeSettings{providers: map[string]ProviderEntry{}, secrets: map[string]string{}}
}

func (f *fakeSettings) ProviderTypes() []ProviderType {
	return []ProviderType{{ID: "openai_compat", DisplayName: "OpenAI compatible", Auth: ProviderAuthAPIKey, Fields: []ProviderField{{Key: "base_url", Label: "Base URL"}, {Key: "api_key", Label: "API Key", Secret: true}}}}
}

func (f *fakeSettings) ListProviders(context.Context) ([]ProviderEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []ProviderEntry{}
	for _, p := range f.providers {
		p.IsDefault = p.Name == f.def[0]
		out = append(out, p)
	}
	return out, nil
}

func (f *fakeSettings) SaveProvider(_ context.Context, name, typeID string, fields map[string]string, create bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, exists := f.providers[name]
	if create && exists {
		return ErrProviderExists
	}
	if !create && !exists {
		return ErrProviderNotFound
	}
	if typeID == "bad" {
		return fmt.Errorf("%w: API Key is required", ErrInvalidProvider)
	}
	e := ProviderEntry{Name: name, Type: typeID, Fields: map[string]string{}, SecretsSet: map[string]bool{}}
	for k, v := range fields {
		if k == "api_key" || strings.Contains(k, "token") {
			if v != "" {
				f.secrets[name] = v
			}
			e.SecretsSet[k] = f.secrets[name] != ""
			continue
		}
		e.Fields[k] = v
	}
	f.providers[name] = e
	f.saves++
	return nil
}

func (f *fakeSettings) DeleteProvider(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.providers[name]; !ok {
		return ErrProviderNotFound
	}
	delete(f.providers, name)
	return nil
}

func (f *fakeSettings) TestProvider(_ context.Context, name string, draft *ProviderDraft) (ProviderTest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := f.secrets[name]
	if draft != nil {
		key = draft.Fields["api_key"]
	} else if _, ok := f.providers[name]; !ok {
		return ProviderTest{}, ErrProviderNotFound
	}
	if key == fakeSecret {
		return ProviderTest{OK: true, Message: "Connected"}, nil
	}
	return ProviderTest{OK: false, Message: "401 unauthorized"}, nil
}

func (f *fakeSettings) ListModels(_ context.Context, name string) ([]ModelInfo, error) {
	if name == "down" {
		return nil, errors.New("connection refused")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.providers[name]; !ok {
		return nil, ErrProviderNotFound
	}
	return []ModelInfo{{ID: "fake-a", Name: "fake-a"}}, nil
}

func (f *fakeSettings) SetDefault(_ context.Context, p, m string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.providers[p]; !ok {
		return ErrProviderNotFound
	}
	f.def = [2]string{p, m}
	return nil
}

func (f *fakeSettings) StartDeviceAuth(_ context.Context, kind DeviceAuthKind, _ string) (DevicePending, error) {
	if f.start != nil {
		return f.start(kind)
	}
	return DevicePending{UserCode: "WXYZ-0001", VerificationURL: "https://github.com/login/device", ExpiresIn: 60}, nil
}

func (f *fakeSettings) WaitDeviceAuth(ctx context.Context, _ DeviceAuthKind, _ DevicePending) (map[string]string, error) {
	if f.wait != nil {
		return f.wait(ctx)
	}
	return map[string]string{"github_token": "gho_token"}, nil
}

type settingsEngine struct {
	*runningEngine
	srv    *fakeSettings
	opened *[]string
	mu     *sync.Mutex
	gen    *atomicGen
}

type atomicGen struct {
	mu sync.Mutex
	v  uint64
}

func (g *atomicGen) set(v uint64) { g.mu.Lock(); g.v = v; g.mu.Unlock() }
func (g *atomicGen) get() uint64  { g.mu.Lock(); defer g.mu.Unlock(); return g.v }

func startSettingsEngine(t *testing.T, svc SettingsService) *settingsEngine {
	t.Helper()
	return startSettingsEngineWith(t, svc, nil)
}

func startSettingsEngineWith(t *testing.T, svc SettingsService, ext ExtensionsService) *settingsEngine {
	t.Helper()
	base := t.TempDir()
	pr, pw := io.Pipe()
	out := &lineWriter{first: make(chan string, 1)}
	done := make(chan error, 1)
	var mu sync.Mutex
	opened := []string{}
	op := func(name string, args []string, _ []string) error {
		mu.Lock()
		opened = append(opened, name+" "+strings.Join(args, " "))
		mu.Unlock()
		return nil
	}
	g := &atomicGen{}
	go func() {
		done <- Run(context.Background(), Options{Stdin: pr, Stdout: out, ConfigBase: base, Version: "test", Settings: svc, Extensions: ext, opener: op, configChanged: g.set})
	}()
	if _, err := fmt.Fprintf(pw, "%s\n", testToken); err != nil {
		t.Fatal(err)
	}
	var ready ReadyEvent
	select {
	case line := <-out.first:
		if err := json.Unmarshal([]byte(line), &ready); err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no ready line")
	}
	t.Cleanup(func() {
		_ = pw.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})
	fs, _ := svc.(*fakeSettings)
	return &settingsEngine{runningEngine: &runningEngine{base: fmt.Sprintf("http://127.0.0.1:%d", ready.Port), stdin: pw, done: done, config: base}, srv: fs, opened: &opened, mu: &mu, gen: g}
}

func (e *settingsEngine) call(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	resp := e.do(t, method, path, r, auth())
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestSettingsRoutes(t *testing.T) {
	e := startSettingsEngine(t, newFakeSettings())
	var all strings.Builder
	check := func(method, path, body string, want int) string {
		t.Helper()
		code, out := e.call(t, method, path, body)
		all.WriteString(out)
		if code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, code, out, want)
		}
		return out
	}
	if out := check("GET", pathProviders+"/types", "", 200); !strings.Contains(out, "openai_compat") {
		t.Fatalf("types = %s", out)
	}
	if out := check("GET", pathProviders, "", 200); !strings.Contains(out, `"providers":[]`) {
		t.Fatalf("empty list = %s", out)
	}
	gen0 := e.genForTest()
	check("POST", pathProviders, `{"name":"fake","type":"openai_compat","fields":{"base_url":"http://x","api_key":"`+fakeSecret+`"}}`, 201)
	if e.genForTest() == gen0 {
		t.Fatal("create did not bump the config generation")
	}
	check("POST", pathProviders, `{"name":"fake","type":"openai_compat","fields":{}}`, 409)
	check("POST", pathProviders, `{"name":"../x","type":"openai_compat"}`, 400)
	check("POST", pathProviders, `{"name":"b","type":"bad"}`, 400)
	gen1 := e.genForTest()
	out := check("GET", pathProviders, "", 200)
	if !strings.Contains(out, `"api_key":true`) {
		t.Fatalf("secretsSet missing: %s", out)
	}
	if e.genForTest() != gen1 {
		t.Fatal("a read bumped the config generation")
	}
	if out := check("POST", pathProviders+"/test", `{"name":"fake"}`, 200); !strings.Contains(out, `"ok":true`) {
		t.Fatalf("test = %s", out)
	}
	if out := check("POST", pathProviders+"/test", `{"type":"openai_compat","fields":{"api_key":"nope"}}`, 200); !strings.Contains(out, `"ok":false`) {
		t.Fatalf("draft test = %s", out)
	}
	check("POST", pathProviders+"/test", `{}`, 400)
	check("POST", pathProviders+"/test", `{"name":"ghost"}`, 404)
	check("PUT", pathProviders+"/fake", `{"fields":{"base_url":"http://y","api_key":""}}`, 200)
	check("PUT", pathProviders+"/ghost", `{"fields":{}}`, 404)
	if out := check("GET", pathProviders+"/fake/models", "", 200); !strings.Contains(out, "fake-a") {
		t.Fatalf("models = %s", out)
	}
	check("GET", pathProviders+"/ghost/models", "", 404)
	e.srv.providers["down"] = ProviderEntry{Name: "down"}
	check("GET", pathProviders+"/down/models", "", 502)
	check("PUT", pathConfigDefault, `{"provider":"ghost","model":"m"}`, 400)
	check("PUT", pathConfigDefault, `{"provider":"fake","model":""}`, 400)
	if out := check("PUT", pathConfigDefault, `{"provider":"fake","model":"fake-a"}`, 200); !strings.Contains(out, "needsSetup") {
		t.Fatalf("default = %s", out)
	}
	check("DELETE", pathProviders+"/fake", "", 204)
	check("DELETE", pathProviders+"/fake", "", 404)
	if strings.Contains(all.String(), fakeSecret) {
		t.Fatal("a response contained the secret")
	}
}

func (e *settingsEngine) genForTest() uint64 { return e.gen.get() }

func TestSettingsRoutesWithoutService(t *testing.T) {
	e := startEngine(t)
	for _, p := range []string{pathProviders, pathProviders + "/types"} {
		resp := e.do(t, http.MethodGet, p, nil, auth())
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("%s = %d", p, resp.StatusCode)
		}
	}
}
