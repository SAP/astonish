package tools

import (
	"strings"
	"testing"
)

func TestBrowserNavigateDescription_InstalledChromium(t *testing.T) {
	for _, want := range []string{"/usr/bin/chromium", "overlay", "headed KasmVNC :0", "9223", "9222", "6901", "live proof", "without downloading", "localhost", "container bridge IP"} {
		if !strings.Contains(BrowserNavigateDescription, want) {
			t.Errorf("browser navigation description missing %q", want)
		}
	}
	for _, forbidden := range []string{"NOT on PATH", "Do not use which chromium", "patched Chromium"} {
		if strings.Contains(BrowserNavigateDescription, forbidden) {
			t.Errorf("obsolete guidance %q", forbidden)
		}
	}
	for _, declaration := range browserToolDeclarations() {
		if declaration.Name == "browser_navigate" && declaration.Description != BrowserNavigateDescription {
			t.Fatal("catalog and runtime navigation descriptions must agree")
		}
	}
}
