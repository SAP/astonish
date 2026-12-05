package entstore_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
)

func TestDeviceSessionStoreMultiReplicaClaimCompleteAndConsume(t *testing.T) {
	run := func(t *testing.T, dsn string, createTable bool) {
		t.Helper()
		ctx := context.Background()
		cfgA := entstore.Config{DSN: dsn, DataDir: t.TempDir()}
		cfgB := entstore.Config{DSN: dsn, DataDir: t.TempDir()}

		var replicaA, replicaB *entstore.Store
		var err error
		if createTable {
			_, replicaA, err = entstore.NewPlatformServices(ctx, cfgA)
			if err != nil {
				t.Fatalf("replicaA: %v", err)
			}
			defer replicaA.Close()
			if _, err := replicaA.PlatformDB().ExecContext(ctx, `
				CREATE TABLE IF NOT EXISTS device_sessions (
					device_code varchar PRIMARY KEY,
					state varchar NOT NULL UNIQUE,
					nonce varchar NOT NULL,
					provider_id varchar NOT NULL,
					client_type varchar NOT NULL DEFAULT 'cli',
					status varchar NOT NULL DEFAULT 'pending',
					error_message varchar NULL,
					result_data jsonb NULL,
					created_at timestamptz NOT NULL,
					expires_at timestamptz NOT NULL
				)
			`); err != nil {
				t.Fatalf("create table: %v", err)
			}
			_, replicaB, err = entstore.NewPlatformServices(ctx, cfgB)
			if err != nil {
				t.Fatalf("replicaB: %v", err)
			}
			defer replicaB.Close()
		} else {
			if err := entstore.BootstrapPlatform(ctx, cfgA, nil); err != nil {
				t.Fatalf("bootstrap sqlite: %v", err)
			}
			replicaA, err = entstore.New(ctx, cfgA)
			if err != nil {
				t.Fatalf("replicaA: %v", err)
			}
			defer replicaA.Close()
			replicaB, err = entstore.New(ctx, cfgB)
			if err != nil {
				t.Fatalf("replicaB: %v", err)
			}
			defer replicaB.Close()
		}

		storeA := entstore.NewDeviceSessionStore(replicaA.PlatformClient())
		storeB := entstore.NewDeviceSessionStore(replicaB.PlatformClient())
		stores := []*entstore.DeviceSessionStore{storeA, storeB}

		deviceCode := "dc-" + uuid.NewString()
		initialState := "st-" + uuid.NewString()
		now := time.Now()
		if err := storeA.Create(ctx, &entstore.DeviceSessionRow{
			DeviceCode: deviceCode,
			State:      initialState,
			Nonce:      "nonce-" + uuid.NewString(),
			ProviderID: uuid.NewString(),
			ClientType: "cli",
			Status:     "pending",
			ResultData: map[string]any{"security": map[string]any{"user_code": "ABCDEF123456", "pkce_verifier": "verifier-1"}},
			CreatedAt:  now,
			ExpiresAt:  now.Add(10 * time.Minute),
		}); err != nil {
			t.Fatalf("Create: %v", err)
		}

		// 1. Race 16 concurrent verification Claims across replicaA and replicaB.
		var verifyClaimWins atomic.Int32
		var verifyState string
		var mu sync.Mutex
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				next := "verified-" + uuid.NewString()
				ok, err := stores[idx%2].Claim(ctx, deviceCode, initialState, next, map[string]any{
					"security": map[string]any{"authorized": true, "user_code": "ABCDEF123456", "pkce_verifier": "verifier-1"},
				})
				if err == nil && ok {
					verifyClaimWins.Add(1)
					mu.Lock()
					verifyState = next
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
		if verifyClaimWins.Load() != 1 || verifyState == "" {
			t.Fatalf("expected 1 verify Claim winner across replicas, got %d", verifyClaimWins.Load())
		}

		// 2. Race 16 concurrent callback Claims across replicaA and replicaB.
		var callbackClaimWins atomic.Int32
		var callbackState string
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				next := "callback-" + uuid.NewString()
				ok, err := stores[idx%2].Claim(ctx, deviceCode, verifyState, next, map[string]any{
					"security": map[string]any{"authorized": true, "user_code": "ABCDEF123456", "pkce_verifier": "verifier-1"},
				})
				if err == nil && ok {
					callbackClaimWins.Add(1)
					mu.Lock()
					callbackState = next
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
		if callbackClaimWins.Load() != 1 || callbackState == "" {
			t.Fatalf("expected 1 callback Claim winner across replicas, got %d", callbackClaimWins.Load())
		}

		// 3. Complete with stale state must fail closed.
		if err := storeB.Complete(ctx, deviceCode, verifyState, "complete", "", map[string]any{"access_token": "stale"}); err == nil {
			t.Fatal("Complete with stale state succeeded")
		}

		// 4. Complete with winning callbackState succeeds once; second Complete fails because status is no longer pending.
		if err := storeB.Complete(ctx, deviceCode, callbackState, "complete", "", map[string]any{
			"access_token":  "multi-replica-access-token",
			"refresh_token": "multi-replica-refresh-token",
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if err := storeA.Complete(ctx, deviceCode, callbackState, "complete", "", map[string]any{
			"access_token": "second-complete-token",
		}); err == nil {
			t.Fatal("second Complete on already-completed row succeeded")
		}

		// 5. Race 16 concurrent Consume calls across replicaA and replicaB.
		var consumeWins atomic.Int32
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				row, err := stores[idx%2].Consume(ctx, deviceCode)
				if err == nil && row != nil && row.ResultData["access_token"] == "multi-replica-access-token" {
					consumeWins.Add(1)
				}
			}(i)
		}
		wg.Wait()
		if consumeWins.Load() != 1 {
			t.Fatalf("expected 1 Consume winner across replicas, got %d", consumeWins.Load())
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		dir := t.TempDir()
		dsn := "file:" + filepath.Join(dir, "platform.db") + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
		run(t, dsn, false)
	})

	t.Run("postgres", func(t *testing.T) {
		pgDSN := os.Getenv("ASTONISH_PG_SSO_DSN")
		if pgDSN == "" {
			t.Skip("ASTONISH_PG_SSO_DSN not set")
		}
		run(t, pgDSN, true)
	})
}
