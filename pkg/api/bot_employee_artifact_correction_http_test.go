package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/SAP/astonish/internal/testutil/botfiles"
	"image"
	"image/color"
	"image/png"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

// Real HTTP admission/download + SQLite + production launcher, ChatRunner,
// immutable producer sink and exact inspection transport. Only auth/model/files
// infrastructure is controlled; this is not an alias of the helper predicates.
func TestEmployeeArtifactCorrectionHTTPAcceptance(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		for _, media := range []string{"text/plain", "image/png"} {
			t.Run(string(scope)+"/"+media, func(t *testing.T) { artifactCorrectionHTTP(t, scope, media) })
		}
	}
}

func artifactCorrectionHTTP(t *testing.T, scope store.BotScope, media string) {
	ctx := context.Background()
	dir := t.TempDir()
	_, db, err := entstore.NewPlatformServices(ctx, entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	botfiles.InstallForTest(t, db)
	defer db.Close()
	if err = db.InstallBotContentHomeBackend(synthesisHTTPBackend{files: &synthesisHTTPFiles{root: dir}}); err != nil {
		t.Fatal(err)
	}
	org := &store.Organization{ID: uuid.NewString(), Slug: "inspection", Name: "Inspection", Status: "active"}
	if err = db.Organizations().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err = db.ProvisionOrg(ctx, org.ID, org.Slug); err != nil {
		t.Fatal(err)
	}
	ods, err := db.ForOrg(org.Slug)
	if err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Slug: "team", Name: "Team", SchemaName: "team_team"}
	if err = ods.Teams().CreateTeam(ctx, team); err != nil {
		t.Fatal(err)
	}
	owner := uuid.NewString()
	if err = db.Users().Create(ctx, &store.User{ID: owner, Email: owner + "@example.test", DisplayName: "Owner", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err = db.Organizations().AddMember(ctx, owner, org.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err = ods.Teams().AddMember(ctx, &store.TeamMembership{UserID: owner, TeamID: team.ID, Role: "member"}); err != nil {
		t.Fatal(err)
	}
	principal := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true, Scopes: []string{"chat", "tool:execute"}}
	ctx, err = execution.WithPrincipal(ctx, principal)
	if err != nil {
		t.Fatal(err)
	}
	ctx = store.WithTenantContext(ctx, &store.TenantContext{UserID: owner, OrgSlug: org.Slug, TeamSlug: team.Slug})
	ctx, err = execution.WithAuthenticationEvidence(ctx, execution.AuthenticationEvidence{Method: principal.Authentication, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	services, err := launcher.BotChatServicesForOwner(ods, principal, scope)
	if err != nil {
		t.Fatal(err)
	}
	services.Platform, services.TenantRouter = db, db
	registry := execution.NewBotTurnAuthorizationRegistry(32)
	defer registry.Close()
	services.BotTurnRegistry = registry
	services.BotInteractiveReady = true
	ctx = store.WithServices(ctx, services)
	repo := services.Bots
	ss := services.Sessions
	if scope == store.BotScopePersonal {
		repo = services.PersonalBots
		ss = services.PersonalSessions
	}
	v, err := store.NewBotVersionForCreation(ctx, uuid.MustParse(owner))
	if err != nil {
		t.Fatal(err)
	}
	v.Charter = "Own the requested useful result. Inspect saved artifacts and correct concrete defects within current authority."
	b, err := repo.Create(ctx, store.BotCreateRequest{Name: "Inspection Employee", OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: "create"})
	if err != nil {
		t.Fatal(err)
	}
	home := store.BotHomeBinding{ID: uuid.New(), BotID: b.ID, Scope: scope, Backend: "controlled", StorageKey: "journey-home", Revision: 1}
	serviceCtx, e := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindService, ClientID: "registry", Authentication: execution.AuthMethod("internal"), Surface: execution.SurfaceCode, Actor: "registry", OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true, Scopes: []string{entstore.BotHomeRegistrationScope}})
	if e != nil {
		t.Fatal(e)
	}
	if e = entstore.RegisterBotHomeBinding(serviceCtx, repo, entstore.BotHomeRegistration{BotID: b.ID, ExpectedRevision: b.Revision, Home: home}, func(context.Context, entstore.BotHomeRegistration) error { return nil }); e != nil {
		t.Fatal(e)
	}
	b, err = repo.Get(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	files := &correctionFiles{root: dir, scope: store.BotContentScope{OrgID: org.Slug, TeamID: team.Slug, BotID: b.ID, OwnerID: owner}, snapshots: map[string][]byte{}}
	for name, body := range map[string]string{"SOUL.md": v.Persona.Soul, "IDENTITY.md": v.Persona.Identity, "USER.md": v.Persona.User, "CHARTER.md": v.Charter, "MEMORY.md": "# Memory\n"} {
		if _, err = files.Write(ctx, b.ID, store.BotFileWrite{Path: name, Body: strings.NewReader(body), SizeBytes: int64(len(body)), CreateOnly: true}); err != nil {
			t.Fatal(err)
		}
	}
	services.BotFilesFactory = func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) { return files, nil }
	manager := &launcher.BotHomeManager{Backend: synthesisHTTPBackend{files: &synthesisHTTPFiles{root: dir}}, Bots: repo, Scope: scope}
	manager.AuthorizeFileCommit = func(_ context.Context, _ store.BotHomeBinding, commit func() error) error { return commit() }
	if _, err = manager.PutContent(ctx, b.ID, store.BotContentEvidence, 4, strings.NewReader("seed"), 1, nil); err != nil {
		t.Fatal(err)
	}
	router := mux.NewRouter()
	router.HandleFunc("/bots/{botID}/messages", api.BotMessageHandler).Methods("POST")
	router.HandleFunc("/bots/{botID}/files/{artifactID}/download", api.BotFileDownloadHandler).Methods("GET")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r.WithContext(ctx)) }))
	defer server.Close()
	request := func(method, path, body string, status int) []byte {
		t.Helper()
		q, _ := http.NewRequest(method, server.URL+path+"?scope="+string(scope), strings.NewReader(body))
		q.Header.Set("Content-Type", "application/json")
		r, e := server.Client().Do(q)
		if e != nil {
			t.Fatal(e)
		}
		defer r.Body.Close()
		raw, _ := io.ReadAll(r.Body)
		if r.StatusCode != status {
			t.Fatalf("%s: %d: %s", path, r.StatusCode, raw)
		}
		return raw
	}
	var admitted store.BotMessageReceipt
	if err = json.Unmarshal(request("POST", "/bots/"+b.ID.String()+"/messages", fmt.Sprintf(`{"version":%d,"instructions":"Save a violet result, inspect it and correct any wrong color","idempotency_key":"inspect"}`, b.Version), 202), &admitted); err != nil {
		t.Fatal(err)
	}
	input, err := repo.(store.BotRuntimeStore).LoadRunInput(ctx, b.ID, admitted.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	identity := execution.BotRunIdentity{BotID: b.ID, RunID: input.Run.ID, Version: b.Version, ActorID: owner, OrgSlug: org.Slug, TeamSlug: team.Slug}
	workerCtx := execution.WithBotRunIdentity(ctx, identity)
	workerCtx, cancel := context.WithTimeout(workerCtx, 15*time.Second)
	defer cancel()
	lease, err := repo.ClaimRun(workerCtx, store.BotClaimRequest{BotID: b.ID, RunID: input.Run.ID, WorkerID: "inspection-http", ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	auth, err := registry.Authorizer(identity, *input.Run.CallerCeiling, func(c context.Context, p execution.Principal) (execution.Principal, error) { return p, c.Err() })
	if err != nil {
		t.Fatal(err)
	}
	input.Run.Lease, input.Run.Status = lease, store.RunRunning
	input.Work, err = repo.(store.BotWorkStore).LoadWork(workerCtx, lease)
	if err != nil {
		t.Fatal(err)
	}
	req := bot.RunRequest{Bot: *b, Version: input.Version, Run: input.Run, Principal: principal, Authorization: auth, Budget: &correctionBudget{}, Instructions: input.Instructions, Work: input.Work}
	defect, correct := []byte("Wrong color: green"), []byte("Requested color: violet")
	if media == "image/png" {
		defect = correctionRaster(t, color.RGBA{0, 255, 0, 255})
		correct = correctionRaster(t, color.RGBA{160, 32, 240, 255})
	}
	m := &correctionModel{t: t, media: media, defect: defect, correct: correct}
	var productions atomic.Int64
	pool := &interactiveHTTPPool{dir: files.root}
	pool.callOverride = func(name string, args map[string]interface{}) (json.RawMessage, error) {
		if name != "load_file" {
			return nil, fmt.Errorf("unexpected pinned node call %s", name)
		}
		n := productions.Add(1)
		data := defect
		if n == 2 {
			data = correct
		}
		if n > 2 {
			return nil, store.ErrBotConflict
		}
		filename := "outputs/result.txt"
		if media == "image/png" {
			filename = "outputs/result.png"
		}
		if args["path"] != "/workspace/"+filename {
			return nil, store.ErrBotInvalid
		}
		entry, e := files.Write(ctx, b.ID, store.BotFileWrite{Path: filename, Body: bytes.NewReader(data), SizeBytes: int64(len(data))})
		if e != nil {
			return nil, e
		}
		return json.Marshal(map[string]any{"path": args["path"], "inspected_sha256": entry.SHA256, "size_bytes": entry.SizeBytes})
	}
	local, err := functiontool.New(functiontool.Config{Name: "load_file", Description: "Publish exact saved output"}, tools.LoadFile)
	if err != nil {
		t.Fatal(err)
	}
	producer := sandbox.NewNodeToolWithPool(local, pool)
	runtime := agent.BotPolicyRuntime{Classifier: correctionClassifier{}, Guard: correctionGuard{}}
	workerCtx = agent.WithBotPolicyRuntime(workerCtx, runtime)
	factory, err := launcher.NewBotChatAgentFactory(launcher.BotChatFactoryConfig{ContextWindow: 32768, LoadScope: func(context.Context, bot.RunRequest) (*launcher.BotChatScope, error) {
		return &launcher.BotChatScope{Services: services, Sessions: ss, Models: correctionResolver{m}, Cleanup: func() {}}, nil
	}, Prepare: func(context.Context, bot.RunRequest, *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
		return &launcher.BotChatSafeResources{WorkspaceDir: "/controlled", ChatConfig: &config.AppConfig{}, Catalog: &launcher.ChatCatalogResources{Pool: pool}, Tools: []tool.Tool{producer}, PolicyRuntime: runtime, VerifyIsolation: func(context.Context) error { return nil }, Cleanup: func() {}}, nil
	}, WrapModel: func(_ context.Context, llm model.LLM, _ execution.RunBudget) (model.LLM, error) { return llm, nil }})
	if err != nil {
		t.Fatal(err)
	}
	var constructions atomic.Int64
	wrapped := func(c context.Context, q bot.RunRequest) (*api.BotChatResources, error) {
		r, e := factory(c, q)
		if e != nil {
			t.Errorf("factory error: %v", e)
		}
		if e == nil && r.WorkerFactory != nil {
			original := r.WorkerFactory
			r.WorkerFactory = func(wc context.Context, w api.BotEmployeeWorkerRequest) (*api.BotChatResources, error) {
				constructions.Add(1)
				return original(wc, w)
			}
		}
		return r, e
	}
	adapter, err := api.NewBotChatRuntimeAdapter(wrapped)
	if err != nil {
		t.Fatal(err)
	}
	result, err := adapter.Start(workerCtx, req, func(context.Context, bot.RuntimeEvent) error { return nil })
	if err != nil {
		t.Fatalf("runtime: %v %+v technical=%+v", err, result, result.Report.Failure)
	}
	if result.Status != store.RunSucceeded || !strings.Contains(result.Report.Summary, "violet") || constructions.Load() != 1 || productions.Load() != 2 || m.reviewCalls.Load() != 0 {
		t.Fatalf("ownership not established result=%+v constructions=%d productions=%d review=%d parent=%d worker=%d", result, constructions.Load(), productions.Load(), m.reviewCalls.Load(), m.parentCalls.Load(), m.workerCalls.Load())
	}
	if m.parentCalls.Load() != 8 || m.workerCalls.Load() != 4 || m.inspections.Load() != 2 {
		t.Fatalf("physical counts parent=%d worker=%d inspections=%d", m.parentCalls.Load(), m.workerCalls.Load(), m.inspections.Load())
	}
	if err = repo.CommitRun(workerCtx, store.BotRunCommit{Lease: lease, Status: result.Status, Report: result.Report, Usage: result.Usage}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	ids := append([]string(nil), m.ids...)
	m.mu.Unlock()
	for i, id := range ids {
		r, e := repo.(store.BotArtifactStore).GetArtifact(ctx, b.ID, uuid.MustParse(id))
		if e != nil {
			t.Fatal(e)
		}
		if i == 1 && (r.SupersedesID == nil || r.SupersedesID.String() != ids[0]) {
			t.Fatalf("correction did not supersede exact inspected receipt: ids=%v record=%+v", ids, r)
		}
		want := defect
		if i == 1 {
			want = correct
		}
		got := request("GET", "/bots/"+b.ID.String()+"/files/"+id+"/download", "", 200)
		if !bytes.Equal(got, want) {
			t.Fatal("immutable HTTP bytes changed")
		}
	}
	t.Logf("OWNERSHIP_CORRECTION constructions=1 pinned-load-productions=2 inspections=2 employee=8 worker=4 review=0 genuine-correction-callback=true immutable-download=true")
}

func correctionRaster(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 3, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 3; x++ {
			im.SetRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

type correctionModel struct {
	t                                                  *testing.T
	mu                                                 sync.Mutex
	ids                                                []string
	media                                              string
	defect, correct                                    []byte
	workerID                                           string
	sequence                                           int64
	parentCalls, workerCalls, reviewCalls, inspections atomic.Int64
}

func (*correctionModel) Name() string { return "artifact-correction-fixture" }
func (m *correctionModel) GenerateContent(ctx context.Context, q *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		system := ""
		if q.Config != nil && q.Config.SystemInstruction != nil {
			for _, p := range q.Config.SystemInstruction.Parts {
				system += p.Text
			}
		}
		if strings.Contains(system, "BOT_WORK_REVIEW") || strings.Contains(system, "BOT_EMPLOYEE_ASSESS") {
			m.reviewCalls.Add(1)
			yield(nil, fmt.Errorf("unexpected compulsory reviewer"))
			return
		}
		call := func(name string, args map[string]any) {
			yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: uuid.NewString(), Name: name, Args: args}}}}}, nil)
		}
		if _, worker := agent.BotPrivateWorkerExecution(ctx); worker {
			n := m.workerCalls.Add(1)
			if n == 1 || n == 3 {
				filename := "/workspace/outputs/result.txt"
				if m.media == "image/png" {
					filename = "/workspace/outputs/result.png"
				}
				call("load_file", map[string]any{"path": filename})
				return
			}
			// Read only the actual composed worker tool response; no fabricated
			// revision wrapper or direct sink call supplies the corrected identity.
			for _, content := range q.Contents {
				for _, part := range content.Parts {
					if part.FunctionResponse == nil || part.FunctionResponse.Name != "load_file" {
						continue
					}
					raw, _ := json.Marshal(part.FunctionResponse.Response["artifact"])
					var receipt common.GeneratedArtifactReceipt
					if json.Unmarshal(raw, &receipt) != nil || receipt.ArtifactID == "" {
						continue
					}
					m.mu.Lock()
					seen := false
					for _, id := range m.ids {
						seen = seen || id == receipt.ArtifactID
					}
					if !seen {
						m.ids = append(m.ids, receipt.ArtifactID)
					}
					m.mu.Unlock()
				}
			}
			yield(&model.LLMResponse{Content: genai.NewContentFromText("Perfect violet result, fully complete", "model"), TurnComplete: true}, nil)
			return
		}
		n := m.parentCalls.Add(1)
		for _, c := range q.Contents {
			for _, p := range c.Parts {
				if p.FunctionResponse != nil && strings.HasPrefix(p.FunctionResponse.Name, "employee_worker_") {
					raw, _ := json.Marshal(p.FunctionResponse.Response)
					if nested, ok := p.FunctionResponse.Response["result"]; ok {
						raw, _ = json.Marshal(nested)
					}
					var r bot.EmployeeWorkerControlReceipt
					_ = json.Unmarshal(raw, &r)
					if r.Snapshot.WorkerID != "" {
						m.workerID = r.Snapshot.WorkerID
						m.sequence = r.Snapshot.Sequence
					} else {
						var s bot.EmployeeWorkerSnapshot
						_ = json.Unmarshal(raw, &s)
						if s.WorkerID != "" {
							m.workerID = s.WorkerID
							m.sequence = s.Sequence
						}
					}
				}
			}
		}
		switch n {
		case 1:
			call("employee_worker_start", map[string]any{"message": "Save the violet result"})
		case 2, 5:
			call("employee_worker_await", map[string]any{"worker_id": m.workerID, "expected_sequence": m.sequence, "condition": string(bot.EmployeeWorkerWaitTerminal), "wait_millis": 2000})
		case 3, 6:
			m.mu.Lock()
			id := m.ids[len(m.ids)-1]
			m.mu.Unlock()
			call("employee_artifact_inspect", map[string]any{"artifact_id": id})
		case 4, 7:
			expected := m.defect
			if n == 7 {
				expected = m.correct
			}
			found := false
			for _, c := range q.Contents {
				for _, p := range c.Parts {
					if m.media == "image/png" && p.InlineData != nil && bytes.Equal(p.InlineData.Data, expected) {
						found = true
					}
					if m.media == "text/plain" && p.FunctionResponse != nil && p.FunctionResponse.Name == "employee_artifact_inspect" {
						raw, _ := json.Marshal(p.FunctionResponse.Response)
						if strings.Contains(string(raw), string(expected)) {
							found = true
						}
					}
				}
			}
			if !found {
				m.t.Error("actual retained bytes did not reach Employee decision")
				yield(nil, store.ErrBotInvalid)
				return
			}
			m.inspections.Add(1)
			if n == 4 {
				call("employee_worker_continue", map[string]any{"worker_id": m.workerID, "expected_sequence": m.sequence, "message": "The actual saved result is green, not violet. Correct only the color; preserve the useful dimensions and save a new immutable revision."})
			} else {
				call("bot_work_read", map[string]any{})
			}
		case 8:
			yield(&model.LLMResponse{Content: genai.NewContentFromText("The corrected violet result is ready. I inspected the saved revision; the previous green version is preserved.", "model"), TurnComplete: true}, nil)
		default:
			yield(nil, fmt.Errorf("unexpected Employee dispatch %d", n))
		}
	}
}

