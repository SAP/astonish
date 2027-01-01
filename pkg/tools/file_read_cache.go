package tools

import (
	"encoding/json"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultCacheFilePath = "/tmp/.astonish_read_cache.json"
	// maxCacheSize bounds entries for all agent sessions sharing a container.
	maxCacheSize = 500
)

// cacheFilePath is the path to the read cache file. Tests can override this.
var cacheFilePath = defaultCacheFilePath

// currentCaller identifies which agent session is making the current tool
// call ("<agent>@<session id>" from sandbox.NodeToolCaller, "" for local
// in-process calls). Set by ExecuteTool before dispatch. A package global is
// safe because each `astonish node` process serves one request at a time.
// Used to scope cache dedup and the edit guard so one session's read never
// produces "unchanged" for, or counts as seen by, another session.
var currentCaller string

// cacheCaller is the caller part of a cache key. "|" separates caller from
// path in keys, so it is replaced; an empty caller is "_".
func cacheCaller() string {
	if currentCaller == "" {
		return "_"
	}
	return strings.ReplaceAll(currentCaller, "|", "_")
}

// sessionScopedCaller reports whether the current caller names a session
// (sandboxed agent calls always do).
func sessionScopedCaller() bool {
	return strings.Contains(currentCaller, "@")
}

// callerOfKey returns the caller part of a cache key.
func callerOfKey(key string) string {
	if i := strings.IndexByte(key, '|'); i >= 0 {
		return key[:i]
	}
	return ""
}

// CacheEntry represents a single entry in the file read cache.
type CacheEntry struct {
	MtimeNs    int64  `json:"mtime_ns"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
	TotalLines int    `json:"total_lines"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
	Source     string `json:"source"` // "read", "edit", or "write"
	Verified   bool   `json:"verified"`
	AccessTime int64  `json:"access_time"` // unix nano for LRU eviction
}

// FileReadCache is the disk-persisted mtime-based read cache.
//
// Every sandbox tool call is a separate `astonish node` process, and parallel
// tool calls run at the same time. Each process loads the file, changes its
// copy and saves, so Save must not write that whole copy back: a parallel
// call's entries would be lost (a write_file entry dropped this way makes the
// next edit_file refuse with "you have not read"). The cache therefore records
// its own changes, and Save applies only those to the file's current content
// under an exclusive file lock.
type FileReadCache struct {
	mu      sync.Mutex
	Version int                   `json:"version"`
	Entries map[string]CacheEntry `json:"entries"`

	setKeys       map[string]bool // keys this copy set since load
	invalidated   []string        // paths this copy invalidated, in order
	allUnverified bool            // MarkAllUnverified was called
}

// buildCacheKey creates a cache key from caller, path, offset, and limit.
// Format: "caller|path:offset:limit" — the pipe separates caller from the
// path-based key. If caller is empty, defaults to "_".
func buildCacheKey(path string, offset, limit int) string {
	return cacheCaller() + "|" + path + ":" + strconv.Itoa(offset) + ":" + strconv.Itoa(limit)
}

// callerKeyPrefix is the key prefix of the current caller's entries. The
// must-read-before-edit guard only counts what this caller has seen: another
// agent's read says nothing about what is in this agent's context.
func callerKeyPrefix() string {
	return cacheCaller() + "|"
}

// parseCacheKeyPath extracts the path from a cache key.
func parseCacheKeyPath(key string) string {
	// Key format: "caller|/path/to/file:offset:limit"
	// Strip caller prefix
	if pipeIdx := strings.IndexByte(key, '|'); pipeIdx >= 0 {
		key = key[pipeIdx+1:]
	}
	// Now key is "/path/to/file:offset:limit"
	// Find the last two colons that are followed by numbers
	lastColon := strings.LastIndex(key, ":")
	if lastColon <= 0 {
		return key
	}
	secondLastColon := strings.LastIndex(key[:lastColon], ":")
	if secondLastColon <= 0 {
		return key
	}
	return key[:secondLastColon]
}

// LoadFileReadCache loads the cache from disk. Returns nil if the cache file
// doesn't exist or is corrupt (graceful degradation).
func LoadFileReadCache() *FileReadCache {
	data, err := os.ReadFile(cacheFilePath)
	if err != nil {
		// No cache file — create a new empty cache
		return &FileReadCache{
			Version: 1,
			Entries: make(map[string]CacheEntry),
		}
	}

	var cache FileReadCache
	if err := json.Unmarshal(data, &cache); err != nil {
		slog.Warn("file_read_cache: corrupt cache file, starting fresh", "error", err)
		return &FileReadCache{
			Version: 1,
			Entries: make(map[string]CacheEntry),
		}
	}
	if cache.Entries == nil {
		cache.Entries = make(map[string]CacheEntry)
	}
	return &cache
}

// Save persists the cache to disk atomically (write to temp + rename).
func (c *FileReadCache) Save() {
	c.mu.Lock()
	defer c.mu.Unlock()

	unlock := lockCacheFile(cacheFilePath + ".lock")
	defer unlock()
	c.mergeDiskLocked()

	// LRU eviction if over limit
	if len(c.Entries) > maxCacheSize {
		c.evictLocked()
	}

	data, err := json.Marshal(c)
	if err != nil {
		slog.Warn("file_read_cache: failed to marshal cache", "error", err)
		return
	}

	tmpPath := cacheFilePath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		slog.Warn("file_read_cache: failed to write temp cache file", "error", err)
		return
	}
	if err := os.Rename(tmpPath, cacheFilePath); err != nil {
		slog.Warn("file_read_cache: failed to rename cache file", "error", err)
		_ = os.Remove(tmpPath)
	}
}

