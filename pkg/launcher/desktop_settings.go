package launcher

import (
	"context"
	"errors"
	"fmt"
	"net/url"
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
	cfg *config.AppConfig
	// store is nil when the encrypted credential store cannot be opened;
	// everything then lives in config.yaml, exactly as in astonish code.
	store *credentials.Store
	b     *localAgentBackend
}

// secret returns a stored secret, or "" when the store is unavailable.
func (a *desktopAdmin) secret(key string) string {
	if a.store == nil {
		return ""
	}
	return a.store.GetSecret(key)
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
	// Like astonish code (chat_factory), the encrypted store is optional: when
	// it cannot be opened, providers keep their values in config.yaml.
	store, err := credentials.Open(dir)
	if err != nil {
		store = nil
	}
	b := &localAgentBackend{
		appConfig:              cfg,
		originalSandboxEnabled: cfg.Sandbox.Enabled,
		result:                 &ChatFactoryResult{CredentialStore: store},
	}
	return &desktopAdmin{cfg: cfg, store: store, b: b}, nil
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

// providerStoreKeys returns the keys the credential store may hold for a
// provider type: its secret fields plus, for SAP AI Core, the client
// credentials the store migration moves there.
func providerStoreKeys(typeID string) map[string]bool {
	out := secretKeys(typeID)
	if typeID == "sap_ai_core" {
		out["client_id"], out["client_secret"], out["auth_url"] = true, true, true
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
	in := make(map[string]string, len(fields))
	for k, v := range fields {
		in[k] = v
	}
	fromStore := map[string]string{}
	if !create {
		if t := config.GetProviderType(name, cur); t != "" {
			typeID = t
		}
		// Secret and hidden (secret-looking) values are not shown in the UI,
		// so a blank one keeps what is saved. Plaintext values stay in
		// config.yaml, as before.
		secret := secretKeys(typeID)
		for k, v := range cur {
			if k == "type" || v == "" || strings.TrimSpace(in[k]) != "" {
				continue
			}
			if secret[k] || looksSecret(k) {
				in[k] = v
			}
		}
		// Values kept only in the credential store are used for validation
		// and moved back out of config.yaml after AddProvider.
		for k := range providerStoreKeys(typeID) {
			if strings.TrimSpace(in[k]) != "" {
				continue
			}
			if v := a.secret("provider." + name + "." + k); v != "" {
				fromStore[k] = v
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
	if a.store != nil && len(fromStore) > 0 {
		// AddProvider wrote the store values into config.yaml. That write
		// is owner-only (0600) and is now replaced atomically by one
		// without them, so they stay only in the encrypted store.
		inst := a.cfg.Providers[name]
		batch := make(map[string]string, len(fromStore))
		for k, v := range fromStore {
			delete(inst, k)
			batch["provider."+name+"."+k] = v
		}
		if err := a.b.saveAppConfig(); err != nil {
			return fmt.Errorf("keep stored secrets: %w", err)
		}
		if err := a.store.SetSecretBatch(batch); err != nil {
			return fmt.Errorf("keep stored secrets: %w", err)
		}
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
		// Testing an edit of a saved provider: blank secrets use the stored
		// ones, but only for the same type and host, so a draft can never
		// send a saved key somewhere else.
		if cur, ok := cfg.Providers[name]; ok && name != "" && sameEndpoint(t, name, cur, inst) {
			for k := range providerStoreKeys(draft.Type) {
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
		return engine.ProviderTest{OK: false, Message: connectionMessage(err, providerSecrets(target, cfg.Providers[target])...)}, nil
	}
	msg := "Connected"
	if n := len(models); n > 0 {
		msg = fmt.Sprintf("Connected — %d models available", n)
	}
	return engine.ProviderTest{OK: true, Message: msg}, nil
}

// sameEndpoint reports whether a draft targets the same provider type and the
// same endpoints as the saved provider cur: every URL field of the type
// (base_url, and for SAP AI Core the auth_url its client credentials are
// posted to) must match. An empty value is the field's default.
func sameEndpoint(t *backend.ProviderTypeInfo, name string, cur, draft config.ProviderConfig) bool {
	if config.GetProviderType(name, cur) != t.ID {
		return false
	}
	urlKeys := map[string]string{"base_url": ""}
	for _, f := range t.Fields {
		if isURLField(f.Key) {
			urlKeys[f.Key] = f.Default
		}
	}
	for k, def := range urlKeys {
		or := func(v string) string {
			if strings.TrimSpace(v) == "" {
				return def
			}
			return v
		}
		if normalizeURL(or(draft[k])) != normalizeURL(or(cur[k])) {
			return false
		}
	}
	return true
}

// isURLField reports whether a provider field holds an endpoint URL.
func isURLField(key string) bool {
	k := strings.ToLower(key)
	return strings.HasSuffix(k, "_url") || strings.HasSuffix(k, "_endpoint") || k == "endpoint" || k == "url"
}

// normalizeURL trims spaces and a trailing slash and lowercases the scheme
// and host, so equivalent spellings of a base URL compare equal.
func normalizeURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(s)
	if err != nil {
		return s
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	return u.String()
}

// providerSecrets returns the secret values of a resolved provider, for
// masking them in error messages.
func providerSecrets(name string, inst config.ProviderConfig) []string {
	keys := providerStoreKeys(config.GetProviderType(name, inst))
	var out []string
	for k, v := range inst {
		if v != "" && (keys[k] || looksSecret(k)) {
			out = append(out, v)
		}
	}
	return out
}

// connectionMessage shortens a provider error for the UI. URL errors drop
// the URL (it may carry credentials) and secrets are masked.
func connectionMessage(err error, secrets ...string) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "The provider did not answer in time."
	}
	msg := err.Error()
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		msg = ue.Op + " request failed: " + ue.Err.Error()
	}
	for _, sec := range secrets {
		if len(sec) >= 6 {
			msg = strings.ReplaceAll(msg, sec, "•••")
		}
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
		return nil, errors.New(connectionMessage(err, providerSecrets(name, cfg.Providers[name])...))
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
