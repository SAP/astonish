package entstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/google/uuid"
	"io"
	"sync"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Runtime capability is installed once at daemon composition, never by a request.
// Existing scoped codecs retain the getter, so installation does not require
// mutating request repositories or lose their optional interfaces.
type botContentHomeRuntime struct {
	mu      sync.RWMutex
	backend sandbox.BotHomeFilesBackend
	staging func(context.Context, store.BotContentScope) (store.BotContentStaging, error)
}

func (s *Store) InstallBotContentHomeBackend(backend sandbox.BotHomeFilesBackend) error {
	if backend == nil {
		return store.ErrBotUnsupported
	}
	s.botContentHome.mu.Lock()
	defer s.botContentHome.mu.Unlock()
	if s.botContentHome.backend != nil {
		return store.ErrBotConflict
	}
	s.botContentHome.backend = backend
	return nil
}
func (s *Store) BotContentHomeInstalled() bool {
	s.botContentHome.mu.RLock()
	defer s.botContentHome.mu.RUnlock()
	return s.botContentHome.backend != nil
}
func (s *Store) scopedBotContentCodec(org, team string) *botContentCodec {
	getter := func() sandbox.BotHomeFilesBackend {
		s.botContentHome.mu.RLock()
		defer s.botContentHome.mu.RUnlock()
		return s.botContentHome.backend
	}
	codec := newScopedBotContentCodecWithStaging(org, team, s.openBotServiceStaging, getter)
	botHomeCodecBackends.Store(codec, getter)
	return codec
}

var botHomeCodecBackends sync.Map

const botContentHomeSelectionKey = "bot_content_home_v1"

// This is a registry attestation, not an authority grant or a host path.
// It pins personal Home's original team rather than the viewer's active team.
type botContentHomeSelection struct {
	Home    store.BotHomeBinding   `json:"home"`
	Binding sandbox.BotHomeBinding `json:"binding"`
}

// ResolveBotHomeBinding authorizes the current reader independently from the saved
// physical locator. It never derives a restored generation from active settings.
func ResolveBotHomeBinding(ctx context.Context, bots store.BotStore, id store.BotID) (store.Bot, sandbox.BotHomeBinding, error) {
	var r *botRepository
	switch s := bots.(type) {
	case *personalBotStore:
		r = s.repository()
	case *teamBotStore:
		r = s.repository()
	case *botRepository:
		r = s
	default:
		return store.Bot{}, sandbox.BotHomeBinding{}, store.ErrBotUnsupported
	}
	return r.resolveBotHomeBinding(ctx, id)
}
func (r *botRepository) resolveBotHomeBinding(ctx context.Context, id store.BotID) (store.Bot, sandbox.BotHomeBinding, error) {
	fail := func(err error) (store.Bot, sandbox.BotHomeBinding, error) {
		return store.Bot{}, sandbox.BotHomeBinding{}, err
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if _, err := r.auth.authorize(ctx, uuid.Nil, false); err != nil {
		return fail(err)
	}
	row, err := r.db.GetBot(ctx, id)
	if err != nil {
		return fail(err)
	}
	if _, err = r.auth.authorize(ctx, row.Bot.OwnerID, false); err != nil {
		return fail(err)
	}
	b := row.Bot
	if b.ID != id || id == uuid.Nil || b.OwnerID == uuid.Nil || b.Scope != r.auth.scope || b.Home.ID == uuid.Nil || b.Home.BotID != id || b.Home.Scope != b.Scope || b.Home.Revision < 1 || b.PermanentDelete {
		return fail(store.ErrBotConflict)
	}
	raw, selected := row.Metadata[botContentHomeSelectionKey]
	if selected {
		data, err := json.Marshal(raw)
		if err != nil {
			return fail(store.ErrBotConflict)
		}
		var selection botContentHomeSelection
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&selection); err != nil {
			return fail(store.ErrBotConflict)
		}
		if err = decoder.Decode(&struct{}{}); err != io.EOF {
			return fail(store.ErrBotConflict)
		}
		h := selection.Binding
		if selection.Home != b.Home || h.Validate() != nil || h.Scope.OrgID != r.auth.orgSlug || h.Scope.UserID != b.OwnerID.String() || h.Scope.BotID != id.String() || string(h.Backend) != b.Home.Backend || h.Ref != b.Home.StorageKey || (b.Scope == store.BotScopeTeam && h.Scope.TeamID != r.auth.teamSlug) {
			return fail(store.ErrBotConflict)
		}
		return b, h, nil
	}
	// Legacy selection is permitted only after existing-only backend verification.
	// A failed verification does not enter the configuration-copy transaction.
	var codec *botContentCodec
	switch db := r.db.(type) {
	case personalBotDB:
		codec = db.content
	case teamBotDB:
		codec = db.content
	default:
		return fail(store.ErrBotUnsupported)
	}
	getter, ok := botHomeCodecBackends.Load(codec)
	if !ok {
		return fail(store.ErrBotUnsupported)
	}
	backend := getter.(func() sandbox.BotHomeFilesBackend)()
	recovery, ok := backend.(sandbox.BotHomeRecoveryBackend)
	if !ok {
		return fail(store.ErrBotUnsupported)
	}
	p, _ := execution.PrincipalFromContext(ctx)
	h := sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: r.auth.orgSlug, TeamID: p.TeamSlug, UserID: b.OwnerID.String(), BotID: id.String()}, Backend: sandbox.BackendKind(b.Home.Backend), Ref: b.Home.StorageKey}
	if h.Validate() != nil {
		return fail(store.ErrBotConflict)
	}
	if err = recovery.RecoverBotHome(ctx, &h); err != nil {
		return fail(err)
	}
	if err = r.selectHomeConfiguration(ctx, h, backend); err != nil {
		return fail(err)
	}
	return r.resolveBotHomeBinding(ctx, id)
}

