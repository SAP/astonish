package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/SAP/astonish/pkg/store"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestBotFileServicePurgeResponseLossRestart(t *testing.T) {
	key := bytes.Repeat([]byte("k"), 32)
	var durable FileServiceReceipt
	var mu sync.Mutex
	probes := 0
	submissions := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		in := bufio.NewReader(r.Body)
		line, _ := in.ReadBytes('\n')
		var envelope FileServiceRequest
		_ = json.Unmarshal(line, &envelope)
		g, err := verifyFileServiceGrant(key, envelope.Capability)
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if g.Domain == FileServiceReceipts {
			probes++
			if probes == 2 {
				http.Error(w, "response lost", 503)
				return
			}
			if durable.OperationID == "" {
				var query struct {
					OriginalDigest string `json:"original_digest"`
				}
				_ = json.Unmarshal(envelope.Request, &query)
				_ = json.NewEncoder(w).Encode(FileServiceReceipt{OperationID: g.OperationID, RequestDigest: query.OriginalDigest, State: "not_submitted"})
			} else {
				_ = json.NewEncoder(w).Encode(durable)
			}
			return
		}
		submissions++
		_ = writeFileServiceFrame(w, fileServiceReady, nil)
		_ = http.NewResponseController(w).Flush()
		_, _ = in.ReadString('\n')
		durable = FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: FileServiceDurable}
		// Deliberately lose the terminal receipt after the durable effect.
	}))
	defer server.Close()
	s := &BotFileService{Client: &FileServiceClient{URL: server.URL}, SigningKey: key, StorageInstanceID: "files-test", Audience: "files", Backend: BackendKindDocker}
	h, err := s.NewBinding(BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Purge(t.Context(), h); !errors.Is(err, ErrFileServiceUncertain) {
		t.Fatal(err)
	}
	recreated := *s
	recreated.Client = &FileServiceClient{URL: server.URL}
	if err = recreated.Do(t.Context(), h, FileServiceArchive, map[string]any{"op": "purge"}, nil, io.Discard, func(f func() error) error { return f() }); err != nil {
		t.Fatalf("receipt-only recovery failed: %v", err)
	}
	if err = recreated.Purge(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if submissions != 1 {
		t.Fatalf("purge submissions = %d, want 1", submissions)
	}
}

func TestBotFileServiceBindingIsolation(t *testing.T) {
	s := &BotFileService{Client: &FileServiceClient{}, StorageInstanceID: "files-test", Audience: "files", Backend: BackendKindDocker}
	scope := BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}
	h, err := s.NewBinding(scope, "")
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.NewBinding(scope, "")
	if err != nil || !again.Equal(h) {
		t.Fatal("binding not stable", err)
	}
	if _, err = s.Binding(h); err != nil {
		t.Fatal(err)
	}
	foreign := h.Clone()
	foreign.Scope.UserID = uuid.NewString()
	if _, err = s.Binding(foreign); err == nil {
		t.Fatal("foreign scope accepted")
	}
	for _, mutate := range []func(*BotFileService){
		func(s *BotFileService) { s.StorageInstanceID = "foreign-files" },
		func(s *BotFileService) { s.Backend = BackendKindK8s },
	} {
		foreignService := *s
		mutate(&foreignService)
		if _, err := foreignService.Binding(h); err == nil {
			t.Fatal("foreign service binding accepted")
		}
	}
	old := h.Clone()
	old.Ref = "astonish-bot-home-" + scope.Key()
	if _, err = s.Binding(old); err == nil {
		t.Fatal("legacy binding accepted")
	}
	sub, err := s.PublicSubpath(h)
	if err != nil || !strings.HasSuffix(sub, "/public") || strings.Contains(sub, "private") {
		t.Fatal(sub, err)
	}
}

