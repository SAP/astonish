//go:build linux

package sandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestFileServiceLinuxCommitAcceptance(t *testing.T) {
	root := t.TempDir()
	key := bytes.Repeat([]byte("k"), 32)
	service, err := NewFileService(FileServiceConfig{Root: root, StorageInstanceID: "test-volume", Audience: "test-files", SigningKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	server := httptest.NewServer(service)
	defer server.Close()
	c := FileServiceClient{URL: server.URL}
	g := testFileServiceGrant([]byte(`{"op":"ensure"}`))
	call := func(raw json.RawMessage, body []byte, allow bool) ([]byte, error) {
		g.OperationID = uuid.NewString()
		g.RequestDigest = FileServiceRequestDigest(raw)
		var q struct {
			Op string `json:"op"`
		}
		_ = json.Unmarshal(raw, &q)
		g.Operation = q.Op
		token, e := SignFileServiceGrant(key, g)
		if e != nil {
			return nil, e
		}
		var out bytes.Buffer
		_, e = c.Do(t.Context(), token, raw, bytes.NewReader(body), &out, func(f func() error) error {
			if !allow {
				return ErrFileServiceDenied
			}
			return f()
		})
		return out.Bytes(), e
	}
	if _, err = call(json.RawMessage(`{"op":"ensure"}`), nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err = call(json.RawMessage(`{"op":"write","path":"a","size":3,"create_only":true}`), []byte("old"), true); err != nil {
		t.Fatal(err)
	}
	digest := FileServiceRequestDigest([]byte("old"))
	raw := json.RawMessage(`{"op":"write","path":"a","size":3,"expected":"` + digest + `"}`)
	if _, err = call(raw, []byte("new"), false); !errors.Is(err, ErrFileServiceDenied) {
		t.Fatal(err)
	}
	public := filepath.Join(root, fileServiceResourcePath(g), "public")
	b, err := os.ReadFile(filepath.Join(public, "a"))
	if err != nil || string(b) != "old" {
		t.Fatal(string(b), err)
	}
	if err = os.Symlink("a", filepath.Join(public, "symlink")); err != nil {
		t.Fatal(err)
	}
	if _, err = call(json.RawMessage(`{"op":"open","path":"symlink"}`), nil, true); err == nil {
		t.Fatal("symlink allowed")
	}
	if err = os.Link(filepath.Join(public, "a"), filepath.Join(public, "hardlink")); err != nil {
		t.Fatal(err)
	}
	if _, err = call(json.RawMessage(`{"op":"open","path":"hardlink"}`), nil, true); err == nil {
		t.Fatal("hardlink allowed")
	}
}

func TestFileServiceLinuxPurgeAdmission(t *testing.T) {
	root := t.TempDir()
	key := bytes.Repeat([]byte("k"), 32)
	s, err := NewFileService(FileServiceConfig{Root: root, StorageInstanceID: "test-volume", Audience: "test-files", SigningKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g := testFileServiceGrant([]byte(`{"op":"ensure"}`))
	first, err := openFileServiceRoots(s.root, g, true)
	if err != nil {
		t.Fatal(err)
	}
	g.Domain = FileServiceArchive
	g.Operation = "purge"
	if second, e := openFileServiceRoots(s.root, g, false); e == nil {
		second.Close()
		t.Fatal("purge admitted while stream active")
	}
	first.Close()
	second, err := openFileServiceRoots(s.root, g, false)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
}

// Exercise the real confined engines through HTTP rather than a mocked protocol.
func TestFileServiceLinuxProtectedArchiveRoundTrip(t *testing.T) {
	root := t.TempDir()
	key := bytes.Repeat([]byte("k"), 32)
	s, err := NewFileService(FileServiceConfig{Root: root, StorageInstanceID: "test-volume", Audience: "test-files", SigningKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	finished := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r)
		finished <- struct{}{}
	}))
	defer server.Close()
	c := FileServiceClient{URL: server.URL}
	g := testFileServiceGrant([]byte(`{"op":"ensure"}`))
	call := func(domain FileServiceDomain, raw json.RawMessage, body []byte, allow bool) ([]byte, FileServiceReceipt, error) {
		g.Domain = domain
		g.OperationID = uuid.NewString()
		g.RequestDigest = FileServiceRequestDigest(raw)
		var q struct {
			Op string `json:"op"`
		}
		if e := json.Unmarshal(raw, &q); e != nil {
			t.Fatal(e)
		}
		g.Operation = q.Op
		token, e := SignFileServiceGrant(key, g)
		if e != nil {
			t.Fatal(e)
		}
		var out bytes.Buffer
		r, e := c.Do(t.Context(), token, raw, bytes.NewReader(body), &out, func(commit func() error) error {
			if !allow {
				return ErrFileServiceDenied
			}
			return commit()
		})
		// Denial returns before the server observes transport closure. Wait for its
		// resource lock to be released before the next independent operation.
		<-finished
		return out.Bytes(), r, e
	}
	must := func(domain FileServiceDomain, raw json.RawMessage, body []byte) []byte {
		out, receipt, e := call(domain, raw, body, true)
		if e != nil || receipt.State != FileServiceDurable {
			t.Fatalf("%s: %+v %v", raw, receipt, e)
		}
		return out
	}
	must(FileServicePublic, json.RawMessage(`{"op":"ensure"}`), nil)
	must(FileServicePublic, json.RawMessage(`{"op":"write","path":"public.txt","size":6,"create_only":true}`), []byte("public"))
	content := must(FileServiceContent, json.RawMessage(`{"op":"put","size":6,"kind":"artifact"}`), []byte("secret"))
	var ref struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(content, &ref); err != nil || ref.Path == "" {
		t.Fatal(string(content), err)
	}
	openContent, _ := json.Marshal(map[string]any{"op": "open", "private": true, "path": ref.Path})
	if _, _, e := call(FileServicePublic, openContent, nil, true); !errors.Is(e, ErrFileServiceDenied) {
		t.Fatal("public grant exposed private content", e)
	}
	binding := FileServiceRequestDigest([]byte("archive"))
	task := "tasks/" + uuid.NewString() + "/state/value"
	writeState, _ := json.Marshal(map[string]any{"op": "write", "binding": binding, "path": task, "data": "cHJpdmF0ZQ=="})
	must(FileServiceWorkspace, writeState, nil)
	export, _ := json.Marshal(map[string]any{"op": "export", "binding": binding})
	archive := must(FileServiceArchive, export, nil)
	manifestRaw, body, ok := bytes.Cut(archive, []byte("\n"))
	if !ok {
		t.Fatal("missing archive manifest")
	}
	var manifest BotHomeArchiveManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatal(err)
	}
	if err := manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	restore, _ := json.Marshal(map[string]any{"op": "restore", "binding": binding, "manifest": manifest})
	g.Binding.Generation = uuid.NewString()
	must(FileServicePublic, json.RawMessage(`{"op":"ensure"}`), nil)
	must(FileServiceArchive, restore, body)
	opened := must(FileServiceContent, openContent, nil)
	_, restored, ok := bytes.Cut(opened, []byte("\n"))
	if !ok || string(restored) != "secret" {
		t.Fatal("protected restore", string(opened))
	}
	readState, _ := json.Marshal(map[string]any{"op": "read", "binding": binding, "path": task, "limit": 100})
	if got := must(FileServiceWorkspace, readState, nil); string(bytes.TrimSpace(got)) != `"cHJpdmF0ZQ=="` {
		t.Fatal("workspace restore", string(got))
	}
	if _, _, e := call(FileServiceArchive, restore, body, true); e == nil {
		t.Fatal("restore overwrote populated generation")
	}
	// A denied restore leaves a disposable, fenced generation; it cannot be adopted.
	g.Binding.Generation = uuid.NewString()
	must(FileServicePublic, json.RawMessage(`{"op":"ensure"}`), nil)
	if _, _, e := call(FileServiceArchive, restore, body, false); !errors.Is(e, ErrFileServiceDenied) {
		t.Fatal(e)
	}
	if _, _, e := call(FileServiceContent, openContent, nil, true); !errors.Is(e, ErrFileServiceDenied) {
		t.Fatal("incomplete generation adopted", e)
	}
	must(FileServiceArchive, json.RawMessage(`{"op":"purge"}`), nil)
}

func TestFileServiceLinuxReceiptRestart(t *testing.T) {
	root := t.TempDir()
	key := bytes.Repeat([]byte("k"), 32)
	config := FileServiceConfig{Root: root, StorageInstanceID: "test-volume", Audience: "test-files", SigningKey: key}
	s, err := NewFileService(config)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s)
	c := FileServiceClient{URL: server.URL}
	raw := json.RawMessage(`{"op":"ensure"}`)
	g := testFileServiceGrant(raw)
	token, err := SignFileServiceGrant(key, g)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Do(t.Context(), token, raw, nil, io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	server.Close()
	s.Close()
	s, err = NewFileService(config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	server = httptest.NewServer(s)
	defer server.Close()
	c.URL = server.URL
	if _, err = c.Do(t.Context(), token, raw, nil, io.Discard, nil); !errors.Is(err, ErrFileServiceReplay) {
		t.Fatal("replayed after restart", err)
	}
	original := g.RequestDigest
	g.Domain = FileServiceReceipts
	g.Operation = "receipt"
	for _, digest := range []string{original, FileServiceRequestDigest([]byte("foreign"))} {
		query, _ := json.Marshal(map[string]any{"op": "receipt", "original_digest": digest})
		g.RequestDigest = FileServiceRequestDigest(query)
		token, err = SignFileServiceGrant(key, g)
		if err != nil {
			t.Fatal(err)
		}
		r, e := c.Reconcile(t.Context(), token, query)
		if digest == original && (e != nil || r.OperationID != g.OperationID) {
			t.Fatal(r, e)
		}
		if digest != original && !errors.Is(e, ErrFileServiceUncertain) {
			t.Fatal("foreign receipt reconciled", r, e)
		}
	}
}

// Drop just terminal delivery, after the real engine and receipt publication.
type purgeLostTerminalWriter struct {
	http.ResponseWriter
	dropping  bool
	terminals *atomic.Int32
}

func (w *purgeLostTerminalWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *purgeLostTerminalWriter) Write(p []byte) (int, error) {
	if len(p) == 5 && p[0] == byte(fileServiceTerminal) {
		w.terminals.Add(1)
		w.dropping = true
	}
	if w.dropping {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func TestFileServiceLinuxPurgeRecovery(t *testing.T) {
	root := t.TempDir()
	key := bytes.Repeat([]byte("k"), 32)
	config := FileServiceConfig{Root: root, StorageInstanceID: "test-volume", Audience: "test-files", SigningKey: key}
	service, err := NewFileService(config)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(service)
	facade := &BotFileService{Client: &FileServiceClient{URL: server.URL}, SigningKey: key, StorageInstanceID: config.StorageInstanceID, Audience: config.Audience, Backend: BackendKindDocker}
	home, err := facade.NewBinding(BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = facade.Ensure(t.Context(), home); err != nil {
		t.Fatal(err)
	}
	sibling, err := facade.NewBinding(BotHomeScope{UserID: home.Scope.UserID, BotID: uuid.NewString()}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = facade.Ensure(t.Context(), sibling); err != nil {
		t.Fatal(err)
	}
	siblingBinding, _ := facade.Binding(sibling)
	siblingPath := filepath.Join(root, fileServiceResourcePath(FileServiceGrant{Binding: *siblingBinding, Namespace: FileServiceSessions}), "private", "retained")
	if err = os.WriteFile(siblingPath, []byte("sibling bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	binding, _ := facade.Binding(home)
	g := FileServiceGrant{Binding: *binding, Namespace: FileServiceSessions}
	raw, _ := json.Marshal(map[string]any{"op": "purge", "binding": home.Scope.Key()})
	id := purgeOperationID(g, FileServiceRequestDigest(raw))
	control := filepath.Join(root, fileServiceResourcePath(g), "control")
	server.Close()
	var terminals atomic.Int32
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service.ServeHTTP(&purgeLostTerminalWriter{ResponseWriter: w, terminals: &terminals}, r)
	}))
	facade.Client = &FileServiceClient{URL: server.URL}
	// Immediate receipt reconciliation may turn lost delivery into success.
	if err = facade.Purge(t.Context(), home); err != nil && !errors.Is(err, ErrFileServiceUncertain) {
		t.Fatal(err)
	}
	if retained, e := os.ReadFile(siblingPath); e != nil || string(retained) != "sibling bytes" {
		t.Fatal("sibling purge damage", e)
	}
	if terminals.Load() != 1 {
		t.Fatal("expected one real purge", terminals.Load())
	}
	server.Close()
	service.Close()
	service, err = NewFileService(config)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	server = httptest.NewServer(service)
	defer server.Close()
	facade.Client = &FileServiceClient{URL: server.URL}
	if err = facade.Purge(t.Context(), home); err != nil {
		t.Fatal("restart recovery", err)
	}
	if _, err = os.Stat(filepath.Join(control, "claim-"+id)); err != nil {
		t.Fatal("claim not retained", err)
	}
	for _, data := range []string{"{", `{"operation_id":"` + uuid.NewString() + `","request_digest":"` + FileServiceRequestDigest(raw) + `","state":"durable"}`, `{"operation_id":"` + id + `","request_digest":"` + FileServiceRequestDigest([]byte("foreign")) + `","state":"durable"}`} {
		if err = os.WriteFile(filepath.Join(control, id), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err = facade.Purge(t.Context(), home); !errors.Is(err, ErrFileServiceUncertain) {
			t.Fatal("corrupt/foreign receipt accepted", err)
		}
	}
	if err = os.Remove(filepath.Join(control, id)); err != nil {
		t.Fatal(err)
	}
	if err = facade.Purge(t.Context(), home); !errors.Is(err, ErrFileServiceUncertain) {
		t.Fatal("claim without receipt replayed", err)
	}
	// A direct request also cannot bypass the permanent crash claim.
	g.Protocol, g.Audience, g.Domain, g.Operation, g.OperationID, g.RequestDigest, g.ExpiresAt = FileServiceProtocol, config.Audience, FileServiceArchive, "purge", id, FileServiceRequestDigest(raw), time.Now().Add(time.Minute).Unix()
	token, _ := SignFileServiceGrant(key, g)
	if _, err = facade.Client.Do(t.Context(), token, raw, nil, io.Discard, func(f func() error) error { return f() }); !errors.Is(err, ErrFileServiceReplay) {
		t.Fatal("claim bypass", err)
	}

	// Independent fresh generation: concurrent first callers get a single claim.
	next, err := facade.NewRestoreBinding(home)
	if err != nil {
		t.Fatal(err)
	}
	if err = facade.Ensure(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Go(func() { errs <- facade.Purge(t.Context(), next) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, ErrFileServiceUncertain) {
			t.Fatal(err)
		}
	}
	if err = facade.Purge(t.Context(), next); err != nil {
		t.Fatal("concurrent receipt recovery", err)
	}
	nextBinding, _ := facade.Binding(next)
	ng := FileServiceGrant{Binding: *nextBinding, Namespace: FileServiceSessions}
	nextID := purgeOperationID(ng, FileServiceRequestDigest(raw))
	if id == nextID {
		t.Fatal("generation identity collision")
	}
	entries, err := os.ReadDir(filepath.Join(root, fileServiceResourcePath(ng), "control"))
	if err != nil {
		t.Fatal(err)
	}
	claims := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "claim-") {
			claims++
		}
	}
	if claims != 1 {
		t.Fatal("concurrent claim count", claims)
	}
}
