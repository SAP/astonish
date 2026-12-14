// Package secretenv keeps process-wide authority secrets out of the
// environments Astonish hands to child processes (agent shell commands, git,
// gh, browser helpers). A secret that grants cross-tenant authority, such as
// the file-service signing key, must never be observable through printenv in
// an agent-controlled process.
package secretenv

import (
	"os"
	"strings"
	"sync"
)

// FileServiceKey is the conventional environment name of the file-service
// signing key. It is always scrubbed, even when configuration names another
// variable.
const FileServiceKey = "ASTONISH_FILE_SERVICE_KEY"

var (
	mu    sync.RWMutex
	names = map[string]struct{}{FileServiceKey: {}}
)

// Register adds an environment variable name that must never reach a child
// process. Empty names are ignored.
func Register(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	mu.Lock()
	names[name] = struct{}{}
	mu.Unlock()
}

// Consume reads a secret from the environment, registers its name for
// scrubbing and removes it from this process's environment so later
// os.Environ() snapshots cannot leak it.
func Consume(name string) string {
	Register(name)
	v := os.Getenv(name)
	_ = os.Unsetenv(name)
	return v
}

// IsSecret reports whether name is a registered secret.
func IsSecret(name string) bool {
	mu.RLock()
	_, ok := names[name]
	mu.RUnlock()
	return ok
}

// Scrub returns env without registered secrets. Entries are KEY=VALUE.
func Scrub(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if IsSecret(k) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Environ is os.Environ() without registered secrets. Use it whenever a child
// process inherits the daemon environment.
func Environ() []string {
	return Scrub(os.Environ())
}

// UnsetAll removes every registered secret from this process environment so
// children started with a nil Env (which inherit os.Environ) cannot see them.
func UnsetAll() {
	mu.RLock()
	defer mu.RUnlock()
	for name := range names {
		_ = os.Unsetenv(name)
	}
}
