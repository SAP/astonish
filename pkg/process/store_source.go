package process

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"

	"gopkg.in/yaml.v3"
)

// PackStore persists pack YAML per scope (a user or team).
type PackStore interface {
	// GetPack returns the stored YAML, or an error wrapping ErrUnknownPack.
	GetPack(ctx context.Context, scopeKey, id string) ([]byte, error)
	// PutPack stores yaml when the stored digest equals expectDigest (an
	// empty expectDigest means the pack must not exist yet). A mismatch
	// returns an error wrapping ErrPackConflict.
	PutPack(ctx context.Context, scopeKey, id string, yaml []byte, expectDigest string) error
	// ListPacks lists the stored pack ids of a scope.
	ListPacks(ctx context.Context, scopeKey string) ([]string, error)
}

// PackDeleter is implemented by pack stores that can remove one pack.
type PackDeleter interface {
	// DeletePack removes the pack when its stored digest is expectDigest:
	// ErrUnknownPack when it does not exist, ErrPackConflict when it changed.
	DeletePack(ctx context.Context, scopeKey, id, expectDigest string) error
}

// ErrPackConflict is returned when a pack changed since it was read.
var ErrPackConflict = errors.New("process: pack changed concurrently")

// StoreSource serves the packs stored for one scope. Chain it in front of
// BuiltinSource so a stored pack shadows a built-in pack of the same id.
type StoreSource struct {
	Store    PackStore
	ScopeKey string
}

// Pack parses the stored pack id.
func (s StoreSource) Pack(ctx context.Context, id string) (*Pack, error) {
	if s.Store == nil {
		return nil, fmt.Errorf("%w %q", ErrUnknownPack, id)
	}
	data, err := s.Store.GetPack(ctx, s.ScopeKey, id)
	if err != nil {
		return nil, err
	}
	p, err := ParsePack(data)
	if err != nil {
		return nil, err
	}
	if p.ID != id {
		return nil, fmt.Errorf("process pack %s: stored under id %q", p.ID, id)
	}
	return p, nil
}

// List lists the scope's stored packs.
func (s StoreSource) List(ctx context.Context) ([]PackInfo, error) {
	if s.Store == nil {
		return nil, nil
	}
	ids, err := s.Store.ListPacks(ctx, s.ScopeKey)
	if err != nil {
		return nil, err
	}
	var out []PackInfo
	for _, id := range ids {
		p, err := s.Pack(ctx, id)
		if err != nil {
			// One stored pack that no longer parses (a stricter validator,
			// a hand-edited row) must not hide every other pack.
			slog.Warn("process: skipping a stored pack that does not load", "scope", s.ScopeKey, "id", id, "error", err)
			continue
		}
		out = append(out, InfoOf(p))
	}
	return out, nil
}

// PackYAML encodes a pack as YAML.
func PackYAML(p *Pack) ([]byte, error) {
	return yaml.Marshal(p)
}

// SavePack validates p and stores it with a digest CAS.
func SavePack(ctx context.Context, store PackStore, scopeKey string, p *Pack, expectDigest string) error {
	data, err := PackYAML(p)
	if err != nil {
		return fmt.Errorf("process pack %s: %w", p.ID, err)
	}
	parsed, err := ParsePack(data)
	if err != nil {
		return err
	}
	return store.PutPack(ctx, scopeKey, parsed.ID, data, expectDigest)
}

// StoredDigest is the CAS digest of stored pack YAML: the pack digest when
// it parses, else a hash of the bytes.
func StoredDigest(data []byte) string {
	if p, err := ParsePack(data); err == nil {
		return p.Digest()
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:12]
}

// MemPackStore is an in-memory PackStore.
type MemPackStore struct {
	mu    sync.Mutex
	packs map[string]map[string][]byte
}

// NewMemPackStore returns an empty in-memory store.
func NewMemPackStore() *MemPackStore { return &MemPackStore{} }

// GetPack implements PackStore.
func (m *MemPackStore) GetPack(_ context.Context, scopeKey, id string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.packs[scopeKey][id]
	if !ok {
		return nil, fmt.Errorf("%w %q", ErrUnknownPack, id)
	}
	return append([]byte(nil), data...), nil
}

// PutPack implements PackStore.
func (m *MemPackStore) PutPack(_ context.Context, scopeKey, id string, data []byte, expectDigest string) error {
	p, err := ParsePack(data)
	if err != nil {
		return err
	}
	if p.ID != id {
		return fmt.Errorf("process pack %s: cannot store under id %q", p.ID, id)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.packs[scopeKey][id]
	switch {
	case !ok && expectDigest != "":
		return fmt.Errorf("%w: pack %q does not exist", ErrPackConflict, id)
	case ok && expectDigest == "":
		return fmt.Errorf("%w: pack %q already exists", ErrPackConflict, id)
	case ok && StoredDigest(cur) != expectDigest:
		return fmt.Errorf("%w: pack %q digest is %s", ErrPackConflict, id, StoredDigest(cur))
	}
	if m.packs == nil {
		m.packs = map[string]map[string][]byte{}
	}
	if m.packs[scopeKey] == nil {
		m.packs[scopeKey] = map[string][]byte{}
	}
	m.packs[scopeKey][id] = append([]byte(nil), data...)
	return nil
}

// ListPacks implements PackStore.
func (m *MemPackStore) ListPacks(_ context.Context, scopeKey string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ids []string
	for id := range m.packs[scopeKey] {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

// DeletePack implements PackDeleter.
func (m *MemPackStore) DeletePack(_ context.Context, scopeKey, id, expectDigest string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.packs[scopeKey][id]
	if !ok {
		return fmt.Errorf("%w %q", ErrUnknownPack, id)
	}
	if StoredDigest(cur) != expectDigest {
		return fmt.Errorf("%w: pack %q digest is %s", ErrPackConflict, id, StoredDigest(cur))
	}
	delete(m.packs[scopeKey], id)
	return nil
}
