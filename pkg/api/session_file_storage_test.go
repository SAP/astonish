package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type sessionFilesHTTPStore struct {
	*memSessionStore
	binding *store.FileStorageBinding
}

func (s *sessionFilesHTTPStore) GetSessionFileBinding(context.Context, string) (*store.FileStorageBinding, error) {
	return s.binding.Clone(), nil
}
func (s *sessionFilesHTTPStore) BindSessionFiles(_ context.Context, _ string, b store.FileStorageBinding) (*store.FileStorageBinding, error) {
	if s.binding != nil && *s.binding != b {
		return nil, store.ErrSessionFileConflict
	}
	s.binding = b.Clone()
	return b.Clone(), nil
}

type sessionHTTPFiles struct {
	store.SessionFiles
	content []byte
	calls   int
}

func (s *sessionHTTPFiles) Open(_ context.Context, _ store.FileStorageBinding, p string, _ store.SessionFileRange) (*store.SessionFileStream, error) {
	s.calls++
	if p != "result.txt" {
		return nil, store.ErrSessionFileNotFound
	}
	return &store.SessionFileStream{ReadCloser: io.NopCloser(bytes.NewReader(s.content))}, nil
}
func sessionHTTPPrincipal(t *testing.T, r *http.Request, svc *store.Services, user, team string) *http.Request {
	t.Helper()
	ctx, e := execution.WithPrincipal(r.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: user, OrgSlug: "acme", TeamSlug: team, Authenticated: true})
	if e != nil {
		t.Fatal(e)
	}
	return r.WithContext(WithPlatformUser(store.WithServices(ctx, svc), &PlatformUser{ID: user, OrgSlug: "acme", TeamSlug: team}))
}
func TestSessionFileStorageHTTPAcceptance(t *testing.T) {
	id := uuid.NewString()
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "service", OrgID: "acme", ResourceScope: store.FileResourceUser, OwnerID: "owner", ResourceID: id, Generation: uuid.NewString()}
	ss := &sessionFilesHTTPStore{memSessionStore: &memSessionStore{metas: map[string]*store.SessionMeta{id: {ID: id, UserID: "owner"}}}, binding: &b}
	files := &sessionHTTPFiles{content: []byte{0, 1, 2, 'h', 'i', '\n'}}
	svc := &store.Services{PersonalSessions: ss, SessionFilesFactory: func(context.Context, *store.Services) (store.SessionFiles, error) { return files, nil }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = sessionHTTPPrincipal(t, r, svc, r.Header.Get("User"), r.Header.Get("Team"))
		if r.URL.Path == "/download" {
			StudioArtifactDownloadHandler(w, r)
		} else {
			StudioArtifactContentHandler(w, r)
		}
	}))
	defer server.Close()
	for _, tc := range []struct {
		endpoint, user, team, path string
		status                     int
	}{{"/", "owner", "eng", "/workspace/result.txt", 200}, {"/download", "owner", "eng", "/workspace/result.txt", 200}, {"/", "owner", "eng", "missing.txt", 404}, {"/", "other", "eng", "result.txt", 404}, {"/", "owner", "eng", "../result.txt", 400}} {
		req, _ := http.NewRequest("GET", server.URL+tc.endpoint+"?session="+id+"&path="+tc.path, nil)
		req.Header.Set("User", tc.user)
		req.Header.Set("Team", tc.team)
		res, e := server.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != tc.status {
			t.Fatalf("%+v: %d %s", tc, res.StatusCode, body)
		}
		if tc.status == 200 && !bytes.Equal(body, files.content) {
			t.Fatalf("bytes changed: %q", body)
		}
	}
	// Team-scoped storage does not widen access: only the session owner may
	// read, exactly like history. A teammate gets the same 404 as a stranger.
	svc.PersonalSessions = nil
	svc.Sessions = ss
	b.ResourceScope = store.FileResourceTeam
	b.OwnerID = "eng"
	r := sessionHTTPPrincipal(t, httptest.NewRequest("GET", "/?session="+id+"&path=result.txt", nil), svc, "teammate", "eng")
	w := httptest.NewRecorder()
	StudioArtifactContentHandler(w, r)
	if w.Code != 404 {
		t.Fatal("teammate read team session files", w.Code, w.Body.String())
	}
	if resolveSessionStore(svc, id, r) != nil {
		t.Fatal("team file policy widened history")
	}
	r = sessionHTTPPrincipal(t, r, svc, "owner", "eng")
	w = httptest.NewRecorder()
	StudioArtifactContentHandler(w, r)
	if w.Code != 200 {
		t.Fatal("owner denied team-scoped files", w.Code, w.Body.String())
	}
	r = sessionHTTPPrincipal(t, r, svc, "owner", "revoked")
	w = httptest.NewRecorder()
	StudioArtifactContentHandler(w, r)
	if w.Code == 200 {
		t.Fatal("revoked team read")
	}
	svc.PersonalSessions = &sessionFilesHTTPStore{memSessionStore: &memSessionStore{metas: map[string]*store.SessionMeta{id: {ID: id, UserID: "other"}}}, binding: &b}
	r = sessionHTTPPrincipal(t, r, svc, "teammate", "eng")
	w = httptest.NewRecorder()
	StudioArtifactContentHandler(w, r)
	if w.Code == 200 {
		t.Fatal("private denial fell through")
	}
}