func openSelectedBotHome(ctx context.Context, staging store.BotContentStaging, scope store.BotContentScope, row *botStoredRecord, lookup botContentLookup, backend sandbox.BotHomeFilesBackend) (store.BotContentStaging, error) {
	raw, selected := row.Metadata[botContentHomeSelectionKey]
	if !selected {
		return staging, nil
	}
	fail := func(err error) (store.BotContentStaging, error) { return nil, errors.Join(err, staging.Close()) }
	if backend == nil {
		return fail(store.ErrBotUnsupported)
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return fail(err)
	}
	var selection botContentHomeSelection
	if err = json.Unmarshal(data, &selection); err != nil {
		return fail(err)
	}
	if selection.Home != row.Bot.Home {
		return fail(store.ErrBotConflict)
	}
	guard := func(commit func() error) error {
		current, err := lookup(ctx, row.Bot.ID)
		if err != nil {
			return err
		}
		if current.Bot.OwnerID != row.Bot.OwnerID || current.Bot.Scope != row.Bot.Scope || current.Bot.Home != selection.Home || current.Bot.PermanentDelete {
			return store.ErrBotConflict
		}
		return commit()
	}
	home, err := newBotHomeContent(staging, scope, row.Bot, selection.Binding, backend, guard)
	if err != nil {
		return fail(err)
	}
	// Content hydration is also used by read-only history, run inspection and
	// backup. It must never start compute. The retained-file transport owns cold
	// attachments; execution admission explicitly prepares the original session
	// before entering transactions that require live tools.
	return home, nil
}

// InstallBotContentFileService installs private storage independently of execution.
func (s *Store) InstallBotContentFileService(client *sandbox.FileServiceClient, instance, audience string, sign func(sandbox.FileServiceGrant) (string, error)) error {
	if s == nil || client == nil || sign == nil || !store.ValidFileStorageIdentity(instance) || !store.ValidFileStorageIdentity(audience) {
		return store.ErrBotUnsupported
	}
	s.botContentHome.mu.Lock()
	defer s.botContentHome.mu.Unlock()
	if s.botContentHome.staging != nil {
		return store.ErrBotConflict
	}
	s.botContentHome.staging = func(ctx context.Context, scope store.BotContentScope) (store.BotContentStaging, error) {
		return newBotServiceContent(ctx, scope, client, instance, audience, sign)
	}
	return nil
}
func (s *Store) openBotServiceStaging(ctx context.Context, scope store.BotContentScope) (store.BotContentStaging, error) {
	s.botContentHome.mu.RLock()
	open := s.botContentHome.staging
	s.botContentHome.mu.RUnlock()
	if open == nil {
		return nil, store.ErrBotUnsupported
	}
	return open(ctx, scope)
}