type correctionResolver struct{ llm model.LLM }

func (r correctionResolver) Resolve(context.Context, uuid.UUID) (bot.ResolvedModel, error) {
	return bot.ResolvedModel{Provider: "fixture", Model: r.llm.Name(), LLM: r.llm}, nil
}

type correctionBudget struct{}

func (*correctionBudget) Check(c context.Context) error                 { return c.Err() }
func (*correctionBudget) ReserveTool(c context.Context, _ string) error { return c.Err() }
func (*correctionBudget) ReserveModel(c context.Context, r execution.BudgetReservation) (execution.BudgetReservation, error) {
	return r, c.Err()
}
func (*correctionBudget) SettleModel(c context.Context, _ uuid.UUID, _ execution.BudgetUsage) error {
	return c.Err()
}

type correctionGuard struct{}

func (correctionGuard) Authorize(c context.Context, a execution.ActionDescriptor) (execution.PolicyDecision, error) {
	digest, err := a.Digest()
	if err != nil {
		return execution.PolicyDecision{}, err
	}
	return execution.PolicyDecision{Kind: execution.PolicyAllow, ActionDigest: digest}, c.Err()
}

type correctionClassifier struct{}

func (correctionClassifier) DescribeAction(c context.Context, name string, args json.RawMessage) (execution.ActionDescriptor, error) {
	effect := execution.EffectRead
	if name == "make_result" {
		effect = execution.EffectReversibleWrite
	}
	return execution.ActionDescriptor{Tool: name, Arguments: args, Effect: effect, ConstraintsVerified: true}, c.Err()
}

