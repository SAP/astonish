package docker

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Exercises the shipped producer and backend sink with disposable scoped volumes.
func TestHomeCommitHandshakeDockerLive(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_DOCKER") != "1" {
		t.Skip("explicit Docker opt-in required")
	}
	image := os.Getenv("ASTONISH_SANDBOX_IMAGE")
	if image == "" {
		t.Fatal("explicit existing local image required")
	}
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: "docker", SandboxImage: image}}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	h, err := db.EnsureBotHome(ctx, sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		c, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		if err := db.DeleteBotHome(c, h); err != nil {
			t.Error(err)
		}
	}()
	calls := 0
	write := func(path, body string) (*store.BotFileEntry, error) {
		return db.WriteBotHomeFile(ctx, h, store.BotFileWrite{Path: path, Body: strings.NewReader(body), SizeBytes: int64(len(body)), CreateOnly: true, BeforeCommit: func(commit func() error) error { calls++; return commit() }})
	}
	entry, err := write("proof.txt", "abc")
	if os.Getenv("ASTONISH_TEST_HOME_NODE_PROTOCOL") == "1" {
		if !errors.Is(err, sandbox.ErrBotHomeFileProtocol) || calls != 0 {
			t.Fatalf("node protocol accepted: commits=%d err=%v", calls, err)
		}
		return
	}
	if err != nil || calls != 1 || entry == nil {
		t.Fatalf("absent create: entry=%+v commits=%d err=%v", entry, calls, err)
	}
	_, err = write("proof.txt", "xyz")
	if !errors.Is(err, store.ErrBotConflict) || calls != 1 {
		t.Fatalf("existing create: commits=%d err=%v", calls, err)
	}
	stream, err := db.OpenBotHomeFile(ctx, h, "proof.txt", store.BotFileRange{})
	if err != nil {
		t.Fatal(err)
	}
	var body strings.Builder
	_, err = io.Copy(&body, stream)
	closeErr := stream.Close()
	if err != nil || closeErr != nil || body.String() != "abc" {
		t.Fatalf("existing bytes changed: %q %v %v", body.String(), err, closeErr)
	}
}
