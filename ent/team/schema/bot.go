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

// Bot is an agent team: an Orchestrator (the Employee) in its main session
// plus a team pack that grows from the conversation. The team run itself
// lives in AgentRun, keyed by the main session id.
type Bot struct {
	ent.Schema
}

func (Bot) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).
			Default(uuid.New),
		field.String("owner_id").
			NotEmpty(),
		field.String("name").
			NotEmpty(),
		field.String("description").
			Default(""),
		// session_id is the Bot's main chat session (the Employee).
		field.String("session_id").
			Default(""),
		field.String("pack_id").
			Default(""),
		field.Enum("status").
			Values("active", "paused", "deleted").
			Default("active"),
		field.String("avatar").
			Default(""),
		field.Bool("pinned").
			Default(false),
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

func (Bot) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("name").Unique(),
		index.Fields("owner_id"),
		index.Fields("session_id"),
	}
}

func (Bot) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("agent_bots"),
	}
}
