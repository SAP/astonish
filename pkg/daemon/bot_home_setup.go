package daemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
)

// provisionHome serves explicit setup and admitted interactive preflight through
// the same trusted registration path; it never activates or claims execution.
func (w *BotWorker) provisionHome(ctx context.Context, repo store.BotStore, id store.BotID, revision int64) (*store.Bot, error) {
	if w == nil || w.activationStopped.Load() {
		return nil, store.ErrBotUnsupported
	}
	if auth, ok := execution.BotTurnAuthorizerFromContext(ctx); ok {
		if err := auth.Authorize(ctx, execution.CapabilityChat); err != nil {
			return nil, err
		}
	}
	b, err := entstore.AuthorizeBotHomeSetup(ctx, repo, id, revision)
	if err != nil {
		return nil, err
	}
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok {
		return nil, store.ErrBotForbidden
	}
	ownerCtx, _, err := w.authenticateOwner(ctx, BotSchedulerScope{p.OrgSlug, p.TeamSlug, b.OwnerID.String()})
	if err != nil {
		return nil, err
	}
	ownerCtx = sandbox.WithBotHomeFileOperationFromContext(ownerCtx, ctx)
	backend, ok := w.config.Sandbox.(sandbox.BotHomeBackend)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	if _, ok := w.config.Sandbox.(sandbox.BotHomeFilesBackend); !ok {
		return nil, store.ErrBotUnsupported
	}
	scope := sandbox.BotHomeScope{OrgID: p.OrgSlug, TeamID: p.TeamSlug, UserID: b.OwnerID.String(), BotID: id.String()}
	if err := entstore.BeginBotHomeProvisioning(ctx, repo, id, revision); err != nil {
		return nil, fmt.Errorf("begin home provisioning: %w", err)
	}
	homes := launcher.BotHomeManager{Backend: backend, Pool: w.config.Pool, Bots: repo}
	actual, err := homes.Provision(ownerCtx, *b)
	if err != nil {
		return nil, fmt.Errorf("provision home storage: %w", err)
	}
	if actual == nil || actual.Validate() != nil || actual.Scope != scope {
		return nil, store.ErrBotConflict
	}
	// Prepare outside SQL before registration selects file-backed content.
	if _, ok := w.config.Sandbox.(sandbox.BotHomeSessionBinder); ok {
		version, err := repo.GetVersion(ownerCtx, id, b.Version)
		if err != nil {
			return nil, err
		}
		if version == nil {
			return nil, store.ErrBotNotFound
		}
		if err := prepareBotHomeSession(ownerCtx, w.config.Sandbox, w.config.Pool, *b, actual, version.SandboxTemplate); err != nil {
			return nil, fmt.Errorf("prepare home session: %w", err)
		}
	}
	// Identity and membership are live state, not authority carried by the
	// captured request or the internal registry principal. Check both people.
	authorization := entstore.BotHomeRegistrationAuthorization{RequestContext: ctx, Validate: func(c context.Context, current store.Bot) error {
		if err := c.Err(); err != nil {
			return err
		}
		if auth, ok := execution.BotTurnAuthorizerFromContext(c); ok {
			if err := auth.Authorize(c, execution.CapabilityChat); err != nil {
				return err
			}
		}
		if current.ID != b.ID || current.OwnerID != b.OwnerID || current.Scope != b.Scope {
			return store.ErrBotConflict
		}
		for _, subject := range []string{p.Subject, current.OwnerID.String()} {
			if _, _, err := w.authenticateOwner(c, BotSchedulerScope{p.OrgSlug, p.TeamSlug, subject}); err != nil {
				return store.ErrBotForbidden
			}
		}
		return nil
	}}
	if err := authorization.Validate(ctx, *b); err != nil {
		return nil, err
	}
	// Deterministic server identity makes concurrent and lost-response retries
	// converge on the same retained home. No caller-supplied mount path is accepted.
	home := store.BotHomeBinding{ID: uuid.NewSHA1(id, []byte("retained-home-v1:"+strconv.FormatInt(revision, 10))), BotID: id, Scope: b.Scope, Backend: string(actual.Backend), StorageKey: actual.Ref, Revision: 1}
	if b.Home.ID != uuid.Nil {
		if b.Revision == revision {
			home.ID = b.Home.ID
		}
		if b.Home != home {
			return nil, store.ErrBotConflict
		}
		// A retry with the current revision is also a no-op.
		if b.Revision == revision {
			current, err := entstore.AuthorizeBotHomeSetup(ctx, repo, id, revision)
			if err != nil {
				return nil, err
			}
			if current.Revision != revision || current.Home != home {
				return nil, store.ErrBotConflict
			}
			// Use the original registration revision so even this no-op traverses
			// transactional caller/owner authorization below.
			revision--
		}
	}
	// Revalidate live caller authorization after slow external provisioning.
	if _, err = entstore.AuthorizeBotHomeSetup(ctx, repo, id, revision); err != nil {
		return nil, err
	}
	internal, err := execution.WithPrincipal(botWorkerContext{ctx}, execution.Principal{Kind: execution.PrincipalKindService, ClientID: "bot-home-setup", Authentication: execution.AuthMethod("internal"), Surface: execution.SurfaceCode, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug, Authenticated: true, Scopes: []string{entstore.BotHomeRegistrationScope}})
	if err != nil {
		return nil, err
	}
	internal = entstore.WithBotContentReadOperationFromContext(internal, ctx)
	q := entstore.BotHomeRegistration{BotID: id, ExpectedRevision: revision, Home: home}
	err = entstore.RegisterBotHomeBinding(internal, repo, q, func(_ context.Context, got entstore.BotHomeRegistration) error {
		if got != q || actual.Scope != scope || actual.Ref != got.Home.StorageKey || string(actual.Backend) != got.Home.Backend {
			return store.ErrBotConflict
		}
		return nil
	}, authorization)
	// Never delete on CAS failure: another request may already be using this exact
	// deterministic resource. Retain it for safe retry/administrative reconciliation.
	if err != nil {
		return nil, fmt.Errorf("register home binding: %w", err)
	}
	if installed, ok := w.config.Backend.(interface{ BotContentHomeInstalled() bool }); ok && installed.BotContentHomeInstalled() {
		if err := entstore.SelectBotHomeConfiguration(ownerCtx, repo, *actual, w.config.Sandbox.(sandbox.BotHomeFilesBackend)); err != nil {
			return nil, fmt.Errorf("select home configuration: %w", err)
		}
	}
	current, err := repo.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, store.ErrBotNotFound
	}
	version, err := repo.GetVersion(ownerCtx, id, current.Version)
	if err != nil {
		return nil, err
	}
	if version == nil {
		return nil, store.ErrBotNotFound
	}
	if err := initializeBotHomeDocuments(ownerCtx, w.config.Sandbox.(sandbox.BotHomeFilesBackend), actual, *version, func(commit func() error) error {
		live, err := entstore.AuthorizeBotHomeSetup(ctx, repo, id, current.Revision)
		if err != nil {
			return err
		}
		if live.Home != current.Home || live.Version != current.Version || live.Revision != current.Revision {
			return store.ErrBotConflict
		}
		if err := authorization.Validate(ctx, *live); err != nil {
			return err
		}
		return commit()
	}); err != nil {
		return nil, fmt.Errorf("initialize home documents: %w", err)
	}
	return current, nil
}

