package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// resetTestCache redirects the file read cache to a temp directory
// and ensures it starts empty for each test.
func resetTestCache(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	cacheFilePath = filepath.Join(dir, "cache.json")
	t.Cleanup(func() {
		cacheFilePath = defaultCacheFilePath
	})
}

func writeTestFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}
	return path
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read test file: %v", err)
	}
	return string(data)
}

func TestWriteFileThenRepeatedEditFileContinuationMarker(t *testing.T) {
	resetTestCache(t)
	path := filepath.Join(t.TempDir(), "large.md")
	const marker = "<!-- CONTINUE_7f61c2 -->"

	if _, err := WriteFile(nil, WriteFileArgs{
		FilePath: path,
		Content:  "# Report\n\nFirst section.\n\n" + marker,
	}); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	for _, section := range []string{
		"## Second\n\nSecond section.\n\n",
		"## Third\n\nThird section.\n\n",
	} {
		if _, err := EditFile(nil, EditFileArgs{
			Path:      path,
			OldString: marker,
			NewString: section + marker,
		}); err != nil {
			t.Fatalf("EditFile() growth error = %v", err)
		}
	}

	if _, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: marker,
		NewString: "",
	}); err != nil {
		t.Fatalf("EditFile() marker removal error = %v", err)
	}

	want := "# Report\n\nFirst section.\n\n## Second\n\nSecond section.\n\n## Third\n\nThird section.\n\n"
	if got := readTestFile(t, path); got != want {
		t.Fatalf("final file = %q, want %q", got, want)
	}
}

func TestEditFile_ExactSingleMatch(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.txt", "Hello World\nGoodbye World\n")

	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "Hello",
		NewString: "Hi",
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	if !result.Success {
		t.Error("Success = false, want true")
	}
	if result.Replacements != 1 {
		t.Errorf("Replacements = %d, want 1", result.Replacements)
	}

	got := readTestFile(t, path)
	if got != "Hi World\nGoodbye World\n" {
		t.Errorf("file content = %q", got)
	}
}

func TestEditFile_ExactMultipleMatchError(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.txt", "foo bar foo baz")

	_, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "foo",
		NewString: "qux",
	})
	if err == nil {
		t.Fatal("expected error for multiple matches without replace_all, got nil")
	}
}

func TestEditFile_ExactReplaceAll(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.txt", "foo bar foo baz foo")

	result, err := EditFile(nil, EditFileArgs{
		Path:       path,
		OldString:  "foo",
		NewString:  "qux",
		ReplaceAll: true,
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	if result.Replacements != 3 {
		t.Errorf("Replacements = %d, want 3", result.Replacements)
	}

	got := readTestFile(t, path)
	if got != "qux bar qux baz qux" {
		t.Errorf("file content = %q", got)
	}
}

func TestEditFile_ExactNotFound(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.txt", "Hello World")

	_, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "nonexistent",
		NewString: "replacement",
	})
	if err == nil {
		t.Fatal("expected error for not found, got nil")
	}
}

func TestEditFile_ExactDeletion(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.txt", "keep this remove this keep this too")

	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: " remove this",
		NewString: "",
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	if result.Replacements != 1 {
		t.Errorf("Replacements = %d, want 1", result.Replacements)
	}

	got := readTestFile(t, path)
	if got != "keep this keep this too" {
		t.Errorf("file content = %q", got)
	}
}

func TestEditFile_RegexSingleMatch(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.go", "func oldName() {\n}\n")

	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: `func (\w+)\(\)`,
		NewString: "func newName()",
		Regex:     true,
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	if result.Replacements != 1 {
		t.Errorf("Replacements = %d, want 1", result.Replacements)
	}

	got := readTestFile(t, path)
	if got != "func newName() {\n}\n" {
		t.Errorf("file content = %q", got)
	}
}

func TestEditFile_RegexCaptureGroups(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.txt", "version=1.2.3")

	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: `version=(\d+)\.(\d+)\.(\d+)`,
		NewString: "version=$1.$2.99",
		Regex:     true,
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	if result.Replacements != 1 {
		t.Errorf("Replacements = %d, want 1", result.Replacements)
	}

	got := readTestFile(t, path)
	if got != "version=1.2.99" {
		t.Errorf("file content = %q", got)
	}
}

func TestEditFile_RegexReplaceAll(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.txt", "  foo  \n  bar  \n  baz  \n")

	result, err := EditFile(nil, EditFileArgs{
		Path:       path,
		OldString:  `(?m)^\s+`,
		NewString:  "",
		Regex:      true,
		ReplaceAll: true,
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	if result.Replacements != 3 {
		t.Errorf("Replacements = %d, want 3", result.Replacements)
	}

	got := readTestFile(t, path)
	if got != "foo  \nbar  \nbaz  \n" {
		t.Errorf("file content = %q", got)
	}
}

func TestEditFile_RegexMultipleMatchError(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.txt", "abc 123 def 456")

	_, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: `\d+`,
		NewString: "NUM",
		Regex:     true,
	})
	if err == nil {
		t.Fatal("expected error for multiple regex matches without replace_all, got nil")
	}
}

