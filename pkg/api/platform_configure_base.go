package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/baseconfig"
	sboxdocker "github.com/SAP/astonish/pkg/sandbox/docker"
	"github.com/SAP/astonish/pkg/store"
)

// runningBaseBuildCancel stops the in-process @base rebuild. The HTTP SSE
// request must not own this: Vite's proxy defaults to a 120s timeout and
// closing the stream used to SIGTERM docker exec mid-capture.
var (
	runningBaseBuildMu     sync.Mutex
	runningBaseBuildCancel context.CancelFunc
	lastBaseBuildError     string
	lastBaseBuildLayerID   string
	lastBaseBuildSizeBytes int64
)

func setRunningBaseBuildCancel(cancel context.CancelFunc) {
	runningBaseBuildMu.Lock()
	defer runningBaseBuildMu.Unlock()
	runningBaseBuildCancel = cancel
}

func setLastBaseBuildResult(errMsg, layerID string, sizeBytes int64) {
	runningBaseBuildMu.Lock()
	defer runningBaseBuildMu.Unlock()
	lastBaseBuildError = errMsg
	lastBaseBuildLayerID = layerID
	lastBaseBuildSizeBytes = sizeBytes
}

func lastBaseBuildResult() (errMsg, layerID string, sizeBytes int64) {
	runningBaseBuildMu.Lock()
	defer runningBaseBuildMu.Unlock()
	return lastBaseBuildError, lastBaseBuildLayerID, lastBaseBuildSizeBytes
}

func cancelRunningBaseBuild() bool {
	runningBaseBuildMu.Lock()
	defer runningBaseBuildMu.Unlock()
	if runningBaseBuildCancel == nil {
		return false
	}
	runningBaseBuildCancel()
	runningBaseBuildCancel = nil
	return true
}

