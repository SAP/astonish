package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// AgentPack stores an editable process pack (team definition) for one
// scope key such as "bot:<id>". digest is the compare-and-set token.
type AgentPack struct {
	ent.Schema
}

func (AgentPack) Fields() []ent.Field {
	return []ent.Field{
		field.String("scope_key").
			NotEmpty(),
		field.String("pack_id").
			NotEmpty(),
		field.Text("yaml"),
		field.String("digest").
			Default(""),
		field.String("updated_by").
			Default(""),
		field.Time("updated_at").
			Default(time.Now).
			UpdateDefault(time.Now),
	}
}

func (AgentPack) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("scope_key", "pack_id").Unique(),
	}
}

func (AgentPack) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Table("agent_packs"),
	}
}
