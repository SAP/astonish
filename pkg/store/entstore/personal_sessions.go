package entstore

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"strings"
	"sync"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/google/uuid"

	personalent "github.com/SAP/astonish/ent/personal"
	"github.com/SAP/astonish/ent/personal/cachediagnostic"
	"github.com/SAP/astonish/ent/personal/predicate"
	"github.com/SAP/astonish/ent/personal/session"
	"github.com/SAP/astonish/ent/personal/sessionevent"
	"github.com/SAP/astonish/pkg/store"

	adksession "google.golang.org/adk/session"
)

// personalSessionStore implements store.SessionStore for personal scope.
type personalSessionStore struct {
	client             *personalent.Client
	content            *botContentCodec
	fileScope          *sessionFileScope
	redactFn           func(string) string
	cacheDiagnosticsMu sync.Mutex
}

var _ store.SessionStore = (*personalSessionStore)(nil)
var _ store.SessionIDEnumerator = (*personalSessionStore)(nil)
var _ store.BoundedTranscriptReader = (*personalSessionStore)(nil)

func (ss *personalSessionStore) ReadTranscriptPage(ctx context.Context, appName, userID, id string, q store.TranscriptPageRequest) (*store.TranscriptPage, error) {
	if q.Validate() != nil || id == "" {
		return nil, store.ErrBotInvalid
	}
	owner, err := ss.client.Session.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if extractAppName(owner.Metadata) != appName || uuidPtrToStr(owner.UserID) != userID {
		return nil, store.ErrBotForbidden
	}
	through := int64(0)
	if q.Through != nil {
		through = *q.Through
	} else {
		latest, err := ss.client.SessionEvent.Query().Where(sessionevent.SessionIDEQ(id)).Order(sessionevent.ByID(sql.OrderDesc())).Select(sessionevent.FieldID).Limit(1).All(ctx)
		if err != nil {
			return nil, err
		}
		if len(latest) > 0 {
			through = int64(latest[0].ID)
		}
	}
	query := ss.client.SessionEvent.Query().Where(sessionevent.SessionIDEQ(id), sessionevent.IDGT(int(q.After)), sessionevent.IDLTE(int(through)))
	if q.Direction == store.TranscriptDescending {
		query.Order(sessionevent.ByID(sql.OrderDesc()))
	} else {
		query.Order(sessionevent.ByID())
	}
	rows, err := query.Limit(q.Limit + 1).All(ctx)
	if err != nil {
		return nil, err
	}
	selected := make([]boundedStoredTranscriptEvent, 0, len(rows))
	for _, row := range rows {
		selected = append(selected, boundedStoredTranscriptEvent{int64(row.ID), row.EventData})
	}
	return decodeBoundedTranscriptPage(ctx, q, through, selected, func(ctx context.Context, data map[string]any) (*adksession.Event, error) {
		return ss.decodeStoredEvent(ctx, id, data)
	})
}

type boundedStoredTranscriptEvent struct {
	cursor int64
	data   map[string]any
}

// The sentinel is never decoded. Stored JSON is checked before hydration; a
// decoded body is checked again so unknown storage expansion cannot exceed budget.
func decodeBoundedTranscriptPage(ctx context.Context, q store.TranscriptPageRequest, through int64, rows []boundedStoredTranscriptEvent, decode func(context.Context, map[string]any) (*adksession.Event, error)) (*store.TranscriptPage, error) {
	out := &store.TranscriptPage{Through: through, Next: q.After, HasMore: len(rows) > q.Limit}
	if q.Direction == store.TranscriptDescending {
		out.Next = through + 1
	}
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
	}
	used := 0
	for _, row := range rows {
		raw, err := json.Marshal(row.data)
		if err != nil {
			return nil, err
		}
		if len(raw) > q.MaxBytes-used {
			out.ByteLimitReached = true
			out.HasMore = true
			break
		}
		e, err := decode(ctx, row.data)
		if err != nil {
			return nil, err
		}
		raw, err = json.Marshal(e)
		if err != nil {
			return nil, err
		}
		if len(raw) > q.MaxBytes-used {
			out.ByteLimitReached = true
			out.HasMore = true
			break
		}
		used += len(raw)
		out.Events = append(out.Events, store.BotTranscriptEvent{Cursor: row.cursor, Event: e})
		out.Next = row.cursor
	}
	if q.Direction == store.TranscriptDescending {
		for a, b := 0, len(out.Events)-1; a < b; a, b = a+1, b-1 {
			out.Events[a], out.Events[b] = out.Events[b], out.Events[a]
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// personalSession implements adksession.Session interface
// ---------------------------------------------------------------------------

type personalSession struct {
	id        string
	appName   string
	userID    string
	mu        sync.RWMutex
	state     map[string]any
	events    []*adksession.Event
	updatedAt time.Time
}

func (s *personalSession) ID() string      { return s.id }
func (s *personalSession) AppName() string { return s.appName }
func (s *personalSession) UserID() string  { return s.userID }
func (s *personalSession) State() adksession.State {
	return &personalSessionState{mu: &s.mu, state: s.state}
}
func (s *personalSession) Events() adksession.Events {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return personalSessionEvents(s.events)
}
func (s *personalSession) LastUpdateTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.updatedAt
}

// personalSessionState implements adksession.State.
type personalSessionState struct {
	mu    *sync.RWMutex
	state map[string]any
}

func (ss *personalSessionState) Get(key string) (any, error) {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	val, ok := ss.state[key]
	if !ok {
		return nil, adksession.ErrStateKeyNotExist
	}
	return val, nil
}

func (ss *personalSessionState) Set(key string, value any) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.state[key] = value
	return nil
}

