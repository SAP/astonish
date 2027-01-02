package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/store"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/adk/tool/toolconfirmation"
	"google.golang.org/genai"
)

type distillHTTPToolContext struct {
	tool.Context
	base    context.Context
	session string
}

func (c distillHTTPToolContext) ToolConfirmation() *toolconfirmation.ToolConfirmation { return nil }
func (c distillHTTPToolContext) Value(k any) any                                      { return c.base.Value(k) }
func (c distillHTTPToolContext) Deadline() (time.Time, bool)                          { return c.base.Deadline() }
func (c distillHTTPToolContext) Done() <-chan struct{}                                { return c.base.Done() }
func (c distillHTTPToolContext) Err() error                                           { return c.base.Err() }
func (c distillHTTPToolContext) SessionID() string                                    { return c.session }
func (c distillHTTPToolContext) FunctionCallID() string                               { return "distill-fixture" }

// Scoped Chat exposes team resources even for a personal conversation. Seed real
// execution membership; platform superadmin transport claims are not membership.
func setupScopedChatHTTPAcceptance(t *testing.T, script *MockLLM, tools []tool.Tool) *memoryHTTPAcceptance {
	t.Helper()
	// The common HTTP fixture now provisions real execution membership.
	return setupMemoryHTTPAcceptance(t, script, tools)
}

// Non-plan factory fixtures still honor the trusted construction handshake. Their
// verifier fails closed; executable plan coverage lives in launcher HTTP tests.
func initializeFixtureChatPlan(req StudioChatRuntimeRequest) error {
	if req.PlanInitializer == nil {
		return errors.New("missing transport plan initializer")
	}
	_, err := req.PlanInitializer(func(string) (int, string, error) {
		return -1, "", errors.New("fixture has no guarded shell")
	})
	return err
}

func TestStudioChatHTTPDistillUsesScopedRuntime(t *testing.T) {
	env := setupScopedChatHTTPAcceptance(t, NewMockLLM(TextTurn("unused")), nil)
	cm := GetChatManager()
	if err := cm.ensureReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	created, err := cm.components.SessionService.Create(t.Context(), &session.CreateRequest{AppName: studioChatAppName, UserID: env.UserID})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	cm.components.RuntimeFactory = func(ctx context.Context, req StudioChatRuntimeRequest) (*StudioChatRuntime, error) {
		calls.Add(1)
		return nil, errors.New("current distill runtime denied")
	}
	events := consumeMemoryAcceptanceSSE(t, env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{SessionID: created.Session.ID(), Message: "/distill"}, memoryIdentityAdmin))
	if calls.Load() != 1 {
		t.Fatalf("distill bypassed current scoped runtime: calls=%d events=%+v", calls.Load(), events)
	}
	assertHasEvent(t, events, "error")
}

func TestStudioChatHTTPDistillReviewCurrentAttempt(t *testing.T) {
	firstModel := NewMockLLM(TextTurn("```yaml\nname: retained\nnodes: []\n```"))
	env := setupScopedChatHTTPAcceptance(t, firstModel, nil)
	cm := GetChatManager()
	if err := cm.ensureReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	svc := cm.components.SessionService
	created, err := svc.Create(t.Context(), &session.CreateRequest{AppName: studioChatAppName, UserID: env.UserID})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID()
	for i, content := range []*genai.Content{
		{Role: "user", Parts: []*genai.Part{{Text: "inspect fixture"}}},
		{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "read_file", Args: map[string]any{"path": "fixture"}}}}},
		{Role: "tool", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{Name: "read_file", Response: map[string]any{"content": "fixture"}}}}},
	} {
		ev := session.NewEvent("fixture")
		ev.ID = fmt.Sprintf("fixture-%d", i)
		ev.Author = "agent"
		if i == 0 {
			ev.Author = "user"
		}
		ev.LLMResponse.Content = content
		if err := svc.AppendEvent(t.Context(), created.Session, ev); err != nil {
			t.Fatal(err)
		}
	}
	var attempts, cleanups, runs, toolRuns atomic.Int32
	cleanupRelease := make(chan struct{}, 1)
	cleanupDone := make(chan int32, 1)
	t.Cleanup(func() { close(cleanupRelease) })
	cm.components.ChatAgent.FlowDistiller = &agent.FlowDistiller{LLM: func(context.Context, string) (string, error) {
		t.Error("bootstrap distiller called")
		return "", errors.New("stale")
	}}
	cm.components.RuntimeFactory = func(ctx context.Context, req StudioChatRuntimeRequest) (*StudioChatRuntime, error) {
		n := attempts.Add(1)
		if err := initializeFixtureChatPlan(req); err != nil {
			return nil, err
		}
		currentTool, err := functiontool.New(functiontool.Config{Name: "distill_fixture", Description: "Attempt-local distillation fixture"}, func(tc tool.Context, args map[string]any) (map[string]any, error) {
			p, ok := execution.PrincipalFromContext(tc)
			if n != 2 || !ok || p.Subject != env.UserID || tc.SessionID() != id {
				return nil, fmt.Errorf("stale or foreign tool: attempt=%d owner=%+v", n, p)
			}
			toolRuns.Add(1)
			return map[string]any{"output": "fresh callback"}, nil
		})
		if err != nil {
			return nil, err
		}
		a := agent.NewChatAgent(req.LLM, []tool.Tool{currentTool}, nil, req.SessionService, &agent.SystemPromptBuilder{}, false, true)
		a.FlowDistiller = &agent.FlowDistiller{LLM: makeLLMFuncFromModel(req.LLM)}
		a.FlowRunner = func(ctx context.Context, yaml string, _ map[string]string) (*agent.DryRunExecResult, error) {
			p, ok := execution.PrincipalFromContext(ctx)
			if n != 2 || !ok || p.Subject != env.UserID || !strings.Contains(yaml, "retained") {
				t.Errorf("stale/unscoped dry run: attempt=%d owner=%+v yaml=%s", n, p, yaml)
			}
			result, err := a.Tools[0].(interface {
				Run(tool.Context, any) (map[string]any, error)
			}).Run(distillHTTPToolContext{base: ctx, session: id}, map[string]any{})
			if err != nil {
				return nil, err
			}
			runs.Add(1)
			return &agent.DryRunExecResult{Success: true, Output: fmt.Sprint(result["output"])}, nil
		}
		return &StudioChatRuntime{ChatAgent: a, Cleanup: func() {
			// Force SSE done to arrive before cleanup completes, as it can in CI.
			<-cleanupRelease
			cleanups.Add(1)
			cleanupDone <- n
		}}, nil
	}
	turn := func(msg string) []ChatEvent {
		before := attempts.Load()
		events := consumeMemoryAcceptanceSSE(t, env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{SessionID: id, Message: msg}, memoryIdentityAdmin))
		if attempts.Load() > before {
			// A framed done event is not a handler-return barrier. Wait for the
			// attempt's deferred cleanup before asserting counts or swapping models.
			cleanupRelease <- struct{}{}
			select {
			case n := <-cleanupDone:
				if n != before+1 {
					t.Fatalf("cleaned up attempt %d, want %d", n, before+1)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("attempt %d did not clean up", before+1)
			}
		}
		return events
	}
	assertHasEvent(t, turn("/distill"), "distill_preview")
	cm.components.LLM = NewMockLLM(TextTurn("TEST"), TextTurn("Current model assessed fresh callback."))
	events := turn("yes")
	raw, _ := json.Marshal(events)
	if !strings.Contains(string(raw), "Current model assessed fresh callback") || runs.Load() != 1 || toolRuns.Load() != 1 || attempts.Load() != 2 || cleanups.Load() != 2 {
		t.Fatalf("fresh attempt not used: %s calls=%d runs=%d cleanup=%d", raw, attempts.Load(), runs.Load(), cleanups.Load())
	}
	cm.components.LLM = NewMockLLM(TextTurn("MODIFY"), TextTurn("```yaml\nname: revised\nnodes: []\n```"))
	modified := assertHasEvent(t, turn("change the flow name"), "distill_preview")
	if !strings.Contains(toString(modified.Data["yaml"]), "revised") || attempts.Load() != 3 || cleanups.Load() != 3 {
		t.Fatal("modification used stale attempt")
	}
	foreign := env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{SessionID: id, Message: "__distill_test_run__"}, memoryIdentityForeign)
	foreign.Body.Close()
	if foreign.StatusCode < 400 || attempts.Load() != 3 {
		t.Fatal("foreign review action reached factory")
	}
	cm.forgetConversationState(id)
	assertHasEvent(t, turn("__distill_test_run__"), "error")
	if attempts.Load() != 3 || runs.Load() != 1 {
		t.Fatal("expired review executed")
	}
	if cm.components.ChatAgent.HasPendingDistillReview(id) {
		t.Fatal("deleted review retained")
	}
}

func TestStudioChatHTTPDistillManagerResetClosesState(t *testing.T) {
	setupMemoryHTTPAcceptance(t, NewMockLLM(TextTurn("unused")), nil)
	cm := GetChatManager()
	if err := cm.ensureReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	owner := cm.components.ChatAgent
	attempt := &agent.ChatAgent{}
	attempt.ShareConversationState(owner)
	attempt.SetPendingTutorialBlueprint("retained", &agent.TutorialBlueprintPending{Markdown: "draft"})
	if !owner.HasPendingTutorialBlueprint("retained") {
		t.Fatal("fixture state was not shared")
	}
	cm.Reset()
	if attempt.HasPendingTutorialBlueprint("retained") || cm.components != nil {
		t.Fatal("manager reset did not fence retained attempts")
	}
}

type chatAdmissionPlatform struct {
	store.PlatformStore
	users store.UserStore
}

func (s *chatAdmissionPlatform) Users() store.UserStore { return s.users }

type chatAdmissionRevokingUsers struct {
	store.UserStore
	calls atomic.Int32
}

func (s *chatAdmissionRevokingUsers) GetByID(ctx context.Context, id string) (*store.User, error) {
	// Preflight and Build each perform an independent directory read; fail Bind.
	if s.calls.Add(1) > 2 {
		return nil, errors.New("directory became unavailable after input construction")
	}
	return s.UserStore.GetByID(ctx, id)
}

type chatWorkspaceDeniedSessions struct {
	store.SessionStore
}

func (s *chatWorkspaceDeniedSessions) GetSessionFileBinding(context.Context, string) (*store.FileStorageBinding, error) {
	return nil, errors.New("private workspace failure detail")
}

func (s *chatWorkspaceDeniedSessions) BindSessionFiles(context.Context, string, store.FileStorageBinding) (*store.FileStorageBinding, error) {
	return nil, errors.New("must not fall back to a replacement binding")
}

type chatBuildBindingSkills struct {
	store.SkillStore
	observe func(context.Context)
}

func (s *chatBuildBindingSkills) LoadAll(ctx context.Context) ([]store.Skill, error) {
	s.observe(ctx)
	return nil, nil
}

type chatAdmissionWorkspacePool struct {
	sandbox.ToolNodePool
	binding *store.FileStorageBinding
}

func (p *chatAdmissionWorkspacePool) BindSessionWorkspace(id string, b store.FileStorageBinding) error {
	if id != b.ResourceID {
		return store.ErrSessionFileConflict
	}
	p.binding = b.Clone()
	return nil
}

