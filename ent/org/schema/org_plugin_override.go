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

// OrgPluginOverride records an org admin's override of a platform plugin
// inside this org (currently: hide it from org members).
type OrgPluginOverride struct {
	ent.Schema
}

func (OrgPluginOverride) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).
			Default(uuid.New),
		field.String("plugin_key").
			NotEmpty(),
		field.Bool("hidden").
			Default(false),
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

func (OrgPluginOverride) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("plugin_key").Unique(),
	}
}

func (OrgPluginOverride) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("org_plugin_overrides"),
	}
}
