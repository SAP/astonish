package docker

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Capture only structural launch metadata in memory, never full CLI/env values.
type scopeCaptureBackend struct {
	sandbox.Backend
	storage *sandbox.BotFileService
	spec    sandbox.SessionSpec
}

func (b *scopeCaptureBackend) Kind() sandbox.BackendKind { return sandbox.BackendKindDocker }

// EnsureBotHome issues the validated shared-storage binding the real Docker
// backend would issue for this trusted scope; no legacy per-Bot volume exists.
func (b *scopeCaptureBackend) EnsureBotHome(_ context.Context, s sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error) {
	return b.storage.NewSessionBinding(s, sharedHomeTestSession, "")
}
func (b *scopeCaptureBackend) CreateSession(_ context.Context, s sandbox.SessionSpec) (*sandbox.Session, error) {
	b.spec = s
	return &sandbox.Session{SessionID: s.SessionID}, nil
}

// Shared bindings are managed compute: launch metadata is captured at lease
// acquisition, the only admission path for shared-storage sessions.
func (b *scopeCaptureBackend) AcquireComputeRun(_ context.Context, _ string, s sandbox.SessionSpec, _ sandbox.ComputeRunToken, _ *sandbox.ComputeRunToken) error {
	b.spec = s
	return nil
}
func (b *scopeCaptureBackend) TerminateComputeRun(context.Context, string, sandbox.ComputeRunToken) error {
	return nil
}
func (b *scopeCaptureBackend) DestroyComputeRun(context.Context, string, sandbox.ComputeRunToken) error {
	return nil
}
func (b *scopeCaptureBackend) StopComputeRun(context.Context, string, sandbox.ComputeRunToken) error {
	return nil
}
func (b *scopeCaptureBackend) VerifyComputeRunRevoked(context.Context, string, sandbox.ComputeRunToken) error {
	return nil
}
func (b *scopeCaptureBackend) BindComputeRunContext(ctx context.Context, _ sandbox.ComputeRunToken) context.Context {
	return ctx
}
func (b *scopeCaptureBackend) StartSession(context.Context, string) error        { return nil }
func (b *scopeCaptureBackend) WaitForSessionReady(context.Context, string) error { return nil }
func (b *scopeCaptureBackend) DestroySession(context.Context, string) error      { return nil }

func TestBotPoolDockerTrustedScope(t *testing.T) {
	for _, org := range []string{"owned-org", ""} {
		t.Run("org="+org, func(t *testing.T) {
			scope := sandbox.BotHomeScope{UserID: "owner", BotID: sharedHomeTestScope().BotID}
			if org != "" {
				scope.OrgID = org
				scope.TeamID = "owned-team"
			}
			db := &DockerBackend{}
			db.SetFileService(&sandbox.FileServiceClient{}, sfcInstance, sfcAudience, sfcVolume, sfcKey)
			b := &scopeCaptureBackend{storage: db.botStorage}
			p := sandbox.NewBackendPool(b, sandbox.ResourceLimits{})
			defer p.Cleanup()
			home, err := b.EnsureBotHome(t.Context(), scope)
			if err != nil {
				t.Fatal(err)
			}
			original := home.Clone()
			subpath, err := db.botStorage.PublicSubpath(original)
			if err != nil {
				t.Fatal(err)
			}
			if err := sandbox.BindBotHome(p, "physical-owner", home); err != nil {
				t.Fatal(err)
			}
			home.Scope.UserID = "client-claimed-owner"
			if _, err := p.(sandbox.ComputeRunPool).AcquireRun(t.Context(), "physical-owner"); err != nil {
				t.Fatal(err)
			}
			c := p.GetOrCreate("physical-owner")
			if err := c.EnsureReady("physical-owner"); err != nil {
				t.Fatal(err)
			}
			args := db.dockerRunArgs(b.spec, "owned-container", "base", "/owned/upper")
			for _, want := range []string{
				"--label=astonish.org=" + scope.OrgID,
				"--label=astonish.team=" + scope.TeamID,
				"--label=" + botHomeScopeLabel + "=" + scope.Key(),
				"--mount=type=volume,source=" + sfcVolume + ",target=" + botHomeMount + ",volume-subpath=" + subpath + ",volume-nocopy",
			} {
				if !slices.Contains(args, want) {
					t.Errorf("missing structural ownership argument %q", want)
				}
			}
			if b.spec.UserID != scope.UserID || !b.spec.BotHome.Equal(original) {
				t.Fatal("retained home identity changed")
			}
			if _, err := db.botStorage.Binding(home); err == nil {
				t.Fatal("client-mutated home still validates")
			}
			for _, arg := range args {
				if strings.Contains(arg, sfcVolume) && arg != "--mount=type=volume,source="+sfcVolume+",target="+botHomeMount+",volume-subpath="+subpath+",volume-nocopy" {
					t.Fatalf("shared root or foreign subtree mounted: %q", arg)
				}
			}
			if org != "" && !slices.Contains(args, "--network="+orgNetworkName(org)) {
				t.Fatal("missing tenant network")
			}
			if org == "" {
				for _, arg := range args {
					if len(arg) >= 10 && arg[:10] == "--network=" {
						t.Fatal("personal session acquired tenant network")
					}
				}
			}
		})
	}
}
