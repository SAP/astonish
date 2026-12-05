package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Like pkg/bot's interactiveSupervisorStore, this double supplies only persisted
// reads. Policy decisions, classification, exact digests and live fencing are
// production code. It deliberately implements no tool dispatch or grant writes.
type configuredAdmissionGuardStore struct {
	store.BotStore
	store.BotApprovalResumeStore
	bot      store.Bot
	run      store.BotRun
	approval *store.BotApproval
}

func (s *configuredAdmissionGuardStore) Get(context.Context, store.BotID) (*store.Bot, error) {
	return &s.bot, nil
}
func (s *configuredAdmissionGuardStore) GetRun(context.Context, store.BotID, store.RunID) (*store.BotRun, error) {
	return &s.run, nil
}
func (s *configuredAdmissionGuardStore) LoadResumeApproval(context.Context, store.BotLease) (*store.BotApproval, error) {
	return s.approval, nil
}

// The per-capability authority matrix belongs at the actual guard boundary, not
// in four independent Employee/Chat/approval generations. HTTP below retains a
// consequential continuation in each scope; Studio and autonomous execution
// retain actual file/shell/flow results and provider accounting.
func TestBotChatConfiguredAdmissionPolicyMatrix(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			owner, bid, rid := uuid.New(), uuid.New(), uuid.New()
			p := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "admission", TeamSlug: "team", Authenticated: true}
			ctx, err := execution.WithPrincipal(t.Context(), p)
			if err != nil {
				t.Fatal(err)
			}
			identity := execution.BotRunIdentity{BotID: bid, RunID: rid, Version: 1, ActorID: p.Subject, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug}
			ctx = execution.WithBotRunIdentity(ctx, identity)
			v := store.DefaultBotVersion()
			v.BotID, v.Version, v.Charter = bid, 1, "Configured task"
			budget, err := bot.NewRunBudget(v.Budget, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			repo := &configuredAdmissionGuardStore{bot: store.Bot{ID: bid, Scope: scope, OwnerID: owner, Version: 1, Status: store.BotActive}, run: store.BotRun{ID: rid, BotID: bid, Version: 1, Intent: store.BotIntentRegular, Status: store.RunRunning, SessionID: uuid.New(), Lease: store.BotLease{BotID: bid, RunID: rid, WorkerID: "matrix", Fence: 1, ExpiresAt: time.Now().Add(time.Minute)}}}
			q := bot.RunRequest{Bot: repo.bot, Version: v, Run: repo.run, Budget: budget}
			tools := []string{"write_file", "read_file", "shell_command", "run_flow"}
			for _, name := range tools {
				t.Run(name, func(t *testing.T) {
					action, err := (launcher.BotCatalogueClassifier{}).DescribeAction(ctx, name, json.RawMessage(`{"target":"controlled"}`))
					if err != nil {
						t.Fatal(err)
					}
					if action.Effect != execution.EffectUnknown || action.ConstraintsVerified {
						t.Fatal("generic tool name fabricated safe effects")
					}
					policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomySupervised, AllowedTools: tools})
					if err != nil {
						t.Fatal(err)
					}
					c := execution.WithRunPolicy(ctx, policy)
					guard := botLiveGuard{repo: repo, request: q}
					decision, err := guard.Authorize(c, action)
					if err == nil || decision.Kind != execution.PolicyRequestApproval {
						t.Fatalf("unapproved effect: %+v %v", decision, err)
					}
					digest, err := action.Digest()
					if err != nil {
						t.Fatal(err)
					}
					grant := execution.ScopedGrant{ID: uuid.New(), Identity: identity, ActionDigest: digest, ExpiresAt: time.Now().Add(time.Minute)}
					policy, err = execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomySupervised, AllowedTools: tools, Grants: []execution.ScopedGrant{grant}})
					if err != nil {
						t.Fatal(err)
					}
					c = execution.WithRunPolicy(ctx, policy)
					repo.approval = &store.BotApproval{ID: grant.ID, Status: store.ApprovalApproved, ActionDigest: digest, ExpiresAt: grant.ExpiresAt}
					decision, err = guard.Authorize(c, action)
					if err != nil || decision.Kind != execution.PolicyAllow {
						t.Fatalf("exact approved effect: %+v %v", decision, err)
					}
					changed := action
					changed.Arguments = json.RawMessage(`{"target":"other"}`)
					if d, e := guard.Authorize(c, changed); e == nil || d.Kind != execution.PolicyRequestApproval {
						t.Fatalf("grant broadened: %+v %v", d, e)
					}
					repo.approval.Status = store.ApprovalConsumed
					if _, e := guard.Authorize(c, action); e == nil {
						t.Fatal("consumed approval replayed")
					}
					repo.approval.Status = store.ApprovalApproved
					repo.run.Lease.Fence++
					if _, e := guard.Authorize(c, action); e == nil {
						t.Fatal("stale fence executed")
					}
					repo.run.Lease.Fence--
					foreign := p
					foreign.Subject = uuid.NewString()
					foreignCtx, e := execution.WithPrincipal(c, foreign)
					if e != nil {
						t.Fatal(e)
					}
					if _, e := guard.Authorize(foreignCtx, action); e == nil {
						t.Fatal("foreign actor executed")
					}
				})
			}
			// Mandate denial uses the real directory/network/configuration resolver with
			// explicit current disables; enabled Chat tools now belong to new mandates.
			backend, user := setupChannelResolverFixture(t, "admission", "team", "telegram", "linked")
			ref := store.BotMandateRef{ID: uuid.New(), BotID: bid, Revision: 1, OwnerID: user, OrgSlug: "admission", TeamSlug: "team"}
			policyCtx, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: user, OrgSlug: "admission", TeamSlug: "team", Authenticated: true})
			if err != nil {
				t.Fatal(err)
			}
			policyCtx = store.WithDisabledTools(policyCtx, []string{"shell_command", "run_flow"})
			resolved, err := newProductionBotMandatePolicy(backend, &config.AppConfig{})(policyCtx, ref)
			if err != nil {
				t.Fatal(err)
			}
			var allowed []string
			for _, constraint := range resolved.Constraints {
				if constraint.Action == execution.CapabilityToolExecute {
					allowed = append(allowed, constraint.Resources...)
				}
			}
			policy, err := execution.NewRunPolicy(execution.RunPolicySpec{Identity: identity, Level: execution.AutonomyScoped, AllowedTools: allowed})
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"shell_command", "run_flow"} {
				a, _ := (launcher.BotCatalogueClassifier{}).DescribeAction(ctx, name, json.RawMessage(`{}`))
				d := execution.EvaluateRunPolicy(execution.WithRunPolicy(ctx, policy), a, time.Now())
				if d.Kind != execution.PolicyDeny || !strings.Contains(d.Reason, `"`+name+`" is not in allowed_tools`) {
					t.Fatalf("mandate ceiling: %+v", d)
				}
			}
		})
	}
}
