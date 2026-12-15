package docker

import (
	"encoding/json"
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
  container) [ "$2" = run ] && [ "$3" = --rm ] && { [ -n "$MARKER_ERR" ] && { echo "$MARKER_ERR" >&2; exit 1; }; printf '%s\n' "$MARKER"; exit 0; }; exit 0;;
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
		"overlay for another session": func(t *testing.T, db *DockerBackend) {
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "old-layer")
			t.Setenv("VOLUME_EXISTS", "1")
			t.Setenv("MARKER", "version=1\nsession=55555555-5555-4555-8555-555555555555\nchain=@base,old-layer")
		},
		"current version missing fields": func(t *testing.T, db *DockerBackend) {
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID)
			raw := `{"version":1,"session_id":"` + adoptSession + `","type":"chat","template_id":"@base","layer_chain":[],"image":"x"}`
			if err := os.WriteFile(filepath.Join(db.upperPath(adoptSession), dockerSessionMetadataFile), []byte(raw), 0600); err != nil {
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

// assertOverlayKept fails if the retained overlay (volume or upper) was deleted.
func assertOverlayKept(t *testing.T, db *DockerBackend, log string) {
	t.Helper()
	if strings.Contains(readLog(t, log), "volume rm") {
		t.Fatal("overlay volume deleted")
	}
	if _, err := os.Stat(filepath.Join(db.upperPath(adoptSession), "keep-marker")); err != nil {
		t.Fatalf("overlay folder deleted: %v", err)
	}
}

func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission errors cannot be simulated as root")
	}
}

// Only proven data problems delete an overlay. Read failures, unknown
// versions, Docker/image failures and non-Chat data keep it and fail.
func TestChatOverlayKeptOnNonDataProblems(t *testing.T) {
	writeMeta := func(t *testing.T, db *DockerBackend, mutate func(map[string]any)) {
		writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "deleted-layer")
		path := filepath.Join(db.upperPath(adoptSession), dockerSessionMetadataFile)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]any{}
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		mutate(m)
		out, _ := json.Marshal(m)
		if err := os.WriteFile(path, out, 0600); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]struct {
		setup func(*testing.T, *DockerBackend)
		spec  func() sandbox.SessionSpec
	}{
		"unreadable metadata": {setup: func(t *testing.T, db *DockerBackend) {
			skipIfRoot(t)
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "deleted-layer")
			path := filepath.Join(db.upperPath(adoptSession), dockerSessionMetadataFile)
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(path, 0600) })
		}},
		"newer metadata version": {setup: func(t *testing.T, db *DockerBackend) {
			writeMeta(t, db, func(m map[string]any) { m["version"] = dockerSessionMetadataVersion + 1; m["layer_chain"] = nil })
		}},
		"unreadable layers directory": {setup: func(t *testing.T, db *DockerBackend) {
			skipIfRoot(t)
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "old-layer")
			if err := os.Chmod(db.cfg.LayersDir, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(db.cfg.LayersDir, 0755) })
		}},
		"bot home metadata": {setup: func(t *testing.T, db *DockerBackend) {
			writeMeta(t, db, func(m map[string]any) { m["bot_home"] = map[string]any{"ref": "home"} })
		}},
		"fleet metadata": {setup: func(t *testing.T, db *DockerBackend) {
			writeMeta(t, db, func(m map[string]any) { m["type"] = string(sandbox.SessionTypeFleet) })
		}},
		"incomplete bot home metadata": {setup: func(t *testing.T, db *DockerBackend) {
			writeMeta(t, db, func(m map[string]any) { m["bot_home"] = map[string]any{"ref": "home"}; m["image"] = "" })
		}},
		"workspace for another session": {
			setup: func(t *testing.T, db *DockerBackend) {
				writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "deleted-layer")
			},
			spec: func() sandbox.SessionSpec {
				s := adoptionSpec()
				w := *s.Workspace
				w.Binding.ResourceID = "44444444-4444-4444-8444-444444444444"
				s.Workspace = &w
				return s
			},
		},
		"empty layers directory": {setup: func(t *testing.T, db *DockerBackend) {
			// Layer storage not mounted yet: every layer, @base included, is ENOENT.
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "old-layer")
			if err := os.RemoveAll(db.cfg.LayersDir); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(db.cfg.LayersDir, 0755); err != nil {
				t.Fatal(err)
			}
		}},
		"base layer missing": {setup: func(t *testing.T, db *DockerBackend) {
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID)
			if err := os.RemoveAll(db.layerRootfs(sandbox.BaseTemplateID)); err != nil {
				t.Fatal(err)
			}
		}},
		"metadata owned by another user": {setup: func(t *testing.T, db *DockerBackend) {
			writeMeta(t, db, func(m map[string]any) { m["user_id"] = "mallory" })
		}},
		"marker image missing": {setup: func(t *testing.T, db *DockerBackend) {
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "old-layer")
			t.Setenv("VOLUME_EXISTS", "1")
			t.Setenv("MARKER_ERR", "Unable to find image 'current-image:latest' locally")
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			db, log := adoptionBackend(t)
			c.setup(t, db)
			spec := adoptionSpec()
			if c.spec != nil {
				spec = c.spec()
			}
			if _, err := db.CreateSession(t.Context(), spec); err == nil {
				t.Fatal("launch accepted over overlay it may not use")
			}
			assertOverlayKept(t, db, log)
		})
	}
}

