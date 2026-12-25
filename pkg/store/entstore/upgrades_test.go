package entstore

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	entschema "entgo.io/ent/dialect/sql/schema"

	personalent "github.com/SAP/astonish/ent/personal"
	teament "github.com/SAP/astonish/ent/team"
)

// legacyBotSQLiteDDL turns a current team database into what releases up to
// v3.9.7 left: no agent_bots yet, the legacy bots table whose bot_owner_id
// index collides with the new agent_bots index, a child table with foreign
// keys to bots and sessions, the extra legacy columns, a Bot session with an
// event and a bot_trigger job.
const legacyBotSQLiteDDL = `
DROP TABLE agent_bots;
CREATE TABLE bots (id TEXT PRIMARY KEY, owner_id TEXT, name TEXT, status TEXT);
CREATE INDEX bot_owner_id ON bots (owner_id);
CREATE INDEX bot_status ON bots (status);
CREATE TABLE bot_runs (id TEXT PRIMARY KEY, bot_id TEXT REFERENCES bots(id), session_id TEXT REFERENCES sessions(id));
CREATE INDEX botrun_bot_id_status ON bot_runs (bot_id);
ALTER TABLE sessions ADD COLUMN bot_id TEXT;
ALTER TABLE sessions ADD COLUMN bot_run_id TEXT;
ALTER TABLE sandbox_sessions ADD COLUMN bot_home_binding JSON;
INSERT INTO sessions (id, user_id, title, message_count, created_at, updated_at) VALUES ('chat-1', '00000000-0000-0000-0000-000000000001', 'c', 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
INSERT INTO sessions (id, user_id, title, message_count, purpose, retention, created_at, updated_at) VALUES ('home-1', '00000000-0000-0000-0000-000000000001', 'h', 0, 'bot_home', 'bot', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);
INSERT INTO session_events (session_id, event_data, created_at) VALUES ('chat-1', '{}', CURRENT_TIMESTAMP), ('home-1', '{}', CURRENT_TIMESTAMP);
INSERT INTO bots (id, owner_id) VALUES ('b1', 'u1');
INSERT INTO bot_runs (id, bot_id, session_id) VALUES ('r1', 'b1', 'home-1');
CREATE TABLE bot_future_feature (id TEXT PRIMARY KEY);
`

// legacyTeamSQLite is a team database as left by v3.9.7.
func legacyTeamSQLite(t *testing.T) *sql.DB {
	t.Helper()
	db := openUpgradeSQLite(t, "")
	if err := teament.NewClient(teament.Driver(entsql.OpenDB(dialect.SQLite, db))).Schema.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(legacyBotSQLiteDDL); err != nil {
		t.Fatal(err)
	}
	return db
}

func openUpgradeSQLite(t *testing.T, ddl string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "scope.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	if ddl != "" {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func withUpgradeVersion(t *testing.T, v string) {
	t.Helper()
	old := upgradeVersionFn
	upgradeVersionFn = func() string { return v }
	t.Cleanup(func() { upgradeVersionFn = old })
}

