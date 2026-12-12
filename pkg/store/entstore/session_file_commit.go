package entstore

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

// sessionFileScope is supplied only by the trusted tenant router. Authority lives
// in different databases: retain a transaction in each, in platform -> org ->
// session order. No-op UPDATEs take durable row locks on Postgres and writer
// locks on SQLite, synchronizing with ordinary membership removal/status changes
// without relying on process-local mutexes or introducing a schema.
type sessionFileScope struct {
	db         *sql.DB
	org        *orgDataStore
	user, team string
}

func sessionFileLock(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrBotForbidden
	}
	return nil
}

func (s *sessionFileScope) withBinding(ctx context.Context, id string, expected *store.FileStorageBinding, commit func(*store.FileStorageBinding) error) error {
	if s == nil || s.db == nil || s.org == nil || s.org.parentStore == nil {
		return store.ErrBotUnsupported
	}
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Validate() != nil || !p.Authenticated || p.Kind != execution.PrincipalKindUser || p.OrgSlug != s.org.orgSlug || p.Subject == "" {
		return store.ErrBotForbidden
	}
	if s.team == "" && p.Subject != s.user || s.team != "" && p.TeamSlug != s.team {
		return store.ErrBotForbidden
	}
	// Transaction lifetimes must outlive request cancellation: database/sql
	// otherwise rolls back asynchronously while the transport is still joining
	// an uncertain write. Statements still use ctx so admission can cancel.
	lockCtx := context.WithoutCancel(ctx)
	platform, err := s.org.parentStore.platformDB.BeginTx(lockCtx, nil)
	if err != nil {
		return err
	}
	defer platform.Rollback()
	if err = sessionFileLock(ctx, platform, `UPDATE users SET status = status WHERE id = $1 AND status = 'active'`, p.Subject); err != nil {
		return err
	}
	var orgID string
	if err = platform.QueryRowContext(ctx, `SELECT id FROM organizations WHERE slug = $1`, s.org.orgSlug).Scan(&orgID); err != nil {
		return store.ErrBotForbidden
	}
	if err = sessionFileLock(ctx, platform, `UPDATE organizations SET status = status WHERE id = $1 AND status = 'active'`, orgID); err != nil {
		return err
	}
	if err = sessionFileLock(ctx, platform, `UPDATE org_memberships SET role = role WHERE org_id = $1 AND user_id = $2 AND role IN ('owner','admin','member')`, orgID, p.Subject); err != nil {
		return err
	}
	if s.team != "" {
		orgTx, e := s.org.db.BeginTx(lockCtx, nil)
		if e != nil {
			return e
		}
		defer orgTx.Rollback()
		var teamID string
		if e = orgTx.QueryRowContext(ctx, `SELECT id FROM teams WHERE slug = $1`, s.team).Scan(&teamID); e != nil {
			return store.ErrBotForbidden
		}
		if e = sessionFileLock(ctx, orgTx, `UPDATE teams SET slug = slug WHERE id = $1 AND slug = $2`, teamID, s.team); e != nil {
			return e
		}
		membershipQuery := `UPDATE team_memberships SET role = role WHERE team_id = $1 AND user_id = $2 AND role IN ('admin','member')`
		if expected == nil {
			membershipQuery = `UPDATE team_memberships SET role = role WHERE team_id = $1 AND user_id = $2 AND role IN ('admin','member','viewer')`
		}
		if e = sessionFileLock(ctx, orgTx, membershipQuery, teamID, p.Subject); e != nil {
			return e
		}
	}
	sessionTx, err := s.db.BeginTx(lockCtx, nil)
	if err != nil {
		return err
	}
	defer sessionTx.Rollback()
	if err = sessionFileLock(ctx, sessionTx, `UPDATE sessions SET metadata = metadata WHERE id = $1`, id); err != nil {
		return err
	}
	var raw []byte
	var user sql.NullString
	if err = sessionTx.QueryRowContext(ctx, `SELECT user_id, metadata FROM sessions WHERE id = $1`, id).Scan(&user, &raw); err != nil {
		return err
	}
	if s.team == "" && (!user.Valid || user.String != p.Subject) {
		return store.ErrBotForbidden
	}
	var md map[string]any
	if err = json.Unmarshal(raw, &md); err != nil {
		return err
	}
	binding, err := readSessionFileBinding(md)
	if err != nil {
		return err
	}
	if binding == nil {
		if expected != nil {
			return store.ErrBotForbidden
		}
		return commit(nil)
	}
	scope, owner := store.FileResourceUser, s.user
	if s.team != "" {
		scope, owner = store.FileResourceTeam, s.team
	}
	if binding.ValidateOwner(s.org.orgSlug, scope, owner, id) != nil {
		return store.ErrBotForbidden
	}
	if expected != nil && (*binding != *expected || expected.Adapter != store.SharedFilesV1) {
		return store.ErrBotForbidden
	}
	// Callback must not re-enter SQL: the transport has already staged its body
	// and returns only after the service's terminal receipt and closure. Never
	// retry a callback or infer rollback of filesystem effects from SQL rollback.
	if err = ctx.Err(); err != nil {
		return err
	}
	return commit(binding)
}

func (s *personalSessionStore) WithSessionFileCommit(ctx context.Context, b store.FileStorageBinding, commit func() error) error {
	if commit == nil {
		return store.ErrBotInvalid
	}
	return s.fileScope.withBinding(ctx, b.ResourceID, &b, func(*store.FileStorageBinding) error { return commit() })
}
func (s *teamSessionStore) WithSessionFileCommit(ctx context.Context, b store.FileStorageBinding, commit func() error) error {
	if commit == nil {
		return store.ErrBotInvalid
	}
	return s.fileScope.withBinding(ctx, b.ResourceID, &b, func(*store.FileStorageBinding) error { return commit() })
}
