package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/plugins/service"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/store"
)

func TestSkillLookupPluginSkillAndFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "skills", "skill")
	if err := os.MkdirAll(filepath.Join(dir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: skill\ndescription: Plugin skill\n---\nPlugin body\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "references", "api.md"), []byte("aux content"), 0o644)
	ps := service.NewPluginSkillStore([]skills.Skill{{Name: "a:skill", Description: "Plugin skill", Directory: dir, FilePath: filepath.Join(dir, "SKILL.md"), Source: "plugin"}})

	for _, tc := range []struct {
		name   string
		mode   SkillLookupMode
		stores *store.SkillStores
	}{
		{"platform", SkillLookupModePlatform, &store.SkillStores{Platform: &lookupSkillStore{}, Plugin: ps}},
		{"local", SkillLookupModeLocal, &store.SkillStores{Plugin: ps}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &mockToolCtx{Context: store.WithSkillStores(context.Background(), tc.stores)}
			lookup := SkillLookup(nil, tc.mode)
			res, err := lookup(ctx, SkillLookupArgs{Name: "A:Skill"})
			if err != nil || res.Error != "" {
				t.Fatalf("lookup = %#v, %v", res, err)
			}
			if !strings.Contains(res.Content, "Plugin body") {
				t.Errorf("content = %q", res.Content)
			}
			if len(res.Files) != 1 || res.Files[0] != "references/api.md" {
				t.Errorf("files = %v", res.Files)
			}
			res, _ = lookup(ctx, SkillLookupArgs{Name: "a:skill", File: "references/api.md"})
			if res.Error != "" || res.Content != "aux content" {
				t.Errorf("file lookup = %#v", res)
			}
			res, _ = lookup(ctx, SkillLookupArgs{Name: "a:skill", File: "../../etc/passwd"})
			if res.Error == "" {
				t.Errorf("traversal allowed: %#v", res)
			}
			// Unknown names list the plugin skill.
			res, _ = lookup(ctx, SkillLookupArgs{Name: "missing"})
			if !strings.Contains(res.Error, "a:skill") {
				t.Errorf("not-found error = %q", res.Error)
			}
		})
	}

	// A user without the plugin store bound cannot resolve it.
	ctx := &mockToolCtx{Context: store.WithSkillStores(context.Background(), &store.SkillStores{Platform: &lookupSkillStore{}})}
	if res, _ := SkillLookup(nil, SkillLookupModePlatform)(ctx, SkillLookupArgs{Name: "a:skill"}); res.Error == "" {
		t.Errorf("user without plugin resolved it: %#v", res)
	}
}
