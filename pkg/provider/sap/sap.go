package sap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/provider/bedrock"
	"github.com/SAP/astonish/pkg/provider/httpool"
	"github.com/SAP/astonish/pkg/provider/llmerror"
	"github.com/SAP/astonish/pkg/provider/openai"
	providerstreaming "github.com/SAP/astonish/pkg/provider/streaming"
	"github.com/SAP/astonish/pkg/provider/vertex"
	"github.com/SAP/astonish/pkg/store"
	goopenai "github.com/sashabaranov/go-openai"
	"golang.org/x/net/http2"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

const sapAICoreProviderType = "sap_ai_core"

// modelLimitsStore is the optional durable store for learned per-model token
// limits (e.g. maxOutputTokens from Vertex 400 responses). Set at daemon boot.
var (
	modelLimitsStore   store.ModelLimitsStore
	modelLimitsStoreMu sync.RWMutex
)

// SetModelLimitsStore registers the platform store used to persist learned
// model token limits. Nil clears the store (tests / miswired daemon).
func SetModelLimitsStore(s store.ModelLimitsStore) {
	modelLimitsStoreMu.Lock()
	defer modelLimitsStoreMu.Unlock()
	modelLimitsStore = s
}

func getModelLimitsStore() store.ModelLimitsStore {
	modelLimitsStoreMu.RLock()
	defer modelLimitsStoreMu.RUnlock()
	return modelLimitsStore
}

// resolveMaxOutputTokens returns the effective maxOutputTokens for a model:
// learned override if present, otherwise GetModelConfig static/fallback.
func resolveMaxOutputTokens(ctx context.Context, modelName string) int {
	cfg := GetModelConfig(modelName)
	maxTokens := cfg.MaxTokens
	if s := getModelLimitsStore(); s != nil {
		if entry, err := s.Get(ctx, sapAICoreProviderType, modelName); err == nil && entry != nil && entry.MaxOutputTokens > 0 {
			return entry.MaxOutputTokens
		}
	}
	return maxTokens
}

// resolveOmitTools reports whether tools/toolConfig should be stripped from
// Vertex requests for this model (learned SupportsTools == false).
func resolveOmitTools(ctx context.Context, modelName string) bool {
	if s := getModelLimitsStore(); s != nil {
		if entry, err := s.Get(ctx, sapAICoreProviderType, modelName); err == nil && entry != nil &&
			entry.SupportsTools != nil && !*entry.SupportsTools {
			return true
		}
	}
	return false
}

// requestWithoutTools returns a shallow copy of req with Tools and ToolConfig
// cleared on Config. Contents and other fields are shared.
func requestWithoutTools(req *model.LLMRequest) *model.LLMRequest {
	if req == nil {
		return nil
	}
	cp := *req
	if req.Config != nil {
		cfg := *req.Config
		cfg.Tools = nil
		cfg.ToolConfig = nil
		cp.Config = &cfg
	}
	return &cp
}

// invalidateModelCache clears the in-memory ListModelsWithMetadata cache so
// the next UI fetch picks up newly learned limits.
func invalidateModelCache() {
	sapModelCacheMu.Lock()
	sapModelCache = make(map[[32]byte]sapMetadataCacheEntry)
	sapModelCacheMu.Unlock()
}

// Provider implements the model.LLM interface for SAP AI Core.
type Provider struct {
	openaiProvider           *openai.Provider
	httpClient               *http.Client
	baseURL                  string
	deploymentID             string
	modelName                string
	authConfig               *sapTransport
	bedrockIdleTimeout       time.Duration
	bedrockHeartbeatInterval time.Duration
	// promptCacheOff is set once the endpoint rejects cache_control so later
	// Anthropic requests are sent without prompt-cache breakpoints.
	promptCacheOff atomic.Bool
}

const (
	defaultBedrockIdleTimeout       = 120 * time.Second
	defaultBedrockHeartbeatInterval = 15 * time.Second
)

// ProviderOption configures a SAP provider without changing existing callers.
type ProviderOption func(*Provider) error

// WithBedrockStreamTiming sets read-idle and heartbeat intervals for SAP Bedrock
// streams only. Both must be positive; it does not impose a request deadline.
func WithBedrockStreamTiming(idle, heartbeat time.Duration) ProviderOption {
	return func(p *Provider) error {
		if idle <= 0 || heartbeat <= 0 {
			return errors.New("Bedrock stream timing intervals must be positive")
		}
		p.bedrockIdleTimeout, p.bedrockHeartbeatInterval = idle, heartbeat
		return nil
	}
}

// ErrBedrockStreamIdle means an upstream response-body Read made no progress
// within the configured interval. It is recoverable only inside this adapter.
var ErrBedrockStreamIdle = errors.New("SAP Bedrock stream read idle")

// NewProvider creates a new SAP AI Core provider.
func NewProvider(ctx context.Context, modelName string) (model.LLM, error) {
	clientID := os.Getenv("AICORE_CLIENT_ID")
	clientSecret := os.Getenv("AICORE_CLIENT_SECRET")
	authURL := os.Getenv("AICORE_AUTH_URL")
	baseURL := os.Getenv("AICORE_BASE_URL")
	resourceGroup := os.Getenv("AICORE_RESOURCE_GROUP")

	if clientID == "" || clientSecret == "" || authURL == "" || baseURL == "" {
		return nil, fmt.Errorf("missing SAP AI Core environment variables")
	}

	return NewProviderWithConfig(ctx, modelName, clientID, clientSecret, authURL, baseURL, resourceGroup)
}

func newOpenAIProvider(client *goopenai.Client, modelName string) *openai.Provider {
	return openai.NewOpenAIProvider(client, modelName, true)
}

const defaultResourceGroup = "default"

func effectiveResourceGroup(resourceGroup string) string {
	if resourceGroup = strings.TrimSpace(resourceGroup); resourceGroup != "" {
		return resourceGroup
	}
	return defaultResourceGroup
}

