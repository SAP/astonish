package launcher

import (
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
)

// Shared-storage Chat sessions only persist and serve the mounted workspace, so
// the agent must be told to work there; otherwise files written to /root are
// invisible to the file viewer.
func TestChatSandboxWorkspaceDirFollowsSharedBinding(t *testing.T) {
	shared := &store.FileStorageBinding{Adapter: store.SharedFilesV1}
	legacy := &store.FileStorageBinding{Adapter: store.LegacyChatSandboxV1}
	openshell := &config.AppConfig{}
	openshell.Sandbox.Backend = "openshell"
	for _, tc := range []struct {
		name string
		cfg  ChatFactoryConfig
		want string
	}{
		{"shared default mount", ChatFactoryConfig{SessionWorkspaceBinding: shared}, "/workspace"},
		{"shared custom mount", ChatFactoryConfig{SessionWorkspaceBinding: shared, SessionWorkspaceMountPath: "/data"}, "/data"},
		{"shared beats openshell home", ChatFactoryConfig{AppConfig: openshell, SessionWorkspaceBinding: shared}, "/workspace"},
		{"legacy keeps home", ChatFactoryConfig{SessionWorkspaceBinding: legacy}, "/root"},
		{"unbound keeps home", ChatFactoryConfig{}, "/root"},
		{"openshell unbound", ChatFactoryConfig{AppConfig: openshell}, "/sandbox"},
		{"code mode ignores binding", ChatFactoryConfig{CodeMode: true, SessionWorkspaceBinding: shared}, "/root"},
	} {
		if got := chatSandboxWorkspaceDir(&tc.cfg); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}
