package docker

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// sfaService is the shared file service for the offline/prepare/restore
// fixtures. On Linux as root it is the production confined engine
// (sandbox.NewFileService) on a private temporary root, so file bytes are
// physical. Elsewhere it is a recording responder that verifies every signed
// capability and answers with valid receipts using the same wire protocol.
// Both record every verified grant and every in-flight operation.
type sfaService struct {
	t        *testing.T
	key      []byte
	real     bool
	root     string
	server   *httptest.Server
	inflight atomic.Int32

	mu       sync.Mutex
	grants   []sandbox.FileServiceGrant
	ensured  map[store.FileStorageBinding]bool
	denied   map[store.FileStorageBinding]bool
	purged   map[string]store.FileStorageBinding // purge operation ID -> binding
	files    map[store.FileStorageBinding]map[string][]byte
	onEnsure func(sandbox.FileServiceGrant)
}

func sfaNewService(t *testing.T) *sfaService {
	t.Helper()
	c, key := sharedHomeTestConfig()
	s := &sfaService{t: t, key: key, ensured: map[store.FileStorageBinding]bool{}, denied: map[store.FileStorageBinding]bool{}, purged: map[string]store.FileStorageBinding{}, files: map[store.FileStorageBinding]map[string][]byte{}}
	var handler http.Handler = http.HandlerFunc(s.respond)
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		s.real, s.root = true, t.TempDir()
		if err := os.Chmod(s.root, 0700); err != nil {
			t.Fatal(err)
		}
		service, err := sandbox.NewFileService(sandbox.FileServiceConfig{Root: s.root, StorageInstanceID: c.StorageInstanceID, Audience: c.Audience, SigningKey: key})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := service.Close(); err != nil {
				t.Error(err)
			}
		})
		handler = service
	}
	s.server = httptest.NewServer(s.record(handler))
	t.Cleanup(s.server.Close)
	return s
}

func (s *sfaService) client() *sandbox.FileServiceClient {
	h := s.server.Client()
	h.Timeout = 10 * time.Second
	return &sandbox.FileServiceClient{URL: s.server.URL, HTTP: h}
}

// sfaBackend wires the shared file service and a Docker CLI fake that records
// and rejects every invocation: no per-Bot volume, helper or compute command.
func sfaBackend(t *testing.T, s *sfaService) (*DockerBackend, string) {
	t.Helper()
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	db := &DockerBackend{cfg: Config{UppersDir: dir, SandboxImage: "test-image", ContainerRuntimePath: writeDockerTestScript(t, trace, `printf '%s\n' "$*" >> `+quoteShell(trace)+`
echo 'unexpected docker command' >&2
exit 97
`)}}
	c, key := sharedHomeTestConfig()
	db.SetFileService(s.client(), c.StorageInstanceID, c.Audience, c.Docker.Volume, key)
	return db, trace
}

func sfaAssertNoDocker(t *testing.T, trace string) {
	t.Helper()
	data, err := os.ReadFile(trace)
	if err != nil || len(data) != 0 {
		t.Fatalf("file operation invoked the container runtime (volume/helper/compute): %q %v", data, err)
	}
}

// record verifies and records the signed capability, then replays the exact
// envelope to the real engine or responder without buffering the duplex body.
func (s *sfaService) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.inflight.Add(1)
		defer s.inflight.Add(-1)
		in := bufio.NewReader(r.Body)
		line, err := in.ReadBytes('\n')
		var req sandbox.FileServiceRequest
		if err != nil || json.Unmarshal(line, &req) != nil {
			s.t.Error("malformed file service envelope")
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		part, _, _ := strings.Cut(req.Capability, ".")
		raw, err := base64.RawURLEncoding.DecodeString(part)
		var g sandbox.FileServiceGrant
		if err != nil || json.Unmarshal(raw, &g) != nil {
			s.t.Error("malformed grant")
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		c, _ := sharedHomeTestConfig()
		signed, err := sandbox.SignFileServiceGrant(s.key, g)
		if err != nil || !hmac.Equal([]byte(signed), []byte(req.Capability)) || g.RequestDigest != sandbox.FileServiceRequestDigest(req.Request) || g.Audience != c.Audience || g.Binding.StorageInstanceID != c.StorageInstanceID {
			s.t.Error("unsigned or mismatched capability")
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		s.mu.Lock()
		s.grants = append(s.grants, g)
		hook := s.onEnsure
		s.mu.Unlock()
		if g.Operation == "ensure" && hook != nil {
			hook(g)
		}
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(line), in), r.Body}
		next.ServeHTTP(w, r)
	})
}

func (s *sfaService) frame(w http.ResponseWriter, kind byte, b []byte) {
	var h [5]byte
	h[0] = kind
	binary.BigEndian.PutUint32(h[1:], uint32(len(b)))
	_, _ = w.Write(h[:])
	_, _ = w.Write(b)
	_ = http.NewResponseController(w).Flush()
}

func (s *sfaService) terminal(w http.ResponseWriter, g sandbox.FileServiceGrant, state string) {
	raw, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: state})
	s.frame(w, 3, raw)
}

