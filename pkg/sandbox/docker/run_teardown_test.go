package docker

import (
	"context"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBotExecutorDockerDeletesImmutableID(t *testing.T) {
	dir := t.TempDir()
	runtime := filepath.Join(dir, "docker")
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + log + "'\nif [ \"$1\" = inspect ]; then echo 'Error: No such object: old' >&2; exit 1; fi\n"
	if err := os.WriteFile(runtime, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	b := &DockerBackend{}
	b.cfg.ContainerRuntimePath = runtime
	bid := uuid.New()
	r := store.BotExecutorReservation{BotID: bid, RunID: uuid.New(), Fence: 1, WorkerID: "worker", Generation: uuid.New(), CanonicalSessionID: "home", Home: store.BotHomeBinding{Backend: "docker", StorageKey: "home"}, HomeScope: store.BotExecutorHomeScope{BotID: bid.String(), UserID: "user"}}
	i := store.BotExecutorIdentity{Reservation: r, Backend: "docker", DeploymentLocator: b.executorDeployment(), ResourceName: containerName("home"), ResourceID: strings.Repeat("a", 64)}
	if err := b.RevokeBotRunExecutor(context.Background(), i); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "container rm --force "+i.ResourceID) || strings.Contains(string(raw), i.ResourceName) {
		t.Fatalf("not immutable ID teardown: %s", raw)
	}
}

func TestBotExecutorDockerRejectsMissingIdentity(t *testing.T) {
	b := &DockerBackend{}
	if err := b.VerifyBotRunExecutor(context.Background(), store.BotExecutorIdentity{}); err == nil {
		t.Fatal("missing physical identity accepted")
	}
}
func TestVerifySessionDestroyedPhysicalDockerResponse(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		gone         bool
	}{
		{"present", "echo container-id\n", false},
		{"absent", "echo 'Error: No such object: session' >&2\nexit 1\n", true},
		{"unavailable", "echo 'Cannot connect to Docker daemon' >&2\nexit 1\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "docker")
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.script), 0700); err != nil {
				t.Fatal(err)
			}
			b := &DockerBackend{}
			b.cfg.ContainerRuntimePath = path
			err := b.VerifySessionDestroyed(context.Background(), "exact-run")
			if (err == nil) != tc.gone {
				t.Fatalf("gone=%v error=%v", tc.gone, err)
			}
		})
	}
}