// NewProviderWithConfig creates a new SAP AI Core provider with explicit configuration.
func NewProviderWithConfig(ctx context.Context, modelName, clientID, clientSecret, authURL, baseURL, resourceGroup string, options ...ProviderOption) (model.LLM, error) {
	resourceGroup = effectiveResourceGroup(resourceGroup)
	configured := &Provider{bedrockIdleTimeout: defaultBedrockIdleTimeout, bedrockHeartbeatInterval: defaultBedrockHeartbeatInterval}
	for _, option := range options {
		if option != nil {
			if err := option(configured); err != nil {
				return nil, err
			}
		}
	}
	if !strings.HasSuffix(baseURL, "/v2") {
		if strings.HasSuffix(baseURL, "/") {
			baseURL += "v2"
		} else {
			baseURL += "/v2"
		}
	}

	// Discovery and inference share this provider-local token cache. Discarding
	// discovery's valid token would make the first inference depend on a second
	// exchange; no token is shared across provider configurations.
	transport := &sapTransport{
		base:          httpool.Transport(),
		clientID:      clientID,
		clientSecret:  clientSecret,
		authURL:       authURL,
		resourceGroup: resourceGroup,
	}

	deploymentID, err := resolveDeploymentIDWithTransport(ctx, modelName, baseURL, resourceGroup, transport)
	if err != nil {
		return nil, err
	}

	// Initialize OpenAI provider for fallback/delegation
	// We construct the full URL for OpenAI provider: baseURL + /inference/deployments/{id}
	// go-openai appends /chat/completions
	deploymentURL := fmt.Sprintf("%s/inference/deployments/%s", baseURL, deploymentID)

	openaiConfig := goopenai.DefaultConfig(clientSecret) // Token is handled by transport, but config needs something
	openaiConfig.BaseURL = deploymentURL
	openaiConfig.HTTPClient = &http.Client{
		Transport: transport,
	}
	openaiConfig.APIType = goopenai.APITypeOpenAI

	// Create the wrapped OpenAI provider. GPT-6 models require the Responses API
	// for function tools; the SAP deployment endpoint supports the same suffix.
	client := goopenai.NewClientWithConfig(openaiConfig)
	op := newOpenAIProvider(client, modelName)

	return &Provider{
		openaiProvider: op,
		httpClient: &http.Client{
			Transport: transport,
			// No timeout for streaming - data flows continuously
		},
		baseURL:                  baseURL,
		deploymentID:             deploymentID,
		modelName:                modelName,
		authConfig:               transport,
		bedrockIdleTimeout:       configured.bedrockIdleTimeout,
		bedrockHeartbeatInterval: configured.bedrockHeartbeatInterval,
	}, nil
}

const maxSAPDeploymentResponseBytes = 8 << 20

// readSAPDeploymentResponse bounds success and error bodies alike.
func readSAPDeploymentResponse(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxSAPDeploymentResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read SAP deployment response: %w", err)
	}
	if len(data) > maxSAPDeploymentResponseBytes {
		return nil, errors.New("SAP deployment response too large")
	}
	return data, nil
}

// resolveDeploymentIDWithConfig finds the deployment ID for a given model name using explicit config.
func resolveDeploymentIDWithConfig(ctx context.Context, modelName, clientID, clientSecret, authURL, baseURL, resourceGroup string) (string, error) {
	resourceGroup = effectiveResourceGroup(resourceGroup)
	t := &sapTransport{
		base:          httpool.Transport(),
		clientID:      clientID,
		clientSecret:  clientSecret,
		authURL:       authURL,
		resourceGroup: resourceGroup,
	}

	return resolveDeploymentIDWithTransport(ctx, modelName, baseURL, resourceGroup, t)
}

