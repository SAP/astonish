package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/cache"
	"github.com/SAP/astonish/pkg/config"
)

func TestLazyMCPWithholdCredentials(t *testing.T) {
	secret := NewLazyMCPToolset("mail", []cache.ToolEntry{{Name: "send"}}, config.MCPServerConfig{Command: "mail-mcp", Env: map[string]string{"TOKEN": "{{CREDENTIAL:mail:token}}"}}, false)
	plain := NewLazyMCPToolset("codegraph", []cache.ToolEntry{{Name: "codegraph_explore"}}, config.MCPServerConfig{Command: "npx", Env: map[string]string{"A": "b"}}, false)
	for _, l := range []*LazyMCPToolset{secret, plain} {
		l.SetWithholdCredentials(true)
	}
	if _, err := secret.resolvedServerConfig(context.Background()); !errors.Is(err, ErrMCPCredentialsWithheld) {
		t.Fatalf("credentialed server resolved: %v", err)
	}
	if cfg, err := plain.resolvedServerConfig(context.Background()); err != nil || cfg.Env["A"] != "b" {
		t.Fatalf("plain server = %+v, %v", cfg, err)
	}
	for key, want := range map[string]bool{"GITHUB_TOKEN": true, "OPENAI_API_KEY": true, "DB_PASSWORD": true, "AWS_SECRET_ACCESS_KEY": true, "NODE_ENV": false, "LOG_LEVEL": false, "KEYBOARD_LAYOUT": false} {
		l := NewLazyMCPToolset("x", nil, config.MCPServerConfig{Command: "x", Env: map[string]string{key: "plain-value"}}, false)
		if got := l.NeedsCredentials(); got != want {
			t.Errorf("NeedsCredentials(%s) = %v, want %v", key, got, want)
		}
	}
	empty := NewLazyMCPToolset("x", nil, config.MCPServerConfig{Command: "x", Env: map[string]string{"GITHUB_TOKEN": ""}}, false)
	if empty.NeedsCredentials() {
		t.Error("empty secret-looking value must not count as a credential")
	}
	secret.SetWithholdCredentials(false)
	if _, err := secret.resolvedServerConfig(context.Background()); errors.Is(err, ErrMCPCredentialsWithheld) {
		t.Fatal("withholding must be opt-in")
	}
}
