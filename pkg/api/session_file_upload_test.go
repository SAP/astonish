package api

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// The test store serializes revocation with the entire publication callback.
// Production stores must provide equivalent durable SQL authorization locking.
type guardedUploadStore struct {
	*sessionFilesHTTPStore
	mu      sync.Mutex
	revoked bool
	held    bool
}

func (s *guardedUploadStore) WithSessionFileCommit(ctx context.Context, b store.FileStorageBinding, commit func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked || s.binding == nil || *s.binding != b {
		return store.ErrBotForbidden
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.held = true
	defer func() { s.held = false }()
	return commit()
}

type conditionalUploadFiles struct {
	store.SessionFiles
	ss        *guardedUploadStore
	digest    string
	revoke    bool
	published bool
}

func (s *conditionalUploadFiles) Write(ctx context.Context, b store.FileStorageBinding, p string, body io.Reader, size int64) (*store.BotFileEntry, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size {
		return nil, store.ErrBotInvalid
	}
	if s.revoke {
		s.ss.mu.Lock()
		s.ss.revoked = true
		s.ss.mu.Unlock()
	}
	authority, ok := ctx.Value(sessionFileCommitKey{}).(sessionFileCommit)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	expected, _ := ctx.Value(sessionFileExpectedKey{}).(string)
	err = authority.store.WithSessionFileCommit(ctx, b, func() error {
		if !s.ss.held {
			return errors.New("authorization released before publication")
		}
		if expected != s.digest || expected == "" && s.digest != "" {
			return store.ErrBotConflict
		}
		s.published = true
		return nil
	})
	return &store.BotFileEntry{Path: p}, err
}

func TestSessionUploadConditionalHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, digest, match string
		revoke              bool
		body                string
		size                int64
		want                int
	}{
		{"create", "", "", false, "new", 3, 200},
		{"existing-create-conflict", strings.Repeat("a", 64), "", false, "new", 3, 412},
		{"exact-overwrite", strings.Repeat("a", 64), `"` + strings.Repeat("a", 64) + `"`, false, "new", 3, 200},
		{"stale-cas", strings.Repeat("b", 64), `"` + strings.Repeat("a", 64) + `"`, false, "new", 3, 412},
		{"revoked-before-commit", "", "", true, "new", 3, 403},
		{"short-body", "", "", false, "n", 3, 400},
		{"wildcard", "", "*", false, "new", 3, 400},
		{"negative-size", "", "", false, "new", -1, 400},
		{"excess-size", "", "", false, "new", (64 << 20) + 1, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.NewString()
			b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "service", OrgID: "acme", ResourceScope: store.FileResourceUser, OwnerID: "owner", ResourceID: id, Generation: uuid.NewString()}
			ss := &guardedUploadStore{sessionFilesHTTPStore: &sessionFilesHTTPStore{memSessionStore: &memSessionStore{metas: map[string]*store.SessionMeta{id: {ID: id, UserID: "owner"}}}, binding: &b}}
			files := &conditionalUploadFiles{ss: ss, digest: tc.digest, revoke: tc.revoke}
			svc := &store.Services{PersonalSessions: ss, SessionFilesFactory: func(context.Context, *store.Services) (store.SessionFiles, error) { return files, nil }}
			r := httptest.NewRequest("POST", "/?path=result.txt", strings.NewReader(tc.body))
			r.ContentLength = tc.size
			r.Header.Set("If-Match", tc.match)
			r = mux.SetURLVars(sessionHTTPPrincipal(t, r, svc, "owner", "eng"), map[string]string{"id": id, "action": "upload"})
			w := httptest.NewRecorder()
			StudioSessionFilesHandler(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if files.published != (tc.want == 200) {
				t.Fatal("unexpected publication")
			}
		})
	}
}