func (ss *personalSessionState) All() iter.Seq2[string, any] {
	ss.mu.RLock()
	stateCopy := maps.Clone(ss.state)
	ss.mu.RUnlock()
	return func(yield func(string, any) bool) {
		for k, v := range stateCopy {
			if !yield(k, v) {
				return
			}
		}
	}
}

// personalSessionEvents implements adksession.Events.
type personalSessionEvents []*adksession.Event

func (e personalSessionEvents) All() iter.Seq[*adksession.Event] {
	return func(yield func(*adksession.Event) bool) {
		for _, ev := range e {
			if !yield(ev) {
				return
			}
		}
	}
}
func (e personalSessionEvents) Len() int { return len(e) }
func (e personalSessionEvents) At(i int) *adksession.Event {
	if i >= 0 && i < len(e) {
		return e[i]
	}
	return nil
}

// ---------------------------------------------------------------------------
// ADK session.Service methods
// ---------------------------------------------------------------------------

func (ss *personalSessionStore) Create(ctx context.Context, req *adksession.CreateRequest) (*adksession.CreateResponse, error) {
	id := req.SessionID
	if id == "" {
		id = uuid.NewString()
	}

	// Initialize state from request.
	if _, reserved := req.State[store.FileStorageMetadataKey]; reserved {
		return nil, store.ErrBotForbidden
	}
	state := req.State
	if state == nil {
		state = make(map[string]any)
	}

	// Extract parent_id from state (mirrors FileStore behavior).
	// Sub-agents pass "_astonish_parent_id" in state to link child sessions.
	var parentID *string
	if pid, ok := state["_astonish_parent_id"].(string); ok && pid != "" {
		parentID = &pid
		delete(state, "_astonish_parent_id")
	}

	meta := map[string]interface{}{
		"app_name": req.AppName,
	}
	if len(state) > 0 {
		meta["state"] = state
	}

	var parent *personalent.Session
	if parentID != nil {
		var err error
		parent, err = ss.client.Session.Get(ctx, *parentID)
		if err != nil {
			return nil, err
		}
		if _, err := ss.sessionContentBinding(ctx, *parentID); err != nil {
			return nil, err
		}
		if parent.BotID != nil {
			if req.UserID != "" && req.UserID != uuidPtrToStr(parent.UserID) {
				return nil, store.ErrBotForbidden
			}
			delete(meta, "state")
			initial := &adksession.Event{ID: "initial-state", Actions: adksession.EventActions{StateDelta: state}}
			data, err := ss.contentCodec().encodeSessionEvent(ctx, *parent.BotID, id, initial)
			if err != nil {
				return nil, err
			}
			meta["bot_initial_state"] = data
		}
	}

	var userID *uuid.UUID
	if req.UserID != "" {
		uid, err := uuid.Parse(req.UserID)
		if err == nil {
			userID = &uid
		}
	}

	now := time.Now().UTC()
	create := ss.client.Session.Create().
		SetID(id).
		SetNillableUserID(userID).
		SetNillableParentID(parentID).
		SetMetadata(meta).
		SetCreatedAt(now).
		SetUpdatedAt(now)

	if parent != nil && parent.BotID != nil {
		create.SetNillableBotID(parent.BotID).SetNillableBotRunID(parent.BotRunID).SetPurpose(parent.Purpose).SetRetention(parent.Retention).SetNillableUserID(parent.UserID)
	}
	_, err := create.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}

	sess := &personalSession{
		id:        id,
		appName:   req.AppName,
		userID:    req.UserID,
		state:     state,
		updatedAt: now,
	}
	return &adksession.CreateResponse{Session: sess}, nil
}

