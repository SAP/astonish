package schema

import (
	"regexp"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// OrgPluginMarketplace is an Agent Plugins marketplace visible only inside this org.
type OrgPluginMarketplace struct {
	ent.Schema
}

func (OrgPluginMarketplace) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).
			Default(uuid.New),
		field.String("name").
			NotEmpty().
			Match(marketplaceNamePattern),
		field.String("display_name").
			Default(""),
		field.String("repo").
			NotEmpty(),
		field.String("ref").
			Default(""),
		field.String("content_ref").
			Default(""),
		field.String("path").
			Default(""),
		field.Bool("builtin").
			Default(false),
		field.Bool("enabled").
			Default(false),
		field.String("format").
			Default(""),
		field.String("resolved_sha").
			Default(""),
		field.Time("last_sync_at").
			Optional().
			Nillable(),
		field.String("last_error").
			Default(""),
		field.Int("plugin_count").
			Default(0),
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

func (OrgPluginMarketplace) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("name").Unique(),
	}
}

func (OrgPluginMarketplace) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("org_plugin_marketplaces"),
	}
}

// marketplaceNamePattern restricts marketplace names to lowercase slugs.
var marketplaceNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
