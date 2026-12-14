package launcher

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
)

const selfUpdateIndexBlock = "<!-- astonish:memory-index:v1 -->\n```json\n{\n  \"entries\": []\n}\n```\n<!-- /astonish:memory-index -->"

func selfUpdateFixture(t *testing.T) (*botSelfFiles, *confinedTestFiles, basicToolContext) {
	t.Helper()
	r, scope, files, raw := confinedFixture(t)
	ctx := raw.(basicToolContext)
	return &botSelfFiles{binding: &botFactoryBinding{req: r}, scope: scope}, files, ctx
}

func TestBotSelfUpdateIdentityCAS(t *testing.T) {
	s, files, ctx := selfUpdateFixture(t)
	got, err := s.run(ctx, botSelfArgs{Action: "read", Target: botSelfIdentity})
	if err != nil || got.Exists || got.Path != "IDENTITY.md" {
		t.Fatalf("missing identity read: %+v %v", got, err)
	}
	created, err := s.run(ctx, botSelfArgs{Action: "write", Target: botSelfIdentity, Content: "# Identity\nUse the cinematic-explainer skill for videos.\n"})
	if err != nil || created.SHA256 == "" {
		t.Fatalf("create: %+v %v", created, err)
	}
	read, err := s.run(ctx, botSelfArgs{Action: "read", Target: botSelfIdentity})
	if err != nil || !read.Exists || read.SHA256 != created.SHA256 || !strings.Contains(read.Content, "cinematic-explainer") {
		t.Fatalf("read back: %+v %v", read, err)
	}
	updated, err := s.run(ctx, botSelfArgs{Action: "write", Target: botSelfIdentity, Content: "# Identity\nSend the narration alone first for approval.\n", ExpectedSHA256: read.SHA256})
	if err != nil || updated.SHA256 == read.SHA256 {
		t.Fatalf("CAS update: %+v %v", updated, err)
	}
	if _, err := s.run(ctx, botSelfArgs{Action: "write", Target: botSelfIdentity, Content: "stale", ExpectedSHA256: read.SHA256}); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("stale write must conflict: %v", err)
	}
	if _, err := s.run(ctx, botSelfArgs{Action: "write", Target: botSelfIdentity, Content: "x"}); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("create over existing must conflict: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(files.root, "IDENTITY.md"))
	if string(data) != "# Identity\nSend the narration alone first for approval.\n" {
		t.Fatalf("saved bytes: %q", data)
	}
}

func TestBotSelfUpdateMemoryNotesPreserveIndex(t *testing.T) {
	s, files, ctx := selfUpdateFixture(t)
	original := "# Memory\n\nold note\n\n" + selfUpdateIndexBlock + "\n"
	if err := os.WriteFile(filepath.Join(files.root, "MEMORY.md"), []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	read, err := s.run(ctx, botSelfArgs{Action: "read", Target: botSelfMemoryNotes})
	if err != nil || strings.Contains(read.Content, "astonish:memory-index") || !strings.Contains(read.Content, "old note") {
		t.Fatalf("notes read must exclude index: %+v %v", read, err)
	}
	if _, err := s.run(ctx, botSelfArgs{Action: "write", Target: botSelfMemoryNotes, Content: "# Memory\n\nWorking on: Qwen video.\nOutputs: outputs/qwen/", ExpectedSHA256: read.SHA256}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(files.root, "MEMORY.md"))
	text := string(data)
	if !strings.Contains(text, "Working on: Qwen video.") || strings.Contains(text, "old note") || !strings.Contains(text, selfUpdateIndexBlock) {
		t.Fatalf("index block not byte-preserved or notes not replaced: %q", text)
	}
	if _, err := s.run(ctx, botSelfArgs{Action: "write", Target: botSelfMemoryNotes, Content: "again", ExpectedSHA256: read.SHA256}); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("stale notes write must conflict: %v", err)
	}
	cur, _ := s.run(ctx, botSelfArgs{Action: "read", Target: botSelfMemoryNotes})
	if _, err := s.run(ctx, botSelfArgs{Action: "write", Target: botSelfMemoryNotes, Content: strings.Repeat("a", botSelfNotesMax+1), ExpectedSHA256: cur.SHA256}); !errors.Is(err, store.ErrBotInvalid) {
		t.Fatalf("oversize notes must be rejected: %v", err)
	}
}

