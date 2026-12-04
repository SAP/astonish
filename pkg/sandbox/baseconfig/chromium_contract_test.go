package baseconfig

import (
	"strings"
	"testing"
)

func TestDefaultBaseConfigUsesStandardBrowser(t *testing.T) {
	cfg := DefaultBaseConfig()
	if cfg.Browser.Engine != "default" {
		t.Fatalf("default browser engine = %q", cfg.Browser.Engine)
	}
	data, err := cfg.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"browser":{"engine":"default"}`) {
		t.Fatalf("unexpected browser configuration: %s", data)
	}
}

func TestPersistedUnsupportedEngineFailsActionably(t *testing.T) {
	cfg, err := LoadFromJSON([]byte(`{"core":true,"browser":{"engine":"removed-engine"}}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = cfg.Render()
	if err == nil || !strings.Contains(err.Error(), "set browser.engine to default or none") {
		t.Fatalf("expected actionable persisted engine validation, got %v", err)
	}
}
