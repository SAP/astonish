package api

import "testing"

func TestCodeWorkspacePathRejectsTraversal(t *testing.T) {
	cases := map[string]struct {
		want string
		ok   bool
	}{
		"":           {"", true},
		".":          {"", true},
		"src/app.ts": {"src/app.ts", true},
		"/src/":      {"src", true},
		"../etc":     {"", false},
		"a/../../b":  {"", false},
		"a//b":       {"", false},
	}
	for in, tc := range cases {
		got, ok := codeWorkspacePath(in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("codeWorkspacePath(%q) = %q,%v; want %q,%v", in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestCodeFileListingDirsFirst(t *testing.T) {
	raw := "f\t12\tindex.html\nd\t4096\tsrc\nf\t3\tA.txt\n\nbad line\n"
	got := parseCodeFileListing(raw, "app")
	if len(got) != 3 {
		t.Fatalf("entries = %d, want 3: %+v", len(got), got)
	}
	if !got[0].Dir || got[0].Name != "src" || got[0].Path != "app/src" {
		t.Fatalf("first entry = %+v, want dir app/src", got[0])
	}
	if got[1].Name != "A.txt" || got[2].Name != "index.html" || got[2].Size != 12 {
		t.Fatalf("file order = %+v", got[1:])
	}
}
