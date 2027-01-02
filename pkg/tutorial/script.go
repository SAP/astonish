package tutorial

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// VisualKind is how a scene appears in the final video.
type VisualKind string

const (
	VisualAvatar VisualKind = "avatar" // presenter / A-roll
	VisualBroll  VisualKind = "broll"  // illustrative montage
	VisualScreen VisualKind = "screen" // real product UI recording
)

// Valid reports whether k is one of the known visual kinds.
func (k VisualKind) Valid() bool {
	switch k {
	case VisualAvatar, VisualBroll, VisualScreen:
		return true
	}
	return false
}

// Scene is one beat of a tutorial script.
type Scene struct {
	ID                string
	Title             string
	Voiceover         string
	Visual            VisualKind
	VisualDescription string
	Steps             []string
	DurationHintS     int
}

// Script is a markdown tutorial video script.
type Script struct {
	Title    string
	Audience string
	Tone     string
	Scenes   []Scene
}

// ScreenCount returns the number of screen scenes.
func (s *Script) ScreenCount() int {
	if s == nil {
		return 0
	}
	n := 0
	for _, sc := range s.Scenes {
		if sc.Visual == VisualScreen {
			n++
		}
	}
	return n
}

const titleSep = " — "

var durationRe = regexp.MustCompile(`^(\d+)\s*s?$`)

// numberedStepRe matches "1. step" / "2) step" list items.
var numberedStepRe = regexp.MustCompile(`^\d+[.)]\s+(.*)$`)

// splitTitle splits "a — b" (also accepts an en dash). A plain hyphen is not a
// separator, so ids and descriptions like "log-in - start" stay intact.
func splitTitle(s string) (string, string) {
	for _, sep := range []string{" — ", " – ", "—", "–"} {
		if i := strings.Index(s, sep); i >= 0 {
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+len(sep):])
		}
	}
	return strings.TrimSpace(s), ""
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if s[0] == '"' && s[len(s)-1] == '"' {
			if u, err := strconv.Unquote(s); err == nil {
				return u
			}
			return s[1 : len(s)-1]
		}
		if s[0] == '\'' && s[len(s)-1] == '\'' {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// unquoteWrapped unquotes a voiceover joined from several lines. A quoted
// value opens with `"` and closes with `"`; only that outer pair is removed
// (strconv.Unquote cannot be used: the text may contain unescaped quotes).
func unquoteWrapped(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

// cutPrefixFold returns the remainder after a case-insensitive prefix.
func cutPrefixFold(line, prefix string) (string, bool) {
	if len(line) >= len(prefix) && strings.EqualFold(line[:len(prefix)], prefix) {
		return strings.TrimSpace(line[len(prefix):]), true
	}
	return "", false
}

// ParseScriptMarkdown parses the tutorial markdown script format:
//
//	# Tutorial: <title>
//	Audience: ...
//	Tone: ...
//
//	## Scene: <id>[ — <title>]
//	Voiceover: "..."
//	Visual: screen|avatar|broll[ — description]
//	Duration: 5s
//	Steps:
//	- step one
func ParseScriptMarkdown(md string) (*Script, error) {
	s := &Script{}
	var cur *Scene
	inSteps := false
	inVoiceover := false // the previous line was Voiceover (or its continuation)
	voiceRaw := ""       // the voiceover text as written, before unquoting
	sawHeader := false
	flush := func() {
		if cur != nil {
			s.Scenes = append(s.Scenes, *cur)
			cur = nil
		}
	}
	for i, raw := range strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if rest, ok := cutPrefixFold(line, "## Scene:"); ok {
			flush()
			id, title := splitTitle(rest)
			cur = &Scene{ID: id, Title: title}
			inSteps = false
			continue
		}
		if rest, ok := cutPrefixFold(line, "# Tutorial:"); ok {
			flush()
			s.Title = rest
			sawHeader = true
			inSteps = false
			continue
		}
		if strings.HasPrefix(line, "#") {
			// Unknown heading ends any step list.
			inSteps = false
			continue
		}
		if cur == nil {
			if rest, ok := cutPrefixFold(line, "Audience:"); ok {
				s.Audience = rest
			} else if rest, ok := cutPrefixFold(line, "Tone:"); ok {
				s.Tone = rest
			}
			continue
		}
		if inSteps {
			if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") {
				cur.Steps = append(cur.Steps, strings.TrimSpace(line[2:]))
				continue
			}
			if m := numberedStepRe.FindStringSubmatch(line); m != nil {
				cur.Steps = append(cur.Steps, strings.TrimSpace(m[1]))
				continue
			}
		}
		wasVoiceover := inVoiceover
		inVoiceover = false
		if rest, ok := cutPrefixFold(line, "Voiceover:"); ok {
			voiceRaw = rest
			cur.Voiceover = unquote(voiceRaw)
			inSteps = false
			inVoiceover = true
		} else if rest, ok := cutPrefixFold(line, "Visual:"); ok {
			kind, desc := splitTitle(rest)
			cur.Visual = VisualKind(strings.ToLower(kind))
			cur.VisualDescription = desc
			inSteps = false
		} else if rest, ok := cutPrefixFold(line, "Duration:"); ok {
			m := durationRe.FindStringSubmatch(strings.ToLower(rest))
			if m == nil {
				return nil, fmt.Errorf("line %d: invalid duration %q (want e.g. 5s)", i+1, rest)
			}
			cur.DurationHintS, _ = strconv.Atoi(m[1])
			inSteps = false
		} else if _, ok := cutPrefixFold(line, "Steps:"); ok {
			inSteps = true
		} else if wasVoiceover {
			// A voiceover that wraps onto following lines: join the raw text
			// and unquote once, so quotes inside the text are kept.
			voiceRaw += " " + line
			cur.Voiceover = unquoteWrapped(voiceRaw)
			inVoiceover = true
		} else {
			return nil, fmt.Errorf("line %d: unrecognized line %q in scene %q (expected Voiceover:, Visual:, Duration: or Steps:)", i+1, line, cur.ID)
		}
	}
	flush()
	if !sawHeader && len(s.Scenes) == 0 {
		return nil, fmt.Errorf("not a tutorial script: expected '# Tutorial: <title>' and '## Scene:' sections")
	}
	return s, nil
}

