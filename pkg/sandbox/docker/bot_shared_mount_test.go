package docker

import (
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestBotSharedPublicMount(t *testing.T) {
	db := &DockerBackend{}
	db.SetFileService(&sandbox.FileServiceClient{}, "files-test", "files", "shared-volume", nil)
	h, err := db.botStorage.NewSessionBinding(sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}, uuid.NewString(), "")
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(db.dockerRunArgs(sandbox.SessionSpec{BotHome: h}, "test", "base", "/tmp/upper"), " ")
	if !strings.Contains(args, "source=shared-volume") || !strings.Contains(args, "volume-subpath=v1/orgs/") || !strings.Contains(args, "/public,volume-nocopy") || strings.Contains(args, botPrivateMount) {
		t.Fatal(args)
	}
}