func TestBotFileServiceListNoCompute(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		var q FileServiceRequest
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		g, err := verifyFileServiceGrant([]byte(strings.Repeat("k", 32)), q.Capability)
		if err != nil {
			t.Error(err)
			return
		}
		if g.Domain != FileServicePublic || g.Operation != "list" {
			t.Error("wrong typed operation")
		}
		w.WriteHeader(200)
		_ = writeFileServiceFrame(w, fileServiceData, []byte("{\"entries\":[],\"next\":\"\"}\n"))
		raw, _ := json.Marshal(FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: FileServiceDurable})
		_ = writeFileServiceFrame(w, fileServiceTerminal, raw)
	}))
	defer server.Close()
	s := &BotFileService{Client: &FileServiceClient{URL: server.URL}, SigningKey: []byte(strings.Repeat("k", 32)), StorageInstanceID: "files-test", Audience: "files", Backend: BackendKindDocker}
	h, err := s.NewBinding(BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}, "")
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err = s.JSON(context.Background(), h, FileServicePublic, map[string]any{"op": "list", "path": ".", "limit": 1}, nil, &out, nil); err != nil {
		t.Fatal(err)
	}
}

func TestBotFileServiceExplicitOwnership(t *testing.T) {
	s := &BotFileService{Client: &FileServiceClient{}, StorageInstanceID: "files-test", Backend: BackendKindDocker}
	owned, ok := any(s).(interface {
		NewOwnedSessionBinding(BotHomeScope, store.BotScope, string, string) (*BotHomeBinding, error)
	})
	if !ok {
		t.Fatal("explicit ownership constructor missing: platform personal files still select teams")
	}
	const session = "11111111-1111-4111-8111-111111111111"
	platform := BotHomeScope{OrgID: "org", TeamID: "team", UserID: "user", BotID: "bot"}
	for _, tc := range []struct {
		name      string
		scope     BotHomeScope
		ownership store.BotScope
		path      string
	}{
		{"platform-personal", platform, store.BotScopePersonal, "v1/orgs/org/users/user/"},
		{"platform-team", platform, store.BotScopeTeam, "v1/orgs/org/teams/team/"},
		{"local-personal", BotHomeScope{UserID: "user", BotID: "bot"}, store.BotScopePersonal, "v1/orgs/local/users/user/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, err := owned.NewOwnedSessionBinding(tc.scope, tc.ownership, session, "")
			if err != nil {
				t.Fatal(err)
			}
			again, err := owned.NewOwnedSessionBinding(tc.scope, tc.ownership, session, "")
			if err != nil || !h.Equal(again) || h.Scope != tc.scope {
				t.Fatal("unstable binding", err)
			}
			b, err := s.Binding(h)
			if err != nil {
				t.Fatal(err)
			}
			path, err := s.PublicSubpath(h)
			if err != nil || path != tc.path+"sessions/"+session+"/"+b.Generation+"/public" {
				t.Fatal(path, err)
			}
			old, err := s.NewSessionBinding(tc.scope, session, "")
			if err != nil {
				t.Fatal(err)
			}
			oldStorage, _ := s.Binding(old)
			if oldStorage.Generation == b.Generation {
				t.Fatal("ownership omitted from generation")
			}
			restored, err := s.NewRestoreBinding(h)
			if err != nil {
				t.Fatal(err)
			}
			restoredStorage, err := s.Binding(restored)
			if err != nil || restoredStorage.Generation == b.Generation {
				t.Fatal(restoredStorage, err)
			}
			got, marked, err := InspectBotHomeBindingOwnership(restored)
			if err != nil || !marked || got != tc.ownership {
				t.Fatal("restore lost marker", got, marked, err)
			}
			restoredStorage.Generation = b.Generation
			if *restoredStorage != *b {
				t.Fatal("restore changed source owner/session")
			}
			for _, field := range []string{"ownership", "ownership-mismatch", "owner_id", "backend_id", "resource_scope", "resource_id"} {
				forged := h.Clone()
				raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(h.Ref, botSharedRef))
				var ref botSharedBindingRef
				if err := json.Unmarshal(raw, &ref); err != nil {
					t.Fatal(err)
				}
				switch field {
				case "ownership":
					ref.Ownership = "unknown"
				case "ownership-mismatch":
					ref.Ownership = store.BotScopePersonal
					if tc.ownership == store.BotScopePersonal {
						ref.Ownership = store.BotScopeTeam
					}
				case "owner_id":
					ref.Storage.OwnerID = "foreign"
				case "backend_id":
					ref.Storage.BackendID = string(BackendKindK8s)
				case "resource_scope":
					ref.Storage.ResourceScope = store.FileResourceTeam
					if tc.ownership == store.BotScopeTeam {
						ref.Storage.ResourceScope = store.FileResourceUser
					}
				case "resource_id":
					ref.Storage.ResourceID = "../forged"
				}
				raw, _ = json.Marshal(ref)
				forged.Ref = botSharedRef + base64.RawURLEncoding.EncodeToString(raw)
				if _, err := s.Binding(forged); err == nil {
					t.Fatal("accepted forged", field)
				}
				if _, _, err := InspectBotHomeBindingOwnership(forged); err == nil {
					t.Fatal("inspection accepted forged", field)
				}
			}
		})
	}
	for _, ownership := range []store.BotScope{"", "unknown", store.BotScopeTeam} {
		if _, err := owned.NewOwnedSessionBinding(BotHomeScope{UserID: "user", BotID: "bot"}, ownership, session, ""); err == nil {
			t.Fatal("invalid ownership accepted", ownership)
		}
	}
}

