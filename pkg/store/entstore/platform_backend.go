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
			sessStore := s.sandboxSessionsForSchema(ts.orgDBName, ts.schemaName)
			if sessStore == nil {
				continue
			}
			targets = append(targets, TeamSandboxStoreTarget{
				OrgDBName:  ts.orgDBName,
				TeamSchema: ts.schemaName,
				TeamSlug:   strings.TrimPrefix(ts.schemaName, "team_"),
				Store:      sessStore,
			})
		}
		return targets, nil

	case DialectSQLite:
		s.reconcileLegacySQLiteSandboxSessionsOnce(ctx)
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

// AllSandboxSessions returns metadata for all sandbox sessions across all team
// schemas/databases. This is a platform-admin/background-worker surface for GC
// and audit; user request paths must continue to use tenant-scoped stores.
func (s *Store) AllSandboxSessions(ctx context.Context) ([]store.SandboxSessionGCInfo, error) {
	targets, err := s.ListTeamSandboxStores(ctx)
	if err != nil {
		return nil, err
	}

	var result []store.SandboxSessionGCInfo
	for _, ts := range targets {
		sessions, err := ts.Store.List(ctx, store.SandboxSessionFilter{})
		if err != nil {
			slog.Debug("AllSandboxSessions: list failed", "db", ts.OrgDBName, "schema", ts.TeamSchema, "error", err)
			continue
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
		s.reconcileLegacySQLiteSandboxSessionsOnce(ctx)
		return s.sandboxSessionsForSQLiteTeam(orgSlug, teamSlug)
	default:
		return nil
	}
}

// teamSchemaRef represents a team schema within an org database.
type teamSchemaRef struct {
	orgDBName  string
	schemaName string
}

// ListTeamSchemas returns all team schemas across all active orgs.
// Used by sandbox audit and GC reconciler to iterate all sandbox sessions.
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
			slog.Debug("ListTeamSchemas: derive DSN failed", "org", org.Slug, "error", err)
			continue
		}
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			slog.Debug("ListTeamSchemas: open failed", "org", org.Slug, "error", err)
			continue
		}

		rows, err := db.QueryContext(ctx,
			`SELECT schema_name FROM information_schema.schemata WHERE schema_name LIKE 'team_%' ORDER BY schema_name`)
		if err != nil {
			db.Close()
			slog.Debug("ListTeamSchemas: query failed", "org", org.Slug, "error", err)
			continue
		}
		for rows.Next() {
			var schema string
			if err := rows.Scan(&schema); err != nil {
				continue
			}
			refs = append(refs, teamSchemaRef{orgDBName: orgDB, schemaName: schema})
		}
		rows.Close()
		db.Close()
	}

	return refs, nil
}

