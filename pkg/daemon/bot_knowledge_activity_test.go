package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Simulate hydration at the store boundary: only returned rows are decoded.
// The optional reader must filter before hydration, not after ListActivity.
type knowledgeActivityRecordingStore struct {
	store.BotStore
	store.BotKnowledgeExtractionStore
	activities                []store.BotActivity
	records                   map[store.BotKnowledgeExtractionSource]store.BotKnowledgeExtraction
	runs                      map[store.RunID]store.BotRun
	genericAfter, reportAfter []int64
	decoded, unrelatedDecoded int
	reads, claims             []store.BotKnowledgeExtractionSource
	readErrors                map[store.BotKnowledgeExtractionSource]error
	claimError                error
}

type knowledgeReportRecordingStore struct {
	*knowledgeActivityRecordingStore
}

func (s *knowledgeActivityRecordingStore) page(ctx context.Context, after int64, limit int, reports bool) ([]store.BotActivity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []store.BotActivity
	for _, a := range s.activities {
		if a.Sequence <= after || reports && a.Kind != store.BotActivityReport {
			continue
		}
		s.decoded++
		if a.Kind != store.BotActivityReport {
			s.unrelatedDecoded++
		}
		out = append(out, a)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (s *knowledgeActivityRecordingStore) ListActivity(ctx context.Context, _ store.BotID, after int64, limit int) ([]store.BotActivity, error) {
	s.genericAfter = append(s.genericAfter, after)
	return s.page(ctx, after, limit, false)
}

func (s *knowledgeReportRecordingStore) ListBotPublicationActivity(ctx context.Context, _ store.BotID, after int64, limit int) ([]store.BotActivity, error) {
	s.reportAfter = append(s.reportAfter, after)
	return s.page(ctx, after, limit, true)
}

func (s *knowledgeActivityRecordingStore) GetRun(ctx context.Context, _ store.BotID, id store.RunID) (*store.BotRun, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := s.runs[id]
	return &r, nil
}

func (s *knowledgeActivityRecordingStore) ReadBotKnowledgeExtraction(ctx context.Context, source store.BotKnowledgeExtractionSource) (*store.BotKnowledgeExtraction, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.reads = append(s.reads, source)
	if err := s.readErrors[source]; err != nil {
		return nil, err
	}
	r := s.records[source].Clone()
	return &r, nil
}

func (s *knowledgeActivityRecordingStore) ClaimBotKnowledgeExtraction(ctx context.Context, source store.BotKnowledgeExtractionSource, _ string, _ time.Duration) (store.BotKnowledgeExtractionLease, error) {
	if err := ctx.Err(); err != nil {
		return store.BotKnowledgeExtractionLease{}, err
	}
	s.claims = append(s.claims, source)
	return store.BotKnowledgeExtractionLease{}, s.claimError
}

func knowledgeActivityFixture(t *testing.T, id store.BotID) *knowledgeActivityRecordingStore {
	t.Helper()
	s := &knowledgeActivityRecordingStore{records: make(map[store.BotKnowledgeExtractionSource]store.BotKnowledgeExtraction), runs: make(map[store.RunID]store.BotRun), readErrors: make(map[store.BotKnowledgeExtractionSource]error), claimError: store.ErrBotConflict}
	// More than one report page, interspersed with unrelated lifecycle/tool/mandate
	// history. Exact old source tuples must survive even after newer reports exist.
	for n := 1; n <= 205; n++ {
		for j := 0; j < 3; j++ {
			s.activities = append(s.activities, store.BotActivity{BotID: id, Sequence: int64(len(s.activities) + 1), Kind: store.BotActivityRun, Payload: json.RawMessage(`{"tool_or_mandate_history":true}`)})
		}
		runID := uuid.New()
		outcome := store.BotKnowledgeOutcome{Status: string(store.RunSucceeded)}
		source := store.BotKnowledgeExtractionSource{BotID: id, RunID: runID, Sequence: int64(len(s.activities) + 1), Version: 1, OutcomeDigest: store.BotKnowledgeDigest(outcome)}
		payload, err := json.Marshal(map[string]any{"knowledge_source": source})
		if err != nil {
			t.Fatal(err)
		}
		s.activities = append(s.activities, store.BotActivity{BotID: id, RunID: &runID, Sequence: source.Sequence, Kind: store.BotActivityReport, Payload: payload})
		s.runs[runID] = store.BotRun{ID: runID, Version: source.Version, Status: store.RunSucceeded}
		state := store.BotKnowledgeExtractionHeld
		switch n {
		case 1:
			state = store.BotKnowledgeExtractionExtracting
		case 2:
			state = store.BotKnowledgeExtractionPrepared
		case 3:
			state = store.BotKnowledgeExtractionFilesReady
		}
		s.records[source] = store.BotKnowledgeExtraction{Input: store.BotKnowledgeExtractionInput{Source: source, Outcome: outcome}, State: state}
	}
	// Publication receipts and legacy reports have no knowledge source. A report
	// without RunID is skipped before payload parsing, exactly like the fallback.
	runID := uuid.New()
	for _, a := range []store.BotActivity{
		{RunID: &runID, Kind: store.BotActivityReport, Payload: json.RawMessage(`{"bot_publication":{}}`)},
		{RunID: &runID, Kind: store.BotActivityReport, Payload: json.RawMessage(`{"legacy":true}`)},
		{Kind: store.BotActivityReport, Payload: json.RawMessage(`not-json`)},
	} {
		a.BotID, a.Sequence = id, int64(len(s.activities)+1)
		s.activities = append(s.activities, a)
	}
	return s
}

func TestBotKnowledgeReportReaderHistoricalParity(t *testing.T) {
	id := uuid.New()
	filtered := knowledgeActivityFixture(t, id)
	// Use identical historical identities, not merely equal record counts.
	fallback := &knowledgeActivityRecordingStore{activities: filtered.activities, records: filtered.records, runs: filtered.runs, claimError: store.ErrBotConflict}
	w := &BotWorker{}
	b := store.Bot{ID: id}
	if err := w.reconcileKnowledge(context.Background(), &knowledgeReportRecordingStore{filtered}, nil, b); err != nil {
		t.Fatal(err)
	}
	if err := w.reconcileKnowledge(context.Background(), fallback, nil, b); err != nil {
		t.Fatal(err)
	}
	if len(filtered.genericAfter) != 0 || filtered.unrelatedDecoded != 0 || filtered.decoded != 208 {
		t.Fatalf("generic pages=%v decoded=%d unrelated=%d", filtered.genericAfter, filtered.decoded, filtered.unrelatedDecoded)
	}
	if !reflect.DeepEqual(filtered.reportAfter, []int64{0, 800}) {
		t.Fatalf("report cursors=%v", filtered.reportAfter)
	}
	if !reflect.DeepEqual(filtered.reads, fallback.reads) || !reflect.DeepEqual(filtered.claims, fallback.claims) || len(filtered.reads) != 205 || len(filtered.claims) != 3 {
		t.Fatalf("historical sources differ: reads=%d/%d claims=%v/%v", len(filtered.reads), len(fallback.reads), filtered.claims, fallback.claims)
	}
	if fallback.unrelatedDecoded != 615 {
		t.Fatalf("fallback unrelated=%d", fallback.unrelatedDecoded)
	}
	t.Logf("hydrated rows: filtered=%d fallback=%d; sources=%d recovery claims=%d", filtered.decoded, fallback.decoded, len(filtered.reads), len(filtered.claims))
	// A new reconciliation always starts from zero and rereads live journal state.
	oldReads := append([]store.BotKnowledgeExtractionSource(nil), filtered.reads...)
	first := oldReads[0]
	r := filtered.records[first]
	r.State = store.BotKnowledgeExtractionHeld
	filtered.records[first] = r
	filtered.reads, filtered.claims, filtered.reportAfter = nil, nil, nil
	if err := w.reconcileKnowledge(context.Background(), &knowledgeReportRecordingStore{filtered}, nil, b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(filtered.reads, oldReads) || len(filtered.claims) != 2 || filtered.reportAfter[0] != 0 {
		t.Fatal("restart skipped history or reused stale journal state")
	}
}

func TestBotKnowledgeReportReaderPendingErrorsAndCancellation(t *testing.T) {
	for _, reports := range []bool{false, true} {
		t.Run(map[bool]string{false: "fallback", true: "filtered"}[reports], func(t *testing.T) {
			id := uuid.New()
			s := knowledgeActivityFixture(t, id)
			var repo store.BotStore = s
			if reports {
				repo = &knowledgeReportRecordingStore{s}
			}
			w := &BotWorker{}
			b := store.Bot{ID: id}
			// A failed journal read must not hide later expiry/prepared recovery.
			var first store.BotKnowledgeExtractionSource
			for source := range s.records {
				if source.Sequence == 4 {
					first = source
				}
			}
			s.readErrors[first] = store.ErrBotForbidden
			if err := w.reconcileKnowledge(context.Background(), repo, nil, b); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("journal read error=%v", err)
			}
			if len(s.reads) != 205 || len(s.claims) != 2 {
				t.Fatal("journal error stopped later recovery")
			}
			delete(s.readErrors, first)
			r := s.records[first]
			r.State = store.BotKnowledgeExtractionPending
			s.records[first] = r
			if err := w.reconcileKnowledge(context.Background(), repo, nil, b); !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatalf("pending source silently omitted: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := w.reconcileKnowledge(ctx, repo, nil, b); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel=%v", err)
			}
		})
	}
}
