package entstore

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	teament "github.com/SAP/astonish/ent/team"
	teamagentpack "github.com/SAP/astonish/ent/team/agentpack"
	teamagentrun "github.com/SAP/astonish/ent/team/agentrun"
	teambot "github.com/SAP/astonish/ent/team/bot"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// teamBotStore implements store.BotStore on the team DB.
type teamBotStore struct{ client *teament.Client }

// teamAgentRunStore implements store.AgentRunStore on the team DB.
type teamAgentRunStore struct{ client *teament.Client }

// teamAgentPackStore implements store.AgentPackStore on the team DB.
type teamAgentPackStore struct{ client *teament.Client }

var (
	_ store.BotStore       = (*teamBotStore)(nil)
	_ store.AgentRunStore  = (*teamAgentRunStore)(nil)
	_ store.AgentPackStore = (*teamAgentPackStore)(nil)
	_ process.PackStore    = (*teamAgentPackStore)(nil)
)

func teamBotToRecord(row *teament.Bot) *store.BotRecord {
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

func (s *teamBotStore) Create(ctx context.Context, b *store.BotRecord) (*store.BotRecord, error) {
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
		SetStatus(teambot.Status(status)).
		SetAvatar(b.Avatar).
		SetPinned(b.Pinned).
		SetUpdatedAt(nextUpdatedAt(time.Time{})).
		Save(ctx)
	if teament.IsConstraintError(err) {
		return nil, fmt.Errorf("%w: a bot named %q already exists", store.ErrBotConflict, b.Name)
	}
	if err != nil {
		return nil, err
	}
	return teamBotToRecord(row), nil
}

func teamBotUUID(id string) (uuid.UUID, error) {
	u, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: invalid id %q", store.ErrBotNotFound, id)
	}
	return u, nil
}

func (s *teamBotStore) Get(ctx context.Context, id string) (*store.BotRecord, error) {
	u, err := teamBotUUID(id)
	if err != nil {
		return nil, err
	}
	row, err := s.client.Bot.Get(ctx, u)
	if teament.IsNotFound(err) {
		return nil, store.ErrBotNotFound
	}
	if err != nil {
		return nil, err
	}
	return teamBotToRecord(row), nil
}

func (s *teamBotStore) GetBySession(ctx context.Context, sessionID string) (*store.BotRecord, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, store.ErrBotNotFound
	}
	row, err := s.client.Bot.Query().
		Where(teambot.SessionIDEQ(sessionID), teambot.StatusNEQ(teambot.StatusDeleted)).
		First(ctx)
	if teament.IsNotFound(err) {
		return nil, store.ErrBotNotFound
	}
	if err != nil {
		return nil, err
	}
	return teamBotToRecord(row), nil
}

func (s *teamBotStore) List(ctx context.Context, ownerID string) ([]*store.BotRecord, error) {
	q := s.client.Bot.Query().Where(teambot.StatusNEQ(teambot.StatusDeleted))
	if ownerID != "" {
		q = q.Where(teambot.OwnerIDEQ(ownerID))
	}
	rows, err := q.Order(teament.Desc(teambot.FieldPinned), teament.Asc(teambot.FieldName)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.BotRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, teamBotToRecord(row))
	}
	return out, nil
}

