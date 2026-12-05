package entstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"

	"github.com/SAP/astonish/ent/platform/loginsession"
	"github.com/SAP/astonish/ent/platform/oauthauthorization"
	"github.com/SAP/astonish/ent/platform/oauthconsent"
	"github.com/SAP/astonish/ent/platform/oauthsigningkey"
	"github.com/SAP/astonish/ent/platform/oauthtoken"
	"github.com/SAP/astonish/ent/platform/pendinglinkcode"
	teament "github.com/SAP/astonish/ent/team"
	"github.com/SAP/astonish/pkg/sandbox/tmplmeta"
	"github.com/SAP/astonish/pkg/store"
)

// cachedSandboxSessionStore holds a cached *sql.DB and Ent client for a
// specific team schema. Used by sandboxSessionsForSchema to avoid leaking
// connection pools on repeated calls from background workers.
type cachedSandboxSessionStore struct {
	db     *sql.DB
	client *teament.Client
	store  *teamSandboxSessionStore
}

// --- store.TenantRouter ---
// ForOrg, ProvisionOrg, DecommissionOrg are implemented in tenant_router.go.

// --- store.PlatformBackend additional methods ---

// PlatformSettings is implemented in platform_settings.go.
// OrgSettings is implemented in platform_settings.go.
// PlatformMCPServers is implemented in mcp_servers.go.
// SandboxLayers is implemented in sandbox.go.
// SandboxTemplates is implemented in sandbox.go.
// SecretGetter is implemented in platform_settings.go.

func (s *Store) SandboxLayers() store.LayerStore {
	return &layerStore{client: s.platformClient}
}

func (s *Store) SandboxTemplates() store.SandboxTemplateStore {
	return s.sandboxTemplates
}

func (s *Store) MigrateAll(ctx context.Context) error {
	// TODO: implement migration runner
	return fmt.Errorf("entstore: MigrateAll not yet implemented")
}

func (s *Store) CleanupExpired(ctx context.Context) error {
	now := time.Now()

	// Delete expired login sessions.
	if _, err := s.platformClient.LoginSession.Delete().
		Where(loginsession.ExpiresAtLT(now)).
		Exec(ctx); err != nil {
		return fmt.Errorf("cleanup login sessions: %w", err)
	}

	// Delete expired link codes.
	if _, err := s.platformClient.PendingLinkCode.Delete().
		Where(pendinglinkcode.ExpiresAtLT(now)).
		Exec(ctx); err != nil {
		return fmt.Errorf("cleanup link codes: %w", err)
	}

	// Delete OAuth records that can no longer participate in an active flow.
	if _, err := s.platformClient.OAuthAuthorization.Delete().
		Where(oauthauthorization.Or(oauthauthorization.ExpiresAtLT(now), oauthauthorization.ConsumedAtNotNil())).
		Exec(ctx); err != nil {
		return fmt.Errorf("cleanup OAuth authorizations: %w", err)
	}
	if _, err := s.platformClient.OAuthToken.Delete().
		Where(oauthtoken.Or(oauthtoken.ExpiresAtLT(now), oauthtoken.RevokedAtNotNil())).
		Exec(ctx); err != nil {
		return fmt.Errorf("cleanup OAuth tokens: %w", err)
	}
	if _, err := s.platformClient.OAuthConsent.Delete().
		Where(oauthconsent.Or(oauthconsent.RevokedAtNotNil(), oauthconsent.ExpiresAtLT(now))).
		Exec(ctx); err != nil {
		return fmt.Errorf("cleanup OAuth consents: %w", err)
	}
	if _, err := s.platformClient.OAuthSigningKey.Delete().
		Where(oauthsigningkey.Or(oauthsigningkey.StatusEQ(oauthsigningkey.StatusRevoked), oauthsigningkey.NotAfterLT(now))).
		Exec(ctx); err != nil {
		return fmt.Errorf("cleanup OAuth signing keys: %w", err)
	}

	return nil
}