func (ss *personalSessionStore) Get(ctx context.Context, req *adksession.GetRequest) (*adksession.GetResponse, error) {
	ent, err := ss.client.Session.Get(ctx, req.SessionID)
	if err != nil {
		if personalent.IsNotFound(err) {
			return nil, fmt.Errorf("session not found: %s", req.SessionID)
		}
		return nil, fmt.Errorf("get session: %w", err)
	}

	// Load the same ordered event history as ordinary Chat. Apply requested
	// history filters only after state replay, so persisted state and pending
	// tool-call/answer correlation do not depend on an arbitrary row window.
	events, err := ss.client.SessionEvent.Query().
		Where(sessionevent.SessionIDEQ(req.SessionID)).
		Order(sessionevent.ByID()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load session events: %w", err)
	}

	adkEvents := make([]*adksession.Event, 0, len(events))
	for _, ev := range events {
		adkEv, err := ss.decodeStoredEvent(ctx, ev.SessionID, ev.EventData)
		if err != nil {
			botID, bindingErr := ss.sessionContentBinding(ctx, ev.SessionID)
			if bindingErr != nil {
				return nil, bindingErr
			}
			if botID != nil {
				return nil, err
			}
			continue
		}
		adkEvents = append(adkEvents, adkEv)
	}

	// Rebuild state from metadata + replaying state deltas.
	state := extractState(ent.Metadata)
	if _, err := ss.sessionContentBinding(ctx, ent.ID); err != nil {
		return nil, err
	}
	if ent.BotID != nil {
		state = make(map[string]any)
		if raw, exists := ent.Metadata["bot_initial_state"]; exists {
			data, ok := raw.(map[string]any)
			if !ok {
				return nil, store.ErrBotInvalid
			}
			initial, err := ss.contentCodec().decodeSessionEvent(ctx, *ent.BotID, ent.ID, data)
			if err != nil {
				return nil, err
			}
			maps.Copy(state, initial.Actions.StateDelta)
		}
	}
	if state == nil {
		state = make(map[string]any)
	}
	for _, ev := range adkEvents {
		if ev.Actions.StateDelta != nil {
			maps.Copy(state, ev.Actions.StateDelta)
		}
	}

	// Apply filters.
	filtered := adkEvents
	if req.NumRecentEvents > 0 {
		start := max(len(filtered)-req.NumRecentEvents, 0)
		filtered = filtered[start:]
	}
	if !req.After.IsZero() && len(filtered) > 0 {
		for i, ev := range filtered {
			if !ev.Timestamp.Before(req.After) {
				filtered = filtered[i:]
				break
			}
		}
	}

	sess := &personalSession{
		id:        ent.ID,
		appName:   extractAppName(ent.Metadata),
		userID:    uuidPtrToStr(ent.UserID),
		state:     state,
		events:    filtered,
		updatedAt: ent.UpdatedAt,
	}
	return &adksession.GetResponse{Session: sess}, nil
}

func (ss *personalSessionStore) List(ctx context.Context, req *adksession.ListRequest) (*adksession.ListResponse, error) {
	query := ss.client.Session.Query().
		Where(session.ParentIDIsNil(), session.BotIDIsNil(), session.BotRunIDIsNil(), session.PurposeEQ(session.PurposeChat)).
		Order(session.ByCreatedAt(sql.OrderDesc()))

	if req.UserID != "" {
		uid, err := uuid.Parse(req.UserID)
		if err == nil {
			query = query.Where(session.UserIDEQ(uid))
		}
	}

	ents, err := query.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}

	var sessions []adksession.Session
	for _, e := range ents {
		appName := extractAppName(e.Metadata)
		if req.AppName != "" && appName != "" && appName != req.AppName {
			continue
		}
		sessions = append(sessions, &personalSession{
			id:        e.ID,
			appName:   appName,
			userID:    uuidPtrToStr(e.UserID),
			state:     make(map[string]any),
			updatedAt: e.UpdatedAt,
		})
	}
	return &adksession.ListResponse{Sessions: sessions}, nil
}

