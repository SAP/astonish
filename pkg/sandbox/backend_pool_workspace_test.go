package sandbox

import (
	"github.com/SAP/astonish/pkg/store"
	"testing"
)

type workspaceKindBackend struct{ Backend }

func (workspaceKindBackend) Kind() BackendKind { return BackendKindDocker }
func TestSessionWorkspaceTrustedWorkdir(t *testing.T) {
	p := NewBackendPool(workspaceKindBackend{}, ResourceLimits{}).(*backendPool)
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "files", OrgID: "local", ResourceScope: store.FileResourceUser, OwnerID: "alice", ResourceID: "11111111-1111-4111-8111-111111111111", Generation: "22222222-2222-4222-8222-222222222222"}
	if err := p.BindSessionWorkspaceAt(b.ResourceID, b, "/custom/work"); err != nil {
		t.Fatal(err)
	}
	if got := p.workspaces[b.ResourceID].MountPath; got != "/custom/work" {
		t.Fatal(got)
	}
	if err := p.BindSessionWorkspaceAt(b.ResourceID, b, "/other"); err == nil {
		t.Fatal("replaced mount path")
	}
	if err := p.BindSessionWorkspaceAt(b.ResourceID, b, "/custom/../private"); err == nil {
		t.Fatal("invalid mount accepted")
	}
}