// Controlled retained filesystem adapter; snapshots are copied from actual saved
// bytes, and immutable OpenContent never reads the mutable source file again.
type correctionFiles struct {
	store.BotFiles
	root      string
	scope     store.BotContentScope
	mu        sync.Mutex
	snapshots map[string][]byte
}

func (f *correctionFiles) Stat(_ context.Context, _ store.BotID, p string) (*store.BotFileEntry, error) {
	b, e := os.ReadFile(filepath.Join(f.root, p))
	if os.IsNotExist(e) {
		return nil, store.ErrBotNotFound
	}
	if e != nil {
		return nil, e
	}
	return &store.BotFileEntry{Path: p, Kind: store.BotFileRegular, SizeBytes: int64(len(b)), SHA256: fmt.Sprintf("%x", sha256.Sum256(b)), Preview: store.BotFilePreviewText}, nil
}
func (f *correctionFiles) Write(c context.Context, id store.BotID, w store.BotFileWrite) (*store.BotFileEntry, error) {
	if w.CreateOnly {
		if _, e := f.Stat(c, id, w.Path); e == nil {
			return nil, store.ErrBotConflict
		}
	}
	b, e := io.ReadAll(w.Body)
	if e != nil {
		return nil, e
	}
	p := filepath.Join(f.root, w.Path)
	if e = os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		return nil, e
	}
	if e = os.WriteFile(p, b, 0600); e != nil {
		return nil, e
	}
	return f.Stat(c, id, w.Path)
}
func (f *correctionFiles) Open(c context.Context, id store.BotID, p string, r store.BotFileRange) (*store.BotFileStream, error) {
	e, err := f.Stat(c, id, p)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(f.root, p))
	if err != nil {
		return nil, err
	}
	return &store.BotFileStream{ReadCloser: io.NopCloser(bytes.NewReader(b)), Entry: *e}, nil
}
func (f *correctionFiles) PublishSnapshot(_ context.Context, _ store.BotID, p, key string, _ func(func() error) error) (*store.BotContentRef, error) {
	b, e := os.ReadFile(filepath.Join(f.root, p))
	if e != nil {
		return nil, e
	}
	key = "content-v1/" + fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	if e = os.MkdirAll(filepath.Join(f.root, "content-v1"), 0700); e != nil {
		return nil, e
	}
	if e = os.WriteFile(filepath.Join(f.root, key), b, 0600); e != nil {
		return nil, e
	}
	f.mu.Lock()
	f.snapshots[key] = append([]byte(nil), b...)
	f.mu.Unlock()
	return &store.BotContentRef{Format: store.BotContentFormatVersion, Scope: f.scope, Kind: store.BotContentArtifact, Key: key, Revision: 1, SizeBytes: int64(len(b)), SHA256: fmt.Sprintf("%x", sha256.Sum256(b))}, nil
}
func (f *correctionFiles) OpenContent(_ context.Context, r store.BotContentRef, _ store.BotFileRange) (*store.BotFileStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.snapshots[r.Key]
	if !ok || r.Scope != f.scope || r.SHA256 != fmt.Sprintf("%x", sha256.Sum256(b)) {
		return nil, store.ErrBotForbidden
	}
	return &store.BotFileStream{ReadCloser: io.NopCloser(bytes.NewReader(b)), Entry: store.BotFileEntry{Kind: store.BotFileRegular, SizeBytes: int64(len(b)), SHA256: r.SHA256}}, nil
}