func (ss *personalSessionStore) Delete(ctx context.Context, req *adksession.DeleteRequest) error {
	if err := ss.allowOrdinarySessionDelete(ctx, req.SessionID); err != nil {
		return err
	}
	_, _ = ss.client.CacheDiagnostic.Delete().
		Where(cachediagnostic.SessionIDEQ(req.SessionID)).
		Exec(ctx)
	// Delete events first.
	_, _ = ss.client.SessionEvent.Delete().
		Where(sessionevent.SessionIDEQ(req.SessionID)).
		Exec(ctx)

	err := ss.client.Session.DeleteOneID(req.SessionID).Exec(ctx)
	if err != nil && !personalent.IsNotFound(err) {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (ss *personalSessionStore) AppendEvent(ctx context.Context, sess adksession.Session, event *adksession.Event) error {
	if event == nil {
		return fmt.Errorf("event is nil")
	}
	if event.Partial {
		return nil
	}

	if err := ss.appendEventInternal(ctx, sess.ID(), event); err != nil {
		return err
	}
	// Update the in-memory session so that subsequent reads (e.g.
	// ContentsRequestProcessor) see the appended event without a DB round-trip.
	if ps, ok := sess.(*personalSession); ok {
		ps.mu.Lock()
		// Apply state delta.
		if event.Actions.StateDelta != nil {
			if ps.state == nil {
				ps.state = make(map[string]any)
			}
			maps.Copy(ps.state, event.Actions.StateDelta)
		}
		// Trim temporary state keys before storing in the events list.
		processed := trimTempState(event)
		ps.events = append(ps.events, processed)
		ps.updatedAt = event.Timestamp
		ps.mu.Unlock()
	}

	return nil
}

// ---------------------------------------------------------------------------
// Astonish-specific SessionStore methods
// ---------------------------------------------------------------------------

func (ss *personalSessionStore) ListSessionMetas(ctx context.Context, appName, userID string) ([]store.SessionMeta, error) {
	query := ss.client.Session.Query().
		Where(session.ParentIDIsNil(), session.BotIDIsNil(), session.BotRunIDIsNil(), session.PurposeEQ(session.PurposeChat)).
		Order(session.ByUpdatedAt(sql.OrderDesc()))

	if userID != "" {
		uid, err := uuid.Parse(userID)
		if err == nil {
			query = query.Where(session.UserIDEQ(uid))
		}
	}

	ents, err := query.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list session metas: %w", err)
	}

	var metas []store.SessionMeta
	for _, e := range ents {
		an := extractAppName(e.Metadata)
		if appName != "" && an != "" && an != appName {
			continue
		}
		metas = append(metas, personalEntSessionToMeta(e))
	}
	return metas, nil
}

func (ss *personalSessionStore) GetSessionMeta(ctx context.Context, sessionID string) (*store.SessionMeta, error) {
	ent, err := ss.client.Session.Get(ctx, sessionID)
	if err != nil {
		if personalent.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get session meta: %w", err)
	}
	m := personalEntSessionToMeta(ent)
	// Bot Home publication paths do not all maintain the legacy counter.
	// Count indexed rows without loading or decrypting transcript payloads.
	if m.Purpose == store.SessionPurposeBotHome {
		m.MessageCount, err = ss.client.SessionEvent.Query().Where(sessionevent.SessionIDEQ(sessionID)).Count(ctx)
		if err != nil {
			return nil, fmt.Errorf("get bot home message count: %w", err)
		}
	}
	return &m, nil
}

func (ss *personalSessionStore) SetSessionTitle(ctx context.Context, sessionID, title string) error {
	return ss.client.Session.UpdateOneID(sessionID).
		SetTitle(title).
		SetUpdatedAt(time.Now().UTC()).
		Exec(ctx)
}

func (ss *personalSessionStore) GetSessionTitle(ctx context.Context, sessionID string) (string, error) {
	meta, err := ss.GetSessionMeta(ctx, sessionID)
	if err != nil {
		return "", err
	}
	return meta.Title, nil
}

func (ss *personalSessionStore) ListChildren(ctx context.Context, parentID string) ([]store.SessionMeta, error) {
	ents, err := ss.client.Session.Query().
		Where(session.ParentIDEQ(parentID)).
		Order(session.ByCreatedAt()).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list children: %w", err)
	}
	metas := make([]store.SessionMeta, len(ents))
	for i, e := range ents {
		metas[i] = personalEntSessionToMeta(e)
	}
	return metas, nil
}

