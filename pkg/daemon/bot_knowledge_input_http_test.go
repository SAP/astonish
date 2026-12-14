package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type knowledgeHTTPBackend struct {
	fileFirstHTTPBackend
	exact               sandbox.BotHomeBinding
	root                string
	publicationError    error
	publicationCalls    int
	publicationReceipt  string
	publicationReadback []store.BotKnowledgeFileReadback
	publicationTree     map[string]string
}

func (b *knowledgeHTTPBackend) EnsureBotHome(c context.Context, scope sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error) {
	h, err := b.setupHomeBackend.EnsureBotHome(c, scope)
	if err == nil {
		b.exact = *h
	}
	return h, err
}

func (b *knowledgeHTTPBackend) RecoverBotHome(c context.Context, h *sandbox.BotHomeBinding) error {
	return (&selectedHTTPBackend{fileFirstHTTPBackend: b.fileFirstHTTPBackend, exact: b.exact}).RecoverBotHome(c, h)
}

func (b *knowledgeHTTPBackend) PutBotContent(c context.Context, h *sandbox.BotHomeBinding, k store.BotContentKind, size int64, body io.Reader, revision int64, guard func(func() error) error) (*store.BotContentRef, error) {
	return (&selectedHTTPBackend{fileFirstHTTPBackend: b.fileFirstHTTPBackend, exact: b.exact}).PutBotContent(c, h, k, size, body, revision, guard)
}

func (b *knowledgeHTTPBackend) SnapshotBotKnowledge(_ context.Context, _ *sandbox.BotHomeBinding) ([]store.BotKnowledgeFileSummary, error) {
	root, err := os.OpenRoot(b.root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var files []store.BotKnowledgeFileSummary
	err = filepath.WalkDir(b.root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(b.root, path)
		if err != nil {
			return err
		}
		data, err := root.ReadFile(rel)
		if err != nil {
			return err
		}
		files = append(files, store.BotKnowledgeFileSummary{Path: filepath.ToSlash(rel), Summary: string(data), Digest: (sandbox.BotHomeWorkspaceFile{Data: data}).Digest()})
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, err
}
func (b *knowledgeHTTPBackend) PublishBotKnowledge(c context.Context, h *sandbox.BotHomeBinding, l store.BotKnowledgeExtractionLease, r store.BotKnowledgeExtraction, check func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
	b.publicationCalls++
	if b.publicationError != nil {
		return nil, b.publicationError
	}
	if err := check(c); err != nil {
		return nil, err
	}
	if r.Decision == nil || r.Decision.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	if r.PublicationPlan != nil || r.PublicationPlanDigest != "" {
		if err := r.ValidateRotationPublication(); err != nil {
			return nil, err
		}
	}
	// A saved receipt recovers physical success after a repository rollback;
	// it never reranks retirements or reapplies proposal CAS to the post-tree.
	receipt := store.BotKnowledgeDigest(struct {
		Source   store.BotKnowledgeExtractionSource
		Decision store.BotKnowledgeExtractionDecision
		Plan     string
	}{r.Input.Source, *r.Decision, r.PublicationPlanDigest})
	if b.publicationReceipt == receipt {
		if err := b.VerifyBotKnowledge(c, h, l, r, b.publicationReadback); err != nil {
			return nil, err
		}
		return append([]store.BotKnowledgeFileReadback{}, b.publicationReadback...), nil
	}
	old, err := b.SnapshotBotKnowledge(c, h)
	if err != nil {
		return nil, err
	}
	staged := make(map[string]string, len(old))
	digests := make(map[string]string, len(old))
	for _, file := range old {
		staged[file.Path], digests[file.Path] = file.Summary, file.Digest
	}
	if plan := r.PublicationPlan; plan != nil {
		if len(plan.PreTree) != len(old) {
			return nil, store.ErrBotKnowledgeStaleCAS
		}
		for _, identity := range plan.PreTree {
			if digests[identity.Path] != identity.Digest {
				return nil, store.ErrBotKnowledgeStaleCAS
			}
		}
		for _, retirement := range plan.Retirements {
			delete(staged, retirement.Identity.Path)
		}
	}
	out := []store.BotKnowledgeFileReadback{}
	for _, p := range r.Decision.Proposals {
		if r.PublicationPlan == nil && !strings.HasPrefix(p.Path, "preferences/") {
			return nil, store.ErrBotForbidden
		}
		if digests[p.Path] != p.ExpectedDigest {
			return nil, store.ErrBotKnowledgeStaleCAS
		}
		staged[p.Path] = p.Content
		out = append(out, store.BotKnowledgeFileReadback{Path: p.Path, Digest: (sandbox.BotHomeWorkspaceFile{Data: []byte(p.Content)}).Digest()})
	}
	var total int64
	for _, content := range staged {
		total += int64(len(content))
	}
	policy := store.DefaultBotKnowledgeRetentionPolicy()
	if r.PublicationPlan != nil {
		policy = r.PublicationPlan.Policy
	}
	if len(staged) > policy.MaxEntries || total > policy.MaxBytes {
		return nil, store.ErrBotKnowledgeQuota
	}
	// Build a complete invisible tree. The controlled fixture's root pointer is
	// its publication boundary: no failed CAS, write, or barrier changes it.
	next, err := os.MkdirTemp(filepath.Dir(b.root), ".knowledge-publication-")
	if err != nil {
		return nil, err
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(next)
		}
	}()
	for path, content := range staged {
		filename := filepath.Join(next, path)
		if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filename, []byte(content), 0600); err != nil {
			return nil, err
		}
	}
	if err := check(c); err != nil {
		return nil, err
	}
	b.root = next
	b.publicationReceipt = receipt
	b.publicationReadback = append([]store.BotKnowledgeFileReadback{}, out...)
	b.publicationTree = staged
	published = true
	return out, nil
}
func (b *knowledgeHTTPBackend) VerifyBotKnowledge(c context.Context, h *sandbox.BotHomeBinding, _ store.BotKnowledgeExtractionLease, r store.BotKnowledgeExtraction, out []store.BotKnowledgeFileReadback) error {
	files, err := b.SnapshotBotKnowledge(c, h)
	if err != nil {
		return err
	}
	if b.publicationTree != nil {
		if len(files) != len(b.publicationTree) {
			return store.ErrBotConflict
		}
		for _, file := range files {
			content, exists := b.publicationTree[file.Path]
			if !exists || file.Summary != content {
				return store.ErrBotConflict
			}
		}
	}
	if r.PublicationPlan != nil {
		if err := r.ValidateRotationPublication(); err != nil {
			return err
		}
		for _, retirement := range r.PublicationPlan.Retirements {
			for _, file := range files {
				if file.Path == retirement.Identity.Path {
					return store.ErrBotConflict
				}
			}
		}
	}
	for _, want := range out {
		found := false
		for _, file := range files {
			if file.Path == want.Path && file.Digest == want.Digest {
				found = true
			}
		}
		if !found {
			return store.ErrBotConflict
		}
	}
	return nil
}

// Real HTTP admission/history, scoped SQLite commit, controlled generation and
// retained bytes; no external provider or Docker prerequisite.
func TestKnowledgeInputLargeHomeHTTP(t *testing.T)      { knowledgeInputHTTP(t, false) }
func TestBotKnowledgeEvidenceConflictHTTP(t *testing.T) { knowledgeInputHTTP(t, true) }