// sandboxSessionsForSchema returns a cached SandboxSessionStore for the given
// team schema within the given org database. The underlying *sql.DB is opened
// once and reused across calls — preventing the connection leak that previously
// occurred when background workers called this every 5 minutes.
//
// Returns nil if the connection fails or if sandbox_sessions table doesn't exist.
func (s *Store) sandboxSessionsForSchema(orgDBName, schemaName string) store.SandboxSessionStore {
	cacheKey := orgDBName + "|" + schemaName

	// Fast path: check cache.
	if cached, ok := s.sandboxSessClients.Load(cacheKey); ok {
		return cached.(*cachedSandboxSessionStore).store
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
		if err != nil || !exists {
			db.Close()
			return nil, fmt.Errorf("table not found")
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
		slog.Debug("sandboxSessionsForSchema: open failed",
			"db", orgDBName, "schema", schemaName, "error", err)
		return nil
	}
	return result.(*cachedSandboxSessionStore).store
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
// Safe and idempotent to call repeatedly.
func (s *Store) ReconcileLegacySQLiteSandboxSessions(ctx context.Context) error {
	if s.dialect != DialectSQLite {
		return nil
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

func (s *Store) reconcileLegacySQLiteSandboxSessionsOnce(ctx context.Context) {
	if err := s.ReconcileLegacySQLiteSandboxSessions(ctx); err != nil {
		slog.Warn("reconcile legacy SQLite sandbox sessions failed", "error", err)
	}
}

func (s *Store) reconcileLegacySQLiteSandboxFile(ctx context.Context, jsonPath string) error {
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
	changed := false
	for _, row := range rows {
		if row == nil || row.SessionID == "" {
			changed = true
			continue
		}
		orgSlug, teamSlug, ok := s.resolveLegacySandboxSessionTenant(ctx, row)
		if !ok {
			quarantined = append(quarantined, row)
			changed = true
			continue
		}
		teamStore := s.sandboxSessionsForSQLiteTeam(orgSlug, teamSlug)
		if teamStore == nil {
			quarantined = append(quarantined, row)
			continue
		}
		existing, gErr := teamStore.Get(ctx, row.SessionID)
		if gErr != nil {
			quarantined = append(quarantined, row)
			continue
		}
		if existing == nil {
			if pErr := teamStore.Put(ctx, row); pErr != nil {
				quarantined = append(quarantined, row)
				continue
			}
		}
		changed = true
	}

	if !changed {
		return nil
	}

	// Persist any quarantined rows to a separate quarantine file for admin
	// inspection and remove the active sandbox_sessions.json so legacy global
	// records cannot be read again.
	if len(quarantined) > 0 {
		qPath := filepath.Join(filepath.Dir(jsonPath), "sandbox_sessions.quarantine.json")
		var allQuarantined []*store.SandboxSession
		if existingQ, qErr := os.ReadFile(qPath); qErr == nil && len(existingQ) > 0 {
			_ = json.Unmarshal(existingQ, &allQuarantined)
		}
		seen := make(map[string]bool, len(allQuarantined))
		for _, q := range allQuarantined {
			if q != nil {
				seen[q.SessionID] = true
			}
		}
		for _, q := range quarantined {
			if q != nil && !seen[q.SessionID] {
				allQuarantined = append(allQuarantined, q)
				seen[q.SessionID] = true
			}
		}
		if qBytes, mErr := json.MarshalIndent(allQuarantined, "", "  "); mErr == nil {
			_ = os.WriteFile(qPath, qBytes, 0o600)
		}
	}

	if err := os.Remove(jsonPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove migrated sandbox_sessions.json (%s): %w", jsonPath, err)
	}
	return nil
}

// resolveLegacySandboxSessionTenant determines the unique authoritative
// (orgSlug, teamSlug) for a legacy sandbox session row. Returns ("", "", false)
// if the row cannot be attributed to a single tenant without ambiguity.
func (s *Store) resolveLegacySandboxSessionTenant(ctx context.Context, row *store.SandboxSession) (string, string, bool) {
	orgs, err := s.Organizations().List(ctx)
	if err != nil || len(orgs) == 0 {
		return "", "", false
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
			orgStore, oErr := s.ForOrg(org.Slug)
			if oErr != nil || orgStore == nil {
				continue
			}
			if t, tErr := orgStore.Teams().GetTeamBySlug(ctx, teamSlug); tErr == nil && t != nil {
				addMatch(org.Slug, teamSlug)
			}
		}
		if len(matches) == 1 {
			return matches[0].orgSlug, matches[0].teamSlug, true
		}
		return "", "", false
	}

	chatID := row.ChatSessionID
	if chatID == "" {
		chatID = row.SessionID
	}

	// 2. Search team session stores and personal session stores across orgs.
	for _, org := range orgs {
		orgStore, oErr := s.ForOrg(org.Slug)
		if oErr != nil || orgStore == nil {
			continue
		}
		teams, tErr := orgStore.Teams().ListTeams(ctx)
		if tErr != nil {
			continue
		}
		for _, team := range teams {
			ts := orgStore.ForTeam(team.Slug)
			if ts == nil {
				continue
			}
			meta, mErr := ts.Sessions().GetSessionMeta(ctx, chatID)
			if mErr == nil && meta != nil {
				if row.CreatedBy != "" && meta.UserID != "" && row.CreatedBy != meta.UserID {
					continue
				}
				addMatch(org.Slug, team.Slug)
			}
		}

		members, uErr := s.Users().ListByOrg(ctx, org.ID)
		if uErr != nil {
			continue
		}
		for _, member := range members {
			if row.CreatedBy != "" && row.CreatedBy != member.ID {
				continue
			}
			ps := orgStore.ForUser(member.ID)
			if ps == nil {
				continue
			}
			meta, mErr := ps.Sessions().GetSessionMeta(ctx, chatID)
			if mErr != nil || meta == nil {
				continue
			}
			if meta.UserID != "" && meta.UserID != member.ID {
				continue
			}
			userTeams, utErr := orgStore.Teams().ListTeamsForUser(ctx, member.ID)
			if utErr == nil && len(userTeams) == 1 {
				addMatch(org.Slug, userTeams[0].Slug)
			} else if len(teams) == 1 {
				addMatch(org.Slug, teams[0].Slug)
			} else {
				// Ambiguous team membership within org for personal chat session.
				return "", "", false
			}
		}
	}

	if len(matches) == 1 {
		return matches[0].orgSlug, matches[0].teamSlug, true
	}
	return "", "", false
}