func (ss *personalSessionStore) AddSessionMeta(ctx context.Context, meta store.SessionMeta) error {
	if meta.HasBotLinkage() || meta.FileStorage != nil {
		return store.ErrBotForbidden
	}
	id := meta.ID
	if id == "" {
		id = uuid.NewString()
	}

	var userID *uuid.UUID
	if meta.UserID != "" {
		uid, err := uuid.Parse(meta.UserID)
		if err == nil {
			userID = &uid
		}
	}

	now := time.Now().UTC()
	createdAt := meta.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	updatedAt := meta.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}

	mdMap := map[string]interface{}{
		"app_name": meta.AppName,
	}

	create := ss.client.Session.Create().
		SetID(id).
		SetNillableUserID(userID).
		SetTitle(meta.Title).
		SetMessageCount(meta.MessageCount).
		SetNillableParentID(nilStrPtr(meta.ParentID)).
		SetFleetKey(meta.FleetKey).
		SetFleetName(meta.FleetName).
		SetIssueNumber(meta.IssueNumber).
		SetRepo(meta.Repo).
		SetWorkspaceDir(meta.WorkspaceDir).
		SetMetadata(mdMap).
		SetCreatedAt(createdAt).
		SetUpdatedAt(updatedAt)

	_, err := create.Save(ctx)
	return err
}

func (ss *personalSessionStore) UpdateSessionMeta(ctx context.Context, sessionID string, fn func(*store.SessionMeta)) error {
	ent, err := ss.client.Session.Get(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("update session meta: get: %w", err)
	}

	meta := personalEntSessionToMeta(ent)
	original := meta
	original.FileStorage = meta.FileStorage.Clone()
	fn(&meta)
	if !sameSessionFileBinding(meta.FileStorage, original.FileStorage) || (original.FileStorage != nil && (meta.ID != original.ID || meta.UserID != original.UserID || meta.AppName != original.AppName)) {
		return store.ErrBotForbidden
	}
	if meta.BotID != original.BotID || meta.BotRunID != original.BotRunID || meta.Purpose != original.Purpose || meta.Retention != original.Retention || (original.HasBotLinkage() && (meta.UserID != original.UserID || meta.ParentID != original.ParentID)) {
		return store.ErrBotForbidden
	}

	var userID *uuid.UUID
	if meta.UserID != "" {
		uid, err := uuid.Parse(meta.UserID)
		if err == nil {
			userID = &uid
		}
	}

	mdMap := maps.Clone(ent.Metadata)
	if mdMap == nil {
		mdMap = map[string]interface{}{}
	}
	mdMap["app_name"] = meta.AppName

	return ss.client.Session.UpdateOneID(sessionID).
		Where(sessionMetadataEqual(ent.Metadata)).
		SetNillableUserID(userID).
		SetTitle(meta.Title).
		SetMessageCount(meta.MessageCount).
		SetNillableParentID(nilStrPtr(meta.ParentID)).
		SetFleetKey(meta.FleetKey).
		SetFleetName(meta.FleetName).
		SetIssueNumber(meta.IssueNumber).
		SetRepo(meta.Repo).
		SetWorkspaceDir(meta.WorkspaceDir).
		SetMetadata(mdMap).
		SetUpdatedAt(time.Now().UTC()).
		Exec(ctx)
}

func (ss *personalSessionStore) allowOrdinarySessionDelete(ctx context.Context, id string) error {
	row, err := ss.client.Session.Get(ctx, id)
	if personalent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.BotID != nil || row.BotRunID != nil || row.Retention == session.RetentionBot || row.Purpose != session.PurposeChat {
		return store.ErrBotForbidden
	}
	return nil
}

func (ss *personalSessionStore) RemoveSessionMeta(ctx context.Context, sessionID string) error {
	if err := ss.allowOrdinarySessionDelete(ctx, sessionID); err != nil {
		return err
	}
	_, _ = ss.client.CacheDiagnostic.Delete().
		Where(cachediagnostic.SessionIDEQ(sessionID)).
		Exec(ctx)
	// Delete events first.
	_, _ = ss.client.SessionEvent.Delete().
		Where(sessionevent.SessionIDEQ(sessionID)).
		Exec(ctx)

	err := ss.client.Session.DeleteOneID(sessionID).Exec(ctx)
	if err != nil && !personalent.IsNotFound(err) {
		return fmt.Errorf("remove session: %w", err)
	}
	return nil
}

