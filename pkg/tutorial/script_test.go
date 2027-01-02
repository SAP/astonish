package tutorial

import (
	"reflect"
	"strings"
	"testing"
)

const sampleScript = `# Tutorial: Open Studio
Audience: new users
Tone: friendly

## Scene: hook — Welcome
Voiceover: "Welcome to Astonish."
Visual: avatar — Presenter waves

## Scene: open_studio — Open Studio
Voiceover: Click Studio from the home screen.
Visual: screen — Highlight the Studio link and click it
Duration: 4s
Steps:
- Highlight the Studio nav link
- Click Studio with an animated cursor

## Scene: why
Voiceover: "Agents live here."
Visual: broll — Icons montage
`

func TestParseScriptMarkdownRoundTrip(t *testing.T) {
	s, err := ParseScriptMarkdown(sampleScript)
	if err != nil {
		t.Fatal(err)
	}
	if s.Title != "Open Studio" || s.Audience != "new users" || s.Tone != "friendly" {
		t.Fatalf("header: %+v", s)
	}
	if len(s.Scenes) != 3 {
		t.Fatalf("scenes = %d", len(s.Scenes))
	}
	sc := s.Scenes[1]
	if sc.ID != "open_studio" || sc.Title != "Open Studio" || sc.Visual != VisualScreen ||
		sc.Voiceover != "Click Studio from the home screen." || sc.DurationHintS != 4 || len(sc.Steps) != 2 {
		t.Fatalf("scene 1: %+v", sc)
	}
	if s.Scenes[0].VisualDescription != "Presenter waves" || s.Scenes[0].Voiceover != "Welcome to Astonish." {
		t.Fatalf("scene 0: %+v", s.Scenes[0])
	}
	if errs := ValidateScript(s); len(errs) != 0 {
		t.Fatalf("valid script reported errors: %v", errs)
	}
	md := RenderScriptMarkdown(s)
	s2, err := ParseScriptMarkdown(md)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s, s2) {
		t.Fatalf("round trip mismatch:\n%#v\n%#v\n%s", s, s2, md)
	}
	if RenderScriptMarkdown(s2) != md {
		t.Fatal("render not stable")
	}
}

func TestParseScriptMarkdownRejectsNonScript(t *testing.T) {
	if _, err := ParseScriptMarkdown("hello world"); err == nil {
		t.Fatal("expected error")
	}
}

func TestValidateScriptErrors(t *testing.T) {
	screen := Scene{ID: "a", Voiceover: "v", Visual: VisualScreen, Steps: []string{"click"}}
	cases := []struct {
		name string
		s    *Script
		want string
	}{
		{"nil", nil, "nil"},
		{"no title", &Script{Scenes: []Scene{screen}}, "title is required"},
		{"no scenes", &Script{Title: "t"}, "at least one scene"},
		{"empty id", &Script{Title: "t", Scenes: []Scene{screen, {Voiceover: "v", Visual: VisualScreen, Steps: []string{"x"}}}}, "id is required"},
		{"dup id", &Script{Title: "t", Scenes: []Scene{screen, screen}}, "duplicate id"},
		{"no voiceover", &Script{Title: "t", Scenes: []Scene{{ID: "a", Visual: VisualScreen, Steps: []string{"x"}}}}, "voiceover is required"},
		{"bad visual", &Script{Title: "t", Scenes: []Scene{screen, {ID: "b", Voiceover: "v", Visual: "movie"}}}, "visual must be"},
		{"avatar no desc", &Script{Title: "t", Scenes: []Scene{screen, {ID: "b", Voiceover: "v", Visual: VisualAvatar}}}, "need a visual description"},
		{"screen no steps", &Script{Title: "t", Scenes: []Scene{{ID: "a", Voiceover: "v", Visual: VisualScreen}}}, "at least one step"},
		{"no screen", &Script{Title: "t", Scenes: []Scene{{ID: "b", Voiceover: "v", Visual: VisualBroll, VisualDescription: "d"}}}, "at least one screen scene"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateScript(tc.s)
			if !strings.Contains(strings.Join(errs, "; "), tc.want) {
				t.Fatalf("want %q in %v", tc.want, errs)
			}
		})
	}
}

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"Open Studio!":     "open-studio",
		"  ":               "tutorial",
		"3 Ways to Deploy": "s-3-ways-to-deploy",
		"Ünïcode--Title":   "n-code-title",
		"already-slug":     "already-slug",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEstimateHoldMs(t *testing.T) {
	if got := EstimateHoldMs("one two"); got != 2000 {
		t.Fatalf("min hold = %d", got)
	}
	if got := EstimateHoldMs(strings.Repeat("word ", 10)); got != 4000 {
		t.Fatalf("10 words = %d", got)
	}
}

func TestParseScriptMarkdownEdgeCases(t *testing.T) {
	md := "# Tutorial: Login\n" +
		"## Scene: log-in - start — Log in\n" +
		"Voiceover: \"Open the login page\n" +
		"and type your name.\"\n" +
		"Visual: screen — Show the well-known sign-in - form\n" +
		"Steps:\n" +
		"1. Open /login\n" +
		"2) Type the name\n" +
		"- Click Sign in\n"
	s, err := ParseScriptMarkdown(md)
	if err != nil {
		t.Fatal(err)
	}
	sc := s.Scenes[0]
	if sc.ID != "log-in - start" || sc.Title != "Log in" {
		t.Fatalf("a plain hyphen must not split the heading: id=%q title=%q", sc.ID, sc.Title)
	}
	if sc.Voiceover != "Open the login page and type your name." {
		t.Fatalf("multi-line voiceover = %q", sc.Voiceover)
	}
	if sc.VisualDescription != "Show the well-known sign-in - form" {
		t.Fatalf("visual description = %q", sc.VisualDescription)
	}
	if len(sc.Steps) != 3 || sc.Steps[0] != "Open /login" || sc.Steps[1] != "Type the name" {
		t.Fatalf("numbered steps = %#v", sc.Steps)
	}

	// Quotes inside a wrapped voiceover are kept; only the outer pair goes.
	q, err := ParseScriptMarkdown("# Tutorial: q\n## Scene: a\nVoiceover: \"He said\n\"go\" now.\"\nVisual: screen\nSteps:\n- x\n")
	if err != nil {
		t.Fatal(err)
	}
	if q.Scenes[0].Voiceover != `He said "go" now.` {
		t.Fatalf("wrapped voiceover with inner quotes = %q", q.Scenes[0].Voiceover)
	}
	unq, _ := ParseScriptMarkdown("# Tutorial: q\n## Scene: a\nVoiceover: Say\n\"hi\"\nVisual: screen\nSteps:\n- x\n")
	if unq.Scenes[0].Voiceover != `Say "hi"` {
		t.Fatalf("unquoted wrapped voiceover = %q", unq.Scenes[0].Voiceover)
	}
	// The canonical render round-trips the inner quotes.
	again, err := ParseScriptMarkdown(RenderScriptMarkdown(q))
	if err != nil || again.Scenes[0].Voiceover != q.Scenes[0].Voiceover {
		t.Fatalf("round trip: %v %q", err, again.Scenes[0].Voiceover)
	}

	// Lines that are not part of the format are reported, not dropped.
	if _, err := ParseScriptMarkdown("# Tutorial: x\n## Scene: a\nVisual: screen\nSome stray note\n"); err == nil || !strings.Contains(err.Error(), "unrecognized line") {
		t.Fatalf("expected unrecognized line error, got %v", err)
	}
}
