package entstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

// sessionFileScope is supplied only by the trusted tenant router. Authority
// lives in different databases: retain a transaction in each, opened in
// scope (session) -> platform -> org order, the cross-database lock order
// documented on orgDataStore.botMembership. For uploads, no-op UPDATEs take
// durable row locks on Postgres and writer locks on SQLite, synchronizing with
// ordinary membership removal/status changes without process-local mutexes or
// a schema. Reads only check the same rows (see sessionFileAuthority).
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
		return store.ErrSessionFileForbidden
	}
	return nil
}

// sessionFileAuthority checks one authority row. Writes (the upload commit
// barrier) take a durable row lock with a no-op UPDATE so membership removal
// or status changes wait for the in-flight commit. Reads only need a
// consistent check: they hold no lock across the file-service operation, so a
// write lock would only serialize every concurrent read in the organization
// (and take the SQLite writer lock). Reads use a plain SELECT instead.
func sessionFileAuthority(ctx context.Context, tx *sql.Tx, write bool, table, set, where string, args ...any) error {
	if write {
		return sessionFileLock(ctx, tx, "UPDATE "+table+" SET "+set+" WHERE "+where, args...)
	}
	var one int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM "+table+" WHERE "+where, args...).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrSessionFileForbidden
		}
		return err
	}
	return nil
}

func (s *sessionFileScope) withBinding(ctx context.Context, id string, expected *store.FileStorageBinding, commit func(*store.FileStorageBinding) error) error {
	if s == nil || s.db == nil || s.org == nil || s.org.parentStore == nil {
		return store.ErrSessionFileUnsupported
	}
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok || p.Validate() != nil || !p.Authenticated || p.Kind != execution.PrincipalKindUser || p.OrgSlug != s.org.orgSlug || p.Subject == "" {
		return store.ErrSessionFileForbidden
	}
	if s.team == "" && p.Subject != s.user || s.team != "" && p.TeamSlug != s.team {
		return store.ErrSessionFileForbidden
	}
	// Only the upload commit barrier (expected != nil) locks authority rows.
	write := expected != nil
	// Transaction lifetimes must outlive request cancellation: database/sql
	// otherwise rolls back asynchronously while the transport is still joining
	// an uncertain write. Statements still use ctx so admission can cancel.
	lockCtx := context.WithoutCancel(ctx)
	// Acquire the scope (session) database first. Bot transactions hold the
	// personal/team database and then read platform.db and org.db for live
	// membership; SQLite pools hold a single connection, so taking platform.db
	// first here deadlocks against them (Studio chat vs Bot worker purge).
	// Trade-off: the scope connection is now held while the platform/org
	// checks run (including any SQLite busy_timeout wait during uploads), so
	// other users of this personal/team database may queue slightly longer.
	sessionTx, err := s.db.BeginTx(lockCtx, nil)
	if err != nil {
		return err
	}
	defer sessionTx.Rollback()
	platform, err := s.org.parentStore.platformDB.BeginTx(lockCtx, nil)
	if err != nil {
		return err
	}
	defer platform.Rollback()
	if err = sessionFileAuthority(ctx, platform, write, "users", "status = status", `id = $1 AND status = 'active'`, p.Subject); err != nil {
		return err
	}
	var orgID string
	if err = platform.QueryRowContext(ctx, `SELECT id FROM organizations WHERE slug = $1`, s.org.orgSlug).Scan(&orgID); err != nil {
		return store.ErrSessionFileForbidden
	}
	if err = sessionFileAuthority(ctx, platform, write, "organizations", "status = status", `id = $1 AND status = 'active'`, orgID); err != nil {
		return err
	}
	if err = sessionFileAuthority(ctx, platform, write, "org_memberships", "role = role", `org_id = $1 AND user_id = $2 AND role IN ('owner','admin','member')`, orgID, p.Subject); err != nil {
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
			return store.ErrSessionFileForbidden
		}
		if e = sessionFileAuthority(ctx, orgTx, write, "teams", "slug = slug", `id = $1 AND slug = $2`, teamID, s.team); e != nil {
			return e
		}
		// Team files require write-capable membership for reads too: viewers
		// cannot read session history, so they must not read its files.
		if e = sessionFileAuthority(ctx, orgTx, write, "team_memberships", "role = role", `team_id = $1 AND user_id = $2 AND role IN ('admin','member')`, teamID, p.Subject); e != nil {
			return e
		}
	}
	if err = sessionFileAuthority(ctx, sessionTx, write, "sessions", "metadata = metadata", `id = $1`, id); err != nil {
		return err
	}
	var raw []byte
	var user sql.NullString
	if err = sessionTx.QueryRowContext(ctx, `SELECT user_id, metadata FROM sessions WHERE id = $1`, id).Scan(&user, &raw); err != nil {
		return err
	}
	if s.team == "" && (!user.Valid || user.String != p.Subject) {
		return store.ErrSessionFileForbidden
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
			return store.ErrSessionFileForbidden
		}
		return commit(nil)
	}
	scope, owner := store.FileResourceUser, s.user
	if s.team != "" {
		scope, owner = store.FileResourceTeam, s.team
	}
	if binding.ValidateOwner(s.org.orgSlug, scope, owner, id) != nil {
		return store.ErrSessionFileForbidden
	}
	if expected != nil && (*binding != *expected || expected.Adapter != store.SharedFilesV1) {
		return store.ErrSessionFileForbidden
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
		return store.ErrSessionFileInvalid
	}
	return s.fileScope.withBinding(ctx, b.ResourceID, &b, func(*store.FileStorageBinding) error { return commit() })
}
func (s *teamSessionStore) WithSessionFileCommit(ctx context.Context, b store.FileStorageBinding, commit func() error) error {
	if commit == nil {
		return store.ErrSessionFileInvalid
	}
	return s.fileScope.withBinding(ctx, b.ResourceID, &b, func(*store.FileStorageBinding) error { return commit() })
}
