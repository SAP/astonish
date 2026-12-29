package entstore

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	personalent "github.com/SAP/astonish/ent/personal"
	personalagentpack "github.com/SAP/astonish/ent/personal/agentpack"
	personalagentrun "github.com/SAP/astonish/ent/personal/agentrun"
	personalbot "github.com/SAP/astonish/ent/personal/bot"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// personalBotStore implements store.BotStore on the personal DB.
type personalBotStore struct{ client *personalent.Client }

// personalAgentRunStore implements store.AgentRunStore on the personal DB.
type personalAgentRunStore struct{ client *personalent.Client }

// personalAgentPackStore implements store.AgentPackStore on the personal DB.
type personalAgentPackStore struct{ client *personalent.Client }

var (
	_ store.BotStore       = (*personalBotStore)(nil)
	_ store.AgentRunStore  = (*personalAgentRunStore)(nil)
	_ store.AgentPackStore = (*personalAgentPackStore)(nil)
	_ process.PackStore    = (*personalAgentPackStore)(nil)
)

func personalBotToRecord(row *personalent.Bot) *store.BotRecord {
	return &store.BotRecord{
		ID:          row.ID.String(),
		OwnerID:     row.OwnerID,
		Name:        row.Name,
		Description: row.Description,
		SessionID:   row.SessionID,
		PackID:      row.PackID,
		Status:      store.BotStatus(row.Status),
		Avatar:      row.Avatar,
		Pinned:      row.Pinned,
		CreatedAt:   row.CreatedAt,
		UpdatedAt:   row.UpdatedAt,
	}
}

func (s *personalBotStore) Create(ctx context.Context, b *store.BotRecord) (*store.BotRecord, error) {
	if b == nil || strings.TrimSpace(b.Name) == "" || strings.TrimSpace(b.OwnerID) == "" {
		return nil, fmt.Errorf("bot: name and owner are required")
	}
	id := uuid.New()
	if b.ID != "" {
		parsed, err := uuid.Parse(b.ID)
		if err != nil {
			return nil, fmt.Errorf("bot: invalid id %q", b.ID)
		}
		id = parsed
	}
	status := b.Status
	if status == "" {
		status = store.BotStatusActive
	}
	row, err := s.client.Bot.Create().
		SetID(id).
		SetOwnerID(b.OwnerID).
		SetName(strings.TrimSpace(b.Name)).
		SetDescription(b.Description).
		SetSessionID(b.SessionID).
		SetPackID(b.PackID).
		SetStatus(personalbot.Status(status)).
		SetAvatar(b.Avatar).
		SetPinned(b.Pinned).
		SetUpdatedAt(nextUpdatedAt(time.Time{})).
		Save(ctx)
	if personalent.IsConstraintError(err) {
		return nil, fmt.Errorf("%w: a bot named %q already exists", store.ErrBotConflict, b.Name)
	}
	if err != nil {
		return nil, err
	}
	return personalBotToRecord(row), nil
}

func personalBotUUID(id string) (uuid.UUID, error) {
	u, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: invalid id %q", store.ErrBotNotFound, id)
	}
	return u, nil
}

func (s *personalBotStore) Get(ctx context.Context, id string) (*store.BotRecord, error) {
	u, err := personalBotUUID(id)
	if err != nil {
		return nil, err
	}
	row, err := s.client.Bot.Get(ctx, u)
	if personalent.IsNotFound(err) {
		return nil, store.ErrBotNotFound
	}
	if err != nil {
		return nil, err
	}
	return personalBotToRecord(row), nil
}

func (s *personalBotStore) GetBySession(ctx context.Context, sessionID string) (*store.BotRecord, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, store.ErrBotNotFound
	}
	row, err := s.client.Bot.Query().
		Where(personalbot.SessionIDEQ(sessionID), personalbot.StatusNEQ(personalbot.StatusDeleted)).
		First(ctx)
	if personalent.IsNotFound(err) {
		return nil, store.ErrBotNotFound
	}
	if err != nil {
		return nil, err
	}
	return personalBotToRecord(row), nil
}

func (s *personalBotStore) List(ctx context.Context, ownerID string) ([]*store.BotRecord, error) {
	q := s.client.Bot.Query().Where(personalbot.StatusNEQ(personalbot.StatusDeleted))
	if ownerID != "" {
		q = q.Where(personalbot.OwnerIDEQ(ownerID))
	}
	rows, err := q.Order(personalent.Desc(personalbot.FieldPinned), personalent.Asc(personalbot.FieldName)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.BotRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, personalBotToRecord(row))
	}
	return out, nil
}

