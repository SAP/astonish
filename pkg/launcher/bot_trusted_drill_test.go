package launcher

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/chatruntime"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
)

func TestBotTrustedDrillScopedEngineAndChildGuard(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		name := "enabled-child"
		if blocked {
			name = "denied-child"
		}
		t.Run(name, func(t *testing.T) {
			r := newServicesParityRuntime(t, chatruntime.ResourceScopeTeam, "scheduled-bot")
			binding := botFactoryModelForTest(t, r.chat.LLM).binding
			spec := execution.RunPolicySpec{Identity: r.f.req.Policy.Identity(), Level: execution.AutonomyAsk, ToolExecutionMode: execution.ToolExecutionTrusted, AllowedTools: []string{"run_drill", "shell_command"}}
			if blocked {
				spec.DeniedTools = []string{"shell_command"}
			}
			policy, err := execution.NewRunPolicy(spec)
			if err != nil {
				t.Fatal(err)
			}
			r.f.req.Policy, binding.req.Policy = policy, policy
			binding.owner = execution.WithRunPolicy(binding.owner, policy)
			binding.workerOnly, binding.conversationID = true, r.node.session
			scope := &BotChatScope{Services: r.f.services, Sessions: r.f.sessions, Models: r.f.resolver}
			safe, err := r.f.cfg.Prepare(binding.owner, r.f.req, scope)
			if err != nil {
				t.Fatal(err)
			}
			wired, err := newBotScopedChatRuntime(r.f.ctx, &ChatFactoryConfig{AppConfig: &config.AppConfig{}}, &botChatDependencies{binding: binding, scope: scope, safe: safe, llm: provider.NewPlaceholderLLM(), credentials: scope.Services.Credentials})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(wired.Cleanup)
			r.chat = wired.ChatAgent
			// Retry-capable drills cannot be represented by the historic static capture.
			// They must reach the ordinary scoped engine under trusted execution.
			fs := r.f.services.Flows.(servicesParityFlows)
			fs.data["first"] = strings.Replace(fs.data["first"], "nodes:\n", "drill_config:\n  max_retries: 1\nnodes:\n", 1)
			result, err := r.invoke(t, r.f.ctx, "run_drill", map[string]any{"suite_name": "suite"})
			if len(r.guard.seen) == 0 || r.guard.seen[0] != "run_drill" {
				t.Fatalf("parent skipped live guard: %v, %v", r.guard.seen, err)
			}
			if blocked {
				if len(r.node.calls) != 0 {
					t.Fatalf("denied child executed: %v", r.node.calls)
				}
				raw, _ := json.Marshal(result)
				if err == nil && !strings.Contains(string(raw), "fail") && !strings.Contains(string(raw), "error") {
					t.Fatalf("denial was not reported: %s", raw)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if len(r.node.calls) != 1 || r.node.calls[0] != "shell_command" {
					t.Fatalf("scoped child did not run: %+v, calls=%v", result, r.node.calls)
				}
				if len(r.guard.seen) != 2 || r.guard.seen[1] != "shell_command" {
					t.Fatalf("child skipped independent guard: %v", r.guard.seen)
				}
			}
			if len(r.guard.consumed) != 0 {
				t.Fatalf("trusted drill consumed approval: %v", r.guard.consumed)
			}
		})
	}
}

func TestBotTrustedDrillCaptureExceptions(t *testing.T) {
	f := newBotFactoryFixture(t)
	owner := store.WithTeamFlowStore(store.WithTeamSlug(f.ctx, "owner-team"), servicesParityFlows{drillFlowStore{data: map[string]string{
		"suite": "name: suite\ntype: drill_suite\nsuite_config: {}\n",
		"first": "name: first\ntype: drill\nsuite: suite\nnodes:\n  - name: step\n    type: tool\n    args: {tool: shell_command, command: echo}\n",
	}}})
	args := json.RawMessage(`{"suite_name":"suite"}`)
	for _, tc := range []struct {
		name                    string
		mode                    execution.ToolExecutionMode
		required, force, narrow bool
		capture                 bool
	}{
		{name: "trusted", mode: execution.ToolExecutionTrusted},
		{name: "classified", capture: true},
		{name: "explicit-approval", mode: execution.ToolExecutionTrusted, required: true, capture: true},
		{name: "historic-resume", mode: execution.ToolExecutionTrusted, force: true, capture: true},
		{name: "narrowed-child", mode: execution.ToolExecutionTrusted, narrow: true, capture: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := execution.RunPolicySpec{Identity: f.req.Policy.Identity(), Level: execution.AutonomyAsk, ToolExecutionMode: tc.mode, AllowedTools: []string{"run_drill", "shell_command"}}
			if tc.required {
				spec.RequireApprovalTools = []string{"run_drill"}
			}
			policy, err := execution.NewRunPolicy(spec)
			if err != nil {
				t.Fatal(err)
			}
			trustedOwner := execution.WithRunPolicy(owner, policy)
			if tc.narrow {
				policy, err = policy.Narrow([]string{"shell_command"})
				if err != nil {
					t.Fatal(err)
				}
			}
			ctx := execution.WithRunPolicy(trustedOwner, policy)
			classifier := botCapturedDrillClassifier{owner: trustedOwner, fallback: BotCatalogueClassifier{}, forceCapture: tc.force}
			action, err := classifier.DescribeAction(ctx, "run_drill", args)
			if err != nil {
				t.Fatal(err)
			}
			if (len(action.TargetSnapshot) != 0) != tc.capture {
				t.Fatalf("wrong capture selection: %+v", action)
			}
			if action.Effect != execution.EffectUnknown || action.ConstraintsVerified {
				t.Fatal("trust fabricated classified authority")
			}
			if tc.capture && action.TargetFingerprint == "" {
				t.Fatal("lost historic fingerprint")
			}
		})
	}
}
