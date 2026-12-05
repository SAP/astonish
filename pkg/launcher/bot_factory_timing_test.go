package launcher

import (
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store/entstore"
)

// This calls the production factory via its adapter, without a Docker dependency.
// The fake confined filesystem and model isolate construction CPU from host I/O.
func TestBotFactoryConstructionTiming(t *testing.T) {
	f := newBotFactoryFixture(t)
	var spans []entstore.BotExecutionTiming
	f.ctx = entstore.WithBotExecutionObserver(f.ctx, func(v entstore.BotExecutionTiming) { spans = append(spans, v) })
	started := time.Now()
	r, err := f.construct(t)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Cleanup()
	t.Logf("factory elapsed=%s", time.Since(started))
	seen := make(map[entstore.BotExecutionStage]bool)
	for _, span := range spans {
		if span.Stage < BotStageFactoryScope || span.Stage > BotStageFactoryRecall {
			continue
		}
		seen[span.Stage] = true
		t.Logf("%s elapsed=%s result=%d", BotFactoryStageName(span.Stage), span.Duration, span.Result)
		if span.StartedAt.IsZero() || span.EndedAt.Before(span.StartedAt) || span.Result != entstore.BotStageSucceeded {
			t.Fatalf("invalid span: %+v", span)
		}
	}
	for stage := BotStageFactoryScope; stage <= BotStageFactoryDocuments; stage++ {
		if !seen[stage] {
			t.Errorf("missing %s timing", BotFactoryStageName(stage))
		}
	}
}