func countRows(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func TestUpgradeAppliesVersionGate(t *testing.T) {
	for _, tc := range []struct {
		prev, upTo string
		want       bool
	}{
		{"v3.9.7", "v3.9.7", true},
		{"v3.9.6", "v3.9.7", true},
		{"3.9.7", "v3.9.7", true},
		{"v3.10.0", "v3.9.7", false},
		{"v4.0.0-beta.1", "v3.9.7", false},
		{"dev", "v3.9.7", true},
		{"", "v3.9.7", true},
	} {
		if got := upgradeApplies(tc.prev, tc.upTo); got != tc.want {
			t.Errorf("upgradeApplies(%q, %q) = %v, want %v", tc.prev, tc.upTo, got, tc.want)
		}
	}
}

// TestUpgradeRunnerLedger: a step runs once, is recorded, and is skipped on a
// database last opened by a version newer than its UpTo.
func TestUpgradeRunnerLedger(t *testing.T) {
	ctx := context.Background()
	calls := 0
	steps := []upgradeStep{{ID: "test-step", UpTo: "v3.9.7", Scopes: []Scope{ScopeTeam},
		Apply: func(context.Context, *sql.Tx, Dialect) (string, error) { calls++; return "", nil }}}

	// No ledger: the database was last opened by the baseline release.
	withUpgradeVersion(t, "v3.10.0")
	db := openUpgradeSQLite(t, "")
	for i := 0; i < 2; i++ {
		if err := runUpgradeSteps(ctx, db, DialectSQLite, ScopeTeam, "t", steps); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("step ran %d times, want once", calls)
	}
	if v := countRows(t, db, `SELECT count(*) FROM astonish_schema_upgrades WHERE id = '@opened' AND version = 'v3.10.0'`); v != 1 {
		t.Fatal("opened version not recorded")
	}
	// Another scope is not affected.
	calls = 0
	db2 := openUpgradeSQLite(t, "")
	if err := runUpgradeSteps(ctx, db2, DialectSQLite, ScopePersonal, "p", steps); err != nil || calls != 0 {
		t.Fatalf("step ran for another scope: calls=%d err=%v", calls, err)
	}
	// A database already opened by a newer release skips a new step whose
	// UpTo is older (it can't contain that structure).
	newer := []upgradeStep{{ID: "test-step-2", UpTo: "v3.9.7", Scopes: []Scope{ScopeTeam},
		Apply: func(context.Context, *sql.Tx, Dialect) (string, error) { calls++; return "", nil }}}
	withUpgradeVersion(t, "v3.11.0")
	if err := runUpgradeSteps(ctx, db, DialectSQLite, ScopeTeam, "t", newer); err != nil || calls != 0 {
		t.Fatalf("step ran on a database opened by v3.10.0: calls=%d err=%v", calls, err)
	}
}

// TestUpgradeRemovesLegacyBotsSQLite: a team database left by v3.9.7 with
// legacy Bot structure opens with the new schema; chat data survives.
func TestUpgradeRemovesLegacyBotsSQLite(t *testing.T) {
	ctx := context.Background()
	withUpgradeVersion(t, "v3.10.0")
	db := legacyTeamSQLite(t)
	client := teament.NewClient(teament.Driver(entsql.OpenDB(dialect.SQLite, db)))
	if err := client.Schema.Create(ctx); err == nil || !strings.Contains(err.Error(), "bot_owner_id") {
		t.Fatalf("expected the legacy index collision without the upgrade, got %v", err)
	}
	if err := runUpgrades(ctx, db, DialectSQLite, ScopeTeam, "team test"); err != nil {
		t.Fatal(err)
	}
	if err := client.Schema.Create(ctx); err != nil {
		t.Fatalf("schema create after upgrade: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND (name = 'bots' OR name LIKE 'bot\_%' ESCAPE '\') AND name <> 'bot_future_feature'`); n != 0 {
		t.Fatalf("%d legacy tables left", n)
	}
	// Only the listed legacy tables are dropped, never any other bot_* table.
	if n := countRows(t, db, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'bot_future_feature'`); n != 1 {
		t.Fatal("an unlisted bot_* table was dropped")
	}
	if n := countRows(t, db, `SELECT count(*) FROM pragma_table_info('sessions') WHERE name IN ('bot_id', 'bot_run_id')`); n != 0 {
		t.Fatal("legacy session columns left")
	}
	if n := countRows(t, db, `SELECT count(*) FROM sessions`); n != 1 {
		t.Fatalf("sessions left %d, want the chat session only", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM session_events`); n != 1 {
		t.Fatalf("session events left %d, want 1", n)
	}
	if _, err := client.Bot.Create().SetOwnerID("u1").SetName("Scout").SetPackID("assistant").Save(ctx); err != nil {
		t.Fatalf("create new Bot: %v", err)
	}
	// Reopening never runs the step again.
	if err := runUpgrades(ctx, db, DialectSQLite, ScopeTeam, "team test"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM agent_bots`); n != 1 {
		t.Fatal("the new Bot was touched")
	}
}

// TestUpgradeFreshDatabaseIsNoop: a fresh personal database records the step
// without changing anything.
func TestUpgradeFreshDatabaseIsNoop(t *testing.T) {
	ctx := context.Background()
	withUpgradeVersion(t, "v3.10.0")
	db := openUpgradeSQLite(t, "")
	if err := runUpgrades(ctx, db, DialectSQLite, ScopePersonal, "personal test"); err != nil {
		t.Fatal(err)
	}
	client := personalent.NewClient(personalent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	if err := client.Schema.Create(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM astonish_schema_upgrades WHERE id = '`+legacyBotsRemovalStep.ID+`'`); n != 1 {
		t.Fatal("step not recorded on a fresh database")
	}
}

// TestUpgradeRemovesLegacyBotsPostgres runs the step on a disposable
// PostgreSQL database (ASTONISH_TEST_UPGRADE_PG_DSN; the schema team_t is
// created and dropped).
func TestUpgradeRemovesLegacyBotsPostgres(t *testing.T) {
	dsn := os.Getenv("ASTONISH_TEST_UPGRADE_PG_DSN")
	if dsn == "" {
		t.Skip("set ASTONISH_TEST_UPGRADE_PG_DSN to a disposable PostgreSQL database")
	}
	ctx := context.Background()
	withUpgradeVersion(t, "v3.10.0")
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	for _, q := range []string{`DROP SCHEMA IF EXISTS team_t CASCADE`, `CREATE SCHEMA team_t`, `CREATE EXTENSION IF NOT EXISTS vector`} {
		if _, err := admin.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP SCHEMA IF EXISTS team_t CASCADE`) })
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	db, err := sql.Open("pgx", dsn+sep+"search_path=team_t,public")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	client := teament.NewClient(teament.Driver(entsql.OpenDB(dialect.Postgres, db)))
	if err := client.Schema.Create(ctx); err != nil {
		t.Fatal(err)
	}
	ddl := strings.NewReplacer("JSON", "JSONB", "CURRENT_TIMESTAMP", "now()").Replace(legacyBotSQLiteDDL)
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	if err := client.Schema.Create(ctx, entschema.WithSkipChanges(entschema.ModifyColumn|entschema.DropIndex|entschema.DropColumn)); err == nil || !strings.Contains(err.Error(), "bot_owner_id") {
		t.Fatalf("expected the legacy index collision without the upgrade, got %v", err)
	}
	if err := runUpgrades(ctx, db, DialectPostgres, ScopeTeam, "team_t"); err != nil {
		t.Fatal(err)
	}
	if err := client.Schema.Create(ctx, entschema.WithSkipChanges(entschema.ModifyColumn|entschema.DropIndex|entschema.DropColumn)); err != nil {
		t.Fatalf("schema create after upgrade: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM pg_tables WHERE schemaname = 'team_t' AND (tablename = 'bots' OR tablename LIKE 'bot\_%') AND tablename <> 'bot_future_feature'`); n != 0 {
		t.Fatalf("%d legacy tables left", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM team_t.sessions`); n != 1 {
		t.Fatalf("sessions left %d", n)
	}
}
