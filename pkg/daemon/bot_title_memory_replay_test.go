package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type titleMemoryRepo struct {
	store.BotStore
	store.BotPublicationMemoryStore
	b           store.Bot
	run         store.BotRun
	publication store.BotMemoryPublication
	readErr     error
}

func (r titleMemoryRepo) Get(context.Context, store.BotID) (*store.Bot, error) { return &r.b, nil }
func (r titleMemoryRepo) GetRun(context.Context, store.BotID, store.RunID) (*store.BotRun, error) {
	return &r.run, nil
}
func (r titleMemoryRepo) ReadMemoryPublication(context.Context, store.BotID, store.RunID, int64) (*store.BotMemoryPublication, error) {
	return &r.publication, r.readErr
}

type titleMemoryBackend struct {
	sandbox.Backend
	sandbox.BotHomeBackend
	sandbox.BotHomeFilesBackend
}

func TestTitleWaitingMemoryReplayAfterAnswerBeforeHome(t *testing.T) {
	owner, id, runID := uuid.New(), uuid.New(), uuid.New()
	c := &store.BotTitleConfirmation{Version: 1, State: store.BotTitleConfirmationConfirmed, BotID: id, RunID: runID, OwnerID: owner, OriginalTitle: "Inspect a page", UserEventID: "title", ApprovalID: uuid.New(), QuestionID: "q", Question: &store.BotInteraction{Kind: store.BotInteractionQuestion, QuestionID: "q", Payload: json.RawMessage(`{"questionId":"q","kind":"select","prompt":"Which page?","options":[{"id":"a","label":"Page A"},{"id":"b","label":"Page B"},{"id":"c","label":"Page C"}],"allow_custom_answer":true}`)}, ConfirmedAssignment: "Inspect page A", AssignmentDigest: store.BotTitleAssignmentDigest("Inspect page A"), DecidedBy: owner}
	c.DecidedAt = time.Now()
	r := titleMemoryRepo{b: store.Bot{ID: id, OwnerID: owner}, run: store.BotRun{ID: runID, BotID: id, UserEventID: "title", Status: store.RunQueued, TitleConfirmation: c}}
	p := store.BotPublication{BotID: id, RunID: runID, ReportSequence: 10}
	r.publication = store.BotMemoryPublication{Publication: p, Status: store.RunWaitingApproval}
	w := &BotWorker{config: BotWorkerConfig{Sandbox: titleMemoryBackend{}}}
	if err := w.indexPublication(t.Context(), r, &p); err != nil {
		t.Fatalf("historical waiting receipt required nonexistent Home after answer: %v", err)
	}
	r.readErr = store.ErrBotConflict
	if err := w.indexPublication(t.Context(), r, &p); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("authoritative read conflict hidden: %v", err)
	}
}
