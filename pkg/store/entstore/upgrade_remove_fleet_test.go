package entstore

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
)

// fleetOldSQLiteDDL is the Fleet-related structure releases up to v3.11.0
// left in a scope database: the 8 Fleet tables (fleet_tasks references
// fleet_run_states), sessions with fleet_key / fleet_name and their index,
// session_events referencing sessions, and scheduled_jobs with fleet_poll.
const fleetOldSQLiteDDL = `
CREATE TABLE sessions (id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', parent_id TEXT, fleet_key TEXT NOT NULL DEFAULT '', fleet_name TEXT NOT NULL DEFAULT '');
CREATE INDEX session_fleet_key ON sessions (fleet_key);
CREATE TABLE session_events (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id), event_data TEXT);
CREATE TABLE scheduled_jobs (id TEXT PRIMARY KEY, mode TEXT NOT NULL);
CREATE TABLE fleet_templates (id TEXT PRIMARY KEY, key TEXT);
CREATE TABLE fleet_plans (id TEXT PRIMARY KEY, key TEXT);
CREATE TABLE fleet_setup_profiles (id TEXT PRIMARY KEY);
CREATE TABLE fleet_setup_drafts (id TEXT PRIMARY KEY);
CREATE TABLE fleet_monitor_state (id TEXT PRIMARY KEY);
CREATE TABLE fleet_mailbox_messages (id TEXT PRIMARY KEY, session_id TEXT);
CREATE TABLE fleet_run_states (id TEXT PRIMARY KEY, session_id TEXT);
CREATE TABLE fleet_tasks (id TEXT PRIMARY KEY, run_state_id TEXT REFERENCES fleet_run_states(id));
CREATE TABLE fleet_future_feature (id TEXT PRIMARY KEY);
INSERT INTO sessions (id, title, fleet_key, fleet_name) VALUES ('fleet-1', 'f', 'software-dev', 'Software Dev'), ('chat-1', 'c', '', '');
INSERT INTO sessions (id, title, parent_id) VALUES ('fleet-1-dev', 'dev', 'fleet-1'), ('fleet-1-dev-sub', 'sub', 'fleet-1-dev'), ('chat-1-sub', 'sub', 'chat-1');
INSERT INTO session_events (session_id, event_data) VALUES ('fleet-1', '{}'), ('fleet-1', '{}'), ('chat-1', '{}'), ('fleet-1-dev', '{}'), ('fleet-1-dev-sub', '{}'), ('chat-1-sub', '{}');
INSERT INTO scheduled_jobs (id, mode) VALUES ('j-fleet', 'fleet_poll'), ('j-routine', 'routine');
INSERT INTO fleet_run_states (id, session_id) VALUES ('rs1', 'fleet-1');
INSERT INTO fleet_tasks (id, run_state_id) VALUES ('t1', 'rs1');
INSERT INTO fleet_templates (id, key) VALUES ('tp1', 'software-dev');
`

