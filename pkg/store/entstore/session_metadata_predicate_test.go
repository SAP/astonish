package entstore

import (
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
)

// The metadata compare-and-swap must use the dialect's placeholders: a
// literal "?" is a PostgreSQL syntax error ("at or near AS"), which failed
// session file admission (/workspace) on every Postgres deployment.
func TestSessionMetadataEqualPlaceholders(t *testing.T) {
	md := map[string]any{"a": 1}
	for _, tc := range []struct{ dialect, want string }{
		{dialect.Postgres, "CAST($1 AS jsonb)"},
		{dialect.SQLite, "json_tree(?)"},
	} {
		sel := sql.Dialect(tc.dialect).Select("*").From(sql.Table("sessions"))
		sessionMetadataEqual(md)(sel)
		q, args := sel.Query()
		if !strings.Contains(q, tc.want) {
			t.Fatalf("%s: query %q lacks %q", tc.dialect, q, tc.want)
		}
		if tc.dialect == dialect.Postgres && strings.Contains(q, "?") {
			t.Fatalf("postgres query has a literal placeholder: %q", q)
		}
		if len(args) == 0 || args[0] != `{"a":1}` {
			t.Fatalf("%s: args %v", tc.dialect, args)
		}
	}
}
