package entstore

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/SAP/astonish/pkg/version"
)

// Versioned upgrade steps.
//
// Ent's Schema.Create is additive: it creates missing tables, columns and
// indexes but never removes structure an older version left behind. When a
// release must remove or reshape such structure before Schema.Create can
// succeed, it adds an upgrade step here instead of a manual script.
//
// Each scope database (a team or personal SQLite file, or a team_* /
// personal_* PostgreSQL schema) has a ledger table, astonish_schema_upgrades,
// that records the steps applied there and the version that last opened it
// (row "@opened"). Before every Schema.Create the runner applies, in one
// transaction (PostgreSQL: under an advisory lock, so concurrent pods run a
// step once), each registered step for that scope that
//   - is not recorded in the ledger yet, and
//   - targets the version that last opened the database: the step's UpTo is
//     >= that version. A database without a ledger was last opened by
//     upgradeLedgerBaseline or an older release; a version that is not a
//     release (dev builds) always qualifies.
// Steps must be idempotent and detect their own preconditions: a fresh
// database runs them as no-ops and records them.
//
// Adding a step: append an upgradeStep with a stable ID, UpTo set to the last
// release that left the structure behind, the scopes it touches and an Apply
// that works on both dialects; document it in docs/architecture/migrations.md.

const (
	upgradeLedgerTable = "astonish_schema_upgrades"
	// upgradeOpenedID is the ledger row holding the version that last opened
	// the database.
	upgradeOpenedID = "@opened"
	// upgradeLedgerBaseline is the last release without the ledger: a
	// database without one was last opened by it or an older release.
	upgradeLedgerBaseline = "v3.9.7"
)

// upgradeStep is one versioned, idempotent schema upgrade.
type upgradeStep struct {
	// ID is stable forever: it is the ledger key.
	ID string
	// UpTo is the last release whose databases need the step.
	UpTo string
	// Scopes the step applies to.
	Scopes []Scope
	// Apply performs the step inside the runner's transaction and returns a
	// short summary for the log ("" when there was nothing to do).
	Apply func(ctx context.Context, tx *sql.Tx, d Dialect) (string, error)
}

// upgradeSteps is the registry, in application order.
var upgradeSteps = []upgradeStep{legacyBotsRemovalStep, fleetRemovalStep, drillsRemovalStep}

// upgradeVersionFn reports the running version (tests swap it).
var upgradeVersionFn = version.GetVersion

func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	if v != "" && !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	return v
}

// upgradeApplies reports whether a step with upTo applies to a database last
// opened by prev.
func upgradeApplies(prev, upTo string) bool {
	p := normalizeVersion(prev)
	if !semver.IsValid(p) {
		return true // dev or unknown build: rely on the step's own detection
	}
	return semver.Compare(p, normalizeVersion(upTo)) <= 0
}