func TestBotFileServiceRecordedBindingCompatibility(t *testing.T) {
	// Literal historical wire fixtures: do not generate through today's constructor.
	for _, raw := range []string{
		`{"storage":{"version":1,"adapter":"shared_files_v1","backend_id":"docker","storage_instance_id":"files-test","org_id":"org","resource_scope":"team","owner_id":"team","resource_id":"11111111-1111-4111-8111-111111111111","generation":"22222222-2222-4222-8222-222222222222"},"bot_scope":{"org_id":"org","team_id":"team","user_id":"user","bot_id":"bot"}}`,
		`{"storage":{"version":1,"adapter":"shared_files_v1","backend_id":"docker","storage_instance_id":"files-test","org_id":"local","resource_scope":"user","owner_id":"user","resource_id":"11111111-1111-4111-8111-111111111111","generation":"22222222-2222-4222-8222-222222222222"},"bot_scope":{"user_id":"user","bot_id":"bot"}}`,
	} {
		var ref botSharedBindingRef
		if err := json.Unmarshal([]byte(raw), &ref); err != nil {
			t.Fatal(err)
		}
		h := &BotHomeBinding{Scope: ref.Scope, Backend: BackendKindDocker, Ref: botSharedRef + base64.RawURLEncoding.EncodeToString([]byte(raw))}
		s := &BotFileService{Client: &FileServiceClient{}, StorageInstanceID: "files-test", Backend: BackendKindDocker}
		b, err := s.Binding(h)
		if err != nil || *b != ref.Storage {
			t.Fatal(b, err)
		}
		canonical, err := s.NewSessionBinding(h.Scope, b.ResourceID, b.Generation)
		if err != nil || !h.Equal(canonical) {
			t.Fatal("historical constructor changed", err)
		}
		ownership, marked, err := InspectBotHomeBindingOwnership(h)
		if err != nil || marked || ownership != "" {
			t.Fatal("old reference marked", ownership, marked, err)
		}
		path, err := s.PublicSubpath(h)
		kind := "users"
		if b.ResourceScope == store.FileResourceTeam {
			kind = "teams"
		}
		want := "v1/orgs/" + b.OrgID + "/" + kind + "/" + b.OwnerID + "/sessions/" + b.ResourceID + "/" + b.Generation + "/public"
		if err != nil || path != want {
			t.Fatal(path, err)
		}
		restored, err := s.NewRestoreBinding(h)
		if err != nil {
			t.Fatal(err)
		}
		rb, err := s.Binding(restored)
		if err != nil || rb.Generation == b.Generation {
			t.Fatal(rb, err)
		}
		rb.Generation = b.Generation
		if *rb != *b {
			t.Fatal("old source moved", rb)
		}
		if _, marked, err := InspectBotHomeBindingOwnership(restored); err != nil || marked {
			t.Fatal("restore marked historical source", err)
		}
	}
}

