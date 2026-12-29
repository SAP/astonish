package launcher

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/engine"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/tui/backend"
)

// DesktopSettings implements engine.SettingsService over the same config.yaml
// and encrypted credential store `astonish code` uses. Every operation reloads
// the configuration from disk (under mu), so edits made by the TUI meanwhile
// are never overwritten, and runs the TUI's own provider admin code through a
// short-lived localAgentBackend.
type DesktopSettings struct {
	base string
	env  func() []string

	mu sync.Mutex

	// startDevice / waitDevice replace the real device-code flows (tests).
	startDevice func(ctx context.Context, kind engine.DeviceAuthKind, clientID string) (engine.DevicePending, error)
	waitDevice  func(ctx context.Context, kind engine.DeviceAuthKind, p engine.DevicePending) (map[string]string, error)

	// codegraph tracks index builds started from Settings (extensions).
	codegraph codegraphJobs
	// codegraphInit / lookNpx replace the index build and npx lookup (tests).
	codegraphInit func(ctx context.Context, dir string, env []string) (string, error)
	lookNpx       func(env []string) bool
}

// NewDesktopSettings returns the desktop settings service for configBase
// ("" = the user's config folder). env returns the login environment used
// for tools started on the user's behalf; nil uses the process environment.
func NewDesktopSettings(configBase string, env func() []string) *DesktopSettings {
	return &DesktopSettings{base: configBase, env: env}
}

var _ engine.SettingsService = (*DesktopSettings)(nil)

// recommendedProviders are offered first in setup.
var recommendedProviders = map[string]bool{
	"anthropic": true, "openai": true, "copilot_oauth": true, "gemini": true, "openrouter": true, "ollama": true,
}

func providerAuthKind(typeID string) engine.ProviderAuthKind {
	switch typeID {
	case "xai_oauth", "copilot_oauth":
		return engine.ProviderAuthDeviceCode
	case "ollama", "lm_studio":
		return engine.ProviderAuthNone
	}
	return engine.ProviderAuthAPIKey
}

// admin is one loaded configuration plus a backend that edits it.
type desktopAdmin struct {
	cfg   *config.AppConfig
	store *credentials.Store
	// storeErr is set when the credential store exists but cannot be opened
	// (for example it was encrypted with another key). Reads then continue
	// without stored secrets; writes that need the store are refused, so the
	// unreadable file is never overwritten and no key falls back to
	// config.yaml.
	storeErr error
	b        *localAgentBackend
}

// secret returns a stored secret, or "" when the store is unavailable.
func (a *desktopAdmin) secret(key string) string {
	if a.store == nil {
		return ""
	}
	return a.store.GetSecret(key)
}

// requireStore refuses a write that needs the credential store.
func (a *desktopAdmin) requireStore() error {
	if a.store != nil {
		return nil
	}
	return fmt.Errorf("%w: %v", engine.ErrCredentialStoreUnavailable, a.storeErr)
}

// load reloads config and the credential store. Callers hold s.mu.
func (s *DesktopSettings) load() (*desktopAdmin, error) {
	cfg, err := config.LoadAppConfigFromBase(s.base)
	if err != nil {
		return nil, fmt.Errorf("the Astonish configuration file could not be parsed: %w", err)
	}
	if cfg.Providers == nil {
		cfg.Providers = map[string]config.ProviderConfig{}
	}
	dir, err := config.ConfigDirFromBase(s.base)
	if err != nil {
		return nil, err
	}
	// Like astonish code (chat_factory), an unreadable store does not stop
	// the configuration from loading.
	store, storeErr := credentials.Open(dir)
	if storeErr != nil {
		store = nil
	}
	b := &localAgentBackend{
		appConfig:              cfg,
		originalSandboxEnabled: cfg.Sandbox.Enabled,
		result:                 &ChatFactoryResult{CredentialStore: store},
	}
	return &desktopAdmin{cfg: cfg, store: store, storeErr: storeErr, b: b}, nil
}

