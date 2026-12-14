package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

// This proves the conservative rollout gate, NOT durable employee acceptance.
func TestBotProgressActivationGateHTTP(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	req.Version.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
	calls := 0
	adapter, err := NewBotChatRuntimeAdapter(func(context.Context, bot.RunRequest) (*BotChatResources, error) {
		calls++
		return nil, errors.New("must not prepare resources")
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := adapter.Start(ctx, req, func(context.Context, bot.RuntimeEvent) error { return nil })
		if !errors.Is(err, errBotProgressIntegrationUnavailable) {
			t.Errorf("wrong failure: %v", err)
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	response, err := server.Client().Post(server.URL, "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable || calls != 0 {
		t.Fatalf("status=%d factories=%d", response.StatusCode, calls)
	}
}

func TestBotWorkerCleanupAfterAlreadyJoined(t *testing.T) {
	closeErr := errors.New("worker close failed")
	calls := 0
	s := &botEmployeeChatService{closed: true, workers: map[string]*botEmployeeWorker{
		"worker": {resources: &BotChatResources{CloseRun: func(context.Context) error { calls++; return closeErr }}},
	}}
	s.close()
	s.close()
	if calls != 1 || !errors.Is(s.cleanupErr, closeErr) {
		t.Fatalf("joined worker cleanup missing: calls=%d err=%v", calls, s.cleanupErr)
	}
}

func TestBotRunJoinWaitsForFactoryCleanup(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	entered, closing, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
	cleanupErr := errors.New("transport join failed")
	adapter, err := NewBotChatRuntimeAdapter(func(c context.Context, _ bot.RunRequest) (*BotChatResources, error) {
		close(entered)
		<-c.Done()
		return &BotChatResources{CloseRun: func(context.Context) error {
			close(closing)
			<-finish
			return cleanupErr
		}}, c.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	returned := make(chan error, 1)
	go func() {
		_, err := adapter.Start(ctx, req, func(context.Context, bot.RuntimeEvent) error { return nil })
		returned <- err
	}()
	<-entered
	if err := adapter.Cancel(ctx, req.Run.Lease); err != nil {
		t.Fatal(err)
	}
	<-closing
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := adapter.JoinRun(short, req.Run.Lease); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("premature join: %v", err)
	}
	wrong := req.Run.Lease
	wrong.Fence++
	if err := adapter.JoinRun(ctx, wrong); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatalf("foreign fence joined: %v", err)
	}
	close(finish)
	if err := <-returned; !errors.Is(err, cleanupErr) {
		t.Fatalf("cleanup error lost: %v", err)
	}
	if err := adapter.JoinRun(ctx, req.Run.Lease); !errors.Is(err, cleanupErr) {
		t.Fatalf("completed join error lost: %v", err)
	}
}
func TestBotProgressResumeDiscriminator(t *testing.T) {
	for _, raw := range []string{`{"kind":"bot_progress_v1"}`, `{"checkpoint":{"kind":"bot_progress_v1"}}`} {
		ctx, req, _ := botChatTestRequest(t)
		req.Run.Checkpoint = []byte(raw)
		adapter := &BotChatRuntimeAdapter{}
		_, err := adapter.resume(ctx, req, nil)
		if !errors.Is(err, store.ErrBotInvalid) {
			t.Fatalf("untrusted progress checkpoint was not rejected before approval decoding: %v", err)
		}
	}
	req := bot.RunRequest{Progress: &store.BotProgressState{}}
	if !botHasProgressCheckpoint(req) {
		t.Fatal("typed progress ignored")
	}
	req = bot.RunRequest{}
	req.Run.Checkpoint = []byte(`{"format":"approval_v1"}`)
	if botHasProgressCheckpoint(req) {
		t.Fatal("legacy checkpoint reinterpreted")
	}
	if err := botProgressActivationGuard(req); err != nil {
		t.Fatalf("legacy gated: %v", err)
	}
}
