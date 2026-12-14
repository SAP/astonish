package docker

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Deletion is a signed shared file-service purge of the exact generation. It
// never inspects/removes per-Bot volumes or forces containers, rejects unsafe
// or foreign bindings before any IO, refuses a Home held by an active
// attachment, and never provisions a missing generation.
func TestBotHomeOfflineDeletionGuards(t *testing.T) {
	for _, name := range []string{"owned", "attached", "foreign", "legacy-volume", "sibling-generation", "missing"} {
		t.Run(name, func(t *testing.T) {
			s := sfaNewService(t)
			db, trace := sfaBackend(t, s)
			b, err := db.botStorage.NewSessionBinding(sharedHomeTestScope(), sharedHomeTestSession, "")
			if err != nil {
				t.Fatal(err)
			}
			if name != "missing" {
				if err := db.botStorage.Ensure(t.Context(), b); err != nil {
					t.Fatal(err)
				}
				s.put(t, db, b, "artifact", []byte("abc"))
			}
			target, ok := b.Clone(), false
			switch name {
			case "owned":
				ok = true
			case "attached":
				defer s.attach(t, db, b)()
			case "foreign":
				target.Scope.UserID = "66666666-6666-4666-8666-666666666666"
			case "legacy-volume":
				target.Ref = botHomeVolume(b.Scope)
			case "sibling-generation":
				if target, err = db.botStorage.NewRestoreBinding(b); err != nil {
					t.Fatal(err)
				}
			}
			before := len(s.snapshot())
			attempts := 1
			if ok {
				attempts = 2 // an exact committed purge is idempotent, never replayed
			}
			for i := 0; i < attempts; i++ {
				if err := db.DeleteBotHome(t.Context(), target); (err == nil) != ok {
					t.Fatalf("delete attempt %d: %v", i+1, err)
				}
			}
			grants := s.snapshot()[before:]
			want := s.storage(t, db, b)
			for _, g := range grants {
				if g.Operation == "ensure" || g.Binding != want && name != "sibling-generation" {
					t.Fatalf("deletion provisioned or touched another resource: %+v", g)
				}
			}
			if (name == "foreign" || name == "legacy-volume") && len(grants) != 0 {
				t.Fatalf("unsafe binding reached file service: %+v", grants)
			}
			s.sfaWaitIdle(t)
			if name != "missing" {
				data, err := db.ReadBotHomeArtifact(t.Context(), b, "artifact", 3)
				if ok != (err != nil) || !ok && string(data) != "abc" {
					t.Fatalf("purge outcome %q %v", data, err)
				}
			}
			sfaAssertNoDocker(t, trace)
		})
	}
}

func TestBotHomeOfflineInvalidReadDoesNotLaunch(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("DOCKER_TEST_LOG", log)
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"; exit 1`)}}
	b := testBotHome()
	for _, p := range []string{"../escape", "/etc/passwd", "a/../b"} {
		if _, err := db.ReadBotHomeArtifact(t.Context(), b, p, 12); err == nil {
			t.Fatal("unsafe path accepted")
		}
	}
	for _, n := range []int64{-1, 0, 1 << 30} {
		if _, err := db.ReadBotHomeArtifact(t.Context(), b, "file", n); err == nil {
			t.Fatal("unsafe bound accepted")
		}
	}
	b.Ref = "other"
	if _, err := db.ReadBotHomeArtifact(t.Context(), b, "file", 12); err == nil {
		t.Fatal("foreign reference accepted")
	}
	if err := db.DeleteBotHome(t.Context(), b); err == nil {
		t.Fatal("foreign reference deleted")
	}
	if data, _ := os.ReadFile(log); len(data) != 0 {
		t.Fatalf("docker called before validation: %s", data)
	}
}

// Artifact reads are bounded file-service streams of the exact generation:
// no reader container, every stream is released on success and failure.
func TestBotHomeOfflineReaderLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, content, path string
		ok                  bool
	}{
		{name: "success", content: "abc", path: "artifact", ok: true},
		{name: "oversized", content: "abcdef", path: "artifact"},
		{name: "reader-error", path: "missing"},
		{name: "unprovisioned", path: "artifact"},
		{name: "foreign-owner", content: "abc", path: "artifact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sfaNewService(t)
			db, trace := sfaBackend(t, s)
			b, err := db.botStorage.NewSessionBinding(sharedHomeTestScope(), sharedHomeTestSession, "")
			if err != nil {
				t.Fatal(err)
			}
			if tc.name != "unprovisioned" {
				if err := db.botStorage.Ensure(t.Context(), b); err != nil {
					t.Fatal(err)
				}
			}
			if tc.content != "" {
				s.put(t, db, b, "artifact", []byte(tc.content))
			}
			target := b.Clone()
			if tc.name == "foreign-owner" {
				target.Scope.TeamID = "77777777-7777-4777-8777-777777777777"
			}
			before := len(s.snapshot())
			data, err := db.ReadBotHomeArtifact(t.Context(), target, tc.path, 3)
			if (err == nil) != tc.ok || (tc.ok && string(data) != "abc") || (!tc.ok && len(data) != 0) {
				t.Fatalf("read %q %v", data, err)
			}
			grants := s.snapshot()[before:]
			if tc.name == "foreign-owner" && len(grants) != 0 {
				t.Fatalf("foreign binding reached file service: %+v", grants)
			}
			want := s.storage(t, db, b)
			for _, g := range grants {
				if g.Operation != "open" || g.Domain != sandbox.FileServicePublic || g.Binding != want {
					t.Fatalf("read provisioned or used another operation/resource: %+v", g)
				}
			}
			s.sfaWaitIdle(t)
			sfaAssertNoDocker(t, trace)
		})
	}
}

func TestBotHomeArtifactBufferBound(t *testing.T) {
	b := &artifactBuffer{remaining: 3}
	if _, ok := any(b).(io.ReaderFrom); ok {
		t.Fatal("ReaderFrom bypasses write bound")
	}
	if _, err := b.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte("d")); err == nil {
		t.Fatal("unbounded output")
	}
	if b.String() != "abc" {
		t.Fatal(b.String())
	}
}
