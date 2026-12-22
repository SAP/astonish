package api

import (
	"strings"
	"testing"
)

func TestSandboxHTML_AppCanvasNeutralDark(t *testing.T) {
	html := buildSandboxFullHTML()

	// Default canvas = Neutral dark (product default) — not the old slate #0b1222 / light #fafbfe.
	if !strings.Contains(html, "#0f0f11") {
		t.Error("sandbox HTML should use Neutral dark canvas #0f0f11 as default")
	}
	if strings.Contains(html, "#160b1f") {
		t.Error("sandbox HTML should no longer default to Nova night #160b1f")
	}
	// Monochrome brand fill needs an on-brand text token + legacy text-white remap.
	if !strings.Contains(html, "--color-on-brand:") {
		t.Error("sandbox @theme missing --color-on-brand")
	}
	if !strings.Contains(html, "onBrand: '--color-on-brand'") {
		t.Error("applyAppCanvas should map onBrand token")
	}
	if !strings.Contains(html, ".bg-brand.text-white") {
		t.Error("sandbox should remap legacy bg-brand text-white for readability")
	}
	if !strings.Contains(html, `.bg-brand:not([class*="text-"])`) {
		t.Error("sandbox should give bare bg-brand fills the on-brand text color")
	}
	if strings.Contains(html, "#0b1222") {
		t.Error("sandbox HTML should not use legacy slate canvas #0b1222")
	}
	if strings.Contains(html, "#fafbfe") {
		t.Error("sandbox HTML should not flip to light canvas #fafbfe")
	}

	// App Canvas token utilities for generated apps.
	for _, token := range []string{
		"--color-app-canvas:",
		"--color-surface:",
		"--color-surface-2:",
		"--color-app:",
		"--color-app-muted:",
		"--color-app-border:",
		"--color-brand:",
	} {
		if !strings.Contains(html, token) {
			t.Errorf("sandbox @theme missing %s", token)
		}
	}

	// Runtime must apply pack tokens from parent postMessage (multi-theme ready).
	if !strings.Contains(html, "function applyAppCanvas") {
		t.Error("sandbox should define applyAppCanvas for brand pack tokens")
	}
	if !strings.Contains(html, "msg.tokens") {
		t.Error("theme handler should apply msg.tokens from parent")
	}
}

