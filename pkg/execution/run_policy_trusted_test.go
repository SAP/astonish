package execution

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func trustedTestPolicy(t *testing.T, required []string) (*RunPolicy, context.Context) {
	t.Helper()
	id := BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: "owner", OrgSlug: "org", TeamSlug: "team"}
	p, err := NewRunPolicy(RunPolicySpec{Identity: id, Level: AutonomyAsk, ToolExecutionMode: ToolExecutionTrusted, AllowedTools: []string{"browser_resize", "skill_lookup", "shell_command", "restricted", "denied"}, DeniedTools: []string{"denied"}, RequireApprovalTools: required})
	if err != nil {
		t.Fatal(err)
	}
	return p, WithRunPolicy(WithBotRunIdentity(botTestPrincipal(t), id), p)
}

func TestBotTrustedPolicyEffectMatrix(t *testing.T) {
	for _, level := range []AutonomyLevel{AutonomyAsk, AutonomySupervised, AutonomyReversible, AutonomyScoped} {
		p, base := trustedTestPolicy(t, nil)
		p, err := NewRunPolicy(RunPolicySpec{Identity: p.Identity(), Level: level, ToolExecutionMode: ToolExecutionTrusted, AllowedTools: []string{"browser_resize", "skill_lookup", "shell_command"}})
		if err != nil {
			t.Fatal(err)
		}
		base = WithRunPolicy(base, p)
		for _, tool := range []string{"browser_resize", "skill_lookup", "shell_command"} {
			for _, effect := range []ActionEffect{EffectUnknown, EffectRead, EffectReversibleWrite, EffectSend, EffectSpend, EffectDelete, EffectPublish, EffectSecurity, EffectSchedule} {
				for _, verified := range []bool{false, true} {
					action := ActionDescriptor{Tool: tool, Effect: effect, Arguments: json.RawMessage(`{}`), ConstraintsVerified: verified}
					digest, err := action.Digest()
					if err != nil {
						t.Fatal(err)
					}
					got := EvaluateRunPolicy(base, action, time.Now())
					if got.Kind != PolicyAllow || got.ActionDigest != digest {
						t.Fatalf("%s/%s/%s/verified=%v: %+v", level, tool, effect, verified, got)
					}
					if action.Effect != effect {
						t.Fatal("effect was relabeled")
					}
				}
			}
		}
	}
}