// PlatformBaseConfigGetHandler returns the current @base template configuration.
// GET /api/platform/admin/sandbox/base
func PlatformBaseConfigGetHandler(w http.ResponseWriter, r *http.Request) {
	// OpenShell backend: the interactive package build is not available.
	// Instead, return the current custom image info + the backend kind so
	// the frontend can show the image-setting UI.
	appCfg := effectiveAppConfig(r)
	if appCfg != nil && appCfg.Sandbox.Backend == "openshell" {
		currentImage := resolveBaseImage(r.Context())
		defaultImage := ""
		if appCfg.Sandbox.OpenShell.SandboxImage != "" {
			defaultImage = appCfg.Sandbox.OpenShell.SandboxImage
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"backend":         "openshell",
			"build_supported": false,
			"sandbox_image":   currentImage,
			"default_image":   defaultImage,
			"message":         "Package installation via the interactive editor is not available with the OpenShell backend. Set a custom container image with your packages pre-installed.",
		})
		return
	}

	backend := getPlatformBackend()
	if backend == nil {
		respondError(w, http.StatusServiceUnavailable, "platform database not available")
		return
	}

	tplStore := backend.SandboxTemplates()
	if tplStore == nil {
		respondError(w, http.StatusServiceUnavailable, "template store not available")
		return
	}

	info, err := tplStore.GetBaseConfig(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, fmt.Sprintf("failed to get base config: %v", err))
		return
	}
	if info == nil {
		respondError(w, http.StatusNotFound, "@base template not found in database")
		return
	}

	type response struct {
		LayerID      string                 `json:"layer_id"`
		SizeBytes    int64                  `json:"size_bytes"`
		Config       *baseconfig.BaseConfig `json:"config"`
		ConfiguredBy string                 `json:"configured_by,omitempty"`
		ConfiguredAt *time.Time             `json:"configured_at,omitempty"`
		UpdatedAt    time.Time              `json:"updated_at"`
		Backend      string                 `json:"backend,omitempty"`
		OverlayReady bool                   `json:"overlay_ready"`
		LegacyConfig bool                   `json:"legacy_config,omitempty"`
		// ImageProvided: the seeded @base already contains Config (the
		// sandbox image installs it), so no delta layer is needed.
		ImageProvided bool   `json:"image_provided,omitempty"`
		Message       string `json:"message,omitempty"`
	}

	kind := "docker"
	if appCfg != nil {
		kind = appCfg.Sandbox.BackendKind()
	}

	resp := response{
		LayerID:      info.LayerID,
		SizeBytes:    info.SizeBytes,
		ConfiguredBy: info.ConfiguredBy,
		ConfiguredAt: info.ConfiguredAt,
		UpdatedAt:    info.UpdatedAt,
		Backend:      kind,
	}

	if info.ConfigJSON != nil {
		var cfg baseconfig.BaseConfig
		if err := json.Unmarshal(info.ConfigJSON, &cfg); err == nil {
			resp.Config = &cfg
		}
	}

	if kind == string(sandbox.BackendKindDocker) {
		overlayReady, layerExists := dockerOverlayProbe(r)
		resp.OverlayReady = overlayReady
		live, legacy := dockerBaseState(overlayReady, info.LayerID, resp.Config != nil, layerExists)
		resp.LegacyConfig = legacy
		if !live {
			// Incus leftover JSON must not look like a live Docker layer.
			resp.LayerID = ""
			resp.SizeBytes = 0
			resp.ConfiguredBy = ""
			resp.ConfiguredAt = nil
			resp.Config = nil
		}
		if legacy {
			resp.Message = "A previous Incus base configuration was found, but Docker OverlayFS has no matching @base layer. Rebuild the base layer to recreate it on Docker."
		}
		if overlayReady && !live {
			if mb, ok := dockerBaseMarkerReader(r); ok {
				if img := readBaseImageConfig(mb); img != nil {
					applyImageProvided(&resp.Config, &resp.ImageProvided, &resp.LayerID, &resp.Message, img)
					if resp.ImageProvided {
						resp.LegacyConfig = false
						resp.ConfiguredAt = info.ConfiguredAt
					}
				}
			}
		}
	} else {
		resp.OverlayReady = true
		// Kubernetes: @base is seeded from the sandbox image by the Helm
		// seed job; no built delta means sessions use the image as is.
		if kind == string(sandbox.BackendKindK8s) && (info.LayerID == "" || info.LayerID == sandbox.BaseTemplateID) {
			if mb, ok := dockerBaseMarkerReader(r); ok {
				if img := readBaseImageConfig(mb); img != nil {
					applyImageProvided(&resp.Config, &resp.ImageProvided, &resp.LayerID, &resp.Message, img)
					if resp.ImageProvided {
						resp.ConfiguredAt = info.ConfiguredAt
					}
				}
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// applyImageProvided marks the summary image-provided when the configured
// (or, without one, the image's own) configuration is fully installed by
// the sandbox image.
func applyImageProvided(config **baseconfig.BaseConfig, provided *bool, layerID, message *string, img *baseconfig.BaseConfig) {
	cfg := *config
	if cfg == nil {
		cfg = img
	}
	if !cfg.CoveredBy(img) || len(cfg.OptionalTools) > 0 || len(cfg.ExtraSteps) > 0 {
		return
	}
	*provided = true
	*config = cfg
	*layerID = sandbox.BaseTemplateID
	*message = "The sandbox image already provides this configuration (core tools, Chromium and KasmVNC); no build is needed."
}

// dockerBaseState decides whether Studio should treat @base as a live Docker
// overlay layer or as leftover Incus metadata that must be rebuilt.
func dockerBaseState(overlayReady bool, layerID string, hasConfig bool, layerExists func(string) bool) (live, legacy bool) {
	if !overlayReady {
		return false, hasConfig || (layerID != "" && layerID != sandbox.BaseTemplateID)
	}
	if layerID == "" || layerID == sandbox.BaseTemplateID {
		return false, false
	}
	if layerExists != nil && layerExists(layerID) {
		return true, false
	}
	return false, hasConfig || layerID != ""
}

func dockerOverlayProbe(r *http.Request) (overlayReady bool, layerExists func(string) bool) {
	b, cleanup, err := sandboxBackendForRequest(r)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return false, func(string) bool { return false }
	}
	db, ok := b.(*sboxdocker.DockerBackend)
	if !ok {
		return true, func(string) bool { return true }
	}
	return db.LayerReady(sandbox.BaseTemplateID), db.LayerReady
}

// PlatformBaseConfigStatusHandler returns whether a build is in progress.
// GET /api/platform/admin/sandbox/base/status
func PlatformBaseConfigStatusHandler(w http.ResponseWriter, r *http.Request) {
	backend := getPlatformBackend()
	if backend == nil {
		respondError(w, http.StatusServiceUnavailable, "platform database not available")
		return
	}

	tplStore := backend.SandboxTemplates()
	if tplStore == nil {
		respondError(w, http.StatusServiceUnavailable, "template store not available")
		return
	}

	inProgress, err := tplStore.IsBuildInProgress(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, fmt.Sprintf("failed to check build status: %v", err))
		return
	}

	errMsg, layerID, sizeBytes := lastBaseBuildResult()
	respondJSON(w, http.StatusOK, map[string]any{
		"in_progress": inProgress,
		"error":       errMsg,
		"layer_id":    layerID,
		"size_bytes":  sizeBytes,
	})
}

// PlatformBaseConfigBuildHandler triggers a base template build.
// POST /api/platform/admin/sandbox/base/configure
//
// Request body: BaseConfig JSON.
// Response: text/event-stream with progress/done/error events.
func PlatformBaseConfigBuildHandler(w http.ResponseWriter, r *http.Request) {
	db := getPlatformBackend()
	if db == nil {
		respondError(w, http.StatusServiceUnavailable, "platform database not available")
		return
	}

	// Parse the BaseConfig from request body.
	var cfg baseconfig.BaseConfig
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
		return
	}

	// Get the sandbox backend early so we can detect its native architecture
	// for architecture-specific package selection (e.g. KasmVNC .deb) when
	// the caller did not explicitly provide one. This is critical on
	// Apple Silicon macOS with Docker+Incus, where containers are arm64.
	sbBackendForArch, cleanupForArch, err := sandboxBackendForRequest(r)
	if cleanupForArch != nil {
		defer cleanupForArch()
	}
	if err == nil && cfg.Architecture == "" {
		if arch := sbBackendForArch.ServerArchitecture(); arch != "" {
			cfg.Architecture = arch
		}
	}
	if cfg.Architecture == "" {
		cfg.Architecture = "amd64" // final fallback
	}

	// Docker and K8s both use debian:bookworm-slim (sandbox-base). Leave
	// Distro empty so Render() defaults to DistroDebianBookworm. Do not
	// reuse the Incus Ubuntu Noble default.
	if cfg.Distro == "ubuntu-noble" {
		cfg.Distro = ""
	}

	// Validate.
	if err := cfg.Validate(); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Render steps.
	steps, err := cfg.Render()
	if err != nil {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("failed to render config: %v", err))
		return
	}

	// Acquire build lock (single build at a time).
	tplStore := db.SandboxTemplates()
	if tplStore == nil {
		respondError(w, http.StatusServiceUnavailable, "template store not available")
		return
	}

	acquired, release, err := tplStore.AcquireBuildLock(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, fmt.Sprintf("failed to acquire build lock: %v", err))
		return
	}
	if !acquired {
		respondError(w, http.StatusConflict, "another base configuration build is already in progress")
		return
	}
	defer release()

	// Do not bind the 20–40 minute rebuild to the Studio SSE request.
	// Vite's /api proxy times out at 120s; that used to cancel r.Context(),
	// kill docker exec, and run the capture EXIT trap which deleted the
	// half-copied overlay.
	buildCtx, buildCancel := context.WithCancel(context.WithoutCancel(r.Context()))
	setRunningBaseBuildCancel(buildCancel)
	defer func() {
		buildCancel()
		setRunningBaseBuildCancel(nil)
	}()

	// Set up SSE streaming.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	flusher, ok := w.(http.Flusher)
	if !ok {
		respondError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	// Get the sandbox backend.
	sbBackend, cleanup, err := sandboxBackendForRequest(r)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		SendSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("sandbox backend unavailable: %v", err)})
		return
	}

	// OpenShell backend does not support BuildTemplate — base sandbox
	// customization is done via the container image (Dockerfile).
	appCfgCheck := effectiveAppConfig(r)
	if appCfgCheck != nil && appCfgCheck.Sandbox.Backend == "openshell" {
		SendSSE(w, flusher, "error", map[string]string{
			"error": "Base sandbox customization is not available with the OpenShell backend. " +
				"Customize the sandbox by modifying docker/sandbox-openshell/Dockerfile and rebuilding the image.",
		})
		return
	}

	setLastBaseBuildResult("", "", 0)
	SendSSE(w, flusher, "progress", map[string]string{
		"message": fmt.Sprintf("Starting base configuration build (%d steps)...", len(steps)),
	})

	templateID := fmt.Sprintf("@base-config-%d", time.Now().UnixMilli())

	if db, ok := sbBackend.(*sboxdocker.DockerBackend); ok && !db.LayerReady(sandbox.BaseTemplateID) {
		SendSSE(w, flusher, "progress", map[string]string{
			"message": fmt.Sprintf("Seeding @base overlay from %s (first Docker build)...", db.SandboxImage()),
		})
		if err := db.SeedBaseLayerFromImage(buildCtx); err != nil {
			setLastBaseBuildResult(err.Error(), "", 0)
			SendSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("failed to seed @base overlay: %v", err)})
			return
		}
	}

	// The sandbox image may already install this configuration (seeded
	// @base carries its marker): build only what it lacks, or nothing.
	if mb, ok := sbBackend.(baseImageMarkerReader); ok {
		if img := readBaseImageConfig(mb); img != nil {
			rest, rerr := cfg.RenderOnTop(img)
			if rerr != nil {
				setLastBaseBuildResult(rerr.Error(), "", 0)
				SendSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("failed to render config: %v", rerr)})
				return
			}
			if len(rest) == 0 {
				recordImageProvidedBase(w, flusher, buildCtx, db, &cfg)
				return
			}
			if len(rest) < len(steps) {
				SendSSE(w, flusher, "progress", map[string]string{
					"message": fmt.Sprintf("The sandbox image already provides the core tools and browser; building the remaining %d step(s) on top.", len(rest)),
				})
			}
			steps = rest
		}
	}

	artifact, err := sbBackend.BuildTemplate(buildCtx, sandbox.TemplateBuildSpec{
		TemplateID:   templateID,
		ParentLayers: []string{sandbox.BaseTemplateID},
		Steps:        steps,
		Progress: func(msg string) {
			SendSSE(w, flusher, "progress", map[string]string{"message": msg})
		},
	})
	if err != nil {
		setLastBaseBuildResult(err.Error(), "", 0)
		SendSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("build failed: %v", err)})
		return
	}

	SendSSE(w, flusher, "progress", map[string]string{
		"message": fmt.Sprintf("Build complete. Layer: %s (%d bytes). Persisting...", artifact.LayerID, artifact.SizeBytes),
	})

	// Persist: register the layer and update @base.
	layers := db.SandboxLayers()

	// Get old top_layer_id for ref_count management.
	oldLayerID, err := tplStore.GetBaseTopLayerID(buildCtx)
	if err != nil {
		slog.Error("failed to get old @base layer", "error", err)
	}

	// Register the new layer (PutLayer is idempotent on duplicate layer_id).
	newLayer := &store.SandboxLayer{
		LayerID:    artifact.LayerID,
		CephFSPath: artifact.CephFSPath,
		SizeBytes:  artifact.SizeBytes,
	}
	if err := layers.PutLayer(buildCtx, newLayer); err != nil {
		// Ignore "already exists" — content-addressed dedup.
		if !strings.Contains(err.Error(), "duplicate") && !strings.Contains(err.Error(), "already exists") {
			SendSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("failed to register layer: %v", err)})
			return
		}
	}

	// Increment ref_count for the new layer (template reference).
	if err := layers.IncrementRefCount(buildCtx, artifact.LayerID); err != nil {
		slog.Error("failed to increment ref_count on new layer", "layer", artifact.LayerID, "error", err)
	}

	// Serialize config to JSON for persistence.
	configJSON, err := cfg.ToJSON()
	if err != nil {
		setLastBaseBuildResult(err.Error(), "", 0)
		SendSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("failed to serialize config: %v", err)})
		return
	}

	// Update @base template row.
	// TODO: pass actual user ID when auth context is available
	if err := tplStore.SetBaseConfig(buildCtx, artifact.LayerID, configJSON, ""); err != nil {
		setLastBaseBuildResult(err.Error(), "", 0)
		SendSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("failed to update @base: %v", err)})
		return
	}

	// Decrement old layer ref_count.
	if oldLayerID != "" && oldLayerID != "@base" && oldLayerID != artifact.LayerID {
		if err := layers.DecrementRefCount(buildCtx, oldLayerID); err != nil {
			slog.Error("failed to decrement old layer ref_count", "layer", oldLayerID, "error", err)
		}
	}

	setLastBaseBuildResult("", artifact.LayerID, artifact.SizeBytes)
	SendSSE(w, flusher, "done", map[string]any{
		"layer_id":   artifact.LayerID,
		"size_bytes": artifact.SizeBytes,
		"status":     "success",
	})
}

