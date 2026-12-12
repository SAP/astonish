package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"github.com/SAP/astonish/internal/testutil/botfiles"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

type retentionHTTPStore struct{ store.BotStore }

func (s *retentionHTTPStore) ListBotKnowledgeRetention(context.Context, store.BotID, store.BotKnowledgeRetentionQuery) (*store.BotKnowledgeRetentionPage, error) {
	return &store.BotKnowledgeRetentionPage{Metadata: store.BotKnowledgeRetentionMetadata{Version: 1, Revision: 1, Policy: store.DefaultBotKnowledgeRetentionPolicy(), Entries: []store.BotKnowledgeRetentionEntry{}}, Retired: []store.BotKnowledgeRetirement{}}, nil
}
func (s *retentionHTTPStore) UpdateBotKnowledgeRetention(context.Context, store.BotID, store.BotKnowledgeRetentionUpdate) error {
	return store.ErrBotConflict
}
func TestBotKnowledgeRetentionHTTPEmptyBoundary(t *testing.T) {
	actor := uuid.NewString()
	ctx, err := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: actor, OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx = store.WithTenantContext(ctx, &store.TenantContext{OrgSlug: "org", TeamSlug: "team", UserID: actor})
	ctx = store.WithServices(ctx, &store.Services{Bots: &retentionHTTPStore{}})
	router := mux.NewRouter()
	registerBotDocumentRoutes(router)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r.WithContext(ctx)) }))
	defer server.Close()
	response, err := http.Get(server.URL + "/api/studio/bots/" + uuid.NewString() + "/knowledge-retention?scope=team&limit=1")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatal(response.Status, string(body))
	}
	var page store.BotKnowledgeRetentionPage
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil || page.Metadata.Revision != 1 || len(page.Metadata.Entries) != 0 {
		t.Fatal("loopback empty listing", err)
	}
}

type retentionHTTPPublisher struct {
	store.BotFiles
	repo        store.BotStore
	physical    map[string]store.BotKnowledgeFileSummary
	recallError error
	fail        bool
	calls       int
	last        store.BotKnowledgeExtraction
}

func (p *retentionHTTPPublisher) snapshot(context.Context) ([]store.BotKnowledgeFileSummary, error) {
	if p.recallError != nil {
		return nil, p.recallError
	}
	out := []store.BotKnowledgeFileSummary{}
	for _, f := range p.physical {
		out = append(out, f)
	}
	return out, nil
}
func (p *retentionHTTPPublisher) ReadCommitted(c context.Context, id store.BotID) (store.BotKnowledgeRecallProjection, error) {
	return p.repo.(store.BotKnowledgeRecallStore).ReadCommittedBotKnowledge(c, id, p.snapshot)
}
func (p *retentionHTTPPublisher) PublishCommitted(c context.Context, l store.BotKnowledgeExtractionLease, r store.BotKnowledgeExtraction) error {
	p.calls++
	p.last = r.Clone()
	c = entstore.WithBotKnowledgeRotationSnapshot(c, p.snapshot)
	return entstore.PublishBotKnowledgeExtraction(c, p.repo, l, r.Revision, func(ctx context.Context, current store.BotKnowledgeExtraction, check func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
		p.last = current.Clone()
		if p.fail {
			return nil, errors.New("controlled retained publication unavailable")
		}
		if err := check(ctx); err != nil {
			return nil, err
		}
		if err := current.ValidateRotationPublication(); err != nil {
			return nil, err
		}
		fresh := map[string]store.BotKnowledgeFileSummary{}
		for path, f := range p.physical {
			fresh[path] = f
		}
		for _, ret := range current.PublicationPlan.Retirements {
			if fresh[ret.Identity.Path].Digest != ret.Identity.Digest {
				return nil, store.ErrBotKnowledgeStaleCAS
			}
			delete(fresh, ret.Identity.Path)
		}
		out := []store.BotKnowledgeFileReadback{}
		for _, q := range current.Decision.Proposals {
			if fresh[q.Path].Digest != q.ExpectedDigest {
				return nil, store.ErrBotKnowledgeStaleCAS
			}
			f := store.BotKnowledgeFileSummary{Path: q.Path, Summary: q.Content, Digest: (sandbox.BotHomeWorkspaceFile{Data: []byte(q.Content)}).Digest()}
			fresh[q.Path] = f
			out = append(out, store.BotKnowledgeFileReadback{Path: f.Path, Digest: f.Digest})
		}
		p.physical = fresh
		return out, nil
	}, func(_ context.Context, _ store.BotKnowledgeExtractionLease, current store.BotKnowledgeExtraction, out []store.BotKnowledgeFileReadback) error {
		for _, f := range out {
			if p.physical[f.Path].Digest != f.Digest {
				return store.ErrBotConflict
			}
		}
		return nil
	})
}

