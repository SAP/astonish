package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// CodeSessionBinding binds a Code Cloud chat session (by ID) to a
// CodeProject and the environment version it booted from.
type CodeSessionBinding struct {
	ent.Schema
}

func (CodeSessionBinding) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").
			NotEmpty().
			Immutable(),
		field.UUID("project_id", uuid.UUID{}),
		field.Int("env_version").
			Default(0),
		field.Enum("role").
			Values("origin", "project"),
		field.String("user_id").
			Default(""),
		field.Time("created_at").
			Default(time.Now).
			Immutable().
			Annotations(&entsql.Annotation{
				DefaultExprs: map[string]string{
					dialect.Postgres: "now()",
					dialect.SQLite:   "(datetime('now'))",
				},
			}),
	}
}

func (CodeSessionBinding) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("project_id"),
	}
}

func (CodeSessionBinding) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("code_session_bindings"),
	}
}
