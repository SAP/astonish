// Package botfiles supplies controlled private-content transport for non-files
// tests. It exercises the real client, grants and commit barrier, but is NOT
// evidence of Linux confinement, disk durability or a deployed file service.
package botfiles

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

const (
	maxObject          = 8 << 20
	maxBytes           = 64 << 20
	maxOperations      = 16384
	frameData     byte = 1
	frameReady    byte = 2
	frameTerminal byte = 3
)

type scopeKey struct {
	Binding   store.FileStorageBinding
	Namespace sandbox.FileServiceNamespace
	Domain    sandbox.FileServiceDomain
}
type objectKey struct {
	Scope scopeKey
	Path  string
}
type operationKey struct {
	Scope scopeKey
	ID    string
}
type object struct {
	Entry   store.BotFileEntry
	Data    []byte
	Created time.Time
}

// MemoryState survives replacement harnesses within a test, never process exit.
// Construct with NewMemoryState; all state is private and synchronized.
type MemoryState struct {
	mu          sync.Mutex
	initialized map[scopeKey]bool
	objects     map[objectKey]object
	operations  map[operationKey]bool
	deleted     map[scopeKey]bool
	uncertain   map[scopeKey]bool
	bytes       int64
}

func NewMemoryState() *MemoryState {
	return &MemoryState{initialized: make(map[scopeKey]bool), objects: make(map[objectKey]object), operations: make(map[operationKey]bool), deleted: make(map[scopeKey]bool), uncertain: make(map[scopeKey]bool)}
}

// Harness is a test-owned HTTP endpoint and its real production client.
type Harness struct {
	Client             *sandbox.FileServiceClient
	Instance, Audience string
	state              *MemoryState
	key                []byte
	server             *httptest.Server
	// Now, when set, is the clock used to validate grant expiry. Tests whose
	// callers run on a virtual clock (testing/synctest) must supply it because
	// this listener runs outside the bubble.
	Now func() time.Time
}

// NewMemory registers endpoint cleanup with t. Reuse state for simulated restart.
func NewMemory(t testing.TB, state *MemoryState) *Harness {
	t.Helper()
	if state == nil {
		state = NewMemoryState()
	}
	h := &Harness{state: state, Instance: "test-private-content", Audience: "test-private-content", key: make([]byte, 32)}
	if _, err := rand.Read(h.key); err != nil {
		t.Fatal(err)
	}
	h.server = httptest.NewUnstartedServer(http.HandlerFunc(h.serveHTTP))
	h.server.Config.ReadTimeout = 10 * time.Second
	h.server.Config.WriteTimeout = 10 * time.Second
	h.server.Start()
	h.Client = &sandbox.FileServiceClient{URL: h.server.URL, HTTP: h.server.Client()}
	t.Cleanup(h.server.Close)
	return h
}
func (h *Harness) Sign(g sandbox.FileServiceGrant) (string, error) {
	return sandbox.SignFileServiceGrant(h.key, g)
}

// SigningKey returns a copy of the grant key so a test-owned child process can
// sign grants for this parent-hosted endpoint (multi-process restart fixtures).
func (h *Harness) SigningKey() []byte { return append([]byte(nil), h.key...) }

// Install uses the daemon composition seam, without importing entstore or its
// consumers (which may themselves import this helper in internal-package tests).
func (h *Harness) Install(target interface {
	InstallBotContentFileService(*sandbox.FileServiceClient, string, string, func(sandbox.FileServiceGrant) (string, error)) error
}) error {
	return target.InstallBotContentFileService(h.Client, h.Instance, h.Audience, h.Sign)
}

type query struct {
	Op         string               `json:"op"`
	Path       string               `json:"path"`
	Kind       store.BotContentKind `json:"kind"`
	Revision   int64                `json:"revision"`
	Size       int64                `json:"size"`
	SHA256     string               `json:"sha256"`
	Offset     int64                `json:"offset"`
	Length     int64                `json:"length"`
	Private    bool                 `json:"private"`
	Binding    string               `json:"binding"`
	Cutoff     string               `json:"cutoff"`
	Referenced []string             `json:"referenced"`
}