func resolveDeploymentIDWithTransport(ctx context.Context, modelName, baseURL, resourceGroup string, t *sapTransport) (string, error) {
	if mapped, ok := ModelIDMap[modelName]; ok {
		modelName = mapped
	}
	if !strings.HasSuffix(baseURL, "/v2") {
		baseURL = strings.TrimRight(baseURL, "/") + "/v2"
	}

	requestURL, err := url.Parse(baseURL + "/lm/deployments")
	if err != nil {
		return "", err
	}
	query := requestURL.Query()
	query.Set("status", "RUNNING")
	query.Set("resourceGroup", resourceGroup)
	requestURL.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(ctx, "GET", requestURL.String(), nil)
	if err != nil {
		return "", err
	}

	client := &http.Client{Transport: t, Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := readSAPDeploymentResponse(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("failed to list deployments: %s, body: %s", resp.Status, string(body))
	}

	var result struct {
		Resources []struct {
			ID      string `json:"id"`
			Details struct {
				Resources struct {
					BackendDetails struct {
						Model struct {
							Name string `json:"name"`
						} `json:"model"`
					} `json:"backendDetails"`
				} `json:"resources"`
			} `json:"details"`
			Status string `json:"status"`
		} `json:"resources"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}

	for _, res := range result.Resources {
		if res.Status == "RUNNING" && res.Details.Resources.BackendDetails.Model.Name == modelName {
			return res.ID, nil
		}
	}

	return "", fmt.Errorf("no running deployment found for model: %s", modelName)
}

func (p *Provider) Name() string {
	return p.modelName
}

func (p *Provider) GenerateContent(ctx context.Context, req *model.LLMRequest, streaming bool) iter.Seq2[*model.LLMResponse, error] {
	if strings.HasPrefix(p.modelName, "anthropic--") || strings.HasPrefix(p.modelName, "amazon--") {
		return p.generateBedrockContent(ctx, req, streaming)
	}
	if strings.HasPrefix(p.modelName, "gemini-") {
		return p.generateVertexContent(ctx, req, streaming)
	}
	return p.openaiProvider.GenerateContent(ctx, req, streaming)
}

type sapTransport struct {
	base          http.RoundTripper
	clientID      string
	clientSecret  string
	authURL       string
	resourceGroup string

	token     string
	expiresAt time.Time
	mu        sync.Mutex
}

func (t *sapTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Recover authentication rejection (401), not resource permission failures
	// (403). Renewing credentials must not retry a SAP authorization denial.
	return httpool.RoundTripWithToken(req, t.base, t.getTokenForRequest, t.invalidateToken, func(clone *http.Request, token string) {
		clone.Header.Set("Authorization", "Bearer "+token)
		clone.Header.Set("AI-Resource-Group", t.resourceGroup)
		if strings.Contains(clone.URL.Path, "/chat/completions") {
			q := clone.URL.Query()
			if q.Get("api-version") == "" {
				q.Set("api-version", "2024-12-01-preview")
				clone.URL.RawQuery = q.Encode()
			}
		}
	}, func(status int) bool { return status == http.StatusUnauthorized })
}

func (t *sapTransport) invalidateToken(rejected string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token == rejected {
		t.token = ""
		t.expiresAt = time.Time{}
	}
}

func (t *sapTransport) getToken() (string, error) {
	return t.getTokenForRequest(context.Background(), "")
}

const maxSAPAuthResponseBytes = 1 << 20

func (t *sapTransport) getTokenForRequest(ctx context.Context, rejected string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if t.token != "" && t.token != rejected && time.Now().Before(t.expiresAt) {
		return t.token, nil
	}
	// Clear stale/rejected state before exchange, including every failure path.
	t.token = ""
	t.expiresAt = time.Time{}
	data := url.Values{"grant_type": {"client_credentials"}, "client_id": {t.clientID}, "client_secret": {t.clientSecret}}
	authReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.authURL, "/")+"/oauth/token", strings.NewReader(data.Encode()))
	if err != nil {
		return "", errors.New("SAP token exchange: invalid authentication URL")
	}
	authReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpool.Client(10 * time.Second).Do(authReq)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("SAP token exchange failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("SAP token exchange failed: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSAPAuthResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("SAP token exchange: unreadable response")
	}
	if len(body) > maxSAPAuthResponseBytes {
		return "", errors.New("SAP token exchange: response too large")
	}
	var result struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if json.Unmarshal(body, &result) != nil {
		return "", errors.New("SAP token exchange: invalid response")
	}
	if strings.TrimSpace(result.AccessToken) == "" || result.ExpiresIn <= 0 || result.ExpiresIn > int64((1<<63-1)/time.Second) || result.AccessToken == rejected {
		return "", errors.New("SAP token exchange: invalid token or lifetime")
	}
	t.token = result.AccessToken
	t.expiresAt = time.Now().Add(time.Duration(result.ExpiresIn)*time.Second - 30*time.Second)
	return t.token, nil
}

// ModelConfig contains configuration for a specific model
type ModelConfig struct {
	MaxTokens     int
	ContextWindow int
	NoTemperature bool
}

// ModelConfigs contains configuration for all supported models
var ModelConfigs = map[string]ModelConfig{
	// Anthropic models via Bedrock.
	// Claude 4.x and later: temperature is deprecated — must be omitted entirely.
	"anthropic--claude-4.8-opus":   {MaxTokens: 64000, ContextWindow: 200000, NoTemperature: true},
	"anthropic--claude-4.7-opus":   {MaxTokens: 64000, ContextWindow: 200000, NoTemperature: true},
	"anthropic--claude-4.6-opus":   {MaxTokens: 64000, ContextWindow: 200000, NoTemperature: true},
	"anthropic--claude-4.6-sonnet": {MaxTokens: 64000, ContextWindow: 200000, NoTemperature: true},
	"anthropic--claude-4.5-sonnet": {MaxTokens: 64000, ContextWindow: 200000, NoTemperature: true},
	"anthropic--claude-4.5-opus":   {MaxTokens: 64000, ContextWindow: 200000, NoTemperature: true},
	"anthropic--claude-4.5-haiku":  {MaxTokens: 64000, ContextWindow: 200000, NoTemperature: true},
	"anthropic--claude-4-sonnet":   {MaxTokens: 64000, ContextWindow: 200000, NoTemperature: true},
	"anthropic--claude-4-opus":     {MaxTokens: 64000, ContextWindow: 200000, NoTemperature: true},
	// Claude 3.x: temperature is still supported.
	"anthropic--claude-3.7-sonnet": {MaxTokens: 64000, ContextWindow: 200000},
	"anthropic--claude-3.5-sonnet": {MaxTokens: 8192, ContextWindow: 200000},
	"anthropic--claude-3-sonnet":   {MaxTokens: 4096, ContextWindow: 200000},
	"anthropic--claude-3-haiku":    {MaxTokens: 4096, ContextWindow: 200000},
	"anthropic--claude-3-opus":     {MaxTokens: 4096, ContextWindow: 200000},

	// Gemini models via Vertex
	"gemini-2.5-pro":   {MaxTokens: 65536, ContextWindow: 1048576},
	"gemini-2.5-flash": {MaxTokens: 65536, ContextWindow: 1048576},

	// OpenAI models
	"gpt-4":         {MaxTokens: 4096, ContextWindow: 200000},
	"gpt-4o":        {MaxTokens: 4096, ContextWindow: 200000},
	"gpt-4o-mini":   {MaxTokens: 4096, ContextWindow: 200000},
	"gpt-4.1":       {MaxTokens: 32768, ContextWindow: 1047576},
	"gpt-4.1-mini":  {MaxTokens: 32768, ContextWindow: 1047576},
	"gpt-4.1-nano":  {MaxTokens: 32768, ContextWindow: 1047576},
	"gpt-5":         {MaxTokens: 128000, ContextWindow: 272000},
	"gpt-5-nano":    {MaxTokens: 128000, ContextWindow: 272000},
	"gpt-5-mini":    {MaxTokens: 128000, ContextWindow: 272000},
	"gpt-5.4":       {MaxTokens: 128000, ContextWindow: 272000},
	"gpt-5.5":       {MaxTokens: 128000, ContextWindow: 272000},
	"gpt-5.6-luna":  {MaxTokens: 128000, ContextWindow: 272000},
	"gpt-5.6-sol":   {MaxTokens: 128000, ContextWindow: 272000},
	"gpt-5.6-terra": {MaxTokens: 128000, ContextWindow: 272000},

	// Reasoning models
	"o1":      {MaxTokens: 4096, ContextWindow: 200000},
	"o3":      {MaxTokens: 100000, ContextWindow: 200000},
	"o3-mini": {MaxTokens: 4096, ContextWindow: 200000},
	"o4-mini": {MaxTokens: 100000, ContextWindow: 200000},

	// Perplexity models
	"sonar":     {MaxTokens: 128000, ContextWindow: 128000},
	"sonar-pro": {MaxTokens: 128000, ContextWindow: 200000},
}

// GetModelConfig returns the configuration for a model, with fallback defaults.
//
// Temperature handling for unknown anthropic--claude-X models:
//   - Major version ≤ 3 (e.g. claude-3.x): temperature IS supported → NoTemperature: false
//   - Major version ≥ 4 (e.g. claude-4.x, claude-5.x, …): temperature is deprecated
//     → NoTemperature: true. This covers any future model not yet in the static map.
//   - Non-Anthropic models: temperature included (NoTemperature: false)
func GetModelConfig(modelName string) ModelConfig {
	if config, ok := ModelConfigs[modelName]; ok {
		return config
	}
	// For unknown anthropic--claude-X models, infer from the major version:
	// only Claude 3.x and below support temperature; 4.x and above do not.
	if strings.HasPrefix(modelName, "anthropic--claude-") {
		rest := strings.TrimPrefix(modelName, "anthropic--claude-")
		// rest starts with the major version digits followed by "." or "-"
		dotIdx := strings.IndexAny(rest, ".-")
		if dotIdx > 0 {
			if major, err := strconv.Atoi(rest[:dotIdx]); err == nil {
				noTemp := major >= 4
				return ModelConfig{MaxTokens: 64000, ContextWindow: 200000, NoTemperature: noTemp}
			}
		}
	}
	// Default fallback for all other unknown models (OpenAI, Gemini, etc.)
	return ModelConfig{MaxTokens: 64000, ContextWindow: 200000}
}

// ModelIDMap maps friendly model names to SAP AI Core model names
var ModelIDMap = map[string]string{
	"gpt-4o":        "gpt-4o",
	"gpt-4o-mini":   "gpt-4o-mini",
	"gpt-4":         "gpt-4",
	"gpt-3.5-turbo": "gpt-3.5-turbo",
	"o1":            "o1",
	"o4-mini":       "o4-mini",
	"gpt-5":         "gpt-5",
}

// ResolveDeploymentID finds the deployment ID for a given model name.
func ResolveDeploymentID(ctx context.Context, modelName string) (string, error) {
	return resolveDeploymentIDWithConfig(ctx, modelName, os.Getenv("AICORE_CLIENT_ID"), os.Getenv("AICORE_CLIENT_SECRET"), os.Getenv("AICORE_AUTH_URL"), os.Getenv("AICORE_BASE_URL"), os.Getenv("AICORE_RESOURCE_GROUP"))
}

// ListModels fetches the list of available models from running deployments.
func ListModels(ctx context.Context, clientID, clientSecret, authURL, baseURL, resourceGroup string) ([]string, error) {
	resourceGroup = effectiveResourceGroup(resourceGroup)
	t := &sapTransport{
		base:          httpool.Transport(),
		clientID:      clientID,
		clientSecret:  clientSecret,
		authURL:       authURL,
		resourceGroup: resourceGroup,
	}

	if !strings.HasSuffix(baseURL, "/v2") {
		if strings.HasSuffix(baseURL, "/") {
			baseURL += "v2"
		} else {
			baseURL += "/v2"
		}
	}

	requestURL, err := url.Parse(baseURL + "/lm/deployments")
	if err != nil {
		return nil, err
	}
	query := requestURL.Query()
	query.Set("status", "RUNNING")
	query.Set("resourceGroup", resourceGroup)
	requestURL.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", requestURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	client := &http.Client{Transport: t, Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch deployments: %w", err)
	}
	defer resp.Body.Close()

	body, err := readSAPDeploymentResponse(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s, body: %s", resp.Status, string(body))
	}

	var result struct {
		Resources []struct {
			Details struct {
				Resources struct {
					BackendDetails struct {
						Model struct {
							Name string `json:"name"`
						} `json:"model"`
					} `json:"backendDetails"`
				} `json:"resources"`
			} `json:"details"`
			Status string `json:"status"`
		} `json:"resources"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	modelSet := make(map[string]bool)
	for _, res := range result.Resources {
		if res.Status == "RUNNING" {
			name := res.Details.Resources.BackendDetails.Model.Name
			if name != "" {
				modelSet[name] = true
			}
		}
	}

	var models []string
	for m := range modelSet {
		models = append(models, m)
	}
	sort.Strings(models)
	return models, nil
}

// ModelInfo represents enhanced model metadata for SAP AI Core
type ModelInfo struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	ContextLength   int    `json:"context_length,omitempty"`
	MaxOutputTokens int    `json:"max_completion_tokens,omitempty"`
	SupportsTools   *bool  `json:"supports_tools,omitempty"`
}

const maxSAPCatalogResponseBytes = 8 << 20

// Catalog metadata and deployment metadata have independent lifetimes. Learning
// an output limit invalidates deployment metadata without discarding the catalog.
type sapCatalogVersion struct {
	Name          string `json:"name"`
	IsLatest      bool   `json:"isLatest"`
	ContextLength int    `json:"contextLength"`
}

type sapCatalogResponse struct {
	Resources []struct {
		Model    string              `json:"model"`
		Versions []sapCatalogVersion `json:"versions"`
	} `json:"resources"`
}

type sapCatalogCacheEntry struct {
	Windows   map[string]int
	FetchedAt time.Time
}

type sapMetadataCacheEntry struct {
	Models    []ModelInfo
	FetchedAt time.Time
}

var (
	sapModelCacheMu  sync.RWMutex
	sapModelCache    = make(map[[32]byte]sapMetadataCacheEntry)
	sapCatalogCache  = make(map[[32]byte]sapCatalogCacheEntry)
	sapModelCacheTTL = time.Hour
)

func normalizedSAPBaseURL(baseURL string) string {
	baseURL = strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(baseURL, "/v2") {
		baseURL += "/v2"
	}
	return baseURL
}

func sapConnectionKey(clientID, clientSecret, authURL, baseURL, resourceGroup string) [32]byte {
	// JSON framing avoids collisions between values containing separators.
	identity, _ := json.Marshal([]string{normalizedSAPBaseURL(baseURL), strings.TrimRight(authURL, "/"), clientID, clientSecret, effectiveResourceGroup(resourceGroup)})
	return sha256.Sum256(identity)
}

func catalogVersionContext(versions []sapCatalogVersion) int {
	latestCount, latest, positive := 0, 0, 0
	ambiguous := false
	for _, v := range versions {
		if v.IsLatest {
			latestCount++
			latest = v.ContextLength
		}
		if v.ContextLength > 0 {
			if positive != 0 && positive != v.ContextLength {
				ambiguous = true
			}
			positive = v.ContextLength
		}
	}
	if latestCount == 1 {
		return max(latest, 0)
	}
	if latestCount > 1 || ambiguous {
		return 0
	}
	return positive
}

// GetModelContextWindow returns the catalog capacity for an exact model ID.
// Zero means no unambiguous positive metadata is available; no static default
// is returned here, so callers can distinguish metadata from fallback values.
func GetModelContextWindow(ctx context.Context, modelName, clientID, clientSecret, authURL, baseURL, resourceGroup string) (int, error) {
	windows, err := fetchSAPCatalog(ctx, clientID, clientSecret, authURL, baseURL, resourceGroup)
	return windows[modelName], err
}

func fetchSAPCatalog(ctx context.Context, clientID, clientSecret, authURL, baseURL, resourceGroup string) (map[string]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if clientID == "" || clientSecret == "" || authURL == "" || baseURL == "" {
		return nil, errors.New("SAP catalog: configuration incomplete")
	}
	key := sapConnectionKey(clientID, clientSecret, authURL, baseURL, resourceGroup)
	sapModelCacheMu.RLock()
	cached, ok := sapCatalogCache[key]
	sapModelCacheMu.RUnlock()
	if ok && time.Since(cached.FetchedAt) < sapModelCacheTTL {
		return cached.Windows, nil // Immutable after insertion; never exposed publicly.
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, normalizedSAPBaseURL(baseURL)+"/lm/scenarios/foundation-models/models", nil)
	if err != nil {
		return nil, errors.New("SAP catalog: invalid URL")
	}
	client := &http.Client{Transport: &sapTransport{base: httpool.Transport(), clientID: clientID, clientSecret: clientSecret, authURL: authURL, resourceGroup: effectiveResourceGroup(resourceGroup)}}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("SAP catalog: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("SAP catalog: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSAPCatalogResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("SAP catalog: unreadable response")
	}
	if len(body) > maxSAPCatalogResponseBytes {
		return nil, errors.New("SAP catalog: response too large")
	}
	var result sapCatalogResponse
	if json.Unmarshal(body, &result) != nil {
		return nil, errors.New("SAP catalog: invalid response")
	}
	windows := make(map[string]int)
	seen := make(map[string]bool)
	for _, resource := range result.Resources {
		if resource.Model == "" {
			continue
		}
		if seen[resource.Model] {
			windows[resource.Model] = 0 // Duplicate resources cannot establish an authority.
			continue
		}
		seen[resource.Model] = true
		windows[resource.Model] = catalogVersionContext(resource.Versions)
	}
	sapModelCacheMu.Lock()
	sapCatalogCache[key] = sapCatalogCacheEntry{Windows: windows, FetchedAt: time.Now()}
	sapModelCacheMu.Unlock()
	return windows, nil
}

func copySAPModels(models []ModelInfo) []ModelInfo {
	result := append([]ModelInfo(nil), models...)
	for i := range result {
		if result[i].SupportsTools != nil {
			v := *result[i].SupportsTools
			result[i].SupportsTools = &v
		}
	}
	return result
}

// ListModelsWithMetadata fetches running deployments and overlays catalog context
// capacity. Catalog outages preserve discovery and static fallback metadata.
func ListModelsWithMetadata(ctx context.Context, clientID, clientSecret, authURL, baseURL, resourceGroup string) ([]ModelInfo, error) {
	if clientID == "" || clientSecret == "" || authURL == "" || baseURL == "" {
		return nil, errors.New("SAP metadata: configuration incomplete")
	}
	key := sapConnectionKey(clientID, clientSecret, authURL, baseURL, resourceGroup)
	// Check cache first; never retain a list beyond its catalog's expiry.
	sapModelCacheMu.RLock()
	cached, ok := sapModelCache[key]
	catalog, catalogOK := sapCatalogCache[key]
	if ok && catalogOK && time.Since(cached.FetchedAt) < sapModelCacheTTL && time.Since(catalog.FetchedAt) < sapModelCacheTTL {
		result := copySAPModels(cached.Models)
		sapModelCacheMu.RUnlock()
		return result, nil
	}
	sapModelCacheMu.RUnlock()

	// Fetch model IDs using existing ListModels
	modelIDs, err := ListModels(ctx, clientID, clientSecret, authURL, normalizedSAPBaseURL(baseURL), resourceGroup)
	if err != nil {
		return nil, err
	}

	windows, catalogErr := fetchSAPCatalog(ctx, clientID, clientSecret, authURL, baseURL, resourceGroup)

	// Enrich with ModelConfigs metadata; learned limits override MaxOutputTokens
	// and SupportsTools when known.
	var models []ModelInfo
	limits := getModelLimitsStore()
	for _, id := range modelIDs {
		config := GetModelConfig(id)
		contextLength := config.ContextWindow
		if windows[id] > 0 {
			contextLength = windows[id]
		}
		maxOut := config.MaxTokens
		var supportsTools *bool
		if limits != nil {
			if entry, err := limits.Get(ctx, sapAICoreProviderType, id); err == nil && entry != nil {
				if entry.MaxOutputTokens > 0 {
					maxOut = entry.MaxOutputTokens
				}
				if entry.SupportsTools != nil {
					supportsTools = entry.SupportsTools
				}
			}
		}
		models = append(models, ModelInfo{
			ID:              id,
			Name:            id,
			ContextLength:   contextLength,
			MaxOutputTokens: maxOut,
			SupportsTools:   supportsTools,
		})
	}

	// Do not cache fallback lists caused by a catalog outage: the next fetch
	// should recover immediately when the catalog becomes available.
	if catalogErr == nil {
		sapModelCacheMu.Lock()
		sapModelCache[key] = sapMetadataCacheEntry{Models: copySAPModels(models), FetchedAt: time.Now()}
		sapModelCacheMu.Unlock()
	}

	return copySAPModels(models), nil
}

func (p *Provider) generateBedrockContent(ctx context.Context, req *model.LLMRequest, streaming bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		// Get model-specific config
		config := GetModelConfig(p.modelName)

		// Convert request using bedrock protocol with model-specific maxTokens.
		// Anthropic models get prompt-cache breakpoints unless the endpoint
		// has already rejected them.
		cached := p.usePromptCache()
		payload, err := p.bedrockPayload(req, config, cached)
		if err != nil {
			yield(nil, err)
			return
		}
		var uncached func() ([]byte, error)
		if cached {
			uncached = func() ([]byte, error) { return p.bedrockPayload(req, config, false) }
		}

		if streaming {
			p.generateBedrockStream(ctx, payload, uncached, yield)
			return
		}
		url := fmt.Sprintf("%s/inference/deployments/%s/invoke", p.baseURL, p.deploymentID)

		var resp *http.Response
		for {
			httpReq, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(payload))
			if err != nil {
				yield(nil, err)
				return
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("AI-Resource-Group", p.authConfig.resourceGroup)
			// Token is added by transport

			resp, err = p.httpClient.Do(httpReq)
			if err != nil {
				yield(nil, err)
				return
			}
			if resp.StatusCode == http.StatusOK {
				break
			}
			body, readErr := io.ReadAll(resp.Body)
			resp.Body.Close()
			if readErr != nil {
				body = []byte(fmt.Sprintf("<unreadable: %v>", readErr))
			}
			if uncached != nil && isPromptCacheRejection(resp.StatusCode, body) {
				p.disablePromptCache()
				payload, err = uncached()
				uncached = nil
				if err != nil {
					yield(nil, err)
					return
				}
				continue
			}
			yield(nil, llmerror.NewFromResponse("sap-bedrock", resp, body))
			return
		}
		defer resp.Body.Close()

		// Non-streaming response
		body, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			body = []byte(fmt.Sprintf("<unreadable: %v>", readErr))
		}
		llmResp, err := bedrock.ParseResponse(body)
		if err != nil {
			yield(nil, err)
			return
		}
		yield(llmResp, nil)
	}
}

