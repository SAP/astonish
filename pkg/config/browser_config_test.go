package config

import (
	"encoding/json"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestBrowserAppConfigInstalledSettingsRoundTrip(t *testing.T) {
	var cfg BrowserAppConfig
	if err := yaml.Unmarshal([]byte("chrome_path: /installed/chromium\nheadless: true\nremote_cdp_url: ws://browser:9222\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Headless == nil || !*cfg.Headless || cfg.ChromePath != "/installed/chromium" || cfg.RemoteCDPURL != "ws://browser:9222" {
		t.Fatalf("settings lost: %+v", cfg)
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip BrowserAppConfig
	if err := json.Unmarshal(data, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if roundTrip.Headless == nil || !*roundTrip.Headless || roundTrip.ChromePath != cfg.ChromePath || roundTrip.RemoteCDPURL != cfg.RemoteCDPURL {
		t.Fatalf("roundtrip lost settings: %+v", roundTrip)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 3 {
		t.Fatalf("unexpected config fields: %s", data)
	}
}
