package tools

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Parallel tool calls run as separate node processes that each load, change
// and save the cache. A later save must not drop entries another call saved
// in between: in a factory run, a write_file entry lost this way made the next
// edit_file refuse with "you have not read".
func TestFileReadCacheSaveKeepsParallelEntries(t *testing.T) {
	resetTestCache(t)
	prev := currentCaller
	currentCaller = "chat@dev"
	t.Cleanup(func() { currentCaller = prev })

	a := LoadFileReadCache() // call 1: write_file ui.test.js
	b := LoadFileReadCache() // call 2: write_file server.test.js, loaded before call 1 saved
	a.Set(buildCacheKey("/w/ui.test.js", 1, 0), CacheEntry{Source: "write", Verified: true})
	a.Save()
	b.Set(buildCacheKey("/w/server.test.js", 1, 0), CacheEntry{Source: "write", Verified: true})
	b.Save()

	got := LoadFileReadCache()
	for _, p := range []string{"/w/ui.test.js", "/w/server.test.js"} {
		if !got.HasSeenEntry(p) {
			t.Errorf("entry for %s lost after parallel saves", p)
		}
	}
}

func TestFileReadCacheSaveAppliesInvalidationAndUnverified(t *testing.T) {
	resetTestCache(t)
	prev := currentCaller
	currentCaller = "chat@dev"
	t.Cleanup(func() { currentCaller = prev })

	seed := LoadFileReadCache()
	seed.Set(buildCacheKey("/w/a.js", 1, 0), CacheEntry{Source: "read", Verified: true})
	seed.Set(buildCacheKey("/w/b.js", 1, 0), CacheEntry{Source: "read", Verified: true})
	seed.Save()

	edit := LoadFileReadCache()
	other := LoadFileReadCache()
	edit.InvalidatePath("/w/a.js")
	edit.Set(buildCacheKey("/w/a.js", 1, 0), CacheEntry{Source: "edit", Verified: true})
	edit.Save()
	// A stale copy that still holds the old read entry for a.js must not
	// bring it back; its shell_command still marks everything unverified.
	other.MarkAllUnverified()
	other.Save()

	got := LoadFileReadCache()
	e, ok := got.Get(buildCacheKey("/w/a.js", 1, 0))
	if !ok || e.Source != "edit" {
		t.Fatalf("a.js entry = %+v, %v; want the edit entry", e, ok)
	}
	for k, e := range got.Entries {
		if e.Verified {
			t.Errorf("%s still verified after MarkAllUnverified", k)
		}
	}
}

func TestFileReadCacheConcurrentSaves(t *testing.T) {
	resetTestCache(t)
	prev := currentCaller
	currentCaller = "chat@dev"
	t.Cleanup(func() { currentCaller = prev })

	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := LoadFileReadCache()
			c.Set(buildCacheKey(filepath.Join("/w", strings.Repeat("x", i+1)), 1, 0), CacheEntry{Source: "write"})
			c.Save()
		}(i)
	}
	wg.Wait()
	if got := len(LoadFileReadCache().Entries); got != n {
		t.Fatalf("entries = %d, want %d", got, n)
	}
	if _, err := os.Stat(cacheFilePath + ".lock"); err != nil {
		t.Fatalf("lock file: %v", err)
	}
}