func (ss *personalSessionStore) ReadTranscriptEvents(ctx context.Context, _, _, sessionID string) ([]*adksession.Event, error) {
	events, err := ss.client.SessionEvent.Query().
		Where(sessionevent.SessionIDEQ(sessionID)).
		Order(sessionevent.ByID()).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("read transcript events: %w", err)
	}

	adkEvents := make([]*adksession.Event, 0, len(events))
	for _, ev := range events {
		adkEv, err := ss.decodeStoredEvent(ctx, ev.SessionID, ev.EventData)
		if err != nil {
			botID, bindingErr := ss.sessionContentBinding(ctx, ev.SessionID)
			if bindingErr != nil {
				return nil, bindingErr
			}
			if botID != nil {
				return nil, err
			}
			continue
		}
		adkEvents = append(adkEvents, adkEv)
	}
	return adkEvents, nil
}

func (ss *personalSessionStore) AppendFleetEvent(ctx context.Context, sessionID string, event *adksession.Event) error {
	return ss.appendEventInternal(ctx, sessionID, event)
}

func (ss *personalSessionStore) AppendCacheDiagnostic(ctx context.Context, sessionID string, diagnostic store.CacheDiagnostic) error {
	ss.cacheDiagnosticsMu.Lock()
	defer ss.cacheDiagnosticsMu.Unlock()

	data, err := json.Marshal(diagnostic)
	if err != nil {
		return fmt.Errorf("encode cache diagnostic: %w", err)
	}
	tx, err := ss.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("begin cache diagnostic transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	create := tx.CacheDiagnostic.Create().
		SetSessionID(sessionID).
		SetInvocationID(diagnostic.InvocationID).
		SetCall(diagnostic.Call).
		SetData(data).
		SetRound(diagnostic.Call).
		SetCacheStablePath(diagnostic.StablePrefixElements > 0).
		SetSystemHash(diagnostic.InputHash).
		SetSystemChanged(false).
		SetSystemChangedSession(false).
		SetToolHash("").
		SetToolCount(0).
		SetToolsChanged(false).
		SetToolsChangedSession(false)
	if !diagnostic.CreatedAt.IsZero() {
		create.SetCreatedAt(diagnostic.CreatedAt)
	}
	if _, err := create.Save(ctx); err != nil {
		return fmt.Errorf("append cache diagnostic: %w", err)
	}

	excess, err := tx.CacheDiagnostic.Query().
		Where(cachediagnostic.SessionIDEQ(sessionID)).
		Order(cachediagnostic.ByCreatedAt(sql.OrderDesc()), cachediagnostic.ByID(sql.OrderDesc())).
		Offset(store.MaxSessionCacheDiagnostics).
		All(ctx)
	if err != nil {
		return fmt.Errorf("list excess cache diagnostics: %w", err)
	}
	if len(excess) > 0 {
		ids := make([]int64, len(excess))
		for i, row := range excess {
			ids[i] = row.ID
		}
		if _, err := tx.CacheDiagnostic.Delete().Where(cachediagnostic.IDIn(ids...)).Exec(ctx); err != nil {
			return fmt.Errorf("trim cache diagnostics: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit cache diagnostic: %w", err)
	}
	return nil
}

func (ss *personalSessionStore) ListCacheDiagnostics(ctx context.Context, sessionID string) ([]store.CacheDiagnostic, error) {
	rows, err := ss.client.CacheDiagnostic.Query().
		Where(cachediagnostic.SessionIDEQ(sessionID)).
		Order(cachediagnostic.ByCreatedAt(), cachediagnostic.ByID()).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list cache diagnostics: %w", err)
	}
	out := make([]store.CacheDiagnostic, 0, len(rows))
	for _, row := range rows {
		var diagnostic store.CacheDiagnostic
		if len(row.Data) > 0 {
			if err := json.Unmarshal(row.Data, &diagnostic); err != nil {
				return nil, fmt.Errorf("decode cache diagnostic: %w", err)
			}
		} else {
			diagnostic = store.CacheDiagnostic{InvocationID: row.InvocationID, Call: row.Call, InputHash: row.SystemHash}
		}
		diagnostic.CreatedAt = row.CreatedAt
		out = append(out, diagnostic)
	}
	return out, nil
}

func (ss *personalSessionStore) ResolveSessionID(ctx context.Context, partial string) (string, error) {
	ents, err := ss.client.Session.Query().
		Where(predicate.Session(sql.FieldHasPrefix(session.FieldID, partial))).
		Limit(2).
		All(ctx)
	if err != nil {
		return "", fmt.Errorf("resolve session ID: %w", err)
	}
	switch len(ents) {
	case 0:
		return "", fmt.Errorf("no session found matching prefix %q", partial)
	case 1:
		return ents[0].ID, nil
	default:
		return "", fmt.Errorf("ambiguous session prefix %q: multiple matches", partial)
	}
}

func (ss *personalSessionStore) AllSessionIDs(ctx context.Context) map[string]bool {
	ids, err := ss.AllSessionIDsStrict(ctx)
	if err != nil {
		return nil
	}
	return ids
}

// AllSessionIDsStrict implements store.SessionIDEnumerator. Unlike
// AllSessionIDs it surfaces query errors so platform background cleanup never
// treats an unreadable personal scope as an authoritative empty set.
func (ss *personalSessionStore) AllSessionIDsStrict(ctx context.Context) (map[string]bool, error) {
	ents, err := ss.client.Session.Query().
		Select(session.FieldID).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list all personal session IDs: %w", err)
	}
	ids := make(map[string]bool, len(ents))
	for _, e := range ents {
		ids[e.ID] = true
	}
	return ids, nil
}

