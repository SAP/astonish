package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// AgentRun is the durable agent-team run of a main session (a Bot's
// Employee session). rev is the compare-and-set revision; the lease stops
// two API pods driving one run.
type AgentRun struct {
	ent.Schema
}

func (AgentRun) Fields() []ent.Field {
	return []ent.Field{
		// id is the main session id.
		field.String("id").
			NotEmpty().
			Immutable(),
		field.Enum("owner_kind").
			Values("bot").
			Default("bot"),
		field.String("owner_id").
			NotEmpty(),
		field.String("user_id").
			Default(""),
		field.JSON("run", map[string]any{}).
			Optional(),
		field.JSON("history", []map[string]any{}).
			Optional(),
		field.Int64("rev").
			Default(0),
		field.String("lease_owner").
			Default(""),
		field.Time("lease_until").
			Optional().
			Nillable(),
		// status mirrors run.status so the recovery sweep can use an index.
		field.String("status").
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
		field.Time("updated_at").
			Default(time.Now).
			UpdateDefault(time.Now),
	}
}

func (AgentRun) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("owner_kind", "owner_id"),
		index.Fields("status", "lease_until"),
	}
}

func (AgentRun) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("agent_runs"),
	}
}
