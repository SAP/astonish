package baseconfig

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func TestImageMarkerRoundTrip(t *testing.T) {
	raw, err := ImageMarker()
	if err != nil {
		t.Fatal(err)
	}
	img, err := ParseImageMarker(raw)
	if err != nil {
		t.Fatal(err)
	}
	def := DefaultBaseConfig()
	if !def.CoveredBy(img) {
		t.Fatalf("image marker %s must cover the default config", raw)
	}
}

func TestCoveredByAndRenderOnTop(t *testing.T) {
	img := ImageConfig()
	cases := []struct {
		name      string
		cfg       BaseConfig
		img       *BaseConfig
		wantSteps bool
		wantFull  bool
	}{
		{"default fully provided", BaseConfig{Core: true, Browser: BrowserConfig{Engine: "default"}}, &img, false, false},
		{"subset fully provided", BaseConfig{Core: true, Browser: BrowserConfig{Engine: "none"}}, &img, false, false},
		{"extra steps on top", BaseConfig{Core: true, Browser: BrowserConfig{Engine: "default"}, ExtraSteps: []string{"echo hi"}}, &img, true, false},
		{"unknown optional tool only", BaseConfig{Core: true, OptionalTools: []string{"gone"}}, &img, false, false},
		{"minimal image builds all", BaseConfig{Core: true, Browser: BrowserConfig{Engine: "default"}}, nil, true, true},
		{"image without browser builds all", BaseConfig{Core: true, Browser: BrowserConfig{Engine: "default"}}, &BaseConfig{Core: true, Browser: BrowserConfig{Engine: "none"}}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps, err := tc.cfg.RenderOnTop(tc.img)
			if err != nil {
				t.Fatal(err)
			}
			if (len(steps) > 0) != tc.wantSteps {
				t.Fatalf("steps = %v", steps)
			}
			full, _ := tc.cfg.Render()
			if tc.wantFull && len(steps) != len(full) {
				t.Fatalf("want the full %d steps, got %d", len(full), len(steps))
			}
			if !tc.wantFull && tc.wantSteps && (len(steps) != 1 || steps[0] != "echo hi") {
				t.Fatalf("only the extra step must remain: %v", steps)
			}
		})
	}
}

// The checked-in script must match the generator, so the image installs
// exactly what Render would build.
func TestImageInstallScriptCheckedIn(t *testing.T) {
	got, err := ImageInstallScript()
	if err != nil {
		t.Fatal(err)
	}
	_, file, _, _ := runtime.Caller(0)
	path := filepath.Join(filepath.Dir(file), "../../../docker/sandbox-base/astonish-base-tools.sh")
	want, err := os.ReadFile(path) // #nosec G304 -- repository file
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("%s is stale; run `make sandbox-base-tools`", path)
	}
	for _, needle := range []string{"amd64)", "arm64)", "hwcap_mask.so", "kasmvncserver_bookworm_", "nodesource", "/etc/astonish-base-image.json", "/tmp/kasmvnc.deb'\\'' | sha256sum -c -", "nodesource-repo.gpg.key'\\'' | sha256sum -c -", "astral-sh/uv/releases/download/"} {
		if !strings.Contains(got, needle) {
			t.Fatalf("script missing %q", needle)
		}
	}
	if m := regexp.MustCompile(`\|\s*(ba)?sh\b`).FindString(got); m != "" {
		t.Fatalf("script must not pipe a download into a shell (%q)", m)
	}
	for _, bad := range []string{"astral.sh/uv/install.sh", "setup_22.x"} {
		if strings.Contains(got, bad) {
			t.Fatalf("script must not use unpinned installer %q", bad)
		}
	}
	if strings.Count(got, "hwcap_mask.so") == 0 || strings.Index(got, "hwcap_mask") < strings.Index(got, "arm64)") {
		t.Fatal("the arm64 HWCAP shim must only be in the arm64 branch")
	}
}

// The arm64 Chromium shim needs gcc only to compile. Removing gcc with
// autoremove unconditionally also removed build-essential (and make) that
// the core tools install, so the default @base image had no make.
func TestImageScriptKeepsBuildEssentialAfterShim(t *testing.T) {
	script, err := ImageInstallScript()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script, "'apt-get remove -y gcc && apt-get autoremove -y'") {
		t.Fatal("gcc is removed unconditionally after the arm64 shim (drops build-essential/make)")
	}
	if !strings.Contains(script, "command -v gcc >/dev/null 2>&1 || { apt-get install -y gcc") {
		t.Fatal("shim does not reuse an installed gcc")
	}
}
