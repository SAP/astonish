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

// OrgPluginOAuthClient is the admin-configured OAuth sign-in client for
// one remote MCP server of an org plugin. client_secret is encrypted with
// the org data encryption key.
type OrgPluginOAuthClient struct {
	ent.Schema
}

func (OrgPluginOAuthClient) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).
			Default(uuid.New),
		field.String("plugin_key").
			NotEmpty(),
		field.String("server_name").
			NotEmpty(),
		field.String("mode").
			Default("dynamic"),
		field.String("client_id").
			Default(""),
		field.Bytes("client_secret").
			Optional().
			Sensitive(),
		field.String("authorize_url").
			Default(""),
		field.String("token_url").
			Default(""),
		// registered_redirect_uri is the redirect URI a dynamic registration
		// was made for; a different Studio origin registers again.
		field.String("registered_redirect_uri").
			Default(""),
		field.JSON("scopes", []string{}).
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

func (OrgPluginOAuthClient) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("plugin_key", "server_name").Unique(),
	}
}

func (OrgPluginOAuthClient) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("org_plugin_oauth_clients"),
	}
}
