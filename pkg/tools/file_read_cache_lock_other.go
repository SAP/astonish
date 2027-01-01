//go:build !unix

package tools

// lockCacheFile is a no-op where advisory file locks are unavailable; the
// sandbox node always runs on Linux.
func lockCacheFile(string) func() { return func() {} }
