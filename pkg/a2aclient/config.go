package a2aclient

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/a2a"
)

// DefaultTimeout is the per-request timeout used when an agent sets none.
const DefaultTimeout = 30 * time.Second

// ParseTimeout parses an A2A agent timeout. Empty returns DefaultTimeout.
// Go duration strings ("30s", "2m") are accepted, and a bare integer is
// interpreted as seconds ("300" → 5m) since that is the common user intent.
// Zero or negative values are rejected.
func ParseTimeout(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DefaultTimeout, nil
	}
	var d time.Duration
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n > int64((1<<63-1)/int64(time.Second)) {
			return 0, fmt.Errorf("invalid timeout %q: too large", raw)
		}
		d = time.Duration(n) * time.Second
	} else {
		d, err = time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("invalid timeout %q: use a duration like \"30s\" or \"5m\", or a number of seconds", raw)
		}
	}
	if d <= 0 {
		return 0, fmt.Errorf("invalid timeout %q: must be greater than zero", raw)
	}
	return d, nil
}

// A2AAgentConfig holds configuration for connecting to a single remote A2A agent.
type A2AAgentConfig struct {
	Name            string            `json:"name" yaml:"name"`
	URL             string            `json:"url" yaml:"url"`                                             // Base URL of remote agent
	CredentialName  string            `json:"credential_name,omitempty" yaml:"credential_name,omitempty"` // Reference to credential in store
	AuthType        string            `json:"auth_type,omitempty" yaml:"auth_type,omitempty"`             // bearer, api_key, oauth
	Enabled         *bool             `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Headers         map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"` // Additional headers
	RefreshInterval time.Duration     `json:"-" yaml:"-"`                                 // How often to re-fetch agent card
	Timeout         time.Duration     `json:"-" yaml:"-"`                                 // Per-request timeout
	CachedCard      *a2a.AgentCard    `json:"-" yaml:"-"`                                 // Cached agent card (not serialized)
}

// IsEnabled returns true if the agent is enabled (defaults to true if not set).
func (c *A2AAgentConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// A2AClientConfig holds configuration for all remote A2A agent connections.
type A2AClientConfig struct {
	Agents map[string]A2AAgentConfig `json:"agents" yaml:"agents"`
}