// usePromptCache reports whether Anthropic prompt-cache breakpoints should be
// added to this provider's Bedrock requests.
func (p *Provider) usePromptCache() bool {
	return strings.HasPrefix(p.modelName, "anthropic--") && !p.promptCacheOff.Load()
}

// bedrockPayload converts and serializes a Bedrock request, optionally with
// prompt-cache breakpoints.
func (p *Provider) bedrockPayload(req *model.LLMRequest, config ModelConfig, cached bool) ([]byte, error) {
	bedrockReq, err := bedrock.ConvertRequest(req, config.MaxTokens, config.NoTemperature)
	if err != nil {
		return nil, err
	}
	if cached {
		bedrock.ApplyPromptCache(bedrockReq)
	}
	return json.Marshal(bedrockReq)
}

// isPromptCacheRejection reports whether an HTTP error is the endpoint refusing
// the cache_control field.
func isPromptCacheRejection(status int, body []byte) bool {
	return status == http.StatusBadRequest && strings.Contains(strings.ToLower(string(body)), "cache_control")
}

// disablePromptCache turns prompt caching off for this provider, logging once.
func (p *Provider) disablePromptCache() {
	if p.promptCacheOff.CompareAndSwap(false, true) {
		slog.Warn("sap: prompt caching rejected; disabled for this provider", "model", p.modelName)
	}
}

