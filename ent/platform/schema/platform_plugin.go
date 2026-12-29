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

// PlatformPlugin is a plugin catalog entry synced from a platform marketplace.
type PlatformPlugin struct {
	ent.Schema
}

func (PlatformPlugin) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).
			Default(uuid.New),
		// plugin_key is "name@marketplace".
		field.String("plugin_key").
			NotEmpty(),
		field.String("marketplace").
			NotEmpty(),
		field.String("name").
			NotEmpty(),
		field.String("version").
			Default(""),
		field.String("digest").
			Default(""),
		field.String("pending_digest").
			Default(""),
		field.String("pending_reason").
			Default(""),
		field.String("exec_fingerprint").
			Default(""),
		field.String("pending_exec_fingerprint").
			Default(""),
		field.String("status").
			Default("ok"),
		field.String("status_error").
			Default(""),
		field.String("availability").
			Default("blocked"),
		field.JSON("metadata", map[string]any{}).
			Optional(),
		field.JSON("cached_tools", map[string]any{}).
			Optional(),
		field.String("updated_by").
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

func (PlatformPlugin) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("plugin_key").Unique(),
		index.Fields("marketplace"),
	}
}

func (PlatformPlugin) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("platform_plugins"),
	}
}