func (s *personalBotStore) Update(ctx context.Context, id string, expectUpdatedAt time.Time, fn func(*store.BotRecord)) (*store.BotRecord, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !expectUpdatedAt.IsZero() && !cur.UpdatedAt.Equal(expectUpdatedAt) {
		return nil, store.ErrBotConflict
	}
	next := *cur
	if fn != nil {
		fn(&next)
	}
	if strings.TrimSpace(next.Name) == "" {
		return nil, fmt.Errorf("bot: name is required")
	}
	if next.Status == "" {
		next.Status = store.BotStatusActive
	}
	u, _ := personalBotUUID(id)
	n, err := s.client.Bot.Update().
		Where(personalbot.IDEQ(u), personalbot.UpdatedAtEQ(cur.UpdatedAt)).
		SetName(strings.TrimSpace(next.Name)).
		SetDescription(next.Description).
		SetSessionID(next.SessionID).
		SetPackID(next.PackID).
		SetStatus(personalbot.Status(next.Status)).
		SetAvatar(next.Avatar).
		SetPinned(next.Pinned).
		SetUpdatedAt(nextUpdatedAt(cur.UpdatedAt)).
		Save(ctx)
	if personalent.IsConstraintError(err) {
		return nil, fmt.Errorf("%w: a bot named %q already exists", store.ErrBotConflict, next.Name)
	}
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, store.ErrBotConflict
	}
	return s.Get(ctx, id)
}

func (s *personalBotStore) Delete(ctx context.Context, id string) error {
	u, err := personalBotUUID(id)
	if err != nil {
		return err
	}
	err = s.client.Bot.DeleteOneID(u).Exec(ctx)
	if personalent.IsNotFound(err) {
		return store.ErrBotNotFound
	}
	return err
}

func personalAgentRunToRecord(row *personalent.AgentRun) (*store.AgentRunRecord, error) {
	rec := &store.AgentRunRecord{
		ID:         row.ID,
		OwnerKind:  string(row.OwnerKind),
		OwnerID:    row.OwnerID,
		UserID:     row.UserID,
		Rev:        row.Rev,
		LeaseOwner: row.LeaseOwner,
		LeaseUntil: row.LeaseUntil,
		Status:     row.Status,
		CreatedAt:  row.CreatedAt,
		UpdatedAt:  row.UpdatedAt,
	}
	var err error
	if rec.Run, rec.History, err = agentRunDecode(row.Run, row.History); err != nil {
		return nil, err
	}
	return rec, nil
}

func (s *personalAgentRunStore) Get(ctx context.Context, id string) (*store.AgentRunRecord, error) {
	if strings.TrimSpace(id) == "" {
		return nil, nil
	}
	row, err := s.client.AgentRun.Get(ctx, id)
	if personalent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return personalAgentRunToRecord(row)
}

func (s *personalAgentRunStore) Create(ctx context.Context, rec *store.AgentRunRecord) error {
	if rec == nil || strings.TrimSpace(rec.ID) == "" || strings.TrimSpace(rec.OwnerID) == "" {
		return fmt.Errorf("agent run: id and owner are required")
	}
	run, hist, status, err := agentRunEncode(*rec)
	if err != nil {
		return err
	}
	kind := rec.OwnerKind
	if kind == "" {
		kind = store.AgentRunOwnerBot
	}
	c := s.client.AgentRun.Create().
		SetID(rec.ID).
		SetOwnerKind(personalagentrun.OwnerKind(kind)).
		SetOwnerID(rec.OwnerID).
		SetUserID(rec.UserID).
		SetStatus(status)
	if run != nil {
		c = c.SetRun(run)
	}
	if hist != nil {
		c = c.SetHistory(hist)
	}
	err = c.Exec(ctx)
	if personalent.IsConstraintError(err) {
		return store.ErrAgentRunConflict
	}
	return err
}

func (s *personalAgentRunStore) CAS(ctx context.Context, id string, expectRev int64, rec store.AgentRunRecord) (int64, error) {
	run, hist, status, err := agentRunEncode(rec)
	if err != nil {
		return 0, err
	}
	u := s.client.AgentRun.Update().
		Where(personalagentrun.IDEQ(id), personalagentrun.RevEQ(expectRev)).
		SetRev(expectRev + 1).
		SetStatus(status)
	if run != nil {
		u = u.SetRun(run)
	} else {
		u = u.ClearRun()
	}
	if hist != nil {
		u = u.SetHistory(hist)
	} else {
		u = u.ClearHistory()
	}
	n, err := u.Save(ctx)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, store.ErrAgentRunConflict
	}
	return expectRev + 1, nil
}