func writeFrame(w io.Writer, kind byte, b []byte) error {
	for len(b) > 64<<10 {
		if err := writeFrame(w, kind, b[:64<<10]); err != nil {
			return err
		}
		b = b[64<<10:]
	}
	var header [5]byte
	header[0] = kind
	binary.BigEndian.PutUint32(header[1:], uint32(len(b)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	_, err := w.Write(b)
	return err
}
func terminal(w io.Writer, g sandbox.FileServiceGrant, state string) {
	b, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: state})
	_ = writeFrame(w, frameTerminal, b)
}
func fail(w io.Writer, g sandbox.FileServiceGrant, code string) {
	b, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code}})
	_ = writeFrame(w, frameData, append(b, '\n'))
	terminal(w, g, sandbox.FileServiceFailed)
}
func (h *Harness) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/operation" || r.URL.RawQuery != "" {
		http.Error(w, "unsupported endpoint", http.StatusNotFound)
		return
	}
	_ = http.NewResponseController(w).EnableFullDuplex()
	in := bufio.NewReaderSize(r.Body, 32<<10)
	line, err := in.ReadSlice('\n')
	var req sandbox.FileServiceRequest
	if err != nil || json.Unmarshal(line, &req) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	part, _, _ := strings.Cut(req.Capability, ".")
	raw, err := base64.RawURLEncoding.DecodeString(part)
	var g sandbox.FileServiceGrant
	if err != nil || len(req.Capability) > 8192 || json.Unmarshal(raw, &g) != nil {
		http.Error(w, "denied", 403)
		return
	}
	// Re-signing uses production expiry, UUID, binding and domain validation;
	// constant-time equality also rejects altered/noncanonical token encodings.
	now := time.Now()
	if h.Now != nil {
		now = h.Now()
	}
	expected, err := sandbox.SignFileServiceGrantAt(h.key, g, now)
	var q query
	if err != nil || !hmac.Equal([]byte(expected), []byte(req.Capability)) || g.Audience != h.Audience || g.Binding.StorageInstanceID != h.Instance || g.Binding.BackendID != "private-content" || (g.Domain != sandbox.FileServiceContent && g.Domain != sandbox.FileServiceArchive) || g.RequestDigest != sandbox.FileServiceRequestDigest(req.Request) || json.Unmarshal(req.Request, &q) != nil || q.Op != g.Operation {
		http.Error(w, "denied", 403)
		return
	}
	if q.Binding != "" {
		var s store.BotContentScope
		if json.Unmarshal([]byte(q.Binding), &s) != nil || s.Validate() != nil || !matchesScope(g, s) {
			http.Error(w, "denied scope", 403)
			return
		}
	}
	switch {
	case g.Domain == sandbox.FileServiceContent && (q.Op == "ensure" || q.Op == "put" || q.Op == "open" || q.Op == "gc_content"):
	case g.Domain == sandbox.FileServiceContent && q.Op == "stage_inventory" && g.Namespace == sandbox.FileServiceSessions && g.Binding.Generation == uuid.NewSHA1(uuid.NameSpaceOID, []byte("stage-inventory:"+g.Binding.ResourceID)).String():
	case g.Domain == sandbox.FileServiceArchive && q.Op == "purge":
	default:
		http.Error(w, "unsupported operation", http.StatusNotImplemented)
		return
	}
	sk := scopeKey{g.Binding, g.Namespace, g.Domain}
	ok := operationKey{sk, g.OperationID}
	h.state.mu.Lock()
	if h.state.operations[ok] {
		h.state.mu.Unlock()
		http.Error(w, "replay", 409)
		return
	}
	if len(h.state.operations) >= maxOperations {
		h.state.mu.Unlock()
		http.Error(w, "fixture operation capacity exceeded", 507)
		return
	}
	h.state.operations[ok] = true
	initialized := h.state.initialized[sk] && !h.state.deleted[sk]
	h.state.mu.Unlock()
	switch q.Op {
	case "ensure":
		h.state.mu.Lock()
		if h.state.deleted[sk] {
			h.state.mu.Unlock()
			fail(w, g, "conflict")
			return
		}
		h.state.initialized[sk] = true
		h.state.mu.Unlock()
		_ = writeFrame(w, frameData, []byte("{\"ready\":true}\n"))
	case "stage_inventory":
		if !initialized {
			fail(w, g, "not_found")
			return
		}
		type generation struct {
			Generation string `json:"generation"`
			Uncertain  bool   `json:"uncertain"`
			Deleted    bool   `json:"deleted"`
		}
		var items []generation
		binding := g.Binding
		binding.Generation = ""
		h.state.mu.Lock()
		for candidate := range h.state.initialized {
			other := candidate.Binding
			other.Generation = ""
			if candidate.Domain == sandbox.FileServiceContent && candidate.Namespace == g.Namespace && other == binding && candidate.Binding.Generation != g.Binding.Generation {
				items = append(items, generation{candidate.Binding.Generation, h.state.uncertain[candidate], h.state.deleted[candidate]})
			}
		}
		h.state.mu.Unlock()
		if len(items) > 8192 {
			fail(w, g, "failed")
			return
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Generation < items[j].Generation })
		for _, item := range items {
			b, _ := json.Marshal(item)
			_ = writeFrame(w, frameData, append(b, '\n'))
		}
	case "purge":
		// Archive authority deletes only the corresponding Content generation;
		// receipts and generation tombstones remain in test-owned memory.
		content := sk
		content.Domain = sandbox.FileServiceContent
		h.state.mu.Lock()
		found := h.state.initialized[content]
		if found {
			h.state.uncertain[content] = true
		}
		h.state.mu.Unlock()
		if !found {
			fail(w, g, "not_found")
			return
		}
		if writeFrame(w, frameReady, nil) != nil || http.NewResponseController(w).Flush() != nil {
			return
		}
		decision, err := in.ReadSlice('\n')
		if err != nil || string(decision) != "commit\n" || r.Context().Err() != nil {
			return
		}
		h.state.mu.Lock()
		for key, obj := range h.state.objects {
			if key.Scope == content {
				delete(h.state.objects, key)
				h.state.bytes -= int64(len(obj.Data))
			}
		}
		h.state.deleted[content] = true
		h.state.uncertain[content] = false
		h.state.mu.Unlock()
	case "gc_content":
		cutoff, err := time.Parse(time.RFC3339Nano, q.Cutoff)
		if !initialized || !q.Private || err != nil || cutoff.After(time.Now().Add(-24*time.Hour)) || len(q.Referenced) > 8192 {
			fail(w, g, "forbidden")
			return
		}
		refs := make(map[string]bool)
		for _, key := range q.Referenced {
			if sandbox.ValidateBotHomeArtifactPath(key) != nil || !strings.HasPrefix(key, "content-v1/") || refs[key] {
				fail(w, g, "forbidden")
				return
			}
			refs[key] = true
		}
		h.state.mu.Lock()
		defer h.state.mu.Unlock()
		report := sandbox.BotHomeContentGCReport{}
		var remove []objectKey
		for key, obj := range h.state.objects {
			if key.Scope != sk {
				continue
			}
			switch {
			case refs[key.Path]:
				report.Referenced++
			case h.state.uncertain[sk]:
				report.InFlight++
			case !obj.Created.Before(cutoff):
				report.Young++
			case !strings.HasPrefix(key.Path, "content-v1/document-") && !strings.HasPrefix(key.Path, "content-v1/memory-"):
				report.OldUnclassified++
			default:
				remove = append(remove, key)
			}
		}
		for key := range refs {
			if _, ok := h.state.objects[objectKey{sk, key}]; !ok {
				fail(w, g, "not_found")
				return
			}
		}
		if writeFrame(w, frameReady, nil) != nil || http.NewResponseController(w).Flush() != nil {
			return
		}
		decision, err := in.ReadSlice('\n')
		if err != nil || string(decision) != "commit\n" || r.Context().Err() != nil {
			return
		}
		for _, key := range remove {
			h.state.bytes -= int64(len(h.state.objects[key].Data))
			delete(h.state.objects, key)
			report.Removed++
		}
		b, _ := json.Marshal(report)
		_ = writeFrame(w, frameData, append(b, '\n'))
	case "put":
		if !initialized || q.Size < 0 || q.Size > maxObject || q.Revision < 1 || !validKind(q.Kind) {
			fail(w, g, "forbidden")
			return
		}
		data := make([]byte, q.Size)
		if _, err := io.ReadFull(in, data); err != nil {
			fail(w, g, "failed")
			return
		}
		if writeFrame(w, frameReady, nil) != nil || http.NewResponseController(w).Flush() != nil {
			return
		}
		decision, err := in.ReadSlice('\n')
		if err != nil || string(decision) != "commit\n" || r.Context().Err() != nil {
			return
		}
		path := fmt.Sprintf("content-v1/%s-%d-%s", q.Kind, q.Revision, strings.ReplaceAll(uuid.NewString(), "-", ""))
		entry := store.BotFileEntry{Path: path, SizeBytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
		h.state.mu.Lock()
		if h.state.deleted[sk] || h.state.bytes+int64(len(data)) > maxBytes {
			h.state.mu.Unlock()
			fail(w, g, "failed")
			return
		}
		h.state.objects[objectKey{sk, path}] = object{Entry: entry, Data: data, Created: time.Now()}
		h.state.bytes += int64(len(data))
		h.state.mu.Unlock()
		b, _ := json.Marshal(entry)
		_ = writeFrame(w, frameData, append(b, '\n'))
	case "open":
		if !q.Private || sandbox.ValidateBotHomeArtifactPath(q.Path) != nil || !strings.HasPrefix(q.Path, "content-v1/") || (store.BotFileRange{Offset: q.Offset, Length: q.Length}).Validate() != nil {
			fail(w, g, "forbidden")
			return
		}
		h.state.mu.Lock()
		obj, found := h.state.objects[objectKey{sk, q.Path}]
		h.state.mu.Unlock()
		if !initialized || !found {
			fail(w, g, "not_found")
			return
		}
		if q.Size != obj.Entry.SizeBytes || q.SHA256 != obj.Entry.SHA256 {
			fail(w, g, "conflict")
			return
		}
		if q.Offset > int64(len(obj.Data)) {
			fail(w, g, "failed")
			return
		}
		end := int64(len(obj.Data))
		if q.Length > 0 && q.Length < end-q.Offset {
			end = q.Offset + q.Length
		}
		b, _ := json.Marshal(obj.Entry)
		_ = writeFrame(w, frameData, append(b, '\n'))
		_ = writeFrame(w, frameData, obj.Data[q.Offset:end])
	}
	terminal(w, g, sandbox.FileServiceDurable)
}
func validKind(k store.BotContentKind) bool {
	switch k {
	case store.BotContentDocument, store.BotContentMemory, store.BotContentTask, store.BotContentSkill, store.BotContentEvidence, store.BotContentCheckpoint, store.BotContentArtifact:
		return true
	}
	return false
}
func matchesScope(g sandbox.FileServiceGrant, s store.BotContentScope) bool {
	org, owner, scope := s.OrgID, s.TeamID, store.FileResourceTeam
	if org == "" {
		org, owner, scope = "local", s.OwnerID, store.FileResourceUser
	} else if s.OwnerID != "" && s.TeamID == "personal_"+strings.ReplaceAll(s.OwnerID, "-", "_") {
		owner, scope = s.OwnerID, store.FileResourceUser
	}
	ns, id := sandbox.FileServiceSessions, s.BotID.String()
	if s.IntakeID != uuid.Nil {
		ns, id = sandbox.FileServiceIntake, s.IntakeID.String()
	} else if s.BotID == uuid.Nil {
		ns, id = sandbox.FileServiceTemplates, uuid.NewSHA1(uuid.NameSpaceOID, []byte(org+"\x00"+owner+"\x00templates")).String()
	}
	return g.Binding.OrgID == org && g.Binding.OwnerID == owner && g.Binding.ResourceScope == scope && g.Namespace == ns && g.Binding.ResourceID == id
}

