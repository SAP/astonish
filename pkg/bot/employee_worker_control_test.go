package bot

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
)

type controlContractStub struct{ EmployeeWorkerControlService }

func TestEmployeeWorkerControlContextAndCompatibility(t *testing.T) {
	service := &controlContractStub{}
	ctx := WithEmployeeWorkerControlService(context.Background(), service)
	copied := WithEmployeeWorkerControlServiceFromContext(context.Background(), ctx)
	if EmployeeWorkerControlServiceFromContext(copied) != service || EmployeeWorkerControlServiceFromContext(nil) != nil || EmployeeChatServiceFromContext(ctx) != nil { //nolint:staticcheck // SA1012: intentional nil-context contract verifies no worker-control capability.
		t.Fatal("capability crossed interfaces")
	}
	if WithEmployeeWorkerControlServiceFromContext(ctx, context.Background()) != ctx {
		t.Fatal("lost context")
	}
	original := &RunRequest{}
	ctx = WithEmployeeWorkerInvocation(ctx, EmployeeWorkerInvocation{FunctionCallID: "trusted-call", OriginalRun: original})
	v, ok := EmployeeWorkerInvocationFromContext(ctx)
	if !ok || v.OriginalRun != original {
		t.Fatal("lost original run")
	}
	if _, ok := EmployeeWorkerInvocationFromContext(context.Background()); ok {
		t.Fatal("minted authority")
	}
	raw, _ := json.Marshal(EmployeeChatRequest{WorkerID: "worker", Message: "hello"})
	if string(raw) != `{"worker_id":"worker","message":"hello"}` {
		t.Fatalf("legacy JSON: %s", raw)
	}
}
func TestEmployeeWorkerControlRequestBounds(t *testing.T) {
	cases := []struct {
		name  string
		value interface{ Validate() error }
		valid bool
	}{
		{"start", EmployeeWorkerStartRequest{Message: "work"}, true},
		{"blank", EmployeeWorkerStartRequest{Message: " "}, false},
		{"oversize", EmployeeWorkerStartRequest{Message: strings.Repeat("x", store.BotWorkerControlMaxMessageBytes+1)}, false},
		{"invalid-utf8", EmployeeWorkerStartRequest{Message: string([]byte{0xff})}, false},
		{"observe", EmployeeWorkerObserveRequest{WorkerID: "w", ExpectedSequence: 1}, true},
		{"negative", EmployeeWorkerObserveRequest{WorkerID: "w", ExpectedSequence: -1}, false},
		{"steer", EmployeeWorkerSteerRequest{WorkerID: "w", ExpectedSequence: 2, Message: "fix"}, true},
		{"continue", EmployeeWorkerContinueRequest{WorkerID: "w", ExpectedSequence: 2, Message: "try method B"}, true},
		{"stop", EmployeeWorkerStopRequest{WorkerID: "w", ExpectedSequence: 2}, true},
		{"missing-worker", EmployeeWorkerStopRequest{}, false},
		{"wait", EmployeeWorkerAwaitRequest{WorkerID: "w", Condition: EmployeeWorkerWaitBoundary, WaitMillis: 30000}, true},
		{"wait-unbounded", EmployeeWorkerAwaitRequest{WorkerID: "w", Condition: EmployeeWorkerWaitBoundary, WaitMillis: 30001}, false},
		{"wait-invalid", EmployeeWorkerAwaitRequest{WorkerID: "w", Condition: "anything", WaitMillis: 1}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := c.value.Validate(); (err == nil) != c.valid {
				t.Fatal(err)
			}
		})
	}
}
func TestEmployeeWorkerControlWaitConditions(t *testing.T) {
	r := EmployeeWorkerAwaitRequest{WorkerID: "w", ExpectedSequence: 2, Condition: EmployeeWorkerWaitBoundary, WaitMillis: 10}
	s := EmployeeWorkerSnapshot{WorkerID: "w", Sequence: 3, Lifecycle: store.BotWorkerParked, Settlement: store.BotWorkerEffectsKnown}
	if !r.SatisfiedBy(s) {
		t.Fatal("settled boundary not recognized")
	}
	s.Settlement = store.BotWorkerEffectsUnknown
	if r.SatisfiedBy(s) {
		t.Fatal("unknown safe boundary")
	}
	r.Condition = EmployeeWorkerWaitTerminal
	s.Lifecycle = store.BotWorkerFenced
	if !r.SatisfiedBy(s) {
		t.Fatal("fenced wait hangs")
	}
	s.WorkerID = "another"
	if r.SatisfiedBy(s) {
		t.Fatal("wrong worker")
	}
	s.WorkerID = "w"
	s.Sequence = 2
	if r.SatisfiedBy(s) {
		t.Fatal("stale snapshot")
	}
}