// bedrockIdleReader keeps parsing, progress and yield on the iterator goroutine.
// Only the blocking upstream Read runs in a worker. No read-ahead occurs while
// parsing or yielding, so a slow consumer cannot trigger an idle recovery.
// HTTP response bodies guarantee Close unblocks Read; every worker is joined.
type bedrockIdleReader struct {
	body            io.ReadCloser
	ctx             context.Context
	cancel          context.CancelFunc
	idle, heartbeat time.Duration
	lastActivity    *time.Time
	receivedBytes   bool
	nextHeartbeat   time.Time
	report          func()
	closeOnce       sync.Once
}

func (r *bedrockIdleReader) Close() error {
	r.closeOnce.Do(func() { r.cancel(); _ = r.body.Close() })
	return nil
}

func (r *bedrockIdleReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	idle := time.NewTimer(r.idle)
	if !r.receivedBytes {
		if !idle.Stop() {
			<-idle.C
		}
	}
	defer idle.Stop()
	heartbeat := time.NewTimer(max(time.Until(r.nextHeartbeat), 0))
	defer heartbeat.Stop()
	type result struct {
		n   int
		err error
	}
	for {
		done := make(chan result, 1)
		go func() { n, err := r.body.Read(p); done <- result{n, err} }()
		for {
			select {
			case got := <-done:
				if err := r.ctx.Err(); err != nil {
					return 0, err
				}
				if got.n > 0 {
					r.receivedBytes = true
					*r.lastActivity = time.Now()
				}
				if got.n > 0 || got.err != nil {
					return got.n, got.err
				}
				// A zero-byte read is not activity; keep the same idle timer.
				goto nextRead
			case <-r.ctx.Done():
				_ = r.Close()
				<-done
				return 0, r.ctx.Err()
			case <-idle.C:
				// Prefer bytes already received over a simultaneously ready timer.
				select {
				case got := <-done:
					if err := r.ctx.Err(); err != nil {
						return 0, err
					}
					if got.n > 0 {
						r.receivedBytes = true
						*r.lastActivity = time.Now()
						return got.n, got.err
					}
					if got.err != nil {
						return 0, got.err
					}
				default:
					_ = r.Close()
					<-done
				}
				_ = r.Close()
				return 0, ErrBedrockStreamIdle
			case <-heartbeat.C:
				if r.ctx.Err() == nil {
					r.report()
				}
				r.nextHeartbeat = time.Now().Add(r.heartbeat)
				heartbeat.Reset(r.heartbeat)
			}
		}
	nextRead:
	}
}

