package launcher

import (
	"context"
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestBotWorkspaceLazyPreparationFencesAndReads(t *testing.T) {
	for _, scenario := range []string{"read", "write", "denied", "lease-lost"} {
		t.Run(scenario, func(t *testing.T) {
			f := newBotFactoryFixture(t)
			f.req.Bot.Home = store.BotHomeBinding{ID: uuid.New(), BotID: f.req.Bot.ID, Scope: f.req.Bot.Scope, Backend: "docker", StorageKey: "registered", Revision: 1}
			backend := &taskWorkspaceFake{}
			calls := 0
			w := &BotTaskWorkspace{Backend: backend, Bots: f.services.PersonalBots, PrepareMutation: func(context.Context) error {
				calls++
				if scenario == "denied" {
					return store.ErrBotForbidden
				}
				if scenario == "lease-lost" {
					f.req.Run.Lease.Fence++
				}
				return nil
			}, commitBarrier: func(_ context.Context, _ store.BotTaskMutation, commit func() error) error { return commit() }}
			ctx := f.ctx
			m := store.BotTaskMutation{BotID: f.req.Bot.ID, Lease: f.req.Run.Lease}
			path := "tasks/" + uuid.NewString() + "/state/test"
			if scenario == "read" {
				if _, err := w.Read(ctx, f.req.Bot.ID, path, 1024); err != nil {
					t.Fatal(err)
				}
				if calls != 0 {
					t.Fatal("read prepared compute")
				}
				return
			}
			err := w.Write(ctx, m, sandbox.BotHomeWorkspaceFile{Path: path, Data: []byte("retained")})
			if scenario == "write" {
				if err != nil || !backend.wrote {
					t.Fatalf("write: %v", err)
				}
			} else {
				if err == nil || backend.wrote {
					t.Fatalf("denied mutation: %v wrote=%v", err, backend.wrote)
				}
				if scenario == "denied" && !errors.Is(err, store.ErrBotForbidden) {
					t.Fatal(err)
				}
			}
			if calls != 1 {
				t.Fatalf("preparations=%d", calls)
			}
		})
	}
}
