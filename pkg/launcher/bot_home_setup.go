package launcher

import (
	"context"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Provision is explicit idle Active/Paused setup, separate from Ensure's registered-only
// runtime contract. Trusted composition must authorize the requesting editor
// before establishing this live owner context and attest the returned binding.
func (m *BotHomeManager) Provision(ctx context.Context, b store.Bot) (*sandbox.BotHomeBinding, error) {
	if m == nil || m.Backend == nil || m.Bots == nil {
		return nil, store.ErrBotUnsupported
	}
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Validate() != nil || p.Kind != execution.PrincipalKindUser || p.Subject != b.OwnerID.String() {
		return nil, store.ErrBotForbidden
	}
	current, err := m.Bots.Get(ctx, b.ID)
	if err != nil {
		return nil, err
	}
	if current == nil || current.Revision != b.Revision || (current.Status != store.BotActive && current.Status != store.BotPaused) || current.OwnerID != b.OwnerID || current.Scope != b.Scope {
		return nil, store.ErrBotConflict
	}
	// Registered identity wins over every provisioning capability, including
	// historical references. Missing storage must never allocate a replacement.
	if current.Home.ID != uuid.Nil {
		resolved, actual, err := m.resolve(ctx, current.ID)
		if err != nil {
			return nil, err
		}
		if resolved == nil || resolved.Revision != current.Revision || resolved.OwnerID != current.OwnerID || resolved.Scope != current.Scope || resolved.Home != current.Home || resolved.HomeSessionID != current.HomeSessionID {
			return nil, store.ErrBotConflict
		}
		return actual, nil
	}
	scope := sandbox.BotHomeScope{OrgID: p.OrgSlug, TeamID: p.TeamSlug, UserID: p.Subject, BotID: current.ID.String()}
	var actual *sandbox.BotHomeBinding
	if ownedBackend, ok := m.Backend.(sandbox.BotHomeOwnedSessionBackend); ok {
		if current.HomeSessionID == uuid.Nil || current.HomeSessionID != b.HomeSessionID {
			return nil, store.ErrBotConflict
		}
		actual, err = ownedBackend.EnsureBotHomeOwnedSession(ctx, scope, current.Scope, current.HomeSessionID.String())
	} else {
		// Shared managed backends require explicit authorized ownership.
		// OpenShell and legacy/local adapters retain their existing contract.
		if backend, ok := m.Backend.(interface{ Kind() sandbox.BackendKind }); ok {
			switch backend.Kind() {
			case sandbox.BackendKindDocker, sandbox.BackendKindK8s:
				return nil, store.ErrBotUnsupported
			}
		}
		if sessionBackend, ok := m.Backend.(sandbox.BotHomeSessionBackend); ok {
			if current.HomeSessionID == uuid.Nil || current.HomeSessionID != b.HomeSessionID {
				return nil, store.ErrBotConflict
			}
			actual, err = sessionBackend.EnsureBotHomeSession(ctx, scope, current.HomeSessionID.String())
		} else {
			actual, err = m.Backend.EnsureBotHome(ctx, scope)
		}
	}
	if err != nil {
		return nil, store.ErrBotUnsupported
	}
	if actual == nil || actual.Validate() != nil || actual.Scope != scope {
		return nil, store.ErrBotConflict
	}
	return actual, nil
}
