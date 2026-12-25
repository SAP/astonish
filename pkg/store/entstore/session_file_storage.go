package entstore

import (
	"context"
	"encoding/json"
	"maps"

	"entgo.io/ent/dialect/sql"
	personal "github.com/SAP/astonish/ent/personal/session"
	team "github.com/SAP/astonish/ent/team/session"
	"github.com/SAP/astonish/pkg/store"
)

var _ store.SessionFileBindingStore = (*personalSessionStore)(nil)
var _ store.SessionFileBindingStore = (*teamSessionStore)(nil)

func sameSessionFileBinding(a, b *store.FileStorageBinding) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
func readSessionFileBinding(md map[string]any) (*store.FileStorageBinding, error) {
	value, ok := md[store.FileStorageMetadataKey]
	if !ok {
		return nil, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return store.DecodeFileStorageBinding(raw)
}
func projectSessionFileBinding(md map[string]any) *store.FileStorageBinding {
	b, err := readSessionFileBinding(md)
	if err != nil {
		return &store.FileStorageBinding{}
	}
	return b
}

// Compare the full JSON snapshot so concurrent public metadata updates cannot
// erase a freshly admitted binding or restore stale application metadata.
func sessionMetadataEqual(md map[string]any) func(*sql.Selector) {
	return func(s *sql.Selector) {
		if md == nil {
			s.Where(sql.IsNull(s.C("metadata")))
			return
		}
		raw, _ := json.Marshal(md)
		col := s.C("metadata")
		// Arguments go through Builder.Arg so each dialect gets its own
		// placeholder ($n on PostgreSQL; a literal "?" there is a syntax
		// error and broke session file admission on every Postgres
		// deployment).
		if s.Dialect() == "postgres" {
			s.Where(sql.P(func(b *sql.Builder) {
				b.WriteString(col + " = CAST(").Arg(string(raw)).WriteString(" AS jsonb)")
			}))
		} else {
			s.Where(sql.P(func(b *sql.Builder) {
				b.WriteString("NOT EXISTS (SELECT fullkey, type, atom FROM json_tree(" + col + ") EXCEPT SELECT fullkey, type, atom FROM json_tree(").Arg(string(raw)).
					WriteString(")) AND NOT EXISTS (SELECT fullkey, type, atom FROM json_tree(").Arg(string(raw)).
					WriteString(") EXCEPT SELECT fullkey, type, atom FROM json_tree(" + col + "))")
			}))
		}
	}
}
func validateSessionFileOwner(ctx context.Context, id, user string, scope store.FileResourceScope, b store.FileStorageBinding) error {
	if err := b.Validate(); err != nil {
		return store.ErrSessionFileInvalid
	}
	org := store.OrgSlugFromContext(ctx)
	owner := user
	if scope == store.FileResourceTeam {
		owner = store.TeamSlugFromContext(ctx)
	}
	if org == "" || owner == "" || b.OrgID != org || b.ResourceScope != scope || b.OwnerID != owner {
		return store.ErrSessionFileForbidden
	}
	// Released IDs are not rewritten. Legacy adapters retain their original
	// session ID as the lookup key; ResourceID is only the binding identity.
	if b.Adapter == store.SharedFilesV1 && b.ResourceID != id {
		return store.ErrSessionFileForbidden
	}
	return nil
}
func (s *personalSessionStore) GetSessionFileBinding(ctx context.Context, id string) (*store.FileStorageBinding, error) {
	if s.fileScope != nil && s.fileScope.org != nil {
		var binding *store.FileStorageBinding
		err := s.fileScope.withBinding(ctx, id, nil, func(b *store.FileStorageBinding) error { binding = b.Clone(); return nil })
		return binding, err
	}
	row, err := s.client.Session.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	b, err := readSessionFileBinding(row.Metadata)
	if err != nil || b == nil {
		return b, err
	}
	if err = validateSessionFileOwner(ctx, id, uuidPtrToStr(row.UserID), store.FileResourceUser, *b); err != nil {
		return nil, err
	}
	return b, nil
}
func (s *teamSessionStore) GetSessionFileBinding(ctx context.Context, id string) (*store.FileStorageBinding, error) {
	if s.fileScope != nil && s.fileScope.org != nil {
		var binding *store.FileStorageBinding
		err := s.fileScope.withBinding(ctx, id, nil, func(b *store.FileStorageBinding) error { binding = b.Clone(); return nil })
		return binding, err
	}
	row, err := s.client.Session.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	b, err := readSessionFileBinding(row.Metadata)
	if err != nil || b == nil {
		return b, err
	}
	if err = validateSessionFileOwner(ctx, id, uuidPtrToStr(row.UserID), store.FileResourceTeam, *b); err != nil {
		return nil, err
	}
	return b, nil
}
func (s *personalSessionStore) BindSessionFiles(ctx context.Context, id string, b store.FileStorageBinding) (*store.FileStorageBinding, error) {
	for attempt := 0; attempt < 8; attempt++ {
		row, err := s.client.Session.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if err = validateSessionFileOwner(ctx, id, uuidPtrToStr(row.UserID), store.FileResourceUser, b); err != nil {
			return nil, err
		}
		old, err := readSessionFileBinding(row.Metadata)
		if err != nil {
			return nil, err
		}
		if old != nil {
			if *old != b {
				return nil, store.ErrSessionFileConflict
			}
			return old, nil
		}
		md := maps.Clone(row.Metadata)
		if md == nil {
			md = map[string]any{}
		}
		md[store.FileStorageMetadataKey] = b
		n, err := s.client.Session.Update().Where(personal.IDEQ(id), sessionMetadataEqual(row.Metadata)).SetMetadata(md).Save(ctx)
		if err != nil {
			return nil, err
		}
		if n == 1 {
			return b.Clone(), nil
		}
	}
	return nil, store.ErrSessionFileConflict
}
func (s *teamSessionStore) BindSessionFiles(ctx context.Context, id string, b store.FileStorageBinding) (*store.FileStorageBinding, error) {
	for attempt := 0; attempt < 8; attempt++ {
		row, err := s.client.Session.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if err = validateSessionFileOwner(ctx, id, uuidPtrToStr(row.UserID), store.FileResourceTeam, b); err != nil {
			return nil, err
		}
		old, err := readSessionFileBinding(row.Metadata)
		if err != nil {
			return nil, err
		}
		if old != nil {
			if *old != b {
				return nil, store.ErrSessionFileConflict
			}
			return old, nil
		}
		md := maps.Clone(row.Metadata)
		if md == nil {
			md = map[string]any{}
		}
		md[store.FileStorageMetadataKey] = b
		n, err := s.client.Session.Update().Where(team.IDEQ(id), sessionMetadataEqual(row.Metadata)).SetMetadata(md).Save(ctx)
		if err != nil {
			return nil, err
		}
		if n == 1 {
			return b.Clone(), nil
		}
	}
	return nil, store.ErrSessionFileConflict
}