func TestEditFile_RegexNoMatch(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.txt", "hello world")

	_, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: `\d+`,
		NewString: "NUM",
		Regex:     true,
	})
	if err == nil {
		t.Fatal("expected error for no regex match, got nil")
	}
}

func TestEditFile_InvalidRegex(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "test.txt", "hello world")

	_, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: `[invalid`,
		NewString: "x",
		Regex:     true,
	})
	if err == nil {
		t.Fatal("expected error for invalid regex, got nil")
	}
}

func TestEditFile_EmptyPathError(t *testing.T) {
	resetTestCache(t)
	_, err := EditFile(nil, EditFileArgs{
		Path:      "",
		OldString: "x",
		NewString: "y",
	})
	if err == nil {
		t.Fatal("expected error for empty path, got nil")
	}
}

func TestEditFile_EmptyOldStringError(t *testing.T) {
	resetTestCache(t)
	_, err := EditFile(nil, EditFileArgs{
		Path:      "/tmp/doesnt_matter",
		OldString: "",
		NewString: "y",
	})
	if err == nil {
		t.Fatal("expected error for empty old_string, got nil")
	}
}

func TestEditFile_NonexistentFile(t *testing.T) {
	resetTestCache(t)
	_, err := EditFile(nil, EditFileArgs{
		Path:      filepath.Join(t.TempDir(), "nope.txt"),
		OldString: "x",
		NewString: "y",
	})
	if err == nil {
		t.Fatal("expected error for nonexistent file, got nil")
	}
}

func TestEditFile_MultilineExact(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	content := "func old() {\n\treturn 1\n}\n\nfunc keep() {\n\treturn 2\n}\n"
	path := writeTestFile(t, dir, "test.go", content)

	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "func old() {\n\treturn 1\n}",
		NewString: "func new() {\n\treturn 42\n}",
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	if result.Replacements != 1 {
		t.Errorf("Replacements = %d, want 1", result.Replacements)
	}

	got := readTestFile(t, path)
	expected := "func new() {\n\treturn 42\n}\n\nfunc keep() {\n\treturn 2\n}\n"
	if got != expected {
		t.Errorf("file content = %q, want %q", got, expected)
	}
}

// old_string not found says why, so the next attempt copies the right text
// (models looped on guessed headings and reflowed lines).
func TestEditFile_NotFoundHints(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	for _, tc := range []struct {
		name, content, old, want string
	}{
		{"whitespace", "## Files\n\n| a | b |\n|  src/x.js  | entry |\n", "| src/x.js | entry |", "different whitespace or line breaks (near line 4)"},
		{"reflowed", "The store keeps tasks\nin a JSON file.\n", "The store keeps tasks in a JSON file.", "different whitespace or line breaks (near line 1)"},
		{"crlf", "one\r\ntwo\r\nthree\r\n", "one\ntwo", "CRLF"},
		{"anchor line", "## Design\nThe server uses node:http.\nIt has no data.\n", "The server uses node:http.\nIt keeps data.", `is at line 2`},
		{"guessed", "## Design\nreal text\n", "## File layout\nsomething", "none of its lines is in the file"},
		// A common first line is not an anchor; the unique second line is.
		{"common first line", "if err != nil {\n\treturn a\n}\nif err != nil {\n\treturn b, wrapped\n}\n", "if err != nil {\n\treturn b, wrapped\n\tlog()", `"return b, wrapped" is at line 5`},
		{"only common lines", "if err != nil {\n\treturn nil\n}\nif err != nil {\n\treturn nil\n}\n", "if err != nil {\n\treturn nil, x", "appears 2 times (first at line 1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTestFile(t, dir, tc.name+".md", tc.content)
			_, err := EditFile(nil, EditFileArgs{Path: path, OldString: tc.old, NewString: "x"})
			if err == nil || !strings.Contains(err.Error(), "old_string not found in file") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
			if readTestFile(t, path) != tc.content {
				t.Fatal("file changed on a failed edit")
			}
		})
	}
}

func TestClipHintKeepsRunes(t *testing.T) {
	if got := clipHint(strings.Repeat("é", 70)); !utf8.ValidString(got) || !strings.HasSuffix(got, "…") || len([]rune(got)) != 61 {
		t.Fatalf("clipHint = %q", got)
	}
}