var (
	testStates    sync.Map // test name -> *MemoryState
	testInstalled sync.Map // installed target -> struct{}
)

// InstallForTest installs a memory file service on a platform store opened by
// a test. It is idempotent per store, so shared fixtures and the tests that use
// them may both call it. Stores reopened by the same test share one
// MemoryState, so private Bot content survives a simulated restart exactly as
// it does in production.
func InstallForTest(t testing.TB, target interface {
	InstallBotContentFileService(*sandbox.FileServiceClient, string, string, func(sandbox.FileServiceGrant) (string, error)) error
}) {
	t.Helper()
	if _, done := testInstalled.LoadOrStore(target, struct{}{}); done {
		return
	}
	t.Cleanup(func() { testInstalled.Delete(target) })
	if err := NewMemory(t, StateForTest(t)).Install(target); err != nil {
		t.Fatalf("install test bot file service: %v", err)
	}
}

// StateForTest returns the MemoryState InstallForTest uses for t.
func StateForTest(t testing.TB) *MemoryState {
	t.Helper()
	state, loaded := testStates.LoadOrStore(t.Name(), NewMemoryState())
	if !loaded {
		name := t.Name()
		t.Cleanup(func() { testStates.Delete(name) })
	}
	return state.(*MemoryState)
}

// UseStateForTest makes later InstallForTest calls in t use state. Subtests
// that copy a parent's SQL/Home fixture use a Clone of the parent's state so
// private Bot content matches the copied rows without sharing mutations.
func UseStateForTest(t testing.TB, state *MemoryState) {
	t.Helper()
	name := t.Name()
	testStates.Store(name, state)
	t.Cleanup(func() { testStates.Delete(name) })
}

// Clone returns an independent deep copy of all stored content.
func (s *MemoryState) Clone() *MemoryState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := NewMemoryState()
	for k, v := range s.initialized {
		out.initialized[k] = v
	}
	for k, v := range s.objects {
		v.Data = append([]byte(nil), v.Data...)
		out.objects[k] = v
	}
	for k, v := range s.operations {
		out.operations[k] = v
	}
	for k, v := range s.deleted {
		out.deleted[k] = v
	}
	for k, v := range s.uncertain {
		out.uncertain[k] = v
	}
	out.bytes = s.bytes
	return out
}
