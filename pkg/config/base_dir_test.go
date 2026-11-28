package config

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestConfigDirFromBaseExplicit(t *testing.T) {
	tmp := t.TempDir()
	got, err := ConfigDirFromBase(tmp)
	if err != nil {
		t.Fatalf("ConfigDirFromBase(%q) error: %v", tmp, err)
	}
	want := filepath.Join(tmp, "astonish")
	if got != want {
		t.Fatalf("ConfigDirFromBase(%q) = %q, want %q", tmp, got, want)
	}
}

func TestSaveAppConfigToRoundTrips(t *testing.T) {
	tmp := t.TempDir()
	cfg := &AppConfig{
		Providers: map[string]ProviderConfig{
			"openai": {"api_key": "round-trip-key"},
		},
	}
	if err := SaveAppConfigTo(tmp, cfg); err != nil {
		t.Fatalf("SaveAppConfigTo(%q): %v", tmp, err)
	}

	path, err := ConfigPathFromBase(tmp)
	if err != nil {
		t.Fatalf("ConfigPathFromBase(%q): %v", tmp, err)
	}
	wantPath := filepath.Join(tmp, "astonish", "config.yaml")
	if path != wantPath {
		t.Fatalf("ConfigPathFromBase(%q) = %q, want %q", tmp, path, wantPath)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	var loaded AppConfig
	if err := yaml.Unmarshal(data, &loaded); err != nil {
		t.Fatalf("unmarshal saved config: %v", err)
	}
	if got := loaded.Providers["openai"]["api_key"]; got != "round-trip-key" {
		t.Fatalf("round-trip api_key = %q, want %q", got, "round-trip-key")
	}
}

func TestConfigDirFromBaseEmptyMatchesGetConfigDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)

	fromBase, err := ConfigDirFromBase("")
	if err != nil {
		t.Fatalf("ConfigDirFromBase(\"\"): %v", err)
	}
	direct, err := GetConfigDir()
	if err != nil {
		t.Fatalf("GetConfigDir(): %v", err)
	}
	if fromBase != direct {
		t.Fatalf("ConfigDirFromBase(\"\") = %q, GetConfigDir() = %q; must be identical", fromBase, direct)
	}
	if want := filepath.Join(tmp, "astonish"); direct != want {
		t.Fatalf("GetConfigDir() under XDG_CONFIG_HOME = %q, want %q", direct, want)
	}
}

func TestSessionsDirFromBaseExplicit(t *testing.T) {
	tmp := t.TempDir()
	got, err := SessionsDirFromBase(tmp, &SessionConfig{})
	if err != nil {
		t.Fatalf("SessionsDirFromBase(%q): %v", tmp, err)
	}
	want := filepath.Join(tmp, "astonish", "sessions")
	if got != want {
		t.Fatalf("SessionsDirFromBase(%q) = %q, want %q", tmp, got, want)
	}

	custom := &SessionConfig{BaseDir: filepath.Join(tmp, "custom-sessions")}
	got, err = SessionsDirFromBase(tmp, custom)
	if err != nil {
		t.Fatalf("SessionsDirFromBase custom: %v", err)
	}
	if got != custom.BaseDir {
		t.Fatalf("SessionsDirFromBase with BaseDir = %q, want %q", got, custom.BaseDir)
	}
}

func TestLoadCodeUIPreferencesFromMissingIsUnset(t *testing.T) {
	tmp := t.TempDir()
	prefs, err := LoadCodeUIPreferencesFrom(tmp)
	if err != nil {
		t.Fatalf("LoadCodeUIPreferencesFrom(%q): %v", tmp, err)
	}
	if prefs.ThemeID != "" || prefs.Version != 0 {
		t.Fatalf("missing prefs should be zero value, got %+v", prefs)
	}

	path, err := CodeUIPreferencesPathFromBase(tmp)
	if err != nil {
		t.Fatalf("CodeUIPreferencesPathFromBase(%q): %v", tmp, err)
	}
	want := filepath.Join(tmp, "astonish", "code-ui-preferences.json")
	if path != want {
		t.Fatalf("CodeUIPreferencesPathFromBase(%q) = %q, want %q", tmp, path, want)
	}
}
