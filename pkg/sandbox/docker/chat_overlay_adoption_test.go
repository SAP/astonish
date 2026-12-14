package docker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Chats created before shared storage keep their overlay (packages and files
// outside /workspace) and gain /workspace on the next message. An overlay whose
// data can never mount is deleted and the Chat continues on a fresh one.

const adoptSession = "33333333-3333-4333-8333-333333333333"

func adoptionBackend(t *testing.T) (*DockerBackend, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "log")
	binary := writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
case "$1" in
  inspect) echo 'No such container' >&2; exit 1;;
  version) echo 1.45; exit 0;;
  volume) [ "$2" = inspect ] && [ -n "$VOLUME_EXISTS" ] && exit 0; [ "$2" = inspect ] && { echo 'no such volume' >&2; exit 1; }; exit 0;;
  container) [ "$2" = run ] && [ "$3" = --rm ] && { printf '%s\n' "$MARKER"; exit 0; }; exit 0;;
esac`)
	t.Setenv("DOCKER_TEST_LOG", log)
	db := &DockerBackend{networkRegistry: map[string]bool{}, botStorage: &sandbox.BotFileService{Volume: "shared-files", StorageInstanceID: "files"}, cfg: Config{ContainerRuntimePath: binary, LayersDir: t.TempDir(), UppersDir: t.TempDir(), SandboxImage: "current-image"}}
	for _, layer := range []string{sandbox.BaseTemplateID, "old-layer"} {
		if err := os.MkdirAll(db.layerRootfs(layer), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return db, log
}

func adoptionSpec() sandbox.SessionSpec {
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "files", OrgID: "local", ResourceScope: store.FileResourceUser, OwnerID: "alice", ResourceID: adoptSession, Generation: "22222222-2222-4222-8222-222222222222"}
	return sandbox.SessionSpec{SessionID: adoptSession, Type: sandbox.SessionTypeChat, TemplateID: sandbox.BaseTemplateID, Workspace: &sandbox.SessionWorkspace{Binding: b, MountPath: "/workspace"}}
}

func writePreSharedMetadata(t *testing.T, db *DockerBackend, chain ...string) {
	t.Helper()
	m := &dockerSessionMetadata{Version: dockerSessionMetadataVersion, SessionID: adoptSession, Type: sandbox.SessionTypeChat, TemplateID: sandbox.BaseTemplateID, LayerChain: chain, Image: "historical-image"}
	if err := db.writeSessionMetadata(m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(db.upperPath(adoptSession), "keep-marker"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
}

func readLog(t *testing.T, log string) string {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestPreSharedChatOverlayAdoptsWorkspace(t *testing.T) {
	db, log := adoptionBackend(t)
	writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "old-layer")
	t.Setenv("VOLUME_EXISTS", "1")
	t.Setenv("MARKER", "version=1\nsession="+adoptSession+"\nchain=@base,old-layer")
	if _, err := db.CreateSession(t.Context(), adoptionSpec()); err != nil {
		t.Fatalf("pre-shared Chat refused: %v", err)
	}
	out := readLog(t, log)
	if strings.Contains(out, "volume rm") {
		t.Fatal("usable overlay deleted")
	}
	if !strings.Contains(out, "ASTONISH_LAYER_CHAIN=@base,old-layer") || !strings.Contains(out, "historical-image sleep infinity") {
		t.Fatalf("overlay not resumed on its recorded chain/image:\n%s", out)
	}
	if !strings.Contains(out, "target=/astonish/session-workspace") || !strings.Contains(out, "ASTONISH_SESSION_WORKSPACE=/workspace") {
		t.Fatalf("workspace not mounted over overlay:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(db.upperPath(adoptSession), "keep-marker")); err != nil {
		t.Fatal("overlay folder lost")
	}
	m, err := db.readSessionMetadata(adoptSession)
	if err != nil || m.Workspace == nil || *m.Workspace != *adoptionSpec().Workspace {
		t.Fatalf("workspace not persisted for later containers: %+v %v", m, err)
	}
}

func TestPreSharedLayerChainOnlyOverlayAdoptsWorkspace(t *testing.T) {
	db, log := adoptionBackend(t)
	if err := os.MkdirAll(db.upperPath(adoptSession), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(db.upperPath(adoptSession), layerChainFile), []byte("@base,old-layer\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateSession(t.Context(), adoptionSpec()); err != nil {
		t.Fatalf("pre-metadata Chat refused: %v", err)
	}
	out := readLog(t, log)
	if strings.Contains(out, "volume rm") || !strings.Contains(out, "ASTONISH_LAYER_CHAIN=@base,old-layer") || !strings.Contains(out, "ASTONISH_SESSION_WORKSPACE=/workspace") {
		t.Fatalf("overlay not resumed with workspace:\n%s", out)
	}
}

func TestUnusableChatOverlayIsDeletedAndChatContinues(t *testing.T) {
	for name, setup := range map[string]func(*testing.T, *DockerBackend){
		"missing lower layer": func(t *testing.T, db *DockerBackend) {
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "deleted-layer")
		},
		"corrupt metadata": func(t *testing.T, db *DockerBackend) {
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID)
			if err := os.WriteFile(filepath.Join(db.upperPath(adoptSession), dockerSessionMetadataFile), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
		},
		"different recorded chain": func(t *testing.T, db *DockerBackend) {
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "old-layer")
			t.Setenv("VOLUME_EXISTS", "1")
			t.Setenv("MARKER", "version=1\nsession="+adoptSession+"\nchain=@base,other-layer")
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, log := adoptionBackend(t)
			setup(t, db)
			if _, err := db.CreateSession(t.Context(), adoptionSpec()); err != nil {
				t.Fatalf("Chat blocked by unusable overlay: %v", err)
			}
			out := readLog(t, log)
			if !strings.Contains(out, "volume rm "+overlayVolumeName(adoptSession)) {
				t.Fatalf("unusable overlay retained:\n%s", out)
			}
			if _, err := os.Stat(filepath.Join(db.upperPath(adoptSession), "keep-marker")); !os.IsNotExist(err) {
				t.Fatal("unusable overlay folder retained")
			}
			if !strings.Contains(out, "ASTONISH_LAYER_CHAIN=@base --env") || !strings.Contains(out, "current-image sleep infinity") {
				t.Fatalf("fresh incarnation not on current template:\n%s", out)
			}
			if !strings.Contains(out, "ASTONISH_SESSION_WORKSPACE=/workspace") {
				t.Fatal("fresh incarnation lacks workspace")
			}
		})
	}
}

func TestUnboundLegacyAndBotRecoveryStillFailClosed(t *testing.T) {
	db, log := adoptionBackend(t)
	writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "deleted-layer")
	spec := adoptionSpec()
	spec.Workspace = nil
	if _, err := db.CreateSession(t.Context(), spec); err == nil {
		t.Fatal("unbound launch over broken overlay accepted")
	}
	if strings.Contains(readLog(t, log), "volume rm") {
		t.Fatal("unbound launch deleted storage")
	}
}
