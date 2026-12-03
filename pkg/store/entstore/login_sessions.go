package entstore

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	platforment "github.com/SAP/astonish/ent/platform"
	"github.com/SAP/astonish/ent/platform/loginsession"
	"github.com/SAP/astonish/pkg/store"
)

// loginSessionStore implements store.LoginSessionStore using the Ent platform client.
type loginSessionStore struct {
	client *platforment.Client
}

func (s *Store) LoginSessions() store.LoginSessionStore {
	return &loginSessionStore{client: s.platformClient}
}

func (ls *loginSessionStore) Create(ctx context.Context, session *store.LoginSession) error {
	uid, err := uuid.Parse(session.UserID)
	if err != nil {
		return fmt.Errorf("invalid session user ID: %w", err)
	}
	oid, err := uuid.Parse(session.OrgID)
	if err != nil {
		return fmt.Errorf("invalid session org ID: %w", err)
	}

	_, err = ls.client.LoginSession.Create().
		SetID(session.TokenHash).
		SetUserID(uid).
		SetOrgID(oid).
		SetCreatedAt(session.CreatedAt).
		SetExpiresAt(session.ExpiresAt).
		SetNillableUserAgent(nilStrPtr(session.UserAgent)).
		SetNillableIPAddress(nilStrPtr(session.IPAddress)).
		Save(ctx)
	return err
}

func (ls *loginSessionStore) Validate(ctx context.Context, tokenHash string) (*store.LoginSession, error) {
	ent, err := ls.client.LoginSession.Query().
		Where(
			loginsession.IDEQ(tokenHash),
			loginsession.ExpiresAtGT(time.Now()),
		).
		Only(ctx)
	if err != nil {
		if platforment.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return entLoginSessionToStore(ent), nil
}

func (ls *loginSessionStore) Rotate(ctx context.Context, old, replacement *store.LoginSession) error {
	if old == nil || replacement == nil || old.TokenHash == replacement.TokenHash ||
		old.UserID != replacement.UserID || old.OrgID != replacement.OrgID ||
		!replacement.ExpiresAt.After(time.Now()) {
		return store.ErrLoginSessionRevoked
	}
	uid, err := uuid.Parse(old.UserID)
	if err != nil {
		return store.ErrLoginSessionRevoked
	}
	oid, err := uuid.Parse(old.OrgID)
	if err != nil {
		return store.ErrLoginSessionRevoked
	}
	tx, err := ls.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A conditional DELETE is the single-use arbitration point on both dialects.
	// It also rechecks identity and expiry after the handler's earlier lookup.
	n, err := tx.LoginSession.Delete().Where(
		loginsession.IDEQ(old.TokenHash), loginsession.UserIDEQ(uid),
		loginsession.OrgIDEQ(oid), loginsession.ExpiresAtGT(time.Now()),
	).Exec(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrLoginSessionRevoked
	}
	if err := (&loginSessionStore{client: tx.Client()}).Create(ctx, replacement); err != nil {
		return err
	}
	return tx.Commit()
}

func (ls *loginSessionStore) Delete(ctx context.Context, tokenHash string) error {
	_, err := ls.client.LoginSession.Delete().Where(loginsession.IDEQ(tokenHash)).Exec(ctx)
	return err
}

func (ls *loginSessionStore) DeleteExpired(ctx context.Context) error {
	_, err := ls.client.LoginSession.Delete().
		Where(loginsession.ExpiresAtLT(time.Now())).
		Exec(ctx)
	return err
}

func entLoginSessionToStore(e *platforment.LoginSession) *store.LoginSession {
	s := &store.LoginSession{
		TokenHash: e.ID,
		UserID:    e.UserID.String(),
		OrgID:     e.OrgID.String(),
		CreatedAt: e.CreatedAt,
		ExpiresAt: e.ExpiresAt,
	}
	if e.UserAgent != nil {
		s.UserAgent = *e.UserAgent
	}
	if e.IPAddress != nil {
		s.IPAddress = *e.IPAddress
	}
	return s
}

// Compile-time assertion.
var _ store.LoginSessionStore = (*loginSessionStore)(nil)