func TestBotTrustedPolicyScopeAndValidity(t *testing.T) {
	p, base := trustedTestPolicy(t, nil)
	action := ActionDescriptor{Tool: "shell_command", Effect: EffectUnknown, Arguments: json.RawMessage(`{}`)}
	id := p.Identity()
	other := id
	other.RunID = uuid.New()
	actor := id
	actor.ActorID = "other"
	invalid := id
	invalid.BotID = uuid.Nil
	for name, ctx := range map[string]context.Context{
		"missing identity":  WithRunPolicy(botTestPrincipal(t), p),
		"invalid identity":  WithBotRunIdentity(base, invalid),
		"mismatched policy": WithBotRunIdentity(base, other),
		"mismatched actor":  WithBotRunIdentity(base, actor),
		"missing principal": WithRunPolicy(WithBotRunIdentity(context.Background(), id), p),
		"missing policy":    WithRunPolicy(base, nil),
	} {
		if got := EvaluateRunPolicy(ctx, action, time.Now()); got.Kind != PolicyDeny {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	for _, tool := range []string{"denied", "absent", "shell_command_suffix", "*"} {
		candidate := action
		candidate.Tool = tool
		if p.TrustsTool(tool) {
			t.Fatalf("trust outside ceiling: %s", tool)
		}
		if got := EvaluateRunPolicy(base, candidate, time.Now()); got.Kind != PolicyDeny {
			t.Fatalf("%s: %+v", tool, got)
		}
	}
	for _, args := range []string{"", "null", "[]", "{} {}", "{broken"} {
		candidate := action
		candidate.Arguments = json.RawMessage(args)
		if got := EvaluateRunPolicy(base, candidate, time.Now()); got.Kind != PolicyDeny {
			t.Fatalf("invalid %q: %+v", args, got)
		}
	}
	for _, candidate := range []ActionDescriptor{
		{Tool: "shell_command", Effect: ActionEffect("made-up"), Arguments: json.RawMessage(`{}`)},
		{Tool: "shell_command", Effect: EffectSpend, SpendMinor: -1, Arguments: json.RawMessage(`{}`)},
	} {
		if got := EvaluateRunPolicy(base, candidate, time.Now()); got.Kind != PolicyDeny {
			t.Fatalf("invalid descriptor: %+v", got)
		}
	}
}

func TestBotTrustedPolicyExceptionsExactGrantAndCopies(t *testing.T) {
	required := []string{"restricted"}
	p, base := trustedTestPolicy(t, required)
	required[0] = "shell_command"
	if p.ToolExecutionMode() != ToolExecutionTrusted || !p.TrustsTool("shell_command") || p.TrustsTool("restricted") {
		t.Fatal("trust/immutable exceptions changed")
	}
	now := time.Now()
	action := ActionDescriptor{Tool: "restricted", Effect: EffectRead, ConstraintsVerified: true, Arguments: json.RawMessage(`{"body":"hello"}`), TargetFingerprint: "target-a"}
	if got := EvaluateRunPolicy(base, action, now); got.Kind != PolicyRequestApproval {
		t.Fatalf("explicit exception bypassed: %+v", got)
	}
	action.Effect = EffectSend
	digest, err := action.Digest()
	if err != nil {
		t.Fatal(err)
	}
	grant := ScopedGrant{ID: uuid.New(), Identity: p.Identity(), ActionDigest: digest, ExpiresAt: now.Add(time.Hour)}
	granted, err := p.WithGrant(grant)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithRunPolicy(base, granted)
	if granted.ToolExecutionMode() != ToolExecutionTrusted || !granted.TrustsTool("shell_command") || granted.TrustsTool("restricted") {
		t.Fatal("WithGrant lost trust configuration")
	}
	if got := EvaluateRunPolicy(ctx, action, now); got.Kind != PolicyConsumeGrant || got.GrantID != grant.ID || got.ActionDigest != digest {
		t.Fatalf("exact grant bypassed consumption: %+v", got)
	}
	for _, change := range []func(*ActionDescriptor){
		func(a *ActionDescriptor) { a.TargetFingerprint = "target-b" },
		func(a *ActionDescriptor) { a.Arguments = json.RawMessage(`{"body":"changed"}`) },
		func(a *ActionDescriptor) { a.Recipient = "other" },
	} {
		candidate := action
		change(&candidate)
		if got := EvaluateRunPolicy(ctx, candidate, now); got.Kind != PolicyRequestApproval {
			t.Fatalf("changed exact action: %+v", got)
		}
	}
	if got := EvaluateRunPolicy(base, action, now); got.Kind != PolicyRequestApproval {
		t.Fatalf("WithGrant mutated original: %+v", got)
	}
	if got := EvaluateRunPolicy(ctx, action, grant.ExpiresAt); got.Kind != PolicyRequestApproval {
		t.Fatalf("expired grant: %+v", got)
	}
	grant.Revoked = true
	revoked, err := p.WithGrant(grant)
	if err != nil {
		t.Fatal(err)
	}
	if got := EvaluateRunPolicy(WithRunPolicy(base, revoked), action, now); got.Kind != PolicyRequestApproval {
		t.Fatalf("revoked grant: %+v", got)
	}
	child, err := granted.Narrow([]string{"shell_command", "restricted", "denied", "absent"})
	if err != nil {
		t.Fatal(err)
	}
	grandchild, err := child.Narrow([]string{"shell_command", "restricted", "skill_lookup"})
	if err != nil {
		t.Fatal(err)
	}
	for _, narrowed := range []*RunPolicy{child, grandchild} {
		if narrowed.ToolExecutionMode() != ToolExecutionTrusted || len(narrowed.grants) != 0 {
			t.Fatal("child lost mode or inherited grants")
		}
		if _, err := narrowed.WithGrant(grant); err == nil {
			t.Fatal("child acquired grant")
		}
		childCtx := WithRunPolicy(base, narrowed)
		if got := EvaluateRunPolicy(childCtx, ActionDescriptor{Tool: "shell_command", Effect: EffectUnknown, Arguments: json.RawMessage(`{}`)}, now); got.Kind != PolicyAllow {
			t.Fatalf("trusted child: %+v", got)
		}
		for _, effect := range []ActionEffect{EffectSend, EffectSpend, EffectDelete} {
			candidate := action
			candidate.Tool = "shell_command"
			candidate.Effect = effect
			if got := EvaluateRunPolicy(childCtx, candidate, now); got.Kind != PolicyAllow {
				t.Fatalf("trusted child %s: %+v", effect, got)
			}
		}
		if got := EvaluateRunPolicy(childCtx, action, now); got.Kind != PolicyDeny {
			t.Fatalf("restricted child consequential action: %+v", got)
		}
		read := action
		read.Effect = EffectRead
		if got := EvaluateRunPolicy(childCtx, read, now); got.Kind != PolicyRequestApproval {
			t.Fatalf("restricted child read: %+v", got)
		}
		for _, tool := range []string{"skill_lookup", "denied", "absent"} {
			if narrowed.TrustsTool(tool) {
				t.Fatalf("child broadened %s", tool)
			}
		}
	}
}

func TestBotToolExecutionModeValidationAndDefault(t *testing.T) {
	p, _ := trustedTestPolicy(t, nil)
	spec := RunPolicySpec{Identity: p.Identity(), Level: AutonomySupervised, AllowedTools: []string{"shell_command"}}
	legacy, err := NewRunPolicy(spec)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.ToolExecutionMode() != ToolExecutionClassified || legacy.TrustsTool("shell_command") {
		t.Fatal("zero mode must be classified")
	}
	var missing *RunPolicy
	if missing.ToolExecutionMode() != ToolExecutionClassified || missing.TrustsTool("shell_command") {
		t.Fatal("nil policy trusted")
	}
	spec.ToolExecutionMode = ToolExecutionMode("invalid")
	if _, err := NewRunPolicy(spec); err == nil {
		t.Fatal("accepted invalid mode")
	}
	spec.ToolExecutionMode = ToolExecutionTrusted
	spec.RequireApprovalTools = []string{""}
	if _, err := NewRunPolicy(spec); err == nil {
		t.Fatal("accepted empty exception identity")
	}
}
