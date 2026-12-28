package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/mcp"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/netpolicy"
	"github.com/SAP/astonish/pkg/store"
)

// mcpTransportStreamableHTTP is the canonical streamable HTTP transport name
// understood by the sandbox node and the lazy MCP toolset.
const mcpTransportStreamableHTTP = "streamableHTTP"

// isRemoteMCPTransport reports a network MCP transport in any of its
// spellings ("sse", "streamable-http", "streamableHTTP").
func isRemoteMCPTransport(transport string) bool {
	switch strings.ToLower(strings.TrimSpace(transport)) {
	case "sse", "streamable-http", "streamablehttp":
		return true
	}
	return false
}

// canonicalRemoteMCPTransport maps remote transport spellings to the names
// the sandbox node accepts.
func canonicalRemoteMCPTransport(transport string) string {
	if strings.ToLower(strings.TrimSpace(transport)) == "sse" {
		return "sse"
	}
	return mcpTransportStreamableHTTP
}

// remoteMCPDiscoverySandboxed reports whether remote MCP discovery can run
// through a sandbox node (test seam).
var remoteMCPDiscoverySandboxed = func() bool {
	cfg, err := config.LoadAppConfig()
	return err == nil && cfg != nil && sandbox.IsSandboxEnabled(&cfg.Sandbox)
}

// remoteMCPDiscoveryBackend returns the sandbox backend used for remote MCP
// discovery (test seam).
var remoteMCPDiscoveryBackend = func(reg *sandbox.SessionRegistry) (sandbox.Backend, func(), error) {
	cfg, err := config.LoadAppConfig()
	if err != nil || cfg == nil {
		return nil, nil, fmt.Errorf("cannot load app config: %w", err)
	}
	return sandbox.BackendFromAppConfigWithSessions(cfg, reg)
}

// remoteMCPDiscoveryLayerChain resolves the base layer chain for the
// disposable discovery session (test seam).
var remoteMCPDiscoveryLayerChain = resolveBaseLayerChain

// discoverRemoteMCPTools lists the tools of a remote MCP server through the
// sandbox node, exactly like a chat tool call does: a disposable session is
// created, the requester's credential vault is pushed into it (after
// refreshing any OAuth tokens referenced by {{CREDENTIAL:<name>:token}}
// placeholders), and the node connects to the server with origin-restricted
// headers. Placeholders are never expanded on the daemon. The session is
// always destroyed afterwards.
func discoverRemoteMCPTools(ctx context.Context, serverName string, serverCfg config.MCPServerConfig, reg *sandbox.SessionRegistry) (json.RawMessage, error) {
	if strings.TrimSpace(serverCfg.URL) == "" {
		return nil, errors.New("remote MCP server has no URL")
	}
	backend, cleanup, err := remoteMCPDiscoveryBackend(reg)
	if err != nil {
		return nil, fmt.Errorf("sandbox backend unavailable: %w", err)
	}
	if cleanup != nil {
		defer cleanup()
	}

	chain := remoteMCPDiscoveryLayerChain(ctx)
	// Every discovery gets its own session: server names (plg_<plugin>_<server>)
	// and credential names are the same for every user, so a shared session
	// ID would let two users' discoveries destroy each other's session or
	// push one user's credential vault into a session started for another.
	nonce, err := newDiscoverySessionNonce()
	if err != nil {
		return nil, fmt.Errorf("discovery session id: %w", err)
	}
	sessionID := "mcp-discover-" + sanitizeDiscoverySessionPart(serverName) + "-" + nonce
	if _, err := backend.CreateSession(ctx, sandbox.SessionSpec{
		SessionID:  sessionID,
		Type:       sandbox.SessionTypeChat,
		TemplateID: sandbox.BaseTemplateID,
		LayerChain: chain,
		Labels:     map[string]string{"purpose": "mcp-discovery"},
	}); err != nil {
		return nil, fmt.Errorf("create discovery session: %w", err)
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := backend.DestroySession(dctx, sessionID); err != nil {
			slog.Warn("failed to destroy MCP discovery session", "session", sessionID, "error", err)
		}
	}()
	if err := backend.WaitForSessionReady(ctx, sessionID); err != nil {
		return nil, fmt.Errorf("discovery session not ready: %w", err)
	}
	netpolicy.EnsurePreSeedFromContext(ctx, sessionID)

	refreshDiscoveryCredentials(ctx, serverName, serverCfg.Env)
	if err := sandbox.SyncSessionCredentialVault(ctx, backend, nil, sessionID); err != nil {
		return nil, err
	}

	cfg := serverCfg
	cfg.Transport = canonicalRemoteMCPTransport(serverCfg.Transport)
	cfg.Command, cfg.Args, cfg.Bundle = "", nil, nil
	raw, err := json.Marshal(mcp.NodeRequest{Action: mcp.NodeDiscover, Config: cfg})
	if err != nil {
		return nil, err
	}
	var request map[string]any
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, err
	}
	client := sandbox.NewPinnedBackendClient(backend, sandbox.BaseTemplateID, nil, sandbox.ResourceLimits{})
	client.BindSession(sessionID)
	if err := sandbox.EnsureToolClientReady(ctx, client, sessionID); err != nil {
		return nil, err
	}
	out, err := client.Call(sessionID, mcp.NodeOperation, request)
	if err != nil {
		return nil, err
	}
	return remoteDiscoveryToolList(out)
}

// remoteDiscoveryToolList converts the node's {"tools": [...]} discovery
// result into the cached tool list format ([{name, description,
// inputSchema}]).
func remoteDiscoveryToolList(raw json.RawMessage) (json.RawMessage, error) {
	var res struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema,omitempty"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("invalid MCP node discovery result: %w", err)
	}
	type toolEntry struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	}
	entries := make([]toolEntry, 0, len(res.Tools))
	for _, t := range res.Tools {
		if t.Name == "" {
			continue
		}
		entries = append(entries, toolEntry{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return json.Marshal(entries)
}

// refreshDiscoveryCredentials resolves (and so refreshes and persists) every
// OAuth credential referenced as a {{CREDENTIAL:<name>:token}} placeholder,
// so the vault pushed into the sandbox carries a current access token.
func refreshDiscoveryCredentials(ctx context.Context, serverName string, env map[string]string) {
	names := credentials.TokenPlaceholderCredentialNames(env)
	if len(names) == 0 {
		return
	}
	cs := store.CredentialStoreFromContext(ctx)
	if cs == nil {
		return
	}
	for _, name := range names {
		if store.IsInternalCredential(name) {
			continue
		}
		if _, _, err := cs.Resolve(ctx, name); err != nil {
			slog.Warn("mcp discovery: refresh placeholder credential failed", "server", serverName, "credential", name, "error", err)
		}
	}
}

// newDiscoverySessionNonce returns a random per-call session suffix.
func newDiscoverySessionNonce() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func sanitizeDiscoverySessionPart(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}
