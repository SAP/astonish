package entstore

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
)

// drillsOldSQLiteDDL is the Drill-related structure releases up to v3.11.0
// left in a scope database: the drill_reports table and flows rows of type
// drill / drill_suite next to a regular flow.
const drillsOldSQLiteDDL = `
CREATE TABLE flows (id TEXT PRIMARY KEY, name TEXT NOT NULL, definition TEXT, yaml_content TEXT, type TEXT NOT NULL DEFAULT '', created_by TEXT, created_at TIMESTAMP, updated_at TIMESTAMP);
CREATE TABLE drill_reports (id TEXT PRIMARY KEY, suite TEXT NOT NULL, status TEXT NOT NULL, summary TEXT NOT NULL DEFAULT '', duration_ms INTEGER, report_data TEXT, started_at TIMESTAMP, finished_at TIMESTAMP, created_at TIMESTAMP);
INSERT INTO flows (id, name, definition, yaml_content, type) VALUES
  ('f-suite', 'login-suite', '{}', 'type: drill_suite', 'drill_suite'),
  ('f-drill', 'login-drill', '{}', 'type: drill', 'drill'),
  ('f-flow', 'daily-report', '{}', 'nodes: []', '');
INSERT INTO drill_reports (id, suite, status, duration_ms, report_data) VALUES ('r1', 'login-suite', 'passed', 10, '{}');
`

func assertDrillsRemoved(t *testing.T, db *sql.DB, tablesQ string) {
	t.Helper()
	if n := countRows(t, db, tablesQ); n != 0 {
		t.Fatal("drill_reports table left")
	}
	if n := countRows(t, db, `SELECT count(*) FROM flows WHERE type IN ('drill', 'drill_suite')`); n != 0 {
		t.Fatalf("%d drill flows left", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM flows WHERE id = 'f-flow'`); n != 1 {
		t.Fatal("regular flow removed")
	}
}

// TestRemoveDrillsStep: a database left by v3.11.0 loses drill_reports and
// every drill / drill_suite flow; regular flows survive. The step runs once.
func TestRemoveDrillsStep(t *testing.T) {
	ctx := context.Background()
	withUpgradeVersion(t, "v3.12.0")
	steps := []upgradeStep{drillsRemovalStep}
	for _, scope := range []Scope{ScopeTeam, ScopePersonal} {
		db := openUpgradeSQLite(t, drillsOldSQLiteDDL)
		// Record the database as last opened by v3.11.0.
		if _, err := db.Exec(`CREATE TABLE astonish_schema_upgrades (id TEXT PRIMARY KEY, version TEXT NOT NULL, applied_at TIMESTAMP NOT NULL);
			INSERT INTO astonish_schema_upgrades (id, version, applied_at) VALUES ('@opened', 'v3.11.0', CURRENT_TIMESTAMP)`); err != nil {
			t.Fatal(err)
		}
		if err := runUpgradeSteps(ctx, db, DialectSQLite, scope, "test", steps); err != nil {
			t.Fatalf("%v: %v", scope, err)
		}
		assertDrillsRemoved(t, db, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'drill_reports'`)
		if n := countRows(t, db, `SELECT count(*) FROM astonish_schema_upgrades WHERE id = '`+drillsRemovalStep.ID+`'`); n != 1 {
			t.Fatalf("step not recorded for %v", scope)
		}

		// A second run is a no-op (ledger): a re-added drill flow survives.
		if _, err := db.Exec(`INSERT INTO flows (id, name, type) VALUES ('f-drill-2', 'again', 'drill')`); err != nil {
			t.Fatal(err)
		}
		if err := runUpgradeSteps(ctx, db, DialectSQLite, scope, "test", steps); err != nil {
			t.Fatal(err)
		}
		if n := countRows(t, db, `SELECT count(*) FROM flows WHERE id = 'f-drill-2'`); n != 1 {
			t.Fatal("the step ran twice")
		}
	}

	// Apply directly: reports what it did, then "" when re-applied.
	db := openUpgradeSQLite(t, drillsOldSQLiteDDL)
	for i, want := range []string{"dropped drill_reports; deleted 2 drill flows", ""} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		summary, err := removeDrills(ctx, tx, DialectSQLite)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if summary != want {
			t.Fatalf("run %d: summary=%q, want %q", i+1, summary, want)
		}
	}
	assertDrillsRemoved(t, db, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'drill_reports'`)
}

// TestRemoveDrillsFreshDatabaseNoop: a database without drill structure runs
// the step as a no-op and records it.
func TestRemoveDrillsFreshDatabaseNoop(t *testing.T) {
	ctx := context.Background()
	withUpgradeVersion(t, "v3.12.0")
	for _, scope := range []Scope{ScopeTeam, ScopePersonal} {
		fresh := openUpgradeSQLite(t, "")
		if err := runUpgradeSteps(ctx, fresh, DialectSQLite, scope, "fresh", []upgradeStep{drillsRemovalStep}); err != nil {
			t.Fatalf("fresh %v: %v", scope, err)
		}
		if n := countRows(t, fresh, `SELECT count(*) FROM astonish_schema_upgrades WHERE id = '`+drillsRemovalStep.ID+`'`); n != 1 {
			t.Fatalf("step not recorded on a fresh %v database", scope)
		}
	}
	// Only a current-shape flows table (no drill rows, no drill_reports).
	empty := openUpgradeSQLite(t, `CREATE TABLE flows (id TEXT PRIMARY KEY, name TEXT NOT NULL, type TEXT NOT NULL DEFAULT '');
		INSERT INTO flows (id, name, type) VALUES ('f-flow', 'daily-report', '')`)
	tx, err := empty.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	summary, err := removeDrills(ctx, tx, DialectSQLite)
	if err != nil || summary != "" {
		t.Fatalf("removeDrills on a database without drills: summary=%q err=%v", summary, err)
	}
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM flows`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("regular flow count=%d err=%v", n, err)
	}
	// No tables at all.
	bare := openUpgradeSQLite(t, "")
	tx2, err := bare.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx2.Rollback() }()
	if summary, err := removeDrills(ctx, tx2, DialectSQLite); err != nil || summary != "" {
		t.Fatalf("removeDrills on an empty database: summary=%q err=%v", summary, err)
	}
}

// TestRemoveDrillsStepPostgres runs the step on a disposable PostgreSQL
// database (ASTONISH_TEST_UPGRADE_PG_DSN; the schema team_drills_t is created
// and dropped).
func TestRemoveDrillsStepPostgres(t *testing.T) {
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
	for _, q := range []string{`DROP SCHEMA IF EXISTS team_drills_t CASCADE`, `CREATE SCHEMA team_drills_t`} {
		if _, err := admin.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP SCHEMA IF EXISTS team_drills_t CASCADE`) })
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	db, err := sql.Open("pgx", dsn+sep+"search_path=team_drills_t")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(drillsOldSQLiteDDL); err != nil {
		t.Fatal(err)
	}
	steps := []upgradeStep{drillsRemovalStep}
	if err := runUpgradeSteps(ctx, db, DialectPostgres, ScopeTeam, "team_drills_t", steps); err != nil {
		t.Fatal(err)
	}
	assertDrillsRemoved(t, db, `SELECT count(*) FROM pg_tables WHERE schemaname = 'team_drills_t' AND tablename = 'drill_reports'`)
	// Re-run is a no-op.
	if err := runUpgradeSteps(ctx, db, DialectPostgres, ScopeTeam, "team_drills_t", steps); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM astonish_schema_upgrades WHERE id = '`+drillsRemovalStep.ID+`'`); n != 1 {
		t.Fatal("step not recorded once")
	}
}
