package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// BotHomeSessionPreparer resumes only an already registered normal session.
// Callers must authorize the scoped Bot and call before opening a SQL transaction.
type BotHomeSessionPreparer interface {
	PrepareBotHomeSession(context.Context, *BotHomeBinding, string) error
}

// BotHomeSessionBinder is a trusted composition seam. Binding is metadata-only;
// file access lazily acquires this session's ordinary compute. It is not authority.
type BotHomeSessionBinder interface {
	BindBotHomeSession(*BotHomeBinding, string) error
}

// BotExecutorCommit enters the durable SQL submission fence. Backends acquire
// their canonical lifecycle lock BEFORE invoking it. Errors are ambiguous and
// must never trigger a generic create/recovery fallback.
type BotExecutorCommit = func(func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error)

type BotRunExecutorBackend interface {
	PrepareBotRunExecutor(context.Context, store.BotExecutorReservation, BotExecutorCommit) (*store.BotExecutorIdentity, error)
	RevokeBotRunExecutor(context.Context, store.BotExecutorIdentity) error
	VerifyBotRunExecutor(context.Context, store.BotExecutorIdentity) error
}

// Readiness must check the immutable resource, never recreate it by session name.
type BotRunExecutorReadinessBackend interface {
	WaitBotRunExecutorReady(context.Context, store.BotExecutorIdentity) error
}

type BotRunExecutorPool interface {
	BindBotRunExecutor(string, store.BotExecutorReservation, BotExecutorCommit) error
	ReleaseBotRunExecutor(store.BotExecutorIdentity) error
}

// BotRunExecutorDiscarder disposes exact local metadata only after durable SQL
// withdrawal. It never grants physical destruction authority.
type BotRunExecutorDiscarder interface {
	DiscardBotRunExecutor(store.BotExecutorReservation) error
}

type botExecutorSpecKey struct{}

// WithBotExecutorSessionSpec carries an authorized initial launch recipe only.
// It cannot grant admission: Prepare still has to enter the SQL commit callback.
func WithBotExecutorSessionSpec(ctx context.Context, spec SessionSpec) context.Context {
	return context.WithValue(ctx, botExecutorSpecKey{}, spec)
}
func BotExecutorSessionSpec(ctx context.Context) (SessionSpec, bool) {
	s, ok := ctx.Value(botExecutorSpecKey{}).(SessionSpec)
	return s, ok
}

func BotExecutorHome(r store.BotExecutorReservation) (*BotHomeBinding, error) {
	h := &BotHomeBinding{Backend: BackendKind(r.Home.Backend), Ref: r.Home.StorageKey, Scope: BotHomeScope{OrgID: r.HomeScope.OrgID, TeamID: r.HomeScope.TeamID, UserID: r.HomeScope.UserID, BotID: r.HomeScope.BotID}}
	if r.Generation == uuid.Nil || r.BotID == uuid.Nil || r.RunID == uuid.Nil || r.Fence < 1 || r.WorkerID == "" || r.CanonicalSessionID == "" || r.HomeScope.BotID != r.BotID.String() {
		return nil, fmt.Errorf("sandbox: incomplete executor reservation")
	}
	if err := h.Validate(); err != nil {
		return nil, err
	}
	return h, nil
}

// These labels are stamped from server-owned SQL records, after caller labels.
func BotExecutorLabels(r store.BotExecutorReservation) map[string]string {
	raw, _ := json.Marshal(r)
	return map[string]string{
		"astonish.io/bot-executor-generation":  r.Generation.String(),
		"astonish.io/bot-executor-fence":       strconv.FormatInt(r.Fence, 10),
		"astonish.io/bot-executor-reservation": fmt.Sprintf("%x", sha256.Sum256(raw)),
	}
}