func assertFleetRemoved(t *testing.T, db *sql.DB, tablesQ, columnsQ string) {
	t.Helper()
	if n := countRows(t, db, tablesQ); n != 0 {
		t.Fatalf("%d Fleet tables left", n)
	}
	if n := countRows(t, db, columnsQ); n != 0 {
		t.Fatal("Fleet session columns left")
	}
	if n := countRows(t, db, `SELECT count(*) FROM sessions WHERE id = 'fleet-1'`); n != 0 {
		t.Fatal("Fleet session left")
	}
	if n := countRows(t, db, `SELECT count(*) FROM sessions WHERE id = 'chat-1'`); n != 1 {
		t.Fatal("normal session removed")
	}
	// Fleet agents ran as sub-agent sessions (parent_id, not a foreign key):
	// the whole tree goes, a normal session's sub-agent stays.
	if n := countRows(t, db, `SELECT count(*) FROM sessions WHERE id IN ('fleet-1-dev', 'fleet-1-dev-sub')`); n != 0 {
		t.Fatalf("%d Fleet child sessions left", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM sessions WHERE id = 'chat-1-sub'`); n != 1 {
		t.Fatal("normal child session removed")
	}
	if n := countRows(t, db, `SELECT count(*) FROM session_events WHERE session_id IN ('fleet-1', 'fleet-1-dev', 'fleet-1-dev-sub')`); n != 0 {
		t.Fatalf("%d Fleet session events left", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM session_events WHERE session_id = 'chat-1-sub'`); n != 1 {
		t.Fatal("normal child session events removed")
	}
	if n := countRows(t, db, `SELECT count(*) FROM session_events WHERE session_id = 'chat-1'`); n != 1 {
		t.Fatal("normal session events removed")
	}
	if n := countRows(t, db, `SELECT count(*) FROM scheduled_jobs WHERE mode = 'fleet_poll'`); n != 0 {
		t.Fatal("fleet_poll job left")
	}
	if n := countRows(t, db, `SELECT count(*) FROM scheduled_jobs WHERE id = 'j-routine'`); n != 1 {
		t.Fatal("routine job removed")
	}
}

// TestRemoveFleetStep: a database left by v3.11.0 loses every Fleet table,
// Fleet session (with its events), fleet_poll job and Fleet column; normal
// sessions, their events and other jobs survive.
func TestRemoveFleetStep(t *testing.T) {
	ctx := context.Background()
	withUpgradeVersion(t, "v3.12.0")
	steps := []upgradeStep{fleetRemovalStep}
	db := openUpgradeSQLite(t, fleetOldSQLiteDDL)
	// Record the database as last opened by v3.11.0.
	if _, err := db.Exec(`CREATE TABLE astonish_schema_upgrades (id TEXT PRIMARY KEY, version TEXT NOT NULL, applied_at TIMESTAMP NOT NULL);
		INSERT INTO astonish_schema_upgrades (id, version, applied_at) VALUES ('@opened', 'v3.11.0', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	if err := runUpgradeSteps(ctx, db, DialectSQLite, ScopeTeam, "test", steps); err != nil {
		t.Fatal(err)
	}
	assertFleetRemoved(t, db,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name LIKE 'fleet\_%' ESCAPE '\' AND name <> 'fleet_future_feature'`,
		`SELECT count(*) FROM pragma_table_info('sessions') WHERE name IN ('fleet_key', 'fleet_name')`)
	if n := countRows(t, db, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'session_fleet_key'`); n != 0 {
		t.Fatal("session_fleet_key index left")
	}
	// Only the listed Fleet tables are dropped, never any other fleet_* table.
	if n := countRows(t, db, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'fleet_future_feature'`); n != 1 {
		t.Fatal("an unlisted fleet_* table was dropped")
	}
	if n := countRows(t, db, `SELECT count(*) FROM astonish_schema_upgrades WHERE id = '`+fleetRemovalStep.ID+`'`); n != 1 {
		t.Fatal("step not recorded")
	}

	// A second run is a no-op (ledger): a re-added Fleet session survives.
	if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN fleet_key TEXT NOT NULL DEFAULT '';
		INSERT INTO sessions (id, title, fleet_key) VALUES ('fleet-2', 'f', 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := runUpgradeSteps(ctx, db, DialectSQLite, ScopeTeam, "test", steps); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM sessions WHERE id = 'fleet-2'`); n != 1 {
		t.Fatal("the step ran twice")
	}

	// A fresh database without any of the structure runs it as a no-op,
	// both through the runner and directly.
	for _, scope := range []Scope{ScopeTeam, ScopePersonal} {
		fresh := openUpgradeSQLite(t, "")
		if err := runUpgradeSteps(ctx, fresh, DialectSQLite, scope, "fresh", steps); err != nil {
			t.Fatalf("fresh %v: %v", scope, err)
		}
		if n := countRows(t, fresh, `SELECT count(*) FROM astonish_schema_upgrades WHERE id = '`+fleetRemovalStep.ID+`'`); n != 1 {
			t.Fatalf("step not recorded on a fresh %v database", scope)
		}
	}
	empty := openUpgradeSQLite(t, "")
	tx, err := empty.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	summary, err := removeFleet(ctx, tx, DialectSQLite)
	if err != nil || summary != "" {
		t.Fatalf("removeFleet on an empty database: summary=%q err=%v", summary, err)
	}
}

// TestRemoveFleetStepPostgres runs the step on a disposable PostgreSQL
// database (ASTONISH_TEST_UPGRADE_PG_DSN; the schema team_fleet_t is created
// and dropped).
func TestRemoveFleetStepPostgres(t *testing.T) {
	dsn := os.Getenv("ASTONISH_TEST_UPGRADE_PG_DSN")
	if dsn == "" {
		t.Skip("set ASTONISH_TEST_UPGRADE_PG_DSN to a disposable PostgreSQL database")
	}
	ctx := context.Background()
	withUpgradeVersion(t, "v3.12.0")
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	for _, q := range []string{`DROP SCHEMA IF EXISTS team_fleet_t CASCADE`, `CREATE SCHEMA team_fleet_t`} {
		if _, err := admin.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP SCHEMA IF EXISTS team_fleet_t CASCADE`) })
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	db, err := sql.Open("pgx", dsn+sep+"search_path=team_fleet_t")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ddl := strings.NewReplacer("INTEGER PRIMARY KEY", "SERIAL PRIMARY KEY").Replace(fleetOldSQLiteDDL)
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	if err := runUpgradeSteps(ctx, db, DialectPostgres, ScopeTeam, "team_fleet_t", []upgradeStep{fleetRemovalStep}); err != nil {
		t.Fatal(err)
	}
	assertFleetRemoved(t, db,
		`SELECT count(*) FROM pg_tables WHERE schemaname = 'team_fleet_t' AND tablename LIKE 'fleet\_%' AND tablename <> 'fleet_future_feature'`,
		`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'team_fleet_t' AND table_name = 'sessions' AND column_name IN ('fleet_key', 'fleet_name')`)
	if n := countRows(t, db, `SELECT count(*) FROM pg_indexes WHERE schemaname = 'team_fleet_t' AND indexname = 'session_fleet_key'`); n != 0 {
		t.Fatal("session_fleet_key index left")
	}
}
