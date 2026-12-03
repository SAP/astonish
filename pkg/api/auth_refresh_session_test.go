package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"golang.org/x/crypto/bcrypt"
)

type refreshBackend struct {
	store.PlatformBackend
	sessions store.LoginSessionStore
	orgData  store.OrgDataStore
}

func (b *refreshBackend) ForOrg(slug string) (store.OrgDataStore, error) {
	if b.orgData != nil {
		return b.orgData, nil
	}
	return b.PlatformBackend.ForOrg(slug)
}

func (b *refreshBackend) LoginSessions() store.LoginSessionStore { return b.sessions }

type refreshFaults struct {
	store.LoginSessionStore
	validate             func(context.Context, string) (*store.LoginSession, error)
	createErr, deleteErr error
}

func (s *refreshFaults) Validate(ctx context.Context, h string) (*store.LoginSession, error) {
	if s.validate != nil {
		return s.validate(ctx, h)
	}
	return s.LoginSessionStore.Validate(ctx, h)
}
func (s *refreshFaults) Create(ctx context.Context, sess *store.LoginSession) error {
	if s.createErr != nil {
		return s.createErr
	}
	return s.LoginSessionStore.Create(ctx, sess)
}
func (s *refreshFaults) Delete(ctx context.Context, h string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	return s.LoginSessionStore.Delete(ctx, h)
}

type refreshFixture struct {
	db      *entstore.Store
	backend *refreshBackend
	pa      *PlatformAuth
	server  *httptest.Server
	user    *store.User
	org     *store.Organization
}

