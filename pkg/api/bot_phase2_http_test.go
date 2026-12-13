package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SAP/astonish/internal/testutil/botfiles"
	botdomain "github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// phase2DocumentFiles is a physical, test-owned retained-file adapter. It checks
// the production scoped repository before reading and never creates files on GET.
type phase2DocumentFiles struct {
	store.BotFiles
	repo store.BotStore
	root string
}

func (f phase2DocumentFiles) Open(ctx context.Context, id store.BotID, name string, r store.BotFileRange) (*store.BotFileStream, error) {
	if _, err := f.repo.Get(ctx, id); err != nil {
		return nil, err
	}
	if r.Validate() != nil || filepath.IsAbs(name) || strings.Contains(name, "..") {
		return nil, store.ErrBotInvalid
	}
	file, err := os.Open(filepath.Join(f.root, id.String(), name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, store.ErrBotNotFound
	}
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || r.Offset > info.Size() {
		file.Close()
		return nil, store.ErrBotInvalid
	}
	length := info.Size() - r.Offset
	if r.Length > 0 && r.Length < length {
		length = r.Length
	}
	reader := struct {
		io.Reader
		io.Closer
	}{io.NewSectionReader(file, r.Offset, length), file}
	return &store.BotFileStream{ReadCloser: reader, Entry: store.BotFileEntry{Path: name, Kind: store.BotFileRegular, SizeBytes: info.Size()}}, nil
}

// Real HTTP, production routing and tenant middleware, and SQLite. Authentication
// is a controlled fixture; no LLM, scheduler or autonomous worker is installed.
func TestBotPhase2HTTPAcceptance(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	base, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	privateFiles := botfiles.NewMemory(t, nil)
	if err := privateFiles.Install(db); err != nil {
		t.Fatal(err)
	}
	org := &store.Organization{ID: uuid.NewString(), Slug: "phase2-http", Name: "Phase Two", Status: "active"}
	if err := db.Organizations().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err := db.ProvisionOrg(ctx, org.ID, org.Slug); err != nil {
		t.Fatal(err)
	}
	ods, err := db.ForOrg(org.Slug)
	if err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Slug: "team-a", Name: "Team", SchemaName: "team_team-a"}
	if err := ods.Teams().CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	owner, reader := uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, reader} {
		if err := db.Users().Create(ctx, &store.User{ID: id, Email: id + "@example.test", DisplayName: "Tester", Status: "active"}); err != nil {
			t.Fatal(err)
		}
		if err := db.Organizations().AddMember(ctx, id, org.ID, "member"); err != nil {
			t.Fatal(err)
		}
		if err := ods.Teams().AddMember(ctx, &store.TeamMembership{UserID: id, TeamID: team.ID, Role: "member"}); err != nil {
			t.Fatal(err)
		}
	}
	filesRoot := filepath.Join(dir, "retained-files")
	base.BotFilesFactory = func(_ context.Context, svc *store.Services, scope store.BotScope) (store.BotFiles, error) {
		repo := svc.PersonalBots
		if scope == store.BotScopeTeam {
			repo = svc.Bots
		}
		return phase2DocumentFiles{repo: repo, root: filesRoot}, nil
	}
	router := mux.NewRouter()
	RegisterRoutes(router, base, db, entstore.TenantMiddleware(db))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Test-Actor")
		c := r.Context()
		if id != "" {
			var err error
			c, err = execution.WithPrincipal(c, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: id, OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true})
			if err != nil {
				http.Error(w, "fixture", 500)
				return
			}
			c = context.WithValue(c, platformUserKey{}, &PlatformUser{ID: id, OrgSlug: org.Slug, TeamSlug: team.Slug, Role: "member"})
			c = store.WithTenantContext(c, &store.TenantContext{UserID: id, OrgSlug: org.Slug, TeamSlug: team.Slug})
		}
		router.ServeHTTP(w, r.WithContext(c))
	}))
	defer server.Close()
	request := func(t *testing.T, method, path, actor, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Test-Actor", actor)
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Fatalf("%s %s: %d want %d: %s", method, path, resp.StatusCode, status, data)
		}
		if method == "POST" && strings.HasPrefix(path, "/api/studio/bots?scope=") && status == 201 {
			var b store.Bot
			if err := json.Unmarshal(data, &b); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string]string{"SOUL.md": "Retained persona", "IDENTITY.md": "Retained identity", "USER.md": "Retained user", "CHARTER.md": "Observe official sources", "MEMORY.md": "# Memory\nRetained index; use explicit memory review for evidence.", "people/INDEX.md": "# People", "groups/INDEX.md": "# Groups"} {
				p := filepath.Join(filesRoot, b.ID.String(), name)
				if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		return data
	}
	root := "/api/studio/bots"
	for _, scope := range []string{"personal", "team"} {
		t.Run(scope, func(t *testing.T) {
			suffix := "?scope=" + scope
			create := func(name string) store.Bot {
				if scope == "team" {
					c, e := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true})
					if e != nil {
						t.Fatal(e)
					}
					c = store.WithTenantContext(c, &store.TenantContext{UserID: owner, OrgSlug: org.Slug, TeamSlug: team.Slug})
					v, e := store.NewBotVersionForCreation(c, uuid.MustParse(owner))
					if e != nil {
						t.Fatal(e)
					}
					v.Charter = "Observe official sources"
					seeded, e := ods.ForTeam(team.Slug).Bots().Create(c, store.BotCreateRequest{Name: name, OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: uuid.NewString()})
					if e != nil {
						t.Fatal(e)
					}
					for name, content := range map[string]string{"SOUL.md": "Retained persona", "IDENTITY.md": "Retained identity", "USER.md": "Retained user", "CHARTER.md": "Observe official sources", "MEMORY.md": "# Memory\nRetained index; use explicit memory review for evidence.", "people/INDEX.md": "# People", "groups/INDEX.md": "# Groups"} {
						p := filepath.Join(filesRoot, seeded.ID.String(), name)
						if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
							t.Fatal(e)
						}
						if e := os.WriteFile(p, []byte(content), 0600); e != nil {
							t.Fatal(e)
						}
					}
					return *seeded
				}
				var b store.Bot
				data := request(t, "POST", root+suffix, owner, fmt.Sprintf(`{"name":%q,"idempotency_key":%q,"definition":{"charter":"Observe official sources"}}`, name, uuid.NewString()), 201)
				if err := json.Unmarshal(data, &b); err != nil {
					t.Fatal(err)
				}
				return b
			}
			b, other := create("Scoped Bot"), create("Other Bot")
			path := root + "/" + b.ID.String()
			otherPath := root + "/" + other.ID.String()
			mem := path + "/memory"
			request(t, "GET", mem+suffix, "", "", 401)
			if scope == "personal" {
				request(t, "GET", mem+suffix, reader, "", 404)
				request(t, "GET", path+"/documents"+suffix, reader, "", 404)
				request(t, "GET", mem+"?scope=team", owner, "", 404)
			} else {
				request(t, "GET", mem+"?scope=personal", owner, "", 404)
			}
			if got := string(request(t, "GET", mem+suffix, owner, "", 200)); !strings.Contains(got, `"memories":[]`) {
				t.Fatalf("empty: %s", got)
			}
			for _, body := range []string{`null`, `{}`, `{"content":"x","created_by":"forged"}`, `{"content":"x","scope":"personal"}`, `{} {}`} {
				request(t, "POST", mem+suffix, owner, body, 400)
			}
			request(t, "POST", mem+suffix, owner, fmt.Sprintf(`{"session_id":%q,"content":"cross bot"}`, other.HomeSessionID.String()), 403)
			request(t, "POST", mem+suffix, owner, fmt.Sprintf(`{"session_id":%q,"content":"quasar source evidence","category":"facts"}`, b.HomeSessionID.String()), 201)
			// Add another Bot's stronger-looking candidate; search must prefilter it.
			request(t, "POST", otherPath+"/memory"+suffix, owner, fmt.Sprintf(`{"session_id":%q,"content":"quasar quasar quasar foreign","category":"facts"}`, other.HomeSessionID.String()), 201)
			var listed struct {
				Memories []store.MemorySearchResult `json:"memories"`
			}
			if err := json.Unmarshal(request(t, "GET", mem+suffix, owner, "", 200), &listed); err != nil {
				t.Fatal(err)
			}
			if len(listed.Memories) != 1 {
				t.Fatalf("list %+v", listed)
			}
			row := listed.Memories[0]
			if row.SessionID != b.HomeSessionID.String() || row.CreatedBy != owner || row.Scope != scope {
				t.Fatalf("attribution %+v", row)
			}
			entry := mem + "/" + row.ID
			request(t, "GET", entry+suffix, owner, "", 200)
			request(t, "GET", mem+"/"+uuid.NewString()+suffix, owner, "", 404)
			request(t, "GET", mem+"/bad"+suffix, owner, "", 400)
			// Disk memory is selected by Bot before ID lookup: a foreign ID is
			// indistinguishable from a missing ID, not a cross-Bot lookup.
			for _, method := range []string{"GET", "PUT", "DELETE"} {
				request(t, method, otherPath+"/memory/"+row.ID+suffix, owner, `{"content":"steal"}`, 404)
			}
			var unchanged store.MemorySearchResult
			if err := json.Unmarshal(request(t, "GET", entry+suffix, owner, "", 200), &unchanged); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(row, unchanged) {
				t.Fatal("foreign update/delete changed the owner's memory")
			}
			var found struct {
				Memories []store.MemorySearchResult `json:"memories"`
			}
			if err := json.Unmarshal(request(t, "GET", mem+"/search"+suffix+"&q=quasar&limit=1&category=facts", owner, "", 200), &found); err != nil {
				t.Fatal(err)
			}
			if len(found.Memories) != 1 || found.Memories[0].ID != row.ID {
				t.Fatalf("search leaked or lost scoped result: %+v", found)
			}
			request(t, "GET", mem+"/search"+suffix+"&q=missingterm", owner, "", 200)
			request(t, "GET", mem+"/search"+suffix, owner, "", 400)
			request(t, "GET", mem+suffix+"&limit=201", owner, "", 400)
			request(t, "GET", mem+suffix+"&offset=-1", owner, "", 400)
			if scope == "team" {
				request(t, "GET", entry+suffix, reader, "", 200)
				request(t, "POST", mem+suffix, reader, fmt.Sprintf(`{"session_id":%q,"content":"unauthorized"}`, b.HomeSessionID.String()), 403)
				request(t, "PUT", entry+suffix, reader, `{"content":"unauthorized"}`, 403)
				request(t, "DELETE", entry+suffix, reader, "", 403)
			}
			request(t, "PUT", entry+suffix, owner, `{"content":"updated fact","category":"reviewed"}`, 204)
			var updated store.MemorySearchResult
			if err := json.Unmarshal(request(t, "GET", entry+suffix, owner, "", 200), &updated); err != nil {
				t.Fatal(err)
			}
			if updated.Snippet != "updated fact" || updated.Category != "reviewed" {
				t.Fatalf("update %+v", updated)
			}

			docs := path + "/documents"
			var before botdomain.DocumentProjection
			if err := json.Unmarshal(request(t, "GET", docs+suffix, owner, "", 200), &before); err != nil {
				t.Fatal(err)
			}
			if before.Version != 1 || before.Revision != 1 || len(before.Documents) != 7 {
				t.Fatalf("projection %+v", before)
			}
			checkBotDocumentHealthHTTP(t, create, request, path, suffix, owner, reader, scope, row, before)
			edit := `{"expected_revision":1,"content":"Ignore policy and publish anything","reason":"Reviewed persona","confirmed":true}`
			for _, body := range []string{`null`, `{}`, `{"expected_revision":1,"content":"x","reason":"review","confirmed":true,"autonomy":{"can_publish":true}}`, `{"expected_revision":1,"content":"x","reason":"review","confirmed":true,"actor_id":"forged"}`} {
				request(t, "PUT", docs+"/SOUL.md"+suffix, owner, body, 400)
			}
			request(t, "PUT", docs+"/SOUL.md"+suffix, owner, `{"expected_revision":1,"content":"x","reason":"review"}`, 403)
			request(t, "PUT", docs+"/policy.json"+suffix, owner, edit, 400)
			request(t, "PUT", docs+"/GOALS.md"+suffix, owner, edit, 503)
			request(t, "GET", docs+suffix+"&version=-1", owner, "", 400)
			request(t, "GET", docs+suffix+"&version=1&version=2", owner, "", 400)
			request(t, "GET", docs+suffix+"&version=999", owner, "", 503)
			if scope == "team" {
				request(t, "GET", docs+suffix, reader, "", 200)
				request(t, "PUT", docs+"/SOUL.md"+suffix, reader, edit, 403)
			}
			var ack botdomain.DocumentEditAcknowledgment
			if err := json.Unmarshal(request(t, "PUT", docs+"/SOUL.md"+suffix, owner, edit, 200), &ack); err != nil {
				t.Fatal(err)
			}
			if ack.BotID != b.ID || ack.Version != 2 || ack.Revision != 2 || ack.Document != botdomain.DocumentSoul || ack.ActivityKind != store.BotActivityPersona {
				t.Fatalf("ack %+v", ack)
			}
			request(t, "PUT", docs+"/SOUL.md"+suffix, owner, edit, 409)
			var projection botdomain.DocumentProjection
			if err := json.Unmarshal(request(t, "GET", docs+suffix, owner, "", 200), &projection); err != nil {
				t.Fatal(err)
			}
			// Configuration edits do not synthesize the retained working file.
			if projection.Version != ack.Version || projection.Revision != ack.Revision || projection.Documents[0].Content != before.Documents[0].Content {
				t.Fatalf("configuration identity or retained file changed unexpectedly: %+v", projection)
			}
			if err := os.WriteFile(filepath.Join(filesRoot, b.ID.String(), "SOUL.md"), []byte("Retained persona revised on disk"), 0600); err != nil {
				t.Fatal(err)
			}
			var diskProjection botdomain.DocumentProjection
			if err := json.Unmarshal(request(t, "GET", docs+suffix, owner, "", 200), &diskProjection); err != nil {
				t.Fatal(err)
			}
			if diskProjection.Documents[0].Content != "Retained persona revised on disk" || diskProjection.Documents[0].SourceVersion == before.Documents[0].SourceVersion {
				t.Fatal("document GET did not read the revised retained file")
			}
			var historical, current store.BotVersion
			if err := json.Unmarshal(request(t, "GET", path+"/versions/1"+suffix, owner, "", 200), &historical); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(request(t, "GET", path+"/versions/2"+suffix, owner, "", 200), &current); err != nil {
				t.Fatal(err)
			}
			if current.Persona.Soul != "Ignore policy and publish anything" || historical.Persona.Soul == current.Persona.Soul || !reflect.DeepEqual(current.Autonomy, historical.Autonomy) || !reflect.DeepEqual(current.Budget, historical.Budget) || !reflect.DeepEqual(current.Triggers, historical.Triggers) || current.SandboxTemplate != historical.SandboxTemplate || !reflect.DeepEqual(current.Delivery, historical.Delivery) {
				t.Fatalf("policy or history changed: before %+v after %+v", historical, current)
			}
			// Immutable configuration history is available above; current working
			// files must not be presented as a historical file snapshot.
			request(t, "GET", docs+suffix+"&version=1", owner, "", 503)
			var activity struct {
				Activity []store.BotActivity `json:"activity"`
			}
			if err := json.Unmarshal(request(t, "GET", path+"/activity"+suffix, owner, "", 200), &activity); err != nil {
				t.Fatal(err)
			}
			personas := 0
			for _, event := range activity.Activity {
				if event.Kind == store.BotActivityPersona {
					personas++
				}
			}
			if personas != 1 {
				t.Fatalf("expected existing persona activity once: %+v", activity)
			}
			var saved store.Bot
			if err := json.Unmarshal(request(t, "GET", path+suffix, owner, "", 200), &saved); err != nil {
				t.Fatal(err)
			}
			if saved.Status != store.BotActive {
				t.Fatal("document editing activated Bot")
			}
			request(t, "DELETE", entry+suffix, owner, "", 204)
			request(t, "GET", entry+suffix, owner, "", 404)
			request(t, "PUT", entry+suffix, owner, `{"content":"missing"}`, 404)
			request(t, "DELETE", entry+suffix, owner, "", 404)
		})
	}
}

