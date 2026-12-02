package docker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reflect"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestRetainedWorkspaceAttachment(t *testing.T) {
	h := &sandbox.BotHomeBinding{Backend: sandbox.BackendKindDocker, Scope: sandbox.BotHomeScope{UserID: "owner", BotID: uuid.NewString()}, Ref: "astonish-bot-home-test"}
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	wrapper := filepath.Join(dir, "docker")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + trace + "'\necho 'Error: No such volume' >&2\nexit 1\n"
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: wrapper, SandboxImage: "existing-image"}}
	_, _, _, err := db.borrowExistingHomeAttachment(t.Context(), h, true, true, true)
	if err == nil {
		t.Fatal("missing private storage admitted")
	}
	raw, e := os.ReadFile(trace)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(raw), "create") || strings.Contains(string(raw), "start") {
		t.Fatalf("missing storage provisioned: %s", raw)
	}
}

func TestBotRunExecutorAdmittedTemplate(t *testing.T) {
	dir := t.TempDir()
	db := &DockerBackend{cfg: Config{LayersDir: dir, SandboxImage: "outer"}}
	for _, id := range []string{"base", "new"} {
		if err := os.MkdirAll(db.layerRootfs(id), 0700); err != nil {
			t.Fatal(err)
		}
	}
	h := &sandbox.BotHomeBinding{Backend: sandbox.BackendKindDocker, Scope: sandbox.BotHomeScope{UserID: "owner", BotID: uuid.NewString()}, Ref: "home"}
	s := sandbox.SessionSpec{SessionID: "canonical", Type: sandbox.SessionTypeChat, BotHome: h, UserID: "owner", TemplateID: "base", LayerChain: []string{"base"}, Image: "outer"}
	m := newDockerSessionMetadata(s)
	if err := db.validateBotExecutorRecipe(m, s); err != nil {
		t.Fatal(err)
	}
	// Compatible retained uppers admit newly authorized limits and environment;
	// recovery reads the refreshed recipe, not predecessor operational values.
	fresh := s
	fresh.Env = map[string]string{"NEW_SECRET": "fresh"}
	fresh.Limits = sandbox.ResourceLimits{CPUs: 2, MemoryMiB: 1024}
	fresh.Labels = map[string]string{"generation": "new"}
	if err := db.validateBotExecutorRecipe(m, fresh); err != nil {
		t.Fatal(err)
	}
	recovered, err := db.recoverySpec(newDockerSessionMetadata(fresh), fresh, true)
	if err != nil || !reflect.DeepEqual(recovered.Env, fresh.Env) || recovered.Limits != fresh.Limits || !reflect.DeepEqual(recovered.Labels, fresh.Labels) {
		t.Fatalf("fresh admission lost: %+v %v", recovered, err)
	}
	for _, mode := range []string{"template", "chain", "image", "owner", "home", "canonical"} {
		t.Run(mode, func(t *testing.T) {
			v := s
			switch mode {
			case "template":
				v.TemplateID = "new"
			case "chain":
				v.LayerChain = []string{"new"}
			case "image":
				v.Image = "new"
			case "owner":
				copy := *m
				copy.UserID = "foreign"
				if db.validateBotExecutorRecipe(&copy, v) == nil {
					t.Fatal("foreign owner admitted")
				}
				return
			case "home":
				v.BotHome = h.Clone()
				v.BotHome.Ref = "foreign"
			case "canonical":
				v.SessionID = "foreign"
			}
			if err := db.validateBotExecutorRecipe(m, v); err == nil || !strings.Contains(err.Error(), "incompatible") {
				t.Fatalf("incompatible recipe admitted: %v", err)
			}
		})
	}
}

func TestBotRunExecutorAdmittedTemplateUnknownOverlay(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "docker")
	trace := filepath.Join(dir, "trace")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+trace+"'\necho 'Error: No such container' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: wrapper, LayersDir: dir, UppersDir: filepath.Join(dir, "uppers"), SandboxImage: "outer"}}
	if err := os.MkdirAll(db.layerRootfs("base"), 0700); err != nil {
		t.Fatal(err)
	}
	botID := uuid.New()
	r := store.BotExecutorReservation{BotID: botID, RunID: uuid.New(), Generation: uuid.New(), Fence: 1, WorkerID: "worker", CanonicalSessionID: "canonical", Home: store.BotHomeBinding{Backend: "docker", StorageKey: "home"}, HomeScope: store.BotExecutorHomeScope{UserID: "owner", BotID: botID.String()}}
	if err := os.MkdirAll(db.upperPath(r.CanonicalSessionID), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(db.upperPath(r.CanonicalSessionID), layerChainFile)
	if err := os.WriteFile(path, []byte("base"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := sandbox.WithBotExecutorSessionSpec(t.Context(), sandbox.SessionSpec{TemplateID: "base", LayerChain: []string{"base"}, Image: "outer"})
	committed := false
	id, err := db.PrepareBotRunExecutor(ctx, r, func(submit func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error) {
		committed = true
		return submit()
	})
	if err == nil || id != nil || committed || !strings.Contains(err.Error(), "incompatible unknown") {
		t.Fatalf("unknown overlay admitted: %+v %v committed=%v", id, err, committed)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "base" {
		t.Fatal("overlay recipe changed", err)
	}
	raw, err = os.ReadFile(trace)
	if err != nil || strings.Contains(string(raw), "create") || strings.Contains(string(raw), "start") {
		t.Fatalf("rejected overlay started compute: %s %v", raw, err)
	}
}

func TestRetainedWorkspaceAttachmentCleanupIdentity(t *testing.T) {
	for _, mode := range []string{"owned", "replacement", "outage"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			wrapper, marker := filepath.Join(dir, "docker"), filepath.Join(dir, "removed")
			h := &sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{UserID: "owner", BotID: "bot"}}
			id := "original"
			if mode == "replacement" {
				id = "replacement"
			}
			inspect := "printf '%s\\n' '{\"Id\":\"" + id + "\",\"Config\":{\"Labels\":{\"" + botHomeReaderLabel + "\":\"owned\",\"" + botHomeScopeLabel + "\":\"" + h.Scope.Key() + "\"}}}'; exit 0"
			if mode == "outage" {
				inspect = "echo 'daemon unavailable' >&2; exit 1"
			}
			script := "#!/bin/sh\nif [ \"$1\" = inspect ]; then " + inspect + "; fi\nprintf '%s' \"$*\" > '" + marker + "'\n"
			if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			attachment := &existingHomeFiles{db: &DockerBackend{cfg: Config{ContainerRuntimePath: wrapper}}, binding: h, name: "owned", target: "original"}
			err := attachment.Close()
			if (err == nil) != (mode == "owned") {
				t.Fatalf("cleanup result: %v", err)
			}
			raw, readErr := os.ReadFile(marker)
			if mode == "owned" {
				if readErr != nil || string(raw) != "rm -fv original" {
					t.Fatalf("not exact ID cleanup: %s %v", raw, readErr)
				}
			} else if !os.IsNotExist(readErr) {
				t.Fatal("replacement or outage removed storage attachment")
			}
		})
	}
}