// PlatformBaseConfigCancelHandler stops the in-process @base rebuild.
// POST /api/platform/admin/sandbox/base/configure/cancel
func PlatformBaseConfigCancelHandler(w http.ResponseWriter, r *http.Request) {
	if !cancelRunningBaseBuild() {
		respondJSON(w, http.StatusConflict, map[string]string{"error": "no base configuration build is running"})
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

// PlatformBaseConfigOptionalToolsHandler returns the available optional tools catalog.
// GET /api/platform/admin/sandbox/base/tools
func PlatformBaseConfigOptionalToolsHandler(w http.ResponseWriter, r *http.Request) {
	catalog := sandbox.OptionalTools()

	type toolInfo struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		URL         string `json:"url"`
		Recommended bool   `json:"recommended"`
	}

	tools := make([]toolInfo, 0, len(catalog))
	for _, t := range catalog {
		tools = append(tools, toolInfo{
			ID:          t.ID,
			Name:        t.Name,
			Description: t.Description,
			URL:         t.URL,
			Recommended: t.Recommended,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tools)
}

// PlatformBaseImageHandler handles POST /api/platform/admin/sandbox/base/image.
// Sets or clears the custom sandbox image on the @base template. This is the
// platform-wide image override used by the OpenShell backend.
//
// Request body: {"image": "ghcr.io/sap/custom-sandbox:v2"} or {"image": ""} to clear.
func PlatformBaseImageHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Image string `json:"image"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}

	db := getPlatformBackend()
	if db == nil {
		respondError(w, http.StatusServiceUnavailable, "platform database not available")
		return
	}
	templates := db.SandboxTemplates()
	if templates == nil {
		respondError(w, http.StatusServiceUnavailable, "template store not available")
		return
	}

	// Look up @base.
	base, err := templates.GetBySlug(r.Context(), store.SandboxTemplateScopeGlobal, "", "base")
	if err != nil || base == nil {
		respondError(w, http.StatusInternalServerError, "failed to look up @base template")
		return
	}

	// Update.
	if req.Image != "" {
		base.SandboxImage = &req.Image
	} else {
		base.SandboxImage = nil
	}
	if err := templates.Update(r.Context(), base); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update @base: "+err.Error())
		return
	}

	slog.Info("platform base sandbox image set", "image", req.Image)
	respondJSON(w, http.StatusOK, map[string]string{
		"status": "ok",
		"image":  req.Image,
	})
}

// baseImageMarkerReader is implemented by backends that can read the base
// configuration marker of the seeded @base layer (Docker, Kubernetes).
type baseImageMarkerReader interface {
	BaseImageMarker() ([]byte, error)
}

// readBaseImageConfig returns the configuration the sandbox image already
// installs into @base, or nil (minimal image, not seeded, unreadable).
func readBaseImageConfig(b baseImageMarkerReader) *baseconfig.BaseConfig {
	data, err := b.BaseImageMarker()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("read @base image marker", "error", err)
		}
		return nil
	}
	img, err := baseconfig.ParseImageMarker(data)
	if err != nil {
		slog.Warn("parse @base image marker", "error", err)
		return nil
	}
	return img
}

// recordImageProvidedBase saves cfg as the @base configuration without a
// build: the seeded @base already contains it, so sessions use plain @base
// (no delta layer). Any previous delta is released.
func recordImageProvidedBase(w http.ResponseWriter, flusher http.Flusher, ctx context.Context, db store.PlatformBackend, cfg *baseconfig.BaseConfig) {
	tplStore := db.SandboxTemplates()
	oldLayerID, err := tplStore.GetBaseTopLayerID(ctx)
	if err != nil {
		slog.Error("failed to get old @base layer", "error", err)
	}
	configJSON, err := cfg.ToJSON()
	if err != nil {
		setLastBaseBuildResult(err.Error(), "", 0)
		SendSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("failed to serialize config: %v", err)})
		return
	}
	if err := tplStore.SetBaseConfig(ctx, sandbox.BaseTemplateID, configJSON, ""); err != nil {
		setLastBaseBuildResult(err.Error(), "", 0)
		SendSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("failed to update @base: %v", err)})
		return
	}
	if oldLayerID != "" && oldLayerID != sandbox.BaseTemplateID {
		if err := db.SandboxLayers().DecrementRefCount(ctx, oldLayerID); err != nil {
			slog.Error("failed to decrement old layer ref_count", "layer", oldLayerID, "error", err)
		}
	}
	setLastBaseBuildResult("", sandbox.BaseTemplateID, 0)
	SendSSE(w, flusher, "progress", map[string]string{"message": "The sandbox image already provides this configuration; no build needed."})
	SendSSE(w, flusher, "done", map[string]any{
		"layer_id":       sandbox.BaseTemplateID,
		"size_bytes":     0,
		"status":         "success",
		"image_provided": true,
	})
}

// dockerBaseMarkerReader returns the request's backend as a marker reader
// (Docker reads its layers dir; Kubernetes runs a read-only reader pod).
func dockerBaseMarkerReader(r *http.Request) (baseImageMarkerReader, bool) {
	b, cleanup, err := sandboxBackendForRequest(r)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return nil, false
	}
	mb, ok := b.(baseImageMarkerReader)
	return mb, ok
}
