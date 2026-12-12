package entstore

import (
	"context"
	"database/sql"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "modernc.org/sqlite"
)

func TestBotComputeMetadataSQLiteCAS(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE metadata (data JSON NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	const expected = `{"a":{"x":1,"y":2},"array":["first","second"],"empty":{},"nullable":null}`
	for _, tc := range []struct {
		name, actual string
		matches      bool
	}{
		{"reordered-objects", `{"nullable":null,"empty":{},"array":["first","second"],"a":{"y":2,"x":1}}`, true},
		{"changed-value", `{"a":{"x":9,"y":2},"array":["first","second"],"empty":{},"nullable":null}`, false},
		{"changed-type", `{"a":{"x":"1","y":2},"array":["first","second"],"empty":{},"nullable":null}`, false},
		{"missing-key", `{"a":{"x":1,"y":2},"array":["first","second"],"empty":{}}`, false},
		{"extra-key", `{"a":{"x":1,"y":2},"array":["first","second"],"empty":{},"nullable":null,"extra":true}`, false},
		{"array-order", `{"a":{"x":1,"y":2},"array":["second","first"],"empty":{},"nullable":null}`, false},
		{"container-type", `{"a":{"x":1,"y":2},"array":["first","second"],"empty":[],"nullable":null}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.Exec("DELETE FROM metadata"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("INSERT INTO metadata(data) VALUES (?)", tc.actual); err != nil {
				t.Fatal(err)
			}
			s := entsql.Dialect(dialect.SQLite).Select("COUNT(*)").From(entsql.Table("metadata"))
			s.Where(entsql.P(func(b *entsql.Builder) { appendBotComputeMetadataCAS(b, s, expected) }))
			query, args := s.Query()
			var count int
			if err := db.QueryRowContext(context.Background(), query, args...).Scan(&count); err != nil {
				t.Fatal(err, query)
			}
			if (count == 1) != tc.matches {
				t.Fatalf("CAS matched=%v; want %v", count == 1, tc.matches)
			}
		})
	}
}
