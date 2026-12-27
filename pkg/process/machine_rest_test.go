package process

import (
	"testing"
	"time"
)

// TestRestNeverParksARunningHandoff: Rest and WaitUser keep a run with a
// Running handoff Running (a waiting run is not recovered, so the attempt
// would be stranded); with no Running handoff they park it as before.
func TestRestNeverParksARunningHandoff(t *testing.T) {
	run := &Run{Status: RunRunning, Handoffs: []Handoff{{ID: "H-1", Status: HandoffRunning}}}
	run.Rest(time.Now())
	if run.Status != RunRunning {
		t.Fatalf("Rest parked a run with a running handoff: %s", run.Status)
	}
	if err := run.WaitUser(); err == nil || run.Status != RunRunning {
		t.Fatalf("WaitUser parked a run with a running handoff: %v %s", err, run.Status)
	}
	run.Handoffs[0].Status = HandoffDone
	run.Rest(time.Now())
	if run.Status != RunWaitingUser {
		t.Fatalf("Rest with nothing running: %s", run.Status)
	}
}
