package docker

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
)

// The fresh restore generation must be durably journaled before the shared
// file service allocates anything: a failed reservation leaves zero service
// requests and zero runtime commands.
func TestBotHomeRestoreJournalBeforeAllocation(t *testing.T) {
	s := sfaNewService(t)
	b, trace := sfaBackend(t, s)
	scope := sharedHomeTestScope()
	existing := sharedHomeTestBinding(t, b, s.client())
	sentinel := errors.New("journal write failed")
	var reserved *sandbox.BotHomeBinding
	h, err := b.CreateBotHomeRestoreTargetJournaled(context.Background(), scope, func(h *sandbox.BotHomeBinding) error { reserved = h; return sentinel })
	if !errors.Is(err, sentinel) || h != nil || reserved == nil || reserved.Ref == "" || reserved.Scope != scope || reserved.Equal(existing) {
		t.Fatalf("allocation ran before durable fresh reservation: %v %v %+v", h, err, reserved)
	}
	if grants := s.snapshot(); len(grants) != 0 {
		t.Fatalf("file service allocated before journal: %+v", grants)
	}
	sfaAssertNoDocker(t, trace)
}
