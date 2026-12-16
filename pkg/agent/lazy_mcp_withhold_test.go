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
	secret.SetWithholdCredentials(false)
	if _, err := secret.resolvedServerConfig(context.Background()); errors.Is(err, ErrMCPCredentialsWithheld) {
		t.Fatal("withholding must be opt-in")
	}
}