func TestBotSelfUpdateReferenceSlug(t *testing.T) {
	s, files, ctx := selfUpdateFixture(t)
	got, err := s.run(ctx, botSelfArgs{Action: "write", Target: botSelfReference, Name: "Cinematic Explainer", Content: "---\nname: cinematic-explainer\n---\nSkill body\n"})
	if err != nil || got.Path != "references/cinematic-explainer.md" {
		t.Fatalf("reference: %+v %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(files.root, "references", "cinematic-explainer.md")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "!!!", "../../etc", strings.Repeat("x", 80)} {
		if _, err := s.run(ctx, botSelfArgs{Action: "write", Target: botSelfReference, Name: name, Content: "x"}); name == "../../etc" {
			if err != nil {
				t.Fatalf("traversal name must be slugged, not error: %v", err)
			}
		} else if !errors.Is(err, store.ErrBotInvalid) {
			t.Fatalf("bad name %q accepted: %v", name, err)
		}
	}
	if p, _ := botSelfPath(botSelfReference, "../../etc"); p != "references/etc.md" {
		t.Fatalf("traversal not confined: %s", p)
	}
	for _, target := range []botSelfTarget{"policy", "outputs", ""} {
		if _, err := botSelfPath(target, "x"); !errors.Is(err, store.ErrBotInvalid) {
			t.Fatalf("unknown target %q accepted", target)
		}
	}
	if _, err := s.run(ctx, botSelfArgs{Action: "delete", Target: botSelfIdentity}); !errors.Is(err, store.ErrBotInvalid) {
		t.Fatalf("unknown action accepted: %v", err)
	}
}

func TestBotSelfUpdateRejectedWriteIsFeedback(t *testing.T) {
	s, files, ctx := selfUpdateFixture(t)
	original := "# Memory\n\n" + selfUpdateIndexBlock + "\n"
	if err := os.WriteFile(filepath.Join(files.root, "MEMORY.md"), []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	// Live run c56550c7: memory_notes write with an empty expected_sha256 on an
	// existing MEMORY.md. It must come back as feedback, not a tool error.
	got, err := s.handle(ctx, botSelfArgs{Action: "write", Target: botSelfMemoryNotes, Content: "# Memory\n\nWorking on: Qwen video."})
	if err != nil || got == nil || got.Saved == nil || *got.Saved || got.CurrentSHA256 == "" || !strings.Contains(got.Problem, "Read it again") {
		t.Fatalf("rejected write must be feedback with current digest: %+v %v", got, err)
	}
	retry, err := s.handle(ctx, botSelfArgs{Action: "write", Target: botSelfMemoryNotes, Content: "# Memory\n\nWorking on: Qwen video.", ExpectedSHA256: got.CurrentSHA256})
	if err != nil || retry.Saved != nil || retry.SHA256 == "" {
		t.Fatalf("retry with current digest must save: %+v %v", retry, err)
	}
	data, _ := os.ReadFile(filepath.Join(files.root, "MEMORY.md"))
	if !strings.Contains(string(data), "Working on: Qwen video.") || !strings.Contains(string(data), selfUpdateIndexBlock) {
		t.Fatalf("retry result: %q", data)
	}
	if got, err := s.handle(ctx, botSelfArgs{Action: "write", Target: botSelfReference, Name: "!!!", Content: "x"}); err != nil || got.Saved == nil || *got.Saved {
		t.Fatalf("bad reference name must be feedback: %+v %v", got, err)
	}
	s.binding.workerOnly = true
	if _, err := s.handle(ctx, botSelfArgs{Action: "write", Target: botSelfIdentity, Content: "x"}); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatalf("forbidden must stay an error: %v", err)
	}
}

func TestBotSelfUpdateForbiddenModes(t *testing.T) {
	for name, mutate := range map[string]func(*botFactoryBinding){
		"worker":   func(b *botFactoryBinding) { b.workerOnly = true },
		"research": func(b *botFactoryBinding) { b.researchOnly = true },
	} {
		t.Run(name, func(t *testing.T) {
			s, files, ctx := selfUpdateFixture(t)
			mutate(s.binding)
			before := files.calls
			if _, err := s.run(ctx, botSelfArgs{Action: "write", Target: botSelfIdentity, Content: "x"}); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("%s binding allowed: %v", name, err)
			}
			if files.calls != before {
				t.Fatal("forbidden call reached files")
			}
		})
	}
	s, _, ctx := selfUpdateFixture(t)
	ctx.botFactoryHandoffContext.session = "other-session"
	if _, err := s.run(ctx, botSelfArgs{Action: "read", Target: botSelfIdentity}); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatalf("session mismatch allowed: %v", err)
	}
	if _, err := newBotSelfFilesTool(s.binding, s.scope); err != nil {
		t.Fatal(err)
	}
	if bot.DocumentIdentity != "IDENTITY.md" {
		t.Fatal("identity path changed")
	}
}
