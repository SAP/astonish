package api

import (
	"net/http"

	"github.com/SAP/astonish/pkg/config"
)

// Read-only /api/studio aliases (Desktop P5b). OAuth `chat` bearers are
// accepted only on /api/studio/ (OAuthStudioBearerMiddleware), so the lists a
// Studio chat needs outside it are also served here: the provider names for
// the model picker (this file) and, with the models metadata route, the
// existing ListProviderModelsWithMetadataHandler. They never return secrets
// or provider settings.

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
// {"providers": {<name>: {"type": <type>}}}.
func StudioProviderNamesHandler(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, map[string]any{"providers": studioProviderNames(effectiveAppConfig(r))})
}
