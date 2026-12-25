package sandbox

import (
	"errors"
	"path"
	"strconv"
	"strings"
)

// BotHomeWorkspaceCommitBarrier runs the durable commit callback while the
// caller holds its authority locks. It is the file service's write barrier.
type BotHomeWorkspaceCommitBarrier func(commit func() error) error

// ErrBotHomeUnsupported reports that the persistent file service is not
// available on this platform or backend.
var ErrBotHomeUnsupported = errors.New("sandbox: persistent session files unsupported")

// BotHomeContentGCReport mirrors the conservative staging report for the private
// content-v1 namespace. It carries only counts: no paths, names or reference
// material leave the scoped Home.
type BotHomeContentGCReport struct {
	Referenced      int `json:"referenced"`
	Young           int `json:"young"`
	InFlight        int `json:"in_flight"`
	OldUnclassified int `json:"old_unclassified"`
	Removed         int `json:"removed"`
}

const MaxBotHomeArtifactBytes int64 = 16 << 20

// BotHomeContentPrefix is the private, server-selected namespace for immutable
// content objects inside a retained Home. Names within it are generated only by
// the compiled writers, so maintenance reclamation can validate them exactly.
const BotHomeContentPrefix = "content-v1/"

// botHomeContentKinds are the immutable object kinds the compiled writers may
// place in the private content namespace.
var botHomeContentKinds = map[string]bool{
	"document": true, "memory": true, "task": true, "skill": true,
	"evidence": true, "checkpoint": true, "artifact": true,
}

// ValidateBotHomeContentObjectName recognizes exactly one server-generated
// immutable object name, "<kind>-<revision>-<32 lowercase hex>", and returns its
// kind. Maintenance reclamation uses it to fail closed on any foreign layout
// before removing a single object.
func ValidateBotHomeContentObjectName(name string) (string, bool) {
	parts := strings.SplitN(name, "-", 3)
	if len(parts) != 3 {
		return "", false
	}
	kind, revision, id := parts[0], parts[1], parts[2]
	if !botHomeContentKinds[kind] {
		return "", false
	}
	n, err := strconv.ParseInt(revision, 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != revision {
		return "", false
	}
	if len(id) != 32 {
		return "", false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", false
		}
	}
	return kind, true
}

// ValidateBotHomeArtifactPath rejects aliases as well as traversal, so metadata
// has one canonical, platform-independent relative path.
func ValidateBotHomeArtifactPath(p string) error {
	if p == "" || p == "." || path.IsAbs(p) || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") || strings.ContainsAny(p, "\\\x00\r\n") {
		return errors.New("sandbox: invalid bot home artifact path")
	}
	return nil
}