// generateBedrockStream owns reset recovery. Before output it may replay; after
// text it makes an explicit continuation request, never replays the original.
// Tools remain buffered by the parser until a successful message_stop.
const (
	maxBedrockConsecutiveFailures = 3
	maxBedrockStreamSegments      = 12
)

// uncached, when non-nil, rebuilds the payload without prompt-cache
// breakpoints; it is used at most once if the endpoint rejects cache_control.
func (p *Provider) generateBedrockStream(ctx context.Context, payload []byte, uncached func() ([]byte, error), yield func(*model.LLMResponse, error) bool) {
	started := time.Now()
	idle, heartbeat := p.bedrockIdleTimeout, p.bedrockHeartbeatInterval
	if idle <= 0 {
		idle = defaultBedrockIdleTimeout
	}
	if heartbeat <= 0 {
		heartbeat = defaultBedrockHeartbeatInterval
	}
	originalPayload := payload
	visible := false
	var completedText strings.Builder
	fail := func(err error) {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if visible {
			err = fmt.Errorf("sap-bedrock %w", llmerror.NewInterruptedStream(err))
		}
		yield(nil, err)
	}
	endpoint := fmt.Sprintf("%s/inference/deployments/%s/invoke-with-response-stream", p.baseURL, p.deploymentID)
	consecutiveFailures := 0
	for segment := 0; segment < maxBedrockStreamSegments; segment++ {
		var attemptText strings.Builder
		if err := ctx.Err(); err != nil {
			fail(err)
			return
		}
		attemptCtx, cancelAttempt := context.WithCancel(ctx)
		lastActivity := time.Now()
		report := func(progress providerstreaming.Progress) {
			if ctx.Err() != nil {
				return
			}
			if progress.Kind == "" {
				progress.Kind = providerstreaming.KindPhase
			}
			progress.Attempt, progress.MaxAttempts = segment+1, maxBedrockStreamSegments
			progress.Elapsed, progress.LastActivity = time.Since(started), time.Since(lastActivity)
			providerstreaming.Report(ctx, progress)
		}
		req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			cancelAttempt()
			fail(err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("AI-Resource-Group", p.authConfig.resourceGroup)
		resp, streamErr := p.httpClient.Do(req)
		if streamErr == nil {
			reader := &bedrockIdleReader{body: resp.Body, ctx: attemptCtx, cancel: cancelAttempt, idle: idle, heartbeat: heartbeat, lastActivity: &lastActivity, nextHeartbeat: time.Now().Add(heartbeat)}
			reader.report = func() {
				report(providerstreaming.Progress{Kind: providerstreaming.KindHeartbeat, Phase: providerstreaming.PhaseWaiting})
			}
			resp.Body = reader
			if resp.StatusCode != http.StatusOK {
				body, readErr := io.ReadAll(resp.Body)
				resp.Body.Close()
				if readErr != nil {
					body = []byte(fmt.Sprintf("<unreadable: %v>", readErr))
				}
				cancelAttempt()
				// The rejection arrives before any output, so the original
				// request can be replaced and replayed without caching.
				if uncached != nil && !visible && completedText.Len() == 0 && isPromptCacheRejection(resp.StatusCode, body) {
					p.disablePromptCache()
					payload, err = uncached()
					uncached = nil
					if err != nil {
						fail(err)
						return
					}
					originalPayload = payload
					segment--
					continue
				}
				fail(llmerror.NewFromResponse("sap-bedrock", resp, body))
				return
			}
			for response, parseErr := range bedrock.ParseStreamWithProgress(resp.Body, report) {
				if ctx.Err() != nil {
					streamErr = ctx.Err()
					break
				}
				if parseErr != nil {
					streamErr = parseErr
					break
				}
				if response != nil && response.Content != nil {
					for _, part := range response.Content.Parts {
						if part != nil && (part.Text != "" || part.FunctionCall != nil || part.FunctionResponse != nil) {
							visible = true
						}
						if response.Partial && part != nil && !part.Thought {
							attemptText.WriteString(part.Text)
						}
					}
					if !response.Partial && completedText.Len() > 0 {
						// Final content must match all displayed deltas for persistence.
						copyResponse := *response
						copyContent := *response.Content
						copyContent.Parts = append([]*genai.Part{{Text: completedText.String()}}, response.Content.Parts...)
						copyResponse.Content = &copyContent
						response = &copyResponse
					}
				}
				if !yield(response, nil) {
					resp.Body.Close()
					return
				}
			}
			resp.Body.Close()
			if streamErr == nil {
				return
			}
		}
		cancelAttempt()
		if ctx.Err() != nil {
			streamErr = ctx.Err()
		}
		if !(isTransientStreamReset(streamErr) || errors.Is(streamErr, ErrBedrockStreamIdle)) {
			fail(streamErr)
			return
		}
		madeProgress := attemptText.Len() > 0
		completedText.WriteString(attemptText.String())
		// Partial visible text is continued with an explicit assistant-prefix
		// request below. This avoids replaying the original request while allowing
		// idle watchdog failures to recover exactly like HTTP/2 stream resets.
		if madeProgress {
			consecutiveFailures = 0
		} else {
			consecutiveFailures++
		}
		if completedText.Len() > 0 {
			payload, err = bedrockContinuationPayload(originalPayload, completedText.String())
			if err != nil {
				fail(err)
				return
			}
		}
		if segment == maxBedrockStreamSegments-1 {
			fail(fmt.Errorf("SAP Bedrock stream exceeded %d productive continuation segments: %w", maxBedrockStreamSegments, streamErr))
			return
		}
		if ctx.Err() == nil {
			providerstreaming.Report(ctx, providerstreaming.Progress{Kind: providerstreaming.KindRecovery, Phase: providerstreaming.PhaseRecovering, Attempt: segment + 2, MaxAttempts: maxBedrockStreamSegments, Elapsed: time.Since(started), LastActivity: time.Since(lastActivity)})
		}
		slog.Warn("SAP Bedrock stream interrupted; recovering", "segment", segment+2, "max_segments", maxBedrockStreamSegments, "consecutive_failures", consecutiveFailures, "idle", errors.Is(streamErr, ErrBedrockStreamIdle), "continuation", completedText.Len() > 0)
		timer := time.NewTimer(time.Duration(min(consecutiveFailures+1, maxBedrockConsecutiveFailures)) * 50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			fail(ctx.Err())
			return
		case <-timer.C:
		}
	}
}

// isTransientStreamReset deliberately excludes general network/EOF/provider
// errors. net/http's bundled HTTP/2 implementation has an unexported error type;
// recognize only its exact stream-reset shape as a compatibility fallback.
func isTransientStreamReset(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var reset http2.StreamError
	if errors.As(err, &reset) {
		return reset.Code == http2.ErrCodeInternal || reset.Code == http2.ErrCodeRefusedStream
	}
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		rest, ok := strings.CutPrefix(cause.Error(), "stream error: stream ID ")
		if !ok {
			continue
		}
		id, code, ok := strings.Cut(rest, "; ")
		if !ok {
			continue
		}
		if _, parseErr := strconv.ParseUint(id, 10, 32); parseErr != nil {
			continue
		}
		code = strings.TrimSuffix(code, "; received from peer")
		if code == "INTERNAL_ERROR" || code == "REFUSED_STREAM" {
			return true
		}
	}
	return false
}

