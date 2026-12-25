package entstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// legacyBotsRemovalStep removes the database structure of the legacy Bot
// implementation. It was never released, but releases up to v3.9.7 created
// its tables behind the bots_ui feature flag. Their indexes on the old bots
// table (bot_owner_id, ...) collide with the index names of the new
// agent_bots table, so Schema.Create fails on such a database until they are
// gone. Everything removed belongs to the legacy Bots only:
//   - the legacy tables in legacyBotTableNames (an explicit list: a future
//     table named bot_* is never dropped by this step);
//   - legacy Bot sessions (purpose bot_home / bot_run, retention bot) with the
//     rows that reference them, and bot_trigger scheduled jobs;
//   - the columns sessions.bot_id, sessions.bot_run_id,
//     sandbox_sessions.bot_home_binding and personal_settings.bot_email.
//
// The new agent_* tables are never touched.
var legacyBotsRemovalStep = upgradeStep{
	ID:     "2026-12-remove-legacy-bots",
	UpTo:   "v3.9.7",
	Scopes: []Scope{ScopeTeam, ScopePersonal},
	Apply:  removeLegacyBots,
}

// legacyBotColumns are the columns the legacy Bots added to shared tables.
var legacyBotColumns = [][2]string{
	{"sessions", "bot_id"},
	{"sessions", "bot_run_id"},
	{"sandbox_sessions", "bot_home_binding"},
	{"personal_settings", "bot_email"},
}

// legacyBotTableNames is every table the legacy Bots created (the Ent
// schemas of ent/{personal,team}/schema/bot*.go up to v3.9.7, plus the
// bot_schema_version table of their hand-written migrator).
var legacyBotTableNames = map[string]bool{
	"bots":                      true,
	"bot_approvals":             true,
	"bot_goals":                 true,
	"bot_intakes":               true,
	"bot_knowledge_extractions": true,
	"bot_knowledge_file_heads":  true,
	"bot_outbox":                true,
	"bot_runs":                  true,
	"bot_schema_version":        true,
	"bot_skill_revisions":       true,
	"bot_skills":                true,
	"bot_task_revisions":        true,
	"bot_tasks":                 true,
	"bot_templates":             true,
	"bot_tracked_items":         true,
	"bot_versions":              true,
}

func isLegacyBotTable(name string) bool { return legacyBotTableNames[strings.ToLower(name)] }

func legacyBotTables(ctx context.Context, tx *sql.Tx, d Dialect) ([]string, error) {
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
		if isLegacyBotTable(n) {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

func removeLegacyBots(ctx context.Context, tx *sql.Tx, d Dialect) (string, error) {
	var done []string
	// 1. The legacy tables first (they may reference sessions), children
	//    before parents: SQLite enforces foreign keys on DROP TABLE;
	//    PostgreSQL drops with CASCADE.
	tables, err := legacyBotTables(ctx, tx, d)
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
			// t comes from the catalog (a legacyBotTableNames entry) and is quoted.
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
			return "", fmt.Errorf("legacy Bot tables reference each other in a cycle: %v", remaining)
		}
	}
	if len(tables) > 0 {
		done = append(done, fmt.Sprintf("%d tables", len(tables)))
	}
	// 2. Legacy Bot sessions and the rows that reference them (events,
	//    diagnostics), while the purpose / retention columns exist.
	hasPurpose, err := upgradeColumnExists(ctx, tx, d, "sessions", "purpose")
	if err != nil {
		return "", err
	}
	hasRetention, err := upgradeColumnExists(ctx, tx, d, "sessions", "retention")
	if err != nil {
		return "", err
	}
	if hasPurpose && hasRetention {
		const legacy = `SELECT id FROM sessions WHERE purpose IN ('bot_home', 'bot_run') OR retention = 'bot'`
		refs, err := upgradeChildRefs(ctx, tx, d, "sessions")
		if err != nil {
			return "", err
		}
		for _, ref := range refs {
			// Table and column names come from the foreign-key catalog, quoted.
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE %s IN (%s)`, // #nosec G701 -- catalog identifiers, quoted
				upgradeQuoteTable(d, ref[0]), quoteIdent(d, ref[1]), legacy)); err != nil {
				return "", fmt.Errorf("delete legacy Bot session rows in %s: %w", ref[0], err)
			}
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE purpose IN ('bot_home', 'bot_run') OR retention = 'bot'`)
		if err != nil {
			return "", fmt.Errorf("delete legacy Bot sessions: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			done = append(done, fmt.Sprintf("%d sessions", n))
		}
	}
	// 3. bot_trigger jobs (the new routine mode is bot_routine).
	if ok, err := upgradeColumnExists(ctx, tx, d, "scheduled_jobs", "mode"); err != nil {
		return "", err
	} else if ok {
		res, err := tx.ExecContext(ctx, `DELETE FROM scheduled_jobs WHERE mode = 'bot_trigger'`)
		if err != nil {
			return "", fmt.Errorf("delete bot_trigger jobs: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			done = append(done, fmt.Sprintf("%d jobs", n))
		}
	}
	// 4. The legacy columns on shared tables.
	for _, tc := range legacyBotColumns {
		ok, err := upgradeColumnExists(ctx, tx, d, tc[0], tc[1])
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s DROP COLUMN %s`, quoteIdent(d, tc[0]), quoteIdent(d, tc[1]))); err != nil {
			return "", fmt.Errorf("drop column %s.%s: %w", tc[0], tc[1], err)
		}
		done = append(done, tc[0]+"."+tc[1])
	}
	return strings.Join(done, ", "), nil
}