func catalogType(typeID string) *backend.ProviderTypeInfo {
	for _, t := range codeProviderTypes() {
		if t.ID == typeID {
			t := t
			return &t
		}
	}
	return nil
}

// secretKeys returns the secret field keys of a provider type, including OAuth
// tokens and the keys the credential store migration treats as secret.
func secretKeys(typeID string) map[string]bool {
	out := map[string]bool{}
	if t := catalogType(typeID); t != nil {
		for _, f := range t.Fields {
			if f.Secret {
				out[f.Key] = true
			}
		}
	}
	switch typeID {
	case "xai_oauth":
		out["access_token"], out["refresh_token"], out["expires_at"] = true, true, true
	case "copilot_oauth":
		out["github_token"] = true
	}
	return out
}

// looksSecret masks unknown keys that are probably credentials.
func looksSecret(key string) bool {
	k := strings.ToLower(key)
	for _, w := range []string{"key", "secret", "token", "password"} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

func (s *DesktopSettings) ProviderTypes() []engine.ProviderType {
	cat := codeProviderTypes()
	out := make([]engine.ProviderType, 0, len(cat))
	for _, t := range cat {
		fields := make([]engine.ProviderField, 0, len(t.Fields))
		for _, f := range t.Fields {
			fields = append(fields, engine.ProviderField{Key: f.Key, Label: f.Label, Default: f.Default, Secret: f.Secret, Optional: f.Optional})
		}
		out = append(out, engine.ProviderType{
			ID: t.ID, DisplayName: t.DisplayName, Auth: providerAuthKind(t.ID),
			Fields: fields, Recommended: recommendedProviders[t.ID],
		})
	}
	return out
}

func (s *DesktopSettings) ListProviders(context.Context) ([]engine.ProviderEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.load()
	if err != nil {
		return nil, err
	}
	out := []engine.ProviderEntry{}
	for name, inst := range a.cfg.Providers {
		if name == "" || strings.HasPrefix(name, "__") {
			continue
		}
		typeID := config.GetProviderType(name, inst)
		secret := secretKeys(typeID)
		e := engine.ProviderEntry{
			Name: name, Type: typeID, DisplayName: provider.GetProviderDisplayName(typeID),
			Fields: map[string]string{}, SecretsSet: map[string]bool{},
			IsDefault: name == a.cfg.General.DefaultProvider,
		}
		if e.DisplayName == "" {
			e.DisplayName = typeID
		}
		for k, v := range inst {
			if k == "type" || v == "" || secret[k] || looksSecret(k) {
				continue
			}
			e.Fields[k] = v
		}
		for k := range secret {
			if inst[k] != "" || a.secret("provider."+name+"."+k) != "" {
				e.SecretsSet[k] = true
			}
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// invalid wraps validation errors from AddProvider.
func invalid(err error) error {
	msg := err.Error()
	if strings.Contains(msg, "is required") || strings.Contains(msg, "unknown provider type") {
		return fmt.Errorf("%w: %s", engine.ErrInvalidProvider, msg)
	}
	return err
}

func (s *DesktopSettings) SaveProvider(ctx context.Context, name, typeID string, fields map[string]string, create bool) error {
	if !engine.ValidProviderName(name) || strings.HasPrefix(name, "__") {
		return fmt.Errorf("%w: invalid provider name", engine.ErrInvalidProvider)
	}
	if catalogType(typeID) == nil {
		return fmt.Errorf("%w: unknown provider type %q", engine.ErrInvalidProvider, typeID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.load()
	if err != nil {
		return err
	}
	cur, exists := a.cfg.Providers[name]
	if create && exists {
		return engine.ErrProviderExists
	}
	if !create && !exists {
		return engine.ErrProviderNotFound
	}
	if len(secretKeys(typeID)) > 0 {
		if err := a.requireStore(); err != nil {
			return err
		}
	}
	in := make(map[string]string, len(fields))
	for k, v := range fields {
		in[k] = v
	}
	if !create {
		if t := config.GetProviderType(name, cur); t != "" {
			typeID = t
		}
		// An empty secret keeps the stored value (credential store first,
		// then a legacy plaintext value, which then moves to the store).
		for k := range secretKeys(typeID) {
			if strings.TrimSpace(in[k]) != "" {
				continue
			}
			if v := a.secret("provider." + name + "." + k); v != "" {
				in[k] = v
			} else if v := cur[k]; v != "" {
				in[k] = v
			}
		}
		// Keep the existing client_id of OAuth providers when not given.
		if in["client_id"] == "" && cur["client_id"] != "" {
			in["client_id"] = cur["client_id"]
		}
	}
	// Device-code providers are added by the sign-in flow, which supplies the
	// tokens; without them AddProvider would start an interactive flow.
	if providerAuthKind(typeID) == engine.ProviderAuthDeviceCode {
		token := "github_token"
		if typeID == "xai_oauth" {
			token = "access_token"
		}
		if strings.TrimSpace(in[token]) == "" {
			return fmt.Errorf("%w: sign in to add this provider", engine.ErrInvalidProvider)
		}
	}
	if err := a.b.AddProvider(ctx, name, typeID, in); err != nil {
		return invalid(err)
	}
	return nil
}

func (s *DesktopSettings) DeleteProvider(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.load()
	if err != nil {
		return err
	}
	if err := a.requireStore(); err != nil {
		// Removing would leave the provider's secrets behind in the store.
		return err
	}
	if err := a.b.RemoveProvider(ctx, name); err != nil {
		if strings.Contains(err.Error(), "is not configured") {
			return engine.ErrProviderNotFound
		}
		return err
	}
	return nil
}

// resolved returns a copy of the config with stored secrets filled in, so
// provider calls see real keys. The copy is never saved.
func (a *desktopAdmin) resolved() *config.AppConfig {
	tmp := *a.cfg
	tmp.Providers = make(map[string]config.ProviderConfig, len(a.cfg.Providers))
	for name, inst := range a.cfg.Providers {
		cp := make(config.ProviderConfig, len(inst))
		for k, v := range inst {
			cp[k] = v
		}
		tmp.Providers[name] = cp
	}
	config.InjectProviderSecretsToConfig(&tmp, a.secret)
	// OAuth tokens are not in providerSecretKeys for every type.
	for name, inst := range tmp.Providers {
		for k := range secretKeys(config.GetProviderType(name, inst)) {
			if inst[k] == "" {
				if v := a.secret("provider." + name + "." + k); v != "" {
					inst[k] = v
				}
			}
		}
	}
	return &tmp
}

const draftProviderName = "__test__"

func (s *DesktopSettings) TestProvider(ctx context.Context, name string, draft *engine.ProviderDraft) (engine.ProviderTest, error) {
	s.mu.Lock()
	a, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return engine.ProviderTest{}, err
	}
	cfg := a.resolved()
	s.mu.Unlock()
	target := name
	if draft != nil {
		t := catalogType(draft.Type)
		if t == nil {
			return engine.ProviderTest{}, fmt.Errorf("%w: unknown provider type %q", engine.ErrInvalidProvider, draft.Type)
		}
		inst := config.ProviderConfig{"type": draft.Type}
		for _, f := range t.Fields {
			if v := strings.TrimSpace(draft.Fields[f.Key]); v != "" {
				inst[f.Key] = v
			} else if f.Default != "" {
				inst[f.Key] = f.Default
			}
		}
		// Testing an edit of a saved provider: blank secrets use the stored ones.
		if cur, ok := cfg.Providers[name]; ok && name != "" {
			for k := range secretKeys(draft.Type) {
				if inst[k] == "" && cur[k] != "" {
					inst[k] = cur[k]
				}
			}
		}
		target = draftProviderName
		cfg.Providers[target] = inst
	} else if _, ok := cfg.Providers[name]; !ok {
		return engine.ProviderTest{}, engine.ErrProviderNotFound
	}
	models, err := provider.ListModelsForProvider(ctx, target, cfg)
	if err != nil {
		return engine.ProviderTest{OK: false, Message: connectionMessage(err)}, nil
	}
	msg := "Connected"
	if n := len(models); n > 0 {
		msg = fmt.Sprintf("Connected — %d models available", n)
	}
	return engine.ProviderTest{OK: true, Message: msg}, nil
}

// connectionMessage shortens a provider error for the UI.
func connectionMessage(err error) string {
	msg := err.Error()
	if errors.Is(err, context.DeadlineExceeded) {
		return "The provider did not answer in time."
	}
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	return msg
}

func (s *DesktopSettings) ListModels(ctx context.Context, name string) ([]engine.ModelInfo, error) {
	s.mu.Lock()
	a, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	cfg := a.resolved()
	s.mu.Unlock()
	if _, ok := cfg.Providers[name]; !ok {
		return nil, engine.ErrProviderNotFound
	}
	ids, err := provider.ListModelsForProvider(ctx, name, cfg)
	if err != nil {
		return nil, errors.New(connectionMessage(err))
	}
	sort.Strings(ids)
	out := make([]engine.ModelInfo, 0, len(ids))
	for _, id := range ids {
		out = append(out, engine.ModelInfo{ID: id, Name: id})
	}
	return out, nil
}

func (s *DesktopSettings) SetDefault(_ context.Context, providerName, model string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.load()
	if err != nil {
		return err
	}
	if _, ok := a.cfg.Providers[providerName]; !ok {
		return engine.ErrProviderNotFound
	}
	a.cfg.General.DefaultProvider = providerName
	a.cfg.General.DefaultModel = model
	return a.b.saveAppConfig()
}

// CredentialStoreError reports why the credential store cannot be used (nil
// when it opens or does not exist yet).
func (s *DesktopSettings) CredentialStoreError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.load()
	if err != nil {
		return nil
	}
	return a.storeErr
}

func (s *DesktopSettings) StartDeviceAuth(ctx context.Context, kind engine.DeviceAuthKind, clientID string) (engine.DevicePending, error) {
	if s.startDevice != nil {
		return s.startDevice(ctx, kind, clientID)
	}
	b := &localAgentBackend{}
	switch kind {
	case engine.DeviceAuthCopilot:
		p, err := b.StartCopilotOAuth(ctx, clientID)
		if err != nil {
			return engine.DevicePending{}, err
		}
		return engine.DevicePending{ClientID: p.ClientID, DeviceCode: p.DeviceCode, UserCode: p.UserCode, VerificationURL: p.VerificationURL, Interval: p.Interval, BrowserOpened: true}, nil
	case engine.DeviceAuthXAI:
		p, err := b.StartXAIOAuth(ctx, clientID)
		if err != nil {
			return engine.DevicePending{}, err
		}
		return engine.DevicePending{ClientID: p.ClientID, DeviceCode: p.DeviceCode, UserCode: p.UserCode, VerificationURL: p.VerificationURL, Interval: p.Interval, BrowserOpened: true}, nil
	}
	return engine.DevicePending{}, fmt.Errorf("unknown sign-in kind %q", kind)
}

func (s *DesktopSettings) WaitDeviceAuth(ctx context.Context, kind engine.DeviceAuthKind, p engine.DevicePending) (map[string]string, error) {
	if s.waitDevice != nil {
		return s.waitDevice(ctx, kind, p)
	}
	b := &localAgentBackend{}
	switch kind {
	case engine.DeviceAuthCopilot:
		return b.WaitCopilotOAuth(ctx, backend.CopilotOAuthPending{ClientID: p.ClientID, DeviceCode: p.DeviceCode, UserCode: p.UserCode, VerificationURL: p.VerificationURL, Interval: p.Interval})
	case engine.DeviceAuthXAI:
		return b.WaitXAIOAuth(ctx, backend.XAIOAuthPending{ClientID: p.ClientID, DeviceCode: p.DeviceCode, UserCode: p.UserCode, VerificationURL: p.VerificationURL, Interval: p.Interval})
	}
	return nil, fmt.Errorf("unknown sign-in kind %q", kind)
}
