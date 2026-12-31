package api

import (
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
)

// Read-only /api/studio aliases (Desktop P5b). OAuth `chat` bearers are
// accepted only on /api/studio/ (OAuthStudioBearerMiddleware), so the lists a
// Studio chat needs outside it are also served here: the provider names for
// the model picker and the models of a configured provider (this file). They
// never return secrets or provider settings. The answers are untyped maps
// that mirror the web routes' JSON; a typed response struct is left for later.

// studioProviderNames lists the effective providers by name with their type
// only (no keys, URLs or other settings).
func studioProviderNames(cfg *config.AppConfig) map[string]map[string]string {
	out := map[string]map[string]string{}
	if cfg == nil {
		return out
	}
	for name, pCfg := range cfg.Providers {
		out[name] = map[string]string{"type": config.GetProviderType(name, pCfg)}
	}
	return out
}

// StudioProviderNamesHandler handles GET /api/studio/providers/effective:
// {"providers": {<name>: {"type": <type>}}}. It is deliberately narrower than
// /api/settings/providers/effective, which also returns provider settings.
func StudioProviderNamesHandler(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, map[string]any{"providers": studioProviderNames(effectiveAppConfig(r))})
}

// Seams for tests.
var (
	studioAppConfig  = effectiveAppConfig
	listStudioModels = listProviderModelsWithMetadata
	studioModelsTTL  = 60 * time.Second
)

// studioModelsCacheMax bounds the cache; past it the map is cleared.
const studioModelsCacheMax = 256

type studioModelsEntry struct {
	body map[string]any
	at   time.Time
}

// studioModelsCache holds successful model lists only; errors are never cached.
var studioModelsCache = struct {
	sync.Mutex
	m map[string]studioModelsEntry
}{m: map[string]studioModelsEntry{}}

func studioModelsCacheGet(key string) (map[string]any, bool) {
	studioModelsCache.Lock()
	defer studioModelsCache.Unlock()
	e, ok := studioModelsCache.m[key]
	if !ok || time.Since(e.at) >= studioModelsTTL {
		return nil, false
	}
	return e.body, true
}

func studioModelsCachePut(key string, body map[string]any) {
	studioModelsCache.Lock()
	defer studioModelsCache.Unlock()
	if len(studioModelsCache.m) >= studioModelsCacheMax {
		studioModelsCache.m = map[string]studioModelsEntry{}
	}
	studioModelsCache.m[key] = studioModelsEntry{body: body, at: time.Now()}
}

// StudioProviderModelsHandler handles GET
// /api/studio/providers/{providerId}/models-metadata. It makes live provider
// calls with server-held keys, so it answers only for providers in the
// caller's effective config (404 otherwise, without any upstream call),
// caches a successful answer per org, team and provider for studioModelsTTL,
// and answers a generic 502 on failure (the detail is logged, not relayed).
func StudioProviderModelsHandler(w http.ResponseWriter, r *http.Request) {
	providerID := mux.Vars(r)["providerId"]
	cfg := studioAppConfig(r)
	if cfg == nil {
		respondError(w, http.StatusNotFound, "provider not found")
		return
	}
	pCfg, ok := cfg.Providers[providerID]
	if !ok {
		respondError(w, http.StatusNotFound, "provider not found")
		return
	}
	if pCfg == nil {
		pCfg = make(config.ProviderConfig)
	}

	ctx := r.Context()
	var org, team string
	if tc := store.TenantContextFrom(ctx); tc != nil {
		org, team = tc.OrgSlug, tc.TeamSlug
	}
	key := org + "|" + team + "|" + providerID
	if body, ok := studioModelsCacheGet(key); ok {
		respondJSON(w, http.StatusOK, body)
		return
	}

	body, err := listStudioModels(ctx, providerID, pCfg, cfg)
	if err != nil {
		slog.Warn("studio: could not list provider models", "provider", providerID, "error", err)
		respondError(w, http.StatusBadGateway, "could not list the models of this provider")
		return
	}
	studioModelsCachePut(key, body)
	respondJSON(w, http.StatusOK, body)
}

// StudioChannel is one linked channel as GET /api/studio/channels answers it:
// only the fields Bot routine notify choices read (BotRoutinesPanel: type,
// enabled, verified). No external IDs, display names (an email address or
// @username), tokens or other secrets.
type StudioChannel struct {
	ChannelType string `json:"channel_type"`
	Enabled     bool   `json:"enabled"`
	Verified    bool   `json:"verified"`
}

// studioChannels narrows the caller's channel links to StudioChannel.
func studioChannels(channels []*store.UserChannel) []StudioChannel {
	out := make([]StudioChannel, 0, len(channels))
	for _, c := range channels {
		if c == nil {
			continue
		}
		out = append(out, StudioChannel{ChannelType: c.ChannelType, Enabled: c.Enabled, Verified: c.Verified})
	}
	return out
}

// StudioChannelsHandler handles GET /api/studio/channels: {"channels":
// [StudioChannel...]}, the caller's linked channels for routine notify
// choices. It is deliberately narrower than GET /api/user/channels, which
// also returns each link's external ID and display name. It serves the Bots
// section only, so an OAuth principal needs the bots scope (403
// insufficient_scope otherwise); cookie sessions are unaffected.
func StudioChannelsHandler(w http.ResponseWriter, r *http.Request) {
	if oauthLacksBots(r) {
		respondBotsScopeRequired(w)
		return
	}
	user := GetPlatformUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	pg := getPlatformBackend()
	if pg == nil {
		respondError(w, http.StatusNotImplemented, "user channels require platform mode")
		return
	}
	channels, err := pg.UserChannels().ListByUser(r.Context(), user.ID)
	if err != nil {
		slog.Warn("studio channels: list", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to list channels")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"channels": studioChannels(channels)})
}
