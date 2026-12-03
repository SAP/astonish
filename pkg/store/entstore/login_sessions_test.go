package entstore

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestLoginSessionRotation(t *testing.T) {
	ctx := context.Background()
	s := newSQLitePlatformStoreForSessionIDs(t, ctx)
	user := &store.User{ID: uuid.NewString(), Email: "rotation@test.invalid", DisplayName: "Rotation", Status: "active"}
	org := &store.Organization{ID: uuid.NewString(), Name: "Rotation", Slug: "rotation", DBName: "rotation", Status: "active"}
	if err := s.Users().Create(ctx, user); err != nil {
		t.Fatal(err)
	}
	if err := s.Organizations().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	sessions := s.LoginSessions()
	fresh := func(hash string) *store.LoginSession {
		return &store.LoginSession{TokenHash: hash, UserID: user.ID, OrgID: org.ID, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	}
	t.Run("conditional_identity_and_expiry", func(t *testing.T) {
		for _, kind := range []string{"absent", "expired", "user", "org"} {
			old := fresh(kind)
			if kind != "absent" {
				if kind == "expired" {
					old.ExpiresAt = time.Now().Add(-time.Hour)
				}
				if err := sessions.Create(ctx, old); err != nil {
					t.Fatal(err)
				}
			}
			given := *old
			if kind == "user" {
				given.UserID = uuid.NewString()
			}
			if kind == "org" {
				given.OrgID = uuid.NewString()
			}
			next := given
			next.TokenHash = kind + "-next"
			next.ExpiresAt = time.Now().Add(time.Hour)
			if err := sessions.Rotate(ctx, &given, &next); !errors.Is(err, store.ErrLoginSessionRevoked) {
				t.Fatalf("%s: %v", kind, err)
			}
		}
	})
	t.Run("rollback_duplicate_replacement", func(t *testing.T) {
		old, next := fresh("rollback-old"), fresh("duplicate")
		if err := sessions.Create(ctx, old); err != nil {
			t.Fatal(err)
		}
		if err := sessions.Create(ctx, next); err != nil {
			t.Fatal(err)
		}
		if err := sessions.Rotate(ctx, old, next); err == nil {
			t.Fatal("expected duplicate failure")
		}
		live, err := sessions.Validate(ctx, old.TokenHash)
		if err != nil || live == nil {
			t.Fatalf("old session lost: %v", err)
		}
	})
	t.Run("concurrent_single_use", func(t *testing.T) {
		old := fresh("concurrent-old")
		if err := sessions.Create(ctx, old); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		results := make(chan error, 12)
		start := make(chan struct{})
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				results <- sessions.Rotate(ctx, old, fresh(fmt.Sprint("winner-", i)))
			}(i)
		}
		close(start)
		wg.Wait()
		close(results)
		wins := 0
		for err := range results {
			if err == nil {
				wins++
			}
		}
		if wins != 1 {
			t.Fatalf("winners=%d", wins)
		}
		live, err := sessions.Validate(ctx, old.TokenHash)
		if err != nil || live != nil {
			t.Fatalf("old row remains: %v", err)
		}
	})
	t.Run("idempotent_delete", func(t *testing.T) {
		if err := sessions.Delete(ctx, "absent-delete"); err != nil {
			t.Fatal(err)
		}
	})
}
