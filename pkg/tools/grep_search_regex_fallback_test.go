package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The pattern shapes below are taken from factory traces, where models sent
// regex in literal mode and got zero matches with no explanation.
func TestLooksLikeRegex(t *testing.T) {
	for pat, want := range map[string]bool{
		"QA-1|QA-2|todo":                    true,
		"closeIfUnreadBody|drainIgnoredBody": true,
		`^test\(`:                           true,
		`test\(`:                            true,
		`task\.tags = patch\.tags`:          true,
		`foo.*bar`:                          true,
		`\bid\b`:                            true,
		"return x$":                         true,
		"plain text":                        false,
		"a || b":                            false,
		"`":                                 false,
		"price $5":                          false,
		"fn(a, b)":                          false,
		"a|b(":                              false, // does not compile as regex
	} {
		if got := looksLikeRegex(pat); got != want {
			t.Errorf("looksLikeRegex(%q) = %v, want %v", pat, got, want)
		}
	}
}

func TestGrepSearchRegexFallback(t *testing.T) {
	dir := t.TempDir()
	src := "function closeIfUnreadBody() {}\ntest('creates a task', () => {})\nconst pipe = 'a|b';\n"
	if err := os.WriteFile(filepath.Join(dir, "a.js"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	// Alternation without regex=true: literal finds nothing, the regex retry
	// finds the function and says so.
	res, err := GrepSearch(nil, GrepSearchArgs{Pattern: "closeIfUnreadBody|drainIgnoredBody", SearchPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || res.PatternMode != "regex (fallback)" || !strings.Contains(res.Note, "regex=true") {
		t.Fatalf("alternation fallback = %+v", res)
	}

	res, _ = GrepSearch(nil, GrepSearchArgs{Pattern: `^test\(`, SearchPath: dir})
	if res.Total != 1 || res.PatternMode != "regex (fallback)" {
		t.Fatalf("anchored escape fallback = %+v", res)
	}

	// A literal "a|b" that exists is found literally; no fallback, no note.
	res, _ = GrepSearch(nil, GrepSearchArgs{Pattern: "'a|b'", SearchPath: dir})
	if res.Total != 1 || res.PatternMode != "literal" || res.Note != "" {
		t.Fatalf("literal pipe = %+v", res)
	}

	// Nothing either way: the note says both modes were tried.
	res, _ = GrepSearch(nil, GrepSearchArgs{Pattern: "nope1|nope2", SearchPath: dir})
	if res.Total != 0 || res.PatternMode != "literal" || !strings.Contains(res.Note, "literal text or as a regex") {
		t.Fatalf("no match either way = %+v", res)
	}

	// Plain text with no match: no retry, no note.
	res, _ = GrepSearch(nil, GrepSearchArgs{Pattern: "missing words", SearchPath: dir})
	if res.Total != 0 || res.Note != "" {
		t.Fatalf("plain miss = %+v", res)
	}

	// regex=true is never changed.
	res, _ = GrepSearch(nil, GrepSearchArgs{Pattern: "nope1|nope2", SearchPath: dir, Regex: true})
	if res.PatternMode != "regex" || res.Note != "" {
		t.Fatalf("explicit regex = %+v", res)
	}
}
