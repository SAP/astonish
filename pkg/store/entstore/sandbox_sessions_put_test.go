package entstore

import (
	"context"
	"testing"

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