func TestStudioChatHTTPBuildObservesImmutableBindingBeforeFactory(t *testing.T) {
	env := setupScopedChatHTTPAcceptance(t, NewMockLLM(TextTurn("must not run")), nil)
	cm := GetChatManager()
	if err := cm.ensureReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	pool := &chatAdmissionWorkspacePool{ToolNodePool: cm.components.SandboxPool}
	cm.components.SandboxPool = pool
	env.Services.SessionFilesFactory = func(context.Context, *store.Services) (store.SessionFiles, error) {
		return &sessionHTTPFiles{}, nil
	}
	var builds, factories atomic.Int32
	env.Services.PlatformSkills = &chatBuildBindingSkills{observe: func(ctx context.Context) {
		builds.Add(1)
		if pool.binding == nil {
			t.Error("runtime Build prepared skills before immutable storage admission/mount")
			return
		}
		bs := env.Services.PersonalSessions.(store.SessionFileBindingStore)
		fileCtx := store.WithTeamSlug(store.WithOrgSlug(ctx, env.OrgSlug), env.TeamSlug)
		got, err := bs.GetSessionFileBinding(fileCtx, pool.binding.ResourceID)
		if err != nil || got == nil || *got != *pool.binding || got.Adapter != store.SharedFilesV1 {
			t.Errorf("Build did not observe immutable admitted binding: got=%+v err=%v", got, err)
			return
		}
		replacement := *got
		replacement.StorageInstanceID = "other-service"
		if _, err := bs.BindSessionFiles(fileCtx, got.ResourceID, replacement); !errors.Is(err, store.ErrSessionFileConflict) {
			t.Errorf("binding was replaceable during Build: %v", err)
		}
	}}
	cm.components.RuntimeFactory = func(context.Context, StudioChatRuntimeRequest) (*StudioChatRuntime, error) {
		factories.Add(1)
		if builds.Load() == 0 || pool.binding == nil {
			t.Error("factory ran before Build observed mounted binding")
		}
		return nil, errors.New("fixture factory stops before model")
	}
	events := consumeMemoryAcceptanceSSE(t, env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{Message: "fresh shared workspace"}, memoryIdentityAdmin))
	assertHasEvent(t, events, "error")
	assertHasEvent(t, events, "done")
	if builds.Load() == 0 || factories.Load() != 1 || len(env.LLM.Script.Calls) != 0 {
		t.Fatalf("unexpected preparation/factory/model calls: builds=%d factories=%d model=%d", builds.Load(), factories.Load(), len(env.LLM.Script.Calls))
	}
}

func TestStudioChatHTTPWorkspaceDenialTerminatesSSE(t *testing.T) {
	for _, admission := range []bool{false, true} {
		t.Run(fmt.Sprintf("admission=%t", admission), func(t *testing.T) {
			env := setupScopedChatHTTPAcceptance(t, NewMockLLM(TextTurn("must not run")), nil)
			env.Router.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					svc := *store.FromRequest(r)
					svc.PersonalSessions = &chatWorkspaceDeniedSessions{SessionStore: svc.PersonalSessions}
					next.ServeHTTP(w, r.WithContext(store.WithServices(r.Context(), &svc)))
				})
			})
			if admission {
				env.Services.SessionFilesFactory = func(context.Context, *store.Services) (store.SessionFiles, error) {
					t.Fatal("denied binding lookup reached files factory")
					return nil, errors.New("must not run")
				}
			}
			cm := GetChatManager()
			if err := cm.ensureReady(t.Context()); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			env.Services.PlatformSkills = &chatBuildBindingSkills{observe: func(context.Context) {
				t.Error("workspace denial reached runtime Build preparation")
			}}
			cm.components.RuntimeFactory = func(context.Context, StudioChatRuntimeRequest) (*StudioChatRuntime, error) {
				calls.Add(1)
				return nil, errors.New("must not reach factory")
			}
			resp := env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{Message: "workspace denied"}, memoryIdentityAdmin)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			message := "Session workspace resolution failed"
			if admission {
				message = "Session file storage admission failed"
			}
			want := fmt.Sprintf("event: error\ndata: {\"error\":%q}\n\nevent: done\ndata: {\"done\":true}\n\n", message)
			if resp.StatusCode != http.StatusOK || string(body) != want {
				t.Fatalf("workspace denial must be sanitized and terminate: HTTP %d: %s", resp.StatusCode, body)
			}
			if calls.Load() != 0 || len(env.LLM.Script.Calls) != 0 {
				t.Fatal("workspace denial reached runtime factory or model")
			}
			registry := getChatRunnerRegistry()
			registry.mu.RLock()
			defer registry.mu.RUnlock()
			if len(registry.runners) != 0 {
				t.Fatal("workspace denial registered a runner")
			}
		})
	}
}

func TestStudioChatHTTPScopedAuthorityAdmission(t *testing.T) {
	for _, denied := range []string{"missing-team", "revoked-team", "revoked-org", "missing-platform", "missing-router", "suspended-user", "bind-directory-unavailable"} {
		t.Run(denied, func(t *testing.T) {
			var env *memoryHTTPAcceptance
			if denied == "missing-team" {
				env = setupMemoryHTTPAcceptance(t, NewMockLLM(TextTurn("must not run")), nil)
			} else {
				env = setupScopedChatHTTPAcceptance(t, NewMockLLM(TextTurn("must not run")), nil)
			}
			switch denied {
			case "missing-team":
				// Common fixtures now seed membership; explicitly select an
				// absent team for this denial case instead of omitting setup.
				env.TeamSlug = "missing-team"
			case "bind-directory-unavailable":
				env.Services.Platform = &chatAdmissionPlatform{PlatformStore: env.Services.Platform, users: &chatAdmissionRevokingUsers{UserStore: env.Store.Users()}}
			case "revoked-team":
				org, err := env.Store.ForOrg(env.OrgSlug)
				if err != nil {
					t.Fatal(err)
				}
				team, err := org.Teams().GetTeamBySlug(t.Context(), env.TeamSlug)
				if err != nil || team == nil {
					t.Fatalf("fixture team: %+v, %v", team, err)
				}
				if err := org.Teams().RemoveMember(t.Context(), env.UserID, team.ID); err != nil {
					t.Fatal(err)
				}
			case "revoked-org":
				org, err := env.Store.Organizations().GetBySlug(t.Context(), env.OrgSlug)
				if err != nil || org == nil {
					t.Fatalf("fixture org: %+v, %v", org, err)
				}
				if err := env.Store.Organizations().RemoveMember(t.Context(), env.UserID, org.ID); err != nil {
					t.Fatal(err)
				}
			case "missing-platform":
				env.Services.Platform = nil
			case "missing-router":
				env.Services.TenantRouter = nil
			case "suspended-user":
				user, err := env.Store.Users().GetByID(t.Context(), env.UserID)
				if err != nil || user == nil {
					t.Fatalf("fixture user: %+v, %v", user, err)
				}
				user.Status = "suspended"
				if err := env.Store.Users().Update(t.Context(), user); err != nil {
					t.Fatal(err)
				}
			}
			cm := GetChatManager()
			if err := cm.ensureReady(t.Context()); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			cm.components.RuntimeFactory = func(context.Context, StudioChatRuntimeRequest) (*StudioChatRuntime, error) {
				calls.Add(1)
				return nil, errors.New("must not reach factory")
			}
			resp := env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{Message: "denied without current authority"}, memoryIdentityAdmin)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			want := "event: error\ndata: {\"error\":\"Failed to resolve scoped Chat runtime\"}\n\nevent: done\ndata: {\"done\":true}\n\n"
			if denied == "bind-directory-unavailable" {
				want = strings.Replace(want, "resolve", "bind", 1)
			}
			if resp.StatusCode != http.StatusOK || string(body) != want {
				t.Fatalf("authority failure must be sanitized and terminate with framed done: HTTP %d: %s", resp.StatusCode, body)
			}
			if calls.Load() != 0 || len(env.LLM.Script.Calls) != 0 {
				t.Fatal("denied authority reached runtime factory or model")
			}
			registry := getChatRunnerRegistry()
			registry.mu.RLock()
			defer registry.mu.RUnlock()
			if len(registry.runners) != 0 {
				t.Fatal("denied authority registered a runner")
			}
		})
	}
}

func TestStudioChatHTTPScopedRuntimeFactory(t *testing.T) {
	for _, outcome := range []string{"success", "construction-failure", "missing-agent", "missing-result", "missing-plan"} {
		t.Run(outcome, func(t *testing.T) {
			fail := outcome != "success"
			env := setupScopedChatHTTPAcceptance(t, NewMockLLM(TextTurn("scoped reply"), TextTurn("scoped reply"), TextTurn("scoped reply")), nil)
			cm := GetChatManager()
			if err := cm.ensureReady(t.Context()); err != nil {
				t.Fatal(err)
			}
			shared := cm.components.ChatAgent
			var calls, cleanups atomic.Int32
			cm.components.RuntimeFactory = func(ctx context.Context, req StudioChatRuntimeRequest) (*StudioChatRuntime, error) {
				calls.Add(1)
				p, ok := execution.PrincipalFromContext(ctx)
				if !ok || p.Subject != env.UserID || p.OrgSlug != env.OrgSlug || req.UserID != env.UserID || req.AppName != studioChatAppName || req.SessionID == "" {
					t.Errorf("lost scoped identity: %+v %+v", p, req)
				}
				if req.Inputs == nil || req.LLM != env.LLM || req.SessionService == nil {
					t.Errorf("missing resolved dependencies: %+v", req)
				}
				if _, err := req.SessionService.Get(ctx, &session.GetRequest{AppName: req.AppName, UserID: req.UserID, SessionID: req.SessionID}); err != nil {
					t.Errorf("wrong session: %v", err)
				}
				if outcome == "missing-result" {
					return nil, nil
				}
				result := &StudioChatRuntime{Cleanup: func() { cleanups.Add(1) }}
				if outcome == "construction-failure" {
					return result, errors.New("scoped construction denied")
				}
				if outcome == "missing-agent" {
					return result, nil
				}
				if outcome != "missing-plan" {
					if err := initializeFixtureChatPlan(req); err != nil {
						return result, err
					}
				}
				result.ChatAgent = agent.NewChatAgent(req.LLM, nil, nil, req.SessionService, &agent.SystemPromptBuilder{}, false, true)
				return result, nil
			}
			events := consumeMemoryAcceptanceSSE(t, env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{Message: "hello", AutoApprove: true}, memoryIdentityAdmin))
			t.Logf("events: %+v", events)
			if fail {
				assertHasEvent(t, events, "error")
			} else {
				assertHasEvent(t, events, "text")
			}
			wantCleanups := int32(1)
			if outcome == "missing-result" {
				wantCleanups = 0
			}
			deadline := time.Now().Add(time.Second)
			for cleanups.Load() < wantCleanups && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if calls.Load() != 1 || cleanups.Load() != wantCleanups {
				t.Fatalf("factory calls=%d cleanup=%d, want 1 and %d", calls.Load(), cleanups.Load(), wantCleanups)
			}
			if !fail {
				id := toString(assertHasEvent(t, events, "session").Data["sessionId"])
				response := env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{SessionID: id, Message: "foreign request"}, memoryIdentityForeign)
				response.Body.Close()
				if response.StatusCode < 400 || calls.Load() != 1 {
					t.Fatal("foreign owner reached runtime factory")
				}
			}
			if cm.components.ChatAgent != shared {
				t.Fatal("request replaced global agent")
			}
		})
	}
}