func TestBotFileServiceCanonicalHomeSession(t *testing.T) {
	s := &BotFileService{Client: &FileServiceClient{}, StorageInstanceID: "files-test", Audience: "files", Backend: BackendKindDocker}
	scope := BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}
	id := uuid.NewString()
	h, err := s.NewSessionBinding(scope, id, "")
	if err != nil {
		t.Fatal(err)
	}
	binding, err := s.Binding(h)
	if err != nil || binding.ResourceID != id {
		t.Fatal(binding, err)
	}
	if binding.ResourceID == scope.BotID {
		t.Fatal("Bot ID used as session identity")
	}
	sub, err := s.PublicSubpath(h)
	if err != nil || !strings.Contains(sub, "/sessions/"+id+"/") {
		t.Fatal(sub, err)
	}
	forged := h.Clone()
	forged.Scope.BotID = uuid.NewString()
	if _, err = s.Binding(forged); err == nil {
		t.Fatal("forged Bot scope accepted")
	}
}

func TestBotFileServiceArchiveTypedTransport(t *testing.T) {
	data := []byte("archive bytes")
	digest := sha256.Sum256(data)
	scope := BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}
	manifest := BotHomeArchiveManifest{Version: 1, Binding: scope.Key(), Entries: []BotHomeArchiveEntry{{Root: BotHomeArchiveHome, Path: "hello.txt", Mode: 0600, Size: int64(len(data)), SHA256: hex.EncodeToString(digest[:])}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		reader := bufio.NewReader(r.Body)
		line, _ := reader.ReadBytes('\n')
		var q FileServiceRequest
		_ = json.Unmarshal(line, &q)
		g, err := verifyFileServiceGrant([]byte(strings.Repeat("k", 32)), q.Capability)
		if err != nil {
			t.Error(err)
			return
		}
		if g.Domain != FileServiceArchive || g.Operation != "export" {
			t.Error("untyped archive operation")
		}
		raw, _ := json.Marshal(manifest)
		_ = writeFileServiceFrame(w, fileServiceData, append(raw, '\n'))
		_ = writeFileServiceFrame(w, fileServiceReady, nil)
		_ = http.NewResponseController(w).Flush()
		commit, _ := reader.ReadString('\n')
		if commit != "commit\n" {
			t.Error("missing durable barrier approval")
		}
		_ = writeFileServiceFrame(w, fileServiceData, data)
		raw, _ = json.Marshal(FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: FileServiceDurable})
		_ = writeFileServiceFrame(w, fileServiceTerminal, raw)
	}))
	defer server.Close()
	s := &BotFileService{Client: &FileServiceClient{URL: server.URL}, SigningKey: []byte(strings.Repeat("k", 32)), StorageInstanceID: "files-test", Audience: "files", Backend: BackendKindDocker}
	h, err := s.NewSessionBinding(scope, uuid.NewString(), "")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	calls := 0
	m, err := s.ExportArchive(context.Background(), h, &out, func(c context.Context, _ *BotHomeBinding, op func(context.Context) error) error {
		calls++
		return op(c)
	})
	if err != nil || m == nil || out.String() != string(data) || calls != 1 {
		t.Fatal(m, out.String(), calls, err)
	}
}