// Live regression: resuming a Chat created before shared storage failed every
// message with "authoritative legacy launch recipe unavailable" when its
// sandbox registry row was gone. A resumed unbound Chat is bound to shared
// storage for its recorded owner (the backend keeps a usable overlay and mounts
// /workspace over it); a foreign caller is denied; an existing binding stays.
func TestResumedUnboundChatAdoptsSharedStorageHTTPAcceptance(t *testing.T) {
	for _, withRegistryRow := range []bool{false, true} {
		id := uuid.NewString()
		ss := &sessionFilesHTTPStore{memSessionStore: &memSessionStore{metas: map[string]*store.SessionMeta{id: {ID: id, UserID: "owner"}}}}
		files := &sessionHTTPFiles{}
		svc := &store.Services{PersonalSessions: ss, SessionFilesFactory: func(context.Context, *store.Services) (store.SessionFiles, error) { return files, nil }}
		st, e := sandbox.NewLocalSessionStore(t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		reg := sandbox.NewSessionRegistryFromStore(st)
		if withRegistryRow {
			if e = reg.PutSession(&store.SandboxSession{SessionID: id, ChatSessionID: id, CreatedBy: "owner", Backend: "docker", Image: "released-image"}); e != nil {
				t.Fatal(e)
			}
		}
		user := "intruder"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r = withSandboxRegistry(sessionHTTPPrincipal(t, r, svc, user, "eng"), reg)
			if e := admitSessionFiles(r, ss, id, false); e != nil {
				http.Error(w, e.Error(), 500)
				return
			}
			w.Write([]byte(string(ss.binding.Adapter)))
		}))
		res, e := server.Client().Get(server.URL)
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
		if res.StatusCode == 200 || ss.binding != nil {
			t.Fatal("foreign caller bound another user's Chat")
		}
		user = "owner"
		res, e = server.Client().Get(server.URL)
		if e != nil {
			t.Fatal(e)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || string(raw) != string(store.SharedFilesV1) || ss.binding.OwnerID != "owner" || ss.binding.ResourceID != id {
			t.Fatalf("registry=%v: %d %s %+v", withRegistryRow, res.StatusCode, raw, ss.binding)
		}
		original := *ss.binding
		res, e = server.Client().Get(server.URL)
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
		if res.StatusCode != 200 || *ss.binding != original {
			t.Fatal("resume changed the binding")
		}
		server.Close()
	}
}

func (s *sessionHTTPFiles) NewBinding(_ context.Context, b store.FileStorageBinding) (*store.FileStorageBinding, error) {
	b.Version = 1
	b.Adapter = store.SharedFilesV1
	b.BackendID = "docker"
	b.StorageInstanceID = "service"
	b.Generation = uuid.NewString()
	return &b, b.Validate()
}
func (s *sessionHTTPFiles) Ensure(context.Context, store.FileStorageBinding) error { return nil }
func TestSessionFilesFreshAdmissionBeforeRuntime(t *testing.T) {
	id := uuid.NewString()
	ss := &sessionFilesHTTPStore{memSessionStore: &memSessionStore{metas: map[string]*store.SessionMeta{id: {ID: id, UserID: "owner"}}}}
	svc := &store.Services{PersonalSessions: ss, SessionFilesFactory: func(context.Context, *store.Services) (store.SessionFiles, error) { return &sessionHTTPFiles{}, nil }}
	r := sessionHTTPPrincipal(t, httptest.NewRequest("POST", "/", nil), svc, "owner", "eng")
	if err := admitSessionFiles(r, ss, id, true); err != nil {
		t.Fatal(err)
	}
	if ss.binding == nil || ss.binding.Adapter != store.SharedFilesV1 || ss.binding.OwnerID != "owner" || ss.binding.OrgID != "acme" {
		t.Fatal("binding not admitted")
	}
	original := *ss.binding
	if err := admitSessionFiles(r, ss, id, false); err != nil {
		t.Fatal(err)
	}
	if original != *ss.binding {
		t.Fatal("resume changed binding")
	}
}