func TestStudioChatHTTPRuntimeErrorMessages(t *testing.T) {
	for _, tc := range []struct {
		name         string
		err          error
		wantMsg      string
		forbiddenSub string
	}{
		{
			name:         "prior-container-running",
			err:          fmt.Errorf("acquire compute: %w", sandbox.ErrPriorSessionContainerRunning),
			wantMsg:      "This session's previous sandbox is still running. Stop it or try again shortly.",
			forbiddenSub: "acquire compute",
		},
		{
			name:         "unknown-error-stays-generic",
			err:          errors.New("/internal/secret/path/container-id-12345 failed"),
			wantMsg:      "Failed to construct scoped Chat runtime",
			forbiddenSub: "/internal/secret/path",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := setupScopedChatHTTPAcceptance(t, NewMockLLM(TextTurn("unused")), nil)
			cm := GetChatManager()
			if err := cm.ensureReady(t.Context()); err != nil {
				t.Fatal(err)
			}
			cm.components.RuntimeFactory = func(ctx context.Context, req StudioChatRuntimeRequest) (*StudioChatRuntime, error) {
				return nil, tc.err
			}
			events := consumeMemoryAcceptanceSSE(t, env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{Message: "hello"}, memoryIdentityAdmin))
			errEvt := assertHasEvent(t, events, "error")
			got := toString(errEvt.Data["error"])
			if got != tc.wantMsg {
				t.Fatalf("SSE error = %q, want %q", got, tc.wantMsg)
			}
			if tc.forbiddenSub != "" && strings.Contains(got, tc.forbiddenSub) {
				t.Fatalf("SSE error leaked raw internal detail %q: %q", tc.forbiddenSub, got)
			}
		})
	}
}

type apiSkillStore struct {
	skills               []store.Skill
	updateValidationErr  error
	validationUpdateCall int
}

func (s *apiSkillStore) LoadAll(context.Context) ([]store.Skill, error) { return s.skills, nil }
func (s *apiSkillStore) Get(_ context.Context, name string) (*store.Skill, error) {
	for i := range s.skills {
		if strings.EqualFold(s.skills[i].Name, name) {
			return &s.skills[i], nil
		}
	}
	return nil, nil
}
func (s *apiSkillStore) Save(context.Context, *store.Skill) error    { return nil }
func (s *apiSkillStore) Delete(context.Context, string) error        { return nil }
func (s *apiSkillStore) List(context.Context) ([]store.Skill, error) { return s.skills, nil }
func (s *apiSkillStore) UpdateValidationStatus(_ context.Context, name, status, meta string) error {
	s.validationUpdateCall++
	if s.updateValidationErr != nil {
		return s.updateValidationErr
	}
	for i := range s.skills {
		if strings.EqualFold(s.skills[i].Name, name) {
			s.skills[i].ValidationStatus = status
			s.skills[i].ValidationMeta = meta
		}
	}
	return nil
}
func (s *apiSkillStore) ListFiles(context.Context, string) ([]store.SkillFile, error) {
	return nil, nil
}
func (s *apiSkillStore) GetFile(context.Context, string, string, string) (*store.SkillFile, error) {
	return nil, nil
}
func (s *apiSkillStore) SaveFile(context.Context, string, *store.SkillFile) error { return nil }
func (s *apiSkillStore) DeleteFile(context.Context, string, string, string) error { return nil }

type staticValidationLLM struct {
	response string
	err      error
}

func (l staticValidationLLM) EvaluateText(context.Context, string) (string, error) {
	return l.response, l.err
}

func withSkillValidationLLM(t *testing.T, provider skills.LLMProvider) {
	t.Helper()
	previous := skillValidationLLMProvider
	skillValidationLLMProvider = func(*http.Request) skills.LLMProvider { return provider }
	t.Cleanup(func() { skillValidationLLMProvider = previous })
}

func resetSkillValidationRateLimit(t *testing.T) {
	t.Helper()
	validationRateMu.Lock()
	previous := validationRateMap
	validationRateMap = make(map[string]time.Time)
	validationRateMu.Unlock()
	t.Cleanup(func() {
		validationRateMu.Lock()
		validationRateMap = previous
		validationRateMu.Unlock()
	})
}

func TestValidationLLMFromComponentsRejectsUnconfiguredChatPlaceholder(t *testing.T) {
	components := &StudioChatComponents{LLM: provider.NewPlaceholderLLM()}
	if got := validationLLMFromComponents(components); got != nil {
		t.Fatal("unconfigured chat placeholder must not be used for skill validation")
	}
}

func TestValidateSkillHandlerPlatformScope(t *testing.T) {
	// Missing-provider behavior must not depend on the developer's host config.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	resetSkillValidationRateLimit(t)
	previous := GetChatManager()
	globalChatManager = &ChatManager{}
	t.Cleanup(func() { globalChatManager = previous })
	platformSkills := &apiSkillStore{skills: []store.Skill{{
		Name:             "openstack",
		Content:          "---\nname: openstack\ndescription: OpenStack API access\n---\nUse the API.",
		ValidationStatus: skills.ValidationStatusUnknown,
	}}}
	svc := &store.Services{
		Mode:           store.ModePlatform,
		PlatformSkills: platformSkills,
		TeamSkills:     &apiSkillStore{},
	}

	t.Run("platform admin validates platform skill", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/api/skills/openstack/validate?scope=platform", nil)
		r = mux.SetURLVars(r, map[string]string{"name": "openstack"})
		ctx := store.WithServices(r.Context(), svc)
		ctx = WithPlatformUser(ctx, &PlatformUser{ID: "admin", PlatformRole: "superadmin"})
		r = r.WithContext(ctx)
		w := httptest.NewRecorder()

		ValidateSkillHandler(w, r)

		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusServiceUnavailable, w.Body.String())
		}
	})

	t.Run("team admin cannot validate inherited platform skill", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/api/skills/openstack/validate?scope=platform", nil)
		r = mux.SetURLVars(r, map[string]string{"name": "openstack"})
		ctx := store.WithServices(r.Context(), svc)
		ctx = WithPlatformUser(ctx, &PlatformUser{ID: "team-admin", Role: "admin"})
		r = r.WithContext(ctx)
		w := httptest.NewRecorder()

		ValidateSkillHandler(w, r)

		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusForbidden, w.Body.String())
		}
	})
}

func TestValidateSkillHandlerPersistsBeforeReportingSuccess(t *testing.T) {
	resetSkillValidationRateLimit(t)
	withSkillValidationLLM(t, staticValidationLLM{response: "[]"})

	teamSkills := &apiSkillStore{skills: []store.Skill{{
		Name: "pr-review", Content: "---\nname: pr-review\ndescription: Review pull requests\n---\nReview the changes.",
	}}}
	svc := &store.Services{Mode: store.ModePlatform, TeamSkills: teamSkills}
	request := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/skills/pr-review/validate?scope=team", nil)
		r = mux.SetURLVars(r, map[string]string{"name": "pr-review"})
		ctx := store.WithServices(r.Context(), svc)
		ctx = WithPlatformUser(ctx, &PlatformUser{ID: "team-admin", Role: "admin"})
		return r.WithContext(ctx)
	}

	t.Run("persistence failure is an error and does not consume the cooldown", func(t *testing.T) {
		teamSkills.updateValidationErr = errors.New("database unavailable")
		w := httptest.NewRecorder()
		ValidateSkillHandler(w, request())
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("first status = %d, want %d: %s", w.Code, http.StatusInternalServerError, w.Body.String())
		}

		teamSkills.updateValidationErr = nil
		w = httptest.NewRecorder()
		ValidateSkillHandler(w, request())
		if w.Code != http.StatusOK {
			t.Fatalf("retry status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
		}
		if got := teamSkills.skills[0].ValidationStatus; got != skills.ValidationStatusClean {
			t.Fatalf("persisted status = %q, want %q", got, skills.ValidationStatusClean)
		}
	})

	t.Run("successful persistence starts the cooldown", func(t *testing.T) {
		resetSkillValidationRateLimit(t)
		w := httptest.NewRecorder()
		ValidateSkillHandler(w, request())
		if w.Code != http.StatusOK {
			t.Fatalf("first status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
		}
		w = httptest.NewRecorder()
		ValidateSkillHandler(w, request())
		if w.Code != http.StatusTooManyRequests {
			t.Fatalf("second status = %d, want %d: %s", w.Code, http.StatusTooManyRequests, w.Body.String())
		}
	})
}

func TestStudioUserContentImageOnlyIsUserTurn(t *testing.T) {
	png := "iVBORw0KGgo=" // tiny base64 payload; decode need not be a valid PNG
	got := studioUserContent("", []ChatAttachment{{
		Filename: "logo.png",
		MimeType: "image/png",
		Data:     png,
	}})
	if got == nil {
		t.Fatal("image-only send must still produce a user message (Bedrock prefill)")
	}
	if got.Role != genai.RoleUser {
		t.Fatalf("role = %q, want user", got.Role)
	}
	hasImage, hasText := false, false
	for _, p := range got.Parts {
		if p.InlineData != nil {
			hasImage = true
		}
		if strings.TrimSpace(p.Text) != "" {
			hasText = true
		}
	}
	if !hasImage || !hasText {
		t.Fatalf("want text + image parts, image=%v text=%v parts=%d", hasImage, hasText, len(got.Parts))
	}
}

func TestStudioUserContentEmptyIsNil(t *testing.T) {
	if studioUserContent("", nil) != nil {
		t.Fatal("empty request should not invent a user turn")
	}
	if studioUserContent("   ", nil) != nil {
		t.Fatal("whitespace-only request should not invent a user turn")
	}
}