func (p *Provider) generateVertexContent(ctx context.Context, req *model.LLMRequest, streaming bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		maxTokens := resolveMaxOutputTokens(ctx, p.modelName)
		omitTools := resolveOmitTools(ctx, p.modelName)
		retriedMaxOut := false
		retriedNoTools := false

		for {
			resp, body, err := p.doVertexRequest(ctx, req, streaming, maxTokens, omitTools)
			if err != nil {
				yield(nil, err)
				return
			}

			if resp.StatusCode == http.StatusOK {
				if streaming {
					visible := false
					for llmResp, parseErr := range vertex.ParseStreamWithProgress(resp.Body, func(progress providerstreaming.Progress) { providerstreaming.Report(ctx, progress) }) {
						if parseErr != nil {
							// Progress and buffered tools do not count as emitted output.
							// Once content escapes, outer retry/compaction must not replay it.
							if visible {
								parseErr = fmt.Errorf("sap-vertex %w", llmerror.NewInterruptedStream(parseErr))
							}
							resp.Body.Close()
							yield(nil, parseErr)
							return
						}
						if llmResp != nil && llmResp.Content != nil {
							for _, part := range llmResp.Content.Parts {
								if part != nil && (part.Text != "" || part.FunctionCall != nil || part.FunctionResponse != nil || part.InlineData != nil) {
									visible = true
								}
							}
						}
						if !yield(llmResp, nil) {
							resp.Body.Close()
							return
						}
					}
					resp.Body.Close()
					return
				}
				llmResp, parseErr := vertex.ParseResponse(body)
				resp.Body.Close()
				if parseErr != nil {
					yield(nil, parseErr)
					return
				}
				yield(llmResp, nil)
				return
			}

			resp.Body.Close()
			llmErr := llmerror.NewFromResponse("sap-vertex", resp, body)
			bodyStr := string(body)

			if resp.StatusCode == http.StatusBadRequest {
				// Learn maxOutputTokens from the error and retry once.
				if !retriedMaxOut {
					if learned, ok := llmerror.ParseMaxOutputTokensLimit(bodyStr); ok && learned > 0 && learned < maxTokens {
						if s := getModelLimitsStore(); s != nil {
							if upsertErr := s.UpsertMaxOutput(ctx, sapAICoreProviderType, p.modelName, learned, "learned_400"); upsertErr != nil {
								slog.Warn("failed to persist learned maxOutputTokens",
									"component", "sap-vertex", "model", p.modelName, "max", learned, "error", upsertErr)
							} else {
								invalidateModelCache()
								slog.Info("learned maxOutputTokens from provider 400",
									"component", "sap-vertex", "model", p.modelName, "max", learned)
							}
						}
						maxTokens = learned
						retriedMaxOut = true
						continue
					}
				}

				// Learn that the model rejects function calling and retry once without tools.
				if !retriedNoTools && !omitTools && llmerror.IsNoFunctionCalling(bodyStr) && requestHasTools(req) {
					if s := getModelLimitsStore(); s != nil {
						if upsertErr := s.UpsertSupportsTools(ctx, sapAICoreProviderType, p.modelName, false, "learned_400"); upsertErr != nil {
							slog.Warn("failed to persist learned supports_tools=false",
								"component", "sap-vertex", "model", p.modelName, "error", upsertErr)
						} else {
							invalidateModelCache()
							slog.Info("learned model does not support function calling",
								"component", "sap-vertex", "model", p.modelName)
						}
					}
					omitTools = true
					retriedNoTools = true
					continue
				}
			}

			yield(nil, llmErr)
			return
		}
	}
}