// AllChatSessionIDs returns an authoritative snapshot of chat-session IDs
// across every existing organization's teams and member personal stores,
// regardless of organization status. Suspension does not delete stored chats.
// It is intended only for platform-admin background cleanup. Any unreadable
// scope invalidates the entire snapshot so callers cannot use partial tenant
// coverage for deletion.
func (s *Store) AllChatSessionIDs(ctx context.Context) (map[string]bool, error) {
	orgs, err := s.Organizations().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list organizations for chat-session snapshot: %w", err)
	}

	result := make(map[string]bool)
	for _, org := range orgs {
		orgStore, err := s.ForOrg(org.Slug)
		if err != nil {
			return nil, fmt.Errorf("open organization %q for chat-session snapshot: %w", org.Slug, err)
		}
		teams, err := orgStore.Teams().ListTeams(ctx)
		if err != nil {
			return nil, fmt.Errorf("list teams in organization %q for chat-session snapshot: %w", org.Slug, err)
		}
		for _, team := range teams {
			teamStore := orgStore.ForTeam(team.Slug)
			if teamStore == nil {
				return nil, fmt.Errorf("open team %q in organization %q for chat-session snapshot", team.Slug, org.Slug)
			}
			enumerator, ok := teamStore.Sessions().(store.SessionIDEnumerator)
			if !ok {
				return nil, fmt.Errorf("team %q in organization %q does not support strict session enumeration", team.Slug, org.Slug)
			}
			ids, err := enumerator.AllSessionIDsStrict(ctx)
			if err != nil {
				return nil, fmt.Errorf("enumerate sessions in organization %q team %q: %w", org.Slug, team.Slug, err)
			}
			for id := range ids {
				result[id] = true
			}
		}

		// Personal (per-user) sessions. Regular Studio chat stores sessions in
		// the user's personal store (private-first), not a team store, so a
		// snapshot that only covers teams would classify every live personal
		// chat session as an orphan and the reaper would destroy its sandbox.
		// Enumerate every org member's personal sessions with the same
		// all-or-error discipline: an unopenable personal store or a failed
		// query invalidates the whole snapshot rather than yielding a partial
		// set that could authorize destruction.
		members, err := s.Users().ListByOrg(ctx, org.ID)
		if err != nil {
			return nil, fmt.Errorf("list members in organization %q for chat-session snapshot: %w", org.Slug, err)
		}
		for _, member := range members {
			personalStore := orgStore.ForUser(member.ID)
			if personalStore == nil {
				return nil, fmt.Errorf("open personal store for user %q in organization %q for chat-session snapshot", member.ID, org.Slug)
			}
			personalEnum, ok := personalStore.Sessions().(store.SessionIDEnumerator)
			if !ok {
				return nil, fmt.Errorf("personal store for user %q in organization %q does not support strict session enumeration", member.ID, org.Slug)
			}
			ids, err := personalEnum.AllSessionIDsStrict(ctx)
			if err != nil {
				return nil, fmt.Errorf("enumerate personal sessions for user %q in organization %q: %w", member.ID, org.Slug, err)
			}
			for id := range ids {
				result[id] = true
			}
		}
	}
	return result, nil
}

// AllSandboxSessionIDs returns all known sandbox session IDs across all teams.
// Used by the K8s GC reconciler to detect orphan pods.
func (s *Store) AllSandboxSessionIDs(ctx context.Context) (map[string]bool, error) {
	sessions, err := s.AllSandboxSessions(ctx)
	if err != nil {
		return nil, err
	}

	result := make(map[string]bool, len(sessions))
	for _, sess := range sessions {
		result[sess.SessionID] = true
	}
	return result, nil
}

// TeamSandboxStoreTarget identifies a tenant team and its scoped SandboxSessionStore.
type TeamSandboxStoreTarget struct {
	OrgSlug    string
	TeamSlug   string
	OrgDBName  string
	TeamSchema string
	Store      store.SandboxSessionStore
}

// ListTeamSandboxStores enumerates all team-scoped SandboxSessionStore instances
// across all organizations on both PostgreSQL and SQLite backends.
func (s *Store) ListTeamSandboxStores(ctx context.Context) ([]TeamSandboxStoreTarget, error) {
	switch s.dialect {
	case DialectPostgres:
		teamSchemas, err := s.ListTeamSchemas(ctx)
		if err != nil {
			return nil, fmt.Errorf("list team schemas: %w", err)
		}
		var targets []TeamSandboxStoreTarget
		for _, ts := range teamSchemas {
			if ts.orgSlug == "" || ts.teamSlug == "" {
				return nil, fmt.Errorf("incomplete tenant metadata for schema %s.%s", ts.orgDBName, ts.schemaName)
			}
			sessStore := s.sandboxSessionsForSchema(ts.orgDBName, ts.schemaName)
			if sessStore == nil {
				continue
			}
			targets = append(targets, TeamSandboxStoreTarget{
				OrgSlug:    ts.orgSlug,
				TeamSlug:   ts.teamSlug,
				OrgDBName:  ts.orgDBName,
				TeamSchema: ts.schemaName,
				Store:      sessStore,
			})
		}
		return targets, nil

	case DialectSQLite:
		if err := s.ReconcileLegacySQLiteSandboxSessions(ctx); err != nil {
			return nil, fmt.Errorf("reconcile legacy SQLite sandbox sessions: %w", err)
		}
		orgs, err := s.Organizations().List(ctx)
		if err != nil {
			return nil, fmt.Errorf("list organizations for sandbox stores: %w", err)
		}
		var targets []TeamSandboxStoreTarget
		for _, org := range orgs {
			orgStore, err := s.ForOrg(org.Slug)
			if err != nil || orgStore == nil {
				return nil, fmt.Errorf("open organization %q for sandbox stores: %w", org.Slug, err)
			}
			teams, err := orgStore.Teams().ListTeams(ctx)
			if err != nil {
				return nil, fmt.Errorf("list teams in organization %q for sandbox stores: %w", org.Slug, err)
			}
			for _, team := range teams {
				sessStore := s.sandboxSessionsForSQLiteTeam(org.Slug, team.Slug)
				if sessStore == nil {
					return nil, fmt.Errorf("open sandbox session store for %s/%s", org.Slug, team.Slug)
				}
				targets = append(targets, TeamSandboxStoreTarget{
					OrgSlug:    org.Slug,
					TeamSlug:   team.Slug,
					OrgDBName:  org.Slug,
					TeamSchema: teamSchemaName(team.Slug),
					Store:      sessStore,
				})
			}
		}
		return targets, nil

	default:
		return nil, fmt.Errorf("unsupported dialect: %s", s.dialect)
	}
}