// Loopback production router + scoped SQLite + root-fenced publication; no model or compute.
func TestBotKnowledgeRetentionHTTP(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			f := newSkillStorageHTTPFixture(t)
			b := f.bot(scope)
			repo := f.repo(scope)
			c := f.context(f.owner)
			p := &retentionHTTPPublisher{repo: repo, physical: map[string]store.BotKnowledgeFileSummary{}}
			f.base.BotFilesFactory = func(_ context.Context, _ *store.Services, s store.BotScope) (store.BotFiles, error) {
				if s != scope {
					return nil, store.ErrBotForbidden
				}
				return p, nil
			}
			retention := repo.(store.BotKnowledgeRetentionStore)
			m, err := retention.ReadBotKnowledgeRetention(c, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			m.Policy.MaxEntries = 1
			m.Revision++
			if err = retention.SetBotKnowledgeRetention(c, b.ID, m.Revision-1, *m); err != nil {
				t.Fatal(err)
			}
			teach := func(path, content, expected string) {
				worker, lease, _ := f.claim(b, time.Minute)
				f.finish(b, worker, lease)
				run, err := repo.GetRun(c, b.ID, lease.RunID)
				if err != nil {
					t.Fatal(err)
				}
				activities, err := repo.ListActivity(c, b.ID, 0, 100)
				if err != nil {
					t.Fatal(err)
				}
				var sequence int64
				for _, a := range activities {
					if a.Kind == store.BotActivityReport && a.RunID != nil && *a.RunID == run.ID {
						sequence = a.Sequence
					}
				}
				outcome := store.BotKnowledgeOutcome{Status: string(run.Status), Answer: run.Report.Summary}
				input := store.BotKnowledgeExtractionInput{SchemaVersion: 1, Complete: true, OwnerMessage: "Prepare a factual digest", Outcome: outcome, Source: store.BotKnowledgeExtractionSource{BotID: b.ID, RunID: run.ID, Version: run.Version, Sequence: sequence, OutcomeDigest: store.BotKnowledgeDigest(outcome)}}
				ctx := entstore.WithBotKnowledgeSourceVerifier(c, func(_ context.Context, v store.BotKnowledgeExtractionInput) error {
					if store.BotKnowledgeDigest(v) != store.BotKnowledgeDigest(input) {
						return store.ErrBotForbidden
					}
					return nil
				})
				ks := repo.(store.BotKnowledgeExtractionStore)
				record, err := ks.EnqueueBotKnowledgeExtraction(ctx, input)
				if err != nil {
					t.Fatal("enqueue", err)
				}
				l, err := ks.ClaimBotKnowledgeExtraction(ctx, input.Source, "retention-http", time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				begun, _, err := ks.BeginBotKnowledgeExtraction(ctx, l, record.Revision)
				if err != nil {
					t.Fatal(err)
				}
				decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "controlled committed lesson", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: path, Content: content, ExpectedDigest: expected}}}
				prepared, err := ks.TransitionBotKnowledgeExtraction(ctx, store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: begun.Revision, From: begun.State, To: store.BotKnowledgeExtractionPrepared, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)})
				if err != nil {
					t.Fatal(err)
				}
				if err = p.PublishCommitted(ctx, l, *prepared); err != nil {
					t.Fatal("publish", err)
				}
			}
			endpoint := skillPath(b, "/knowledge-retention")
			page := func() store.BotKnowledgeRetentionPage {
				return skillDecode[store.BotKnowledgeRetentionPage](t, f.request("GET", endpoint+"&limit=100", f.owner, "", 200))
			}
			availability := func(want string) {
				t.Helper()
				raw := f.request("GET", endpoint, f.owner, "", 200)
				v := skillDecode[struct {
					Availability botKnowledgeAvailability `json:"availability"`
				}](t, raw)
				if v.Availability.Status != want || v.Availability.EvaluatedAt.IsZero() {
					t.Fatalf("availability %s: %+v", want, v)
				}
				if strings.Contains(string(raw), "CORRUPT_SECRET") {
					t.Fatal("invalid bytes leaked")
				}
			}
			availability("empty")
			if v := page(); len(v.Metadata.Entries) != 0 || len(v.Retired) != 0 {
				t.Fatal("not empty")
			}
			teach("knowledge/old.md", "old factual lesson", "")
			teach("knowledge/new.md", "new factual lesson", "")
			availability("available")
			good := p.physical["knowledge/new.md"]
			corrupt := good
			corrupt.Summary = "CORRUPT_SECRET"
			p.physical[good.Path] = corrupt
			availability("degraded")
			delete(p.physical, good.Path)
			availability("degraded")
			p.physical[good.Path] = good
			p.recallError = errors.New("CORRUPT_SECRET storage address")
			availability("degraded")
			p.recallError = store.ErrBotForbidden
			f.request("GET", endpoint, f.owner, "", 403)
			p.recallError = nil
			availability("available")
			factoryBefore := f.base.BotFilesFactory
			f.base.BotFilesFactory = nil
			availability("unsupported")
			f.base.BotFilesFactory = factoryBefore
			audit := page()
			if len(audit.Retired) != 1 || len(audit.Metadata.Entries) != 1 || audit.Retired[0].Identity.Path != "knowledge/old.md" {
				t.Fatalf("retirement audit %+v", audit)
			}
			q := store.BotKnowledgeRetirementRestore{JournalID: audit.Retired[0].JournalID, Identity: audit.Retired[0].Identity, ExpectedPolicyRevision: audit.Metadata.Revision, Reason: "owner reviewed historical lesson", Confirmed: true}
			post := func(actor string, q store.BotKnowledgeRetirementRestore, status int) []byte {
				raw, _ := json.Marshal(q)
				return f.request("POST", skillPath(b, "/knowledge-retention/restore"), actor, string(raw), status)
			}
			before := store.BotKnowledgeDigest(audit)
			calls := p.calls
			cancelled := q
			cancelled.Confirmed = false
			post(f.owner, cancelled, 400)
			stale := q
			stale.ExpectedPolicyRevision++
			post(f.owner, stale, 409)
			if scope == store.BotScopeTeam {
				post(f.member, q, 403)
			}
			factory := f.base.BotFilesFactory
			f.base.BotFilesFactory = nil
			post(f.owner, q, 503)
			f.base.BotFilesFactory = factory
			if store.BotKnowledgeDigest(page()) != before || p.calls != calls {
				t.Fatal("cancel/stale/unsupported mutated state")
			}
			pending, err := repo.(store.BotKnowledgeExtractionPendingStore).ListPendingBotKnowledgeExtractions(c, b.ID, store.BotKnowledgeExtractionPendingQuery{Now: time.Now().Add(10 * time.Minute), WorkerID: "inspect", Page: store.BotPage{Limit: 100}})
			if err != nil || len(pending) != 0 {
				t.Fatal("unsupported queued restore", pending, err)
			}
			p.fail = true
			post(f.owner, q, 500)
			failed := p.last.Clone()
			if failed.State != store.BotKnowledgeExtractionPrepared || failed.Decision == nil {
				t.Fatal("failure lost prepared evidence", failed)
			}
			if store.BotKnowledgeDigest(page()) != before || p.physical[q.Identity.Path].Path != "" {
				t.Fatal("failure changed active state")
			}
			p.fail = false
			result := skillDecode[store.BotKnowledgeRestoreResult](t, post(f.owner, q, 200))
			if result.State != store.BotKnowledgeExtractionCommitted || result.ExtractionID != failed.ID {
				t.Fatal("retry did not reuse prepared restore", result)
			}
			restored := page()
			found := false
			for _, entry := range restored.Metadata.Entries {
				if entry.Identity.Path == q.Identity.Path {
					found = false
					for _, protection := range entry.Protection {
						if protection == store.BotKnowledgeProtectionPinned && entry.Identity.Digest == q.Identity.Digest {
							found = true
						}
					}
				}
			}
			if !found || p.physical[q.Identity.Path].Summary != "old factual lesson" || len(restored.Retired) < 2 {
				t.Fatal("restore/audit/protection lost", restored)
			}
			post(f.owner, q, 409)
			// A later committed lesson at the retired path must defeat the old reviewed request.
			teach(q.Identity.Path, "newer factual correction", q.Identity.Digest)
			newer := page()
			staleHead := q
			staleHead.ExpectedPolicyRevision = newer.Metadata.Revision
			post(f.owner, staleHead, 409)
			if p.physical[q.Identity.Path].Summary != "newer factual correction" {
				t.Fatal("stale review overwrote newer head")
			}
			// Reopen the scoped databases and verify the read-only retirement audit.
			stable := store.BotKnowledgeDigest(page())
			f.reopen()
			repo = f.repo(scope)
			p.repo = repo
			f.base.BotFilesFactory = factory
			if store.BotKnowledgeDigest(page()) != stable {
				t.Fatal("retirement audit lost on reopen")
			}
			if scope == store.BotScopeTeam {
				ods, _ := f.db.ForOrg(f.org.Slug)
				if err := ods.Teams().RemoveMember(c, f.member, f.team.ID); err != nil {
					t.Fatal(err)
				}
				f.request("GET", endpoint, f.member, "", 403)
				post(f.member, q, 403)
			}
		})
	}
}