func knowledgeInputHTTP(t *testing.T, conflict bool) {
	knowledgeCorrectionHTTP(t, conflict, false, false, false)
}
func TestBotCausalCorrectionHTTP(t *testing.T) { knowledgeCorrectionHTTP(t, false, true, false, false) }
func TestBotAffectedFileCorrectionHTTP(t *testing.T) {
	knowledgeCorrectionHTTP(t, false, true, true, false)
}
func TestBotKnowledgeRotationQuotaDoesNotBlockLaterCorrection(t *testing.T) {
	t.Run("publisher-rotation", knowledgeHTTPPublicationRotation)
	t.Run("publisher-atomic", knowledgeHTTPPublicationAtomic)
	knowledgeCorrectionHTTP(t, false, false, false, true)
}

func knowledgeHTTPPublicationRotation(t *testing.T) {
	backend := &knowledgeHTTPBackend{root: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(backend.root, "knowledge"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backend.root, "knowledge/old.md"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	identity := store.BotKnowledgeEntryIdentity{Path: "knowledge/old.md", Digest: (sandbox.BotHomeWorkspaceFile{Data: []byte("old")}).Digest(), ExtractionID: uuid.New(), Revision: 1}
	decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "new lesson", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalPreference, Path: "preferences/new.md", Content: "new"}}}
	policy := store.DefaultBotKnowledgeRetentionPolicy()
	policy.MaxEntries = 1
	plan := store.BotKnowledgePublicationPlan{Version: store.BotKnowledgeRetentionVersion, Policy: policy, PolicyRevision: 1, PreTree: []store.BotKnowledgeEntryIdentity{identity}, DecisionDigest: store.BotKnowledgeDigest(decision), Retirements: []store.BotKnowledgePlannedRetirement{{Identity: identity, Reason: store.BotKnowledgeRotationLowerValue}}}
	record := store.BotKnowledgeExtraction{Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision), PublicationPlan: &plan, PublicationPlanDigest: store.BotKnowledgeDigest(plan)}
	check := func(context.Context) error { return nil }
	root := backend.root
	plan.PolicyRevision = 0
	record.PublicationPlanDigest = store.BotKnowledgeDigest(plan)
	if _, err := backend.PublishBotKnowledge(t.Context(), nil, store.BotKnowledgeExtractionLease{}, record, check); !errors.Is(err, store.ErrBotUnsupported) || backend.root != root {
		t.Fatalf("malformed plan published: %v", err)
	}
	plan.PolicyRevision = 1
	record.PublicationPlanDigest = store.BotKnowledgeDigest(plan)
	out, err := backend.PublishBotKnowledge(t.Context(), nil, store.BotKnowledgeExtractionLease{}, record, check)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.VerifyBotKnowledge(t.Context(), nil, store.BotKnowledgeExtractionLease{}, record, out); err != nil {
		t.Fatal(err)
	}
	files, err := backend.SnapshotBotKnowledge(t.Context(), nil)
	if err != nil || len(files) != 1 || files[0].Path != "preferences/new.md" {
		t.Fatalf("rotation tree: %+v %v", files, err)
	}
	if _, err := backend.PublishBotKnowledge(t.Context(), nil, store.BotKnowledgeExtractionLease{}, record, check); err != nil {
		t.Fatalf("rotation receipt recovery: %v", err)
	}
}

