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
	"sync/atomic"
	"testing"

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