const (
	botHomeIdentityDocument = "IDENTITY.md"
	botHomeMemoryDocument   = "MEMORY.md"
	// Legacy persona files are merged into IDENTITY.md once and never rewritten.
	legacyBotSoulDocument    = "SOUL.md"
	legacyBotUserDocument    = "USER.md"
	legacyBotCharterDocument = "CHARTER.md"

	botIdentityHeadingPurpose = "## What I am for"
	botIdentityHeadingWork    = "## How I work"
	botIdentityHeadingUser    = "## Who I work for"

	// botIdentityMergeMaxBytes bounds every setup read; larger files are left alone.
	botIdentityMergeMaxBytes int64 = 16 << 10

	botHomeMemoryTemplate = "# Memory\n\n"
)

type legacyIdentitySection struct{ heading, text string }

// seedBotIdentity builds the first Bot-owned IDENTITY.md from reviewed
// configuration text. Empty fields are skipped.
func seedBotIdentity(v store.BotVersion) string {
	var b strings.Builder
	b.WriteString("# Identity\n")
	if identity := strings.TrimSpace(v.Persona.Identity); identity != "" {
		b.WriteString("\n" + identity + "\n")
	}
	for _, section := range []legacyIdentitySection{
		{botIdentityHeadingPurpose, v.Charter},
		{botIdentityHeadingWork, v.Persona.Soul},
		{botIdentityHeadingUser, v.Persona.User},
	} {
		if text := strings.TrimSpace(section.text); text != "" {
			b.WriteString("\n" + section.heading + "\n" + text + "\n")
		}
	}
	return b.String()
}

// mergeLegacyIdentity appends legacy text not already present. It is
// idempotent: text contained in current is never appended again.
func mergeLegacyIdentity(current string, legacy []legacyIdentitySection) (string, bool) {
	changed := false
	for _, section := range legacy {
		text := strings.TrimSpace(section.text)
		if text == "" || strings.Contains(current, text) {
			continue
		}
		current += "\n" + section.heading + "\n" + text + "\n"
		changed = true
	}
	return current, changed
}

