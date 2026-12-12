package docker

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// sfbFileService is a test-owned persistent file service. It verifies every
// signed capability and answers only for storage generations it was told
// exist; it never provisions anything on read.
type sfbFileService struct {
	t      *testing.T
	key    []byte
	mu     sync.Mutex
	known  map[store.FileStorageBinding]string // "" = present; otherwise error code
	grants []sandbox.FileServiceGrant
	server *httptest.Server
}

func sfbNewFileService(t *testing.T) *sfbFileService {
	t.Helper()
	_, key := sharedHomeTestConfig()
	f := &sfbFileService{t: t, key: key, known: map[store.FileStorageBinding]string{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *sfbFileService) client() *sandbox.FileServiceClient {
	return &sandbox.FileServiceClient{URL: f.server.URL, HTTP: f.server.Client()}
}

func (f *sfbFileService) frame(w http.ResponseWriter, kind byte, b []byte) {
	var h [5]byte
	h[0] = kind
	binary.BigEndian.PutUint32(h[1:], uint32(len(b)))
	if _, err := w.Write(h[:]); err != nil {
		f.t.Error(err)
		return
	}
	if _, err := w.Write(b); err != nil {
		f.t.Error(err)
	}
}

func (f *sfbFileService) serve(w http.ResponseWriter, r *http.Request) {
	_ = http.NewResponseController(w).EnableFullDuplex()
	var req sandbox.FileServiceRequest
	if r.Method != http.MethodPost || r.URL.Path != "/v1/operation" || json.NewDecoder(r.Body).Decode(&req) != nil {
		f.t.Error("malformed file service request")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	part, _, _ := strings.Cut(req.Capability, ".")
	raw, err := base64.RawURLEncoding.DecodeString(part)
	var g sandbox.FileServiceGrant
	if err != nil || json.Unmarshal(raw, &g) != nil {
		f.t.Error("malformed grant")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	signed, err := sandbox.SignFileServiceGrant(f.key, g)
	if err != nil || !hmac.Equal([]byte(signed), []byte(req.Capability)) || g.RequestDigest != sandbox.FileServiceRequestDigest(req.Request) {
		f.t.Error("unsigned or mismatched capability")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	f.mu.Lock()
	f.grants = append(f.grants, g)
	code, ok := f.known[g.Binding]
	f.mu.Unlock()
	if !ok {
		code = string(sandbox.BotHomeFileNotFound)
	}
	w.WriteHeader(http.StatusOK)
	state := sandbox.FileServiceDurable
	if code == "" {
		f.frame(w, 1, []byte("{\"entries\":[],\"next\":\"\"}\n"))
	} else {
		f.frame(w, 1, []byte("{\"error\":{\"code\":\""+code+"\"}}\n"))
		state = sandbox.FileServiceFailed
	}
	receipt, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: state})
	f.frame(w, 3, receipt)
}

func (f *sfbFileService) set(t *testing.T, db *DockerBackend, h *sandbox.BotHomeBinding, code string) {
	t.Helper()
	b, err := db.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.known[*b] = code
	f.mu.Unlock()
}

func (f *sfbFileService) snapshot() []sandbox.FileServiceGrant {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sandbox.FileServiceGrant(nil), f.grants...)
}

// sfbAssertOnlyExactList requires exactly n signed public list operations for
// the exact storage binding: no ensure/provisioning, no sibling generation.
func (f *sfbFileService) sfbAssertOnlyExactList(t *testing.T, db *DockerBackend, h *sandbox.BotHomeBinding, n int) {
	t.Helper()
	want, err := db.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	grants := f.snapshot()
	if len(grants) != n {
		t.Fatalf("want %d file operations, got %+v", n, grants)
	}
	for _, g := range grants {
		if g.Operation != "list" || g.Domain != sandbox.FileServicePublic || g.Namespace != sandbox.FileServiceSessions || g.Binding != *want {
			t.Fatalf("recovery provisioned, fell back or selected another generation: %+v", g)
		}
	}
}

// sfbBackend wires the shared file service and a Docker CLI fake that records
// and rejects every invocation: recovery must never touch per-Bot volumes,
// helpers or compute.
func sfbBackend(t *testing.T, f *sfbFileService) (*DockerBackend, string) {
	t.Helper()
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	runtime := filepath.Join(dir, "docker")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + quoteShell(trace) + "\necho 'unexpected docker command' >&2\nexit 1\n"
	if err := os.WriteFile(runtime, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: runtime, UppersDir: dir}}
	c, key := sharedHomeTestConfig()
	db.SetFileService(f.client(), c.StorageInstanceID, c.Audience, c.Docker.Volume, key)
	return db, trace
}

func sfbAssertNoDocker(t *testing.T, trace string) {
	t.Helper()
	data, err := os.ReadFile(trace)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(data) != 0 {
		t.Fatalf("recovery invoked Docker (volume/helper/compute): %q", data)
	}
}