func (s *Store) collectPostgresTeamSandboxStores(
	teamSchemas []teamSchemaRef,
	openSchemaStore func(orgDBName, schemaName string) (store.SandboxSessionStore, error),
) ([]TeamSandboxStoreTarget, error) {
	var targets []TeamSandboxStoreTarget
	for _, ts := range teamSchemas {
		if ts.orgSlug == "" || ts.teamSlug == "" {
			return nil, fmt.Errorf("incomplete tenant metadata for schema %s.%s", ts.orgDBName, ts.schemaName)
		}
		sessStore, openErr := openSchemaStore(ts.orgDBName, ts.schemaName)
		if errors.Is(openErr, errSandboxSessionsTableAbsent) {
			continue // explicit policy for a genuinely unmigrated schema
		}
		if openErr != nil {
			return nil, fmt.Errorf("open sandbox store %s.%s: %w", ts.orgDBName, ts.schemaName, openErr)
		}
		if sessStore == nil {
			return nil, fmt.Errorf("open sandbox store %s.%s: returned nil store without absent-table sentinel", ts.orgDBName, ts.schemaName)
		}
		targets = append(targets, TeamSandboxStoreTarget{
			OrgSlug:    ts.orgSlug,
			TeamSlug:   ts.teamSlug,
			OrgDBName:  ts.orgDBName,
			TeamSchema: ts.schemaName,
			Store:      sessStore,
		})
	}
	return targets, nil
}

// AllSandboxSessions returns metadata for all sandbox sessions across all team
// schemas/databases. This is a platform-admin/background-worker surface for GC
// and audit; user request paths must continue to use tenant-scoped stores.
// Any team store enumeration or list error fails closed rather than returning a
// partial snapshot that could cause GC to misclassify live/pinned sessions.
func (s *Store) AllSandboxSessions(ctx context.Context) ([]store.SandboxSessionGCInfo, error) {
	targets, err := s.ListTeamSandboxStores(ctx)
	if err != nil {
		return nil, err
	}

	var result []store.SandboxSessionGCInfo
	for _, ts := range targets {
		sessions, err := ts.Store.List(ctx, store.SandboxSessionFilter{})
		if err != nil {
			return nil, fmt.Errorf("AllSandboxSessions: list %s.%s: %w", ts.OrgDBName, ts.TeamSchema, err)
		}
		for _, sess := range sessions {
			if sess == nil {
				continue
			}
			result = append(result, store.SandboxSessionGCInfo{
				SandboxSession: *sess,
				OrgDBName:      ts.OrgDBName,
				TeamSchema:     ts.TeamSchema,
			})
		}
	}
	return result, nil
}

// DeleteSandboxSessionInTeam removes a sandbox session row from the exact team
// schema or database that owns it. It is used by GC only after the corresponding
// persisted upper directory has been reclaimed.
func (s *Store) DeleteSandboxSessionInTeam(ctx context.Context, orgDBName, teamSchema, sessionID string) error {
	if orgDBName == "" || teamSchema == "" {
		return fmt.Errorf("DeleteSandboxSessionInTeam: org database and team schema are required")
	}
	if s.dialect == DialectSQLite {
		teamSlug := strings.TrimPrefix(teamSchema, "team_")
		sessStore := s.SandboxSessionsForTeam(ctx, orgDBName, teamSlug)
		if sessStore == nil {
			return fmt.Errorf("DeleteSandboxSessionInTeam: sandbox session store unavailable for %s.%s", orgDBName, teamSchema)
		}
		return sessStore.Delete(ctx, sessionID)
	}
	sessStore := s.sandboxSessionsForSchema(orgDBName, teamSchema)
	if sessStore == nil {
		return fmt.Errorf("DeleteSandboxSessionInTeam: sandbox session store unavailable for %s.%s", orgDBName, teamSchema)
	}
	return sessStore.Delete(ctx, sessionID)
}

