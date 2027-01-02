package entstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// drillsRemovalStep removes the data of the discontinued Drill module, which
// was deleted after v3.11.0. Drill data cannot be restored:
//   - the drill_reports table (the team DrillReport Ent entity);
//   - saved drills and drill suites: flows rows with type 'drill' or
//     'drill_suite'. Regular flows (any other type) are kept.
var drillsRemovalStep = upgradeStep{
	ID:     "2027-01-remove-drills",
	UpTo:   "v3.11.0",
	Scopes: []Scope{ScopeTeam, ScopePersonal},
	Apply:  removeDrills,
}

// drillReportsTable is the table the DrillReport Ent schema
// (ent/team/schema/drill_report.go up to v3.11.0) created.
const drillReportsTable = "drill_reports"

func removeDrills(ctx context.Context, tx *sql.Tx, d Dialect) (string, error) {
	var done []string
	// 1. The drill_reports table.
	ok, err := upgradeTableExists(ctx, tx, d, drillReportsTable)
	if err != nil {
		return "", err
	}
	if ok {
		stmt := `DROP TABLE IF EXISTS ` + quoteIdent(d, drillReportsTable) // #nosec G202 -- constant identifier, quoted
		if d == DialectPostgres {
			stmt += ` CASCADE`
		}
		if _, err := tx.ExecContext(ctx, stmt); err != nil { // #nosec G701 -- constant identifier, quoted
			return "", fmt.Errorf("drop %s: %w", drillReportsTable, err)
		}
		done = append(done, "dropped "+drillReportsTable)
	}
	// 2. Saved drills and drill suites stored as flows.
	hasType, err := upgradeColumnExists(ctx, tx, d, "flows", "type")
	if err != nil {
		return "", err
	}
	if hasType {
		res, err := tx.ExecContext(ctx, `DELETE FROM flows WHERE type IN ('drill', 'drill_suite')`)
		if err != nil {
			return "", fmt.Errorf("delete drill flows: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			done = append(done, fmt.Sprintf("deleted %d drill flows", n))
		}
	}
	return strings.Join(done, "; "), nil
}