func TestChatManagerEnsureReadyTimingLogs(t *testing.T) {
	tests := []struct {
		name     string
		manager  *ChatManager
		wantErr  string
		contains []string
	}{
		{
			name: "cold success",
			manager: &ChatManager{initFn: func(context.Context) (*StudioChatComponents, error) {
				return &StudioChatComponents{}, nil
			}},
			contains: []string{"msg=\"studio chat initialized\"", "component=studio-chat", "elapsed="},
		},
		{
			name: "cold failure",
			manager: &ChatManager{initFn: func(context.Context) (*StudioChatComponents, error) {
				return nil, errors.New("initialization failed")
			}},
			wantErr:  "initialization failed",
			contains: []string{"msg=\"studio chat initialization failed\"", "component=studio-chat", "elapsed=", "error=\"initialization failed\""},
		},
		{
			name: "cached is silent",
			manager: &ChatManager{components: &StudioChatComponents{}, initFn: func(context.Context) (*StudioChatComponents, error) {
				t.Fatal("cached components must not call initFn")
				return nil, nil
			}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			defer slog.SetDefault(old)

			err := tt.manager.ensureReady(context.Background())
			if tt.wantErr == "" && err != nil {
				t.Fatalf("ensureReady() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("ensureReady() error = %v, want %q", err, tt.wantErr)
			}
			got := buf.String()
			for _, want := range tt.contains {
				if !strings.Contains(got, want) {
					t.Errorf("log %q does not contain %q", got, want)
				}
			}
			if len(tt.contains) == 0 && got != "" {
				t.Errorf("cached ensureReady() logged %q", got)
			}
		})
	}
}

func TestBuildMergedSkillIndex_FilesystemBaseAndCaseInsensitiveLaterWins(t *testing.T) {
	filesystem := []skills.Skill{
		{Name: "filesystem-only", Description: "filesystem survives"},
		{Name: "Shared", Description: "filesystem overridden"},
	}
	platform := &apiSkillStore{skills: []store.Skill{{Name: "SHARED", Description: "platform overridden"}}}
	org := &apiSkillStore{skills: []store.Skill{{Name: "shared", Description: "org overridden"}}}
	team := &apiSkillStore{skills: []store.Skill{{Name: "sHaReD", Description: "team wins"}}}

	result := buildMergedSkillIndex(context.Background(), filesystem, nil, platform, org, team)
	if !strings.Contains(result, "filesystem survives") || !strings.Contains(result, "team wins") {
		t.Fatalf("merged index missing base or winning entry:\n%s", result)
	}
	for _, overridden := range []string{"filesystem overridden", "platform overridden", "org overridden"} {
		if strings.Contains(result, overridden) {
			t.Errorf("overridden entry %q should not be rendered", overridden)
		}
	}
	if count := strings.Count(strings.ToLower(result), "**shared**"); count != 1 {
		t.Errorf("expected one rendered shared entry, got %d", count)
	}
}

// testEvents implements session.Events for testing.
type testEvents []*session.Event

func (e testEvents) All() iter.Seq[*session.Event] {
	return func(yield func(*session.Event) bool) {
		for _, ev := range e {
			if !yield(ev) {
				return
			}
		}
	}
}
func (e testEvents) Len() int                { return len(e) }
func (e testEvents) At(i int) *session.Event { return e[i] }

// helper to build a text event.
func textEvent(invocationID, role, text string) *session.Event {
	return &session.Event{
		InvocationID: invocationID,
		LLMResponse: model.LLMResponse{
			Content: &genai.Content{
				Role:  role,
				Parts: []*genai.Part{{Text: text}},
			},
		},
	}
}

func TestStudioRequestLLMUsesConfiguredCascadeAndPreservesResolutionError(t *testing.T) {
	goodServices := &store.Services{
		PlatformSettings: &mockPlatformSettingsStore{settings: &store.PlatformSettings{
			DefaultProvider: "configured",
			DefaultModel:    "configured-model",
			Providers: map[string]store.ProviderConfig{
				"configured": {
					"type":     "openai_compat",
					"base_url": "https://example.invalid/v1",
					"api_key":  "test-key",
				},
			},
		}},
	}
	request := httptest.NewRequest(http.MethodPost, "/api/studio/chat", nil)
	request = request.WithContext(store.WithServices(request.Context(), goodServices))

	llm, err := resolveStudioRequestLLM(request, StudioChatRequest{}, "", true, provider.NewPool())
	if err != nil {
		t.Fatalf("configured cascade resolution failed: %v", err)
	}
	if llm == nil || llm.Name() == "unconfigured" {
		t.Fatalf("configured request received placeholder LLM: %#v", llm)
	}

	badServices := &store.Services{
		PlatformSettings: &mockPlatformSettingsStore{settings: &store.PlatformSettings{
			DefaultProvider: "sap",
			DefaultModel:    "anthropic--claude-4.6-opus",
			Providers: map[string]store.ProviderConfig{
				"sap": {"type": "unsupported-test-provider"},
			},
		}},
	}
	request = httptest.NewRequest(http.MethodPost, "/api/studio/chat", nil)
	request = request.WithContext(store.WithServices(request.Context(), badServices))

	llm, err = resolveStudioRequestLLM(request, StudioChatRequest{}, "", true, provider.NewPool())
	if err == nil || !strings.Contains(err.Error(), "unsupported provider type") {
		t.Fatalf("resolution error = %v, want actual provider error", err)
	}
	if llm != nil {
		t.Fatalf("resolution failure returned fallback LLM %q", llm.Name())
	}
}

func TestDelegationHistoryAllAttempts(t *testing.T) {
	msg := buildSubTaskExecutionMessage(&pendingDelegation{batchID: "batch", tasks: []SubTaskInfoMsg{{Name: "work"}}}, map[string]any{"status": "complete", "results": []any{map[string]any{"name": "work", "task_id": "task", "child_session_id": "child2", "attempts": 2, "status": "success", "attempt_history": []any{map[string]any{"attempt": 1, "child_session_id": "child1", "status": "error", "duration": "1s"}, map[string]any{"attempt": 2, "child_session_id": "child2", "status": "success", "duration": "2s"}}}}})
	starts := 0
	for _, e := range msg.Events {
		if e.Type == "task_start" {
			starts++
			if e.TaskID != "task" || e.ChildSessionID == "" || e.Attempt == 0 {
				t.Fatalf("missing identity: %+v", e)
			}
		}
	}
	if starts != 2 {
		t.Fatalf("got %d attempts, want 2: %+v", starts, msg)
	}
}

func TestDelegationHistoryUnanswered(t *testing.T) {
	e := textEvent("inv", "model", "")
	e.Content.Parts = []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "batch", Name: "delegate_tasks", Args: map[string]any{"tasks": []any{map[string]any{"name": "work", "task": "do work"}}}}}}
	msgs := eventsToMessages(testEvents{e}, nil)
	if len(msgs) != 1 || msgs[0].Type != "subtask_execution" || msgs[0].Status != "interrupted" {
		t.Fatalf("unanswered delegation lost: %+v", msgs)
	}
}

func TestEventsToMessages_HidesPersistedTurnContext(t *testing.T) {
	contextEvent := textEvent("inv-1", "user", "[Astonish Per-Turn Context — not user-authored]\n\nsecret context")
	contextEvent.Actions.StateDelta = map[string]any{"_astonish_turn_context": true}
	events := testEvents{
		textEvent("inv-1", "user", "[2026-03-20 14:30:05 UTC]\nhello"),
		contextEvent,
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 1 || msgs[0].Type != "user" || msgs[0].Content != "hello" {
		t.Fatalf("unexpected messages: %#v", msgs)
	}
}

func TestEventsToMessages_ModelInlineImage(t *testing.T) {
	t.Parallel()
	png := []byte{0x89, 0x50, 0x4e, 0x47}
	events := testEvents{
		{
			InvocationID: "inv-img",
			LLMResponse: model.LLMResponse{
				Content: &genai.Content{
					Role: "model",
					Parts: []*genai.Part{{
						InlineData: &genai.Blob{MIMEType: "image/png", Data: png},
					}},
				},
			},
		},
	}
	msgs := eventsToMessages(events, nil)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d", len(msgs))
	}
	if msgs[0].Type != "image" {
		t.Fatalf("type=%q, want image", msgs[0].Type)
	}
	if msgs[0].MimeType != "image/png" {
		t.Errorf("mimeType=%q", msgs[0].MimeType)
	}
	if msgs[0].Data == "" {
		t.Error("expected base64 data")
	}
}

func TestEventsToMessages_CoalescesSameInvocation(t *testing.T) {
	// Two model text parts in the same invocation should be coalesced.
	events := testEvents{
		textEvent("inv-1", "model", "Hello "),
		textEvent("inv-1", "model", "world"),
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Content != "Hello world" {
		t.Errorf("expected coalesced content 'Hello world', got %q", msgs[0].Content)
	}
	if msgs[0].Type != "agent" {
		t.Errorf("expected type 'agent', got %q", msgs[0].Type)
	}
}

func TestEventsToMessages_NoCoalesceAcrossInvocations(t *testing.T) {
	// Two user messages in different invocations must NOT be coalesced.
	// This is the bug fix for session d2255947 where consecutive user
	// messages (with no model response between them) were merged on reload.
	events := testEvents{
		textEvent("inv-1", "user", "first message"),
		textEvent("inv-2", "user", "second message"),
		textEvent("inv-3", "user", "third message"),
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 3 {
		t.Fatalf("expected 3 separate messages, got %d: %+v", len(msgs), msgs)
	}
	for i, want := range []string{"first message", "second message", "third message"} {
		if msgs[i].Content != want {
			t.Errorf("message[%d]: expected %q, got %q", i, want, msgs[i].Content)
		}
		if msgs[i].Type != "user" {
			t.Errorf("message[%d]: expected type 'user', got %q", i, msgs[i].Type)
		}
	}
}

func TestEventsToMessages_MixedInvocations(t *testing.T) {
	// Normal conversation flow: user → model (same inv), user → model (new inv).
	events := testEvents{
		textEvent("inv-1", "user", "question 1"),
		textEvent("inv-1", "model", "answer 1"),
		textEvent("inv-2", "user", "question 2"),
		textEvent("inv-2", "model", "answer 2"),
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 4 {
		t.Fatalf("expected 4 messages, got %d: %+v", len(msgs), msgs)
	}
	expected := []struct {
		typ     string
		content string
	}{
		{"user", "question 1"},
		{"agent", "answer 1"},
		{"user", "question 2"},
		{"agent", "answer 2"},
	}
	for i, want := range expected {
		if msgs[i].Type != want.typ {
			t.Errorf("message[%d]: expected type %q, got %q", i, want.typ, msgs[i].Type)
		}
		if msgs[i].Content != want.content {
			t.Errorf("message[%d]: expected content %q, got %q", i, want.content, msgs[i].Content)
		}
	}
}

func TestEventsToMessages_StripsTimestamp(t *testing.T) {
	// User messages with timestamp prefix should have it stripped.
	events := testEvents{
		textEvent("inv-1", "user", "[2026-03-20 14:30:05 UTC]\nHello"),
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d", len(msgs))
	}
	if msgs[0].Content != "Hello" {
		t.Errorf("expected timestamp stripped, got %q", msgs[0].Content)
	}
}

func TestEventsToMessages_ErrorEventRendersAsAgent(t *testing.T) {
	// A persisted error event (model role with "[Error: ...]" text) should
	// render as an "agent" type message so it shows up in the chat UI.
	events := testEvents{
		textEvent("inv-1", "user", "do something"),
		textEvent("", "model", "[Error: unexpected end of JSON input]"),
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages, got %d: %+v", len(msgs), msgs)
	}
	if msgs[1].Type != "agent" {
		t.Errorf("expected error message type 'agent', got %q", msgs[1].Type)
	}
	if msgs[1].Content != "[Error: unexpected end of JSON input]" {
		t.Errorf("expected error content preserved, got %q", msgs[1].Content)
	}
}

func TestEventsToMessages_NilContentSkipped(t *testing.T) {
	// Events with nil Content should be silently skipped.
	events := testEvents{
		{InvocationID: "inv-1", LLMResponse: model.LLMResponse{Content: nil}},
		textEvent("inv-1", "model", "hello"),
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d", len(msgs))
	}
	if msgs[0].Content != "hello" {
		t.Errorf("expected 'hello', got %q", msgs[0].Content)
	}
}

func TestEventsToMessages_ToolCallBreaksCoalescing(t *testing.T) {
	// A tool call between two model text events in the same invocation
	// should result in separate text messages (tool_call in between).
	events := testEvents{
		textEvent("inv-1", "model", "Let me check."),
		{
			InvocationID: "inv-1",
			LLMResponse: model.LLMResponse{
				Content: &genai.Content{
					Role: "model",
					Parts: []*genai.Part{{
						FunctionCall: &genai.FunctionCall{
							Name: "shell_command",
							Args: map[string]any{"command": "ls"},
						},
					}},
				},
			},
		},
		textEvent("inv-1", "model", "Here are the files."),
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages, got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Type != "agent" || msgs[0].Content != "Let me check." {
		t.Errorf("message[0]: unexpected %+v", msgs[0])
	}
	if msgs[1].Type != "tool_call" || msgs[1].ToolName != "shell_command" {
		t.Errorf("message[1]: unexpected %+v", msgs[1])
	}
	if msgs[2].Type != "agent" || msgs[2].Content != "Here are the files." {
		t.Errorf("message[2]: unexpected %+v", msgs[2])
	}
}

func TestEventsToMessages_UnwrapsPersistedExecuteTool(t *testing.T) {
	events := testEvents{
		{
			InvocationID: "inv-1",
			LLMResponse: model.LLMResponse{Content: &genai.Content{
				Role: "model",
				Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{
					ID:   "call-1",
					Name: "execute_tool",
					Args: map[string]any{
						"name":      "browser_navigate",
						"arguments": map[string]any{"url": "https://example.com"},
					},
				}}},
			}},
		},
		{
			InvocationID: "inv-1",
			LLMResponse: model.LLMResponse{Content: &genai.Content{
				Role: "user",
				Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
					ID:       "call-1",
					Name:     "execute_tool",
					Response: map[string]any{"status": "ok"},
				}}},
			}},
		},
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages, got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Type != "tool_call" || msgs[0].ToolName != "browser_navigate" {
		t.Fatalf("unexpected tool call: %+v", msgs[0])
	}
	args, ok := msgs[0].ToolArgs.(map[string]any)
	if !ok || args["url"] != "https://example.com" {
		t.Fatalf("tool call args = %#v", msgs[0].ToolArgs)
	}
	if msgs[1].Type != "tool_result" || msgs[1].ToolName != "browser_navigate" {
		t.Fatalf("unexpected tool result: %+v", msgs[1])
	}
}