func (ss *personalSessionStore) CleanupExpiredSessions(ctx context.Context, maxAgeDays int) []string {
	cutoff := time.Now().UTC().AddDate(0, 0, -maxAgeDays)
	ents, err := ss.client.Session.Query().
		Where(session.CreatedAtLT(cutoff), session.RetentionEQ(session.RetentionStandard), session.PurposeEQ(session.PurposeChat), session.BotIDIsNil(), session.BotRunIDIsNil()).
		Select(session.FieldID).
		All(ctx)
	if err != nil {
		return nil
	}

	var deleted []string
	for _, e := range ents {
		_, _ = ss.client.CacheDiagnostic.Delete().
			Where(cachediagnostic.SessionIDEQ(e.ID)).
			Exec(ctx)
		_, _ = ss.client.SessionEvent.Delete().
			Where(sessionevent.SessionIDEQ(e.ID)).
			Exec(ctx)
		if err := ss.client.Session.DeleteOneID(e.ID).Exec(ctx); err == nil {
			deleted = append(deleted, e.ID)
		}
	}
	return deleted
}

func (ss *personalSessionStore) RedactSession(ctx context.Context, _, _, sessionID string) error {
	if ss.redactFn == nil {
		return nil
	}

	events, err := ss.client.SessionEvent.Query().
		Where(sessionevent.SessionIDEQ(sessionID)).
		Order(sessionevent.ByID()).
		All(ctx)
	if err != nil {
		return fmt.Errorf("redact session: load events: %w", err)
	}

	for _, ev := range events {
		botID, err := ss.sessionContentBinding(ctx, sessionID)
		if err != nil {
			return err
		}
		if botID == nil {
			raw, err := json.Marshal(ev.EventData)
			if err != nil {
				continue
			}
			var data map[string]any
			if err := json.Unmarshal([]byte(ss.redactFn(string(raw))), &data); err != nil {
				continue
			}
			_ = ss.client.SessionEvent.UpdateOneID(ev.ID).SetEventData(data).Exec(ctx)
			continue
		}
		event, err := ss.decodeStoredEvent(ctx, sessionID, ev.EventData)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(event)
		if err != nil {
			return err
		}
		var redacted adksession.Event
		if err := json.Unmarshal([]byte(ss.redactFn(string(raw))), &redacted); err != nil {
			return err
		}
		// Identity is metadata, never editable content.
		redacted.ID = event.ID
		newData, err := ss.encodeStoredEvent(ctx, sessionID, &redacted)
		if err != nil {
			return err
		}
		if err := ss.client.SessionEvent.UpdateOneID(ev.ID).SetEventData(newData).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (ss *personalSessionStore) SetRedactFunc(fn func(string) string) {
	ss.redactFn = fn
}

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

// sessionContentBinding reads the persisted linkage; caller state cannot choose inline storage.
func (ss *personalSessionStore) sessionContentBinding(ctx context.Context, id string) (*uuid.UUID, error) {
	row, err := ss.client.Session.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.BotID == nil && (row.BotRunID != nil || row.Retention == session.RetentionBot || row.Purpose != session.PurposeChat) {
		return nil, store.ErrBotInvalid
	}
	if row.BotID != nil {
		if _, ok := row.Metadata["state"]; ok {
			return nil, errBotDevelopmentContentFormat
		}
	}
	return row.BotID, nil
}

func (ss *personalSessionStore) contentCodec() *botContentCodec {
	return (personalBotDB{client: ss.client, content: ss.content}).contentCodec()
}

func (ss *personalSessionStore) decodeStoredEvent(ctx context.Context, id string, data map[string]any) (*adksession.Event, error) {
	botID, err := ss.sessionContentBinding(ctx, id)
	if err != nil {
		return nil, err
	}
	if botID != nil {
		return ss.contentCodec().decodeSessionEvent(ctx, *botID, id, data)
	}
	return eventDataToADKEvent(data)
}

func (ss *personalSessionStore) encodeStoredEvent(ctx context.Context, id string, event *adksession.Event) (map[string]any, error) {
	botID, err := ss.sessionContentBinding(ctx, id)
	if err != nil {
		return nil, err
	}
	if botID != nil {
		return ss.contentCodec().encodeSessionEvent(ctx, *botID, id, event)
	}
	return adkEventToMap(event)
}

func (ss *personalSessionStore) appendEventInternal(ctx context.Context, sessionID string, event *adksession.Event) error {
	if _, reserved := event.Actions.StateDelta[store.FileStorageMetadataKey]; reserved {
		return store.ErrBotForbidden
	}
	botID, err := ss.sessionContentBinding(ctx, sessionID)
	if err != nil {
		return err
	}
	if botID != nil {
		if ss.content == nil {
			return store.ErrBotUnsupported
		}
		exists, err := ss.client.SessionEvent.Query().Where(sessionevent.SessionIDEQ(sessionID), sessionevent.EventIDEQ(event.ID)).Exist(ctx)
		if err != nil {
			return err
		}
		if exists {
			return nil
		}
	}
	eventData, err := ss.encodeStoredEvent(ctx, sessionID, event)
	if err != nil {
		return fmt.Errorf("serialize event: %w", err)
	}

	_, err = ss.client.SessionEvent.Create().
		SetSessionID(sessionID).
		SetNillableEventID(func() *string {
			if botID != nil {
				return &event.ID
			}
			return nil
		}()).
		SetEventData(eventData).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("append event: %w", err)
	}

	// Update message count and updated_at.
	_ = ss.client.Session.UpdateOneID(sessionID).
		AddMessageCount(1).
		SetUpdatedAt(time.Now().UTC()).
		Exec(ctx)

	return nil
}

// personalEntSessionToMeta converts a personal Session entity to store.SessionMeta.
func personalEntSessionToMeta(e *personalent.Session) store.SessionMeta {
	m := store.SessionMeta{
		FileStorage:  projectSessionFileBinding(e.Metadata),
		ID:           e.ID,
		AppName:      extractAppName(e.Metadata),
		CreatedAt:    e.CreatedAt,
		UpdatedAt:    e.UpdatedAt,
		Title:        e.Title,
		MessageCount: e.MessageCount,
		FleetKey:     e.FleetKey,
		FleetName:    e.FleetName,
		IssueNumber:  e.IssueNumber,
		Repo:         e.Repo,
		WorkspaceDir: e.WorkspaceDir,
	}
	if e.BotID != nil {
		m.BotID = e.BotID.String()
	}
	if e.BotRunID != nil {
		m.BotRunID = e.BotRunID.String()
	}
	if e.Purpose != session.PurposeChat {
		m.Purpose = store.SessionPurpose(e.Purpose)
	}
	if e.Retention != session.RetentionStandard {
		m.Retention = store.SessionRetention(e.Retention)
	}
	if e.UserID != nil {
		m.UserID = e.UserID.String()
	}
	if e.ParentID != nil {
		m.ParentID = *e.ParentID
	}
	return m
}

// trimTempState returns the event with temporary state keys (prefix "temp:")
// removed from StateDelta. This mirrors the ADK's trimTempDeltaState behavior
// so that in-memory events don't carry ephemeral state.
func trimTempState(event *adksession.Event) *adksession.Event {
	if len(event.Actions.StateDelta) == 0 {
		return event
	}
	filtered := make(map[string]any)
	for key, value := range event.Actions.StateDelta {
		if !strings.HasPrefix(key, adksession.KeyPrefixTemp) {
			filtered[key] = value
		}
	}
	// Return a shallow copy with trimmed state to avoid mutating the original.
	cp := *event
	cp.Actions.StateDelta = filtered
	return &cp
}
