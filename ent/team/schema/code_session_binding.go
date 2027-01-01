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
			Values("origin", "project", "agent"),
		field.String("user_id").
			Default(""),
		// parent_session_id is set for hidden process role (agent)
		// sessions: the session the user opened.
		field.String("parent_session_id").
			Default(""),
		// branch is the branch the session was created on when it is not
		// the project's default branch (Continue in Cloud); empty means the
		// default branch. A startup retry checks it out again.
		field.String("branch").
			Default(""),
		// process holds the session's process run record (current run,
		// history, feature folder). process_rev is the compare-and-set
		// revision; the lease stops two API pods driving one run.
		field.JSON("process", map[string]any{}).
			Optional(),
		field.Int64("process_rev").
			Default(0),
		field.String("process_lease_owner").
			Default(""),
		field.Time("process_lease_until").
			Optional().
			Nillable(),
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
		index.Fields("parent_session_id"),
	}
}

func (CodeSessionBinding) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("code_session_bindings"),
	}
}
