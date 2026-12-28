package schema

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// PluginEnablement records that a user enabled (or disabled) an Agent Plugin
// for themselves, plus the values of the plugin's non-secret variables.
//
// As with PersonalSettings, uuid.Nil is the sentinel for the single local
// user in personal-mode SQLite.
type PluginEnablement struct {
	ent.Schema
}

func (PluginEnablement) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).
			Default(uuid.New),
		field.UUID("user_id", uuid.UUID{}).
			Default(func() uuid.UUID { return uuid.Nil }).
			Immutable(),
		// plugin_key is "name@marketplace".
		field.String("plugin_key").
			NotEmpty(),
		// scope is the catalog the plugin comes from: "platform" or "org".
		field.String("scope").
			NotEmpty(),
		field.Bool("enabled").
			Default(true),
		field.JSON("variables", map[string]string{}).
			Optional(),
		// cached_tools holds tool lists of this user's signed-in (OAuth) MCP
		// servers, keyed by the server name the plugin declares. They are
		// discovered with the user's own token and may be personalised, so
		// they are never stored on the shared catalog record. A server's
		// entry is replaced on every sign-in and removed on disconnect.
		field.JSON("cached_tools", map[string]json.RawMessage{}).
			Optional(),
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

func (PluginEnablement) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("user_id", "plugin_key").Unique(),
	}
}

func (PluginEnablement) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("plugin_enablements"),
	}
}