func TestEventsToMessages_UnwrapsPersistedExecuteToolWithoutIDs(t *testing.T) {
	events := testEvents{
		{
			InvocationID: "inv-1",
			LLMResponse: model.LLMResponse{Content: &genai.Content{
				Role: "model",
				Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{
					Name: "execute_tool",
					Args: map[string]any{
						"name":      "ask_user",
						"arguments": map[string]any{"prompt": "Continue?"},
					},
				}}},
			}},
		},
		{
			InvocationID: "inv-1",
			LLMResponse: model.LLMResponse{Content: &genai.Content{
				Role: "user",
				Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
					Name:     "execute_tool",
					Response: map[string]any{"answer": "yes"},
				}}},
			}},
		},
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 2 || msgs[0].ToolName != "ask_user" || msgs[1].ToolName != "ask_user" {
		t.Fatalf("execute_tool leaked from ID-less history: %+v", msgs)
	}
}

func TestEventsToMessages_UnwrappedExecuteToolPreservesArtifactHandling(t *testing.T) {
	events := testEvents{
		{
			InvocationID: "inv-1",
			LLMResponse: model.LLMResponse{Content: &genai.Content{
				Role: "model",
				Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{
					ID:   "call-1",
					Name: "execute_tool",
					Args: map[string]any{
						"name":      "write_file",
						"arguments": map[string]any{"file_path": "/tmp/report.md", "content": "report"},
					},
				}}},
			}},
		},
		{
			InvocationID: "inv-1",
			LLMResponse: model.LLMResponse{Content: &genai.Content{
				Role: "user",
				Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{
					ID:       "call-1",
					Name:     "execute_tool",
					Response: map[string]any{"status": "ok"},
				}}},
			}},
		},
	}

	msgs := eventsToMessages(events, nil)
	if len(msgs) != 3 {
		t.Fatalf("expected tool call, result, and artifact; got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].ToolName != "write_file" || msgs[1].ToolName != "write_file" {
		t.Fatalf("wrapped names leaked into messages: %+v", msgs)
	}
	if msgs[2].Type != "artifact" || msgs[2].ToolName != "write_file" || msgs[2].Content != "/tmp/report.md" {
		t.Fatalf("unexpected artifact: %+v", msgs[2])
	}

	artifacts := collectArtifacts(events)
	if len(artifacts) != 1 || artifacts[0].Path != "/tmp/report.md" || artifacts[0].ToolName != "write_file" {
		t.Fatalf("unexpected collected artifacts: %+v", artifacts)
	}
	content, ok := readArtifactContentFromEvents(events, "/tmp/report.md")
	if !ok || content != "report" {
		t.Fatalf("artifact content = %q, %v", content, ok)
	}
}

func TestTryParseAppPreviewMessage_WithAppID(t *testing.T) {
	text := `[app_preview]{"code":"function App() { return <div>hi</div> }","title":"My App","version":1,"appId":"uuid-123"}`
	msg := tryParseAppPreviewMessage(text)
	if msg == nil {
		t.Fatal("expected non-nil message")
	}
	if msg.Type != "app_preview" {
		t.Errorf("expected type app_preview, got %q", msg.Type)
	}
	if msg.AppID != "uuid-123" {
		t.Errorf("expected appId uuid-123, got %q", msg.AppID)
	}
	if msg.AppVersion != 1 {
		t.Errorf("expected version 1, got %d", msg.AppVersion)
	}
}

func TestTryParseAppPreviewMessage_WithoutAppID(t *testing.T) {
	// Backward compatibility: old format without appId
	text := `[app_preview]{"code":"function Old() {}","title":"Old App","version":2}`
	msg := tryParseAppPreviewMessage(text)
	if msg == nil {
		t.Fatal("expected non-nil message")
	}
	if msg.AppID != "" {
		t.Errorf("expected empty appId, got %q", msg.AppID)
	}
	if msg.AppVersion != 2 {
		t.Errorf("expected version 2, got %d", msg.AppVersion)
	}
}

func TestReconstructActiveApp(t *testing.T) {
	events := testEvents{
		textEvent("inv-1", "model", `[app_preview]{"code":"function V1() {}","title":"App","version":1,"appId":"uuid-abc"}`),
		textEvent("inv-2", "model", `[app_preview]{"code":"function V2() {}","title":"App","version":2,"appId":"uuid-abc"}`),
	}
	app := reconstructActiveApp(events)
	if app == nil {
		t.Fatal("expected non-nil active app")
	}
	if app.AppID != "uuid-abc" {
		t.Errorf("expected appId uuid-abc, got %q", app.AppID)
	}
	if app.Version != 2 {
		t.Errorf("expected version 2, got %d", app.Version)
	}
	if app.Code != "function V2() {}" {
		t.Errorf("expected V2 code, got %q", app.Code)
	}
	if len(app.Versions) != 1 {
		t.Fatalf("expected 1 version in history, got %d", len(app.Versions))
	}
	if app.Versions[0] != "function V1() {}" {
		t.Errorf("expected V1 in history, got %q", app.Versions[0])
	}
}

func TestReconstructActiveApp_NoAppPreviews(t *testing.T) {
	events := testEvents{
		textEvent("inv-1", "model", "Hello world"),
	}
	app := reconstructActiveApp(events)
	if app != nil {
		t.Errorf("expected nil, got %+v", app)
	}
}

func TestExtractAppFromSystemContext(t *testing.T) {
	tests := []struct {
		name      string
		ctx       string
		wantCode  string
		wantTitle string
	}{
		{
			name:      "valid refinement context",
			ctx:       "## Active App Refinement\n\nSome text.\n\n### Current Source Code\n\n```jsx\nfunction WeatherApp() {\n  return <div>Hello</div>\n}\nexport default WeatherApp\n```\n",
			wantCode:  "function WeatherApp() {\n  return <div>Hello</div>\n}\nexport default WeatherApp",
			wantTitle: "Weather App",
		},
		{
			name:      "no refinement marker",
			ctx:       "Some random system context without the marker",
			wantCode:  "",
			wantTitle: "",
		},
		{
			name:      "refinement marker but no code block",
			ctx:       "## Active App Refinement\n\nNo code here.",
			wantCode:  "",
			wantTitle: "",
		},
		{
			name:      "empty system context",
			ctx:       "",
			wantCode:  "",
			wantTitle: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, title := extractAppFromSystemContext(tt.ctx)
			if code != tt.wantCode {
				t.Errorf("code = %q, want %q", code, tt.wantCode)
			}
			if title != tt.wantTitle {
				t.Errorf("title = %q, want %q", title, tt.wantTitle)
			}
		})
	}
}

func TestStripAppFrontmatter(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantCode  string
		wantTitle string
	}{
		{
			name:      "no frontmatter",
			input:     "function App() { return <div>hello</div> }",
			wantCode:  "function App() { return <div>hello</div> }",
			wantTitle: "",
		},
		{
			name:      "title only frontmatter",
			input:     "title: My Dashboard\n---\nfunction App() { return <div>hello</div> }",
			wantCode:  "function App() { return <div>hello</div> }",
			wantTitle: "My Dashboard",
		},
		{
			name:      "title and description frontmatter",
			input:     "title: Sales Report\ndescription: A sales report dashboard\n---\nfunction SalesReport() { return <div /> }",
			wantCode:  "function SalesReport() { return <div /> }",
			wantTitle: "Sales Report",
		},
		{
			name:      "separator in code but no title",
			input:     "const x = 'a'\n---\nconst y = 'b'",
			wantCode:  "const x = 'a'\n---\nconst y = 'b'",
			wantTitle: "",
		},
		{
			name:      "empty code after frontmatter",
			input:     "title: Empty\n---\n",
			wantCode:  "",
			wantTitle: "Empty",
		},
		{
			name:      "no separator at all",
			input:     "title: Not Frontmatter Because No Separator",
			wantCode:  "title: Not Frontmatter Because No Separator",
			wantTitle: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, title := stripAppFrontmatter(tt.input)
			if code != tt.wantCode {
				t.Errorf("code = %q, want %q", code, tt.wantCode)
			}
			if title != tt.wantTitle {
				t.Errorf("title = %q, want %q", title, tt.wantTitle)
			}
		})
	}
}

// pinnedTeamDataStore overrides mockTeamDataStore.SessionPin to return a fixed pin.
type pinnedTeamDataStore struct {
	*mockTeamDataStore
	pin *store.SessionPin
}

func (p *pinnedTeamDataStore) SessionPin(_ context.Context, _ string) (*store.SessionPin, error) {
	return p.pin, nil
}

func (p *pinnedTeamDataStore) SessionModePins(ctx context.Context, sessionID string) (map[store.ModelMode]store.SessionPin, error) {
	pins, _ := p.mockTeamDataStore.SessionModePins(ctx, sessionID)
	if p.pin != nil && (p.pin.Provider != "" || p.pin.Model != "") {
		pins[store.ModelModeNormal] = *p.pin
	}
	return pins, nil
}

// pinnedOrgDataStore.ForTeam returns the test's pinnedTeamDataStore.
type pinnedOrgDataStore struct {
	*mockOrgDataStore
	teamStore store.TeamDataStore
}

func (p *pinnedOrgDataStore) ForTeam(_ string) store.TeamDataStore {
	return p.teamStore
}

// credSecretStore is a mockCredentialStore variant with configurable secrets.
type credSecretStore struct {
	mockCredentialStore
	secrets map[string]string
}

func (c *credSecretStore) GetSecret(_ context.Context, key string) string {
	return c.secrets[key]
}

// pinnedTenantRouter injects a specific OrgDataStore for any org slug.
type pinnedTenantRouter struct {
	override store.OrgDataStore
}

