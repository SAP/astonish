package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
)

// Coverage map for TestBotConfiguredSearchOwnerResumeHTTP's former 12 rows:
// normal, dispatch-credential and extra-tool retain both scoped HTTP/worker journeys.
// personal/credential retains the complete changed-attempt -> restore -> pinned
// checkpoint revocation journey. Model/provider and the duplicated team/credential
// fingerprint variations live here, at the real shared worker executable boundary.
// This test does NOT replace the retained durable checkpoint/restoration evidence.
func TestBotSharedSearchTargetDriftContract(t *testing.T) {
	for _, drift := range []string{"model", "provider", "credential"} {
		t.Run(drift, func(t *testing.T) {
			f, _, episode := researchFixture(t)
			f.req.Run.IdempotencyKey = "owner-confirmed-fixture"
			ref := f.req.Mandate.Authorization.Snapshot().Ref
			f.req.Run.MandateRef = &ref
			f.req.Principal = f.req.Mandate.Authorization.Principal(f.req.Principal.Surface)
			f.ctx, _ = execution.WithPrincipal(context.Background(), f.req.Principal)
			budget := &sharedSearchBudget{}
			f.req.Budget = budget
			var err error
			f.req.Policy, err = execution.NewRunPolicy(execution.RunPolicySpec{Identity: f.req.Policy.Identity(), Level: execution.AutonomyScoped, AllowedTools: []string{"perplexity_web_search", "web_fetch"}})
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := BotScopedChatConfig(f.ctx, knowledgeScope(f))
			if err != nil {
				t.Fatal(err)
			}
			search := &knowledgeModel{text: "Controlled sourced answer https://evidence.example/source"}
			factoryCalls := 0
			factory := func(ctx context.Context, p, m string, selected *config.AppConfig) (model.LLM, error) {
				factoryCalls++
				if !provider.IsConfinedProviderSecrets(ctx) || p != "search" || m != "sonar" || selected.Providers[p]["api_key"] != "team-secret" {
					t.Fatal("lost scoped executable")
				}
				return search, nil
			}
			prepare := f.cfg.Prepare
			f.cfg.Prepare = func(ctx context.Context, req bot.RunRequest, scope *BotChatScope) (*BotChatSafeResources, error) {
				safe, err := prepare(ctx, req, scope)
				if err == nil {
					safe.ChatConfig = cfg
					safe.Catalog = &ChatCatalogResources{Pool: &catalogTestPool{}}
					safe.ProviderFactory = factory
					safe.Research = episode
					safe.PolicyRuntime.Classifier = BotCatalogueClassifier{}
					safe.PolicyRuntime.Mandate = req.Mandate
				}
				return safe, err
			}
			runtime, err := f.construct(t)
			if err != nil {
				t.Fatal(err)
			}
			defer runtime.Cleanup()
			worker, err := runtime.WorkerFactory(f.ctx, api.BotEmployeeWorkerRequest{Request: f.req, ConversationID: f.req.Run.SessionID.String(), Sessions: runtime.SessionService})
			if err != nil {
				t.Fatal(err)
			}
			defer worker.Cleanup()
			entry := worker.Agent.ToolIndex.GetToolEntry("perplexity_web_search")
			if entry == nil {
				t.Fatal("missing actual shared worker search")
			}
			args := map[string]any{"query": "Stock Market News overview", "max_results": float64(2)}
			raw, _ := json.Marshal(args)
			classifier := botScopedSearchClassifier{services: f.services, config: cfg, fallback: BotCatalogueClassifier{}}
			original, err := classifier.DescribeAction(f.ctx, entry.Tool.Name(), raw)
			if err != nil {
				t.Fatal(err)
			}
			originalDigest, err := original.Digest()
			if err != nil {
				t.Fatal(err)
			}
			if original.Effect != execution.EffectUnknown || original.ConstraintsVerified || !strings.HasPrefix(original.TargetFingerprint, "provider-config-v1:") {
				t.Fatalf("generic search acquired implicit authority: %+v", original)
			}
			platformRow := f.services.PlatformSettings.(botKnowledgePlatformSettings).row
			teamRow := f.services.Settings.(botKnowledgeTeamSettings).row
			platform := *platformRow
			team := *teamRow
			changed := &store.PlatformSettings{WebSearchTool: "perplexity:perplexity_web_search", PerplexityWebSearch: &store.PerplexityWebSearchSettings{Provider: "search", Model: "sonar"}, Providers: map[string]store.ProviderConfig{"search": {"api_key": "platform-secret"}}}
			switch drift {
			case "model":
				changed.PerplexityWebSearch.Model = "replacement-model"
			case "provider":
				changed.PerplexityWebSearch.Provider = "replacement-provider"
				changed.Providers["replacement-provider"] = store.ProviderConfig{"api_key": "team-secret"}
			case "credential":
				*teamRow = store.TeamSettings{Providers: map[string]store.ProviderConfig{"search": {"api_key": "replacement-secret"}}}
			}
			*platformRow = *changed
			if _, err := classifier.DescribeAction(f.ctx, entry.Tool.Name(), raw); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("prepared target admitted %s drift: %v", drift, err)
			}
			fresh, err := BotScopedChatConfig(f.ctx, knowledgeScope(f))
			if err != nil {
				t.Fatal(err)
			}
			freshClassifier := botScopedSearchClassifier{services: f.services, config: fresh, fallback: BotCatalogueClassifier{}}
			replacement, err := freshClassifier.DescribeAction(f.ctx, entry.Tool.Name(), raw)
			if err != nil {
				t.Fatal(err)
			}
			replacementDigest, err := replacement.Digest()
			if err != nil || replacement.TargetFingerprint == original.TargetFingerprint || replacementDigest == originalDigest || string(replacement.Arguments) != string(raw) {
				t.Fatal("actual target drift failed to change exact action identity")
			}
			invoke := func() (map[string]any, error) {
				return entry.Tool.(chatRuntimeRunnable).Run(runtimeCapabilityToolContext{sharedBotToolContext{proposalTestContext{botFactoryToolContext: botFactoryToolContext{base: agent.WithBotPrivateWorkerExecution(execution.WithBotRunIdentity(f.ctx, execution.BotRunIdentity{BotID: f.req.Bot.ID, RunID: f.req.Run.ID, Version: f.req.Version.Version, ActorID: f.req.Bot.OwnerID.String(), OrgSlug: f.req.Principal.OrgSlug, TeamSlug: f.req.Principal.TeamSlug}))}, sid: f.req.Run.SessionID.String()}}}, args)
			}
			if _, err := invoke(); err == nil || factoryCalls != 0 || search.calls != 0 || budget.reserved != 0 {
				t.Fatalf("changed target reached provider: err=%v factory=%d model=%d budget=%d", err, factoryCalls, search.calls, budget.reserved)
			}
			*platformRow, *teamRow = platform, team
			restored, err := classifier.DescribeAction(f.ctx, entry.Tool.Name(), raw)
			if err != nil {
				t.Fatal(err)
			}
			restoredDigest, err := restored.Digest()
			if err != nil || restoredDigest != originalDigest || restored.TargetFingerprint != original.TargetFingerprint {
				t.Fatal("restoration changed original action")
			}
			if _, err := freshClassifier.DescribeAction(f.ctx, entry.Tool.Name(), raw); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("restoration silently rebound changed construction snapshot: %v", err)
			}
			out, err := invoke()
			encoded, _ := json.Marshal(out)
			if err != nil || factoryCalls != 1 || search.calls != 1 || budget.reserved != 1 || budget.settled != 1 || !strings.Contains(string(encoded), "Controlled sourced answer") {
				t.Fatalf("restored original executable: out=%s err=%v factory=%d model=%d", encoded, err, factoryCalls, search.calls)
			}
			public, _ := json.Marshal([]execution.ActionDescriptor{original, replacement, restored})
			if strings.Contains(string(public), "team-secret") || strings.Contains(string(public), "replacement-secret") || strings.Contains(string(encoded), "team-secret") {
				t.Fatal("target binding disclosed credentials")
			}
		})
	}
}
