package entstore

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

// Exercise the actual router-owned pools, not just removal of cache entries.
// Opens are quiesced before shutdown, as required by Store.Close.
func TestStoreCloseClosesTenantPools(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := New(ctx, Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	pools := map[string]*sql.DB{"platform": s.platformDB}
	for _, slug := range []string{"close-first", "close-second"} {
		if err := s.ProvisionOrg(ctx, "", slug); err != nil {
			t.Fatal(err)
		}
		scoped, err := s.ForOrg(slug)
		if err != nil {
			t.Fatal(err)
		}
		org := scoped.(*orgDataStore)
		// Ensure failed assertions also clean up on the unfixed implementation.
		t.Cleanup(func() { _ = org.Close() })
		pools[slug+"/org"] = org.db
		for i := range 2 {
			teamSlug := fmt.Sprintf("team-%d", i)
			team := org.ForTeam(teamSlug)
			if team == nil {
				t.Fatal("ForTeam returned nil")
			}
			pools[slug+"/"+teamSlug] = team.(*teamDataStore).db
			userID := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
			personal := org.ForUser(userID)
			if personal == nil {
				t.Fatal("ForUser returned nil")
			}
			pools[slug+"/"+userID] = personal.(*personalDataStore).db
		}
	}
	for name, db := range pools {
		if err := db.PingContext(ctx); err != nil {
			t.Fatalf("%s not open before Close: %v", name, err)
		}
	}

	// Every concurrent caller must return only after owned pools are closed.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := s.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			for name, db := range pools {
				if err := db.PingContext(ctx); err == nil {
					t.Errorf("%s still accepts Ping after Close", name)
				}
				if got := db.Stats().OpenConnections; got != 0 {
					t.Errorf("%s has %d open connections after Close", name, got)
				}
			}
		})
	}
	wg.Wait()
	if err := s.Close(); err != nil {
		t.Errorf("repeat Close: %v", err)
	}
	s.orgClients.Range(func(key, _ any) bool {
		t.Errorf("organization %v retained after Close", key)
		return true
	})
}