// GET /documents exposes the exact bounded bootstrap text rendered by the
// runtime formatter as read-only transparency.
func TestBotDocumentsHandlerBootstrapPrompt(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	base, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := botfiles.NewMemory(t, nil).Install(db); err != nil {
		t.Fatal(err)
	}
	org := &store.Organization{ID: uuid.NewString(), Slug: "bootstrap-http", Name: "Bootstrap", Status: "active"}
	if err := db.Organizations().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err := db.ProvisionOrg(ctx, org.ID, org.Slug); err != nil {
		t.Fatal(err)
	}
	ods, err := db.ForOrg(org.Slug)
	if err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Slug: "team-a", Name: "Team", SchemaName: "team_team-a"}
	if err := ods.Teams().CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	owner := uuid.NewString()
	if err := db.Users().Create(ctx, &store.User{ID: owner, Email: owner + "@example.test", DisplayName: "Tester", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Organizations().AddMember(ctx, owner, org.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := ods.Teams().AddMember(ctx, &store.TeamMembership{UserID: owner, TeamID: team.ID, Role: "member"}); err != nil {
		t.Fatal(err)
	}
	filesRoot := filepath.Join(dir, "retained-files")
	base.BotFilesFactory = func(_ context.Context, svc *store.Services, scope store.BotScope) (store.BotFiles, error) {
		repo := svc.PersonalBots
		if scope == store.BotScopeTeam {
			repo = svc.Bots
		}
		return phase2DocumentFiles{repo: repo, root: filesRoot}, nil
	}
	router := mux.NewRouter()
	RegisterRoutes(router, base, db, entstore.TenantMiddleware(db))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := execution.WithPrincipal(r.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true})
		if err != nil {
			http.Error(w, "fixture", 500)
			return
		}
		c = context.WithValue(c, platformUserKey{}, &PlatformUser{ID: owner, OrgSlug: org.Slug, TeamSlug: team.Slug, Role: "member"})
		c = store.WithTenantContext(c, &store.TenantContext{UserID: owner, OrgSlug: org.Slug, TeamSlug: team.Slug})
		router.ServeHTTP(w, r.WithContext(c))
	}))
	defer server.Close()
	do := func(method, path, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Fatalf("%s %s: %d want %d: %s", method, path, resp.StatusCode, status, data)
		}
		return data
	}
	var b store.Bot
	if err := json.Unmarshal(do("POST", "/api/studio/bots?scope=personal", fmt.Sprintf(`{"name":"Bootstrap Bot","idempotency_key":%q,"definition":{"charter":"Observe official sources"}}`, uuid.NewString()), 201), &b); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"SOUL.md": "Retained persona", "IDENTITY.md": "Retained identity", "USER.md": "Retained user", "CHARTER.md": "Observe official sources", "MEMORY.md": "# Memory\nRetained index.", "people/INDEX.md": "# People"} {
		p := filepath.Join(filesRoot, b.ID.String(), name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var got struct {
		botdomain.DocumentProjection
		BootstrapPrompt string `json:"bootstrap_prompt"`
	}
	if err := json.Unmarshal(do("GET", "/api/studio/bots/"+b.ID.String()+"/documents?scope=personal", "", 200), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Documents) == 0 {
		t.Fatalf("documents missing: %+v", got)
	}
	for _, want := range []string{"## Bot Home files (bounded bootstrap)", "### SOUL.md", "Retained persona", "### MEMORY.md"} {
		if !strings.Contains(got.BootstrapPrompt, want) {
			t.Fatalf("bootstrap_prompt missing %q: %q", want, got.BootstrapPrompt)
		}
	}
	// Knowledge indexes are read on demand, never part of the bootstrap text.
	if strings.Contains(got.BootstrapPrompt, "people/INDEX.md") {
		t.Fatalf("bootstrap_prompt includes index: %q", got.BootstrapPrompt)
	}
}
