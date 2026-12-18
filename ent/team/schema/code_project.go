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

// CodeProject holds the schema definition for a Code Cloud project: a
// GitHub repository published from a session plus its environment versions.
type CodeProject struct {
	ent.Schema
}

func (CodeProject) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).
			Default(uuid.New),
		field.String("slug").
			NotEmpty(),
		field.String("name").
			Default(""),
		field.String("repo_owner").
			Default(""),
		field.String("repo_name").
			Default(""),
		field.String("repo_url").
			Default(""),
		field.String("clone_url").
			Default(""),
		field.String("default_branch").
			Default("main"),
		field.Bool("private").
			Default(false),
		field.Int("current_env").
			Default(0),
		field.JSON("publish_state", map[string]any{}).
			Optional(),
		field.JSON("setup_state", map[string]any{}).
			Optional(),
		field.JSON("resources", map[string]any{}).
			Optional(),
		// recipe_revision is the current environment recipe revision
		// (code_recipe_revisions); 0 = none yet.
		field.Int("recipe_revision").
			Default(0),
		// secret_requirements declares the credentials sessions of this
		// project need (no values).
		field.JSON("secret_requirements", []map[string]any{}).
			Optional(),
		field.Enum("status").
			Values("publishing", "ready", "failed", "awaiting_merge").
			Default("publishing"),
		field.Enum("source").
			Values("publish", "import").
			Default("publish"),
		field.String("remote_sha").
			Default(""),
		field.Time("checked_at").
			Optional().
			Nillable(),
		field.String("origin_session_id").
			Optional(),
		field.String("created_by").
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
			UpdateDefault(time.Now).
			Annotations(&entsql.Annotation{
				DefaultExprs: map[string]string{
					dialect.Postgres: "now()",
					dialect.SQLite:   "(datetime('now'))",
				},
			}),
	}
}

func (CodeProject) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("slug").Unique(),
		index.Fields("repo_owner", "repo_name").Unique(),
	}
}

func (CodeProject) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("code_projects"),
	}
}