func upgradePlaceholder(d Dialect, n int) string {
	if d == DialectPostgres {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}

// runUpgrades applies the pending upgrade steps of scope to db (the scope
// database; on PostgreSQL its search_path targets the scope schema) and
// records the running version. label names the database in logs and errors.
func runUpgrades(ctx context.Context, db *sql.DB, d Dialect, scope Scope, label string) error {
	return runUpgradeSteps(ctx, db, d, scope, label, upgradeSteps)
}

func runUpgradeSteps(ctx context.Context, db *sql.DB, d Dialect, scope Scope, label string, steps []upgradeStep) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("schema upgrades for %s: begin: %w", label, err)
	}
	defer func() { _ = tx.Rollback() }()
	if d == DialectPostgres {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext(current_schema() || '/`+upgradeLedgerTable+`'))`); err != nil {
			return fmt.Errorf("schema upgrades for %s: lock: %w", label, err)
		}
	}
	hasLedger, err := upgradeTableExists(ctx, tx, d, upgradeLedgerTable)
	if err != nil {
		return fmt.Errorf("schema upgrades for %s: %w", label, err)
	}
	if !hasLedger {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+upgradeLedgerTable+
			` (id TEXT PRIMARY KEY, version TEXT NOT NULL, applied_at TIMESTAMP NOT NULL)`); err != nil {
			return fmt.Errorf("schema upgrades for %s: create ledger: %w", label, err)
		}
	}
	prev := upgradeLedgerBaseline
	applied := map[string]bool{}
	if hasLedger {
		rows, err := tx.QueryContext(ctx, `SELECT id, version FROM `+upgradeLedgerTable)
		if err != nil {
			return fmt.Errorf("schema upgrades for %s: read ledger: %w", label, err)
		}
		for rows.Next() {
			var id, v string
			if err := rows.Scan(&id, &v); err != nil {
				rows.Close()
				return fmt.Errorf("schema upgrades for %s: read ledger: %w", label, err)
			}
			if id == upgradeOpenedID {
				prev = v
			} else {
				applied[id] = true
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("schema upgrades for %s: read ledger: %w", label, err)
		}
	}
	current := upgradeVersionFn()
	record := func(id string) error {
		_, err := tx.ExecContext(ctx, fmt.Sprintf(
			`INSERT INTO %s (id, version, applied_at) VALUES (%s, %s, %s)
			 ON CONFLICT (id) DO UPDATE SET version = excluded.version, applied_at = excluded.applied_at`,
			upgradeLedgerTable, upgradePlaceholder(d, 1), upgradePlaceholder(d, 2), upgradePlaceholder(d, 3)),
			id, current, time.Now().UTC())
		return err
	}
	for _, step := range steps {
		if applied[step.ID] || !upgradeScopeMatch(step.Scopes, scope) || !upgradeApplies(prev, step.UpTo) {
			continue
		}
		summary, err := step.Apply(ctx, tx, d)
		if err != nil {
			return fmt.Errorf("schema upgrade %s for %s (database last opened by %s): %w", step.ID, label, prev, err)
		}
		if err := record(step.ID); err != nil {
			return fmt.Errorf("schema upgrades for %s: record %s: %w", label, step.ID, err)
		}
		if summary != "" {
			slog.Info("schema upgrade applied", "step", step.ID, "database", label, "from", prev, "to", current, "summary", summary)
		}
	}
	if prev != current || !hasLedger {
		if err := record(upgradeOpenedID); err != nil {
			return fmt.Errorf("schema upgrades for %s: record version: %w", label, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("schema upgrades for %s: commit: %w", label, err)
	}
	return nil
}

func upgradeScopeMatch(scopes []Scope, s Scope) bool {
	for _, x := range scopes {
		if x == s {
			return true
		}
	}
	return false
}

// --- dialect helpers for steps --------------------------------------------

func upgradeTableExists(ctx context.Context, tx *sql.Tx, d Dialect, table string) (bool, error) {
	var ok bool
	var err error
	if d == DialectPostgres {
		err = tx.QueryRowContext(ctx, `SELECT to_regclass(quote_ident(current_schema()) || '.' || quote_ident($1)) IS NOT NULL`, table).Scan(&ok)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`, table).Scan(&ok)
	}
	if err != nil {
		return false, fmt.Errorf("check table %s: %w", table, err)
	}
	return ok, nil
}

func upgradeColumnExists(ctx context.Context, tx *sql.Tx, d Dialect, table, column string) (bool, error) {
	var ok bool
	var err error
	if d == DialectPostgres {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2)`, table, column).Scan(&ok)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pragma_table_info(?) WHERE name = ?)`, table, column).Scan(&ok)
	}
	if err != nil {
		return false, fmt.Errorf("check column %s.%s: %w", table, column, err)
	}
	return ok, nil
}

// upgradeChildRefs lists (table, column) pairs with a foreign key to table.
func upgradeChildRefs(ctx context.Context, tx *sql.Tx, d Dialect, table string) ([][2]string, error) {
	var q string
	var args []any
	if d == DialectPostgres {
		q = `SELECT c.conrelid::regclass::text, a.attname FROM pg_constraint c
			JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
			WHERE c.contype = 'f' AND c.confrelid = to_regclass(quote_ident(current_schema()) || '.' || quote_ident($1))`
		args = []any{table}
	} else {
		q = `SELECT m.name, f."from" FROM sqlite_master m, pragma_foreign_key_list(m.name) f
			WHERE m.type = 'table' AND f."table" = ?`
		args = []any{table}
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("foreign keys to %s: %w", table, err)
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var t, c string
		if err := rows.Scan(&t, &c); err != nil {
			return nil, err
		}
		out = append(out, [2]string{t, c})
	}
	return out, rows.Err()
}

// upgradeQuoteTable quotes a table name for SQL; regclass text from
// PostgreSQL (already quoted and possibly schema-qualified) is kept.
func upgradeQuoteTable(d Dialect, name string) string {
	if d == DialectPostgres && (strings.Contains(name, ".") || strings.HasPrefix(name, `"`)) {
		return name
	}
	return quoteIdent(d, name)
}
