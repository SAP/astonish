package launcher

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type canonicalProvisionBackend struct {
	homeManagerBackend
	session     string
	calls       int
	legacyCalls int
	kind        sandbox.BackendKind
}

func (b *canonicalProvisionBackend) Kind() sandbox.BackendKind { return b.kind }
func (b *canonicalProvisionBackend) EnsureBotHome(ctx context.Context, scope sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error) {
	b.legacyCalls++
	return b.homeManagerBackend.EnsureBotHome(ctx, scope)
}
func (b *canonicalProvisionBackend) EnsureBotHomeSession(_ context.Context, scope sandbox.BotHomeScope, session string) (*sandbox.BotHomeBinding, error) {
	b.calls++
	b.session = session
	return &sandbox.BotHomeBinding{Scope: scope, Backend: b.kind, Ref: "canonical"}, nil
}

type ownedProvisionBackend struct {
	canonicalProvisionBackend
	ownership  store.BotScope
	ownedCalls int
	recoveries int
	err        error
	recovered  *sandbox.BotHomeBinding
}

func (b *ownedProvisionBackend) EnsureBotHomeOwnedSession(_ context.Context, scope sandbox.BotHomeScope, ownership store.BotScope, session string) (*sandbox.BotHomeBinding, error) {
	b.ownedCalls++
	b.ownership, b.session = ownership, session
	if b.err != nil {
		return nil, b.err
	}
	return &sandbox.BotHomeBinding{Scope: scope, Backend: b.kind, Ref: "owned"}, nil
}
func (b *ownedProvisionBackend) RecoverBotHome(_ context.Context, h *sandbox.BotHomeBinding) error {
	b.recoveries++
	b.recovered = h.Clone()
	return b.err
}
func provisionFixture(t *testing.T, ownership store.BotScope) (context.Context, store.Bot) {
	t.Helper()
	owner := uuid.New()
	ctx, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	return ctx, store.Bot{ID: uuid.New(), OwnerID: owner, HomeSessionID: uuid.New(), Scope: ownership, Revision: 1, Status: store.BotActive}
}
func TestBotHomeManagerProvisionCanonicalSession(t *testing.T) {
	for _, kind := range []sandbox.BackendKind{sandbox.BackendKindDocker, sandbox.BackendKindK8s} {
		for _, ownership := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
			t.Run(string(kind)+"/"+string(ownership), func(t *testing.T) {
				ctx, saved := provisionFixture(t, ownership)
				backend := &ownedProvisionBackend{canonicalProvisionBackend: canonicalProvisionBackend{kind: kind}}
				m := &BotHomeManager{Backend: backend, Bots: homeManagerStore{b: saved}, Scope: store.BotScopeTeam}
				actual, err := m.Provision(ctx, saved)
				if err != nil || actual == nil || backend.session != saved.HomeSessionID.String() || backend.ownedCalls != 1 || backend.ownership != ownership || backend.calls != 0 || backend.legacyCalls != 0 {
					t.Fatalf("owned canonical provisioning: %+v %+v %v", actual, backend, err)
				}
				if actual.Scope.TeamID != "team" || actual.Scope.UserID != saved.OwnerID.String() {
					t.Fatalf("tenant locator changed: %+v", actual.Scope)
				}
				forged := saved
				forged.HomeSessionID = uuid.New()
				if _, err := m.Provision(ctx, forged); !errors.Is(err, store.ErrBotConflict) || backend.ownedCalls != 1 {
					t.Fatalf("forged session provisioned: %v", err)
				}
				saved.HomeSessionID = uuid.Nil
				m.Bots = homeManagerStore{b: saved}
				if _, err := m.Provision(ctx, saved); !errors.Is(err, store.ErrBotConflict) || backend.ownedCalls != 1 {
					t.Fatalf("missing canonical session provisioned: %v", err)
				}
			})
		}
	}
}
func TestBotHomeManagerProvisionOwnedFailClosed(t *testing.T) {
	ctx, saved := provisionFixture(t, store.BotScopePersonal)
	for _, kind := range []sandbox.BackendKind{sandbox.BackendKindDocker, sandbox.BackendKindK8s} {
		t.Run(string(kind), func(t *testing.T) {
			old := &canonicalProvisionBackend{kind: kind}
			m := &BotHomeManager{Backend: old, Bots: homeManagerStore{b: saved}}
			if _, err := m.Provision(ctx, saved); !errors.Is(err, store.ErrBotUnsupported) || old.calls != 0 || old.legacyCalls != 0 {
				t.Fatalf("missing capability allocated: %+v %v", old, err)
			}
			owned := &ownedProvisionBackend{canonicalProvisionBackend: canonicalProvisionBackend{kind: kind}, err: errors.New("owned storage unavailable")}
			m.Backend = owned
			if _, err := m.Provision(ctx, saved); !errors.Is(err, store.ErrBotUnsupported) || owned.ownedCalls != 1 || owned.calls != 0 || owned.legacyCalls != 0 {
				t.Fatalf("owned failure fell back: %+v %v", owned, err)
			}
		})
	}
}
func TestBotHomeManagerProvisionRegisteredExactRecovery(t *testing.T) {
	for _, ref := range []string{"historical-recorded-reference", "owned-recorded-reference"} {
		t.Run(ref, func(t *testing.T) {
			ctx, saved := provisionFixture(t, store.BotScopePersonal)
			saved.Home = store.BotHomeBinding{ID: uuid.New(), BotID: saved.ID, Scope: saved.Scope, Backend: string(sandbox.BackendKindDocker), StorageKey: ref, Revision: 1}
			backend := &ownedProvisionBackend{canonicalProvisionBackend: canonicalProvisionBackend{kind: sandbox.BackendKindDocker}}
			m := &BotHomeManager{Backend: backend, Bots: homeManagerStore{b: saved}, resolveBinding: resolveManagerTestBinding}
			for i := 0; i < 2; i++ {
				actual, err := m.Provision(ctx, saved)
				if err != nil || actual == nil || actual.Ref != ref || backend.recovered == nil || *actual != *backend.recovered {
					t.Fatalf("registered reference replaced: %+v %v", actual, err)
				}
			}
			// Recovery is allowed even when the backend lacks the new allocator.
			legacy := &canonicalProvisionBackend{kind: sandbox.BackendKindDocker, homeManagerBackend: homeManagerBackend{binding: *backend.recovered}}
			m.Backend = legacy
			if actual, err := m.Provision(ctx, saved); err != nil || actual.Ref != ref || legacy.calls != 0 || legacy.legacyCalls != 0 {
				t.Fatalf("recorded legacy backend reallocated: %+v %v", actual, err)
			}
			m.Backend = backend
			backend.err = store.ErrBotNotFound
			if _, err := m.Provision(ctx, saved); !errors.Is(err, store.ErrBotNotFound) {
				t.Fatalf("missing storage recovered: %v", err)
			}
			if backend.ownedCalls != 0 || backend.calls != 0 || backend.legacyCalls != 0 || backend.recoveries != 3 {
				t.Fatalf("retry allocated: %+v", backend)
			}
		})
	}
}
func TestBotHomeManagerProvisionOpenShellCompatibility(t *testing.T) {
	ctx, saved := provisionFixture(t, store.BotScopePersonal)
	scope := sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: saved.OwnerID.String(), BotID: saved.ID.String()}
	backend := &homeManagerBackend{binding: sandbox.BotHomeBinding{Scope: scope, Backend: sandbox.BackendKindOpenShell, Ref: "openshell-home"}}
	m := &BotHomeManager{Backend: backend, Bots: homeManagerStore{b: saved}}
	actual, err := m.Provision(ctx, saved)
	if err != nil || !actual.Equal(&backend.binding) {
		t.Fatalf("OpenShell compatibility: %+v %v", actual, err)
	}
}