type botBoundaryStore struct {
	store.BotStore
	calls int
}

func (s *botBoundaryStore) List(context.Context, store.BotPage) ([]store.Bot, error) {
	s.calls++
	return nil, errors.New("database secret detail must not escape")
}
func TestBotHTTPBoundary(t *testing.T) {
	actor := uuid.NewString()
	principal, err := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: actor, OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	authenticated := store.WithTenantContext(principal, &store.TenantContext{OrgSlug: "org", TeamSlug: "team", UserID: actor})
	for _, test := range []struct {
		name   string
		ctx    context.Context
		scope  string
		status int
	}{
		{"anonymous", context.Background(), "", 401},
		{"missing tenant", principal, "", 403},
		{"mismatched tenant", store.WithTenantContext(principal, &store.TenantContext{OrgSlug: "other", TeamSlug: "team", UserID: actor}), "", 403},
		{"missing personal", authenticated, "", 503},
		{"unknown scope", authenticated, "?scope=other", 400},
		{"sanitized error", authenticated, "?scope=team", 500},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := &botBoundaryStore{}
			c := store.WithServices(test.ctx, &store.Services{Bots: repo})
			r := httptest.NewRequest("GET", "/api/studio/bots"+test.scope, nil).WithContext(c)
			w := httptest.NewRecorder()
			BotListHandler(w, r)
			if w.Code != test.status {
				t.Fatalf("status %d want %d: %s", w.Code, test.status, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "secret") {
				t.Fatal("internal error leaked")
			}
			if test.status != 500 && repo.calls != 0 {
				t.Fatal("repository called before authorization")
			}
		})
	}
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"name":"`+strings.Repeat("x", 256<<10)+`"}`))
	w := httptest.NewRecorder()
	var q botCreateDTO
	if botDecodeRequest(w, r, &q) || w.Code != 400 {
		t.Fatal("oversized body accepted")
	}
}

func TestBotRunStateNotifierComposition(t *testing.T) {
	actor := uuid.NewString()
	ctx, err := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: actor, OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx = store.WithTenantContext(ctx, &store.TenantContext{UserID: actor, OrgSlug: "org", TeamSlug: "team"})
	var calls []string
	ctx = store.WithBotRunStateNotifier(ctx, func(context.Context, store.BotRunState) { calls = append(calls, "existing") })
	ctx = store.WithServices(ctx, &store.Services{PersonalBots: &botBoundaryStore{}, BotRunStateNotify: func(context.Context, store.BotRunState) { calls = append(calls, "worker") }})
	r := httptest.NewRequest(http.MethodGet, "/api/studio/bots", nil).WithContext(ctx)
	for i := 0; i < 2; i++ {
		if _, _, ok := botRequestStore(httptest.NewRecorder(), r); !ok {
			t.Fatal("authorized request failed")
		}
	}
	store.BotRunStateNotifierFromContext(r.Context())(r.Context(), store.BotRunState{})
	if strings.Join(calls, ",") != "existing,worker" {
		t.Fatalf("repeated lookup duplicated or replaced notifier: %v", calls)
	}
	store.BotRunStateNotifierFromContext(ctx)(ctx, store.BotRunState{})
	if strings.Join(calls, ",") != "existing,worker,existing" {
		t.Fatal("request composition mutated parent context")
	}
}

// TestBotStorageHTTPAcceptance (formerly TestBotDraftHTTPAcceptance) uses real
// HTTP, production routes/middleware and scoped SQLite repositories.
// Authentication is a controlled fixture; no worker or LLM is installed.
func TestBotStorageHTTPAcceptance(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir}
	base, db, err := entstore.NewPlatformServices(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	// Private staging is explicit and test-owned; keep its bytes across API/SQL reopen.
	privateFiles := botfiles.NewMemory(t, nil)
	if err := privateFiles.Install(db); err != nil {
		t.Fatal(err)
	}
	org := &store.Organization{ID: uuid.NewString(), Slug: "bot-http", Name: "Bot HTTP", Status: "active"}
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
	team := &store.Team{ID: uuid.NewString(), Slug: "team-a", Name: "Team A", SchemaName: "team_team-a"}
	if err := ods.Teams().CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	owner, member := uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, member} {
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
	memoryContext, err := execution.WithPrincipal(ctx, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	memoryContext = store.WithTenantContext(memoryContext, &store.TenantContext{OrgSlug: org.Slug, TeamSlug: team.Slug, UserID: owner})
	botMemory := func(id store.BotID, scope store.BotScope) *store.BotMemoryService {
		t.Helper()
		repo, generic := ods.ForUser(owner).Bots(), ods.ForUser(owner).Memories()
		if scope == store.BotScopeTeam {
			repo, generic = ods.ForTeam(team.Slug).Bots(), ods.ForTeam(team.Slug).Memories()
		}
		memory, err := store.NewBotMemoryService(repo, generic, id, scope)
		if err != nil {
			t.Fatal(err)
		}
		return memory
	}
	registryStore, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := sandbox.NewSessionRegistryFromStore(registryStore)
	start := func() *httptest.Server {
		router := mux.NewRouter()
		RegisterRoutes(router, base, db, entstore.TenantMiddleware(db))
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get("X-Test-Actor")
			c := r.Context()
			if id != "" {
				var err error
				c, err = execution.WithPrincipal(c, execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: id, OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true})
				if err != nil {
					http.Error(w, "bad fixture", 500)
					return
				}
				c = context.WithValue(c, platformUserKey{}, &PlatformUser{ID: id, OrgSlug: org.Slug, TeamSlug: team.Slug, Role: "member"})
				c = store.WithTenantContext(c, &store.TenantContext{OrgSlug: org.Slug, TeamSlug: team.Slug, UserID: id})
			}
			router.ServeHTTP(w, withSandboxRegistry(r.WithContext(c), registry))
		}))
	}
	server := start()
	defer func() { server.Close() }()
	request := func(method, path, actor, body string, status int) []byte {
		t.Helper()
		q, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if actor != "" {
			q.Header.Set("X-Test-Actor", actor)
		}
		q.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(q)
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
	root := "/api/studio/bots"
	request("POST", root, "", `broken`, 401)
	for _, body := range []string{`{"name":"Unsafe","owner_id":"forged"}`, `{"name":"Unsafe","definition":{"charter":"Watch","autonomy":{"can_publish":true}}}`, `{} {}`, `null`} {
		request("POST", root, owner, body, 400)
	}
	body := `{"name":"Private watcher","idempotency_key":"private","definition":{"charter":"Observe public changes"}}`
	var b store.Bot
	if err := json.Unmarshal(request("POST", root, owner, body, 201), &b); err != nil {
		t.Fatal(err)
	}
	if b.Status != store.BotActive || b.Scope != store.BotScopePersonal || b.OwnerID.String() != owner {
		t.Fatalf("unsafe draft: %+v", b)
	}
	var retry store.Bot
	_ = json.Unmarshal(request("POST", root, owner, body, 201), &retry)
	if retry.ID != b.ID {
		t.Fatal("duplicate create")
	}
	path := root + "/" + b.ID.String()
	request("GET", path, owner, "", 200)
	for _, suffix := range []string{"/snapshot", "/read"} {
		request("GET", path+suffix, "", "", 401)
		request("GET", path+suffix, owner, "", 200)
		request("GET", path+suffix, member, "", 404)
		request("GET", path+suffix+"?scope=team", owner, "", 404)
	}

	request("GET", path, member, "", 404)
	request("GET", path+"?scope=team", owner, "", 404)
	request("GET", root+"?scope=unknown", owner, "", 400)
	request("GET", root+"?limit=201", owner, "", 400)
	request("GET", root+"?scope=personal&scope=team", owner, "", 400)
	request("GET", root+"/bad-id", owner, "", 400)
	request("POST", path+"/versions", owner, `{"expected_revision":1,"change_reason":"Correct source","definition":{"charter":"Observe official sources only"}}`, 200)
	request("POST", path+"/versions", owner, `{"expected_revision":1,"change_reason":"Stale edit","definition":{"charter":"Old text"}}`, 409)
	var v store.BotVersion
	_ = json.Unmarshal(request("GET", path+"/versions/1", owner, "", 200), &v)
	if v.Charter != "Observe public changes" || v.Autonomy.CanPublish || len(v.Triggers) != 0 {
		t.Fatalf("history or authority changed: %+v", v)
	}
	sharedBody := `{"name":"Team watcher","idempotency_key":"team","definition":{"charter":"Observe team sources"}}`
	seedTeam := func(name, charter, key string) store.Bot {
		t.Helper()
		v, e := store.NewBotVersionForCreation(memoryContext, uuid.MustParse(owner))
		if e != nil {
			t.Fatal(e)
		}
		v.Charter = charter
		b, e := ods.ForTeam(team.Slug).Bots().Create(memoryContext, store.BotCreateRequest{Name: name, OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: key})
		if e != nil {
			t.Fatal(e)
		}
		return *b
	}
	request("POST", root+"?scope=team", owner, sharedBody, 403)
	shared := seedTeam("Team watcher", "Observe team sources", "team")
	sharedPath := root + "/" + shared.ID.String()
	var ownerSnapshot, memberSnapshot store.BotSnapshot
	_ = json.Unmarshal(request("GET", sharedPath+"/snapshot?scope=team", owner, "", 200), &ownerSnapshot)
	request("POST", sharedPath+"/read?scope=team", owner, fmt.Sprintf(`{"sequence":%d}`, ownerSnapshot.LatestSequence), 204)
	_ = json.Unmarshal(request("GET", sharedPath+"/snapshot?scope=team", owner, "", 200), &ownerSnapshot)
	_ = json.Unmarshal(request("GET", sharedPath+"/snapshot?scope=team", member, "", 200), &memberSnapshot)
	if ownerSnapshot.UnreadCount != 0 || memberSnapshot.ReadCursor.Sequence != 0 || memberSnapshot.UnreadCount != memberSnapshot.LatestSequence || memberSnapshot.ReadCursor.ViewerID.String() != member {
		t.Fatalf("viewer snapshot mismatch: owner=%+v member=%+v", ownerSnapshot, memberSnapshot)
	}
	request("GET", sharedPath+"/read?scope=team", member, "", 200)

	artifactPath := "/reports/shared-bot.md"
	sharedSession := ods.ForTeam(team.Slug).Sessions()
	for _, event := range []*adksession.Event{
		{ID: uuid.NewString(), Author: "assistant", Timestamp: time.Now().UTC(), LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "bot-report", Name: "write_file", Args: map[string]any{"path": artifactPath, "content": "# Retained Bot report\nVerified source."}}}}}}},
		{ID: uuid.NewString(), Author: "assistant", Timestamp: time.Now().UTC(), LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "bot-report", Name: "write_file", Response: map[string]any{"success": true}}}}}}},
	} {
		if err := sharedSession.AppendFleetEvent(ctx, shared.HomeSessionID.String(), event); err != nil {
			t.Fatal(err)
		}
	}
	if err := registry.PutSession(&store.SandboxSession{SessionID: shared.HomeSessionID.String(), ChatSessionID: shared.HomeSessionID.String(), CreatedBy: owner, Backend: "docker", State: store.SandboxSessionStateEvicted}); err != nil {
		t.Fatal(err)
	}
	artifactQuery := "?session=" + shared.HomeSessionID.String() + "&path=" + url.QueryEscape(artifactPath)
	// A write_file transcript is not a published file receipt. Home reads must
	// not reconstruct deliverables from those bytes after compute eviction.
	for _, endpoint := range []string{"/api/studio/artifacts", "/api/studio/artifacts/content"} {
		request("GET", endpoint+artifactQuery, member, "", 404)
	}
	files := &fileDeliveryFiles{data: map[string][]byte{"reports/shared-bot.md": []byte("# Retained Bot report\nVerified source.")}}
	base.BotFilesFactory = func(_ context.Context, _ *store.Services, scope store.BotScope) (store.BotFiles, error) {
		if scope != store.BotScopeTeam {
			return nil, store.ErrBotForbidden
		}
		return files, nil
	}
	data := request("GET", sharedPath+"/files/download?scope=team&path=reports/shared-bot.md", member, "", 200)
	if string(data) != "# Retained Bot report\nVerified source." {
		t.Fatalf("artifact content: %s", data)
	}
	request("GET", "/api/studio/artifacts/pdf"+artifactQuery, member, "", 503)
	request("GET", sharedPath+"?scope=team", member, "", 200)
	request("GET", "/api/studio/sessions/"+shared.HomeSessionID.String(), member, "", 200)
	request("GET", "/api/studio/sessions/"+b.HomeSessionID.String(), member, "", 404)
	// Bot home model routes are a narrow configuration adapter.
	for _, home := range []store.Bot{b, shared} {
		modelPath := "/api/studio/sessions/" + home.HomeSessionID.String()
		request("GET", modelPath+"/model-status", owner, "", 200)
		request("PATCH", modelPath+"/model", owner, `{"provider":"controlled","model":"home-model"}`, 200)
		var status SessionModelStatusResponse
		_ = json.Unmarshal(request("GET", modelPath+"/model-status", owner, "", 200), &status)
		if status.PinnedProvider != "controlled" || status.PinnedModel != "home-model" {
			t.Fatalf("home pin lost: %+v", status)
		}
		request("GET", modelPath+"/model-status?scope="+string(home.Scope), owner, "", 200)
		wrongScope := "team"
		if home.Scope == store.BotScopeTeam {
			wrongScope = "personal"
		}
		request("GET", modelPath+"/model-status?scope="+wrongScope, owner, "", 404)
		request("PATCH", modelPath+"/model?scope="+wrongScope, owner, `{}`, 404)
		request("PATCH", modelPath+"/model", owner, `{"provider":"controlled"}`, 400)
		// Reopen the HTTP surface, then read the durable pin again.
		server.Close()
		server = start()
		if err := json.Unmarshal(request("GET", modelPath+"/model-status", owner, "", 200), &status); err != nil || status.PinnedProvider != "controlled" || status.PinnedModel != "home-model" || status.EffectiveModel != "home-model" {
			t.Fatalf("reloaded home pin: %+v %v", status, err)
		}
		if home.Scope == store.BotScopeTeam {
			if err := ods.Teams().SetRole(ctx, member, team.ID, "admin"); err != nil {
				t.Fatal(err)
			}
			request("PATCH", modelPath+"/model", member, `{"provider":"controlled","model":"home-model"}`, 200)
			if err := ods.Teams().SetRole(ctx, member, team.ID, "viewer"); err != nil {
				t.Fatal(err)
			}
			request("GET", modelPath+"/model-status", member, "", 200)
			request("PATCH", modelPath+"/model", member, `{}`, 404)
			if err := ods.Teams().SetRole(ctx, member, team.ID, "member"); err != nil {
				t.Fatal(err)
			}
		}
		request("PATCH", modelPath+"/model", member, `{}`, 404)
		if home.Scope == store.BotScopeTeam {
			request("GET", modelPath+"/model-status", member, "", 200)
		} else {
			request("GET", modelPath+"/model-status", member, "", 404)
		}
	}
	// History access does not grant generic Chat execution authority.
	for _, sessionID := range []string{shared.HomeSessionID.String(), b.HomeSessionID.String()} {
		for _, actor := range []string{owner, member} {
			for _, suffix := range []string{"stream", "status"} {
				request("GET", "/api/studio/sessions/"+sessionID+"/"+suffix, actor, "", 404)
			}
			request("POST", "/api/studio/sessions/"+sessionID+"/stop", actor, `{}`, 404)
		}
	}
	// Generic delete preserves its existing idempotent 204 for inaccessible
	// sessions, but must not delete or clean up the Bot conversation.
	request("DELETE", "/api/studio/sessions/"+shared.HomeSessionID.String(), owner, "", 204)
	request("GET", "/api/studio/sessions/"+shared.HomeSessionID.String(), member, "", 200)
	// Exercise goals in both scopes through the same HTTP/store path.
	var persistedGoal store.BotGoal
	var correctionBody string
	var reconciliationRetries []struct{ path, scope, memoryID, sessionID string }
	for _, tc := range []struct{ path, scope string }{{path, ""}, {sharedPath, "?scope=team"}} {
		goalsPath := tc.path + "/goals"
		request("POST", goalsPath+tc.scope, "", `{}`, 401)
		request("POST", goalsPath+tc.scope, owner, `{"title":"Receive replacement","completion_criteria":"Arrived and works","status":"completed"}`, 400)
		var g store.BotGoal
		if err := json.Unmarshal(request("POST", goalsPath+tc.scope, owner, `{"title":"Receive replacement","completion_criteria":"Arrived and works"}`, 201), &g); err != nil {
			t.Fatal(err)
		}
		goalPath := goalsPath + "/" + g.ID.String()
		request("PUT", goalPath+tc.scope, owner, `{"expected_revision":1,"title":"Receive correct replacement","completion_criteria":"Arrived and works"}`, 200)
		request("PUT", goalPath+tc.scope, owner, `{"expected_revision":1,"title":"Stale","completion_criteria":"Received"}`, 409)
		request("POST", goalPath+"/complete"+tc.scope, owner, `{"expected_revision":2}`, 400)
		evidence := fmt.Sprintf(`{"summary":"Owner confirms arrival and operation","source":"owner-review","observed_at":%q}`, time.Now().UTC().Format(time.RFC3339Nano))
		itemPath := goalPath + "/tracked-items/" + uuid.NewString()
		request("PUT", itemPath+tc.scope, owner, `{"expected_goal_revision":2,"title":"Verify operation","status":"open"}`, 204)
		request("PUT", itemPath+tc.scope, owner, `{"expected_goal_revision":2,"title":"Stale","status":"open"}`, 409)
		completion := `{"expected_revision":3,"evidence":` + evidence + `}`
		request("POST", goalPath+"/complete"+tc.scope, owner, completion, 409)
		request("PUT", itemPath+tc.scope, owner, `{"expected_goal_revision":3,"title":"Verify operation","status":"completed"}`, 400)
		request("PUT", itemPath+tc.scope, owner, `{"expected_goal_revision":3,"title":"Verify operation","status":"completed","evidence":[`+evidence+`]}`, 204)
		var tracked struct {
			Items []store.BotTrackedItem `json:"items"`
		}
		if err := json.Unmarshal(request("GET", goalPath+"/tracked-items"+tc.scope, owner, "", 200), &tracked); err != nil {
			t.Fatal(err)
		}
		if len(tracked.Items) != 1 || tracked.Items[0].Status != store.BotTrackedCompleted || len(tracked.Items[0].Evidence) != 1 || tracked.Items[0].Evidence[0].ActorID.String() != owner {
			t.Fatalf("tracked evidence: %+v", tracked)
		}
		completion = `{"expected_revision":4,"evidence":` + evidence + `}`
		if err := json.Unmarshal(request("POST", goalPath+"/complete"+tc.scope, owner, completion, 200), &g); err != nil {
			t.Fatal(err)
		}
		if g.Status != store.BotGoalCompleted || len(g.Evidence) != 1 || g.Evidence[0].ActorID.String() != owner || g.Evidence[0].Kind != store.BotEvidenceOwnerConfirmation {
			t.Fatalf("completion attribution: %+v", g)
		}
		request("PUT", goalPath+tc.scope, owner, `{"expected_revision":5,"title":"Reopen silently","completion_criteria":"More work"}`, 403)
		request("POST", goalPath+"/complete"+tc.scope, owner, `{"expected_revision":3,"evidence":{"actor_id":"forged"}}`, 400)
		request("GET", goalsPath+tc.scope, owner, "", 200)
		var current store.Bot
		if err := json.Unmarshal(request("GET", tc.path+tc.scope, owner, "", 200), &current); err != nil {
			t.Fatal(err)
		}
		memories := botMemory(current.ID, current.Scope)
		if err := memories.Add(memoryContext, store.MemoryEntry{Content: "Thursday", Category: "delivery", SessionID: current.HomeSessionID.String(), CreatedBy: owner}); err != nil {
			t.Fatal(err)
		}
		rows, err := memories.ListBySession(memoryContext, current.HomeSessionID.String())
		if err != nil || len(rows) != 1 {
			t.Fatalf("seed memory: %+v %v", rows, err)
		}
		memoryID, correctionID := rows[0].ID, uuid.NewString()
		correction := fmt.Sprintf(`{"id":%q,"expected_revision":%d,"superseded_source":%q,"replacement":"Friday, not Thursday","goal_ids":[%q],"evidence":%s}`, correctionID, current.Revision, "memory:"+memoryID, g.ID, evidence)
		request("POST", tc.path+"/corrections"+tc.scope, owner, correction, 202)
		request("POST", tc.path+"/corrections"+tc.scope, owner, correction, 202)
		request("POST", tc.path+"/corrections"+tc.scope, owner, strings.Replace(correction, "Friday, not Thursday", "Changed retry", 1), 409)
		reconcilePath := tc.path + "/corrections/" + correctionID + "/reconcile"
		request("POST", reconcilePath+tc.scope, "", "", 401)
		denial := 404
		if tc.scope != "" {
			denial = 403
		}
		request("POST", reconcilePath+tc.scope, member, "", denial)
		for _, field := range []string{"replacement", "actor_id", "superseded_source", "memory_id"} {
			request("POST", reconcilePath+tc.scope, owner, fmt.Sprintf(`{%q:"forged"}`, field), 400)
		}
		request("POST", tc.path+"/corrections/"+uuid.NewString()+"/reconcile"+tc.scope, owner, "", 404)
		pending, err := memories.Get(memoryContext, memoryID)
		if err != nil || pending.Snippet != "Thursday" {
			t.Fatalf("intent or denied request changed memory: %+v %v", pending, err)
		}
		// An existing same-scope Bot cannot reconcile another Bot's intent.
		var foreign store.Bot
		if tc.scope != "" {
			foreign = seedTeam("Other correction owner", "Separate memory", "foreign-correction")
		} else if err := json.Unmarshal(request("POST", root+tc.scope, owner, `{"name":"Other correction owner","idempotency_key":"foreign-correction","definition":{"charter":"Separate memory"}}`, 201), &foreign); err != nil {
			t.Fatal(err)
		}
		request("POST", root+"/"+foreign.ID.String()+"/corrections/"+correctionID+"/reconcile"+tc.scope, owner, "", 404)
		foreignCorrectionID := uuid.NewString()
		foreignCorrection := fmt.Sprintf(`{"id":%q,"expected_revision":%d,"superseded_source":%q,"replacement":"Unauthorized overwrite","evidence":%s}`, foreignCorrectionID, foreign.Revision, "memory:"+memoryID, evidence)
		foreignPath := root + "/" + foreign.ID.String()
		request("POST", foreignPath+"/corrections"+tc.scope, owner, foreignCorrection, 202)
		// A recorded intent cannot authorize changing memory attributed to another Bot.
		request("POST", foreignPath+"/corrections/"+foreignCorrectionID+"/reconcile"+tc.scope, owner, "", 403)
		request("POST", foreignPath+"/corrections"+tc.scope, owner, foreignCorrection, 202)
		pending, err = memories.Get(memoryContext, memoryID)
		if err != nil || pending.Snippet != "Thursday" {
			t.Fatalf("foreign intent changed memory: %+v %v", pending, err)
		}
		for range 2 {
			var receipt struct {
				ID            uuid.UUID `json:"id"`
				MemoryApplied bool      `json:"memory_applied"`
			}
			if err := json.Unmarshal(request("POST", reconcilePath+tc.scope, owner, "", 200), &receipt); err != nil || receipt.ID.String() != correctionID || !receipt.MemoryApplied {
				t.Fatalf("receipt: %+v %v", receipt, err)
			}
		}
		original, err := memories.Get(memoryContext, memoryID)
		if err != nil || original == nil || original.Snippet != "Thursday" || original.Attribution == nil || original.Attribution.SupersededBy != "superseded:correction:"+correctionID {
			t.Fatalf("correction did not preserve and supersede source: %+v %v", original, err)
		}
		replacementID := uuid.NewSHA1(uuid.MustParse(correctionID), []byte("memory")).String()
		applied, err := memories.Get(memoryContext, replacementID)
		if err != nil || applied == nil || applied.Snippet != "Friday, not Thursday" || applied.SessionID != current.HomeSessionID.String() || applied.Category != "delivery" || applied.Attribution == nil || applied.Attribution.Status != store.MemoryKnowledgeVerified || applied.Attribution.Source != "correction:"+correctionID {
			t.Fatalf("corrected memory: %+v %v", applied, err)
		}
		results, err := memories.Search(memoryContext, "Friday", 10, 0)
		if err != nil || len(results) != 1 || results[0].ID != replacementID || results[0].Snippet != applied.Snippet {
			t.Fatalf("corrected retrieval: %+v %v", results, err)
		}
		// A newer observed fact needs its own correction, not an in-place edit
		// that would carry the Friday evidence onto unobserved Saturday text.
		if err := json.Unmarshal(request("GET", tc.path+tc.scope, owner, "", 200), &current); err != nil {
			t.Fatal(err)
		}
		newerCorrectionID := uuid.New()
		newerCorrection := fmt.Sprintf(`{"id":%q,"expected_revision":%d,"superseded_source":%q,"replacement":"Saturday","evidence":%s}`, newerCorrectionID, current.Revision, "memory:"+replacementID, evidence)
		request("POST", tc.path+"/corrections"+tc.scope, owner, newerCorrection, 202)
		request("POST", tc.path+"/corrections/"+newerCorrectionID.String()+"/reconcile"+tc.scope, owner, "", 200)
		request("POST", reconcilePath+tc.scope, owner, "", 200)
		newerID := uuid.NewSHA1(newerCorrectionID, []byte("memory")).String()
		newer, err := memories.Get(memoryContext, newerID)
		if err != nil || newer == nil || newer.Snippet != "Saturday" {
			t.Fatalf("retry overwrote newer memory: %+v %v", newer, err)
		}
		reconciliationRetries = append(reconciliationRetries, struct{ path, scope, memoryID, sessionID string }{reconcilePath, tc.scope, newerID, current.HomeSessionID.String()})
		var events struct {
			Activity []store.BotActivity `json:"activity"`
		}
		if err := json.Unmarshal(request("GET", tc.path+"/activity"+tc.scope, owner, "", 200), &events); err != nil {
			t.Fatal(err)
		}
		count, appliedCount := 0, 0
		for i, a := range events.Activity {
			if a.Sequence != int64(i+1) {
				t.Fatal("activity order")
			}
			var payload struct {
				Intent        store.BotOutboxKind `json:"intent"`
				MemoryApplied bool                `json:"memory_applied"`
			}
			if err := json.Unmarshal(a.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.MemoryApplied {
				appliedCount++
			}
			if payload.Intent == store.BotOutboxReconcile {
				count++
			}
		}
		if appliedCount != 2 {
			t.Fatalf("expected exactly one applied receipt per correction: %d", appliedCount)
		}
		if count != 2 {
			t.Fatalf("expected exactly one reconciliation intent per correction: %d", count)
		}
		separator := "?"
		if tc.scope != "" {
			separator = "&"
		}
		cursor := events.Activity[len(events.Activity)-1].Sequence
		var replay struct {
			Activity []store.BotActivity `json:"activity"`
		}
		if err := json.Unmarshal(request("GET", fmt.Sprintf("%s/activity%s%safter=%d", tc.path, tc.scope, separator, cursor), owner, "", 200), &replay); err != nil {
			t.Fatal(err)
		}
		if len(replay.Activity) != 0 {
			t.Fatal("activity cursor replayed old events")
		}
		futureEvidence := fmt.Sprintf(`{"summary":"Future claim","source":"owner-review","observed_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))
		futureCorrection := fmt.Sprintf(`{"id":%q,"expected_revision":%d,"superseded_source":"memory:date","replacement":"Future","evidence":%s}`, uuid.NewString(), current.Revision+1, futureEvidence)
		request("POST", tc.path+"/corrections"+tc.scope, owner, futureCorrection, 400)
		if tc.scope == "" {
			persistedGoal = g
			correctionBody = correction
		} else {
			request("GET", goalsPath+tc.scope, member, "", 200)
			request("POST", goalsPath+tc.scope, member, `{"title":"Unauthorized","completion_criteria":"Done"}`, 403)
			request("POST", tc.path+"/corrections"+tc.scope, member, correction, 403)
			// An existing goal belonging to another Bot is not writable here.
			request("PUT", goalsPath+"/"+persistedGoal.ID.String()+tc.scope, owner, `{"expected_revision":3,"title":"Foreign","completion_criteria":"Done"}`, 404)
		}
	}
	request("GET", path+"/goals", member, "", 404)
	request("GET", path+"/activity?after=-1", owner, "", 400)
	request("GET", path+"/activity?limit=201", owner, "", 400)
	request("POST", path+"/goals/bad/complete", owner, `{}`, 400)
	lifecyclePaths := []string{}
	// Lifecycle operations on separate Active Bots must preserve CAS and safe restore.
	for _, scope := range []string{"", "?scope=team"} {
		var lifecycle store.Bot
		decodeBot := func(data []byte) {
			t.Helper()
			lifecycle = store.Bot{}
			if err := json.Unmarshal(data, &lifecycle); err != nil {
				t.Fatal(err)
			}
		}
		if scope != "" {
			lifecycle = seedTeam("Lifecycle", "Observe", "lifecycle")
		} else {
			decodeBot(request("POST", root+scope, owner, `{"name":"Lifecycle","idempotency_key":"lifecycle","definition":{"charter":"Observe"}}`, 201))
		}
		lp := root + "/" + lifecycle.ID.String()
		lifecyclePaths = append(lifecyclePaths, lp+scope)
		request("POST", lp+"/read"+scope, owner, `{}`, 400)
		request("POST", lp+"/restore"+scope, "", `broken`, 401)
		request("POST", lp+"/pause"+scope, owner, `{"expected_revision":99,"reason":"Stale pause"}`, 409)
		request("POST", lp+"/stop"+scope, owner, `{"expected_revision":99,"reason":"Stale stop"}`, 409)
		request("DELETE", lp+scope, owner, `{"expected_revision":1,"reason":"Delete","actor_id":"forged"}`, 400)
		request("DELETE", lp+scope, owner, `{"expected_revision":1,"reason":"Delete","now":"2099-01-01T00:00:00Z"}`, 400)
		request("DELETE", lp+scope, member, `{"expected_revision":1,"reason":"Not mine"}`, map[bool]int{true: 403, false: 404}[scope != ""])
		decodeBot(request("DELETE", lp+scope, owner, `{"expected_revision":1,"reason":"Retire"}`, 200))
		if lifecycle.Status != store.BotDeleted || lifecycle.DeletedAt == nil || lifecycle.RestoreUntil == nil || lifecycle.RestoreUntil.Sub(*lifecycle.DeletedAt) != store.BotRetention {
			t.Fatalf("retention: %+v", lifecycle)
		}
		request("DELETE", lp+scope, owner, `{"expected_revision":1,"reason":"Stale retry"}`, 409)
		request("POST", lp+"/goals"+scope, owner, `{"title":"New work","completion_criteria":"Done"}`, 403)
		request("POST", lp+"/restore"+scope, owner, `{"expected_revision":1,"reason":"Stale restore"}`, 409)
		decodeBot(request("POST", lp+"/restore"+scope, owner, `{"expected_revision":2,"reason":"Restore retained Bot"}`, 200))
		if lifecycle.Status != store.BotPaused || lifecycle.RestoreUntil != nil || lifecycle.DeletedAt != nil {
			t.Fatalf("restore activated: %+v", lifecycle)
		}
		request("POST", lp+"/read"+scope, owner, `{"sequence":999999}`, 400)
		request("POST", lp+"/read"+scope, owner, `{"sequence":1,"viewer_id":"forged"}`, 400)
		request("POST", lp+"/read"+scope, owner, `{"sequence":1}`, 204)
		request("POST", lp+"/read"+scope, owner, `{"sequence":1}`, 204)
		request("POST", lp+"/read"+scope, owner, `{"sequence":0}`, 204)
		decodeBot(request("GET", lp+scope, owner, "", 200))
		if lifecycle.Revision != 4 {
			t.Fatalf("read retries changed revision: %+v", lifecycle)
		}
		decodeBot(request("POST", lp+"/stop"+scope, owner, `{"expected_revision":4,"reason":"Stop restored Bot"}`, 200))
		if lifecycle.Status != store.BotStopped {
			t.Fatalf("stop: %+v", lifecycle)
		}
	}
	request("GET", path+"/activity?after=-1", owner, "", 400)
	request("POST", sharedPath+"/versions?scope=team", member, `{"expected_revision":1,"change_reason":"Unauthorized","definition":{"charter":"Change"}}`, 403)
	templateRoot := root + "/templates"
	request("GET", templateRoot, owner, "", 400)
	request("GET", templateRoot+"?scope=team", owner, "", 200)
	definition := `{"schema_version":1,"name":"Reviewed watcher","charter":"Observe public information only","language":"en","suggested_goals":[{"title":"Find change","completion_criteria":"Owner confirms"}],"suggested_schedules":[{"cron":"0 9 * * *","timezone":"UTC","instructions":"Check source"}]}`
	publish := `{"expected_revision":0,"reviewed_for_team":true,"definition":` + definition + `}`
	request("POST", templateRoot+"?scope=team", owner, publish, 403)
	if err := ods.Teams().SetRole(ctx, owner, team.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	request("POST", templateRoot+"?scope=team", owner, strings.Replace(publish, `"reviewed_for_team":true`, `"reviewed_for_team":false`, 1), 400)
	request("POST", templateRoot+"?scope=team", owner, strings.Replace(publish, `"language":"en"`, `"credentials":{"token":"not-accepted"}`, 1), 400)
	var template store.BotTemplate
	if err := json.Unmarshal(request("POST", templateRoot+"?scope=team", owner, publish, 201), &template); err != nil {
		t.Fatal(err)
	}
	tp := templateRoot + "/" + template.ID.String()
	request("GET", tp+"?scope=team", member, "", 200)
	forkBody := `{"template_revision":1,"name":"My private watcher","idempotency_key":"fork-1"}`
	var fork, again store.Bot
	if err := json.Unmarshal(request("POST", tp+"/fork?scope=team", member, forkBody, 201), &fork); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(request("POST", tp+"/fork?scope=team", member, forkBody, 201), &again); err != nil {
		t.Fatal(err)
	}
	if fork.ID != again.ID || fork.Scope != store.BotScopePersonal || fork.Status != store.BotActive || fork.OwnerID.String() != member {
		t.Fatalf("unsafe fork: %+v %+v", fork, again)
	}
	forkPath := root + "/" + fork.ID.String()
	var fv store.BotVersion
	if err := json.Unmarshal(request("GET", forkPath+"/versions/1", member, "", 200), &fv); err != nil {
		t.Fatal(err)
	}
	if fv.Autonomy.Level != execution.AutonomySupervised || fv.Autonomy.CanContactPeople || fv.Autonomy.CanPublish || fv.Autonomy.MaxSpendPerRunMinor != 0 || len(fv.Delivery.Bindings) != 0 || len(fv.Triggers) != 1 || fv.Triggers[0].Enabled || fv.Triggers[0].ScheduleID != nil || fv.Triggers[0].CredentialRef != "" {
		t.Fatalf("fork authority: %+v", fv)
	}
	request("GET", forkPath, owner, "", 404)
	request("POST", tp+"/fork?scope=team", member, strings.Replace(forkBody, `"template_revision":1`, `"template_revision":9`, 1), 409)
	request("POST", templateRoot+"?scope=team", owner, strings.Replace(publish, `"expected_revision":0`, `"expected_revision":1`, 1), 200)
	request("POST", templateRoot+"?scope=team", owner, strings.Replace(publish, `"expected_revision":0`, `"expected_revision":1`, 1), 409)
	request("POST", tp+"/fork?scope=team", member, forkBody, 409)
	if err := ods.Teams().SetRole(ctx, owner, team.ID, "member"); err != nil {
		t.Fatal(err)
	}
	request("POST", templateRoot+"?scope=team", owner, publish, 403)
	if err := ods.Teams().RemoveMember(ctx, member, team.ID); err != nil {
		t.Fatal(err)
	}
	request("GET", sharedPath+"?scope=team", member, "", 403)
	request("GET", "/api/studio/sessions/"+shared.HomeSessionID.String(), member, "", 404)
	request("GET", tp+"?scope=team", member, "", 403)
	request("GET", "/api/studio/artifacts/content"+artifactQuery, member, "", 404)
	request("POST", tp+"/fork?scope=team", member, forkBody, 403)
	server.Close()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	base, db, err = entstore.NewPlatformServices(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := privateFiles.Install(db); err != nil {
		t.Fatal(err)
	}
	server = start()
	ods, err = db.ForOrg(org.Slug)
	if err != nil {
		t.Fatal(err)
	}
	for _, retry := range reconciliationRetries {
		request("POST", retry.path+retry.scope, owner, "", 200)
		memories := botMemory(b.ID, b.Scope)
		if retry.scope != "" {
			memories = botMemory(shared.ID, shared.Scope)
			request("POST", retry.path+retry.scope, member, "", 403)
		}
		row, err := memories.Get(memoryContext, retry.memoryID)
		if err != nil || row.Snippet != "Saturday" || row.SessionID != retry.sessionID {
			t.Fatalf("reopened receipt replay: %+v %v", row, err)
		}
	}
	request("GET", "/api/studio/artifacts/content"+artifactQuery, owner, "", 404)
	var restoredTemplate store.BotTemplate
	if err := json.Unmarshal(request("GET", tp+"?scope=team", owner, "", 200), &restoredTemplate); err != nil {
		t.Fatal(err)
	}
	if restoredTemplate.Revision != 2 || restoredTemplate.ID != template.ID {
		t.Fatalf("template reopen: %+v", restoredTemplate)
	}
	var restoredFork store.Bot
	if err := json.Unmarshal(request("GET", forkPath, member, "", 200), &restoredFork); err != nil {
		t.Fatal(err)
	}
	if restoredFork.Status != store.BotActive || restoredFork.Version != 1 {
		t.Fatalf("fork reopened active: %+v", restoredFork)
	}
	request("GET", forkPath+"/goals", member, "", 200)
	for _, lp := range lifecyclePaths {
		var restored store.Bot
		if err := json.Unmarshal(request("GET", lp, owner, "", 200), &restored); err != nil {
			t.Fatal(err)
		}
		if restored.Status != store.BotStopped || restored.Revision != 5 {
			t.Fatalf("lifecycle lost after reopen: %+v", restored)
		}
	}
	_ = json.Unmarshal(request("GET", path, owner, "", 200), &b)
	if b.Revision != 4 || b.Version != 2 || b.Status != store.BotActive {
		t.Fatalf("reopen: %+v", b)
	}
	_ = json.Unmarshal(request("GET", path+"/versions/2", owner, "", 200), &v)
	if v.Charter != "Observe official sources only" {
		t.Fatalf("lost edit: %+v", v)
	}
	request("POST", path+"/corrections", owner, correctionBody, 202)
	var restoredGoals struct {
		Goals []store.BotGoal `json:"goals"`
	}
	if err := json.Unmarshal(request("GET", path+"/goals", owner, "", 200), &restoredGoals); err != nil {
		t.Fatal(err)
	}
	if len(restoredGoals.Goals) != 1 || restoredGoals.Goals[0].ID != persistedGoal.ID || restoredGoals.Goals[0].Status != store.BotGoalCompleted {
		t.Fatalf("lost completion: %+v", restoredGoals)
	}
	request("GET", root, owner, "", 200)
}
