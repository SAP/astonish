package astonish

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/config"
)

func TestBrowserSetupInstalledModes(t *testing.T) {
	for _, tc := range []struct{ path, remote, want string }{
		{"", "", "default"}, {"/installed/chromium", "", "custom"}, {"/installed/chromium", "ws://browser:9222", "remote"},
	} {
		cfg := &config.AppConfig{Browser: config.BrowserAppConfig{ChromePath: tc.path, RemoteCDPURL: tc.remote}}
		if got := detectCurrentEngine(cfg); got != tc.want {
			t.Fatalf("mode %s, want %s", got, tc.want)
		}
		if strings.Contains(browserStatusDescription(tc.want, cfg), "download") {
			t.Fatal("setup advertises downloads")
		}
	}
}

func TestBrowserSetupDefaultValidatesBeforeSave(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	dir := t.TempDir()
	// Discovery succeeds but the installed executable is broken. Validation must
	// return an actionable error without changing the existing remote selection.
	if err := os.WriteFile(filepath.Join(dir, "chromium"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	cfg := &config.AppConfig{Browser: config.BrowserAppConfig{RemoteCDPURL: "ws://existing:9222"}}
	if err := configureBrowserDefault(cfg); err == nil || !strings.Contains(err.Error(), "dependencies") {
		t.Fatalf("missing prerequisite error: %v", err)
	}
	if cfg.Browser.RemoteCDPURL != "ws://existing:9222" {
		t.Fatal("failed setup changed config")
	}
}