func (s *personalAgentRunStore) AcquireLease(ctx context.Context, id, owner string, until time.Time) error {
	if owner == "" {
		return fmt.Errorf("agent run lease requires an owner")
	}
	n, err := s.client.AgentRun.Update().
		Where(
			personalagentrun.IDEQ(id),
			personalagentrun.Or(
				personalagentrun.LeaseOwnerEQ(""),
				personalagentrun.LeaseOwnerEQ(owner),
				personalagentrun.LeaseUntilIsNil(),
				personalagentrun.LeaseUntilLT(time.Now()),
			),
		).
		SetLeaseOwner(owner).
		SetLeaseUntil(until).
		Save(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		if _, gerr := s.client.AgentRun.Get(ctx, id); personalent.IsNotFound(gerr) {
			return store.ErrAgentRunNotFound
		}
		return store.ErrAgentRunLeased
	}
	return nil
}

func (s *personalAgentRunStore) ReleaseLease(ctx context.Context, id, owner string) error {
	_, err := s.client.AgentRun.Update().
		Where(personalagentrun.IDEQ(id), personalagentrun.LeaseOwnerEQ(owner)).
		SetLeaseOwner("").
		ClearLeaseUntil().
		Save(ctx)
	return err
}

func (s *personalAgentRunStore) ListRecoverable(ctx context.Context, now time.Time, limit int) ([]*store.AgentRunRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.client.AgentRun.Query().
		Where(
			personalagentrun.StatusEQ(string(process.RunRunning)),
			personalagentrun.Or(
				personalagentrun.LeaseOwnerEQ(""),
				personalagentrun.LeaseUntilIsNil(),
				personalagentrun.LeaseUntilLT(now),
			),
		).
		Order(personalent.Asc(personalagentrun.FieldLeaseUntil)).
		Limit(limit).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return personalAgentRunRecords(rows)
}

func (s *personalAgentRunStore) ListByOwner(ctx context.Context, ownerKind, ownerID string) ([]*store.AgentRunRecord, error) {
	rows, err := s.client.AgentRun.Query().
		Where(personalagentrun.OwnerKindEQ(personalagentrun.OwnerKind(ownerKind)), personalagentrun.OwnerIDEQ(ownerID)).
		Order(personalent.Asc(personalagentrun.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return personalAgentRunRecords(rows)
}

func personalAgentRunRecords(rows []*personalent.AgentRun) ([]*store.AgentRunRecord, error) {
	out := make([]*store.AgentRunRecord, 0, len(rows))
	for _, row := range rows {
		rec, err := personalAgentRunToRecord(row)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

func (s *personalAgentRunStore) Delete(ctx context.Context, id string) error {
	err := s.client.AgentRun.DeleteOneID(id).Exec(ctx)
	if personalent.IsNotFound(err) {
		return nil
	}
	return err
}

func (s *personalAgentPackStore) GetPack(ctx context.Context, scopeKey, id string) ([]byte, error) {
	row, err := s.client.AgentPack.Query().
		Where(personalagentpack.ScopeKeyEQ(scopeKey), personalagentpack.PackIDEQ(id)).
		Only(ctx)
	if personalent.IsNotFound(err) {
		return nil, fmt.Errorf("%w %q", process.ErrUnknownPack, id)
	}
	if err != nil {
		return nil, err
	}
	return []byte(row.Yaml), nil
}

func (s *personalAgentPackStore) PutPack(ctx context.Context, scopeKey, id string, data []byte, expectDigest string) error {
	if err := agentPackValidate(id, data); err != nil {
		return err
	}
	digest := process.StoredDigest(data)
	by := store.UserIDFromContext(ctx)
	if expectDigest == "" {
		err := s.client.AgentPack.Create().
			SetScopeKey(scopeKey).
			SetPackID(id).
			SetYaml(string(data)).
			SetDigest(digest).
			SetUpdatedBy(by).
			Exec(ctx)
		if personalent.IsConstraintError(err) {
			return fmt.Errorf("%w: pack %q already exists", process.ErrPackConflict, id)
		}
		return err
	}
	n, err := s.client.AgentPack.Update().
		Where(personalagentpack.ScopeKeyEQ(scopeKey), personalagentpack.PackIDEQ(id), personalagentpack.DigestEQ(expectDigest)).
		SetYaml(string(data)).
		SetDigest(digest).
		SetUpdatedBy(by).
		Save(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: pack %q changed", process.ErrPackConflict, id)
	}
	return nil
}

func (s *personalAgentPackStore) ListPacks(ctx context.Context, scopeKey string) ([]string, error) {
	ids, err := s.client.AgentPack.Query().
		Where(personalagentpack.ScopeKeyEQ(scopeKey)).
		Select(personalagentpack.FieldPackID).
		Strings(ctx)
	if err != nil {
		return nil, err
	}
	sort.Strings(ids)
	return ids, nil
}

// DeletePacks removes every pack of scopeKey (a deleted Bot's team pack).
func (s *personalAgentPackStore) DeletePacks(ctx context.Context, scopeKey string) error {
	_, err := s.client.AgentPack.Delete().Where(personalagentpack.ScopeKeyEQ(scopeKey)).Exec(ctx)
	return err
}