func TestChatOverlayKeptForBotHomeRegistryRow(t *testing.T) {
	db, log := adoptionBackend(t)
	st, err := sandbox.NewLocalSessionStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db.cfg.Sessions = sandbox.NewSessionRegistryFromStore(st)
	if err := db.cfg.Sessions.PutSession(&store.SandboxSession{SessionID: adoptSession, Backend: "docker", BotHomeBinding: &store.BotHomeBinding{StorageKey: "home"}}); err != nil {
		t.Fatal(err)
	}
	writePreSharedMetadata(t, db, sandbox.BaseTemplateID)
	if err := os.WriteFile(filepath.Join(db.upperPath(adoptSession), dockerSessionMetadataFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateSession(t.Context(), adoptionSpec()); err == nil {
		t.Fatal("Chat launch accepted over a Bot-home overlay")
	}
	assertOverlayKept(t, db, log)
}

// A registry row recorded by another user is never adopted or deleted
// through a Chat launch, on either recovery path.
func TestChatOverlayKeptForForeignRegistryCreator(t *testing.T) {
	for name, setup := range map[string]func(*testing.T, *DockerBackend){
		"corrupt metadata": func(t *testing.T, db *DockerBackend) {
			writePreSharedMetadata(t, db, sandbox.BaseTemplateID)
			if err := os.WriteFile(filepath.Join(db.upperPath(adoptSession), dockerSessionMetadataFile), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
		},
		"layer chain only": func(t *testing.T, db *DockerBackend) {
			if err := os.MkdirAll(db.upperPath(adoptSession), 0700); err != nil {
				t.Fatal(err)
			}
			for f, v := range map[string]string{layerChainFile: "@base,deleted-layer\n", "keep-marker": "x"} {
				if err := os.WriteFile(filepath.Join(db.upperPath(adoptSession), f), []byte(v), 0600); err != nil {
					t.Fatal(err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, log := adoptionBackend(t)
			st, err := sandbox.NewLocalSessionStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			db.cfg.Sessions = sandbox.NewSessionRegistryFromStore(st)
			if err := db.cfg.Sessions.PutSession(&store.SandboxSession{SessionID: adoptSession, Backend: "docker", CreatedBy: "mallory"}); err != nil {
				t.Fatal(err)
			}
			setup(t, db)
			if _, err := db.CreateSession(t.Context(), adoptionSpec()); err == nil {
				t.Fatal("Chat launch accepted over another user's overlay")
			}
			assertOverlayKept(t, db, log)
		})
	}
}

func TestChatOverlayMarkerUsesCurrentImageWithoutPull(t *testing.T) {
	db, log := adoptionBackend(t)
	writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "old-layer")
	t.Setenv("VOLUME_EXISTS", "1")
	t.Setenv("MARKER", "version=1\nsession="+adoptSession+"\nchain=@base,old-layer")
	if _, err := db.CreateSession(t.Context(), adoptionSpec()); err != nil {
		t.Fatal(err)
	}
	out := readLog(t, log)
	if !strings.Contains(out, "--pull=never") || !strings.Contains(out, "current-image /overlay/.astonish-overlay-v1") {
		t.Fatalf("marker read may pull or use the historical image:\n%s", out)
	}
}

func TestChatOverlayMarkerAbsentIsUsable(t *testing.T) {
	db, log := adoptionBackend(t)
	writePreSharedMetadata(t, db, sandbox.BaseTemplateID, "old-layer")
	t.Setenv("VOLUME_EXISTS", "1")
	t.Setenv("MARKER_ERR", "/bin/cat: /overlay/.astonish-overlay-v1: No such file or directory")
	if _, err := db.CreateSession(t.Context(), adoptionSpec()); err != nil {
		t.Fatalf("pre-marker overlay refused: %v", err)
	}
	assertOverlayKept(t, db, log)
}
