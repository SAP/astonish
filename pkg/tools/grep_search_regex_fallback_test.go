package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The pattern shapes below are taken from factory traces, where models sent
// regex in literal mode and got zero matches with no explanation.
func TestLooksLikeRegex(t *testing.T) {
	for pat, want := range map[string]bool{
		"QA-1|QA-2|todo":                     true,
		"closeIfUnreadBody|drainIgnoredBody": true,
		`^test\(`:                            true,
		`test\(`:                             true,
		`task\.tags = patch\.tags`:           true,
		`foo.*bar`:                           true,
		`\bid\b`:                             true,
		"return x$":                          true,
		"plain text":                         false,
		"a || b":                             false,
		"`":                                  false,
		"price $5":                           false,
		"fn(a, b)":                           false,
		"a|b(":                               false, // does not compile as regex
		"x | y":                              false, // spaced: shell pipe, union, prose
		"string | number":                    false,
		"| Name | Type |":                    false, // markdown table row
		"QA-1 | QA-2":                        false, // spaced alternation: accepted miss, see docs
		"a|":                                 false, // empty alternative matches every line
		"|a":                                 false,
		"a|b|":                               false,
		"x||y":                               false,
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

// Globs with a slash are relative to search_path (seen in a factory QA run:
// include_globs ["test/*.js"] returned nothing while the files matched).
// Returned paths stay absolute.
func TestGrepSearchGlobRelativeToSearchPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "test"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "test", "a.js"), []byte("// todo here\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.js"), []byte("// todo there\n"), 0o644)
	for _, tc := range []struct {
		args GrepSearchArgs
		want int
	}{
		{GrepSearchArgs{Pattern: "todo", SearchPath: dir, IncludeGlobs: []string{"test/*.js"}}, 1},
		{GrepSearchArgs{Pattern: "todo", SearchPath: dir, Glob: "test/*.js"}, 1},
		{GrepSearchArgs{Pattern: "todo", SearchPath: dir, IncludeGlobs: []string{"*.js"}}, 2},
		{GrepSearchArgs{Pattern: "todo", SearchPath: filepath.Join(dir, "b.js")}, 1},
		{GrepSearchArgs{Pattern: "-leading-dash", SearchPath: dir}, 0},
	} {
		res, err := GrepSearch(nil, tc.args)
		if err != nil {
			t.Fatalf("%+v: %v", tc.args, err)
		}
		if res.Total != tc.want {
			t.Fatalf("%+v: total = %d, want %d (%+v)", tc.args, res.Total, tc.want, res.Matches)
		}
		for _, m := range res.Matches {
			if !filepath.IsAbs(m.File) || strings.Contains(m.File, "/./") {
				t.Fatalf("path %q is not clean and absolute", m.File)
			}
		}
	}
}

// The regex retry shares the search budget. A timeout or failure of the
// retry keeps the valid literal result (no matches); a caller cancellation
// is reported as the first pass would report it.
func TestGrepSearchRegexRetryIsBestEffort(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.js"), []byte("nothing here\n"), 0o644)
	old := grepRunner
	t.Cleanup(func() { grepRunner = old })
	fail := func(retryErr error, cancel context.CancelFunc) {
		grepRunner = func(ctx context.Context, args GrepSearchArgs, p string, m, h int) ([]GrepMatch, string, error) {
			if !args.Regex {
				return []GrepMatch{}, "", nil
			}
			if cancel != nil {
				cancel()
			}
			return nil, "", retryErr
		}
	}

	fail(errGrepTimeout, nil)
	res, err := GrepSearch(nil, GrepSearchArgs{Pattern: "foo|bar", SearchPath: dir})
	if err != nil || res.Total != 0 || res.PatternMode != "literal" || !strings.Contains(res.Note, "did not finish in time") {
		t.Fatalf("retry timeout = %+v, %v", res, err)
	}

	fail(errors.New("rg exploded"), nil)
	res, err = GrepSearch(nil, GrepSearchArgs{Pattern: "foo|bar", SearchPath: dir})
	if err != nil || res.Total != 0 || res.PatternMode != "literal" || !strings.Contains(res.Note, "retry as a regex failed") {
		t.Fatalf("retry failure = %+v, %v", res, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fail(context.Canceled, cancel)
	if _, err := GrepSearch(&toolContextStub{Context: ctx}, GrepSearchArgs{Pattern: "foo|bar", SearchPath: dir}); !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancel during retry = %v, want context.Canceled", err)
	}
}

// The fallback keeps the regex pass's context lines and truncation.
func TestGrepSearchFallbackWithContextAndCap(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	for i := 0; i < 5; i++ {
		b.WriteString("before\nfoo hit\nafter\n")
	}
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte(b.String()), 0o644)
	res, err := GrepSearch(nil, GrepSearchArgs{Pattern: "foo|zzz", SearchPath: dir, Context: 1, MaxResults: 2})
	if err != nil {
		t.Fatal(err)
	}
	var matches, ctxLines int
	for _, m := range res.Matches {
		if !filepath.IsAbs(m.File) {
			t.Fatalf("path %q not absolute", m.File)
		}
		switch m.Kind {
		case "match":
			matches++
		case "context":
			ctxLines++
		}
	}
	if res.PatternMode != "regex (fallback)" || matches != 2 || ctxLines == 0 || !res.Capped {
		t.Fatalf("fallback with context/cap = mode %q matches %d context %d capped %v", res.PatternMode, matches, ctxLines, res.Capped)
	}
}

// An absolute glob under search_path still works after the switch to
// relative globs; a missing search_path is still an error.
func TestGrepSearchAbsoluteGlobAndMissingPath(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "sub", "a.go"), []byte("hit\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.go"), []byte("hit\n"), 0o644)
	res, err := GrepSearch(nil, GrepSearchArgs{Pattern: "hit", SearchPath: dir, IncludeGlobs: []string{filepath.Join(dir, "sub", "*.go")}})
	if err != nil || res.Total != 1 {
		t.Fatalf("absolute glob = %+v, %v", res, err)
	}
	if _, err := GrepSearch(nil, GrepSearchArgs{Pattern: "hit", SearchPath: filepath.Join(dir, "missing")}); err == nil {
		t.Fatal("missing search_path should be an error")
	}
}