func knowledgeHTTPPublicationAtomic(t *testing.T) {
	backend := &knowledgeHTTPBackend{root: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(backend.root, "preferences"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backend.root, "preferences/old.md"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "owner corrections", Proposals: []store.BotKnowledgeProposal{
		{Kind: store.BotKnowledgeProposalPreference, Path: "preferences/new.md", Content: "new"},
		{Kind: store.BotKnowledgeProposalPreference, Path: "preferences/old.md", Content: "corrected", ExpectedDigest: (sandbox.BotHomeWorkspaceFile{Data: []byte("wrong")}).Digest()},
	}}
	record := store.BotKnowledgeExtraction{Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)}
	root := backend.root
	check := func(context.Context) error { return nil }
	if _, err := backend.PublishBotKnowledge(t.Context(), nil, store.BotKnowledgeExtractionLease{}, record, check); !errors.Is(err, store.ErrBotKnowledgeStaleCAS) {
		t.Fatalf("stale CAS: %v", err)
	}
	files, err := backend.SnapshotBotKnowledge(t.Context(), nil)
	if err != nil || backend.root != root || len(files) != 1 || files[0].Summary != "old" {
		t.Fatalf("partial CAS publication: %+v %v", files, err)
	}
	decision.Proposals[1].ExpectedDigest = files[0].Digest
	record.DecisionDigest = store.BotKnowledgeDigest(decision)
	checks := 0
	if _, err = backend.PublishBotKnowledge(t.Context(), nil, store.BotKnowledgeExtractionLease{}, record, func(context.Context) error {
		checks++
		if checks == 2 {
			return context.Canceled
		}
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled barrier: %v", err)
	}
	if backend.root != root {
		t.Fatal("cancelled publication changed root")
	}
	out, err := backend.PublishBotKnowledge(t.Context(), nil, store.BotKnowledgeExtractionLease{}, record, check)
	if err != nil {
		t.Fatal(err)
	}
	if err = backend.VerifyBotKnowledge(t.Context(), nil, store.BotKnowledgeExtractionLease{}, record, out); err != nil {
		t.Fatal(err)
	}
	published := backend.root
	if _, err = backend.PublishBotKnowledge(t.Context(), nil, store.BotKnowledgeExtractionLease{}, record, check); err != nil || backend.root != published {
		t.Fatalf("saved receipt recovery: %v", err)
	}
}

// Only the rotation journey enables the optional protocol; legacy fixtures keep
// exercising their original publication contract.
type rotationKnowledgeHTTPBackend struct{ *knowledgeHTTPBackend }

func (*rotationKnowledgeHTTPBackend) CheckBotKnowledgeRotation(context.Context, *sandbox.BotHomeBinding) error {
	return nil
}

// The acceptance root composes real HTTP/SQLite journeys with controlled generation
// and retained-file publication. Physical sandbox and live-provider proof is separate.
func TestBotKnowledgeRotationHTTPAcceptance(t *testing.T) {
	for _, pressure := range []string{"entries", "bytes"} {
		t.Run(pressure, func(t *testing.T) {
			knowledgeCorrectionHTTPMode(t, false, false, false, false, pressure)
		})
	}
	// Reuse the existing all-protected capacity/causal recovery contract rather
	// than weaken or duplicate its Held/no-model-replay assertions.
	t.Run("held-later-fitting", func(t *testing.T) {
		knowledgeCorrectionHTTP(t, false, false, false, true)
	})
}

func knowledgeCorrectionHTTP(t *testing.T, conflict, causal, affected, quota bool) {
	knowledgeCorrectionHTTPMode(t, conflict, causal, affected, quota, "")
}

func knowledgeCorrectionHTTPMode(t *testing.T, conflict, causal, affected, quota bool, pressure string) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			var db store.PlatformBackend
			var owner string
			var reopen func() store.PlatformBackend
			if pressure != "" || quota {
				db, owner, reopen = rotationHTTPReopenFixture(t)
			} else {
				db, owner = setupChannelResolverFixture(t, "knowledge-http", "team", "telegram", "linked")
				installDaemonPrivateContentFixture(t, db)
			}
			org, err := db.ForOrg("knowledge-http")
			if err != nil {
				t.Fatal(err)
			}
			repo, ss := org.ForTeam("team").Bots(), org.ForTeam("team").Sessions()
			pin := org.ForTeam("team").SetSessionPin
			if scope == store.BotScopePersonal {
				repo, ss = org.ForUser(owner).Bots(), org.ForUser(owner).Sessions()
				pin = org.ForUser(owner).SetSessionPin
			}
			auth, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: "knowledge-http", TeamSlug: "team", Authenticated: true})
			if err != nil {
				t.Fatal(err)
			}
			auth = store.WithTenantContext(auth, &store.TenantContext{OrgSlug: "knowledge-http", TeamSlug: "team", UserID: owner})
			backend := &knowledgeHTTPBackend{fileFirstHTTPBackend: fileFirstHTTPBackend{setupHomeFilesBackend: setupHomeFilesBackend{documentsRoot: t.TempDir()}}, root: t.TempDir()}
			if err = db.(*entstore.Store).InstallBotContentHomeBackend(backend); err != nil {
				t.Fatal(err)
			}
			llm := &knowledgeAdapterModel{}
			w, err := NewBotWorker(BotWorkerConfig{Backend: db, Sandbox: backend, Pool: workerTestPool{}, WorkerID: "knowledge-http", ContextWindow: 8192, ModelOptions: provider.BudgetLLMOptions{MaxOutputTokens: 100, SupportsOutputLimit: true}, ResolveModel: func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
				return llm, nil
			}, Prepare: func(context.Context, bot.RunRequest, *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
				return nil, store.ErrBotUnsupported
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer w.Stop()
			redactor := credentials.NewRedactor()
			redactor.AddSecret("bounded-test", "bounded-secret-value-0123456789")
			w.config.KnowledgeRedactor = func(context.Context, execution.Principal, store.BotScope) (*credentials.Redactor, error) {
				return redactor, nil
			}
			v := store.DefaultBotVersion()
			v.Charter = "Retain owner formatting preferences"
			v.Budget.MaxTokens = nil
			b, err := repo.Create(auth, store.BotCreateRequest{Name: "Bounded", OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: "create"})
			if err != nil {
				t.Fatal(err)
			}
			b, err = w.provisionHome(auth, repo, b.ID, b.Revision)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = (&launcher.BotKnowledgeWorkspace{Backend: backend, Bots: repo}).Snapshot(auth, b.ID); err != nil {
				t.Fatalf("recover selected Home for knowledge: %v", err)
			}
			if err = pin(auth, b.HomeSessionID.String(), "controlled", "model"); err != nil {
				t.Fatal(err)
			}
			for n := range 100 {
				row := knowledgeSelectionEvent(int64(n), fmt.Sprintf("old-%d", n), "old", "", genai.NewPartFromText(strings.Repeat("historical ", 400)))
				if err = ss.AppendFleetEvent(auth, b.HomeSessionID.String(), row.Event); err != nil {
					t.Fatal(err)
				}
			}
			svc := &store.Services{Bots: repo, Sessions: ss, Credentials: org.ForTeam("team").Credentials()}
			svc.BotFilesFactory = func(_ context.Context, _ *store.Services, requested store.BotScope) (store.BotFiles, error) {
				if requested != scope {
					return nil, store.ErrBotForbidden
				}
				return &launcher.BotHomeManager{Backend: &rotationKnowledgeHTTPBackend{backend}, Recovery: backend, Bots: repo, Scope: scope}, nil
			}
			if scope == store.BotScopePersonal {
				svc.PersonalBots = repo
				svc.PersonalSessions = ss
			}
			router := mux.NewRouter()
			router.HandleFunc("/bots/{botID}/messages", api.BotMessageHandler).Methods("POST")
			router.HandleFunc("/bots/{botID}/knowledge-retention", api.BotKnowledgeRetentionHandler).Methods("GET")
			router.HandleFunc("/bots/{botID}/knowledge-retention/restore", api.BotKnowledgeRetentionRestoreHandler).Methods("POST")
			router.HandleFunc("/bots/{botID}/sessions/{sessionID}/events", api.BotEventsHandler).Methods("GET")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestCtx, cancelRequest := context.WithCancel(auth)
				stop := context.AfterFunc(r.Context(), cancelRequest)
				defer stop()
				defer cancelRequest()
				router.ServeHTTP(w, r.WithContext(store.WithServices(requestCtx, svc)))
			}))
			defer server.Close()
			journal := repo.(store.BotKnowledgeExtractionStore)
			commit := func(message string, huge bool) *store.BotKnowledgeExtraction {
				t.Helper()
				body, _ := json.Marshal(map[string]any{"version": b.Version, "instructions": message, "idempotency_key": uuid.NewString()})
				response, e := http.Post(server.URL+"/bots/"+b.ID.String()+"/messages?scope="+string(scope), "application/json", bytes.NewReader(body))
				if e != nil {
					t.Fatal(e)
				}
				raw, _ := io.ReadAll(response.Body)
				response.Body.Close()
				if response.StatusCode != 202 {
					t.Fatalf("admit %d %s", response.StatusCode, raw)
				}
				var receipt store.BotMessageReceipt
				if e = json.Unmarshal(raw, &receipt); e != nil {
					t.Fatal(e)
				}
				worker := execution.WithBotRunIdentity(auth, execution.BotRunIdentity{BotID: b.ID, RunID: receipt.Run.ID, Version: b.Version, ActorID: owner, OrgSlug: "knowledge-http", TeamSlug: "team"})
				lease, e := repo.ClaimRun(worker, store.BotClaimRequest{BotID: b.ID, RunID: receipt.Run.ID, WorkerID: w.config.WorkerID, ExpiresAt: time.Now().Add(time.Minute)})
				if e != nil {
					t.Fatal(e)
				}
				if huge {
					row := knowledgeSelectionEvent(1, "huge", "current", "", &genai.Part{FunctionCall: &genai.FunctionCall{ID: "huge", Name: "read", Args: map[string]any{"data": strings.Repeat("x", knowledgeCurrentBytes+1)}}})
					if e = ss.AppendFleetEvent(auth, receipt.Run.SessionID.String(), row.Event); e != nil {
						t.Fatal(e)
					}
				}
				if conflict && !huge {
					for n, part := range []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "private-call", Name: "read", Args: map[string]any{"path": "source"}}}, {FunctionResponse: &genai.FunctionResponse{ID: "private-call", Name: "read", Response: map[string]any{"result": "private-evidence-marker"}}}} {
						inner := knowledgeSelectionEvent(int64(n+1), fmt.Sprintf("worker-%d", n), "worker", "invocation", part).Event
						outer := knowledgeSelectionEvent(int64(n+1), fmt.Sprintf("private-%d", n), "bot_runtime", "", nil).Event
						outer.Author = "bot_runtime"
						outer.Content = nil
						outer.Actions.StateDelta = map[string]any{store.BotPrivateWorkerTraceKey: store.BotPrivateWorkerTrace{WorkerID: "reader", DispatchID: "dispatch", Phase: store.BotPrivateWorkerEvent, Event: inner}}
						if e = ss.AppendFleetEvent(auth, receipt.Run.SessionID.String(), outer); e != nil {
							t.Fatal(e)
						}
					}
				}
				if !huge {
					page, pageErr := ss.(store.BoundedTranscriptReader).ReadTranscriptPage(worker, "astonish", owner, receipt.Run.SessionID.String(), store.TranscriptPageRequest{Direction: store.TranscriptAscending, Limit: knowledgeCurrentEvents, MaxBytes: knowledgeCurrentBytes})
					if pageErr != nil {
						t.Fatalf("persisted current evidence read: %v", pageErr)
					}
					privateEvents := 0
					for _, row := range page.Events {
						_, present, decodeErr := store.DecodeBotPrivateWorkerTrace(row.Event)
						if decodeErr != nil {
							t.Fatalf("persisted private evidence decode: %v", decodeErr)
						}
						if present {
							privateEvents++
						}
					}
					if conflict && privateEvents != 2 {
						t.Fatalf("persisted private envelopes: got %d, want 2", privateEvents)
					}
				}
				worker = w.knowledgeCommitContext(worker, repo, ss)
				report := reviewedRecoveryReply(t, repo, worker, lease, "No tools needed")
				if e = repo.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunSucceeded, Report: report}); e != nil {
					t.Fatal(e)
				}
				activities, e := repo.ListActivity(auth, b.ID, 0, 200)
				if e != nil {
					t.Fatal(e)
				}
				for _, a := range activities {
					if a.RunID == nil || *a.RunID != receipt.Run.ID {
						continue
					}
					var env struct {
						Source *store.BotKnowledgeExtractionSource `json:"knowledge_source"`
					}
					_ = json.Unmarshal(a.Payload, &env)
					if env.Source != nil {
						r, e := journal.ReadBotKnowledgeExtraction(auth, *env.Source)
						if e != nil {
							t.Fatal(e)
						}
						return r
					}
				}
				t.Fatal("no source")
				return nil
			}
			r := commit("Use compact bullets", false)
			var second *store.BotKnowledgeExtraction
			if conflict {
				second = commit("Use numbered bullets", false)
				if len(r.Input.Outcome.Tools) != 1 || !strings.Contains(r.Input.Outcome.Tools[0].Result, "private-evidence-marker") || len(second.Input.Outcome.Tools) != 1 {
					t.Fatalf("private evidence missing: %+v %+v", r.Input.Outcome.Tools, second.Input.Outcome.Tools)
				}
			}
			raw, _ := json.Marshal(r.Input)
			if r.State != store.BotKnowledgeExtractionPending || len(raw) > store.BotKnowledgeExtractionMaxInputBytes || !r.Input.Selection.RecentHome.OmittedBefore {
				t.Fatalf("not bounded pending %+v bytes %d", r, len(raw))
			}
			d := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "owner correction", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalPreference, Path: "preferences/format.md", Content: "# Format\nUse compact bullets.\n"}}}
			decision, _ := json.Marshal(d)
			llm.response = &model.LLMResponse{Content: genai.NewContentFromText(string(decision), "model"), UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 100, CandidatesTokenCount: 50}}
			restart := func() {
				t.Helper()
				w.Stop()
				db = reopen()
				if e := db.(*entstore.Store).InstallBotContentHomeBackend(backend); e != nil {
					t.Fatal(e)
				}
				org, err = db.ForOrg("knowledge-http")
				if err != nil {
					t.Fatal(err)
				}
				repo, ss = org.ForTeam("team").Bots(), org.ForTeam("team").Sessions()
				if scope == store.BotScopePersonal {
					repo, ss = org.ForUser(owner).Bots(), org.ForUser(owner).Sessions()
				}
				journal = repo.(store.BotKnowledgeExtractionStore)
				svc.Bots, svc.Sessions = repo, ss
				svc.Credentials = org.ForTeam("team").Credentials()
				if scope == store.BotScopePersonal {
					svc.PersonalBots, svc.PersonalSessions = repo, ss
				}
				cfg := w.config
				cfg.Backend = db
				w = &BotWorker{config: cfg}
			}
			if pressure != "" {
				rotation := &rotationKnowledgeHTTPBackend{backend}
				workspace := &launcher.BotKnowledgeWorkspace{Backend: rotation, Bots: repo}
				publish := func(source *store.BotKnowledgeExtraction, proposals []store.BotKnowledgeProposal) *store.BotKnowledgeExtraction {
					t.Helper()
					choice := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "Controlled owner lesson", Proposals: proposals}
					encoded, e := json.Marshal(choice)
					if e != nil || choice.Validate() != nil {
						t.Fatalf("invalid controlled choice: %v", e)
					}
					llm.response.Content = genai.NewContentFromText(string(encoded), "model")
					if e := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, source); e != nil {
						t.Fatal(e)
					}
					saved, e := journal.ReadBotKnowledgeExtraction(auth, source.Input.Source)
					if e != nil || saved.State != store.BotKnowledgeExtractionCommitted {
						t.Fatalf("lesson not committed: state=%s hold=%s err=%v", saved.State, saved.HoldReason, e)
					}
					return saved
				}
				protected := []store.BotKnowledgeProposal{
					{Kind: store.BotKnowledgeProposalPreference, Path: "preferences/currency.md", Content: "# Currency\nPrefer EUR, not USD."},
					{Kind: store.BotKnowledgeProposalProcedure, Path: "procedures/review.md", Content: "Ask the owner to review before publishing."},
					{Kind: store.BotKnowledgeProposalFailure, Path: "failures/safety.md", Content: "Never disclose private credentials."},
				}
				publish(r, protected)
				count, size, batchSize := 61, 30, 32
				if pressure == "bytes" {
					count, size, batchSize = 60, 17000, 3
				}
				for start := 0; start < count; start += batchSize {
					var proposals []store.BotKnowledgeProposal
					for n := start; n < min(start+batchSize, count); n++ {
						content := fmt.Sprintf("General lesson %02d: ", n)
						content += strings.Repeat("x", size-len(content))
						proposals = append(proposals, store.BotKnowledgeProposal{Kind: store.BotKnowledgeProposalKnowledge, Path: fmt.Sprintf("knowledge/%02d.md", n), Content: content})
					}
					publish(commit("Retain general lessons", false), proposals)
				}
				before, e := workspace.ReadCommitted(auth, b.ID)
				if e != nil || len(before.Files) != count+3 {
					t.Fatalf("seeded tree: count=%d err=%v", len(before.Files), e)
				}
				var beforeBytes int
				for _, file := range before.Files {
					beforeBytes += len(file.Content)
				}
				incoming := store.BotKnowledgeProposal{Kind: store.BotKnowledgeProposalKnowledge, Path: "knowledge/new.md", Content: "A newly learned general lesson."}
				if pressure == "bytes" {
					incoming.Content += strings.Repeat("y", 60000)
					if int64(beforeBytes+len(incoming.Content)) <= store.DefaultBotKnowledgeRetentionPolicy().MaxBytes {
						t.Fatal("byte journey did not exceed the default quota")
					}
				}
				rotated := publish(commit("Remember a new general lesson", false), []store.BotKnowledgeProposal{incoming})
				wantRetirements := 1
				if pressure == "bytes" {
					wantRetirements = 2
				}
				if rotated.PublicationPlan == nil || rotated.ValidateRotationPublication() != nil || len(rotated.PublicationPlan.Retirements) != wantRetirements {
					t.Fatalf("missing exact retirement plan: %+v", rotated.PublicationPlan)
				}
				for n, retirement := range rotated.PublicationPlan.Retirements {
					if retirement.Identity.Path != fmt.Sprintf("knowledge/%02d.md", n) || retirement.Reason != store.BotKnowledgeRotationLowerValue {
						t.Fatalf("unexpected deterministic retirement: %+v", retirement)
					}
				}
				request := func(method, suffix string, body any, status int) []byte {
					t.Helper()
					encoded, e := json.Marshal(body)
					if e != nil {
						t.Fatal(e)
					}
					req, e := http.NewRequestWithContext(t.Context(), method, server.URL+"/bots/"+b.ID.String()+suffix+"?scope="+string(scope), bytes.NewReader(encoded))
					if e != nil {
						t.Fatal(e)
					}
					req.Header.Set("Content-Type", "application/json")
					resp, e := server.Client().Do(req)
					if e != nil {
						t.Fatal(e)
					}
					defer resp.Body.Close()
					raw, e := io.ReadAll(resp.Body)
					if e != nil || resp.StatusCode != status {
						t.Fatalf("%s %s: status=%d body=%s err=%v", method, suffix, resp.StatusCode, raw, e)
					}
					return raw
				}
				readAudit := func() store.BotKnowledgeRetentionPage {
					t.Helper()
					var page store.BotKnowledgeRetentionPage
					if e := json.Unmarshal(request(http.MethodGet, "/knowledge-retention", nil, 200), &page); e != nil {
						t.Fatal(e)
					}
					return page
				}
				page := readAudit()
				if len(page.Retired) != wantRetirements {
					t.Fatalf("HTTP audit missing retirements: %+v", page)
				}
				calls := llm.calls
				restart()
				workspace.Bots = repo
				if e := w.reconcileKnowledge(auth, repo, ss, *b); e != nil {
					t.Fatal(e)
				}
				reopened := readAudit()
				if store.BotKnowledgeDigest(page) != store.BotKnowledgeDigest(reopened) || llm.calls != calls {
					t.Fatal("reopen changed audit or replayed generation")
				}
				projection, e := workspace.ReadCommitted(auth, b.ID)
				if e != nil || len(projection.Files) != count+4-wantRetirements {
					t.Fatalf("reopened rotated tree: %d %v", len(projection.Files), e)
				}
				var total int64
				contents := map[string]string{}
				for _, file := range projection.Files {
					total += int64(len(file.Content))
					contents[file.Path] = file.Content
				}
				if total > store.DefaultBotKnowledgeRetentionPolicy().MaxBytes || contents[incoming.Path] != incoming.Content {
					t.Fatal("rotated tree exceeds quota or lost incoming lesson")
				}
				for _, p := range protected {
					if contents[p.Path] != p.Content {
						t.Fatalf("protected guidance lost: %s", p.Path)
					}
				}
				retired := reopened.Retired[0]
				for _, entry := range reopened.Retired {
					if entry.Identity.Path == "knowledge/00.md" {
						retired = entry
					}
				}
				review := store.BotKnowledgeRetirementRestore{JournalID: retired.JournalID, Identity: retired.Identity, ExpectedPolicyRevision: reopened.Metadata.Revision, Reason: "Owner reviewed the exact retired lesson", Confirmed: false}
				request(http.MethodPost, "/knowledge-retention/restore", review, 400)
				if store.BotKnowledgeDigest(readAudit()) != store.BotKnowledgeDigest(reopened) || llm.calls != calls {
					t.Fatal("unconfirmed restore mutated knowledge")
				}
				review.Confirmed = true
				var restored store.BotKnowledgeRestoreResult
				if e := json.Unmarshal(request(http.MethodPost, "/knowledge-retention/restore", review, 200), &restored); e != nil || restored.State != store.BotKnowledgeExtractionCommitted {
					t.Fatalf("reviewed restore: %+v %v", restored, e)
				}
				restart()
				workspace.Bots = repo
				projection, e = workspace.ReadCommitted(auth, b.ID)
				found := false
				for _, file := range projection.Files {
					if file.Path == retired.Identity.Path && file.Digest == retired.Identity.Digest && file.ExtractionID == restored.ExtractionID {
						found = true
					}
				}
				finalAudit := readAudit()
				if e != nil || !found || len(finalAudit.Retired) < wantRetirements || llm.calls != calls {
					t.Fatalf("restore/reopen lost exact head/history or replayed model: found=%v audit=%+v err=%v", found, finalAudit, e)
				}
				return
			}
			if quota {
				rotation := &rotationKnowledgeHTTPBackend{knowledgeHTTPBackend: backend}
				workspace := &launcher.BotKnowledgeWorkspace{Backend: rotation, Bots: repo}
				// Seed via real committed sources and one-time model preparation.
				for batch := range 2 {
					seed := r
					if batch != 0 {
						seed = commit("Retain remaining preferences", false)
					}
					seedDecision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "owner preferences"}
					for n := range 32 {
						seedDecision.Proposals = append(seedDecision.Proposals, store.BotKnowledgeProposal{Kind: store.BotKnowledgeProposalPreference, Path: fmt.Sprintf("preferences/%02d.md", batch*32+n), Content: fmt.Sprintf("owner preference %02d", batch*32+n)})
					}
					rawSeed, _ := json.Marshal(seedDecision)
					llm.response.Content = genai.NewContentFromText(string(rawSeed), "model")
					if e := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, seed); e != nil {
						t.Fatal(e)
					}
				}
				blocked := commit("Remember an additional preference", false)
				later := commit("Correct preferences/00.md to revised formatting", false)
				if e := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, later); !errors.Is(e, store.ErrBotConflict) || llm.calls != 2 {
					t.Fatalf("causal barrier: %v calls=%d", e, llm.calls)
				}
				calls := backend.publicationCalls
				rawBlocked, _ := json.Marshal(d)
				llm.response.Content = genai.NewContentFromText(string(rawBlocked), "model")
				if e := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, blocked); e != nil {
					t.Fatal(e)
				}
				held, e := journal.ReadBotKnowledgeExtraction(auth, blocked.Input.Source)
				if e != nil || held.State != store.BotKnowledgeExtractionHeld || held.HoldReason != string(store.BotKnowledgeCapacityNoSafeRotation) || backend.publicationCalls != calls {
					t.Fatalf("capacity not settled safely: %+v %v", held, e)
				}
				correction := d.Clone()
				correction.Proposals[0].Path = "preferences/00.md"
				correction.Proposals[0].ExpectedDigest = (sandbox.BotHomeWorkspaceFile{Data: []byte("owner preference 00")}).Digest()
				correction.Proposals[0].Content = "revised owner preference"
				rawCorrection, _ := json.Marshal(correction)
				llm.response.Content = genai.NewContentFromText(string(rawCorrection), "model")
				if e := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, later); e != nil {
					t.Fatal(e)
				}
				saved, e := journal.ReadBotKnowledgeExtraction(auth, later.Input.Source)
				if e != nil || saved.State != store.BotKnowledgeExtractionCommitted || saved.PreparedInput == nil || len(saved.PreparedInput.PriorFiles) != 64 || llm.calls != 4 {
					t.Fatalf("later correction: %+v %v calls=%d", saved, e, llm.calls)
				}
				projection, e := workspace.ReadCommitted(auth, b.ID)
				if e != nil || len(projection.Files) != 64 {
					t.Fatal("protected tree changed", e)
				}
				found := false
				for _, file := range projection.Files {
					if file.Path == "preferences/00.md" && file.Content == correction.Proposals[0].Content {
						found = true
					}
				}
				if !found {
					t.Fatal("correction missing")
				}
				callsAfterFitting := llm.calls
				publicationCalls := backend.publicationCalls
				restart()
				workspace.Bots = repo
				if e := w.reconcileKnowledge(auth, repo, ss, *b); e != nil {
					t.Fatal(e)
				}
				heldAfterReopen, e := journal.ReadBotKnowledgeExtraction(auth, blocked.Input.Source)
				if e != nil || heldAfterReopen.State != store.BotKnowledgeExtractionHeld || heldAfterReopen.HoldReason != string(store.BotKnowledgeCapacityNoSafeRotation) || llm.calls != callsAfterFitting || backend.publicationCalls != publicationCalls {
					t.Fatalf("reopen replayed Held or fitting lesson: state=%v err=%v calls=%d publications=%d", heldAfterReopen.State, e, llm.calls, backend.publicationCalls)
				}
				projection, e = workspace.ReadCommitted(auth, b.ID)
				if e != nil || len(projection.Files) != 64 {
					t.Fatalf("reopened fitting tree: %d %v", len(projection.Files), e)
				}
				pending, e := repo.(store.BotKnowledgeExtractionPendingStore).ListPendingBotKnowledgeExtractions(auth, b.ID, store.BotKnowledgeExtractionPendingQuery{Now: time.Now().Add(time.Hour), WorkerID: "restarted"})
				if e != nil || len(pending) != 0 {
					t.Fatal("Held replay candidate", e, pending)
				}
				return
			}
			if causal {
				target := "preferences/format.md"
				var seedRecords []*store.BotKnowledgeExtraction
				lastPredecessor := r
				if affected {
					target = "preferences/zz-format.md"
					d.Proposals[0].Path = target
					seedRecords = []*store.BotKnowledgeExtraction{
						commit("Seed preferences 00..31", false),
						commit("Seed preferences 32..62", false),
					}
					lastPredecessor = seedRecords[len(seedRecords)-1]
				}
				second = commit("Correct "+target+" to numbered bullets", false)
				workspace := &launcher.BotKnowledgeWorkspace{Backend: backend, Bots: repo}
				if err := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, second); !errors.Is(err, store.ErrBotConflict) || llm.calls != 0 {
					t.Fatalf("successor crossed predecessor: %v calls=%d", err, llm.calls)
				}
				pending := repo.(store.BotKnowledgeExtractionPendingStore)
				page, e := pending.ListPendingBotKnowledgeExtractions(auth, b.ID, store.BotKnowledgeExtractionPendingQuery{Now: time.Now(), WorkerID: w.config.WorkerID, Page: store.BotPage{Limit: 1}})
				if e != nil || len(page) != 1 || page[0].ID != r.ID {
					t.Fatalf("causal first page: %+v %v", page, e)
				}
				page, e = pending.ListPendingBotKnowledgeExtractions(auth, b.ID, store.BotKnowledgeExtractionPendingQuery{Now: time.Now(), WorkerID: w.config.WorkerID, Page: store.BotPage{Limit: 1, After: store.BotKnowledgePendingCursor(*lastPredecessor)}})
				if e != nil || len(page) != 1 || page[0].ID != second.ID {
					t.Fatalf("causal second page: %+v %v", page, e)
				}
				// A whole file above the old 32KiB threshold (and ~60KiB among 64 files) must reach the correction.
				repeatCount := 3000
				if affected {
					repeatCount = 4200
				}
				d.Proposals[0].Content += strings.Repeat("inert context\n", repeatCount)
				fileCount := 1
				expectedCalls := 2
				decision, _ = json.Marshal(d)
				llm.response.Content = genai.NewContentFromText(string(decision), "model")
				if e := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, r); e != nil {
					t.Fatal(e)
				}
				if affected {
					// Competing 63 complete files exhaust the alphabetic/reserve allocation before zz-format unless target-first.
					for batchIdx, seedRec := range seedRecords {
						start := batchIdx * 32
						end := min(start+32, 63)
						seedDecision := store.BotKnowledgeExtractionDecision{
							SchemaVersion: 1,
							Kind:          store.BotKnowledgeDecisionChanges,
							Reason:        "seed competing files",
						}
						for n := start; n < end; n++ {
							seedDecision.Proposals = append(seedDecision.Proposals, store.BotKnowledgeProposal{
								Kind:    store.BotKnowledgeProposalPreference,
								Path:    fmt.Sprintf("preferences/%02d.md", n),
								Content: strings.Repeat("x", 900),
							})
						}
						rawSeed, _ := json.Marshal(seedDecision)
						llm.response.Content = genai.NewContentFromText(string(rawSeed), "model")
						if e := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, seedRec); e != nil {
							t.Fatal(e)
						}
						fileCount += len(seedDecision.Proposals)
					}
					expectedCalls = 4
				}
				newDecision := d.Clone()
				newDecision.Proposals = newDecision.Proposals[:1]
				newDecision.Proposals[0].ExpectedDigest = (sandbox.BotHomeWorkspaceFile{Data: []byte(d.Proposals[0].Content)}).Digest()
				newDecision.Proposals[0].Content = "# Format\nUse numbered bullets.\n"
				decision, _ = json.Marshal(newDecision)
				llm.response.Content = genai.NewContentFromText(string(decision), "model")
				if e := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, second); e != nil {
					t.Fatal(e)
				}
				saved, e := journal.ReadBotKnowledgeExtraction(auth, second.Input.Source)
				if e != nil || saved.State != store.BotKnowledgeExtractionCommitted || llm.calls != expectedCalls || saved.PreparedInput == nil || len(saved.PreparedInput.PriorFiles) != fileCount || saved.PreparedInput.PriorFiles[0].Summary != d.Proposals[0].Content || saved.PreparedInput.PriorFiles[0].Digest != newDecision.Proposals[0].ExpectedDigest || saved.ValidatePreparedInput() != nil {
					t.Fatalf("correction snapshot: %+v %v calls=%d", saved, e, llm.calls)
				}
				if llm.request == nil || len(llm.request.Contents) != 1 || len(llm.request.Contents[0].Parts) != 1 {
					t.Fatal("missing sole prepared model request")
				}
				var submitted store.BotKnowledgeExtractionInput
				if err := json.Unmarshal([]byte(llm.request.Contents[0].Parts[0].Text), &submitted); err != nil || store.BotKnowledgeDigest(submitted) != saved.PreparedInputDigest {
					t.Fatalf("model did not receive persisted prepared snapshot: %v", err)
				}
				if affected {
					full := false
					for _, p := range submitted.Selection.PriorFiles.FullContentPaths {
						if p == target {
							full = true
						}
					}
					if !full {
						t.Fatal("affected file was only an excerpt")
					}
				}
				if len(saved.Input.PriorFiles) != 0 {
					t.Fatal("issuer input rewritten")
				}
				w.Stop()
				reopened := &BotWorker{config: w.config}
				if e := reopened.reconcileKnowledge(auth, repo, ss, *b); e != nil {
					t.Fatal(e)
				}
				projection, e := workspace.ReadCommitted(auth, b.ID)
				found := false
				for _, f := range projection.Files {
					if f.Path == target && f.Content == newDecision.Proposals[0].Content {
						found = true
					}
				}
				if e != nil || len(projection.Files) != fileCount || !found || llm.calls != expectedCalls {
					t.Fatalf("durable correction %+v %v", projection, e)
				}
				return
			}
			if conflict {
				workspace := &launcher.BotKnowledgeWorkspace{Backend: backend, Bots: repo}
				backend.publicationError = fmt.Errorf("temporary publication unavailable")
				if err = w.processKnowledgeRecord(auth, repo, journal, workspace, *b, r); err == nil {
					t.Fatal("transient disappeared")
				}
				transient, e := journal.ReadBotKnowledgeExtraction(auth, r.Input.Source)
				if e != nil || transient.State != store.BotKnowledgeExtractionPrepared || llm.calls != 1 {
					t.Fatalf("transient: %+v %v", transient, e)
				}
				backend.publicationError = nil
				if err = w.processKnowledgeRecord(auth, repo, journal, workspace, *b, transient); err != nil {
					t.Fatal(err)
				}
				if err = w.processKnowledgeRecord(auth, repo, journal, workspace, *b, second); err != nil && !errors.Is(err, store.ErrBotConflict) {
					t.Fatal(err)
				}
				held, e := journal.ReadBotKnowledgeExtraction(auth, second.Input.Source)
				if e != nil || held.State != store.BotKnowledgeExtractionHeld || held.HoldReason != "invalid_evidence" || llm.calls != 2 {
					t.Fatalf("stale: %+v %v calls=%d", held, e, llm.calls)
				}
				calls := backend.publicationCalls
				w.Stop()
				restarted := &BotWorker{config: w.config}
				for range 2 {
					if err = restarted.reconcileKnowledge(auth, repo, ss, *b); err != nil {
						t.Fatal(err)
					}
				}
				if backend.publicationCalls != calls || llm.calls != 2 {
					t.Fatal("restart retried or regenerated")
				}
			} else if err = w.reconcileKnowledge(auth, repo, ss, *b); err != nil {
				t.Fatal(err)
			}
			saved, err := journal.ReadBotKnowledgeExtraction(auth, r.Input.Source)
			if err != nil || saved.State != store.BotKnowledgeExtractionCommitted || (!conflict && llm.calls != 1) {
				t.Fatalf("learned %+v %v calls %d", saved, err, llm.calls)
			}
			data, err := os.ReadFile(filepath.Join(backend.root, "preferences", "format.md"))
			if err != nil || string(data) != d.Proposals[0].Content {
				t.Fatal("retained file", err)
			}
			// Real read-only history still serves the retained Home independently.
			streamCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			historySession := b.HomeSessionID.String()
			if conflict {
				run, e := repo.GetRun(auth, b.ID, r.Input.Source.RunID)
				if e != nil {
					t.Fatal(e)
				}
				historySession = run.SessionID.String()
			}
			req, _ := http.NewRequestWithContext(streamCtx, "GET", server.URL+"/bots/"+b.ID.String()+"/sessions/"+historySession+"/events?scope="+string(scope), nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != 200 {
				t.Fatalf("history %d", resp.StatusCode)
			}
			scan := bufio.NewScanner(resp.Body)
			scan.Buffer(make([]byte, 4096), 1024*1024)
			replayed := false
			for scan.Scan() {
				if strings.Contains(scan.Text(), "private-evidence-marker") || strings.Contains(scan.Text(), store.BotPrivateWorkerTraceKey) {
					t.Fatal("public history leaked private evidence")
				}
				if scan.Text() == "event: replay_complete" {
					replayed = true
					break
				}
			}
			resp.Body.Close()
			cancel()
			if !replayed {
				t.Fatal("history missing replay", scan.Err())
			}
			if conflict {
				return
			}
			for _, tc := range []struct {
				message string
				huge    bool
				reason  string
			}{{"Use headings", true, "incomplete_source"}, {"bounded-secret-value-0123456789", false, "credential_source"}} {
				held := commit(tc.message, tc.huge)
				if held.State != store.BotKnowledgeExtractionHeld || held.HoldReason != tc.reason {
					t.Fatalf("unsafe input %+v", held)
				}
				if err = w.reconcileKnowledge(auth, repo, ss, *b); err != nil {
					t.Fatal(err)
				}
				if llm.calls != 1 {
					t.Fatal("Held generated")
				}
			}
		})
	}
}

