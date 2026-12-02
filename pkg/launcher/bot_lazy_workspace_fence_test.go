package launcher

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"testing"
)

func TestBotWorkspaceLazyPreparationFencesAndReads(t *testing.T) {
	for _, scenario := range []string{"read", "write", "denied", "lease-lost"} {
		t.Run(scenario, func(t *testing.T) {
			f := newBotFactoryFixture(t)
			f.req.Bot.Home = store.BotHomeBinding{ID: uuid.New(), BotID: f.req.Bot.ID, Scope: f.req.Bot.Scope, Backend: "docker", StorageKey: "registered", Revision: 1}
			backend := &taskWorkspaceFake{}
			w := &BotTaskWorkspace{Backend: backend, Bots: f.services.PersonalBots, commitBarrier: func(_ context.Context, _ store.BotTaskMutation, commit func() error) error {
				if scenario == "denied" {
					return store.ErrBotForbidden
				}
				return commit()
			}}
			ctx := f.ctx
			m := store.BotTaskMutation{BotID: f.req.Bot.ID, Lease: f.req.Run.Lease}
			if scenario == "lease-lost" {
				m.Lease.Fence++
			}
			path := "tasks/" + uuid.NewString() + "/state/test"
			if scenario == "read" {
				if _, err := w.Read(ctx, f.req.Bot.ID, path, 1024); err != nil {
					t.Fatal(err)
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
		})
	}
}
