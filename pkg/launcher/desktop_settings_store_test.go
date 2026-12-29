package launcher

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/desktop/engine"
)

// snapshotEncrypted returns the contents of every *.enc file in dir.
func snapshotEncrypted(t *testing.T, dir string) map[string]string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.enc"))
	out := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f) // #nosec G304 -- test temp dir
		if err != nil {
			t.Fatal(err)
		}
		out[f] = string(data)
	}
	return out
}

// TestDesktopSettingsUnreadableCredentialStore: a credential store encrypted
// with another key ("message authentication failed") must not break Settings.
// Providers still list, the problem is reported, and writes that need the
// store are refused without rewriting the unreadable file.
func TestDesktopSettingsUnreadableCredentialStore(t *testing.T) {
	s, dir := newDesktopSettingsForTest(t)
	ctx := context.Background()
	cfg := "general:\n  default_provider: local\n  default_model: m\nproviders:\n  local:\n    type: ollama\n    base_url: http://127.0.0.1:1\n"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	// Encrypt a store with the file key, then make another key current.
	store, err := credentials.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret("provider.other.api_key", desktopTestKey); err != nil {
		t.Fatal(err)
	}
	other, err := credentials.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASTONISH_MASTER_KEY", hex.EncodeToString(other))
	before := snapshotEncrypted(t, dir)
	if len(before) == 0 {
		t.Fatal("no encrypted store was written")
	}

	list, err := s.ListProviders(ctx)
	if err != nil {
		t.Fatalf("ListProviders with an unreadable store: %v", err)
	}
	if len(list) != 1 || list[0].Name != "local" {
		t.Fatalf("list = %+v", list)
	}
	if s.CredentialStoreError() == nil {
		t.Fatal("CredentialStoreError = nil, want the decrypt error")
	}
	err = s.SaveProvider(ctx, "p", "openai_compat", map[string]string{"base_url": "http://x/v1", "api_key": "k"}, true)
	if !errors.Is(err, engine.ErrCredentialStoreUnavailable) {
		t.Fatalf("SaveProvider = %v, want ErrCredentialStoreUnavailable", err)
	}
	if err := s.DeleteProvider(ctx, "local"); !errors.Is(err, engine.ErrCredentialStoreUnavailable) {
		t.Fatalf("DeleteProvider = %v, want ErrCredentialStoreUnavailable", err)
	}
	if err := s.InstallWebSearch(ctx, "tavily", "k"); !errors.Is(err, engine.ErrCredentialStoreUnavailable) {
		t.Fatalf("InstallWebSearch = %v, want ErrCredentialStoreUnavailable", err)
	}
	// Keyless providers and the default model still save.
	if err := s.SaveProvider(ctx, "ol2", "ollama", map[string]string{"base_url": "http://127.0.0.1:2"}, true); err != nil {
		t.Fatalf("keyless SaveProvider: %v", err)
	}
	if err := s.SetDefault(ctx, "ol2", "m2"); err != nil {
		t.Fatalf("SetDefault: %v", err)
	}
	after := snapshotEncrypted(t, dir)
	for f, v := range before {
		if after[f] != v {
			t.Fatalf("the unreadable credential store %s was rewritten", filepath.Base(f))
		}
	}
	if strings.Contains(readConfigYAML(t, dir), "api_key") {
		t.Fatal("a key fell back to config.yaml")
	}

	// With the right key again, the store is usable and nothing was lost.
	t.Setenv("ASTONISH_MASTER_KEY", "")
	if s.CredentialStoreError() != nil {
		t.Fatalf("store still unreadable: %v", s.CredentialStoreError())
	}
	reopened, err := credentials.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.GetSecret("provider.other.api_key") != desktopTestKey {
		t.Fatal("the stored secret was lost")
	}
}
