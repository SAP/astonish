package launcher

import (
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
)

func TestBrowserConfigFromAppInstalledBrowser(t *testing.T) {
	if browserConfigFromApp(nil).Headless || browserConfigFromApp(&config.AppConfig{}).Headless {
		t.Fatal("default is not headed")
	}
	headless := true
	cfg := browserConfigFromApp(&config.AppConfig{Browser: config.BrowserAppConfig{
		Headless: &headless, ChromePath: "/installed/chromium", RemoteCDPURL: "ws://browser:9222", Proxy: "http://proxy:8080", NavigationTimeout: 12,
	}})
	if !cfg.Headless || cfg.ChromePath != "/installed/chromium" || cfg.RemoteCDPURL != "ws://browser:9222" || cfg.Proxy != "http://proxy:8080" || cfg.NavigationTimeout != 12*time.Second {
		t.Fatalf("browser overrides lost: %+v", cfg)
	}
}
