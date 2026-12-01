package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type knowledgeHTTPBackend struct {
	fileFirstHTTPBackend
	root string
}

func (b *knowledgeHTTPBackend) SnapshotBotKnowledge(_ context.Context, _ *sandbox.BotHomeBinding) ([]store.BotKnowledgeFileSummary, error) {
	data, err := os.ReadFile(filepath.Join(b.root, "preferences", "format.md"))
	if os.IsNotExist(err) {
		return []store.BotKnowledgeFileSummary{}, nil
	}
	if err != nil {
		return nil, err
	}
	return []store.BotKnowledgeFileSummary{{Path: "preferences/format.md", Summary: string(data), Digest: (sandbox.BotHomeWorkspaceFile{Data: data}).Digest()}}, nil
}
func (b *knowledgeHTTPBackend) PublishBotKnowledge(c context.Context, h *sandbox.BotHomeBinding, l store.BotKnowledgeExtractionLease, r store.BotKnowledgeExtraction, check func(context.Context) error) ([]store.BotKnowledgeFileReadback, error) {
	if err := check(c); err != nil {
		return nil, err
	}
	out := []store.BotKnowledgeFileReadback{}
	for _, p := range r.Decision.Proposals {
		if p.Path != "preferences/format.md" {
			return nil, store.ErrBotForbidden
		}
		old, err := b.SnapshotBotKnowledge(c, h)
		if err != nil {
			return nil, err
		}
		digest := ""
		if len(old) > 0 {
			digest = old[0].Digest
		}
		if digest != p.ExpectedDigest {
			return nil, store.ErrBotConflict
		}
		if err = os.MkdirAll(filepath.Join(b.root, "preferences"), 0700); err != nil {
			return nil, err
		}
		if err = check(c); err != nil {
			return nil, err
		}
		if err = os.WriteFile(filepath.Join(b.root, p.Path), []byte(p.Content), 0600); err != nil {
			return nil, err
		}
		out = append(out, store.BotKnowledgeFileReadback{Path: p.Path, Digest: (sandbox.BotHomeWorkspaceFile{Data: []byte(p.Content)}).Digest()})
	}
	return out, nil
}
func (b *knowledgeHTTPBackend) VerifyBotKnowledge(c context.Context, h *sandbox.BotHomeBinding, _ store.BotKnowledgeExtractionLease, _ store.BotKnowledgeExtraction, out []store.BotKnowledgeFileReadback) error {
	files, err := b.SnapshotBotKnowledge(c, h)
	if err != nil {
		return err
	}
	if len(files) != len(out) {
		return store.ErrBotConflict
	}
	for n := range files {
		if files[n].Path != out[n].Path || files[n].Digest != out[n].Digest {
			return store.ErrBotConflict
		}
	}
	return nil
}

// Real HTTP admission/history, scoped SQLite commit, controlled generation and
// retained bytes; no external provider or Docker prerequisite.
func TestKnowledgeInputLargeHomeHTTP(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			db, owner := setupChannelResolverFixture(t, "knowledge-http", "team", "telegram", "linked")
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
			if err = pin(auth, b.HomeSessionID.String(), "controlled", "model"); err != nil {
				t.Fatal(err)
			}
			for n := range 100 {
				row := knowledgeSelectionEvent(int64(n), fmt.Sprintf("old-%d", n), "old", "", genai.NewPartFromText(strings.Repeat("historical ", 400)))
				if err = ss.AppendFleetEvent(auth, b.HomeSessionID.String(), row.Event); err != nil {
					t.Fatal(err)
				}
			}
			svc := &store.Services{Bots: repo, Sessions: ss}
			if scope == store.BotScopePersonal {
				svc.PersonalBots = repo
				svc.PersonalSessions = ss
			}
			router := mux.NewRouter()
			router.HandleFunc("/bots/{botID}/messages", api.BotMessageHandler).Methods("POST")
			router.HandleFunc("/bots/{botID}/sessions/{sessionID}/events", api.BotEventsHandler).Methods("GET")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				router.ServeHTTP(w, r.WithContext(store.WithServices(auth, svc)))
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
			raw, _ := json.Marshal(r.Input)
			if r.State != store.BotKnowledgeExtractionPending || len(raw) > store.BotKnowledgeExtractionMaxInputBytes || !r.Input.Selection.RecentHome.OmittedBefore {
				t.Fatalf("not bounded pending %+v bytes %d", r, len(raw))
			}
			d := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "owner correction", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalPreference, Path: "preferences/format.md", Content: "# Format\nUse compact bullets.\n"}}}
			decision, _ := json.Marshal(d)
			llm.response = &model.LLMResponse{Content: genai.NewContentFromText(string(decision), "model"), UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 100, CandidatesTokenCount: 50}}
			if err = w.reconcileKnowledge(auth, repo, ss, *b); err != nil {
				t.Fatal(err)
			}
			saved, err := journal.ReadBotKnowledgeExtraction(auth, r.Input.Source)
			if err != nil || saved.State != store.BotKnowledgeExtractionCommitted || llm.calls != 1 {
				t.Fatalf("learned %+v %v calls %d", saved, err, llm.calls)
			}
			data, err := os.ReadFile(filepath.Join(backend.root, "preferences", "format.md"))
			if err != nil || string(data) != d.Proposals[0].Content {
				t.Fatal("retained file", err)
			}
			// Real read-only history still serves the retained Home independently.
			streamCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(streamCtx, "GET", server.URL+"/bots/"+b.ID.String()+"/sessions/"+b.HomeSessionID.String()+"/events?scope="+string(scope), nil)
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
