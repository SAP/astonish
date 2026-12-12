package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/store"
)

// BotHomeScope is server-derived authorization scope, not user-selected storage.
// Personal mode leaves OrgID and TeamID empty; platform mode supplies both.
type BotHomeScope struct {
	OrgID  string `json:"org_id,omitempty"`
	TeamID string `json:"team_id,omitempty"`
	UserID string `json:"user_id"`
	BotID  string `json:"bot_id"`
}

func (s BotHomeScope) Validate() error {
	if s.UserID == "" || s.BotID == "" || (s.OrgID == "") != (s.TeamID == "") {
		return errors.New("sandbox: incomplete bot home scope")
	}
	for _, v := range []string{s.OrgID, s.TeamID, s.UserID, s.BotID} {
		if strings.TrimSpace(v) != v || strings.ContainsAny(v, "\x00\r\n") {
			return errors.New("sandbox: invalid bot home scope")
		}
	}
	return nil
}

// Key is a collision-resistant, path-safe identity with unambiguous field boundaries.
func (s BotHomeScope) Key() string {
	raw, _ := json.Marshal(s)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// BotHomeBinding is an opaque backend-issued reference. It is not a host path,
// mount destination, or authorization grant. Callers must authorize Scope first.
type BotHomeBinding struct {
	Scope   BotHomeScope `json:"scope"`
	Backend BackendKind  `json:"backend"`
	Ref     string       `json:"ref"`
}

func (b *BotHomeBinding) Validate() error {
	if b == nil {
		return nil
	}
	if err := b.Scope.Validate(); err != nil {
		return err
	}
	if b.Backend == "" || b.Ref == "" {
		return errors.New("sandbox: incomplete bot home binding")
	}
	return nil
}
func (b *BotHomeBinding) Clone() *BotHomeBinding {
	if b == nil {
		return nil
	}
	c := *b
	return &c
}
func (b *BotHomeBinding) Equal(other *BotHomeBinding) bool {
	if b == nil || other == nil {
		return b == other
	}
	return *b == *other
}

type botHomeCleanupScopeKey struct{}
type botHomeCleanupScope struct {
	binding BotHomeBinding
	scope   store.BotScope
}

// WithBotHomeCleanupScope projects service-authorized SQL ownership for exact
// retirement only. Tenant metadata on a personal Home is not team ownership.
func WithBotHomeCleanupScope(ctx context.Context, binding *BotHomeBinding, scope store.BotScope) (context.Context, error) {
	if binding == nil || binding.Validate() != nil || (scope != store.BotScopePersonal && scope != store.BotScopeTeam) || (scope == store.BotScopeTeam && binding.Scope.TeamID == "") {
		return nil, store.ErrBotConflict
	}
	return context.WithValue(ctx, botHomeCleanupScopeKey{}, botHomeCleanupScope{*binding, scope}), nil
}

// BotHomeCleanupScopeFromContext rejects projections for another generation or
// owner. Absence does not assert ownership; trusted callers may use their binding.
func BotHomeCleanupScopeFromContext(ctx context.Context, binding *BotHomeBinding) (store.BotScope, bool, error) {
	value, ok := ctx.Value(botHomeCleanupScopeKey{}).(botHomeCleanupScope)
	if !ok {
		return "", false, nil
	}
	if binding == nil || value.binding != *binding {
		return "", true, store.ErrBotConflict
	}
	return value.scope, true, nil
}

// BotHomeBackend is optional. Ensure is idempotent and never adopts storage with
// conflicting ownership. DestroySession must not delete the independent home.
// Purging a home is deliberately not part of run/session cleanup.
// BotHomeRecoveryBackend checks an exact registered binding without allocating
// replacement storage or starting compute. Ensure remains explicit provisioning.
type BotHomeRecoveryBackend interface {
	RecoverBotHome(context.Context, *BotHomeBinding) error
}

// BotHomeSourceRestoreBackend reserves a fresh generation of the exact source
// canonical session before any allocation, without adopting source storage.
type BotHomeSourceRestoreBackend interface {
	CreateBotHomeRestoreTargetFromSourceJournaled(context.Context, *BotHomeBinding, func(*BotHomeBinding) error) (*BotHomeBinding, error)
}

// BotHomeOwnedSessionBackend provisions managed storage using the just-authorized
// Bot ownership, independently of its tenant locator. It is optional; callers
// must not fall back to inferred ownership when this capability fails.
type BotHomeOwnedSessionBackend interface {
	EnsureBotHomeOwnedSession(context.Context, BotHomeScope, store.BotScope, string) (*BotHomeBinding, error)
}

// BotHomeSessionBackend binds a newly provisioned Home to its durable session identity.
type BotHomeSessionBackend interface {
	EnsureBotHomeSession(context.Context, BotHomeScope, string) (*BotHomeBinding, error)
}

type BotHomeBackend interface {
	EnsureBotHome(context.Context, BotHomeScope) (*BotHomeBinding, error)
}

// BotHomeArtifactBackend is optional and independent of provisioning. It reads
// only normalized home-relative regular files, never host paths or run storage.
// Callers must authorize the exact binding first; implementations must bound reads.
type BotHomeArtifactBackend interface {
	ReadBotHomeArtifact(context.Context, *BotHomeBinding, string, int64) ([]byte, error)
}

// BotHomeDeleteBackend is an internal storage capability, not authorization.
// Trusted retention must authorize before calling it. Attached homes are retained.
type BotHomeDeleteBackend interface {
	DeleteBotHome(context.Context, *BotHomeBinding) error
}

// BotHomeSessionCleanupBackend is optional and privileged. The caller must first
// reserve deletion after worker shutdown. Implementations reconcile only exact
// binding-owned sessions, fail closed on unknown attachments, and invoke the
// authorization callback again under lifecycle locks before each destruction.
// This does not change the non-forcing DeleteBotHome contract.
type BotHomeSessionCleanupBackend interface {
	ReconcileBotHomeSessions(context.Context, *BotHomeBinding, func(context.Context) error) error
}

// BotHomeFilesBackend is additive: ordinary Home files and trusted immutable
// content are separate physical roots. Read/list must never provision storage.
// Implementations confine descriptor walks and join owned streams on Close.
type BotHomeFilesBackend interface {
	ListBotHomeFiles(context.Context, *BotHomeBinding, string, string, int) (*store.BotFilePage, error)
	StatBotHomeFile(context.Context, *BotHomeBinding, string) (*store.BotFileEntry, error)
	OpenBotHomeFile(context.Context, *BotHomeBinding, string, store.BotFileRange) (*store.BotFileStream, error)
	WriteBotHomeFile(context.Context, *BotHomeBinding, store.BotFileWrite) (*store.BotFileEntry, error)
	PutBotContent(context.Context, *BotHomeBinding, store.BotContentKind, int64, io.Reader, int64, func(func() error) error) (*store.BotContentRef, error)
	OpenBotContent(context.Context, *BotHomeBinding, store.BotContentRef, store.BotFileRange) (*store.BotFileStream, error)
	PublishBotArtifactSnapshot(context.Context, *BotHomeBinding, string, string, func(func() error) error) (*store.BotContentRef, error)
}

// BotHomeContentGCReport mirrors the conservative staging report for the private
// content-v1 namespace. It carries only counts: no paths, names or reference
// material leave the scoped Home.
type BotHomeContentGCReport struct {
	Referenced      int `json:"referenced"`
	Young           int `json:"young"`
	InFlight        int `json:"in_flight"`
	OldUnclassified int `json:"old_unclassified"`
	Removed         int `json:"removed"`
}

// BotHomeContentGCBackend is optional and internal. It reclaims only old,
// unreachable immutable content objects inside an already authorized retained
// Home; it is never a general delete capability and is never reachable from a
// model tool. The caller supplies the verified reference closure, the age cutoff
// and the transaction-local commit barrier. Implementations must validate the
// complete namespace before removing anything and must invoke barrier exactly
// once, between validation and deletion, so an enclosing SQL transaction can
// still abort the sweep.
type BotHomeContentGCBackend interface {
	CollectBotHomeContentOrphans(ctx context.Context, binding *BotHomeBinding, referenced map[string]struct{}, cutoff time.Time, barrier func(func() error) error) (*BotHomeContentGCReport, error)
}

const MaxBotHomeArtifactBytes int64 = 16 << 20

// BotHomeContentPrefix is the private, server-selected namespace for immutable
// content objects inside a retained Home. Names within it are generated only by
// the compiled writers, so maintenance reclamation can validate them exactly.
const BotHomeContentPrefix = "content-v1/"

// botHomeContentKinds are the immutable object kinds the compiled writers may
// place in the private content namespace.
var botHomeContentKinds = map[string]bool{
	"document": true, "memory": true, "task": true, "skill": true,
	"evidence": true, "checkpoint": true, "artifact": true,
}

// ValidateBotHomeContentObjectName recognizes exactly one server-generated
// immutable object name, "<kind>-<revision>-<32 lowercase hex>", and returns its
// kind. Maintenance reclamation uses it to fail closed on any foreign layout
// before removing a single object.
func ValidateBotHomeContentObjectName(name string) (string, bool) {
	parts := strings.SplitN(name, "-", 3)
	if len(parts) != 3 {
		return "", false
	}
	kind, revision, id := parts[0], parts[1], parts[2]
	if !botHomeContentKinds[kind] {
		return "", false
	}
	n, err := strconv.ParseInt(revision, 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != revision {
		return "", false
	}
	if len(id) != 32 {
		return "", false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", false
		}
	}
	return kind, true
}

// BotHomeContentGCReferenceKeys validates and normalizes a reference closure for
// maintenance reclamation. Every key must be an exact server-generated object
// in the private content namespace; anything foreign fails closed before any
// transport request is built. The result is sorted so both ends of the compiled
// protocol agree on one deterministic request.
func BotHomeContentGCReferenceKeys(referenced map[string]struct{}) ([]string, error) {
	keys := make([]string, 0, len(referenced))
	for key := range referenced {
		name, ok := strings.CutPrefix(key, BotHomeContentPrefix)
		if !ok {
			return nil, errors.New("sandbox: foreign content reference")
		}
		if _, valid := ValidateBotHomeContentObjectName(name); !valid {
			return nil, errors.New("sandbox: foreign content reference")
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, nil
}

// BotHomeContentGCReferenceBatches frames a complete sorted closure below the
// helper's 64 KiB input limit. The begin and complete frames carry no names;
// every name is sent exactly once in an ordered batch frame.
func BotHomeContentGCReferenceBatches(keys []string) ([][]string, error) {
	const maxFrame = 60 << 10
	batches := make([][]string, 0, 1)
	for _, key := range keys {
		if _, err := BotHomeContentGCReferenceKeys(map[string]struct{}{key: {}}); err != nil {
			return nil, err
		}
		if len(batches) == 0 {
			batches = append(batches, nil)
		}
		candidate := append(append([]string(nil), batches[len(batches)-1]...), key)
		raw, err := json.Marshal(struct {
			Op         string   `json:"op"`
			Referenced []string `json:"referenced"`
		}{"gc_content_batch", candidate})
		if err != nil || len(raw)+1 > maxFrame {
			if len(batches[len(batches)-1]) == 0 {
				return nil, errors.New("sandbox: oversized content reference")
			}
			batches = append(batches, []string{key})
			continue
		}
		batches[len(batches)-1] = candidate
	}
	return batches, nil
}

// ValidateBotHomeArtifactPath rejects aliases as well as traversal, so metadata
// has one canonical, platform-independent relative path.
func ValidateBotHomeArtifactPath(p string) error {
	if p == "" || p == "." || path.IsAbs(p) || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsAny(p, "\\\x00\r\n") {
		return errors.New("sandbox: invalid bot home artifact path")
	}
	return nil
}

var ErrBotHomeUnsupported = errors.New("sandbox: durable bot homes unsupported")

// BotHomePool binds an immutable home before the first prepare starts.
type BotHomePool interface {
	SetBotHome(string, *BotHomeBinding) error
}

func BindBotHome(pool ToolNodePool, sessionID string, binding *BotHomeBinding) error {
	if binding == nil {
		return nil
	}
	if err := binding.Validate(); err != nil {
		return err
	}
	p, ok := pool.(BotHomePool)
	if !ok {
		return ErrBotHomeUnsupported
	}
	return p.SetBotHome(sessionID, binding)
}
