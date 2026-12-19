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

// CodeRecipeRevision holds one revision of a Code Cloud project's
// environment recipe (env.yaml + start script). Recipes live in Astonish,
// never in the project's repository.
type CodeRecipeRevision struct {
	ent.Schema
}

func (CodeRecipeRevision) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).
			Default(uuid.New),
		field.UUID("project_id", uuid.UUID{}),
		field.Int("revision"),
		field.Text("recipe_yaml"),
		field.Text("start_script").
			Optional(),
		field.Enum("source").
			Values("session", "settings", "imported", "detected", "restored").
			Default("settings"),
		field.String("session_id").
			Default(""),
		field.String("author").
			Default(""),
		field.String("note").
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

func (CodeRecipeRevision) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("project_id", "revision").Unique(),
	}
}

func (CodeRecipeRevision) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("code_recipe_revisions"),
	}
}