// respond mirrors the production engine's observable contract for the
// operations these fixtures use. It never provisions on read or purge.
func (s *sfaService) respond(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	w.Header().Set("Connection", "close")
	_ = rc.EnableFullDuplex()
	in := bufio.NewReader(r.Body)
	line, _ := in.ReadBytes('\n')
	var req sandbox.FileServiceRequest
	_ = json.Unmarshal(line, &req)
	part, _, _ := strings.Cut(req.Capability, ".")
	raw, _ := base64.RawURLEncoding.DecodeString(part)
	var g sandbox.FileServiceGrant
	_ = json.Unmarshal(raw, &g)
	var q struct {
		Op             string `json:"op"`
		Path           string `json:"path"`
		OriginalDigest string `json:"original_digest"`
	}
	_ = json.Unmarshal(req.Request, &q)
	s.mu.Lock()
	ensured, denied := s.ensured[g.Binding], s.denied[g.Binding]
	deleted := false
	for _, b := range s.purged {
		deleted = deleted || b == g.Binding
	}
	s.mu.Unlock()
	if g.Operation != "ensure" && (!ensured || denied && g.Domain == sandbox.FileServiceArchive) {
		http.Error(w, "resource unavailable", http.StatusForbidden)
		return
	}
	switch {
	case g.Domain == sandbox.FileServiceReceipts && q.Op == "receipt":
		s.mu.Lock()
		_, done := s.purged[g.OperationID]
		s.mu.Unlock()
		state := sandbox.FileServiceNotSubmitted
		if done {
			state = sandbox.FileServiceDurable
		}
		_ = json.NewEncoder(w).Encode(sandbox.FileServiceReceipt{OperationID: g.OperationID, RequestDigest: q.OriginalDigest, State: state})
	case g.Operation == "ensure" && g.Domain == sandbox.FileServicePublic:
		s.mu.Lock()
		s.ensured[g.Binding] = true
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		s.terminal(w, g, sandbox.FileServiceDurable)
	case g.Operation == "purge" && g.Domain == sandbox.FileServiceArchive:
		w.WriteHeader(http.StatusOK)
		s.frame(w, 2, nil)
		decision, err := in.ReadString('\n')
		if err != nil || decision != "commit\n" {
			s.terminal(w, g, sandbox.FileServiceFailed)
			return
		}
		s.mu.Lock()
		s.purged[g.OperationID] = g.Binding
		delete(s.files, g.Binding)
		s.mu.Unlock()
		s.terminal(w, g, sandbox.FileServiceDurable)
	case g.Operation == "open" && g.Domain == sandbox.FileServicePublic && !deleted:
		s.mu.Lock()
		data, ok := s.files[g.Binding][q.Path]
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		if !ok {
			s.frame(w, 1, []byte(`{"error":{"code":"not_found"}}`+"\n"))
			s.terminal(w, g, sandbox.FileServiceFailed)
			return
		}
		sum := sha256.Sum256(data)
		meta, _ := json.Marshal(store.BotFileEntry{Path: q.Path, Kind: store.BotFileRegular, SizeBytes: int64(len(data)), ModifiedAt: time.Now().UTC(), SHA256: hex.EncodeToString(sum[:]), Preview: store.BotFilePreviewText})
		s.frame(w, 1, append(append(meta, '\n'), data...))
		s.terminal(w, g, sandbox.FileServiceDurable)
	default:
		http.Error(w, "denied", http.StatusForbidden)
	}
}

func (s *sfaService) snapshot() []sandbox.FileServiceGrant {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sandbox.FileServiceGrant(nil), s.grants...)
}

func (s *sfaService) storage(t *testing.T, db *DockerBackend, h *sandbox.BotHomeBinding) store.FileStorageBinding {
	t.Helper()
	b, err := db.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	return *b
}

// put stores public bytes: physically in the confined root, or in the responder.
func (s *sfaService) put(t *testing.T, db *DockerBackend, h *sandbox.BotHomeBinding, path string, data []byte) {
	t.Helper()
	if s.real {
		public, err := db.botStorage.PublicSubpath(h)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.root, filepath.FromSlash(public), path), data, 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	b := s.storage(t, db, h)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files[b] == nil {
		s.files[b] = map[string][]byte{}
	}
	s.files[b][path] = append([]byte(nil), data...)
}

// attach holds the resource admission exactly as an active attachment does:
// the service's shared admission lock, or the responder's equivalent denial.
func (s *sfaService) attach(t *testing.T, db *DockerBackend, h *sandbox.BotHomeBinding) func() {
	t.Helper()
	if s.real {
		public, err := db.botStorage.PublicSubpath(h)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(filepath.Join(s.root, filepath.Dir(filepath.FromSlash(public)), "control", "resource-lock"), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
			f.Close()
			t.Fatal(err)
		}
		return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }
	}
	b := s.storage(t, db, h)
	s.mu.Lock()
	s.denied[b] = true
	s.mu.Unlock()
	return func() { s.mu.Lock(); delete(s.denied, b); s.mu.Unlock() }
}

// sfaWaitIdle proves every file-service operation was released.
func (s *sfaService) sfaWaitIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.inflight.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("file service operation not released: %d in flight", s.inflight.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
