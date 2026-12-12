package docker

import (
	"bufio"
	"crypto/hmac"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// sfcKey is the fixture signing key shared by the backend and the responder.
var sfcKey = []byte(strings.Repeat("c", 32))

const (
	sfcInstance = "files-fixture-c"
	sfcAudience = "files-fixture-c-audience"
	sfcVolume   = "files-fixture-c-volume"
)

// sfcGrant is one verified, recorded file-service operation.
type sfcGrant struct {
	Grant   sandbox.FileServiceGrant
	Request map[string]any
}

// sfcResponder is a recording signed file-service fixture. It accepts only
// correctly signed grants for this storage instance/audience and records each
// verified grant; per-operation behaviour is delegated to handle.
type sfcResponder struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	grants []sfcGrant
	bad    int
	handle func(w http.ResponseWriter, reader *bufio.Reader, g sandbox.FileServiceGrant, q map[string]any)
}

func sfcNewResponder(t *testing.T, handle func(http.ResponseWriter, *bufio.Reader, sandbox.FileServiceGrant, map[string]any)) *sfcResponder {
	t.Helper()
	r := &sfcResponder{t: t, handle: handle}
	r.server = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.server.Close)
	return r
}

func (r *sfcResponder) serve(w http.ResponseWriter, req *http.Request) {
	_ = http.NewResponseController(w).EnableFullDuplex()
	reader := bufio.NewReader(req.Body)
	line, err := reader.ReadBytes('\n')
	var env sandbox.FileServiceRequest
	if req.Method != http.MethodPost || req.URL.Path != "/v1/operation" || err != nil || json.Unmarshal(line, &env) != nil {
		r.reject(w, "malformed request")
		return
	}
	part, _, _ := strings.Cut(env.Capability, ".")
	raw, err := base64.RawURLEncoding.DecodeString(part)
	var g sandbox.FileServiceGrant
	if err != nil || json.Unmarshal(raw, &g) != nil {
		r.reject(w, "malformed grant")
		return
	}
	signed, err := sandbox.SignFileServiceGrant(sfcKey, g)
	var q map[string]any
	if err != nil || !hmac.Equal([]byte(signed), []byte(env.Capability)) || g.Audience != sfcAudience || g.Binding.StorageInstanceID != sfcInstance || g.Binding.BackendID != string(sandbox.BackendKindDocker) || g.Namespace != sandbox.FileServiceSessions || g.RequestDigest != sandbox.FileServiceRequestDigest(env.Request) || json.Unmarshal(env.Request, &q) != nil || q["op"] != g.Operation {
		r.reject(w, "unsigned or mismatched grant")
		return
	}
	r.mu.Lock()
	r.grants = append(r.grants, sfcGrant{Grant: g, Request: q})
	r.mu.Unlock()
	if g.Operation == "ensure" {
		sfcTerminal(w, g, sandbox.FileServiceDurable)
		return
	}
	r.handle(w, reader, g, q)
}

func (r *sfcResponder) reject(w http.ResponseWriter, why string) {
	r.mu.Lock()
	r.bad++
	r.mu.Unlock()
	r.t.Error("file-service fixture rejected request: " + why)
	http.Error(w, why, http.StatusForbidden)
}

func (r *sfcResponder) recorded() []sfcGrant {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sfcGrant(nil), r.grants...)
}

func sfcFrame(w io.Writer, kind byte, body []byte) {
	var header [5]byte
	header[0] = kind
	binary.BigEndian.PutUint32(header[1:], uint32(len(body)))
	_, _ = w.Write(header[:])
	_, _ = w.Write(body)
}

func sfcTerminal(w io.Writer, g sandbox.FileServiceGrant, state string) {
	raw, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: state})
	sfcFrame(w, 3, raw)
}

// sfcBackend returns a Docker backend whose only storage path is the signed
// shared file service. Its container runtime is a recording script that fails
// every invocation, so any helper/compute container attempt is observable.
func sfcBackend(t *testing.T, r *sfcResponder) (*DockerBackend, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "docker.log")
	script := writeDockerTestScript(t, log, fmt.Sprintf("printf '%%s\\n' \"$*\" >> %s\nexit 23\n", quoteShell(log)))
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: script, UppersDir: t.TempDir()}}
	db.SetFileService(&sandbox.FileServiceClient{URL: r.server.URL, HTTP: r.server.Client()}, sfcInstance, sfcAudience, sfcVolume, sfcKey)
	return db, log
}

// sfcStorage decodes the exact storage binding the backend issued for h.
func sfcStorage(t *testing.T, db *DockerBackend, h *sandbox.BotHomeBinding) store.FileStorageBinding {
	t.Helper()
	b, err := db.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	return *b
}
