package api

import (
	"encoding/json"
	"testing"

	"github.com/SAP/astonish/pkg/config"
)

func TestBrowserUpdateRequestInstalledSettings(t *testing.T) {
	var req BrowserUpdateRequest
	if err := json.Unmarshal([]byte(`{"headless":true,"chrome_path":"/installed/chromium","remote_cdp_url":"","proxy":"http://proxy:8080"}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.Headless == nil || !*req.Headless || req.ChromePath != "/installed/chromium" || req.RemoteCDPURL == nil || *req.RemoteCDPURL != "" || req.Proxy == nil {
		t.Fatalf("browser settings lost: %+v", req)
	}
	data, err := json.Marshal(config.BrowserAppConfig{Headless: req.Headless, ChromePath: req.ChromePath, Proxy: *req.Proxy})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 3 || decoded["headless"] != true || decoded["chrome_path"] != "/installed/chromium" {
		t.Fatalf("unexpected browser config: %s", data)
	}
}