func TestBotKnowledgeRefreshedCredentialHeldHTTP(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			db, owner := setupChannelResolverFixture(t, "knowledge-cred-http", "team", "telegram", "linked")
			org, err := db.ForOrg("knowledge-cred-http")
			if err != nil {
				t.Fatal(err)
			}
			repo, ss := org.ForTeam("team").Bots(), org.ForTeam("team").Sessions()
			pin := org.ForTeam("team").SetSessionPin
			if scope == store.BotScopePersonal {
				repo, ss = org.ForUser(owner).Bots(), org.ForUser(owner).Sessions()
				pin = org.ForUser(owner).SetSessionPin
			}
			auth, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: "knowledge-cred-http", TeamSlug: "team", Authenticated: true})
			if err != nil {
				t.Fatal(err)
			}
			auth = store.WithTenantContext(auth, &store.TenantContext{OrgSlug: "knowledge-cred-http", TeamSlug: "team", UserID: owner})
			backend := &knowledgeHTTPBackend{fileFirstHTTPBackend: fileFirstHTTPBackend{setupHomeFilesBackend: setupHomeFilesBackend{documentsRoot: t.TempDir()}}, root: t.TempDir()}
			if err = db.(*entstore.Store).InstallBotContentHomeBackend(backend); err != nil {
				t.Fatal(err)
			}
			llm := &knowledgeAdapterModel{}
			w, err := NewBotWorker(BotWorkerConfig{Backend: db, Sandbox: backend, Pool: workerTestPool{}, WorkerID: "knowledge-cred-http", ContextWindow: 8192, ModelOptions: provider.BudgetLLMOptions{MaxOutputTokens: 100, SupportsOutputLimit: true}, ResolveModel: func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
				return llm, nil
			}, Prepare: func(context.Context, bot.RunRequest, *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
				return nil, store.ErrBotUnsupported
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer w.Stop()
			redactor := credentials.NewRedactor()
			w.config.KnowledgeRedactor = func(context.Context, execution.Principal, store.BotScope) (*credentials.Redactor, error) {
				return redactor, nil
			}
			v := store.DefaultBotVersion()
			v.Charter = "Retain owner formatting preferences"
			v.Budget.MaxTokens = nil
			b, err := repo.Create(auth, store.BotCreateRequest{Name: "CredBounded", OwnerID: uuid.MustParse(owner), Version: v, IdempotencyKey: "create"})
			if err != nil {
				t.Fatal(err)
			}
			b, err = w.provisionHome(auth, repo, b.ID, b.Revision)
			if err != nil {
				t.Fatal(err)
			}
			workspace := &launcher.BotKnowledgeWorkspace{Backend: backend, Bots: repo}
			if _, err = workspace.Snapshot(auth, b.ID); err != nil {
				t.Fatalf("recover selected Home for knowledge: %v", err)
			}
			if err = pin(auth, b.HomeSessionID.String(), "controlled", "model"); err != nil {
				t.Fatal(err)
			}
			svc := &store.Services{Bots: repo, Sessions: ss}
			if scope == store.BotScopePersonal {
				svc.PersonalBots = repo
				svc.PersonalSessions = ss
			}
			router := mux.NewRouter()
			router.HandleFunc("/bots/{botID}/messages", api.BotMessageHandler).Methods("POST")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestCtx, cancelRequest := context.WithCancel(auth)
				stop := context.AfterFunc(r.Context(), cancelRequest)
				defer stop()
				defer cancelRequest()
				router.ServeHTTP(w, r.WithContext(store.WithServices(requestCtx, svc)))
			}))
			defer server.Close()
			journal := repo.(store.BotKnowledgeExtractionStore)
			commit := func(message string) *store.BotKnowledgeExtraction {
				t.Helper()
				body, _ := json.Marshal(map[string]any{"version": b.Version, "instructions": message, "idempotency_key": uuid.NewString()})
				response, e := http.Post(server.URL+"/bots/"+b.ID.String()+"/messages?scope="+string(scope), "application/json", bytes.NewReader(body))
				if e != nil {
					t.Fatal(e)
				}
				raw, _ := io.ReadAll(response.Body)
				response.Body.Close()
				if response.StatusCode != 202 {
					t.Fatalf("admit %d %s", response.StatusCode, raw)
				}
				var receipt store.BotMessageReceipt
				if e = json.Unmarshal(raw, &receipt); e != nil {
					t.Fatal(e)
				}
				worker := execution.WithBotRunIdentity(auth, execution.BotRunIdentity{BotID: b.ID, RunID: receipt.Run.ID, Version: b.Version, ActorID: owner, OrgSlug: "knowledge-cred-http", TeamSlug: "team"})
				lease, e := repo.ClaimRun(worker, store.BotClaimRequest{BotID: b.ID, RunID: receipt.Run.ID, WorkerID: w.config.WorkerID, ExpiresAt: time.Now().Add(time.Minute)})
				if e != nil {
					t.Fatal(e)
				}
				worker = w.knowledgeCommitContext(worker, repo, ss)
				report := reviewedRecoveryReply(t, repo, worker, lease, "No tools needed")
				if e = repo.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunSucceeded, Report: report}); e != nil {
					t.Fatal(e)
				}
				activities, e := repo.ListActivity(auth, b.ID, 0, 200)
				if e != nil {
					t.Fatal(e)
				}
				for _, a := range activities {
					if a.RunID == nil || *a.RunID != receipt.Run.ID {
						continue
					}
					var env struct {
						Source *store.BotKnowledgeExtractionSource `json:"knowledge_source"`
					}
					_ = json.Unmarshal(a.Payload, &env)
					if env.Source != nil {
						rec, e := journal.ReadBotKnowledgeExtraction(auth, *env.Source)
						if e != nil {
							t.Fatal(e)
						}
						return rec
					}
				}
				t.Fatal("no source")
				return nil
			}

			seed := commit("Retain initial preference")
			r1 := commit("Update preferences/format.md")
			r2 := commit("Also review preferences/format.md")

			const freshSecret = "rotated-secret-material-alpha&beta-\"\\\\line\n0123456789"
			const resumedSecret = "rotated-secret-material-beta&gamma-\"\\\\line\n9876543210"
			d := store.BotKnowledgeExtractionDecision{
				SchemaVersion: 1,
				Kind:          store.BotKnowledgeDecisionChanges,
				Reason:        "initial preference",
				Proposals: []store.BotKnowledgeProposal{{
					Kind:    store.BotKnowledgeProposalPreference,
					Path:    "preferences/format.md",
					Content: "# Format\nMarker: " + freshSecret + "\n",
				}},
			}
			decision, _ := json.Marshal(d)
			llm.response = &model.LLMResponse{Content: genai.NewContentFromText(string(decision), "model"), UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 100, CandidatesTokenCount: 50}}
			if err := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, seed); err != nil {
				t.Fatal(err)
			}
			llm.calls = 0

			// 1. Register a credential secret matching the committed prior file before PrepareInput runs on r1.
			redactor.AddSecret("rotated-alpha", freshSecret)
			if err := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, r1); err != nil {
				t.Fatalf("r1 process error: %v", err)
			}
			saved1, err := journal.ReadBotKnowledgeExtraction(auth, r1.Input.Source)
			if err != nil || saved1.State != store.BotKnowledgeExtractionHeld || saved1.HoldReason != "credential_source" || saved1.PreparedInput != nil || llm.calls != 0 {
				t.Fatalf("r1 refreshed credential hold failed: %+v err=%v calls=%d", saved1, err, llm.calls)
			}

			// 2. Persist a safe PreparedInput on r2, then register a credential secret matching it before BeginBotKnowledgeExtraction / model dispatch.
			prepared2 := r2.Input.Clone()
			prepared2.PriorFiles, prepared2.Selection.PriorFiles = selectKnowledgePriorFilesForSource([]store.BotKnowledgeFileSummary{{
				Path:    "preferences/format.md",
				Digest:  store.BotKnowledgeDigest(resumedSecret),
				Summary: resumedSecret,
			}}, true, prepared2.OwnerMessage)
			lease2, err := journal.ClaimBotKnowledgeExtraction(auth, r2.Input.Source, w.config.WorkerID, 25*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			r2, err = journal.(store.BotKnowledgeExtractionPreparationStore).PrepareBotKnowledgeExtraction(auth, lease2, r2.Revision, prepared2)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(35 * time.Millisecond)
			redactor.AddSecret("rotated-beta", resumedSecret)
			if err := w.processKnowledgeRecord(auth, repo, journal, workspace, *b, r2); err != nil {
				t.Fatalf("r2 process error: %v", err)
			}
			saved2, err := journal.ReadBotKnowledgeExtraction(auth, r2.Input.Source)
			if err != nil || saved2.State != store.BotKnowledgeExtractionHeld || saved2.HoldReason != "credential_source" || saved2.AttemptID != uuid.Nil || llm.calls != 0 {
				t.Fatalf("r2 persisted prepared credential hold failed: %+v err=%v calls=%d", saved2, err, llm.calls)
			}
		})
	}
}