func (s *teamBotStore) Update(ctx context.Context, id string, expectUpdatedAt time.Time, fn func(*store.BotRecord)) (*store.BotRecord, error) {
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
	u, _ := teamBotUUID(id)
	n, err := s.client.Bot.Update().
		Where(teambot.IDEQ(u), teambot.UpdatedAtEQ(cur.UpdatedAt)).
		SetName(strings.TrimSpace(next.Name)).
		SetDescription(next.Description).
		SetSessionID(next.SessionID).
		SetPackID(next.PackID).
		SetStatus(teambot.Status(next.Status)).
		SetAvatar(next.Avatar).
		SetPinned(next.Pinned).
		SetUpdatedAt(nextUpdatedAt(cur.UpdatedAt)).
		Save(ctx)
	if teament.IsConstraintError(err) {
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

func (s *teamBotStore) Delete(ctx context.Context, id string) error {
	u, err := teamBotUUID(id)
	if err != nil {
		return err
	}
	err = s.client.Bot.DeleteOneID(u).Exec(ctx)
	if teament.IsNotFound(err) {
		return store.ErrBotNotFound
	}
	return err
}

func teamAgentRunToRecord(row *teament.AgentRun) (*store.AgentRunRecord, error) {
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

func (s *teamAgentRunStore) Get(ctx context.Context, id string) (*store.AgentRunRecord, error) {
	if strings.TrimSpace(id) == "" {
		return nil, nil
	}
	row, err := s.client.AgentRun.Get(ctx, id)
	if teament.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return teamAgentRunToRecord(row)
}

func (s *teamAgentRunStore) Create(ctx context.Context, rec *store.AgentRunRecord) error {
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
		SetOwnerKind(teamagentrun.OwnerKind(kind)).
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
	if teament.IsConstraintError(err) {
		return store.ErrAgentRunConflict
	}
	return err
}

func (s *teamAgentRunStore) CAS(ctx context.Context, id string, expectRev int64, rec store.AgentRunRecord) (int64, error) {
	run, hist, status, err := agentRunEncode(rec)
	if err != nil {
		return 0, err
	}
	u := s.client.AgentRun.Update().
		Where(teamagentrun.IDEQ(id), teamagentrun.RevEQ(expectRev)).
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

func (s *teamAgentRunStore) AcquireLease(ctx context.Context, id, owner string, until time.Time) error {
	if owner == "" {
		return fmt.Errorf("agent run lease requires an owner")
	}
	n, err := s.client.AgentRun.Update().
		Where(
			teamagentrun.IDEQ(id),
			teamagentrun.Or(
				teamagentrun.LeaseOwnerEQ(""),
				teamagentrun.LeaseOwnerEQ(owner),
				teamagentrun.LeaseUntilIsNil(),
				teamagentrun.LeaseUntilLT(time.Now()),
			),
		).
		SetLeaseOwner(owner).
		SetLeaseUntil(until).
		Save(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		if _, gerr := s.client.AgentRun.Get(ctx, id); teament.IsNotFound(gerr) {
			return store.ErrAgentRunNotFound
		}
		return store.ErrAgentRunLeased
	}
	return nil
}

func (s *teamAgentRunStore) ReleaseLease(ctx context.Context, id, owner string) error {
	_, err := s.client.AgentRun.Update().
		Where(teamagentrun.IDEQ(id), teamagentrun.LeaseOwnerEQ(owner)).
		SetLeaseOwner("").
		ClearLeaseUntil().
		Save(ctx)
	return err
}

func (s *teamAgentRunStore) ListRecoverable(ctx context.Context, now time.Time, limit int) ([]*store.AgentRunRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.client.AgentRun.Query().
		Where(
			teamagentrun.StatusEQ(string(process.RunRunning)),
			teamagentrun.Or(
				teamagentrun.LeaseOwnerEQ(""),
				teamagentrun.LeaseUntilIsNil(),
				teamagentrun.LeaseUntilLT(now),
			),
		).
		Order(teament.Asc(teamagentrun.FieldLeaseUntil)).
		Limit(limit).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return teamAgentRunRecords(rows)
}

func (s *teamAgentRunStore) ListByOwner(ctx context.Context, ownerKind, ownerID string) ([]*store.AgentRunRecord, error) {
	rows, err := s.client.AgentRun.Query().
		Where(teamagentrun.OwnerKindEQ(teamagentrun.OwnerKind(ownerKind)), teamagentrun.OwnerIDEQ(ownerID)).
		Order(teament.Asc(teamagentrun.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return teamAgentRunRecords(rows)
}

func teamAgentRunRecords(rows []*teament.AgentRun) ([]*store.AgentRunRecord, error) {
	out := make([]*store.AgentRunRecord, 0, len(rows))
	for _, row := range rows {
		rec, err := teamAgentRunToRecord(row)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

func (s *teamAgentRunStore) Delete(ctx context.Context, id string) error {
	err := s.client.AgentRun.DeleteOneID(id).Exec(ctx)
	if teament.IsNotFound(err) {
		return nil
	}
	return err
}

func (s *teamAgentPackStore) GetPack(ctx context.Context, scopeKey, id string) ([]byte, error) {
	row, err := s.client.AgentPack.Query().
		Where(teamagentpack.ScopeKeyEQ(scopeKey), teamagentpack.PackIDEQ(id)).
		Only(ctx)
	if teament.IsNotFound(err) {
		return nil, fmt.Errorf("%w %q", process.ErrUnknownPack, id)
	}
	if err != nil {
		return nil, err
	}
	return []byte(row.Yaml), nil
}

func (s *teamAgentPackStore) PutPack(ctx context.Context, scopeKey, id string, data []byte, expectDigest string) error {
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
		if teament.IsConstraintError(err) {
			return fmt.Errorf("%w: pack %q already exists", process.ErrPackConflict, id)
		}
		return err
	}
	n, err := s.client.AgentPack.Update().
		Where(teamagentpack.ScopeKeyEQ(scopeKey), teamagentpack.PackIDEQ(id), teamagentpack.DigestEQ(expectDigest)).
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

func (s *teamAgentPackStore) ListPacks(ctx context.Context, scopeKey string) ([]string, error) {
	ids, err := s.client.AgentPack.Query().
		Where(teamagentpack.ScopeKeyEQ(scopeKey)).
		Select(teamagentpack.FieldPackID).
		Strings(ctx)
	if err != nil {
		return nil, err
	}
	sort.Strings(ids)
	return ids, nil
}

// DeletePacks removes every pack of scopeKey (a deleted Bot's team pack).
func (s *teamAgentPackStore) DeletePacks(ctx context.Context, scopeKey string) error {
	_, err := s.client.AgentPack.Delete().Where(teamagentpack.ScopeKeyEQ(scopeKey)).Exec(ctx)
	return err
}

// DeletePack removes one pack of scopeKey when its digest is expectDigest.
func (s *teamAgentPackStore) DeletePack(ctx context.Context, scopeKey, id, expectDigest string) error {
	n, err := s.client.AgentPack.Delete().
		Where(teamagentpack.ScopeKeyEQ(scopeKey), teamagentpack.PackIDEQ(id), teamagentpack.DigestEQ(expectDigest)).
		Exec(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	exists, err := s.client.AgentPack.Query().Where(teamagentpack.ScopeKeyEQ(scopeKey), teamagentpack.PackIDEQ(id)).Exist(ctx)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%w: pack %q changed", process.ErrPackConflict, id)
	}
	return fmt.Errorf("%w %q", process.ErrUnknownPack, id)
}
