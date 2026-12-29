package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Bots are agent teams: an Orchestrator (the Lead) in the Bot's main
// session plus a team pack. The durable team run lives in an AgentRun keyed
// by the main session id; editable packs live in AgentPacks under the scope
// key "bot:<id>". Personal Bots use the personal store, team Bots the team
// store; there is no fallback between the two.

// BotStatus is the lifecycle status of a Bot.
type BotStatus string

const (
	BotStatusActive  BotStatus = "active"
	BotStatusPaused  BotStatus = "paused"
	BotStatusDeleted BotStatus = "deleted"
)

// BotScope selects the store a Bot lives in.
type BotScope string

const (
	BotScopePersonal BotScope = "personal"
	BotScopeTeam     BotScope = "team"
)

// AgentRunOwnerBot is the owner kind of a Bot team run.
const AgentRunOwnerBot = "bot"

var (
	// ErrBotNotFound is returned when a Bot does not exist in the scope.
	ErrBotNotFound = errors.New("bot: not found")
	// ErrBotConflict is returned on a duplicate name or a stale update.
	ErrBotConflict = errors.New("bot: conflict")
	// ErrBotForbidden is returned when a generic path (the model-facing
	// scheduler tools) tries to change a Bot-owned record.
	ErrBotForbidden = errors.New("this schedule is a Bot routine; manage it from its Bot")
	// ErrAgentRunConflict is returned when a CAS write lost a race.
	ErrAgentRunConflict = errors.New("agent run: revision conflict")
	// ErrAgentRunLeased is returned when another owner holds the lease.
	ErrAgentRunLeased = errors.New("agent run: leased by another driver")
	// ErrAgentRunNotFound is returned when the run does not exist.
	ErrAgentRunNotFound = errors.New("agent run: not found")
)