func newRefreshFixture(t *testing.T) *refreshFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	cfg := entstore.Config{DSN: "file:" + filepath.Join(dir, "platform.db"), DataDir: dir}
	if err := entstore.BootstrapPlatform(ctx, cfg, nil); err != nil {
		t.Fatal(err)
	}
	db, err := entstore.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	password, _ := bcrypt.GenerateFromPassword([]byte("test-password"), bcrypt.MinCost)
	user := &store.User{ID: uuid.NewString(), Email: "refresh@example.test", DisplayName: "Refresh", Status: "active", PasswordHash: string(password)}
	org := &store.Organization{ID: uuid.NewString(), Name: "Refresh", Slug: "refresh", Status: "active"}
	if err := db.Users().Create(ctx, user); err != nil {
		t.Fatal(err)
	}
	if err := db.Organizations().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err := db.Organizations().AddMember(ctx, user.ID, org.ID, "member"); err != nil {
		t.Fatal(err)
	}
	backend := &refreshBackend{PlatformBackend: db, sessions: db.LoginSessions()}
	pa := NewPlatformAuth(config.PlatformAuthConfig{}, backend, config.StorageConfig{Backend: "sqlite"})
	router := mux.NewRouter()
	RegisterPlatformAuthRoutes(router, pa)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return &refreshFixture{db, backend, pa, server, user, org}
}
func (f *refreshFixture) token(t *testing.T, tracked bool) string {
	t.Helper()
	token, err := f.pa.jwt.IssueRefreshToken(f.user.ID, f.org.Slug, "general")
	if err != nil {
		t.Fatal(err)
	}
	if tracked {
		if err := f.db.LoginSessions().Create(context.Background(), &store.LoginSession{TokenHash: hashRefreshToken(token), UserID: f.user.ID, OrgID: f.org.ID, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	return token
}
func (f *refreshFixture) post(t *testing.T, path, token string, cli bool) (int, authResponse, []*http.Cookie) {
	t.Helper()
	body := "{}"
	if cli {
		body = fmt.Sprintf(`{"refresh_token":%q}`, token)
	}
	req, err := http.NewRequest("POST", f.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if !cli {
		req.AddCookie(&http.Cookie{Name: refreshCookieName, Value: token})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var decoded authResponse
	_ = json.NewDecoder(resp.Body).Decode(&decoded)
	return resp.StatusCode, decoded, resp.Cookies()
}
func assertNoIssuedTokens(t *testing.T, resp authResponse, cookies []*http.Cookie) {
	t.Helper()
	if resp.AccessToken != "" || resp.RefreshToken != "" {
		t.Fatal("issued tokens on failure")
	}
	for _, c := range cookies {
		if c.Value != "" && (c.Name == accessCookieName || c.Name == refreshCookieName) {
			t.Fatal("issued cookie on failure")
		}
	}
}

func TestRefreshSessionHTTPLogoutReplay(t *testing.T) {
	for _, cli := range []bool{false, true} {
		t.Run(fmt.Sprint(cli), func(t *testing.T) {
			f := newRefreshFixture(t)
			token := f.token(t, true)
			status, refreshed, _ := f.post(t, "/api/auth/refresh", token, cli)
			if status != 200 {
				t.Fatalf("initial refresh: %d", status)
			}
			if cli {
				token = refreshed.RefreshToken
			} else {
				// Browser refresh is deliberately reusable until logout, not rotated.
				status, again, cookies := f.post(t, "/api/auth/refresh", token, false)
				if status != 200 || again.RefreshToken != "" || again.AccessToken != "" {
					t.Fatalf("browser refresh semantics changed: %d %+v", status, again)
				}
				for _, cookie := range cookies {
					if cookie.Name == refreshCookieName {
						t.Fatal("browser refresh rotated cookie")
					}
				}
			}
			status, _, _ = f.post(t, "/api/auth/logout", token, cli)
			if status != 200 {
				t.Fatalf("logout: %d", status)
			}
			status, resp, cookies := f.post(t, "/api/auth/refresh", token, cli)
			if status != 401 {
				t.Fatalf("revoked refresh accepted: %d", status)
			}
			assertNoIssuedTokens(t, resp, cookies)
			status, _, _ = f.post(t, "/api/auth/logout", token, cli)
			if status != 200 {
				t.Fatalf("idempotent logout: %d", status)
			}
		})
	}
}
func TestRefreshSessionHTTPFailClosed(t *testing.T) {
	for _, kind := range []string{"missing", "expired", "wrong_user", "wrong_org", "wrong_hash", "lookup_error", "lost_membership"} {
		t.Run(kind, func(t *testing.T) {
			f := newRefreshFixture(t)
			token := f.token(t, kind != "missing")
			want := 401
			switch kind {
			case "expired":
				_, err := f.db.PlatformDB().Exec(`UPDATE login_sessions SET expires_at = ? WHERE token_hash = ?`, time.Now().Add(-time.Hour), hashRefreshToken(token))
				if err != nil {
					t.Fatal(err)
				}
			case "wrong_user", "wrong_org", "wrong_hash":
				base := f.db.LoginSessions()
				f.backend.sessions = &refreshFaults{LoginSessionStore: base, validate: func(ctx context.Context, h string) (*store.LoginSession, error) {
					sess, err := base.Validate(ctx, h)
					if err != nil {
						return nil, err
					}
					switch kind {
					case "wrong_user":
						sess.UserID = uuid.NewString()
					case "wrong_org":
						sess.OrgID = uuid.NewString()
					case "wrong_hash":
						sess.TokenHash = "different"
					}
					return sess, nil
				}}
			case "lookup_error":
				want = 500
				f.backend.sessions = &refreshFaults{LoginSessionStore: f.db.LoginSessions(), validate: func(context.Context, string) (*store.LoginSession, error) {
					return nil, errors.New("lookup unavailable")
				}}
			case "lost_membership":
				if err := f.db.Organizations().RemoveMember(context.Background(), f.user.ID, f.org.ID); err != nil {
					t.Fatal(err)
				}
				other := &store.Organization{ID: uuid.NewString(), Name: "Other", Slug: "other", DBName: "other", Status: "active"}
				if err := f.db.Organizations().Create(context.Background(), other); err != nil {
					t.Fatal(err)
				}
				if err := f.db.Organizations().AddMember(context.Background(), f.user.ID, other.ID, "member"); err != nil {
					t.Fatal(err)
				}
			}
			for _, cli := range []bool{false, true} {
				status, resp, cookies := f.post(t, "/api/auth/refresh", token, cli)
				if status != want {
					t.Errorf("cli=%v status=%d want=%d", cli, status, want)
				}
				assertNoIssuedTokens(t, resp, cookies)
			}
		})
	}
}
func TestRefreshSessionHTTPRotation(t *testing.T) {
	f := newRefreshFixture(t)
	token := f.token(t, true)
	status, resp, _ := f.post(t, "/api/auth/refresh", token, true)
	if status != 200 || resp.RefreshToken == "" || resp.RefreshToken == token {
		t.Fatalf("rotation: %d %+v", status, resp)
	}
	status, _, _ = f.post(t, "/api/auth/refresh", token, true)
	if status != 401 {
		t.Fatalf("old token replay: %d", status)
	}
	status, _, _ = f.post(t, "/api/auth/refresh", resp.RefreshToken, true)
	if status != 200 {
		t.Fatalf("replacement: %d", status)
	}
}
func TestRefreshSessionHTTPConcurrentRotation(t *testing.T) {
	f := newRefreshFixture(t)
	token := f.token(t, true)
	const n = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			status, _, _ := f.post(t, "/api/auth/refresh", token, true)
			results <- status
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	wins := 0
	for status := range results {
		if status == 200 {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("rotation winners=%d want=1", wins)
	}
}
func TestRefreshSessionHTTPPersistenceFailures(t *testing.T) {
	for _, op := range []string{"insert", "consume", "logout", "login"} {
		t.Run(op, func(t *testing.T) {
			f := newRefreshFixture(t)
			token := f.token(t, true)
			if op == "logout" {
				f.backend.sessions = &refreshFaults{LoginSessionStore: f.db.LoginSessions(), deleteErr: errors.New("delete unavailable")}
			} else if op == "login" {
				f.backend.sessions = &refreshFaults{LoginSessionStore: f.db.LoginSessions(), createErr: errors.New("insert unavailable")}
			} else {
				event := "INSERT"
				if op == "consume" {
					event = "DELETE"
				}
				_, err := f.db.PlatformDB().Exec(fmt.Sprintf(`CREATE TRIGGER fail_session BEFORE %s ON login_sessions BEGIN SELECT RAISE(ABORT, 'injected session failure'); END`, event))
				if err != nil {
					t.Fatal(err)
				}
			}
			path := "/api/auth/refresh"
			if op == "logout" {
				path = "/api/auth/logout"
			}
			if op == "login" {
				req, _ := http.NewRequest("POST", f.server.URL+"/api/auth/login", strings.NewReader(`{"email":"refresh@example.test","password":"test-password","client_type":"cli"}`))
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				var decoded authResponse
				_ = json.NewDecoder(resp.Body).Decode(&decoded)
				if resp.StatusCode != 500 {
					t.Fatalf("login status=%d", resp.StatusCode)
				}
				assertNoIssuedTokens(t, decoded, resp.Cookies())
				return
			}
			status, resp, cookies := f.post(t, path, token, true)
			if status != 500 {
				t.Fatalf("%s status=%d", op, status)
			}
			assertNoIssuedTokens(t, resp, cookies)
			sess, err := f.db.LoginSessions().Validate(context.Background(), hashRefreshToken(token))
			if err != nil || sess == nil {
				t.Fatalf("failed operation consumed old row: %v", err)
			}
		})
	}
}