// RenderScriptMarkdown renders the canonical markdown form (round-trips through ParseScriptMarkdown).
func RenderScriptMarkdown(s *Script) string {
	if s == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Tutorial: %s\n", strings.TrimSpace(s.Title))
	if s.Audience != "" {
		fmt.Fprintf(&b, "Audience: %s\n", s.Audience)
	}
	if s.Tone != "" {
		fmt.Fprintf(&b, "Tone: %s\n", s.Tone)
	}
	for _, sc := range s.Scenes {
		b.WriteString("\n## Scene: ")
		b.WriteString(sc.ID)
		if sc.Title != "" {
			b.WriteString(titleSep + sc.Title)
		}
		b.WriteString("\n")
		fmt.Fprintf(&b, "Voiceover: %q\n", sc.Voiceover)
		b.WriteString("Visual: " + string(sc.Visual))
		if sc.VisualDescription != "" {
			b.WriteString(titleSep + sc.VisualDescription)
		}
		b.WriteString("\n")
		if sc.DurationHintS > 0 {
			fmt.Fprintf(&b, "Duration: %ds\n", sc.DurationHintS)
		}
		if len(sc.Steps) > 0 {
			b.WriteString("Steps:\n")
			for _, st := range sc.Steps {
				fmt.Fprintf(&b, "- %s\n", st)
			}
		}
	}
	return b.String()
}

// ValidateScript returns human-readable validation errors (empty when valid).
func ValidateScript(s *Script) []string {
	if s == nil {
		return []string{"script is nil"}
	}
	var errs []string
	if strings.TrimSpace(s.Title) == "" {
		errs = append(errs, "title is required (# Tutorial: <title>)")
	}
	if len(s.Scenes) == 0 {
		errs = append(errs, "at least one scene is required")
	}
	seen := map[string]bool{}
	for i, sc := range s.Scenes {
		label := fmt.Sprintf("scene %d", i+1)
		if sc.ID != "" {
			label += " (" + sc.ID + ")"
		}
		if strings.TrimSpace(sc.ID) == "" {
			errs = append(errs, label+": id is required")
		} else if seen[sc.ID] {
			errs = append(errs, label+": duplicate id "+sc.ID)
		} else {
			seen[sc.ID] = true
		}
		if strings.TrimSpace(sc.Voiceover) == "" {
			errs = append(errs, label+": voiceover is required")
		}
		if !sc.Visual.Valid() {
			errs = append(errs, label+`: visual must be "screen", "avatar", or "broll"`)
		}
		if (sc.Visual == VisualAvatar || sc.Visual == VisualBroll) && strings.TrimSpace(sc.VisualDescription) == "" {
			errs = append(errs, label+": "+string(sc.Visual)+" scenes need a visual description")
		}
		if sc.Visual == VisualScreen && len(sc.Steps) == 0 {
			errs = append(errs, label+": screen scenes need at least one step")
		}
	}
	if len(s.Scenes) > 0 && s.ScreenCount() == 0 {
		errs = append(errs, "at least one screen scene is required")
	}
	return errs
}

// EstimateHoldMs estimates hold time in ms from ~150 wpm narration (min 2s).
func EstimateHoldMs(voiceover string) int {
	words := 0
	inWord := false
	for _, r := range voiceover {
		if unicode.IsSpace(r) {
			inWord = false
			continue
		}
		if !inWord {
			words++
			inWord = true
		}
	}
	ms := words * 400
	if ms < 2000 {
		ms = 2000
	}
	return ((ms + 50) / 100) * 100
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// Slug turns a title into [a-z0-9-]; prefixes "s-" when it starts with a digit;
// falls back to "tutorial".
func Slug(title string) string {
	s := slugRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(title)), "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "tutorial"
	}
	if s[0] >= '0' && s[0] <= '9' {
		s = "s-" + s
	}
	return s
}
