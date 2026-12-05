package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
)

func TestBotWorkerOperationErrorPreservesConflict(t *testing.T) {
	if got := botWorkerOperationError("supervisor execute", nil); got != nil {
		t.Fatalf("successful operation returned %v", got)
	}
	for _, operation := range []string{"supervisor execute", "complete employee schedule", "confirm cancelled run", "reconcile authorized operations", "reconcile publications"} {
		t.Run(operation, func(t *testing.T) {
			got := botWorkerOperationError(operation, store.ErrBotConflict)
			if !errors.Is(got, store.ErrBotConflict) || !strings.Contains(got.Error(), operation) {
				t.Fatalf("lost operation or conflict identity: %v", got)
			}
		})
	}
}