func TestSharedSessionUploadRequiresTrustedBarrier(t *testing.T) {
	files := &SharedSessionFiles{}
	if _, err := files.Write(t.Context(), store.FileStorageBinding{}, "file", strings.NewReader("x"), -1); !errors.Is(err, store.ErrBotInvalid) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := files.Write(ctx, store.FileStorageBinding{}, "file", strings.NewReader("x"), 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if validSessionFileDigest(strings.Repeat("z", 64)) || validSessionFileDigest("a") {
		t.Fatal("invalid digest accepted")
	}
	if !validSessionFileDigest(strings.Repeat("a", 64)) {
		t.Fatal("valid digest rejected")
	}

}

func TestSharedSessionUploadWirePreconditions(t *testing.T) {
	for _, expected := range []string{"", strings.Repeat("a", 64)} {
		t.Run("expected-"+expected, func(t *testing.T) {
			ss := &guardedUploadStore{}
			key := []byte(strings.Repeat("k", 32))
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = http.NewResponseController(w).EnableFullDuplex()
				var envelope sandbox.FileServiceRequest
				dec := json.NewDecoder(r.Body)
				if err := dec.Decode(&envelope); err != nil {
					t.Error(err)
					return
				}
				var q map[string]any
				if err := json.Unmarshal(envelope.Request, &q); err != nil {
					t.Error(err)
					return
				}
				if expected == "" {
					if q["create_only"] != true || q["expected"] != nil {
						t.Error("missing create-only")
					}
				} else if q["expected"] != expected || q["create_only"] != nil {
					t.Error("missing exact CAS")
				}
				var grant sandbox.FileServiceGrant
				part, _, _ := strings.Cut(envelope.Capability, ".")
				raw, _ := base64.RawURLEncoding.DecodeString(part)
				_ = json.Unmarshal(raw, &grant)
				body := io.MultiReader(dec.Buffered(), r.Body)
				data := make([]byte, 4)
				if _, err := io.ReadFull(body, data); err != nil || string(data) != "\nnew" {
					t.Errorf("body %q %v", data, err)
					return
				}
				frame := func(kind byte, data []byte) {
					var h [5]byte
					h[0] = kind
					binary.BigEndian.PutUint32(h[1:], uint32(len(data)))
					_, _ = w.Write(h[:])
					_, _ = w.Write(data)
					_ = http.NewResponseController(w).Flush()
				}
				frame(2, nil)
				commit := make([]byte, 7)
				if _, err := io.ReadFull(body, commit); err != nil || string(commit) != "commit\n" {
					t.Errorf("commit %q %v", commit, err)
					return
				}
				if !ss.held {
					t.Error("authority not held at commit")
				}
				frame(1, []byte(`{"path":"file","kind":"file","size_bytes":3}`+"\n"))
				receipt, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: grant.OperationID, RequestDigest: grant.RequestDigest, State: sandbox.FileServiceDurable})
				frame(3, receipt)
			}))
			defer service.Close()
			files := &SharedSessionFiles{Service: &sandbox.BotFileService{Client: &sandbox.FileServiceClient{URL: service.URL}, SigningKey: key, StorageInstanceID: "service", Audience: "api", Backend: sandbox.BackendKind("docker")}}
			b, err := files.NewBinding(t.Context(), store.FileStorageBinding{OrgID: "acme", ResourceScope: store.FileResourceUser, OwnerID: "owner", ResourceID: uuid.NewString()})
			if err != nil {
				t.Fatal(err)
			}
			ss.sessionFilesHTTPStore = &sessionFilesHTTPStore{binding: b}
			ctx := context.WithValue(t.Context(), sessionFileCommitKey{}, sessionFileCommit{binding: *b, store: ss})
			ctx = context.WithValue(ctx, sessionFileExpectedKey{}, expected)
			if _, err = files.Write(ctx, *b, "file", strings.NewReader("new"), 3); err != nil {
				t.Fatal(err)
			}
			if ss.held {
				t.Fatal("authority not released after terminal")
			}
		})
	}
}