func TestBotHomeHelperInspectionFailures(t *testing.T) {
	for _, tc := range []struct {
		name, state                                   string
		foreign, removeFailure, wantError, wantRemove bool
	}{
		{name: "success", state: `{"Running":false,"ExitCode":0}`, wantRemove: true},
		{name: "nonzero", state: `{"Running":false,"ExitCode":9}`, wantError: true, wantRemove: true},
		{name: "running", state: `{"Running":true,"ExitCode":0}`, wantError: true, wantRemove: true},
		{name: "missing-state", state: `null`, wantError: true, wantRemove: true},
		{name: "missing-code", state: `{"Running":false}`, wantError: true, wantRemove: true},
		{name: "foreign", state: `{"Running":false,"ExitCode":0}`, foreign: true, wantError: true},
		{name: "remove-failure", state: `{"Running":false,"ExitCode":0}`, removeFailure: true, wantError: true, wantRemove: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "removed")
			wrapper := filepath.Join(dir, "docker")
			scope := "scope"
			if tc.foreign {
				scope = "foreign"
			}
			payload := `{"labels":{"` + botHomeReaderLabel + `":"owned","` + botHomeScopeLabel + `":"` + scope + `"},"state":` + tc.state + `}`
			status := "0"
			if tc.removeFailure {
				status = "9"
			}
			script := "#!/bin/sh\nif [ \"$1\" = inspect ]; then printf '%s\\n' '" + payload + "'; exit 0; fi\nprintf removed > '" + marker + "'\nexit " + status + "\n"
			if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			db := &DockerBackend{cfg: Config{ContainerRuntimePath: wrapper}}
			err := db.finishBotHomeHelper(t.Context(), "owned", "scope", true)
			if (err != nil) != tc.wantError {
				t.Fatalf("error=%v", err)
			}
			_, err = os.Stat(marker)
			if (err == nil) != tc.wantRemove {
				t.Fatal("wrong cleanup ownership decision", err)
			}
		})
	}
}
func TestBotHomeHelperInspectionDockerLive(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_DOCKER") != "1" {
		t.Skip("physical Docker opt-in required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	trace := filepath.Join(t.TempDir(), "trace")
	wrapper := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> '" + trace + "'\nexec docker \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	db := newBotRetainedSessionFixture(t, ctx, wrapper)
	home, err := db.EnsureBotHome(ctx, sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.DeleteBotHome(context.Background(), home); err != nil {
			t.Error(err)
		}
	})
	bindBotRetainedSessionFixture(t, ctx, db, home)
	taskPath := "tasks/" + uuid.NewString()
	if _, err := db.PublishBotHomeWorkspace(ctx, home, sandbox.BotHomeWorkspacePublishRequest{PublicationID: uuid.NewString(), TaskPath: taskPath, Files: []sandbox.BotHomeWorkspaceFile{{Path: "TASK.md", Data: []byte("fixture")}}}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"files", "workspace"} {
		if err := os.WriteFile(trace, nil, 0600); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		for i := 0; i < 3; i++ {
			if mode == "files" {
				_, err = db.ListBotHomeFiles(ctx, home, ".", "", 10)
			} else {
				err = db.workspace(ctx, home, map[string]any{"op": "list", "path": taskPath, "after": "", "limit": 10}, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		raw, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal(err)
		}
		inspections := strings.Count(string(raw), "inspect\n")
		t.Logf("%s operations=3 inspections=%d elapsed=%s", mode, inspections, time.Since(start))
		want := 6 // Files: state selection and pinned physical mount validation.
		if mode == "workspace" {
			want = 9
		} // Workspace also validates the retained-session mount recipe.
		if inspections != want {
			t.Errorf("%s trusted session inspections=%d want=%d", mode, inspections, want)
		}
		if strings.Contains(string(raw), "container\n") || strings.Contains(string(raw), "rm\n") {
			t.Error("routine operation created or removed compute")
		}
	}
}
