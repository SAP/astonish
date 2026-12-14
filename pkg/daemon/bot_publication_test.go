package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type publicationReconcileStore struct {
	store.BotStore
	store.BotPublicationStore
	activities []store.BotActivity
	seen       []store.BotPublicationRequest
	run        store.BotRun
	publishErr error
}

func (s *publicationReconcileStore) GetRun(context.Context, store.BotID, store.RunID) (*store.BotRun, error) {
	return &s.run, nil
}

func (s *publicationReconcileStore) ListActivity(_ context.Context, _ store.BotID, after int64, limit int) ([]store.BotActivity, error) {
	var out []store.BotActivity
	for _, a := range s.activities {
		if a.Sequence > after {
			out = append(out, a)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}
func (s *publicationReconcileStore) PublishReport(_ context.Context, q store.BotPublicationRequest) (*store.BotPublication, error) {
	s.seen = append(s.seen, q)
	if s.publishErr != nil {
		return nil, s.publishErr
	}
	return &store.BotPublication{BotID: q.BotID, RunID: q.RunID, ReportSequence: q.ReportSequence}, nil
}
func TestBotPublicationMemoryCommitAndRetry(t *testing.T) {
	id, run := uuid.New(), uuid.New()
	s := &publicationReconcileStore{publishErr: store.ErrBotConflict, activities: []store.BotActivity{{BotID: id, RunID: &run, Sequence: 1, Kind: store.BotActivityReport, Payload: json.RawMessage(`{"intent":"publish"}`)}}}
	// Use the typed intent spelling rather than depending on a fixture literal.
	s.activities[0].Payload, _ = json.Marshal(map[string]any{"intent": store.BotOutboxPublish})
	calls := 0
	index := func(context.Context, *store.BotPublication) error {
		calls++
		if calls == 1 {
			return store.ErrBotConflict
		}
		return nil
	}
	if err := ReconcileBotPublications(t.Context(), s, id, nil, index); err == nil || calls != 0 {
		t.Fatal("index ran before publication commit", err, calls)
	}
	s.publishErr = nil
	if err := ReconcileBotPublications(t.Context(), s, id, nil, index); err == nil || calls != 1 {
		t.Fatal("index failure lost", err, calls)
	}
	if err := ReconcileBotPublications(t.Context(), s, id, nil, index); err != nil || calls != 2 {
		t.Fatal("metadata-only retry failed", err, calls)
	}
}

func TestBotPublicationHomePrerequisiteTerminalOnly(t *testing.T) {
	id, runID := uuid.New(), uuid.New()
	now := time.Now()
	for _, tc := range []struct {
		name     string
		status   store.RunStatus
		kind     store.BotReportFailureKind
		finished bool
		want     int
	}{
		{"durable preclaim", store.RunFailed, store.BotReportFailureHomePrerequisite, true, 0},
		{"ordinary setup", store.RunFailed, store.BotReportFailureSetup, true, 1},
		{"operational", store.RunFailed, store.BotReportFailureOperational, true, 1},
		{"queued retry", store.RunQueued, store.BotReportFailureHomePrerequisite, false, 1},
		{"unfinished", store.RunFailed, store.BotReportFailureHomePrerequisite, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &publicationReconcileStore{run: store.BotRun{Status: tc.status, Report: store.BotReport{Failure: &store.BotReportFailure{Kind: tc.kind}}}}
			if tc.finished {
				s.run.FinishedAt = &now
			}
			payload, _ := json.Marshal(map[string]any{"intent": store.BotOutboxPublish})
			s.activities = []store.BotActivity{{BotID: id, RunID: &runID, Sequence: 1, Kind: store.BotActivityReport, Payload: payload}}
			if err := ReconcileBotPublications(t.Context(), s, id, nil); err != nil || len(s.seen) != tc.want {
				t.Fatalf("publications=%d want=%d error=%v", len(s.seen), tc.want, err)
			}
		})
	}
}

func TestBotPublicationReconciliation(t *testing.T) {
	id, run := uuid.New(), uuid.New()
	s := &publicationReconcileStore{}
	for i := int64(1); i <= 201; i++ {
		a := store.BotActivity{BotID: id, RunID: &run, Sequence: i, Kind: store.BotActivityReport, Payload: json.RawMessage(`{"text":"publication receipt, not an outcome"}`)}
		if i == 1 || i == 201 {
			a.Payload, _ = json.Marshal(map[string]any{"intent": store.BotOutboxPublish, "report": store.BotReport{Summary: "Committed outcome"}})
		}
		s.activities = append(s.activities, a)
	}
	for i := 0; i < 2; i++ {
		if err := ReconcileBotPublications(context.Background(), s, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.seen) != 4 {
		t.Fatalf("lost or misclassified outcomes: %+v", s.seen)
	}
	for i, q := range s.seen {
		want := int64(1)
		if i%2 == 1 {
			want = 201
		}
		if q.ReportSequence != want || q.RunID != run {
			t.Fatalf("wrong identity: %+v", q)
		}
	}
}
