package store

import "testing"

func TestValidateArtifactsBase(t *testing.T) {
	ok := map[string]string{
		"":                "",
		"  ":              "",
		"docs":            "docs",
		"specs/features/": "specs/features",
		`design\notes`:    "design/notes",
		"./docs/./specs":  "docs/specs",
		"docs-v2/a_b.c":   "docs-v2/a_b.c",
		"docs//specs":     "docs/specs",
	}
	for in, want := range ok {
		got, err := ValidateArtifactsBase(in)
		if err != nil || got != want {
			t.Errorf("ValidateArtifactsBase(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"/abs", "../out", "docs/../../x", ".git", "a/.GIT/b", "a b", "docs/*", ".", "./", ".github/features", "x/.GitHub", "a/../b", "dökumente", string(make([]byte, 201))} {
		if got, err := ValidateArtifactsBase(bad); err == nil {
			t.Errorf("ValidateArtifactsBase(%q) = %q, want error", bad, got)
		}
	}
	// Every accepted value is what Base() then uses.
	for in, want := range ok {
		if want == "" {
			want = CodeProcessDefaultBase
		}
		v, _ := ValidateArtifactsBase(in)
		if b := (CodeProcessConfig{ArtifactsBase: v}).Base(); b != want {
			t.Errorf("Base(%q) = %q, want %q", v, b, want)
		}
	}
}

func TestCodeProcessConfigOffers(t *testing.T) {
	all := CodeProcessConfig{}
	if !all.Offers("software-dev") || !all.Offers("x") {
		t.Fatal("empty PackIDs must offer every process")
	}
	some := CodeProcessConfig{PackID: "a", PackIDs: []string{"a", "b"}}
	if !some.Offers("a") || !some.Offers("b") || some.Offers("software-dev") {
		t.Fatal("PackIDs not respected")
	}
}
