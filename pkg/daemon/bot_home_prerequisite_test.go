package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type prerequisiteTestStore struct {
	store.BotStore
	run        store.BotRun
	calls      int
	definitive bool
}

func (s *prerequisiteTestStore) GetRun(context.Context, store.BotID, store.RunID) (*store.BotRun, error) {
	return &s.run, nil
}
func (s *prerequisiteTestStore) RecordHomePrerequisiteFailure(_ context.Context, q store.BotHomePrerequisiteFailure) (*store.BotRun, error) {
	s.calls++
	s.definitive = q.Definitive
	return &s.run, nil
}

func TestBotHomePrerequisiteFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cause      error
		want       int
		definitive bool
	}{
		{"transient", errors.New("offline"), 1, false},
		{"unsupported-wrapper", store.ErrBotUnsupported, 1, false},
		{"malformed", store.ErrBotInvalid, 1, true},
		{"protocol", errors.Join(errors.New("wrapper"), homeProtocolTestError{}), 1, true},
		{"sandbox protocol", sandbox.ErrBotHomeFileProtocol, 1, true},
		{"decoded sandbox protocol", decodedHomeProtocolFailure(t), 1, true},
		{"protocol diagnostic only", errors.New(sandbox.ErrBotHomeFileProtocol.Error()), 1, false},
		{"cancelled", context.Canceled, 0, false},
		{"deadline", context.DeadlineExceeded, 0, false},
		{"forbidden", store.ErrBotForbidden, 0, false},
		{"conflict", store.ErrBotConflict, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: uuid.NewString(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
			if err != nil {
				t.Fatal(err)
			}
			repo := &prerequisiteTestStore{run: store.BotRun{ID: uuid.New(), BotID: uuid.New(), Version: 1}}
			w := &BotWorker{}
			err = w.recordHomePrerequisiteFailure(ctx, repo, repo.run, tc.cause)
			if !errors.Is(err, tc.cause) || repo.calls != tc.want || repo.definitive != tc.definitive {
				t.Fatalf("calls=%d definitive=%v error=%v", repo.calls, repo.definitive, err)
			}
		})
	}
}

func decodedHomeProtocolFailure(t *testing.T) error {
	t.Helper()
	var ready sandbox.BotHomeFileCommitReady
	err := sandbox.DecodeBotHomeFileLine([]byte(`{"ready":true}`), &ready)
	if !errors.Is(err, sandbox.ErrBotHomeFileProtocol) {
		t.Fatalf("expected incompatible helper: %v", err)
	}
	return errors.Join(errors.New("transport cleanup"), err)
}

func TestBotHomePrerequisiteDoesNotNarrateOrCoordinate(t *testing.T) {
	now := time.Now()
	repo := &prerequisiteTestStore{run: store.BotRun{Status: store.RunFailed, FinishedAt: &now, MandateRef: &store.BotMandateRef{}, Report: store.BotReport{Failure: &store.BotReportFailure{Kind: store.BotReportFailureHomePrerequisite}}}}
	w := &BotWorker{config: BotWorkerConfig{MandatePolicy: authorizedHTTPPolicy}}
	// Any access to the embedded nil repository or model resolver panics: preclaim
	// operational failure must not attempt schedule coordination/model narration.
	if err := w.completeEmployeeSchedule(t.Context(), repo, uuid.New(), uuid.New()); err != nil {
		t.Fatal(err)
	}
}
