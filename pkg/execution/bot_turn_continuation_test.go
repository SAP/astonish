package execution

import (
	"context"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestBotContinuationCannotWidenOrRenewLive(t *testing.T) {
	p := Principal{Kind: PrincipalKindUser, Authentication: AuthMethodOAuth, Surface: SurfaceStudio, Subject: "u", OrgSlug: "o", TeamSlug: "t", Authenticated: true, Scopes: []string{"chat"}}
	ctx, _ := WithPrincipal(context.Background(), p)
	ctx, _ = WithAuthenticationEvidence(ctx, AuthenticationEvidence{Method: AuthMethodOAuth, ExpiresAt: time.Now().Add(time.Hour)})
	id := BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: "u", OrgSlug: "o", TeamSlug: "t"}
	registry := NewBotTurnAuthorizationRegistry(3)
	first, err := registry.Register(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.RegisterContinuation(ctx, id, first.CallerCeiling()); err == nil {
		t.Fatal("renewed live authority")
	}
	registry.mu.Lock()
	expired := registry.entries[id]
	expired.Evidence.ExpiresAt = time.Now().Add(-time.Second)
	registry.entries[id] = expired
	registry.mu.Unlock()
	if _, err = registry.Resolve(id); err == nil {
		t.Fatal("expired authority resolved")
	}
	p.Scopes = append(p.Scopes, "tool:execute")
	ctx, _ = WithPrincipal(context.Background(), p)
	ctx, _ = WithAuthenticationEvidence(ctx, AuthenticationEvidence{Method: AuthMethodOAuth, ExpiresAt: time.Now().Add(time.Hour)})
	next, err := registry.RegisterContinuation(ctx, id, first.CallerCeiling())
	if err != nil {
		t.Fatal(err)
	}
	if (CapabilityAuthorizer{}).Authorize(next.Principal, CapabilityToolExecute) == nil {
		t.Fatal("widened original scope ceiling")
	}
	registry.Cancel(id)
	p.Authentication = AuthMethodPlatformJWT
	ctx, _ = WithPrincipal(context.Background(), p)
	ctx, _ = WithAuthenticationEvidence(ctx, AuthenticationEvidence{Method: AuthMethodPlatformJWT, ExpiresAt: time.Now().Add(time.Hour)})
	if _, err = registry.RegisterContinuation(ctx, id, first.CallerCeiling()); err == nil {
		t.Fatal("authentication method widened")
	}
}

func TestBotContinuationRenewalNeedsFreshNarrowedAuthority(t *testing.T) {
	p := Principal{Kind: PrincipalKindUser, Authentication: AuthMethodOAuth, Surface: SurfaceStudio, Subject: "u", OrgSlug: "o", TeamSlug: "t", Authenticated: true, Scopes: []string{"chat"}}
	at := func(p Principal, ttl time.Duration) context.Context {
		ctx, _ := WithPrincipal(context.Background(), p)
		ctx, _ = WithAuthenticationEvidence(ctx, AuthenticationEvidence{Method: p.Authentication, ExpiresAt: time.Now().Add(ttl)})
		return ctx
	}
	id := BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: "u", OrgSlug: "o", TeamSlug: "t"}
	registry := NewBotTurnAuthorizationRegistry(3)
	first, err := registry.Register(at(p, time.Minute), id)
	if err != nil {
		t.Fatal(err)
	}
	renewed, err := registry.RenewContinuation(at(p, time.Hour), id, first.CallerCeiling())
	if err != nil {
		t.Fatal(err)
	}
	if !renewed.CallerCeiling().ExpiresAt.After(first.CallerCeiling().ExpiresAt) {
		t.Fatal("renewal did not extend the caller window from fresh evidence")
	}
	if resolved, err := registry.Resolve(id); err != nil || !resolved.CallerCeiling().ExpiresAt.Equal(renewed.CallerCeiling().ExpiresAt) {
		t.Fatalf("live entry not replaced: %v", err)
	}
	if _, err := registry.RenewContinuation(context.Background(), id, first.CallerCeiling()); err == nil {
		t.Fatal("renewed without request evidence")
	}
	for name, changed := range map[string]func(Principal) Principal{
		"subject": func(p Principal) Principal { p.Subject = "other"; return p },
		"team":    func(p Principal) Principal { p.TeamSlug = "other"; return p },
		"auth":    func(p Principal) Principal { p.Authentication = AuthMethodPlatformJWT; return p },
		"viewer":  func(p Principal) Principal { p.Roles = append(p.Roles, "viewer"); return p },
	} {
		if _, err := registry.RenewContinuation(at(changed(p), time.Hour), id, first.CallerCeiling()); err == nil {
			t.Fatalf("%s change renewed authority", name)
		}
	}
	if resolved, err := registry.Resolve(id); err != nil || !resolved.CallerCeiling().ExpiresAt.Equal(renewed.CallerCeiling().ExpiresAt) {
		t.Fatal("rejected renewal altered the live entry")
	}
}
