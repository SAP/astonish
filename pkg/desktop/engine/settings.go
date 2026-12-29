package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// ProviderAuthKind says how a provider type authenticates.
type ProviderAuthKind string

const (
	// ProviderAuthAPIKey types take an API key (or other secret fields).
	ProviderAuthAPIKey ProviderAuthKind = "api_key"
	// ProviderAuthDeviceCode types sign in with an OAuth device code.
	ProviderAuthDeviceCode ProviderAuthKind = "device_code"
	// ProviderAuthNone types need no secret (local servers).
	ProviderAuthNone ProviderAuthKind = "none"
)

// ProviderField is one input of a provider type.
type ProviderField struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Default  string `json:"default,omitempty"`
	Secret   bool   `json:"secret,omitempty"`
	Optional bool   `json:"optional,omitempty"`
}

// ProviderType is one provider type that can be added.
type ProviderType struct {
	ID          string           `json:"id"`
	DisplayName string           `json:"displayName"`
	Auth        ProviderAuthKind `json:"auth"`
	Fields      []ProviderField  `json:"fields"`
	Recommended bool             `json:"recommended,omitempty"`
}

// ProviderEntry is one configured provider. Fields holds non-secret values
// only; SecretsSet reports which secret fields have a stored value.
type ProviderEntry struct {
	Name        string            `json:"name"`
	Type        string            `json:"type"`
	DisplayName string            `json:"displayName"`
	Fields      map[string]string `json:"fields"`
	SecretsSet  map[string]bool   `json:"secretsSet"`
	IsDefault   bool              `json:"isDefault"`
}

// ProviderDraft is an unsaved provider to test.
type ProviderDraft struct {
	Type   string            `json:"type"`
	Fields map[string]string `json:"fields"`
}

// ProviderTest is the result of a connection test.
type ProviderTest struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// ModelInfo is one model offered by a provider.
type ModelInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextLength int    `json:"context_length,omitempty"`
}

// DeviceAuthKind is a provider sign-in that uses an OAuth device code.
type DeviceAuthKind string

const (
	DeviceAuthCopilot DeviceAuthKind = "copilot"
	DeviceAuthXAI     DeviceAuthKind = "xai"
)

// providerType is the provider type a device sign-in creates.
func (k DeviceAuthKind) providerType() string {
	switch k {
	case DeviceAuthCopilot:
		return "copilot_oauth"
	case DeviceAuthXAI:
		return "xai_oauth"
	}
	return ""
}

// DevicePending is an in-flight device-code authorization.
type DevicePending struct {
	ClientID        string
	DeviceCode      string
	UserCode        string
	VerificationURL string
	Interval        int
	ExpiresIn       int
	// BrowserOpened is set when the implementation already opened the
	// verification URL itself.
	BrowserOpened bool
}

// SettingsService manages the shared local configuration (providers, the
// default model, provider sign-in). pkg/launcher implements it over the
// same config.yaml and credential store `astonish code` uses. No method
// returns a secret value.
type SettingsService interface {
	ProviderTypes() []ProviderType
	ListProviders(ctx context.Context) ([]ProviderEntry, error)
	// SaveProvider creates (create=true) or updates a provider. On update an
	// empty secret field keeps the stored value.
	SaveProvider(ctx context.Context, name, typeID string, fields map[string]string, create bool) error
	DeleteProvider(ctx context.Context, name string) error
	// TestProvider tests a saved provider (draft nil) or an unsaved draft.
	TestProvider(ctx context.Context, name string, draft *ProviderDraft) (ProviderTest, error)
	ListModels(ctx context.Context, name string) ([]ModelInfo, error)
	SetDefault(ctx context.Context, provider, model string) error
	StartDeviceAuth(ctx context.Context, kind DeviceAuthKind, clientID string) (DevicePending, error)
	// WaitDeviceAuth polls until approval and returns the provider fields
	// (tokens) to save.
	WaitDeviceAuth(ctx context.Context, kind DeviceAuthKind, p DevicePending) (map[string]string, error)
}