// BotRecord is a stored Bot.
type BotRecord struct {
	ID          string    `json:"id"`
	OwnerID     string    `json:"ownerId"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	SessionID   string    `json:"sessionId,omitempty"`
	PackID      string    `json:"packId,omitempty"`
	Status      BotStatus `json:"status"`
	Avatar      string    `json:"avatar,omitempty"`
	Pinned      bool      `json:"pinned"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// BotStore persists Bots of one scope.
type BotStore interface {
	// Create inserts b (ID generated when empty). A duplicate name returns
	// ErrBotConflict.
	Create(ctx context.Context, b *BotRecord) (*BotRecord, error)
	// Get returns ErrBotNotFound when absent.
	Get(ctx context.Context, id string) (*BotRecord, error)
	// GetBySession resolves the Bot whose main session is sessionID.
	GetBySession(ctx context.Context, sessionID string) (*BotRecord, error)
	// List lists Bots; ownerID filters when non-empty. Deleted Bots are
	// excluded.
	List(ctx context.Context, ownerID string) ([]*BotRecord, error)
	// Update applies fn when the stored updated_at equals expectUpdatedAt
	// (zero skips the check); a mismatch returns ErrBotConflict.
	Update(ctx context.Context, id string, expectUpdatedAt time.Time, fn func(*BotRecord)) (*BotRecord, error)
	// Delete removes the row.
	Delete(ctx context.Context, id string) error
}

// AgentRunRecord is a stored team run.
type AgentRunRecord struct {
	ID         string            `json:"id"`
	OwnerKind  string            `json:"ownerKind"`
	OwnerID    string            `json:"ownerId"`
	UserID     string            `json:"userId,omitempty"`
	Run        json.RawMessage   `json:"run,omitempty"`
	History    []json.RawMessage `json:"history,omitempty"`
	Rev        int64             `json:"rev"`
	LeaseOwner string            `json:"leaseOwner,omitempty"`
	LeaseUntil *time.Time        `json:"leaseUntil,omitempty"`
	Status     string            `json:"status,omitempty"`
	CreatedAt  time.Time         `json:"createdAt"`
	UpdatedAt  time.Time         `json:"updatedAt"`
}

// AgentRunHistoryLimit bounds the retained run history.
const AgentRunHistoryLimit = 10

// AgentRunStore persists team runs of one scope.
type AgentRunStore interface {
	// Get returns nil, nil when absent.
	Get(ctx context.Context, id string) (*AgentRunRecord, error)
	// Create inserts rec at revision 0.
	Create(ctx context.Context, rec *AgentRunRecord) error
	// CAS writes run, history and status when the revision still equals
	// expectRev and returns the new revision; ErrAgentRunConflict otherwise.
	CAS(ctx context.Context, id string, expectRev int64, rec AgentRunRecord) (int64, error)
	// AcquireLease takes the lease when free, expired or already held by
	// owner; ErrAgentRunLeased otherwise.
	AcquireLease(ctx context.Context, id, owner string, until time.Time) error
	// ReleaseLease clears the lease held by owner.
	ReleaseLease(ctx context.Context, id, owner string) error
	// ListRecoverable lists running runs whose lease is free or expired.
	ListRecoverable(ctx context.Context, now time.Time, limit int) ([]*AgentRunRecord, error)
	// ListByOwner lists the runs of one owner.
	ListByOwner(ctx context.Context, ownerKind, ownerID string) ([]*AgentRunRecord, error)
	// Delete removes the run.
	Delete(ctx context.Context, id string) error
}

// AgentPackStore persists pack YAML per scope key. It implements
// process.PackStore (GetPack / PutPack / ListPacks) structurally.
type AgentPackStore interface {
	GetPack(ctx context.Context, scopeKey, id string) ([]byte, error)
	PutPack(ctx context.Context, scopeKey, id string, yaml []byte, expectDigest string) error
	ListPacks(ctx context.Context, scopeKey string) ([]string, error)
}

// AgentPackDeleter is implemented by pack stores that can remove every pack
// of a scope key (a deleted Bot's team pack). It is optional so test doubles
// of AgentPackStore need not implement it.
//
// Single-pack removal (Process Studio) is process.PackDeleter, which the
// team store implements separately.
type AgentPackDeleter interface {
	DeletePacks(ctx context.Context, scopeKey string) error
}

// AgentTeamDataStore is implemented by personal and team data stores that
// hold Bots. It is optional so test doubles of the data store interfaces
// need not implement it.
type AgentTeamDataStore interface {
	Bots() BotStore
	AgentRuns() AgentRunStore
	AgentPacks() AgentPackStore
}

// AgentTeamStores is the set of stores of one scope.
type AgentTeamStores struct {
	Bots   BotStore
	Runs   AgentRunStore
	Packs  AgentPackStore
	Scope  BotScope
	UserID string
}

// AgentTeamStoresFor returns the stores of ds, or nil when ds holds no
// Bots.
func AgentTeamStoresFor(ds any, scope BotScope) *AgentTeamStores {
	at, ok := ds.(AgentTeamDataStore)
	if !ok || at == nil {
		return nil
	}
	return &AgentTeamStores{Bots: at.Bots(), Runs: at.AgentRuns(), Packs: at.AgentPacks(), Scope: scope}
}

// AgentTeams returns the agent-team stores of one scope from svc, or nil
// when that scope is not available for the request. It never falls back
// from one scope to the other.
func (s *Services) AgentTeams(scope BotScope) *AgentTeamStores {
	if s == nil {
		return nil
	}
	switch scope {
	case BotScopePersonal:
		if s.PersonalBots == nil || s.PersonalAgentRuns == nil || s.PersonalAgentPacks == nil {
			return nil
		}
		return &AgentTeamStores{Bots: s.PersonalBots, Runs: s.PersonalAgentRuns, Packs: s.PersonalAgentPacks, Scope: scope}
	case BotScopeTeam:
		if s.Bots == nil || s.AgentRuns == nil || s.AgentPacks == nil {
			return nil
		}
		return &AgentTeamStores{Bots: s.Bots, Runs: s.AgentRuns, Packs: s.AgentPacks, Scope: scope}
	}
	return nil
}