// A platform admin may inspect another user's Chat, but must not create its
// permanent file binding (it would record the admin's org for the owner).
func TestResumedUnboundChatAdminDoesNotBind(t *testing.T) {
	id := uuid.NewString()
	ss := &sessionFilesHTTPStore{memSessionStore: &memSessionStore{metas: map[string]*store.SessionMeta{id: {ID: id, UserID: "owner"}}}}
	svc := &store.Services{PersonalSessions: ss, SessionFilesFactory: func(context.Context, *store.Services) (store.SessionFiles, error) { return &sessionHTTPFiles{}, nil }}
	r := sessionHTTPPrincipal(t, httptest.NewRequest("POST", "/", nil), svc, "admin", "eng")
	r = r.WithContext(WithPlatformUser(r.Context(), &PlatformUser{ID: "admin", OrgSlug: "other-org", TeamSlug: "eng", PlatformRole: "superadmin"}))
	if !sessionOwnerAllowed(r, "owner") {
		t.Fatal("precondition: admin override expected")
	}
	if err := admitSessionFiles(r, ss, id, false); err == nil || ss.binding != nil {
		t.Fatalf("admin bound another user's Chat: err=%v binding=%+v", err, ss.binding)
	}
}
func TestSharedSessionFilesServiceContract(t *testing.T) {
	for _, mode := range []string{"ok", "missing-terminal", "wrong-terminal", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			key := bytes.Repeat([]byte("k"), 32)
			stopped := make(chan struct{})
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(stopped)
				_ = http.NewResponseController(w).EnableFullDuplex()
				var request sandbox.FileServiceRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					return
				}
				var grant sandbox.FileServiceGrant
				part, _, _ := strings.Cut(request.Capability, ".")
				raw, e := base64.RawURLEncoding.DecodeString(part)
				err := e
				if err == nil {
					err = json.Unmarshal(raw, &grant)
				}
				expected, _ := sandbox.SignFileServiceGrant(key, grant)
				if expected != request.Capability {
					t.Error("invalid signature")
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				if grant.Namespace != sandbox.FileServiceSessions || grant.Domain != sandbox.FileServicePublic || grant.Operation != "open" || grant.RequestDigest != sandbox.FileServiceRequestDigest(request.Request) {
					t.Error("unscoped grant")
					return
				}
				frame := func(kind byte, b []byte) {
					var h [5]byte
					h[0] = kind
					binary.BigEndian.PutUint32(h[1:], uint32(len(b)))
					_, _ = w.Write(h[:])
					_, _ = w.Write(b)
					_ = http.NewResponseController(w).Flush()
				}
				frame(1, []byte(`{"path":"result.txt","kind":"file","size_bytes":6}`+"\nhello!"))
				if mode == "cancel" {
					_, _ = io.Copy(io.Discard, r.Body)
					return
				}
				if mode == "missing-terminal" {
					return
				}
				op := grant.OperationID
				if mode == "wrong-terminal" {
					op = uuid.NewString()
				}
				terminal, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: op, RequestDigest: grant.RequestDigest, State: sandbox.FileServiceDurable})
				frame(3, terminal)
			}))
			defer service.Close()
			files := &SharedSessionFiles{Service: &sandbox.SessionFileService{Client: &sandbox.FileServiceClient{URL: service.URL}, SigningKey: key, StorageInstanceID: "service", Audience: "api", Backend: sandbox.BackendKind("docker")}}
			b, err := files.NewBinding(t.Context(), store.FileStorageBinding{OrgID: "acme", ResourceScope: store.FileResourceUser, OwnerID: "owner", ResourceID: uuid.NewString()})
			if err != nil {
				t.Fatal(err)
			}
			stream, err := files.Open(t.Context(), *b, "result.txt", store.SessionFileRange{})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "cancel" {
				_ = stream.Close()
				select {
				case <-stopped:
				case <-time.After(time.Second):
					t.Fatal("close did not join transport")
				}
				return
			}
			data, err := io.ReadAll(stream)
			closeErr := stream.Close()
			if mode == "ok" {
				if err != nil || closeErr != nil || string(data) != "hello!" {
					t.Fatalf("%q %v %v", data, err, closeErr)
				}
			} else if err == nil {
				t.Fatal("unproven stream succeeded")
			}
			// A forged service identity is rejected before opening a transport.
			b.StorageInstanceID = "foreign"
			if _, err = files.Open(t.Context(), *b, "result.txt", store.SessionFileRange{}); err == nil {
				t.Fatal("foreign binding accepted")
			}
		})
	}
}