func (p *pinnedTenantRouter) ForOrg(_ string) (store.OrgDataStore, error) {
	return p.override, nil
}

func (p *pinnedTenantRouter) ProvisionOrg(_ context.Context, _, _ string) error { return nil }
func (p *pinnedTenantRouter) DecommissionOrg(_ context.Context, _ string) error { return nil }

func buildModelStatusRequest(svc *store.Services, pu *PlatformUser, sessionID string) *http.Request {
	r := httptest.NewRequest("GET", "/api/studio/sessions/"+sessionID+"/model-status", nil)
	ctx := store.WithServices(r.Context(), svc)
	if pu != nil {
		ctx = WithPlatformUser(ctx, pu)
	}
	r = r.WithContext(ctx)
	return mux.SetURLVars(r, map[string]string{"id": sessionID})
}

func newModelStatusServices(pin *store.SessionPin, teamProviders map[string]store.ProviderConfig, defaultProvider, defaultModel string, secrets map[string]string) *store.Services {
	teamMock := newMockTeamDataStore()
	pinned := &pinnedTeamDataStore{mockTeamDataStore: teamMock, pin: pin}
	orgMock := newMockOrgDataStore()
	orgWrap := &pinnedOrgDataStore{mockOrgDataStore: orgMock, teamStore: pinned}
	return &store.Services{
		Mode:         store.ModePlatform,
		TenantRouter: &pinnedTenantRouter{override: orgWrap},
		Settings: &mockTeamSettingsStore{settings: &store.TeamSettings{
			DefaultProvider: defaultProvider,
			DefaultModel:    defaultModel,
			Providers:       teamProviders,
		}},
		Credentials: &credSecretStore{secrets: secrets},
	}
}

// Given a session pinned to a provider with a credential,
// When GET model-status is called,
// Then response reports pin, effective=pin, credentialsAvailable=true,
// availableProviders lists both providers sorted lexicographically.
func TestSessionModelStatus_Pinned(t *testing.T) {
	t.Parallel()

	svc := newModelStatusServices(
		&store.SessionPin{Provider: "openai", Model: "gpt-5"},
		map[string]store.ProviderConfig{
			"openai":    {"type": "openai"},
			"anthropic": {"type": "anthropic"},
		},
		"anthropic", "claude-sonnet-4.5",
		map[string]string{"openai": "sk-...", "anthropic": "sk-ant-..."},
	)
	pu := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "eng", Role: "member"}
	svc.Sessions = &memSessionStore{metas: map[string]*store.SessionMeta{
		"sess-1": {ID: "sess-1", UserID: pu.ID, AppName: studioChatAppName},
	}}
	r := buildModelStatusRequest(svc, pu, "sess-1")
	w := httptest.NewRecorder()

	GetSessionModelStatusHandler(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp SessionModelStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.PinnedProvider != "openai" || resp.PinnedModel != "gpt-5" {
		t.Errorf("pin = %s/%s, want openai/gpt-5", resp.PinnedProvider, resp.PinnedModel)
	}
	if resp.EffectiveProvider != "openai" || resp.EffectiveModel != "gpt-5" {
		t.Errorf("effective = %s/%s, want openai/gpt-5", resp.EffectiveProvider, resp.EffectiveModel)
	}
	if !resp.CredentialsAvailable {
		t.Error("credentialsAvailable = false, want true (pin has credential)")
	}
	if len(resp.AvailableProviders) != 2 ||
		resp.AvailableProviders[0] != "anthropic" || resp.AvailableProviders[1] != "openai" {
		t.Errorf("availableProviders = %v, want [anthropic openai]", resp.AvailableProviders)
	}
}

// Given a session pinned to a provider with NO credential,
// When GET model-status is called,
// Then pin+effective still reflect the pin, credentialsAvailable=false —
// soft fallback (DECISION-3), no error.
func TestSessionModelStatus_PinnedMissingCred(t *testing.T) {
	t.Parallel()

	svc := newModelStatusServices(
		&store.SessionPin{Provider: "openai", Model: "gpt-5"},
		map[string]store.ProviderConfig{
			"openai":    {"type": "openai"},
			"anthropic": {"type": "anthropic"},
		},
		"anthropic", "claude-sonnet-4.5",
		map[string]string{"anthropic": "sk-ant-..."},
	)
	pu := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "eng", Role: "member"}
	svc.Sessions = &memSessionStore{metas: map[string]*store.SessionMeta{
		"sess-2": {ID: "sess-2", UserID: pu.ID, AppName: studioChatAppName},
	}}
	r := buildModelStatusRequest(svc, pu, "sess-2")
	w := httptest.NewRecorder()

	GetSessionModelStatusHandler(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200 (soft fallback, not error): %s", w.Code, w.Body.String())
	}
	var resp SessionModelStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.PinnedProvider != "openai" {
		t.Errorf("pinnedProvider = %s, want openai", resp.PinnedProvider)
	}
	if resp.EffectiveProvider != "openai" {
		t.Errorf("effectiveProvider = %s, want openai", resp.EffectiveProvider)
	}
	if resp.CredentialsAvailable {
		t.Error("credentialsAvailable = true, want false (openai has no credential)")
	}
	if len(resp.AvailableProviders) != 2 ||
		resp.AvailableProviders[0] != "anthropic" || resp.AvailableProviders[1] != "openai" {
		t.Errorf("availableProviders = %v, want [anthropic openai] (full resolved set, same as pre-chat)", resp.AvailableProviders)
	}
}

// Given a session with no pin,
// When GET model-status is called,
// Then pin fields are empty, effective=team default, credentialsAvailable=true.
func TestSessionModelStatus_NoPins(t *testing.T) {
	t.Parallel()

	svc := newModelStatusServices(
		nil,
		map[string]store.ProviderConfig{"anthropic": {"type": "anthropic"}},
		"anthropic", "claude-sonnet-4.5",
		map[string]string{"anthropic": "sk-ant-..."},
	)
	pu := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "eng", Role: "member"}
	svc.Sessions = &memSessionStore{metas: map[string]*store.SessionMeta{
		"sess-3": {ID: "sess-3", UserID: pu.ID, AppName: studioChatAppName},
	}}
	r := buildModelStatusRequest(svc, pu, "sess-3")
	w := httptest.NewRecorder()

	GetSessionModelStatusHandler(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp SessionModelStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.PinnedProvider != "" || resp.PinnedModel != "" {
		t.Errorf("pin = %s/%s, want empty", resp.PinnedProvider, resp.PinnedModel)
	}
	if resp.EffectiveProvider != "anthropic" || resp.EffectiveModel != "claude-sonnet-4.5" {
		t.Errorf("effective = %s/%s, want anthropic/claude-sonnet-4.5",
			resp.EffectiveProvider, resp.EffectiveModel)
	}
	if !resp.CredentialsAvailable {
		t.Error("credentialsAvailable = false, want true (unpinned = healthy)")
	}
	if len(resp.AvailableProviders) != 1 || resp.AvailableProviders[0] != "anthropic" {
		t.Errorf("availableProviders = %v, want [anthropic]", resp.AvailableProviders)
	}
}

type recordingTeamDataStore struct {
	*mockTeamDataStore
	setCalls  []struct{ SessionID, Provider, Model string }
	modeCalls []store.ModelMode
	setErr    error
}

func (r *recordingTeamDataStore) SetSessionPin(_ context.Context, sessionID, provider, model string) error {
	if r.setErr != nil {
		return r.setErr
	}
	r.setCalls = append(r.setCalls, struct{ SessionID, Provider, Model string }{sessionID, provider, model})
	return nil
}

// SetSessionModePin records normal-mode writes in setCalls (the legacy
// single-pin contract) and every write in modeCalls.
func (r *recordingTeamDataStore) SetSessionModePin(ctx context.Context, sessionID string, mode store.ModelMode, provider, model string) error {
	if r.setErr != nil {
		return r.setErr
	}
	r.modeCalls = append(r.modeCalls, mode)
	if mode == store.ModelModeNormal {
		r.setCalls = append(r.setCalls, struct{ SessionID, Provider, Model string }{sessionID, provider, model})
	}
	return r.mockTeamDataStore.SetSessionModePin(ctx, sessionID, mode, provider, model)
}

func buildPatchModelRequest(t *testing.T, svc *store.Services, pu *PlatformUser, sessionID, provider, modelName string) *http.Request {
	t.Helper()
	body, err := json.Marshal(PatchSessionModelRequest{Provider: provider, Model: modelName})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("PATCH", "/api/studio/sessions/"+sessionID+"/model", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	ctx := store.WithServices(r.Context(), svc)
	if pu != nil {
		ctx = WithPlatformUser(ctx, pu)
	}
	r = r.WithContext(ctx)
	return mux.SetURLVars(r, map[string]string{"id": sessionID})
}

func newPatchModelServices(recorder *recordingTeamDataStore, teamProviders map[string]store.ProviderConfig, defaultProvider, defaultModel string, secrets map[string]string) *store.Services {
	orgMock := newMockOrgDataStore()
	orgWrap := &pinnedOrgDataStore{mockOrgDataStore: orgMock, teamStore: recorder}
	return &store.Services{
		Mode:         store.ModePlatform,
		TenantRouter: &pinnedTenantRouter{override: orgWrap},
		Settings: &mockTeamSettingsStore{settings: &store.TeamSettings{
			DefaultProvider: defaultProvider,
			DefaultModel:    defaultModel,
			Providers:       teamProviders,
		}},
		Credentials: &credSecretStore{secrets: secrets},
	}
}

// Given a platform user PATCHes a session model with a valid provider+model,
// When the handler runs,
// Then the pin is persisted through TenantRouter → team store, the response
// reports the pin as both pinned and effective. The hot-swap may fail because
// the singleton ChatManager is not initialized in unit tests — that path is
// non-fatal and does not affect persistence.
func TestPatchSessionModel_HappyPath(t *testing.T) {
	t.Parallel()

	recorder := &recordingTeamDataStore{mockTeamDataStore: newMockTeamDataStore()}
	svc := newPatchModelServices(
		recorder,
		map[string]store.ProviderConfig{
			"openai":    {"type": "openai"},
			"anthropic": {"type": "anthropic"},
		},
		"anthropic", "claude-sonnet-4.5",
		map[string]string{"openai": "sk-...", "anthropic": "sk-ant-..."},
	)
	pu := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "eng", Role: "member"}
	svc.Sessions = &memSessionStore{metas: map[string]*store.SessionMeta{
		"sess-1": {ID: "sess-1", UserID: pu.ID, AppName: studioChatAppName},
	}}
	r := buildPatchModelRequest(t, svc, pu, "sess-1", "openai", "gpt-5")
	w := httptest.NewRecorder()

	PatchSessionModelHandler(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp PatchSessionModelResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.PinnedProvider != "openai" || resp.PinnedModel != "gpt-5" {
		t.Errorf("pin = %s/%s, want openai/gpt-5", resp.PinnedProvider, resp.PinnedModel)
	}
	if resp.EffectiveProvider != "openai" || resp.EffectiveModel != "gpt-5" {
		t.Errorf("effective = %s/%s, want openai/gpt-5", resp.EffectiveProvider, resp.EffectiveModel)
	}
	if len(recorder.setCalls) != 1 {
		t.Fatalf("setCalls = %d, want 1", len(recorder.setCalls))
	}
	if recorder.setCalls[0].SessionID != "sess-1" ||
		recorder.setCalls[0].Provider != "openai" ||
		recorder.setCalls[0].Model != "gpt-5" {
		t.Errorf("SetSessionPin recorded %+v, want sess-1/openai/gpt-5", recorder.setCalls[0])
	}
}

// Given a PATCH targets a provider with no credential,
// When the handler runs,
// Then the pin still persists and the response is HTTP 200 (soft fallback
// per DECISION-3 — never hard-fail).
func TestPatchSessionModel_MissingCred(t *testing.T) {
	t.Parallel()

	recorder := &recordingTeamDataStore{mockTeamDataStore: newMockTeamDataStore()}
	svc := newPatchModelServices(
		recorder,
		map[string]store.ProviderConfig{
			"openai":    {"type": "openai"},
			"anthropic": {"type": "anthropic"},
		},
		"anthropic", "claude-sonnet-4.5",
		map[string]string{"anthropic": "sk-ant-..."},
	)
	pu := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "eng", Role: "member"}
	svc.Sessions = &memSessionStore{metas: map[string]*store.SessionMeta{
		"sess-2": {ID: "sess-2", UserID: pu.ID, AppName: studioChatAppName},
	}}
	r := buildPatchModelRequest(t, svc, pu, "sess-2", "openai", "gpt-5")
	w := httptest.NewRecorder()

	PatchSessionModelHandler(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200 (soft fallback): %s", w.Code, w.Body.String())
	}
	if len(recorder.setCalls) != 1 {
		t.Errorf("pin not persisted when credential missing (setCalls=%d)", len(recorder.setCalls))
	}
}