func (s *Store) sandboxSessionsForSQLiteTeam(orgSlug, teamSlug string) store.SandboxSessionStore {
	orgStore, err := s.ForOrg(orgSlug)
	if err != nil || orgStore == nil {
		return nil
	}
	teams, err := orgStore.Teams().GetTeamBySlug(context.Background(), teamSlug)
	if err != nil || teams == nil {
		// Only open a team store for an existing provisioned team in SQLite mode,
		// unless the team database file already exists on disk.
		dbPath := filepath.Join(s.dataDir, "orgs", orgSlug, "teams", teamSlug+".db")
		if _, statErr := os.Stat(dbPath); statErr != nil {
			return nil
		}
	}
	ts := orgStore.ForTeam(teamSlug)
	tds, ok := ts.(*teamDataStore)
	if !ok || tds == nil || tds.client == nil {
		return nil
	}
	return &teamSandboxSessionStore{client: tds.client}
}

// SandboxSessionsForTeam returns a SandboxSessionStore for the given org and
// team. For PostgreSQL mode, opens a connection to the team schema within the
// org database and returns an Ent-backed store. For SQLite mode, opens the
// team's SQLite database via ForOrg/ForTeam so each team's sandbox sessions
// are isolated in its own database rather than falling back to the unscoped
// process-global JSON file.
func (s *Store) SandboxSessionsForTeam(ctx context.Context, orgSlug, teamSlug string) store.SandboxSessionStore {
	if orgSlug == "" || teamSlug == "" {
		return nil
	}
	switch s.dialect {
	case DialectPostgres:
		orgDB := s.orgDBName(orgSlug)
		schema := teamSchemaName(teamSlug)
		return s.sandboxSessionsForSchema(orgDB, schema)
	case DialectSQLite:
		if err := s.ReconcileLegacySQLiteSandboxSessions(ctx); err != nil {
			slog.Warn("SandboxSessionsForTeam: legacy SQLite sandbox session reconciliation failed", "error", err)
			return nil
		}
		return s.sandboxSessionsForSQLiteTeam(orgSlug, teamSlug)
	default:
		return nil
	}
}

// teamSchemaRef represents a team schema within an org database.
type teamSchemaRef struct {
	orgSlug    string
	teamSlug   string
	orgDBName  string
	schemaName string
}

// ListTeamSchemas returns all team schemas across all active orgs.
// Used by sandbox audit and GC reconciler to iterate all sandbox sessions.
// All-or-error: any failed org DSN derivation, DB open, query, row scan, or
// iteration error fails closed so GC cannot delete pods from an omitted org.
func (s *Store) ListTeamSchemas(ctx context.Context) ([]teamSchemaRef, error) {
	if s.dialect != DialectPostgres {
		return nil, fmt.Errorf("ListTeamSchemas only supported on PostgreSQL")
	}

	// Get all active orgs to find their databases.
	orgs, err := s.platformClient.Organization.Query().All(ctx)
	if err != nil {
		return nil, fmt.Errorf("query orgs: %w", err)
	}

	var refs []teamSchemaRef
	for _, org := range orgs {
		orgDB := org.DbName
		if orgDB == "" {
			orgDB = s.orgDBName(org.Slug)
		}

		// Connect to the org database and list team schemas.
		dsn, err := s.deriveDSN(orgDB)
		if err != nil {
			return nil, fmt.Errorf("ListTeamSchemas: derive DSN for org %q: %w", org.Slug, err)
		}
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			return nil, fmt.Errorf("ListTeamSchemas: open org %q: %w", org.Slug, err)
		}

		rows, err := db.QueryContext(ctx,
			`SELECT s.schema_name, COALESCE(t.slug, '')
			 FROM information_schema.schemata s
			 LEFT JOIN public.teams t ON t.schema_name = s.schema_name
			 WHERE s.schema_name LIKE 'team_%'
			 ORDER BY s.schema_name`)
		if err != nil {
			db.Close()
			return nil, fmt.Errorf("ListTeamSchemas: query org %q: %w", org.Slug, err)
		}
		for rows.Next() {
			var schema, teamSlug string
			if err := rows.Scan(&schema, &teamSlug); err != nil {
				rows.Close()
				db.Close()
				return nil, fmt.Errorf("ListTeamSchemas: scan org %q: %w", org.Slug, err)
			}
			if teamSlug == "" {
				teamSlug = strings.TrimPrefix(schema, "team_")
			}
			refs = append(refs, teamSchemaRef{
				orgSlug:    org.Slug,
				teamSlug:   teamSlug,
				orgDBName:  orgDB,
				schemaName: schema,
			})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			db.Close()
			return nil, fmt.Errorf("ListTeamSchemas: iterate org %q: %w", org.Slug, err)
		}
		rows.Close()
		db.Close()
	}

	return refs, nil
}