// Tiny terminal responses must not strand the HTTP request-body writer.
// Closing a stream early (a bounded prefix read, for example a media-type
// sniff) is a caller decision and must not surface the self-cancellation.
func TestBotFileServiceOpenEarlyCloseSucceeds(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		reader := bufio.NewReader(r.Body)
		line, _ := reader.ReadBytes('\n')
		var q FileServiceRequest
		_ = json.Unmarshal(line, &q)
		_, _ = io.Copy(io.Discard, reader)
		_ = writeFileServiceFrame(w, fileServiceData, []byte("{\"path\":\"outputs/a.png\",\"kind\":\"regular\",\"size_bytes\":4096,\"sha256\":\""+strings.Repeat("a", 64)+"\"}\n"))
		_ = writeFileServiceFrame(w, fileServiceData, bytes.Repeat([]byte{1}, 1024))
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	s := &BotFileService{Client: &FileServiceClient{URL: server.URL}, SigningKey: []byte(strings.Repeat("k", 32)), StorageInstanceID: "files-test", Audience: "files", Backend: BackendKindDocker}
	h, err := s.NewBinding(BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}, "")
	if err != nil {
		t.Fatal(err)
	}
	stream, err := s.Open(t.Context(), h, map[string]any{"path": "outputs/a.png"}, store.BotFileRange{Length: 512})
	if err != nil {
		t.Fatal(err)
	}
	if prefix, err := io.ReadAll(io.LimitReader(stream, 512)); err != nil || len(prefix) != 512 {
		t.Fatalf("prefix=%d err=%v", len(prefix), err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("early close reported its own cancellation: %v", err)
	}
}

func TestBotFileServiceOpenConcurrentFailuresJoin(t *testing.T) {
	for _, mode := range []string{"missing", "denied", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = http.NewResponseController(w).EnableFullDuplex()
				reader := bufio.NewReader(r.Body)
				line, _ := reader.ReadBytes('\n')
				var q FileServiceRequest
				_ = json.Unmarshal(line, &q)
				if mode == "timeout" {
					_, _ = io.Copy(io.Discard, reader)
					w.WriteHeader(http.StatusOK)
					_ = http.NewResponseController(w).Flush()
					<-r.Context().Done()
					return
				}
				if mode == "denied" {
					http.Error(w, "denied", http.StatusForbidden)
					return
				}
				g, _ := verifyFileServiceGrant([]byte(strings.Repeat("k", 32)), q.Capability)
				_ = writeFileServiceFrame(w, fileServiceData, []byte("{\"error\":{\"code\":\"not_found\"}}\n"))
				raw, _ := json.Marshal(FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: FileServiceFailed})
				_ = writeFileServiceFrame(w, fileServiceTerminal, raw)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			s := &BotFileService{Client: &FileServiceClient{URL: server.URL}, SigningKey: []byte(strings.Repeat("k", 32)), StorageInstanceID: "files-test", Audience: "files", Backend: BackendKindDocker}
			h, err := s.NewBinding(BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}, "")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 5)
			for range 5 {
				go func() {
					stream, err := s.Open(ctx, h, map[string]any{"path": "MEMORY.md"}, store.BotFileRange{})
					if stream != nil {
						_ = stream.Close()
					}
					done <- err
				}()
			}
			for range 5 {
				select {
				case err := <-done:
					if mode != "timeout" && ctx.Err() != nil {
						t.Errorf("%s waited for cancellation instead of returning its header error", mode)
					}
					if mode == "missing" {
						var typed *BotHomeFileError
						if !errors.As(err, &typed) || typed.Code != BotHomeFileNotFound {
							t.Errorf("missing: %v", err)
						}
					} else {
						want := ErrFileServiceDenied
						if mode == "timeout" {
							want = context.DeadlineExceeded
						}
						if !errors.Is(err, want) {
							t.Errorf("%s: %v", mode, err)
						}
					}
				case <-time.After(time.Second):
					t.Fatal("bootstrap Open did not close and join after cancellation")
				}
			}
		})
	}
}
