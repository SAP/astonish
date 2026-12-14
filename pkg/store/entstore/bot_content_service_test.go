package entstore

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestBotContentServiceRequiresInstalledRuntime(t *testing.T) {
	s := &Store{}
	scope := store.BotContentScope{OrgID: "org", TeamID: "team", OwnerID: uuid.NewString(), IntakeID: uuid.New()}
	if _, err := s.openBotServiceStaging(context.Background(), scope); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatalf("missing service: %v", err)
	}
	sign := func(sandbox.FileServiceGrant) (string, error) { return "", sandbox.ErrFileServiceDenied }
	if err := s.InstallBotContentFileService(&sandbox.FileServiceClient{}, "instance", "audience", sign); err != nil {
		t.Fatal(err)
	}
	if err := s.InstallBotContentFileService(&sandbox.FileServiceClient{}, "instance", "audience", sign); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("replacement allowed: %v", err)
	}
	content, err := s.openBotServiceStaging(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	defer content.Close()
	if _, ok := content.(*botServiceContent); !ok {
		t.Fatalf("unexpected host fallback: %T", content)
	}
}
func TestBotContentServiceExactScopeAndLegacyDenial(t *testing.T) {
	scope := store.BotContentScope{OrgID: "org", TeamID: "team", OwnerID: uuid.NewString(), IntakeID: uuid.New()}
	d, err := newBotServiceContent(context.Background(), scope, &sandbox.FileServiceClient{}, "instance", "audience", func(sandbox.FileServiceGrant) (string, error) { t.Fatal("must reject before signing"); return "", nil })
	if err != nil {
		t.Fatal(err)
	}
	ref := store.BotContentRef{Scope: scope, Key: "staged-v1/intake-1-" + uuid.NewString()}
	if _, _, err := serviceContentKey(ref); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatalf("adopted host ref: %v", err)
	}
	ref.Scope.IntakeID = uuid.New()
	if _, err := d.Open(context.Background(), ref, store.BotFileRange{}); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatalf("cross-resource read: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.Put(ctx, store.BotContentIntake, 1, 0, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled publication: %v", err)
	}
}
