package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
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
	if runtime.GOOS == "windows" {
		t.Skip("the cache file lock is unix-only (the sandbox node runs on Linux)")
	}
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

// Within one copy, a later invalidation removes an entry set earlier, so the
// save does not write it back.
func TestFileReadCacheSetThenInvalidateInOneCopy(t *testing.T) {
	resetTestCache(t)
	prev := currentCaller
	currentCaller = "chat@dev"
	t.Cleanup(func() { currentCaller = prev })
	c := LoadFileReadCache()
	c.Set(buildCacheKey("/w/a.js", 1, 0), CacheEntry{Source: "read"})
	c.InvalidatePath("/w/a.js")
	c.Save()
	if _, ok := LoadFileReadCache().Get(buildCacheKey("/w/a.js", 1, 0)); ok {
		t.Fatal("entry set before the invalidation was saved")
	}
}

// Session A read a file; session B edited it and saved first; A's save then
// lands with its old read entry. That entry is for an older version of the
// file, so it no longer lets A edit without reading again.
func TestFileReadCacheStaleReadAfterOtherEditIsNotSeen(t *testing.T) {
	resetTestCache(t)
	prev := currentCaller
	t.Cleanup(func() { currentCaller = prev })
	path := filepath.Join(t.TempDir(), "a.js")
	os.WriteFile(path, []byte("one"), 0o644)
	info, _ := os.Stat(path)

	currentCaller = "chat@a"
	a := LoadFileReadCache()
	a.Set(buildCacheKey(path, 1, 0), CacheEntry{Source: "read", MtimeNs: info.ModTime().UnixNano(), Verified: true})

	later := info.ModTime().Add(2 * time.Second)
	os.WriteFile(path, []byte("two"), 0o644)
	os.Chtimes(path, later, later)
	currentCaller = "chat@b"
	b := LoadFileReadCache()
	b.InvalidatePath(path)
	b.Set(buildCacheKey(path, 1, 0), CacheEntry{Source: "edit", MtimeNs: later.UnixNano(), Verified: true})
	b.Save()

	currentCaller = "chat@a"
	a.Save() // lands last, re-adding A's old read entry
	if LoadFileReadCache().HasSeenEntry(path) {
		t.Fatal("a read of an older version counts as seen")
	}
	currentCaller = "chat@b"
	if !LoadFileReadCache().HasSeenEntry(path) {
		t.Fatal("the editing session's own entry must still count")
	}
}

// Two copies set the same key; the newer entry wins, not the later save.
func TestFileReadCacheSameKeyNewerEntryWins(t *testing.T) {
	resetTestCache(t)
	prev, oldNow := currentCaller, timeNowUnixNano
	t.Cleanup(func() { currentCaller, timeNowUnixNano = prev, oldNow })
	currentCaller = "chat@dev"
	var clock int64
	timeNowUnixNano = func() int64 { clock++; return clock }
	key := buildCacheKey("/w/a.js", 1, 0)
	older, newer := LoadFileReadCache(), LoadFileReadCache()
	older.Set(key, CacheEntry{Source: "read", TotalLines: 1})
	newer.Set(key, CacheEntry{Source: "read", TotalLines: 2})
	newer.Save()
	older.Save()
	if e, _ := LoadFileReadCache().Get(key); e.TotalLines != 2 {
		t.Fatalf("entry = %+v, want the newer one", e)
	}
}
