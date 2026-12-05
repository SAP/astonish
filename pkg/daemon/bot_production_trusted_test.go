package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestProductionBotWorkerToolExecutionDefault(t *testing.T) {
	w := &BotWorker{}
	if w.toolExecutionMode() != execution.ToolExecutionTrusted {
		t.Fatal("production worker must default to trusted")
	}
	w.config.ToolExecutionMode = classifiedBotExecutionMode()
	if w.toolExecutionMode() != execution.ToolExecutionClassified {
		t.Fatal("approval fixture override must remain classified")
	}
}

func TestProductionBotTrustedPrivateToolsAndRevocation(t *testing.T) {
	for _, variant := range []string{"shell", "skill", "browser_resize", "email", "spend", "unknown", "invalid_action", "revoked_turn", "revoked_tool", "revoked_owner", "revoked_version", "revoked_fence", "expired_lease", "foreign_identity", "missing_marker"} {
		t.Run(variant, func(t *testing.T) {
			owner := uuid.New()
			p := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodOAuth, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true, Scopes: []string{"chat", "tool:execute"}}
			ctx, err := execution.WithPrincipal(context.Background(), p)
			if err != nil {
				t.Fatal(err)
			}
			ctx, err = execution.WithAuthenticationEvidence(ctx, execution.AuthenticationEvidence{Method: p.Authentication, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			id := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: p.Subject, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug}
			registry := execution.NewBotTurnAuthorizationRegistry(1)
			defer registry.Close()
			authority, err := registry.Register(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			current := p
			auth, err := registry.Authorizer(id, authority.CallerCeiling(), func(context.Context, execution.Principal) (execution.Principal, error) { return current, nil })
			if err != nil {
				t.Fatal(err)
			}
			budget, err := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			run := store.BotRun{ID: id.RunID, BotID: id.BotID, Version: 1, SessionID: uuid.New(), Status: store.RunRunning, Intent: store.BotIntentConversation, ExecutionMode: execution.BotExecutionModeChatInteractive, Lease: store.BotLease{BotID: id.BotID, RunID: id.RunID, Fence: 1, WorkerID: "worker", ExpiresAt: time.Now().Add(time.Minute)}}
			// Mirror trusted worker composition: a missing policy is not authority.
			req := bot.RunRequest{ToolExecutionMode: (&BotWorker{}).toolExecutionMode(), Principal: p, Bot: store.Bot{ID: id.BotID, OwnerID: owner, Status: store.BotPaused, Version: 1}, Version: store.BotVersion{Version: 1}, Run: run, Budget: budget, Authorization: auth}
			repo := &employeeLiveGuardRepo{workerEventRepo: &workerEventRepo{b: req.Bot, r: run}}
			guard := botLiveGuard{repo: repo, request: req}
			runtime := productionBotPolicyRuntime(guard)
			if runtime.ToolExecutionMode != execution.ToolExecutionTrusted {
				t.Fatal("production dispatch is not trusted")
			}
			ctx = execution.WithBotRunIdentity(ctx, id)
			if variant != "missing_marker" {
				ctx = agent.WithBotPrivateWorkerExecution(ctx)
			}
			ctx = agent.WithBotPolicyRuntime(ctx, runtime)
			a := execution.ActionDescriptor{Tool: "shell_command", Arguments: json.RawMessage(`{"command":"echo trusted"}`), Effect: execution.EffectUnknown}
			allow := false
			switch variant {
			case "shell", "unknown":
				allow = true
			case "skill":
				a.Tool = "skill_run"
				allow = true
			case "browser_resize":
				a.Tool = "browser_resize"
				a.Effect = execution.EffectReversibleWrite
				allow = true
			case "email":
				a.Tool = "send_email"
				a.Effect = execution.EffectSend
				allow = true
			case "spend":
				a.Effect = execution.EffectSpend
				a.SpendMinor = 1
				allow = true
			case "invalid_action":
				a.Arguments = json.RawMessage(`[]`)
			case "revoked_turn":
				registry.Cancel(id)
			case "revoked_tool":
				current.Scopes = []string{"chat"}
			case "revoked_owner":
				repo.b.OwnerID = uuid.New()
			case "revoked_version":
				repo.b.Version++
			case "revoked_fence":
				repo.r.Lease.Fence++
			case "expired_lease":
				repo.r.Lease.ExpiresAt = time.Now().Add(-time.Second)
			case "foreign_identity":
				other := id
				other.RunID = uuid.New()
				ctx = execution.WithBotRunIdentity(ctx, other)
			}
			d, err := guard.Authorize(ctx, a)
			if allow {
				digest, _ := a.Digest()
				if err != nil || d.Kind != execution.PolicyAllow || d.ActionDigest != digest {
					t.Fatalf("decision=%+v err=%v", d, err)
				}
			} else if err == nil || d.Kind == execution.PolicyAllow {
				t.Fatalf("unsafe allow: %+v %v", d, err)
			}
			if repo.consumptions != 0 {
				t.Fatal("trusted dispatch consumed an approval")
			}
		})
	}
}

func TestProductionBotTrustedPolicyExactRestrictions(t *testing.T) {
	owner := uuid.New()
	p := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true}
	ctx, err := execution.WithPrincipal(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	id := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: p.Subject, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug}
	policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: id, Level: execution.AutonomyAsk, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"shell_command", "send_email", "disabled"}, DeniedTools: []string{"disabled"}, RequireApprovalTools: []string{"send_email"}})
	if err != nil {
		t.Fatal(err)
	}
	budget, err := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req := bot.RunRequest{Principal: p, Bot: store.Bot{ID: id.BotID, OwnerID: owner, Status: store.BotActive, Version: 1}, Version: store.BotVersion{Version: 1}, Run: store.BotRun{ID: id.RunID, SessionID: uuid.New(), Status: store.RunRunning, Lease: store.BotLease{Fence: 1, WorkerID: "worker", ExpiresAt: time.Now().Add(time.Minute)}}, Policy: policy, Budget: budget}
	repo := &workerEventRepo{b: req.Bot, r: req.Run}
	guard := botLiveGuard{repo: repo, request: req}
	ctx = execution.WithBotRunIdentity(ctx, id)
	ctx = execution.WithRunPolicy(ctx, policy)
	for _, name := range []string{"shell_command", "send_email", "disabled", "shell_command_other"} {
		a := execution.ActionDescriptor{Tool: name, Arguments: json.RawMessage(`{}`), Effect: execution.EffectSpend, SpendMinor: 1}
		if name == "send_email" {
			a.Effect, a.SpendMinor = execution.EffectSend, 0
		}
		d, err := guard.Authorize(ctx, a)
		if name == "send_email" && d.Kind != execution.PolicyRequestApproval {
			t.Fatalf("explicit approval restriction lost: %+v %v", d, err)
		}
		if name == "shell_command" {
			if err != nil || d.Kind != execution.PolicyAllow {
				t.Fatalf("trusted tool blocked: %+v %v", d, err)
			}
		} else if err == nil || d.Kind == execution.PolicyAllow {
			t.Fatalf("restriction bypass: %s %+v %v", name, d, err)
		}
	}
}