// Given a PATCH is received without a PlatformUser in context (personal mode),
// When the handler runs,
// Then no SetSessionPin call is made (persistence silently skipped) and the
// effective values still come from the resolved cascade + override.
func TestPatchSessionModel_NoTenantContextSkipsPersistence(t *testing.T) {
	t.Parallel()

	recorder := &recordingTeamDataStore{mockTeamDataStore: newMockTeamDataStore()}
	svc := newPatchModelServices(
		recorder,
		map[string]store.ProviderConfig{"anthropic": {"type": "anthropic"}},
		"anthropic", "claude-sonnet-4.5",
		map[string]string{"anthropic": "sk-ant-..."},
	)
	r := buildPatchModelRequest(t, svc, nil, "sess-3", "anthropic", "claude-opus-4")
	w := httptest.NewRecorder()

	PatchSessionModelHandler(w, r)

	if w.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404 without authenticated session owner: %s", w.Code, w.Body.String())
	}
	if len(recorder.setCalls) != 0 {
		t.Errorf("SetSessionPin called without authenticated session owner: %+v", recorder.setCalls)
	}
}

// Model endpoints must reject missing sessions even for admins, and must not
// expose another member's session or persist a pin after authorization fails.
func TestSessionModelHandlers_SessionAccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		platformRole string
		sessionID    string
		withStore    bool
		wantStatus   int
	}{
		{name: "member missing", sessionID: "missing", withStore: true, wantStatus: http.StatusNotFound},
		{name: "admin missing", platformRole: "superadmin", sessionID: "missing", withStore: true, wantStatus: http.StatusNotFound},
		{name: "admin no store", platformRole: "superadmin", sessionID: "owned", wantStatus: http.StatusNotFound},
		{name: "member foreign", sessionID: "foreign", withStore: true, wantStatus: http.StatusNotFound},
		{name: "admin existing", platformRole: "superadmin", sessionID: "owned", withStore: true, wantStatus: http.StatusOK},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPatch} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				recorder := &recordingTeamDataStore{mockTeamDataStore: newMockTeamDataStore()}
				svc := newPatchModelServices(recorder,
					map[string]store.ProviderConfig{"openai": {"type": "openai"}},
					"openai", "gpt-5", map[string]string{"openai": "sk-test"})
				if tc.withStore {
					svc.Sessions = &memSessionStore{metas: map[string]*store.SessionMeta{
						"owned":   {ID: "owned", UserID: "u1", AppName: studioChatAppName},
						"foreign": {ID: "foreign", UserID: "u2", AppName: studioChatAppName},
					}}
				}
				pu := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "eng", Role: "member", PlatformRole: tc.platformRole}
				w := httptest.NewRecorder()
				if method == http.MethodGet {
					GetSessionModelStatusHandler(w, buildModelStatusRequest(svc, pu, tc.sessionID))
				} else {
					PatchSessionModelHandler(w, buildPatchModelRequest(t, svc, pu, tc.sessionID, "openai", "gpt-5"))
				}
				if w.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d: %s", w.Code, tc.wantStatus, w.Body.String())
				}
				wantCalls := 0
				if method == http.MethodPatch && tc.wantStatus == http.StatusOK {
					wantCalls = 1
				}
				if len(recorder.setCalls) != wantCalls {
					t.Fatalf("SetSessionPin calls = %d, want %d", len(recorder.setCalls), wantCalls)
				}
			})
		}
	}
}

// Given ChatManager.components holds a stale global provider/model, and the
// session is pinned to a different provider,
// When /status is handled,
// Then the SSE body reports the session pin — not the singleton metadata.
func TestSlashCommand_Status_ReflectsSessionPin(t *testing.T) {
	t.Parallel()

	svc := newModelStatusServices(
		&store.SessionPin{Provider: "openai", Model: "gpt-5"},
		map[string]store.ProviderConfig{
			"openai":    {"type": "openai"},
			"anthropic": {"type": "anthropic"},
		},
		"anthropic", "claude-sonnet-4.5",
		map[string]string{"openai": "sk-...", "anthropic": "sk-ant-..."},
	)
	pu := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "eng", PlatformRole: "superadmin"}
	r := httptest.NewRequest("POST", "/api/studio/chat", nil)
	ctx := store.WithServices(r.Context(), svc)
	ctx = WithPlatformUser(ctx, pu)
	r = r.WithContext(ctx)

	cm := &ChatManager{
		components: &StudioChatComponents{
			// Deliberately wrong — the bug was reading these globals.
			ProviderName: "stale-global-provider",
			ModelName:    "stale-global-model",
			ChatAgent:    &agent.ChatAgent{},
		},
	}

	w := httptest.NewRecorder()
	handleSlashCommand(r, w, nil, cm, nil, "/status", "u1", "sess-1", studioChatAppName)

	body := w.Body.String()
	if !strings.Contains(body, "openai") || !strings.Contains(body, "gpt-5") {
		t.Fatalf("/status body missing session pin openai/gpt-5:\n%s", body)
	}
	if strings.Contains(body, "stale-global-provider") || strings.Contains(body, "stale-global-model") {
		t.Fatalf("/status still reports ChatManager singleton model:\n%s", body)
	}
	if !strings.Contains(body, "Session pin: active") {
		t.Fatalf("/status missing session-pin indicator:\n%s", body)
	}
}

// newModeModelServices wires a team-scoped session "sess-m" owned by u1 with
// a mutable team default, returning the services, the recorder and the
// team settings so tests can change the default afterwards.
func newModeModelServices(t *testing.T) (*store.Services, *recordingTeamDataStore, *mockTeamSettingsStore, *PlatformUser) {
	t.Helper()
	recorder := &recordingTeamDataStore{mockTeamDataStore: newMockTeamDataStore()}
	svc := newPatchModelServices(recorder,
		map[string]store.ProviderConfig{"openai": {"type": "openai"}, "anthropic": {"type": "anthropic"}},
		"anthropic", "claude-a", map[string]string{"openai": "sk", "anthropic": "sk"})
	pu := &PlatformUser{ID: "u1", OrgSlug: "acme", TeamSlug: "eng", Role: "member"}
	svc.Sessions = &memSessionStore{metas: map[string]*store.SessionMeta{
		"sess-m": {ID: "sess-m", UserID: pu.ID, AppName: studioChatAppName},
	}}
	return svc, recorder, svc.Settings.(*mockTeamSettingsStore), pu
}

func modeModelRequest(svc *store.Services, pu *PlatformUser, method, target string, body []byte) *http.Request {
	r := httptest.NewRequest(method, target, bytes.NewReader(body))
	ctx := WithPlatformUser(store.WithServices(r.Context(), svc), pu)
	return mux.SetURLVars(r.WithContext(ctx), map[string]string{"id": "sess-m"})
}

