package entstore

import (
	"context"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
)

// A paused (evicted) Kubernetes session releases its pod: Put with empty
// pod/node/container names must clear them, or SessionState keeps reading
// the deleted pod as the session's and resume never recreates it.
func TestSandboxSessionPutClearsReleasedNames(t *testing.T) {
	ctx := context.Background()
	ss := &teamSandboxSessionStore{client: newTeamClient(t)}
	rec := &store.SandboxSession{SessionID: "s1", ChatSessionID: "s1", Backend: "k8s", State: store.SandboxSessionStateRunning, PodName: "pod-1", NodeName: "node-1", ContainerName: "c-1"}
	if err := ss.Put(ctx, rec); err != nil {
		t.Fatal(err)
	}
	rec.State, rec.PodName, rec.NodeName, rec.ContainerName = store.SandboxSessionStateEvicted, "", "", ""
	if err := ss.Put(ctx, rec); err != nil {
		t.Fatal(err)
	}
	got, err := ss.Get(ctx, "s1")
	if err != nil || got == nil {
		t.Fatalf("get: %v %v", got, err)
	}
	if got.State != store.SandboxSessionStateEvicted || got.PodName != "" || got.NodeName != "" || got.ContainerName != "" {
		t.Fatalf("released names kept: %+v", got)
	}
	rec.State, rec.PodName = store.SandboxSessionStateCreating, "pod-2"
	if err := ss.Put(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if got, _ = ss.Get(ctx, "s1"); got.PodName != "pod-2" {
		t.Fatalf("pod name not set: %+v", got)
	}
}

// The idle pause is written to its own column only: a resume committed on
// another replica in between (state running, a new pod) is not overwritten,
// and a later whole-row Put with a stale copy neither drops nor resurrects it.
// The preview generation is owned the same way.
func TestSandboxSessionOwnedColumns(t *testing.T) {
	ctx := context.Background()
	ss := &teamSandboxSessionStore{client: newTeamClient(t)}
	rec := &store.SandboxSession{SessionID: "s1", ChatSessionID: "s1", Backend: "k8s", State: store.SandboxSessionStateEvicted}
	if err := ss.Put(ctx, rec); err != nil {
		t.Fatal(err)
	}
	stale, _ := ss.Get(ctx, "s1")
	// Another replica resumes.
	resumed := *stale
	resumed.State, resumed.PodName, resumed.ContainerName = store.SandboxSessionStateRunning, "pod-2", "c-2"
	if err := ss.Put(ctx, &resumed); err != nil {
		t.Fatal(err)
	}
	// The sweep records its pause afterwards: only idle_paused_at changes.
	at := time.Now().UTC().Truncate(time.Second)
	if err := ss.SetIdlePausedAt(ctx, "s1", &at); err != nil {
		t.Fatal(err)
	}
	got, _ := ss.Get(ctx, "s1")
	if got.State != store.SandboxSessionStateRunning || got.PodName != "pod-2" || got.ContainerName != "c-2" || got.IdlePausedAt == nil {
		t.Fatalf("idle pause rewrote the resumed row: %+v", got)
	}
	gen, err := ss.BumpPreviewGeneration(ctx, "s1")
	if err != nil || gen != 1 {
		t.Fatalf("bump = %d %v", gen, err)
	}
	// A whole-row Put with the stale copy (no idle pause, generation 0).
	stale.State, stale.PodName = store.SandboxSessionStateRunning, "pod-2"
	if err := ss.Put(ctx, stale); err != nil {
		t.Fatal(err)
	}
	got, _ = ss.Get(ctx, "s1")
	if got.IdlePausedAt == nil || got.PreviewGeneration != 1 {
		t.Fatalf("Put undid owned columns: idle=%v gen=%d", got.IdlePausedAt, got.PreviewGeneration)
	}
	if err := ss.SetIdlePausedAt(ctx, "s1", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ = ss.Get(ctx, "s1"); got.IdlePausedAt != nil {
		t.Fatal("idle pause not cleared")
	}
	if err := ss.SetIdlePausedAt(ctx, "missing", &at); err != nil {
		t.Fatalf("missing row: %v", err)
	}
}