// EditGuardActive reports whether edit_file must require a prior read, edit
// or write of the target by this caller. It is always active for a
// session-scoped caller, including one with no reads yet: a session whose
// first action is an edit has not seen the file, which is the case the guard
// exists for. For unscoped callers (local in-process tools, tests) it stays
// lenient until the caller has read something, as before.
func (c *FileReadCache) EditGuardActive() bool {
	if sessionScopedCaller() {
		return true
	}
	return c.HasAnyReadEntries()
}

// mergeDiskLocked rebases this copy's changes onto the file's current
// entries, so entries other processes saved since this copy was loaded are
// kept. Must be called with c.mu and the file lock held.
func (c *FileReadCache) mergeDiskLocked() {
	disk := LoadFileReadCache()
	merged := disk.Entries
	for _, path := range c.invalidated {
		for key := range merged {
			if parseCacheKeyPath(key) == path {
				delete(merged, key)
			}
		}
	}
	if c.allUnverified {
		for key, entry := range merged {
			entry.Verified = false
			merged[key] = entry
		}
	}
	for key := range c.setKeys {
		entry, ok := c.Entries[key]
		if !ok {
			continue
		}
		// Two copies set the same key: keep the newer entry, not the
		// later save.
		if d, exists := merged[key]; exists && d.AccessTime > entry.AccessTime {
			continue
		}
		merged[key] = entry
	}
	c.Entries = merged
	c.setKeys, c.invalidated, c.allUnverified = nil, nil, false
}

// Get retrieves a cache entry by key.
func (c *FileReadCache) Get(key string) (CacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.Entries[key]
	return entry, ok
}

// Set stores or updates a cache entry.
func (c *FileReadCache) Set(key string, entry CacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Update access time for LRU
	entry.AccessTime = timeNowUnixNano()
	c.Entries[key] = entry
	if c.setKeys == nil {
		c.setKeys = make(map[string]bool)
	}
	c.setKeys[key] = true
}

// HasSeenEntry reports whether the current caller has demonstrably observed the current
// contents of the given path this session — i.e. there is a cache entry whose
// source is "read", "edit", or "write". Used by the must-read-before-edit
// guard: a successful edit or write proves the agent knows the file's current
// content just as much as a read does, so a follow-up edit must not be blocked.
func (c *FileReadCache) HasSeenEntry(path string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := callerKeyPrefix()
	// An entry recorded for an older version of the file does not count:
	// another session's edit may have landed after this entry was saved
	// (the save order of parallel tool calls is not the edit order).
	var mtime int64
	if info, err := os.Stat(path); err == nil {
		mtime = info.ModTime().UnixNano()
	}
	for key, entry := range c.Entries {
		if !strings.HasPrefix(key, prefix) || parseCacheKeyPath(key) != path {
			continue
		}
		if mtime != 0 && entry.MtimeNs != 0 && entry.MtimeNs != mtime {
			continue
		}
		switch entry.Source {
		case "read", "edit", "write":
			return true
		}
	}
	return false
}

// HasAnyReadEntries checks if the cache has any entries with source="read".
// Used to determine if the cache is actively being used in an agent session.
// If no read entries exist, the must-read-before-edit guard is lenient.
func (c *FileReadCache) HasAnyReadEntries() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := callerKeyPrefix()
	for key, entry := range c.Entries {
		if strings.HasPrefix(key, prefix) && entry.Source == "read" {
			return true
		}
	}
	return false
}

// InvalidatePath removes all cache entries for the given path.
func (c *FileReadCache) InvalidatePath(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.Entries {
		if parseCacheKeyPath(key) == path {
			delete(c.Entries, key)
			delete(c.setKeys, key)
		}
	}
	c.invalidated = append(c.invalidated, path)
}

// MarkAllUnverified marks all entries as unverified (used after shell_command).
// On next read, unverified entries trigger a stat() check before returning cached.
func (c *FileReadCache) MarkAllUnverified() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.Entries {
		entry.Verified = false
		c.Entries[key] = entry
	}
	// Entries this copy set earlier are now unverified in c.Entries too, so
	// Save writes them back unverified.
	c.allUnverified = true
}

// evictLocked removes entries until we're at maxCacheSize. All sessions in a
// container share the cache and nothing removes a finished session's entries,
// so callers are evicted by their most recent access first: finished sessions
// go wholesale before an active session loses anything, and an active
// session only loses its own oldest entries when it alone exceeds the cap.
// Must be called with c.mu held.
func (c *FileReadCache) evictLocked() {
	if len(c.Entries) <= maxCacheSize {
		return
	}
	lastUse := map[string]int64{}
	for k, v := range c.Entries {
		if caller := callerOfKey(k); v.AccessTime > lastUse[caller] {
			lastUse[caller] = v.AccessTime
		}
	}
	type kv struct {
		key        string
		callerUse  int64
		accessTime int64
	}
	pairs := make([]kv, 0, len(c.Entries))
	for k, v := range c.Entries {
		pairs = append(pairs, kv{k, lastUse[callerOfKey(k)], v.AccessTime})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].callerUse != pairs[j].callerUse {
			return pairs[i].callerUse < pairs[j].callerUse
		}
		if pairs[i].accessTime != pairs[j].accessTime {
			return pairs[i].accessTime < pairs[j].accessTime
		}
		return pairs[i].key < pairs[j].key
	})

	toRemove := len(c.Entries) - maxCacheSize
	for i := 0; i < toRemove; i++ {
		delete(c.Entries, pairs[i].key)
	}
}

// timeNowUnixNano returns the current time in unix nanoseconds.
// Extracted as a variable to allow testing.
var timeNowUnixNano = func() int64 {
	return time.Now().UnixNano()
}