var (
	// ErrProviderExists rejects creating a provider whose name is taken.
	ErrProviderExists = errors.New("exists")
	// ErrProviderNotFound is returned for an unknown provider.
	ErrProviderNotFound = errors.New("provider not found")
	// ErrInvalidProvider wraps a validation message.
	ErrInvalidProvider = errors.New("invalid provider")
	// ErrCredentialStoreUnavailable refuses a write that needs the encrypted
	// credential store when the store cannot be opened (wraps the cause).
	ErrCredentialStoreUnavailable = errors.New("the encrypted credential store cannot be opened")
)

// CredentialStoreChecker is an optional SettingsService extension that
// reports why the credential store cannot be used (nil when it is usable).
type CredentialStoreChecker interface {
	CredentialStoreError() error
}

// CredentialStoreHelp explains an unusable credential store to the user.
const CredentialStoreHelp = "The encrypted credential store in your Astonish config folder can't be read: it was encrypted with a different key " +
	"than the one this Mac uses now (the store key file, or ASTONISH_MASTER_KEY when set). Keys saved in it are ignored, " +
	"by the app and by astonish code. Keys still written in config.yaml keep working. Adding or editing a provider " +
	"that needs a key is blocked until the store can be read again, so the store is never overwritten."

// providerNameRE is the accepted provider instance name.
var providerNameRE = regexp.MustCompile(`^[A-Za-z0-9 ._-]{1,64}$`)

// ValidProviderName reports whether name is an acceptable provider name.
func ValidProviderName(name string) bool {
	return providerNameRE.MatchString(name) && strings.TrimSpace(name) == name
}

const (
	pathProviders     = "/local/v1/providers"
	pathConfigDefault = "/local/v1/config/default"
	// pathProviderAuth hosts device-code sign-ins (a separate prefix: a
	// providers/auth/{id} route would clash with providers/{name}/models).
	pathProviderAuth  = "/local/v1/provider-auth"
	maxSettingsBody   = 16 << 10
	providerTestLimit = 15 * time.Second
	modelsListLimit   = 30 * time.Second
)

func (s *server) registerSettingsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+pathProviders+"/types", s.needSettings(s.handleProviderTypes))
	mux.HandleFunc("GET "+pathProviders, s.needSettings(s.handleListProviders))
	mux.HandleFunc("POST "+pathProviders, s.needSettings(s.handleCreateProvider))
	mux.HandleFunc("POST "+pathProviders+"/test", s.needSettings(s.handleTestProvider))
	mux.HandleFunc("PUT "+pathProviders+"/{name}", s.needSettings(s.handleUpdateProvider))
	mux.HandleFunc("DELETE "+pathProviders+"/{name}", s.needSettings(s.handleDeleteProvider))
	mux.HandleFunc("GET "+pathProviders+"/{name}/models", s.needSettings(s.handleProviderModels))
	mux.HandleFunc("PUT "+pathConfigDefault, s.needSettings(s.handleSetDefault))
	mux.HandleFunc("POST "+pathProviderAuth, s.needSettings(s.handleStartProviderAuth))
	mux.HandleFunc("GET "+pathProviderAuth+"/{id}", s.needSettings(s.handleProviderAuthStatus))
	mux.HandleFunc("DELETE "+pathProviderAuth+"/{id}", s.needSettings(s.handleCancelProviderAuth))
}

// needSettings answers 501 when no settings service is configured.
func (s *server) needSettings(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.settings == nil {
			writeError(w, http.StatusNotImplemented, "settings are not available")
			return
		}
		h(w, r)
	}
}

// decodeJSONBody decodes a JSON body capped at limit; it writes 400 on failure.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, limit)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// writeSettingsError maps settings sentinels to status codes.
func writeSettingsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrProviderExists):
		writeError(w, http.StatusConflict, ErrProviderExists.Error())
	case errors.Is(err, ErrProviderNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrCredentialStoreUnavailable):
		log.Printf("desktop-engine: settings: %v", err)
		writeJSON(w, http.StatusConflict, map[string]string{"error": CredentialStoreHelp, "code": "credential_store_unavailable"})
	case errors.Is(err, ErrInvalidProvider):
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ErrInvalidProvider.Error()+": "))
	default:
		log.Printf("desktop-engine: settings: %v", err)
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func (s *server) handleProviderTypes(w http.ResponseWriter, _ *http.Request) {
	types := s.settings.ProviderTypes()
	if types == nil {
		types = []ProviderType{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"types": types})
}

