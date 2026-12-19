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

// CodeEnvVersion holds the schema definition for one proven (or in-flight)
// environment template version of a CodeProject (Env vN).
type CodeEnvVersion struct {
	ent.Schema
}

func (CodeEnvVersion) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).
			Default(uuid.New),
		field.UUID("project_id", uuid.UUID{}),
		field.Int("version"),
		field.String("template_slug").
			Default(""),
		field.String("layer_id").
			Default(""),
		field.JSON("layer_chain", []string{}).
			Optional(),
		field.String("commit_sha").
			Default(""),
		field.String("env_yaml_hash").
			Default(""),
		field.Int("recipe_revision").
			Default(0),
		field.Int64("size_bytes").
			Default(0),
		field.Enum("status").
			Values("building", "proven", "failed", "superseded").
			Default("building"),
		field.String("reason").
			Default(""),
		field.String("lock_hash").
			Default(""),
		field.Text("test_baseline").
			Optional(),
		field.Text("proof_log").
			Optional(),
		field.Time("proven_at").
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

func (CodeEnvVersion) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("project_id", "version").Unique(),
	}
}

func (CodeEnvVersion) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("code_env_versions"),
	}
}