func requestHasTools(req *model.LLMRequest) bool {
	return req != nil && req.Config != nil && (len(req.Config.Tools) > 0 || req.Config.ToolConfig != nil)
}

// doVertexRequest builds and executes one Vertex generateContent call.
// On HTTP 200 with streaming, the caller owns resp.Body.
// On HTTP 200 with non-streaming (or any error status), body is fully read
// and resp.Body is still open for the caller to Close.
func (p *Provider) doVertexRequest(ctx context.Context, req *model.LLMRequest, streaming bool, maxTokens int, omitTools bool) (*http.Response, []byte, error) {
	if omitTools {
		req = requestWithoutTools(req)
	}
	vertexReq, err := vertex.ConvertRequest(req, maxTokens)
	if err != nil {
		return nil, nil, err
	}
	payload, err := json.Marshal(vertexReq)
	if err != nil {
		return nil, nil, err
	}

	var url string
	if streaming {
		url = fmt.Sprintf("%s/inference/deployments/%s/models/%s:streamGenerateContent?alt=sse", p.baseURL, p.deploymentID, p.modelName)
	} else {
		url = fmt.Sprintf("%s/inference/deployments/%s/models/%s:generateContent", p.baseURL, p.deploymentID, p.modelName)
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(payload))
	if err != nil {
		return nil, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("AI-Resource-Group", p.authConfig.resourceGroup)

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return nil, nil, err
	}

	if resp.StatusCode == http.StatusOK && streaming {
		return resp, nil, nil
	}

	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		body = []byte(fmt.Sprintf("<unreadable: %v>", readErr))
	}
	return resp, body, nil
}