func (s *server) handleListProviders(w http.ResponseWriter, r *http.Request) {
	list, err := s.settings.ListProviders(r.Context())
	if err != nil {
		writeSettingsError(w, err)
		return
	}
	if list == nil {
		list = []ProviderEntry{}
	}
	body := map[string]any{"providers": list}
	if c, ok := s.settings.(CredentialStoreChecker); ok {
		if cerr := c.CredentialStoreError(); cerr != nil {
			log.Printf("desktop-engine: credential store: %v", cerr)
			body["credentialStoreError"] = CredentialStoreHelp
		}
	}
	writeJSON(w, http.StatusOK, body)
}

// providerEntry returns the listed entry for name (nil when absent).
func (s *server) providerEntry(ctx context.Context, name string) *ProviderEntry {
	list, err := s.settings.ListProviders(ctx)
	if err != nil {
		return nil
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

func (s *server) handleCreateProvider(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   string            `json:"name"`
		Type   string            `json:"type"`
		Fields map[string]string `json:"fields"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	if !ValidProviderName(body.Name) {
		writeError(w, http.StatusBadRequest, "Use 1–64 letters, digits, spaces, dots, dashes or underscores for the name")
		return
	}
	if body.Type == "" {
		writeError(w, http.StatusBadRequest, "provider type is required")
		return
	}
	if err := s.settings.SaveProvider(r.Context(), body.Name, body.Type, body.Fields, true); err != nil {
		writeSettingsError(w, err)
		return
	}
	s.bumpConfig()
	writeJSON(w, http.StatusCreated, map[string]any{"provider": s.providerEntry(r.Context(), body.Name)})
}

func (s *server) handleUpdateProvider(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var body struct {
		Fields map[string]string `json:"fields"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	cur := s.providerEntry(r.Context(), name)
	if cur == nil {
		writeError(w, http.StatusNotFound, ErrProviderNotFound.Error())
		return
	}
	if err := s.settings.SaveProvider(r.Context(), name, cur.Type, body.Fields, false); err != nil {
		writeSettingsError(w, err)
		return
	}
	s.bumpConfig()
	writeJSON(w, http.StatusOK, map[string]any{"provider": s.providerEntry(r.Context(), name)})
}

func (s *server) handleDeleteProvider(w http.ResponseWriter, r *http.Request) {
	if err := s.settings.DeleteProvider(r.Context(), r.PathValue("name")); err != nil {
		writeSettingsError(w, err)
		return
	}
	s.bumpConfig()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleTestProvider(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   string            `json:"name"`
		Type   string            `json:"type"`
		Fields map[string]string `json:"fields"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	var draft *ProviderDraft
	if body.Type != "" {
		draft = &ProviderDraft{Type: body.Type, Fields: body.Fields}
	} else if body.Name == "" {
		writeError(w, http.StatusBadRequest, "name or type is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), providerTestLimit)
	defer cancel()
	res, err := s.settings.TestProvider(ctx, body.Name, draft)
	if err != nil {
		if errors.Is(err, ErrProviderNotFound) || errors.Is(err, ErrInvalidProvider) {
			writeSettingsError(w, err)
			return
		}
		res = ProviderTest{OK: false, Message: err.Error()}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *server) handleProviderModels(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), modelsListLimit)
	defer cancel()
	models, err := s.settings.ListModels(ctx, r.PathValue("name"))
	if err != nil {
		if errors.Is(err, ErrProviderNotFound) {
			writeSettingsError(w, err)
			return
		}
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	if models == nil {
		models = []ModelInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *server) handleSetDefault(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if !decodeJSONBody(w, r, maxSettingsBody, &body) {
		return
	}
	body.Provider, body.Model = strings.TrimSpace(body.Provider), strings.TrimSpace(body.Model)
	if body.Provider == "" || body.Model == "" {
		writeError(w, http.StatusBadRequest, "provider and model are required")
		return
	}
	if err := s.settings.SetDefault(r.Context(), body.Provider, body.Model); err != nil {
		if errors.Is(err, ErrProviderNotFound) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeSettingsError(w, err)
		return
	}
	s.bumpConfig()
	summary, err := LoadConfigSummary(s.configBase)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}