func patchModeModel(t *testing.T, svc *store.Services, pu *PlatformUser, mode, p, m string) PatchSessionModelResponse {
	t.Helper()
	body, _ := json.Marshal(PatchSessionModelRequest{Provider: p, Model: m, Mode: mode})
	w := httptest.NewRecorder()
	PatchSessionModelHandler(w, modeModelRequest(svc, pu, http.MethodPatch, "/api/studio/sessions/sess-m/model", body))
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH mode=%s: %d %s", mode, w.Code, w.Body.String())
	}
	var resp PatchSessionModelResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func getModeModelStatus(t *testing.T, svc *store.Services, pu *PlatformUser, mode string) SessionModelStatusResponse {
	t.Helper()
	w := httptest.NewRecorder()
	GetSessionModelStatusHandler(w, modeModelRequest(svc, pu, http.MethodGet, "/api/studio/sessions/sess-m/model-status?mode="+mode, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET mode=%s: %d %s", mode, w.Code, w.Body.String())
	}
	var resp SessionModelStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

// Given a session created while the team default is A,
// When the team default later changes to B,
// Then the session still resolves to A (sticky start).
func TestSessionModelStickyAtCreate(t *testing.T) {
	t.Parallel()
	svc, _, settings, pu := newModeModelServices(t)
	r := modeModelRequest(svc, pu, http.MethodPost, "/api/studio/chat", nil)

	cfg := resolveStudioRequestConfig(r, StudioChatRequest{SessionID: "sess-m"}, "sess-m", true)
	if cfg.General.DefaultProvider != "anthropic" || cfg.General.DefaultModel != "claude-a" {
		t.Fatalf("new session = %s/%s, want anthropic/claude-a", cfg.General.DefaultProvider, cfg.General.DefaultModel)
	}
	settings.settings.DefaultProvider, settings.settings.DefaultModel = "openai", "gpt-b"

	cfg = resolveStudioRequestConfig(r, StudioChatRequest{SessionID: "sess-m"}, "sess-m", false)
	if cfg.General.DefaultProvider != "anthropic" || cfg.General.DefaultModel != "claude-a" {
		t.Errorf("after default change = %s/%s, want the original anthropic/claude-a", cfg.General.DefaultProvider, cfg.General.DefaultModel)
	}
	// A brand-new session follows the new default.
	svc.Sessions.(*memSessionStore).metas["sess-n"] = &store.SessionMeta{ID: "sess-n", UserID: pu.ID, AppName: studioChatAppName}
	cfg = resolveStudioRequestConfig(r, StudioChatRequest{}, "sess-n", true)
	if cfg.General.DefaultModel != "gpt-b" {
		t.Errorf("new session after change = %s, want gpt-b", cfg.General.DefaultModel)
	}
}

// Given a session with only a Normal pin,
// When a Plan-mode turn resolves its model,
// Then it uses the Normal pin; once Plan has its own pin, that wins.
func TestSessionModelModePinFallsBackToNormal(t *testing.T) {
	t.Parallel()
	svc, recorder, _, pu := newModeModelServices(t)
	ctx := context.Background()
	_ = recorder.SetSessionModePin(ctx, "sess-m", store.ModelModeNormal, "openai", "gpt-normal")
	r := modeModelRequest(svc, pu, http.MethodPost, "/api/studio/chat", nil)

	cfg := resolveStudioRequestConfig(r, StudioChatRequest{SessionID: "sess-m", PlanMode: true}, "sess-m", false)
	if cfg.General.DefaultModel != "gpt-normal" {
		t.Errorf("plan without pin = %s, want gpt-normal", cfg.General.DefaultModel)
	}
	_ = recorder.SetSessionModePin(ctx, "sess-m", store.ModelModePlan, "anthropic", "claude-plan")
	cfg = resolveStudioRequestConfig(r, StudioChatRequest{SessionID: "sess-m", GraphPlanMode: true}, "sess-m", false)
	if cfg.General.DefaultModel != "claude-plan" {
		t.Errorf("graph plan = %s, want claude-plan", cfg.General.DefaultModel)
	}
	cfg = resolveStudioRequestConfig(r, StudioChatRequest{SessionID: "sess-m", ModelMode: "factory"}, "sess-m", false)
	if cfg.General.DefaultModel != "gpt-normal" {
		t.Errorf("factory without pin = %s, want gpt-normal", cfg.General.DefaultModel)
	}
	cfg = resolveStudioRequestConfig(r, StudioChatRequest{SessionID: "sess-m"}, "sess-m", false)
	if cfg.General.DefaultModel != "gpt-normal" {
		t.Errorf("normal = %s, want gpt-normal", cfg.General.DefaultModel)
	}
}

// Given a session pinned in Normal,
// When PATCH mode=plan sets a model,
// Then only the Plan pin changes.
func TestPatchSessionModelMode(t *testing.T) {
	t.Parallel()
	svc, recorder, _, pu := newModeModelServices(t)
	_ = recorder.SetSessionModePin(context.Background(), "sess-m", store.ModelModeNormal, "anthropic", "claude-n")
	recorder.setCalls, recorder.modeCalls = nil, nil

	resp := patchModeModel(t, svc, pu, "plan", "openai", "gpt-plan")
	if resp.EffectiveModel != "gpt-plan" || resp.PinnedModel != "gpt-plan" {
		t.Errorf("response = %+v, want gpt-plan", resp)
	}
	if len(recorder.setCalls) != 0 || len(recorder.modeCalls) != 1 || recorder.modeCalls[0] != store.ModelModePlan {
		t.Errorf("writes normal=%v modes=%v, want only plan", recorder.setCalls, recorder.modeCalls)
	}
	pins := recorder.modePins["sess-m"]
	if pins[store.ModelModeNormal].Model != "claude-n" || pins[store.ModelModePlan].Model != "gpt-plan" {
		t.Errorf("pins = %+v", pins)
	}
	// Clearing Plan reports the inherited Normal model.
	resp = patchModeModel(t, svc, pu, "plan", "", "")
	if resp.EffectiveModel != "claude-n" {
		t.Errorf("cleared plan effective = %s, want claude-n", resp.EffectiveModel)
	}
	if _, ok := recorder.modePins["sess-m"][store.ModelModePlan]; ok {
		t.Error("plan pin not cleared")
	}
}

// GET ?mode=plan reports the Plan effective model and lists per-mode pins.
func TestModelStatusModes(t *testing.T) {
	t.Parallel()
	svc, recorder, _, pu := newModeModelServices(t)
	ctx := context.Background()
	_ = recorder.SetSessionModePin(ctx, "sess-m", store.ModelModeNormal, "anthropic", "claude-n")
	_ = recorder.SetSessionModePin(ctx, "sess-m", store.ModelModePlan, "openai", "gpt-plan")

	plan := getModeModelStatus(t, svc, pu, "plan")
	if plan.EffectiveProvider != "openai" || plan.EffectiveModel != "gpt-plan" || plan.PinnedModel != "gpt-plan" {
		t.Errorf("plan status = %+v", plan)
	}
	if plan.Modes["normal"].PinnedModel != "claude-n" || plan.Modes["plan"].PinnedModel != "gpt-plan" {
		t.Errorf("modes = %+v", plan.Modes)
	}
	if _, ok := plan.Modes["factory"]; ok {
		t.Errorf("factory listed without a pin: %+v", plan.Modes)
	}
	factory := getModeModelStatus(t, svc, pu, "factory")
	if factory.EffectiveModel != "claude-n" {
		t.Errorf("factory status = %s, want inherited claude-n", factory.EffectiveModel)
	}
	normal := getModeModelStatus(t, svc, pu, "")
	if normal.EffectiveModel != "claude-n" {
		t.Errorf("normal status = %s, want claude-n", normal.EffectiveModel)
	}
}

// With an LLM pool the PATCH must not swap the shared ChatManager LLM (that
// would move other sessions); without a pool a Normal PATCH still swaps.
// Not parallel: it swaps package globals.
func TestPatchSessionModelNoGlobalSwapWithPool(t *testing.T) {
	cm := GetChatManager()
	prevPool, prevSwap := cm.llmPool, chatManagerHotSwap
	t.Cleanup(func() { cm.llmPool, chatManagerHotSwap = prevPool, prevSwap })
	var swaps int
	chatManagerHotSwap = func(*ChatManager, context.Context, string, string) error { swaps++; return nil }

	svc, _, _, pu := newModeModelServices(t)
	cm.llmPool = provider.NewPool()
	patchModeModel(t, svc, pu, "", "openai", "gpt-5")
	if swaps != 0 {
		t.Fatalf("hot swaps with pool = %d, want 0", swaps)
	}
	cm.llmPool = nil
	patchModeModel(t, svc, pu, "plan", "openai", "gpt-5")
	if swaps != 0 {
		t.Fatalf("hot swaps for plan mode = %d, want 0", swaps)
	}
	patchModeModel(t, svc, pu, "normal", "openai", "gpt-5")
	if swaps != 1 {
		t.Fatalf("hot swaps without pool = %d, want 1", swaps)
	}
}

// The Code process start request's provider/model pin the session's Factory
// model; role and Orchestrator turns then resolve it through ModelMode.
func TestCodeProcessStartModelPinsFactory(t *testing.T) {
	t.Parallel()
	svc, recorder, _, pu := newModeModelServices(t)
	_ = recorder.SetSessionModePin(context.Background(), "sess-m", store.ModelModeNormal, "anthropic", "claude-n")

	var req codeProcessStartRequest
	if err := json.Unmarshal([]byte(`{"request":"do it","provider":"openai","model":"gpt-factory"}`), &req); err != nil {
		t.Fatal(err)
	}
	r := modeModelRequest(svc, pu, http.MethodPost, "/api/code/sessions/sess-m/process", nil)
	codePersistFactoryPin(r, "sess-m", req)
	if got := recorder.modePins["sess-m"][store.ModelModeFactory]; got.Provider != "openai" || got.Model != "gpt-factory" {
		t.Fatalf("factory pin = %+v", got)
	}
	if got := recorder.modePins["sess-m"][store.ModelModeNormal]; got.Model != "claude-n" {
		t.Errorf("normal pin changed: %+v", got)
	}
	// Empty provider/model is a no-op.
	recorder.modeCalls = nil
	codePersistFactoryPin(r, "sess-m", codeProcessStartRequest{Request: "x"})
	if len(recorder.modeCalls) != 0 {
		t.Errorf("empty start pinned %v", recorder.modeCalls)
	}

	// A factory-mode process turn resolves the Factory pin.
	chat := codeTurnRequest(codeTurnSpec{SessionID: "sess-m", ModelMode: store.ModelModeFactory})
	if chat.ModelMode != "factory" {
		t.Fatalf("codeTurnRequest ModelMode = %q", chat.ModelMode)
	}
	cfg := resolveStudioRequestConfig(r, chat, "sess-m", false)
	if cfg.General.DefaultModel != "gpt-factory" {
		t.Errorf("factory turn model = %s, want gpt-factory", cfg.General.DefaultModel)
	}
	// A role turn in its hidden session reads the main session's Factory pin.
	roleReq := r.WithContext(withCodeTurnRole(r.Context(), codeTurnRole{Main: "sess-m", Role: "dev"}))
	cfg = resolveStudioRequestConfig(roleReq, chat, "role-sess", false)
	if cfg.General.DefaultModel != "gpt-factory" {
		t.Errorf("role turn model = %s, want gpt-factory", cfg.General.DefaultModel)
	}
	// An explicit role model still wins.
	chat = codeTurnRequest(codeTurnSpec{SessionID: "sess-m", ModelMode: store.ModelModeFactory, Provider: "anthropic", Model: "claude-role"})
	cfg = resolveStudioRequestConfig(r, chat, "sess-m", false)
	if cfg.General.DefaultProvider != "anthropic" || cfg.General.DefaultModel != "claude-role" {
		t.Errorf("explicit role model = %s/%s", cfg.General.DefaultProvider, cfg.General.DefaultModel)
	}
}

// An unknown mode (or a half-set pair) is rejected and never writes the
// Normal pin.
func TestPatchSessionModelRejectsBadInput(t *testing.T) {
	t.Parallel()
	svc, recorder, _, pu := newModeModelServices(t)
	_ = recorder.SetSessionModePin(context.Background(), "sess-m", store.ModelModeNormal, "anthropic", "claude-n")
	recorder.setCalls, recorder.modeCalls = nil, nil
	for _, body := range []PatchSessionModelRequest{
		{Provider: "openai", Model: "gpt", Mode: "Plan"},
		{Provider: "openai", Model: "gpt", Mode: "factroy"},
		{Provider: "openai", Model: ""},
		{Provider: "", Model: "gpt"},
	} {
		raw, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		PatchSessionModelHandler(w, modeModelRequest(svc, pu, http.MethodPatch, "/api/studio/sessions/sess-m/model", raw))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%+v: HTTP %d, want 400", body, w.Code)
		}
	}
	if len(recorder.setCalls) != 0 || len(recorder.modeCalls) != 0 {
		t.Errorf("bad input wrote pins: normal=%v modes=%v", recorder.setCalls, recorder.modeCalls)
	}
	w := httptest.NewRecorder()
	GetSessionModelStatusHandler(w, modeModelRequest(svc, pu, http.MethodGet, "/api/studio/sessions/sess-m/model-status?mode=nope", nil))
	if w.Code != http.StatusBadRequest {
		t.Errorf("GET unknown mode: HTTP %d, want 400", w.Code)
	}
}

// A pin naming a provider that is no longer configured falls back to the
// current default instead of failing every turn; the pin itself stays.
func TestSessionModelPinUnknownProviderFallsBack(t *testing.T) {
	t.Parallel()
	svc, recorder, _, pu := newModeModelServices(t)
	ctx := context.Background()
	_ = recorder.SetSessionModePin(ctx, "sess-m", store.ModelModeNormal, "removed-provider", "m")
	r := modeModelRequest(svc, pu, http.MethodPost, "/api/studio/chat", nil)
	cfg := resolveStudioRequestConfig(r, StudioChatRequest{SessionID: "sess-m"}, "sess-m", false)
	if cfg.General.DefaultProvider == "removed-provider" {
		t.Fatalf("turn resolved to the removed provider: %+v", cfg.General)
	}
	if pins := recorder.modePins["sess-m"]; pins[store.ModelModeNormal].Provider != "removed-provider" {
		t.Fatalf("pin changed: %+v", pins)
	}
}
