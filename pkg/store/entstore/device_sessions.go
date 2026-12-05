package entstore

import (
	"context"
	"fmt"
	"time"

	platforment "github.com/SAP/astonish/ent/platform"
	"github.com/SAP/astonish/ent/platform/devicesession"
)

// DeviceSessionStore provides CRUD operations for device sessions using the
// platform Ent client. This replaces pgstore.PGDeviceSessionStore for both
// PostgreSQL and SQLite backends.
type DeviceSessionStore struct {
	client *platforment.Client
}

// NewDeviceSessionStore creates a new device session store backed by the
// platform Ent client.
func NewDeviceSessionStore(client *platforment.Client) *DeviceSessionStore {
	return &DeviceSessionStore{client: client}
}

// DeviceSessionRow is the data transfer object for device sessions.
type DeviceSessionRow struct {
	DeviceCode   string
	State        string
	Nonce        string
	ProviderID   string
	ClientType   string
	Status       string
	ErrorMessage string
	ResultData   map[string]any
	CreatedAt    time.Time
	ExpiresAt    time.Time
}

// Create stores a new device session.
func (s *DeviceSessionStore) Create(ctx context.Context, sess *DeviceSessionRow) error {
	_, err := s.client.DeviceSession.Create().
		SetID(sess.DeviceCode).
		SetState(sess.State).
		SetNonce(sess.Nonce).
		SetProviderID(sess.ProviderID).
		SetClientType(sess.ClientType).
		SetStatus(devicesession.StatusPending).
		SetResultData(sess.ResultData).
		SetCreatedAt(sess.CreatedAt).
		SetExpiresAt(sess.ExpiresAt).
		Save(ctx)
	return err
}

// GetByCode retrieves a device session by its device code (ID).
// Returns nil if not found or expired.
func (s *DeviceSessionStore) GetByCode(ctx context.Context, code string) (*DeviceSessionRow, error) {
	ent, err := s.client.DeviceSession.Query().
		Where(
			devicesession.ID(code),
			devicesession.ExpiresAtGT(time.Now()),
		).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	return entToRow(ent), nil
}

// GetByState retrieves a device session by its OIDC state parameter.
// Returns nil if not found or expired.
func (s *DeviceSessionStore) GetByState(ctx context.Context, state string) (*DeviceSessionRow, error) {
	ent, err := s.client.DeviceSession.Query().
		Where(
			devicesession.StateEQ(state),
			devicesession.ExpiresAtGT(time.Now()),
		).
		Only(ctx)
	if err != nil {
		return nil, err
	}
	return entToRow(ent), nil
}

// Complete marks a pending, non-expired device session with matching state as complete or error.
func (s *DeviceSessionStore) Complete(ctx context.Context, code, state, status, errorMsg string, resultData map[string]any) error {
	update := s.client.DeviceSession.Update().
		Where(
			devicesession.ID(code),
			devicesession.StateEQ(state),
			devicesession.StatusEQ(devicesession.StatusPending),
			devicesession.ExpiresAtGT(time.Now()),
		).
		SetStatus(devicesession.Status(status))

	if errorMsg != "" {
		update = update.SetErrorMessage(errorMsg)
	}
	if resultData != nil {
		update = update.SetResultData(resultData)
	}

	n, err := update.Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("device session %s not pending, state mismatch, or expired", code)
	}
	return nil
}

// Cleanup removes expired device sessions.
func (s *DeviceSessionStore) Cleanup(ctx context.Context) error {
	_, err := s.client.DeviceSession.Delete().
		Where(devicesession.ExpiresAtLT(time.Now())).
		Exec(ctx)
	return err
}

// entToRow converts an Ent DeviceSession entity to a DeviceSessionRow.
func entToRow(e *platforment.DeviceSession) *DeviceSessionRow {
	row := &DeviceSessionRow{
		DeviceCode: e.ID,
		State:      e.State,
		Nonce:      e.Nonce,
		ProviderID: e.ProviderID,
		ClientType: e.ClientType,
		Status:     string(e.Status),
		ResultData: e.ResultData,
		CreatedAt:  e.CreatedAt,
		ExpiresAt:  e.ExpiresAt,
	}
	if e.ErrorMessage != nil {
		row.ErrorMessage = *e.ErrorMessage
	}
	return row
}

// Claim atomically rotates the browser locator/state while the session is pending.
func (s *DeviceSessionStore) Claim(ctx context.Context, code, state, next string, data map[string]any) (bool, error) {
	n, err := s.client.DeviceSession.Update().Where(devicesession.ID(code), devicesession.StateEQ(state), devicesession.StatusEQ(devicesession.StatusPending), devicesession.ExpiresAtGT(time.Now())).SetState(next).SetResultData(data).Save(ctx)
	return n == 1, err
}

// Consume returns credentials only to the winner of a conditional delete.
// Both SQL dialects serialize the delete; a preceding read cannot authorize delivery.
func (s *DeviceSessionStore) Consume(ctx context.Context, code string) (*DeviceSessionRow, error) {
	row, err := s.GetByCode(ctx, code)
	if err != nil || row.Status != string(devicesession.StatusComplete) {
		return nil, err
	}
	n, err := s.client.DeviceSession.Delete().Where(devicesession.ID(code), devicesession.StatusEQ(devicesession.StatusComplete), devicesession.ExpiresAtGT(time.Now())).Exec(ctx)
	if err != nil || n != 1 {
		return nil, err
	}
	return row, nil
}
