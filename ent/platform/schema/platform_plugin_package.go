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

// PlatformPluginPackage stores a content-addressed plugin package for platform plugins.
type PlatformPluginPackage struct {
	ent.Schema
}

func (PlatformPluginPackage) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).
			Default(uuid.New),
		// digest is "sha256:<hex>" of the deterministic package tar.gz.
		field.String("digest").
			NotEmpty().
			Immutable(),
		field.Int("size").
			Default(0),
		field.Bytes("data"),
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

func (PlatformPluginPackage) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("digest").Unique(),
	}
}

func (PlatformPluginPackage) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("platform_plugin_packages"),
	}
}
