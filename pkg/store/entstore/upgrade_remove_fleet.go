package entstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// fleetRemovalStep removes the database structure of the Fleet subsystem,
// which was deleted after v3.11.0. Fleet data cannot be restored:
//   - the Fleet tables in fleetTableNames (an explicit list: a future table
//     named fleet_* is never dropped by this step);
//   - Fleet sessions (a non-empty sessions.fleet_key) with the rows that
//     reference them, and fleet_poll scheduled jobs;
//   - the session_fleet_key index and the columns sessions.fleet_key and
//     sessions.fleet_name.
var fleetRemovalStep = upgradeStep{
	ID:     "2026-12-remove-fleet",
	UpTo:   "v3.11.0",
	Scopes: []Scope{ScopeTeam, ScopePersonal},
	Apply:  removeFleet,
}

// fleetTableNames is every table the Fleet Ent schemas
// (ent/team/schema/fleet_*.go up to v3.11.0) created.
var fleetTableNames = map[string]bool{
	"fleet_mailbox_messages": true,
	"fleet_monitor_state":    true,
	"fleet_plans":            true,
	"fleet_run_states":       true,
	"fleet_setup_drafts":     true,
	"fleet_setup_profiles":   true,
	"fleet_tasks":            true,
	"fleet_templates":        true,
}

// fleetSessionColumns are the columns Fleet added to the sessions table.
var fleetSessionColumns = []string{"fleet_key", "fleet_name"}

// fleetSessionIndex is the Ent-generated index on sessions.fleet_key.
const fleetSessionIndex = "session_fleet_key"

func isFleetTable(name string) bool { return fleetTableNames[strings.ToLower(name)] }

func fleetTables(ctx context.Context, tx *sql.Tx, d Dialect) ([]string, error) {
	q := `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`
	if d == DialectPostgres {
		q = `SELECT tablename FROM pg_tables WHERE schemaname = current_schema() ORDER BY tablename`
	}
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		if isFleetTable(n) {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

func removeFleet(ctx context.Context, tx *sql.Tx, d Dialect) (string, error) {
	var done []string
	// 1. The Fleet tables, children before parents: SQLite enforces foreign
	//    keys on DROP TABLE; PostgreSQL drops with CASCADE.
	tables, err := fleetTables(ctx, tx, d)
	if err != nil {
		return "", err
	}
	remaining := map[string]bool{}
	for _, t := range tables {
		remaining[t] = true
	}
	for len(remaining) > 0 {
		progressed := false
		for _, t := range tables {
			if !remaining[t] {
				continue
			}
			if d == DialectSQLite {
				refs, err := upgradeChildRefs(ctx, tx, d, t)
				if err != nil {
					return "", err
				}
				blocked := false
				for _, ref := range refs {
					if ref[0] != t && remaining[ref[0]] {
						blocked = true
					}
				}
				if blocked {
					continue
				}
			}
			// t comes from the catalog (a fleetTableNames entry) and is quoted.
			stmt := `DROP TABLE IF EXISTS ` + quoteIdent(d, t) // #nosec G202 -- catalog identifier, quoted
			if d == DialectPostgres {
				stmt += ` CASCADE`
			}
			if _, err := tx.ExecContext(ctx, stmt); err != nil { // #nosec G701 -- catalog identifier, quoted
				return "", fmt.Errorf("drop %s: %w", t, err)
			}
			delete(remaining, t)
			progressed = true
		}
		if !progressed {
			return "", fmt.Errorf("fleet tables reference each other in a cycle: %v", remaining)
		}
	}
	if len(tables) > 0 {
		done = append(done, fmt.Sprintf("%d tables", len(tables)))
	}
	// 2. Fleet sessions and the rows that reference them (events,
	//    diagnostics), while the fleet_key column exists.
	hasFleetKey, err := upgradeColumnExists(ctx, tx, d, "sessions", "fleet_key")
	if err != nil {
		return "", err
	}
	if hasFleetKey {
		const fleetSessions = `SELECT id FROM sessions WHERE fleet_key IS NOT NULL AND fleet_key <> ''`
		refs, err := upgradeChildRefs(ctx, tx, d, "sessions")
		if err != nil {
			return "", err
		}
		for _, ref := range refs {
			// Table and column names come from the foreign-key catalog, quoted.
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE %s IN (%s)`, // #nosec G701 -- catalog identifiers, quoted
				upgradeQuoteTable(d, ref[0]), quoteIdent(d, ref[1]), fleetSessions)); err != nil {
				return "", fmt.Errorf("delete Fleet session rows in %s: %w", ref[0], err)
			}
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE fleet_key IS NOT NULL AND fleet_key <> ''`)
		if err != nil {
			return "", fmt.Errorf("delete Fleet sessions: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			done = append(done, fmt.Sprintf("%d sessions", n))
		}
	}
	// 3. fleet_poll jobs.
	if ok, err := upgradeColumnExists(ctx, tx, d, "scheduled_jobs", "mode"); err != nil {
		return "", err
	} else if ok {
		res, err := tx.ExecContext(ctx, `DELETE FROM scheduled_jobs WHERE mode = 'fleet_poll'`)
		if err != nil {
			return "", fmt.Errorf("delete fleet_poll jobs: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			done = append(done, fmt.Sprintf("%d jobs", n))
		}
	}
	// 4. The fleet_key index (SQLite refuses to drop an indexed column),
	//    then the Fleet columns on sessions.
	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+quoteIdent(d, fleetSessionIndex)); err != nil { // #nosec G202 G701 -- constant identifier, quoted
		return "", fmt.Errorf("drop index %s: %w", fleetSessionIndex, err)
	}
	for _, col := range fleetSessionColumns {
		ok, err := upgradeColumnExists(ctx, tx, d, "sessions", col)
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s DROP COLUMN %s`, quoteIdent(d, "sessions"), quoteIdent(d, col))); err != nil {
			return "", fmt.Errorf("drop column sessions.%s: %w", col, err)
		}
		done = append(done, "sessions."+col)
	}
	return strings.Join(done, ", "), nil
}
