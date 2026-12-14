package docker

import (
	"context"
	"strings"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
)

// Restore generations retain logical scope while selecting new physical storage.
// No arbitrary volume alias is accepted: the scope hash and canonical UUID are
// required, in addition to the existing volume ownership/driver validation.
func validBotHomeVolume(b *sandbox.BotHomeBinding) bool {
	if b == nil {
		return false
	}
	base := botHomeVolume(b.Scope)
	if b.Ref == base {
		return true
	}
	suffix, ok := strings.CutPrefix(b.Ref, base+"-restore-")
	if !ok {
		return false
	}
	id, err := uuid.Parse(suffix)
	return err == nil && id != uuid.Nil && id.String() == suffix
}
func (db *DockerBackend) CreateBotHomeRestoreTarget(ctx context.Context, scope sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error) {
	return db.CreateBotHomeRestoreTargetJournaled(ctx, scope, func(*sandbox.BotHomeBinding) error { return nil })
}

// CreateBotHomeRestoreTargetJournaled records the exact generation before Docker
// can allocate it, including ambiguous transport failures.
func (db *DockerBackend) CreateBotHomeRestoreTargetJournaled(ctx context.Context, scope sandbox.BotHomeScope, reserve func(*sandbox.BotHomeBinding) error) (*sandbox.BotHomeBinding, error) {
	if reserve == nil {
		return nil, sandbox.ErrBotHomeUnsupported
	}
	h, err := db.botStorage.NewBinding(scope, uuid.NewString())
	if err != nil {
		return nil, err
	}
	if err = reserve(h.Clone()); err != nil {
		return nil, err
	}
	if err = db.botStorage.Ensure(ctx, h); err != nil {
		return nil, err
	}
	return h, nil
}

// CreateBotHomeRestoreTargetFromSourceJournaled preserves the canonical session
// identity and reserves a fresh exact generation before any service allocation.
func (db *DockerBackend) CreateBotHomeRestoreTargetFromSourceJournaled(ctx context.Context, source *sandbox.BotHomeBinding, reserve func(*sandbox.BotHomeBinding) error) (*sandbox.BotHomeBinding, error) {
	if reserve == nil {
		return nil, sandbox.ErrBotHomeUnsupported
	}
	h, err := db.botStorage.NewRestoreBinding(source)
	if err != nil {
		return nil, err
	}
	if err = reserve(h.Clone()); err != nil {
		return nil, err
	}
	if err = db.botStorage.Ensure(ctx, h); err != nil {
		return nil, err
	}
	return h, nil
}