var errSandboxSessionsTableAbsent = errors.New("sandbox_sessions table absent in schema")

// sandboxSessionsForSchema returns a cached SandboxSessionStore for the given
// team schema within the given org database.
func (s *Store) sandboxSessionsForSchema(orgDBName, schemaName string) store.SandboxSessionStore {
	st, err := s.sandboxSessionsForSchemaStrict(orgDBName, schemaName)
	if err != nil {
		slog.Debug("sandboxSessionsForSchema: open failed",
			"db", orgDBName, "schema", schemaName, "error", err)
		return nil
	}
	return st
}

// sandboxSessionsForSchemaStrict opens or returns the cached SandboxSessionStore
// for a PostgreSQL team schema, distinguishing errSandboxSessionsTableAbsent
// (unmigrated schema) from operational connection/query errors.
func (s *Store) sandboxSessionsForSchemaStrict(orgDBName, schemaName string) (store.SandboxSessionStore, error) {
	cacheKey := orgDBName + "|" + schemaName

	// Fast path: check cache.
	if cached, ok := s.sandboxSessClients.Load(cacheKey); ok {
		return cached.(*cachedSandboxSessionStore).store, nil
	}

	// Serialize concurrent opens for the same key.
	result, err, _ := s.sandboxSessFlight.Do(cacheKey, func() (interface{}, error) {
		// Double-check cache.
		if cached, ok := s.sandboxSessClients.Load(cacheKey); ok {
			return cached, nil
		}

		dsn, err := s.deriveSchemaAwareDSN(orgDBName, schemaName)
		if err != nil {
			return nil, fmt.Errorf("derive DSN: %w", err)
		}

		db, err := sql.Open("pgx", dsn)
		if err != nil {
			return nil, fmt.Errorf("open: %w", err)
		}

		// Apply pool limits to prevent unbounded connection growth.
		db.SetMaxOpenConns(s.maxOpenConns)
		db.SetMaxIdleConns(s.maxIdleConns)
		db.SetConnMaxLifetime(s.connMaxLifetime)

		// Check if sandbox_sessions table exists in this schema.
		var exists bool
		err = db.QueryRow(`SELECT EXISTS(
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = $1 AND table_name = 'sandbox_sessions'
		)`, schemaName).Scan(&exists)
		if err != nil {
			db.Close()
			return nil, fmt.Errorf("check table existence: %w", err)
		}
		if !exists {
			db.Close()
			return nil, errSandboxSessionsTableAbsent
		}

		drv := entsql.OpenDB(dialect.Postgres, db)
		client := teament.NewClient(teament.Driver(drv))
		entry := &cachedSandboxSessionStore{
			db:     db,
			client: client,
			store:  &teamSandboxSessionStore{client: client},
		}

		s.sandboxSessClients.Store(cacheKey, entry)
		return entry, nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*cachedSandboxSessionStore).store, nil
}

// PruneStaleSandboxSessions removes sandbox_sessions records whose
// chat_session_id does not correspond to an existing chat session.
// Returns the total number of records deleted across all team schemas/databases.
func (s *Store) PruneStaleSandboxSessions(ctx context.Context) (int, error) {
	if s.dialect == DialectSQLite {
		liveIDs, err := s.AllChatSessionIDs(ctx)
		if err != nil {
			return 0, fmt.Errorf("PruneStaleSandboxSessions: enumerate live sessions: %w", err)
		}
		targets, err := s.ListTeamSandboxStores(ctx)
		if err != nil {
			return 0, fmt.Errorf("PruneStaleSandboxSessions: list team stores: %w", err)
		}
		now := time.Now()
		total := 0
		for _, ts := range targets {
			rows, lErr := ts.Store.List(ctx, store.SandboxSessionFilter{})
			if lErr != nil {
				continue
			}
			for _, sess := range rows {
				if sess == nil || sess.Pinned {
					continue
				}
				chatID := sess.ChatSessionID
				if chatID == "" {
					chatID = sess.SessionID
				}
				if liveIDs[chatID] || liveIDs[sess.SessionID] {
					continue
				}
				age := now.Sub(sess.CreatedAt)
				active := sess.State == store.SandboxSessionStateCreating ||
					sess.State == store.SandboxSessionStateRunning ||
					sess.State == store.SandboxSessionStateResuming
				if (active && age > time.Hour) || (!active && age > 10*time.Minute) {
					if err := ts.Store.Delete(ctx, sess.SessionID); err == nil {
						total++
					}
				}
			}
		}
		return total, nil
	}

	teamSchemas, err := s.ListTeamSchemas(ctx)
	if err != nil {
		return 0, fmt.Errorf("PruneStaleSandboxSessions: list team schemas: %w", err)
	}

	total := 0
	for _, ts := range teamSchemas {
		dsn, err := s.deriveSchemaAwareDSN(ts.orgDBName, ts.schemaName)
		if err != nil {
			slog.Debug("PruneStaleSandboxSessions: derive DSN failed", "db", ts.orgDBName, "schema", ts.schemaName, "error", err)
			continue
		}

		db, err := sql.Open("pgx", dsn)
		if err != nil {
			slog.Debug("PruneStaleSandboxSessions: open failed", "db", ts.orgDBName, "schema", ts.schemaName, "error", err)
			continue
		}

		res, err := db.ExecContext(ctx, `
			DELETE FROM sandbox_sessions ss
			WHERE NOT EXISTS (
				SELECT 1 FROM sessions s WHERE s.id = ss.chat_session_id
			)
			AND (
				(ss.state NOT IN ('creating', 'running', 'resuming')
				 AND ss.created_at < NOW() - INTERVAL '10 minutes')
				OR
				(ss.state IN ('creating', 'running', 'resuming')
				 AND ss.created_at < NOW() - INTERVAL '1 hour')
			)
		`)
		db.Close()
		if err != nil {
			slog.Warn("PruneStaleSandboxSessions: delete failed", "db", ts.orgDBName, "schema", ts.schemaName, "error", err)
			continue
		}
		n, _ := res.RowsAffected()
		if n > 0 {
			slog.Info("PruneStaleSandboxSessions: pruned stale records",
				"db", ts.orgDBName, "schema", ts.schemaName, "pruned", n)
		}
		total += int(n)
	}
	return total, nil
}

// ListIdleSandboxSessions returns all running (non-pinned) sandbox sessions
// across all team schemas/databases whose last_active_at is before the given cutoff.
// Used by the idle watchdog to find sessions that should be evicted.
func (s *Store) ListIdleSandboxSessions(ctx context.Context, cutoff time.Time) ([]store.SandboxSession, error) {
	targets, err := s.ListTeamSandboxStores(ctx)
	if err != nil {
		return nil, fmt.Errorf("ListIdleSandboxSessions: %w", err)
	}

	var result []store.SandboxSession
	for _, ts := range targets {
		sessions, lErr := ts.Store.List(ctx, store.SandboxSessionFilter{State: store.SandboxSessionStateRunning})
		if lErr != nil {
			slog.Debug("ListIdleSandboxSessions: list failed", "db", ts.OrgDBName, "schema", ts.TeamSchema, "error", lErr)
			continue
		}
		for _, sess := range sessions {
			if sess.Pinned {
				continue
			}
			if sess.LastActiveAt.IsZero() || sess.LastActiveAt.Before(cutoff) {
				result = append(result, *sess)
			}
		}
	}
	return result, nil
}

// MarkSandboxSessionEvicted finds the given sandbox session (by SessionID)
// across all team schemas/databases and sets its state to Evicted, clearing
// container/pod names. Used by the idle watchdog after pod deletion.
func (s *Store) MarkSandboxSessionEvicted(ctx context.Context, sessionID string) error {
	targets, err := s.ListTeamSandboxStores(ctx)
	if err != nil {
		return fmt.Errorf("MarkSandboxSessionEvicted: %w", err)
	}

	for _, ts := range targets {
		sess, gErr := ts.Store.Get(ctx, sessionID)
		if gErr != nil || sess == nil {
			continue
		}
		sess.State = store.SandboxSessionStateEvicted
		sess.ContainerName = ""
		sess.PodName = ""
		return ts.Store.Put(ctx, sess)
	}
	return fmt.Errorf("MarkSandboxSessionEvicted: session %q not found", sessionID)
}

// ReconcileLegacySQLiteSandboxSessions migrates ownership-validated records
// from legacy sandbox_sessions.json files into their owning SQLite team store.
// Ambiguous or unattributable records are quarantined (left out of team stores
// and moved out of the active JSON file into sandbox_sessions.quarantine.json)
// so they are never duplicated across tenants or served from an unscoped store.
//
// Any operational error (unreadable/corrupt quarantine, failed org/team/session
// scan, or failed team-store write) aborts reconciliation and preserves the
// unmigrated rows in sandbox_sessions.json for retry.
func (s *Store) ReconcileLegacySQLiteSandboxSessions(ctx context.Context) error {
	if s.dialect != DialectSQLite {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.sqliteSandboxCutoverMu.Lock()
	defer s.sqliteSandboxCutoverMu.Unlock()

	var candidatePaths []string
	if s.dataDir != "" {
		candidatePaths = append(candidatePaths, filepath.Join(s.dataDir, "sandbox_sessions.json"))
	}
	if sbDir, err := tmplmeta.SandboxDataDir(); err == nil && sbDir != "" {
		p := filepath.Join(sbDir, "sandbox_sessions.json")
		if len(candidatePaths) == 0 || candidatePaths[0] != p {
			candidatePaths = append(candidatePaths, p)
		}
	}

	for _, jsonPath := range candidatePaths {
		if err := s.reconcileLegacySQLiteSandboxFile(ctx, jsonPath); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) reconcileLegacySQLiteSandboxFile(ctx context.Context, jsonPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read legacy sandbox_sessions.json (%s): %w", jsonPath, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}

	var rows []*store.SandboxSession
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("parse legacy sandbox_sessions.json (%s): %w", jsonPath, err)
	}
	if len(rows) == 0 {
		return nil
	}

	var quarantined []*store.SandboxSession
	var pendingRetry []*store.SandboxSession
	var firstOpErr error

	for _, row := range rows {
		if row == nil || row.SessionID == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			if firstOpErr == nil {
				firstOpErr = err
			}
			pendingRetry = append(pendingRetry, row)
			continue
		}
		orgSlug, teamSlug, ok, resolveErr := s.resolveLegacySandboxSessionTenant(ctx, row)
		if resolveErr != nil {
			if firstOpErr == nil {
				firstOpErr = resolveErr
			}
			pendingRetry = append(pendingRetry, row)
			continue
		}
		if !ok {
			quarantined = append(quarantined, row)
			continue
		}
		teamStore := s.sandboxSessionsForSQLiteTeam(orgSlug, teamSlug)
		if teamStore == nil {
			if firstOpErr == nil {
				firstOpErr = fmt.Errorf("team sandbox session store unavailable for %s/%s", orgSlug, teamSlug)
			}
			pendingRetry = append(pendingRetry, row)
			continue
		}
		existing, gErr := teamStore.Get(ctx, row.SessionID)
		if gErr != nil {
			if firstOpErr == nil {
				firstOpErr = fmt.Errorf("get sandbox session %s in %s/%s: %w", row.SessionID, orgSlug, teamSlug, gErr)
			}
			pendingRetry = append(pendingRetry, row)
			continue
		}
		if existing == nil {
			if pErr := teamStore.Put(ctx, row); pErr != nil {
				if firstOpErr == nil {
					firstOpErr = fmt.Errorf("put sandbox session %s in %s/%s: %w", row.SessionID, orgSlug, teamSlug, pErr)
				}
				pendingRetry = append(pendingRetry, row)
				continue
			}
		}
	}

	// Persist any quarantined rows atomically and durably BEFORE modifying or
	// removing sandbox_sessions.json. Any read, parse, marshal, or write failure
	// aborts and keeps the source file intact.
	if len(quarantined) > 0 {
		qPath := filepath.Join(filepath.Dir(jsonPath), "sandbox_sessions.quarantine.json")
		var allQuarantined []*store.SandboxSession
		existingQ, qErr := os.ReadFile(qPath)
		if qErr != nil && !errors.Is(qErr, os.ErrNotExist) {
			return fmt.Errorf("read quarantine file %s: %w", qPath, qErr)
		}
		if len(strings.TrimSpace(string(existingQ))) > 0 {
			if uErr := json.Unmarshal(existingQ, &allQuarantined); uErr != nil {
				return fmt.Errorf("parse quarantine file %s: %w", qPath, uErr)
			}
		}
		seen := make(map[string]bool, len(allQuarantined))
		for _, q := range allQuarantined {
			if q != nil && q.SessionID != "" {
				seen[q.SessionID] = true
			}
		}
		for _, q := range quarantined {
			if q != nil && q.SessionID != "" && !seen[q.SessionID] {
				allQuarantined = append(allQuarantined, q)
				seen[q.SessionID] = true
			}
		}
		if err := writeJSONFileAtomically(qPath, allQuarantined, 0o600); err != nil {
			return fmt.Errorf("write quarantine file %s: %w", qPath, err)
		}
	}

	// If any operational error occurred, keep only the retryable rows in
	// sandbox_sessions.json and return the error.
	if len(pendingRetry) > 0 || firstOpErr != nil {
		if len(pendingRetry) > 0 && len(pendingRetry) < len(rows) {
			if wErr := writeJSONFileAtomically(jsonPath, pendingRetry, 0o600); wErr != nil {
				return fmt.Errorf("rewrite pending sandbox_sessions.json (%s): %w (after %v)", jsonPath, wErr, firstOpErr)
			}
		}
		if firstOpErr != nil {
			return firstOpErr
		}
		return fmt.Errorf("reconcile legacy sandbox sessions: %d rows pending retry", len(pendingRetry))
	}

	if err := os.Remove(jsonPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove migrated sandbox_sessions.json (%s): %w", jsonPath, err)
	}
	if err := syncParentDir(jsonPath); err != nil {
		return fmt.Errorf("sync directory after removing sandbox_sessions.json (%s): %w", jsonPath, err)
	}
	return nil
}

func writeJSONFileAtomically(path string, v any, mode os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanupTmp()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanupTmp()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanupTmp()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return syncParentDir(path)
}

func syncParentDir(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// resolveLegacySandboxSessionTenant determines the unique authoritative
// (orgSlug, teamSlug) for a legacy sandbox session row.
//
// It returns:
//   - (orgSlug, teamSlug, true, nil) when a complete authoritative scan finds
//     exactly one owning team.
//   - ("", "", false, nil) when a complete scan succeeds and finds zero or
//     multiple candidate teams (permanently unattributable / ambiguous -> quarantine).
//   - ("", "", false, err) when any organization, team, or session store fails
//     to open or query (operational failure -> abort and retry, never quarantine
//     or assign from a partial scan).
//
// Personal-store chat sessions are never guessed from current user team
// membership; only team-scoped chat sessions (or synthetic team-template-<team>
// sessions) have authoritative team attribution.
func (s *Store) resolveLegacySandboxSessionTenant(ctx context.Context, row *store.SandboxSession) (string, string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", "", false, err
	}
	orgs, err := s.Organizations().List(ctx)
	if err != nil {
		return "", "", false, fmt.Errorf("list organizations: %w", err)
	}
	if len(orgs) == 0 {
		return "", "", false, nil
	}

	type tenantMatch struct {
		orgSlug  string
		teamSlug string
	}
	var matches []tenantMatch
	addMatch := func(orgSlug, teamSlug string) {
		if orgSlug == "" || teamSlug == "" {
			return
		}
		for _, m := range matches {
			if m.orgSlug == orgSlug && m.teamSlug == teamSlug {
				return
			}
		}
		matches = append(matches, tenantMatch{orgSlug: orgSlug, teamSlug: teamSlug})
	}

	// 1. Synthetic team-template-<teamSlug> session.
	if strings.HasPrefix(row.SessionID, "team-template-") {
		teamSlug := strings.TrimPrefix(row.SessionID, "team-template-")
		for _, org := range orgs {
			if err := ctx.Err(); err != nil {
				return "", "", false, err
			}
			orgStore, oErr := s.ForOrg(org.Slug)
			if oErr != nil || orgStore == nil {
				return "", "", false, fmt.Errorf("open org %q: %w", org.Slug, oErr)
			}
			t, tErr := orgStore.Teams().GetTeamBySlug(ctx, teamSlug)
			if tErr != nil {
				return "", "", false, fmt.Errorf("lookup team %q in org %q: %w", teamSlug, org.Slug, tErr)
			}
			if t != nil {
				addMatch(org.Slug, teamSlug)
			}
		}
		if len(matches) == 1 {
			return matches[0].orgSlug, matches[0].teamSlug, true, nil
		}
		return "", "", false, nil
	}

	chatID := row.ChatSessionID
	if chatID == "" {
		chatID = row.SessionID
	}

	// 2. Search authoritative team session stores across all organizations.
	// Any failed org open, team list, team open, or session metadata query
	// returns an operational error rather than skipping the scope.
	for _, org := range orgs {
		if err := ctx.Err(); err != nil {
			return "", "", false, err
		}
		orgStore, oErr := s.ForOrg(org.Slug)
		if oErr != nil || orgStore == nil {
			return "", "", false, fmt.Errorf("open org %q: %w", org.Slug, oErr)
		}
		teams, tErr := orgStore.Teams().ListTeams(ctx)
		if tErr != nil {
			return "", "", false, fmt.Errorf("list teams in org %q: %w", org.Slug, tErr)
		}
		for _, team := range teams {
			if err := ctx.Err(); err != nil {
				return "", "", false, err
			}
			ts := orgStore.ForTeam(team.Slug)
			if ts == nil {
				return "", "", false, fmt.Errorf("open team %q in org %q", team.Slug, org.Slug)
			}
			meta, mErr := ts.Sessions().GetSessionMeta(ctx, chatID)
			if mErr != nil {
				return "", "", false, fmt.Errorf("get session meta %q in %s/%s: %w", chatID, org.Slug, team.Slug, mErr)
			}
			if meta != nil {
				if row.CreatedBy != "" && meta.UserID != "" && row.CreatedBy != meta.UserID {
					continue
				}
				addMatch(org.Slug, team.Slug)
			}
		}
	}

	if len(matches) == 1 {
		return matches[0].orgSlug, matches[0].teamSlug, true, nil
	}
	return "", "", false, nil
}
