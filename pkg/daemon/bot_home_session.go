package daemon

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
)

func prepareBoundBotHomeSession(ctx context.Context, backend sandbox.Backend, binding *sandbox.BotHomeBinding, sessionID string) error {
	if prepared, ok := backend.(sandbox.BotHomeSessionPreparer); ok {
		return prepared.PrepareBotHomeSession(ctx, binding, sessionID)
	}
	binder, ok := backend.(sandbox.BotHomeSessionBinder)
	if !ok {
		return nil
	}
	if err := binder.BindBotHomeSession(binding, sessionID); err != nil {
		return err
	}
	if err := backend.StartSession(ctx, sessionID); err != nil {
		return err
	}
	return backend.WaitForSessionReady(ctx, sessionID)
}

// prepareExistingBotHomeSession verifies retained storage without starting compute.
func (w *BotWorker) prepareExistingBotHomeSession(ctx context.Context, repo store.BotStore, id store.BotID) (errResult error) {
	// Attachments are operation-owned; file bytes and authorization stay fresh.
	ctx, endFiles := sandbox.WithBotHomeFileOperation(ctx)
	defer func() { errResult = errors.Join(errResult, endFiles()) }()
	b, err := repo.Get(ctx, id)
	if err != nil {
		return err
	}
	if b == nil || b.Home.ID == uuid.Nil {
		return nil
	}
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Validate() != nil || p.Subject != b.OwnerID.String() {
		return store.ErrBotForbidden
	}
	_, h, err := entstore.ResolveBotHomeBinding(ctx, repo, id)
	if err != nil {
		return err
	}
	recovery, ok := w.config.Sandbox.(sandbox.BotHomeRecoveryBackend)
	if !ok {
		return store.ErrBotUnsupported
	}
	return recovery.RecoverBotHome(ctx, &h)
}
func prepareBotHomeSession(ctx context.Context, backend sandbox.Backend, pool sandbox.ToolNodePool, b store.Bot, binding *sandbox.BotHomeBinding, template string) error {
	binder, ok := backend.(sandbox.BotHomeSessionBinder)
	if !ok {
		return nil
	}
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || b.HomeSessionID == uuid.Nil || pool == nil || binding == nil || binding.Scope.UserID != b.OwnerID.String() || p.Subject != b.OwnerID.String() || p.OrgSlug != binding.Scope.OrgID || (b.Scope == store.BotScopeTeam && p.TeamSlug != binding.Scope.TeamID) {
		return store.ErrBotForbidden
	}
	// Provisioning registers storage; executor-capable backends must wait for
	// the supervisor's durable leased reservation before allocating any compute.
	if _, ok := backend.(sandbox.BotRunExecutorBackend); ok {
		return nil
	}
	id := b.HomeSessionID.String()
	if err := binder.BindBotHomeSession(binding, id); err != nil {
		return err
	}
	pool.SetSessionScope(id, binding.Scope.OrgID, binding.Scope.TeamID)
	if err := sandbox.BindBotHome(pool, id, binding); err != nil {
		return err
	}
	return sandbox.EnsureToolClientReady(ctx, pool.GetOrCreateWithTemplate(id, template), id)
}
