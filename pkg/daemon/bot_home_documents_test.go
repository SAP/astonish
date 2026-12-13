package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// The setup HTTP fixture now has an explicit on-disk file backend, rather than
// succeeding with an unimplemented embedded file capability.
func (s *setupHomeFilesBackend) documentRoot() (string, error) {
	if s.documentsRoot == "" {
		return "", store.ErrBotUnsupported
	}
	return s.documentsRoot, nil
}
func (s *setupHomeFilesBackend) StatBotHomeFile(_ context.Context, h *sandbox.BotHomeBinding, path string) (*store.BotFileEntry, error) {
	root, err := s.documentRoot()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(root, h.Scope.BotID, path))
	if os.IsNotExist(err) {
		return nil, store.ErrBotNotFound
	}
	if err != nil {
		return nil, err
	}
	return &store.BotFileEntry{Path: path, Kind: store.BotFileRegular, SizeBytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}, nil
}
func (s *setupHomeFilesBackend) WriteBotHomeFile(ctx context.Context, h *sandbox.BotHomeBinding, w store.BotFileWrite) (*store.BotFileEntry, error) {
	root, err := s.documentRoot()
	if err != nil {
		return nil, err
	}
	if w.BeforeCommit == nil {
		return nil, store.ErrBotForbidden
	}
	data, err := io.ReadAll(w.Body)
	if err != nil {
		return nil, err
	}
	err = w.BeforeCommit(func() error {
		path := filepath.Join(root, h.Scope.BotID, w.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if !w.CreateOnly {
			return store.ErrBotForbidden
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if os.IsExist(err) {
			return store.ErrBotConflict
		}
		if err != nil {
			return err
		}
		_, err = file.Write(data)
		return errors.Join(err, file.Close())
	})
	if err != nil {
		return nil, err
	}
	return s.StatBotHomeFile(ctx, h, w.Path)
}
func (s *setupHomeFilesBackend) OpenBotHomeFile(ctx context.Context, h *sandbox.BotHomeBinding, path string, r store.BotFileRange) (*store.BotFileStream, error) {
	entry, err := s.StatBotHomeFile(ctx, h, path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(s.documentsRoot, h.Scope.BotID, path))
	if err != nil {
		return nil, err
	}
	if r.Offset < 0 || r.Offset > int64(len(data)) {
		return nil, store.ErrBotInvalid
	}
	data = data[r.Offset:]
	if r.Length > 0 && r.Length < int64(len(data)) {
		data = data[:r.Length]
	}
	return &store.BotFileStream{ReadCloser: io.NopCloser(bytes.NewReader(data)), Entry: *entry}, nil
}

func readSetupDocument(t *testing.T, backend *setupHomeFilesBackend, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(backend.documentsRoot, "test", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

func TestSeedBotIdentitySkipsEmptyFields(t *testing.T) {
	if got := seedBotIdentity(store.BotVersion{}); got != "# Identity\n" {
		t.Fatalf("empty seed=%q", got)
	}
	v := store.BotVersion{Charter: "  Triage support tickets  ", Persona: store.BotPersona{User: "Jorge"}}
	want := "# Identity\n\n## What I am for\nTriage support tickets\n\n## Who I work for\nJorge\n"
	if got := seedBotIdentity(v); got != want {
		t.Fatalf("seed=%q want %q", got, want)
	}
	v.Persona.Identity, v.Persona.Soul = "I am X", "Calm"
	want = "# Identity\n\nI am X\n\n## What I am for\nTriage support tickets\n\n## How I work\nCalm\n\n## Who I work for\nJorge\n"
	if got := seedBotIdentity(v); got != want {
		t.Fatalf("seed=%q want %q", got, want)
	}
}

func TestInitializeBotHomeDocumentsSeedsIdentity(t *testing.T) {
	backend := &setupHomeFilesBackend{documentsRoot: t.TempDir()}
	home := &sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{BotID: "test"}}
	version := store.DefaultBotVersion()
	version.Charter = "Keep the release notes current"
	authorize := func(commit func() error) error { return commit() }
	if err := initializeBotHomeDocuments(context.Background(), backend, home, version, authorize); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(backend.documentsRoot, "test"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "IDENTITY.md,MEMORY.md" {
		t.Fatalf("files=%v", names)
	}
	if identity := readSetupDocument(t, backend, "IDENTITY.md"); !strings.Contains(identity, "## What I am for\nKeep the release notes current\n") {
		t.Fatalf("identity=%q", identity)
	}
	if memory := readSetupDocument(t, backend, "MEMORY.md"); !strings.HasPrefix(memory, "# Memory\n") {
		t.Fatalf("memory=%q", memory)
	}
	for _, legacy := range []string{"SOUL.md", "USER.md", "CHARTER.md"} {
		if _, err := backend.StatBotHomeFile(context.Background(), home, legacy); !errors.Is(err, store.ErrBotNotFound) {
			t.Fatalf("%s created: %v", legacy, err)
		}
	}
}

func TestInitializeBotHomeDocumentsMergesLegacyOnce(t *testing.T) {
	backend := &fileFirstHTTPBackend{setupHomeFilesBackend: setupHomeFilesBackend{documentsRoot: t.TempDir()}}
	home := &sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{BotID: "test"}}
	dir := filepath.Join(backend.documentsRoot, "test")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// CHARTER.md text is already contained in IDENTITY.md and must not be re-added.
	legacy := map[string]string{"SOUL.md": "Calm", "USER.md": "Jorge", "CHARTER.md": "I am X"}
	for name, text := range legacy {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "IDENTITY.md"), []byte("I am X\n"), 0600); err != nil {
		t.Fatal(err)
	}
	version := store.DefaultBotVersion()
	version.Charter = "config text never overwrites the Bot's file"
	authorize := func(commit func() error) error { return commit() }
	if err := initializeBotHomeDocuments(context.Background(), backend, home, version, authorize); err != nil {
		t.Fatal(err)
	}
	first := readSetupDocument(t, &backend.setupHomeFilesBackend, "IDENTITY.md")
	for _, want := range []string{"I am X", "## How I work\nCalm\n", "## Who I work for\nJorge\n"} {
		if !strings.Contains(first, want) {
			t.Fatalf("identity missing %q: %q", want, first)
		}
	}
	if strings.Count(first, "I am X") != 1 || strings.Contains(first, "## What I am for") || strings.Contains(first, version.Charter) {
		t.Fatalf("contained legacy text duplicated or config overwrote: %q", first)
	}
	firstEntry, err := backend.StatBotHomeFile(context.Background(), home, "IDENTITY.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := initializeBotHomeDocuments(context.Background(), backend, home, version, authorize); err != nil {
		t.Fatal(err)
	}
	secondEntry, err := backend.StatBotHomeFile(context.Background(), home, "IDENTITY.md")
	if err != nil {
		t.Fatal(err)
	}
	if second := readSetupDocument(t, &backend.setupHomeFilesBackend, "IDENTITY.md"); second != first || secondEntry.SHA256 != firstEntry.SHA256 {
		t.Fatalf("second merge changed identity: %q -> %q", first, second)
	}
	for name, text := range legacy {
		if got := readSetupDocument(t, &backend.setupHomeFilesBackend, name); got != text {
			t.Fatalf("legacy %s rewritten: %q", name, got)
		}
	}
}

func TestBotFileFirstSetupPreservesOwnerFiles(t *testing.T) {
	backend := &setupHomeFilesBackend{documentsRoot: t.TempDir()}
	home := &sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{BotID: "test"}}
	version := store.DefaultBotVersion()
	version.Persona.Soul = "reviewed initial soul"
	commits := 0
	authorize := func(commit func() error) error { commits++; return commit() }
	if err := initializeBotHomeDocuments(context.Background(), backend, home, version, authorize); err != nil {
		t.Fatal(err)
	}
	if commits != 2 {
		t.Fatalf("commits=%d", commits)
	}
	path := filepath.Join(backend.documentsRoot, "test", "IDENTITY.md")
	if err := os.WriteFile(path, []byte("owner edited identity"), 0600); err != nil {
		t.Fatal(err)
	}
	version.Persona.Soul = "new config, not permission to overwrite"
	if err := initializeBotHomeDocuments(context.Background(), backend, home, version, authorize); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "owner edited identity" || commits != 2 {
		t.Fatalf("overwritten: %q %v commits=%d", data, err, commits)
	}
}
func TestBotFileFirstSetupDeniedCommit(t *testing.T) {
	backend := &setupHomeFilesBackend{documentsRoot: t.TempDir()}
	home := &sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{BotID: "test"}}
	err := initializeBotHomeDocuments(context.Background(), backend, home, store.DefaultBotVersion(), func(func() error) error { return store.ErrBotForbidden })
	if !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal(err)
	}
	if _, err := backend.StatBotHomeFile(context.Background(), home, "IDENTITY.md"); !errors.Is(err, store.ErrBotNotFound) {
		t.Fatalf("denied write created bytes: %v", err)
	}
}
