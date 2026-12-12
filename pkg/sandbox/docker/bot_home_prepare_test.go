package docker

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Preparing an already running shared-binding Bot session is warm: concurrent
// callers neither create, start nor exec anything, a missing recipe is
// rejected, and a different session identity cannot rebind the same Home.
func TestBotSessionPreparationWarmConcurrentAndMissingRecipe(t *testing.T) {
	dir := t.TempDir()
	runtime := filepath.Join(dir, "docker")
	trace := filepath.Join(dir, "trace")
	// Only state inspection is permitted; any lifecycle/exec/volume command fails.
	if err := os.WriteFile(runtime, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+quoteShell(trace)+"\n[ \"$1\" = inspect ] || exit 99\nprintf 'running\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: runtime, UppersDir: dir}}
	s := sfaNewService(t)
	b := sharedHomeTestBinding(t, db, s.client())
	if err := db.PrepareBotHomeSession(t.Context(), b, sharedHomeTestSession); err == nil {
		t.Fatal("missing recipe accepted")
	}
	if err := db.writeSessionMetadata(newDockerSessionMetadata(sandbox.SessionSpec{SessionID: sharedHomeTestSession, Type: sandbox.SessionTypeChat, BotHome: b, TemplateID: "tools", LayerChain: []string{sandbox.BaseTemplateID, "tools"}, Image: "test"})); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := db.PrepareBotHomeSession(t.Context(), b, sharedHomeTestSession); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if err := db.PrepareBotHomeSession(t.Context(), b, "55555555-5555-4555-8555-555555555555"); err == nil {
		t.Fatal("session binding changed")
	}
	data, _ := os.ReadFile(trace)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" && !strings.HasPrefix(line, "inspect") {
			t.Fatalf("warm preparation ran non-inspect runtime command %q", line)
		}
	}
}