// readBotHomeDocument reads at most botIdentityMergeMaxBytes. complete is false
// when the file is larger, so callers never rewrite truncated content.
func readBotHomeDocument(ctx context.Context, files sandbox.BotHomeFilesBackend, home *sandbox.BotHomeBinding, path string) (data []byte, complete bool, err error) {
	stream, err := files.OpenBotHomeFile(ctx, home, path, store.BotFileRange{Length: botIdentityMergeMaxBytes + 1})
	if err != nil {
		return nil, false, err
	}
	if stream == nil || stream.ReadCloser == nil {
		return nil, false, store.ErrBotConflict
	}
	data, err = io.ReadAll(io.LimitReader(stream.ReadCloser, botIdentityMergeMaxBytes+1))
	err = errors.Join(err, stream.Close())
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > botIdentityMergeMaxBytes {
		return nil, false, nil
	}
	return data, true, nil
}

// statBotHomeDocument reports whether path exists as a regular file.
func statBotHomeDocument(ctx context.Context, files sandbox.BotHomeFilesBackend, home *sandbox.BotHomeBinding, path string) (bool, error) {
	entry, err := files.StatBotHomeFile(ctx, home, path)
	if errors.Is(err, store.ErrBotNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if entry == nil || entry.Kind != store.BotFileRegular {
		return false, store.ErrBotConflict
	}
	return true, nil
}

// initializeBotHomeDocuments runs only during authorized setup. Home setup
// seeds the Bot-owned IDENTITY.md once and merges legacy persona files
// (SOUL.md, USER.md, CHARTER.md) into it once. Retrying never replaces the
// Bot's own text; no history is kept. Legacy files are never deleted or
// rewritten. File contents remain separate from the protected version/policy
// authority.
func initializeBotHomeDocuments(ctx context.Context, files sandbox.BotHomeFilesBackend, home *sandbox.BotHomeBinding, version store.BotVersion, authorize func(func() error) error) (errResult error) {
	// Attachments are operation-owned; file bytes and authorization stay fresh.
	ctx, endFiles := sandbox.WithBotHomeFileOperation(ctx)
	defer func() { errResult = errors.Join(errResult, endFiles()) }()
	if files == nil || home == nil || authorize == nil {
		return store.ErrBotUnsupported
	}
	if err := initializeBotIdentity(ctx, files, home, version, authorize); err != nil {
		return err
	}
	exists, err := statBotHomeDocument(ctx, files, home, botHomeMemoryDocument)
	if err != nil || exists {
		return err
	}
	_, err = files.WriteBotHomeFile(ctx, home, store.BotFileWrite{Path: botHomeMemoryDocument, Body: strings.NewReader(botHomeMemoryTemplate), SizeBytes: int64(len(botHomeMemoryTemplate)), CreateOnly: true, BeforeCommit: authorize})
	return err
}

func initializeBotIdentity(ctx context.Context, files sandbox.BotHomeFilesBackend, home *sandbox.BotHomeBinding, version store.BotVersion, authorize func(func() error) error) error {
	exists, err := statBotHomeDocument(ctx, files, home, botHomeIdentityDocument)
	if err != nil {
		return err
	}
	current, digest := "", ""
	if exists {
		data, complete, err := readBotHomeDocument(ctx, files, home, botHomeIdentityDocument)
		if err != nil {
			return err
		}
		if !complete {
			return nil // Oversized Bot-owned text is never truncated by setup.
		}
		current, digest = string(data), fmt.Sprintf("%x", sha256.Sum256(data))
	} else {
		current = seedBotIdentity(version)
	}
	var sections []legacyIdentitySection
	for _, legacy := range []struct{ name, heading string }{
		{legacyBotSoulDocument, botIdentityHeadingWork},
		{legacyBotUserDocument, botIdentityHeadingUser},
		{legacyBotCharterDocument, botIdentityHeadingPurpose},
	} {
		present, err := statBotHomeDocument(ctx, files, home, legacy.name)
		if err != nil {
			return err
		}
		if !present {
			continue
		}
		data, complete, err := readBotHomeDocument(ctx, files, home, legacy.name)
		if err != nil {
			return err
		}
		if complete {
			sections = append(sections, legacyIdentitySection{heading: legacy.heading, text: string(data)})
		}
	}
	merged, changed := mergeLegacyIdentity(current, sections)
	if exists && !changed {
		return nil
	}
	write := store.BotFileWrite{Path: botHomeIdentityDocument, Body: strings.NewReader(merged), SizeBytes: int64(len(merged)), CreateOnly: !exists, ExpectedSHA256: digest, BeforeCommit: authorize}
	_, err = files.WriteBotHomeFile(ctx, home, write)
	return err
}
