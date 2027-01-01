package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/SAP/astonish/pkg/common"
)

func TestWriteFile_RejectsBlankPath(t *testing.T) {
	for _, path := range []string{"", " ", "\t\n", "\u2003"} {
		t.Run(fmt.Sprintf("path=%q", path), func(t *testing.T) {
			resetTestCache(t)
			dir := t.TempDir()
			t.Chdir(dir)
			result, err := WriteFile(nil, WriteFileArgs{FilePath: path, Content: "private-content"})
			if err == nil || !strings.Contains(err.Error(), "path") {
				t.Errorf("expected actionable path error, got %v", err)
			}
			if result.Path != "" || result.Created {
				t.Errorf("invalid write returned success metadata: %+v", result)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 0 {
				t.Errorf("invalid write changed directory: %v, %v", entries, err)
			}
			if _, err := os.Stat(cacheFilePath); !os.IsNotExist(err) {
				t.Errorf("invalid write touched cache: %v", err)
			}
		})
	}
}

func TestExecuteTool_WriteFileRejectsWrongKey(t *testing.T) {
	resetTestCache(t)
	oldCaller := currentCaller
	t.Cleanup(func() { currentCaller = oldCaller })
	dir := t.TempDir()
	t.Chdir(dir)
	// Unknown path spellings must still fail before filesystem side effects.
	for i, caller := range []string{"", "chat", ""} {
		args := map[string]any{"unknown_path": filepath.Join(dir, "nested", "hello.txt"), "content": "hello\n"}
		if caller != "" {
			args["_caller"] = caller
		}
		_, err := ExecuteTool(context.Background(), "write_file", args, "chat")
		if err == nil || !strings.Contains(err.Error(), "path") {
			t.Errorf("attempt %d: expected file_path error, got %v", i+1, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Errorf("wrong-key writes changed directory: %v, %v", entries, err)
	}
	if _, err := os.Stat(cacheFilePath); !os.IsNotExist(err) {
		t.Errorf("wrong-key writes touched cache: %v", err)
	}
}

func TestWriteFile_ValidPathsAndEmptyContent(t *testing.T) {
	for _, dispatch := range []bool{false, true} {
		for _, content := range []string{"hello\n", ""} {
			t.Run(fmt.Sprintf("dispatch=%t/empty=%t", dispatch, content == ""), func(t *testing.T) {
				resetTestCache(t)
				oldCaller := currentCaller
				t.Cleanup(func() { currentCaller = oldCaller })
				t.Chdir(t.TempDir())
				// Significant leading/trailing spaces are not trimmed.
				path := " hello.txt "
				var result WriteFileResult
				var err error
				if dispatch {
					var raw any
					raw, err = ExecuteTool(context.Background(), "write_file", map[string]any{"path": path, "content": content}, "chat")
					if err == nil {
						result = raw.(WriteFileResult)
					}
				} else {
					result, err = WriteFile(nil, WriteFileArgs{FilePath: path, Content: content})
				}
				if err != nil {
					t.Fatal(err)
				}
				if result.Path != path || !result.Created {
					t.Fatalf("result = %+v", result)
				}
				if got := readTestFile(t, path); got != content {
					t.Fatalf("bytes = %q, want %q", got, content)
				}
			})
		}
	}
}

func TestLoadFile_MetadataStates(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		lines         int
	}{
		{"empty", "", 0},
		{"large", strings.Repeat("private-file-content\n", 100000), 100000},
		{"unterminated", "private-file-content\nlast", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTestFile(t, t.TempDir(), "published.txt", tc.content)
			oldCaller := currentCaller
			t.Cleanup(func() { currentCaller = oldCaller })
			raw, err := ExecuteTool(context.Background(), "load_file", map[string]any{"path": path, "title": " Report "}, "chat")
			if err != nil {
				t.Fatal(err)
			}
			result, ok := raw.(LoadFileResult)
			if !ok || result.Path != path || result.Title != "Report" || result.SizeBytes != int64(len(tc.content)) || result.TotalLines != tc.lines {
				t.Fatalf("metadata = %+v", raw)
			}
			data, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			for key := range fields {
				switch key {
				case "path", "title", "size_bytes", "total_lines", "inspected_sha256":
				default:
					t.Errorf("non-metadata field %q", key)
				}
			}
			if strings.Contains(string(data), "private-file-content") {
				t.Fatal("file bytes leaked into result")
			}
		})
	}
}

func TestLoadFile_RejectsInvalidTargets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SUDO_USER", "")
	t.Setenv("XDG_CONFIG_HOME", dir)
	protectedDir := filepath.Join(dir, "astonish")
	if err := os.MkdirAll(protectedDir, 0700); err != nil {
		t.Fatal(err)
	}
	key := writeTestFile(t, protectedDir, ".store_key", "secret-key")
	creds := writeTestFile(t, protectedDir, "credentials.enc", "encrypted-secrets")
	for _, tc := range []struct{ name, path, want string }{
		{"missing_path", "", "path is required"},
		{"blank_path", " \t\n", "path is required"},
		{"missing_file", filepath.Join(dir, "missing"), "failed to inspect file"},
		{"directory", dir, "not a regular file"},
		{"store_key", key, "access denied"},
		{"credentials", creds, "access denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := LoadFile(nil, LoadFileArgs{Path: tc.path})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %s", err, tc.want)
			}
			if result != (LoadFileResult{}) {
				t.Fatalf("failed load returned metadata: %+v", result)
			}
		})
	}
}

func TestFileToolSchemas_ReadAndPublish(t *testing.T) {
	t.Setenv("SUDO_USER", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	registered, err := GetInternalTools()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, candidate := range registered {
		switch candidate.Name() {
		case "read_file", "load_file", "write_file":
		default:
			continue
		}
		seen[candidate.Name()] = true
		var schema struct {
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(common.ExtractToolInputSchema(candidate), &schema); err != nil {
			t.Fatal(err)
		}
		if candidate.Name() == "read_file" {
			if _, exists := schema.Properties["delivery"]; exists {
				t.Fatal("read_file advertises removed delivery mode")
			}
		}
		if candidate.Name() == "write_file" {
			if _, exists := schema.Properties["file_path"]; exists {
				t.Fatal("write_file advertises legacy file_path alias")
			}
			if err := common.ValidateToolArguments(candidate, map[string]any{"path": "ok"}); err == nil || !strings.Contains(err.Error(), "content") {
				t.Fatalf("missing content error = %v", err)
			}
			if err := common.ValidateToolArguments(candidate, map[string]any{"path": "ok", "content": ""}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, name := range []string{"read_file", "load_file", "write_file"} {
		if !seen[name] {
			t.Errorf("%s not registered", name)
		}
	}
}

// --- Layer 2: read_file line-range + line numbers ---

func TestLoadFile_PublishesMetadataWithoutContent(t *testing.T) {
	dir := t.TempDir()
	content := strings.Repeat("large private line\n", 2061)
	path := filepath.Join(dir, "documentary.md")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	result, err := LoadFile(nil, LoadFileArgs{Path: path, Title: "Doc"})
	if err != nil {
		t.Fatalf("LoadFile() error = %v", err)
	}
	if result.Path != path || result.Title != "Doc" {
		t.Fatalf("unexpected load result: %#v", result)
	}
	if result.TotalLines != 2061 || result.SizeBytes != int64(len(content)) {
		t.Fatalf("metadata = lines %d, bytes %d", result.TotalLines, result.SizeBytes)
	}
	encoded := fmt.Sprintf("%+v", result)
	if strings.Contains(encoded, "large private line") {
		t.Fatal("load_file transported file content")
	}
}

func TestLoadFile_RejectsMissingPath(t *testing.T) {
	_, err := LoadFile(nil, LoadFileArgs{})
	if err == nil || !strings.Contains(err.Error(), "path is required") {
		t.Fatalf("missing-path error = %v", err)
	}
}

func TestReadFile_RejectsMissingPathWithArgumentGuidance(t *testing.T) {
	_, err := ReadFile(nil, ReadFileArgs{})
	if err == nil || !strings.Contains(err.Error(), "not 'file_path'") {
		t.Fatalf("missing-path error = %v", err)
	}
}

func TestReadFile_LineNumbers(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	content := "line one\nline two\nline three\n"
	path := filepath.Join(dir, "test.txt")
	os.WriteFile(path, []byte(content), 0644)

	result, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	expected := "1: line one\n2: line two\n3: line three"
	if result.Content != expected {
		t.Errorf("content = %q, want %q", result.Content, expected)
	}
	if result.TotalLines != 3 {
		t.Errorf("total_lines = %d, want 3", result.TotalLines)
	}
}

func TestReadFile_OffsetAndLimit(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	var lines []string
	for i := 1; i <= 20; i++ {
		lines = append(lines, "content of line "+strings.Repeat("x", i))
	}
	content := strings.Join(lines, "\n") + "\n"
	path := filepath.Join(dir, "big.txt")
	os.WriteFile(path, []byte(content), 0644)

	offset := 5
	limit := 3
	result, err := ReadFile(nil, ReadFileArgs{Path: path, Offset: &offset, Limit: &limit})
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}

	// Should return lines 5, 6, 7 with line numbers
	if result.TotalLines != 20 {
		t.Errorf("total_lines = %d, want 20", result.TotalLines)
	}
	if result.Range != "lines 5-7 of 20" {
		t.Errorf("range = %q, want %q", result.Range, "lines 5-7 of 20")
	}

	resultLines := strings.Split(result.Content, "\n")
	if len(resultLines) != 3 {
		t.Fatalf("got %d lines, want 3", len(resultLines))
	}
	if !strings.HasPrefix(resultLines[0], "5: ") {
		t.Errorf("first line = %q, want prefix '5: '", resultLines[0])
	}
	if !strings.HasPrefix(resultLines[2], "7: ") {
		t.Errorf("third line = %q, want prefix '7: '", resultLines[2])
	}
}

func TestReadFile_SoftCapsLargeUnboundedRead(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	var lines []string
	for i := 1; i <= 1000; i++ {
		lines = append(lines, "this is line number "+strings.Repeat("y", 40))
	}
	path := filepath.Join(dir, "large.go")
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0644)

	// No Offset/Limit: the read must be auto-capped, not the whole 1000 lines.
	result, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if result.TotalLines != 1000 {
		t.Errorf("total_lines = %d, want 1000", result.TotalLines)
	}
	got := strings.Count(result.Content, "\n") + 1
	if got != readFileSoftCapLines {
		t.Errorf("returned %d lines, want soft cap %d", got, readFileSoftCapLines)
	}
	// The range notice must guide paging.
	if !strings.Contains(result.Range, "NOT the whole file") || !strings.Contains(result.Range, "offset=401") {
		t.Errorf("expected paging guidance in range, got %q", result.Range)
	}
}

func TestReadFile_ExplicitLimitOverridesSoftCap(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	var lines []string
	for i := 1; i <= 1000; i++ {
		lines = append(lines, "line "+strings.Repeat("z", 40))
	}
	path := filepath.Join(dir, "large.go")
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0644)

	// An explicit large limit lifts the line cap; the page still ends on a
	// whole line within readFilePageBytes (what the model can receive whole)
	// and says where to continue, and paging reaches the last line.
	limit := 1000
	seen, offset := 0, 1
	for pages := 0; pages < 10 && seen < 1000; pages++ {
		off := offset
		result, err := ReadFile(nil, ReadFileArgs{Path: path, Offset: &off, Limit: &limit})
		if err != nil {
			t.Fatalf("ReadFile() error = %v", err)
		}
		if len(result.Content) > readFilePageBytes {
			t.Fatalf("page of %d bytes exceeds %d", len(result.Content), readFilePageBytes)
		}
		got := strings.Count(result.Content, "\n") + 1
		if !strings.HasPrefix(result.Content, strconv.Itoa(offset)+": line ") {
			t.Fatalf("page does not start at line %d", offset)
		}
		seen += got
		offset += got
		if seen < 1000 && !strings.Contains(result.Range, "offset="+strconv.Itoa(offset)) {
			t.Fatalf("range must say where to continue, got %q", result.Range)
		}
	}
	if seen != 1000 {
		t.Fatalf("paging returned %d lines, want 1000", seen)
	}
}

func TestReadFile_SmallFileNotCapped(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "small.go"), []byte("package main\n\nfunc main() {}\n"), 0644)

	result, err := ReadFile(nil, ReadFileArgs{Path: filepath.Join(dir, "small.go")})
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if strings.Contains(result.Range, "auto-capped") {
		t.Errorf("small file must not be auto-capped, got range %q", result.Range)
	}
}

func TestReadFile_OffsetPastEnd(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "small.txt")
	os.WriteFile(path, []byte("only one line"), 0644)

	offset := 100
	result, err := ReadFile(nil, ReadFileArgs{Path: path, Offset: &offset})
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if result.Content != "" {
		t.Errorf("content should be empty for offset past end, got %q", result.Content)
	}
	if result.TotalLines != 1 {
		t.Errorf("total_lines = %d, want 1", result.TotalLines)
	}
}

func TestReadFile_EmptyFile(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.txt")
	os.WriteFile(path, []byte(""), 0644)

	result, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if result.TotalLines != 0 {
		t.Errorf("total_lines = %d, want 0", result.TotalLines)
	}
}

func TestReadFile_LimitExceedsTotalLines(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "test.txt")
	os.WriteFile(path, []byte("a\nb\nc"), 0644)

	limit := 1000
	result, err := ReadFile(nil, ReadFileArgs{Path: path, Limit: &limit})
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	// Should return all 3 lines
	if result.TotalLines != 3 {
		t.Errorf("total_lines = %d, want 3", result.TotalLines)
	}
	resultLines := strings.Split(result.Content, "\n")
	if len(resultLines) != 3 {
		t.Errorf("got %d lines, want 3", len(resultLines))
	}
}

// --- Layer 1: edit_file verification context ---

func TestEditFile_VerificationContext(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	var lines []string
	for i := 1; i <= 30; i++ {
		lines = append(lines, "line_"+strings.Repeat("a", i)+"_end")
	}
	content := strings.Join(lines, "\n") + "\n"
	path := writeTestFile(t, dir, "test.txt", content)

	// Target line 15 specifically: "line_aaaaaaaaaaaaaaa_end" (15 a's)
	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "line_aaaaaaaaaaaaaaa_end",
		NewString: "REPLACED_LINE_FIFTEEN",
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	if !result.Success {
		t.Fatal("Success = false, want true")
	}
	ctx := result.VerificationContext
	if ctx == "" {
		t.Fatal("VerificationContext is empty, expected unified hunk")
	}
	if !strings.Contains(ctx, "@@ test.txt:15") {
		t.Errorf("verification_context header want @@ test.txt:15, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "- 15| line_aaaaaaaaaaaaaaa_end") {
		t.Errorf("verification_context should show removed line, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "+ 15| REPLACED_LINE_FIFTEEN") {
		t.Errorf("verification_context should show added line, got:\n%s", ctx)
	}
	// Surrounding context lines present
	if !strings.Contains(ctx, "  14|") || !strings.Contains(ctx, "  16|") {
		t.Errorf("verification_context should include surrounding context, got:\n%s", ctx)
	}
	if !strings.Contains(result.Message, "(line 15)") {
		t.Errorf("message should include line number, got: %s", result.Message)
	}
}

func TestEditFile_VerificationContextDeletion(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	// Pad the file so the deletion is well below the start — catches the old
	// bug that always centered verification context on line 1 for deletions.
	var prefix []string
	for i := 1; i <= 20; i++ {
		prefix = append(prefix, fmt.Sprintf("pad_%d", i))
	}
	content := strings.Join(prefix, "\n") + "\nkeep this\nremove this\nkeep this too\n"
	path := writeTestFile(t, dir, "test.txt", content)

	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "remove this\n",
		NewString: "", // deletion
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	if !result.Success {
		t.Fatal("Success = false")
	}
	ctx := result.VerificationContext
	if ctx == "" {
		t.Fatal("VerificationContext is empty for deletion")
	}
	// Line 22 = 20 pad lines + "keep this" + "remove this"
	if !strings.Contains(ctx, "@@ test.txt:22") {
		t.Errorf("deletion hunk should target line 22, not file start, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "- 22| remove this") {
		t.Errorf("deletion hunk should show removed line, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "keep this") {
		t.Errorf("deletion hunk should show surrounding context, got:\n%s", ctx)
	}
	// Must not dump the beginning of the file as if the edit were there.
	if strings.Contains(ctx, "| pad_1\n") || strings.HasSuffix(ctx, "| pad_1") {
		t.Errorf("deletion hunk must not fall back to file start, got:\n%s", ctx)
	}
	// Pure deletion: no + lines for the removed content
	if strings.Contains(ctx, "+ 22|") {
		t.Errorf("pure deletion should not emit + line for removed content, got:\n%s", ctx)
	}
}

func TestEditFile_VerificationContextMultiLine(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	content := "before\nold one\nold two\nafter\n"
	path := writeTestFile(t, dir, "multi.txt", content)

	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "old one\nold two",
		NewString: "new one\nnew two\nnew three",
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	ctx := result.VerificationContext
	if !strings.Contains(ctx, "@@ multi.txt:2") {
		t.Errorf("want multi-line header at line 2, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "- 2| old one") || !strings.Contains(ctx, "- 3| old two") {
		t.Errorf("want removed multi-line block, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "+ 2| new one") || !strings.Contains(ctx, "+ 4| new three") {
		t.Errorf("want added multi-line block, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "  1| before") || !strings.Contains(ctx, "after") {
		t.Errorf("want surrounding context, got:\n%s", ctx)
	}
}

func TestEditFile_VerificationContextRegex(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	content := "alpha\nversion: 1.2.3\nomega\n"
	path := writeTestFile(t, dir, "ver.txt", content)

	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: `version: (\d+\.\d+\.\d+)`,
		NewString: "version: $1-rc1",
		Regex:     true,
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	ctx := result.VerificationContext
	if !strings.Contains(ctx, "@@ ver.txt:2") {
		t.Errorf("want regex edit at line 2, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "- 2| version: 1.2.3") {
		t.Errorf("want actual matched text removed, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "+ 2| version: 1.2.3-rc1") {
		t.Errorf("want expanded replacement added, got:\n%s", ctx)
	}
}

func TestEditFile_VerificationContextReplaceAll(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	content := "aaa\nfoo\nbbb\nfoo\nccc\n"
	path := writeTestFile(t, dir, "all.txt", content)

	result, err := EditFile(nil, EditFileArgs{
		Path:       path,
		OldString:  "foo",
		NewString:  "bar",
		ReplaceAll: true,
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	if result.Replacements != 2 {
		t.Fatalf("replacements = %d, want 2", result.Replacements)
	}
	// Hunk shows first occurrence only; message reports full count.
	ctx := result.VerificationContext
	if !strings.Contains(ctx, "@@ all.txt:2") {
		t.Errorf("want first-occurrence hunk at line 2, got:\n%s", ctx)
	}
	if !strings.Contains(result.Message, "Replaced 2 occurrence") {
		t.Errorf("message should report full count, got: %s", result.Message)
	}
}

func TestEditFile_VerificationContextInsert(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "ins.go", "func main() {\n\tsetup()\n}\n")

	// Insert by expanding an anchor line into anchor + new lines.
	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "\tsetup()",
		NewString: "\tsetup()\n\trun()",
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	ctx := result.VerificationContext
	if !strings.Contains(ctx, "@@ ins.go:2") {
		t.Errorf("want insert at line 2, got:\n%s", ctx)
	}
	// The anchor line is unchanged, so it renders as context (space marker),
	// not as a churned -/+ pair. Only the genuinely new line is added.
	if !strings.Contains(ctx, "  2| \tsetup()") {
		t.Errorf("want unchanged anchor shown as context, got:\n%s", ctx)
	}
	if strings.Contains(ctx, "- 2| \tsetup()") || strings.Contains(ctx, "+ 2| \tsetup()") {
		t.Errorf("unchanged anchor must not be marked -/+, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "+ 3| \trun()") {
		t.Errorf("want inserted line, got:\n%s", ctx)
	}
}

func TestEditFile_VerificationContextOnlyChangedLine(t *testing.T) {
	// Regression: a multi-line replacement where only the first line actually
	// differs must show the trailing identical lines as context, NOT as a
	// churned -/+ pair. Mirrors the reported diff-display bug.
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "only.txt", "head\nalpha\nbeta\ngamma\ntail\n")

	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "alpha\nbeta\ngamma",
		NewString: "ALPHA\nbeta\ngamma",
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	ctx := result.VerificationContext
	// The first line changed.
	if !strings.Contains(ctx, "- 2| alpha") || !strings.Contains(ctx, "+ 2| ALPHA") {
		t.Errorf("want first line shown as changed, got:\n%s", ctx)
	}
	// The identical trailing lines must render as context, not -/+.
	if !strings.Contains(ctx, "  3| beta") || !strings.Contains(ctx, "  4| gamma") {
		t.Errorf("unchanged lines should be context, got:\n%s", ctx)
	}
	if strings.Contains(ctx, "- 3| beta") || strings.Contains(ctx, "+ 4| gamma") {
		t.Errorf("unchanged lines must not be marked -/+, got:\n%s", ctx)
	}
}

func TestEditFile_VerificationContextShrink(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "shrink.txt", "keep\none\ntwo\nthree\nend\n")

	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "one\ntwo\nthree",
		NewString: "only",
	})
	if err != nil {
		t.Fatalf("EditFile() error = %v", err)
	}
	ctx := result.VerificationContext
	if !strings.Contains(ctx, "- 2| one") || !strings.Contains(ctx, "- 4| three") {
		t.Errorf("want multi-line removal, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "+ 2| only") {
		t.Errorf("want single added line, got:\n%s", ctx)
	}
	if strings.Contains(ctx, "+ 3|") {
		t.Errorf("shrink should not emit extra + lines, got:\n%s", ctx)
	}
}

// --- write_file verification context ---

func TestWriteFile_VerificationContextCreate(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "new.txt")

	result, err := WriteFile(nil, WriteFileArgs{
		FilePath: path,
		Content:  "hello\nworld\n",
	})
	if err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if !result.Created {
		t.Error("Created = false, want true for new file")
	}
	if !strings.Contains(result.Message, "Created") {
		t.Errorf("message should say Created, got: %s", result.Message)
	}
	ctx := result.VerificationContext
	if !strings.Contains(ctx, "@@ new.txt:1 (created)") {
		t.Errorf("want created header, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "+ 1| hello") || !strings.Contains(ctx, "+ 2| world") {
		t.Errorf("want + lines for new content, got:\n%s", ctx)
	}
	if strings.Contains(ctx, "- ") {
		t.Errorf("create should not emit - lines, got:\n%s", ctx)
	}
}

func TestWriteFile_VerificationContextOverwrite(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := writeTestFile(t, dir, "old.txt", "alpha\nbeta\n")

	result, err := WriteFile(nil, WriteFileArgs{
		FilePath: path,
		Content:  "gamma\ndelta\nepsilon\n",
	})
	if err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if result.Created {
		t.Error("Created = true, want false for overwrite")
	}
	if !strings.Contains(result.Message, "Overwrote") {
		t.Errorf("message should say Overwrote, got: %s", result.Message)
	}
	ctx := result.VerificationContext
	if !strings.Contains(ctx, "@@ old.txt:1 (overwritten, 2→3 lines)") {
		t.Errorf("want overwrite header with line counts, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "- 1| alpha") || !strings.Contains(ctx, "- 2| beta") {
		t.Errorf("want - lines for old content, got:\n%s", ctx)
	}
	if !strings.Contains(ctx, "+ 1| gamma") || !strings.Contains(ctx, "+ 3| epsilon") {
		t.Errorf("want + lines for new content, got:\n%s", ctx)
	}
}

func TestWriteFile_VerificationContextTruncate(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	// Build content well over the 30-line body budget so the hunk truncates.
	var b strings.Builder
	for i := 1; i <= 50; i++ {
		fmt.Fprintf(&b, "line_%d\n", i)
	}
	path := filepath.Join(dir, "big.txt")

	result, err := WriteFile(nil, WriteFileArgs{
		FilePath: path,
		Content:  b.String(),
	})
	if err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	ctx := result.VerificationContext
	if !strings.Contains(ctx, "…") {
		t.Errorf("large create should truncate with …, got:\n%s", ctx)
	}
	// Should not dump all 50 + lines
	plusCount := strings.Count(ctx, "+ ")
	if plusCount > 35 {
		t.Errorf("expected truncated + lines, got %d in:\n%s", plusCount, ctx)
	}
}

// --- Layer 3: File read cache ---

func TestFileReadCache_Basic(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "cached.txt")
	os.WriteFile(path, []byte("hello world"), 0644)

	// First read: should NOT be a cache hit
	result, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if result.Unchanged {
		t.Error("first read should not be unchanged")
	}
	if result.Content != "1: hello world" {
		t.Errorf("content = %q", result.Content)
	}

	// Second read (same path, same range): should be a cache hit
	result, err = ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if !result.Unchanged {
		t.Error("second read should be unchanged (cache hit)")
	}
	if result.TotalLines != 1 {
		t.Errorf("total_lines = %d, want 1", result.TotalLines)
	}
}

func TestFileReadCache_InvalidatedByEdit(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "edited.txt")
	os.WriteFile(path, []byte("original content"), 0644)

	// First read: populates cache
	_, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("first read: %v", err)
	}

	// Edit the file (invalidates cache)
	_, err = EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "original",
		NewString: "modified",
	})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}

	// Third read: should NOT be a cache hit (edit invalidated it)
	result, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("third read: %v", err)
	}
	if result.Unchanged {
		t.Error("read after edit should not be unchanged")
	}
	if !strings.Contains(result.Content, "modified") {
		t.Errorf("should contain 'modified', got: %s", result.Content)
	}
}

func TestFileReadCache_InvalidatedByShellCommand(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "shell.txt")
	os.WriteFile(path, []byte("before shell"), 0644)

	// First read: populates cache
	_, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("first read: %v", err)
	}

	// Shell command: marks all unverified
	_, err = ShellCommand(nil, ShellCommandArgs{Command: "echo hello"})
	if err != nil {
		t.Fatalf("shell_command: %v", err)
	}

	// Modify the file externally (simulating what a shell command might do)
	os.WriteFile(path, []byte("after shell"), 0644)

	// Wait a moment to ensure mtime changes
	time.Sleep(10 * time.Millisecond)

	// Read again: since file was modified (mtime changed), should NOT be cache hit
	result, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("read after shell: %v", err)
	}
	if result.Unchanged {
		t.Error("read after shell+modification should not be unchanged")
	}
	if !strings.Contains(result.Content, "after shell") {
		t.Errorf("should contain 'after shell', got: %s", result.Content)
	}
}

func TestFileReadCache_ForceBypass(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "force.txt")
	os.WriteFile(path, []byte("force content"), 0644)

	// First read: populates cache
	_, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("first read: %v", err)
	}

	// Second read with force=true: should return content even though unchanged
	result, err := ReadFile(nil, ReadFileArgs{Path: path, Force: true})
	if err != nil {
		t.Fatalf("force read: %v", err)
	}
	if result.Unchanged {
		t.Error("force read should never be unchanged")
	}
	if !strings.Contains(result.Content, "force content") {
		t.Errorf("force read should have content, got: %s", result.Content)
	}
}

func TestFileReadCache_MustReadBeforeEdit(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "guard.txt")
	os.WriteFile(path, []byte("guard content"), 0644)

	// Read a different file first (to activate the guard)
	otherPath := filepath.Join(dir, "other.txt")
	os.WriteFile(otherPath, []byte("other"), 0644)
	_, err := ReadFile(nil, ReadFileArgs{Path: otherPath})
	if err != nil {
		t.Fatalf("read other: %v", err)
	}

	// Now try to edit guard.txt WITHOUT reading it first
	result, err := EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "guard",
		NewString: "edited",
	})
	// Rejected with an error so the model sees the edit did not happen.
	if err == nil || !strings.Contains(err.Error(), "read_file") {
		t.Fatalf("edit without prior read: result=%+v err=%v, want a read_file error", result, err)
	}

	// Now read the file, then edit should work
	_, err = ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("read guard.txt: %v", err)
	}

	result, err = EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "guard",
		NewString: "edited",
	})
	if err != nil {
		t.Fatalf("EditFile() after read error = %v", err)
	}
	if !result.Success {
		t.Fatalf("edit after read should succeed, got: %s", result.Message)
	}
}

// TestFileReadCache_ConsecutiveEditsNoReread reproduces the false positive that
// forced needless re-reads: after a successful edit (or write), a second edit
// to the SAME file must NOT be blocked with "you must read this file", because
// the agent already knows the current content — it just wrote it.
func TestFileReadCache_ConsecutiveEditsNoReread(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()

	// Activate the guard by reading some file.
	other := filepath.Join(dir, "other.txt")
	os.WriteFile(other, []byte("other"), 0644)
	if _, err := ReadFile(nil, ReadFileArgs{Path: other}); err != nil {
		t.Fatalf("read other: %v", err)
	}

	target := filepath.Join(dir, "code.txt")
	os.WriteFile(target, []byte("alpha beta gamma\n"), 0644)

	// Read once, then edit twice in a row.
	if _, err := ReadFile(nil, ReadFileArgs{Path: target}); err != nil {
		t.Fatalf("read target: %v", err)
	}

	r1, err := EditFile(nil, EditFileArgs{Path: target, OldString: "alpha", NewString: "ALPHA"})
	if err != nil {
		t.Fatalf("first edit error: %v", err)
	}
	if !r1.Success {
		t.Fatalf("first edit should succeed, got: %s", r1.Message)
	}

	// Second consecutive edit — no intervening read. This previously failed.
	r2, err := EditFile(nil, EditFileArgs{Path: target, OldString: "beta", NewString: "BETA"})
	if err != nil {
		t.Fatalf("second edit error: %v", err)
	}
	if !r2.Success {
		t.Fatalf("second consecutive edit should succeed without re-read, got: %s", r2.Message)
	}
}

// TestFileReadCache_EditAfterWriteNoReread verifies write_file also counts as
// "seen": editing a file the agent just created must not be blocked.
func TestFileReadCache_EditAfterWriteNoReread(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()

	// Activate the guard.
	other := filepath.Join(dir, "other.txt")
	os.WriteFile(other, []byte("other"), 0644)
	if _, err := ReadFile(nil, ReadFileArgs{Path: other}); err != nil {
		t.Fatalf("read other: %v", err)
	}

	target := filepath.Join(dir, "new.txt")
	if _, err := WriteFile(nil, WriteFileArgs{FilePath: target, Content: "hello world\n"}); err != nil {
		t.Fatalf("write target: %v", err)
	}

	r, err := EditFile(nil, EditFileArgs{Path: target, OldString: "hello", NewString: "HELLO"})
	if err != nil {
		t.Fatalf("edit after write error: %v", err)
	}
	if !r.Success {
		t.Fatalf("edit after write should succeed without a read, got: %s", r.Message)
	}
}

func TestFileReadCache_DiskPersistence(t *testing.T) {
	// Use a dedicated cache file for this test
	dir := t.TempDir()
	cacheFilePath = filepath.Join(dir, "persist_cache.json")
	t.Cleanup(func() { cacheFilePath = defaultCacheFilePath })

	testFile := filepath.Join(dir, "persist.txt")
	os.WriteFile(testFile, []byte("persistent"), 0644)

	// First read: populates cache and writes to disk
	_, err := ReadFile(nil, ReadFileArgs{Path: testFile})
	if err != nil {
		t.Fatalf("first read: %v", err)
	}

	// Verify cache file was written
	if _, err := os.Stat(cacheFilePath); os.IsNotExist(err) {
		t.Fatal("cache file was not written to disk")
	}

	// Simulate fresh process: load cache from disk directly
	cache := LoadFileReadCache()
	if cache == nil {
		t.Fatal("LoadFileReadCache returned nil")
	}
	key := buildCacheKey(testFile, 1, 0)
	entry, ok := cache.Get(key)
	if !ok {
		t.Fatal("cache entry not found after disk reload")
	}
	if entry.Source != "read" {
		t.Errorf("source = %q, want 'read'", entry.Source)
	}
	if entry.TotalLines != 1 {
		t.Errorf("total_lines = %d, want 1", entry.TotalLines)
	}
}

// --- Cross-agent cache scoping ---

func TestFileReadCache_CrossAgentScoping(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "shared.txt")
	os.WriteFile(path, []byte("shared content"), 0644)

	// Agent "po" reads the file
	currentCaller = "po"
	result, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("po read: %v", err)
	}
	if result.Unchanged {
		t.Error("po first read should not be unchanged")
	}
	if result.Content != "1: shared content" {
		t.Errorf("po content = %q", result.Content)
	}

	// Agent "dev" reads the SAME file — should NOT get unchanged
	// (dev has never seen this file in its own conversation)
	currentCaller = "dev"
	result, err = ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("dev read: %v", err)
	}
	if result.Unchanged {
		t.Error("dev first read should NOT be unchanged (different caller)")
	}
	if result.Content != "1: shared content" {
		t.Errorf("dev content = %q", result.Content)
	}

	// Agent "dev" reads AGAIN — now it SHOULD get unchanged
	result, err = ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("dev second read: %v", err)
	}
	if !result.Unchanged {
		t.Error("dev second read SHOULD be unchanged (same caller, same file)")
	}

	// Agent "po" reads again — should also get unchanged (po already read it)
	currentCaller = "po"
	result, err = ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("po second read: %v", err)
	}
	if !result.Unchanged {
		t.Error("po second read SHOULD be unchanged")
	}
}

func TestFileReadCache_CrossAgentInvalidation(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "edited.txt")
	os.WriteFile(path, []byte("original"), 0644)

	// Both agents read the file
	currentCaller = "po"
	_, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("po read: %v", err)
	}
	currentCaller = "dev"
	_, err = ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("dev read: %v", err)
	}

	// Dev edits the file — should invalidate for ALL callers
	_, err = EditFile(nil, EditFileArgs{
		Path:      path,
		OldString: "original",
		NewString: "modified",
	})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}

	// PO reads again — should get fresh content (edit invalidated all entries)
	currentCaller = "po"
	result, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("po read after edit: %v", err)
	}
	if result.Unchanged {
		t.Error("po read after edit should NOT be unchanged")
	}
	if !strings.Contains(result.Content, "modified") {
		t.Errorf("should contain 'modified', got: %s", result.Content)
	}
}

func TestFileReadCache_EmptyCallerFallback(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "nocaller.txt")
	os.WriteFile(path, []byte("hello"), 0644)

	// Read with empty caller (single-agent mode / backwards compat)
	currentCaller = ""
	result, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if result.Unchanged {
		t.Error("first read should not be unchanged")
	}

	// Second read with same empty caller — should dedup
	result, err = ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if !result.Unchanged {
		t.Error("second read with same (empty) caller should be unchanged")
	}
}

// --- byte cap (single pathological line) ---

func TestReadFile_ByteCapTruncatesSingleHugeLine(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "index.json")
	if err := os.WriteFile(path, []byte(strings.Repeat("A", 1024*1024)), 0644); err != nil {
		t.Fatal(err)
	}

	res, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !res.Truncated {
		t.Error("expected Truncated = true")
	}
	if len(res.Content) >= 300*1024 {
		t.Errorf("content not capped: %d bytes", len(res.Content))
	}
	if !strings.Contains(res.Content, "truncated") {
		t.Error("expected a truncation notice in content")
	}
}

func TestReadFile_ByteCapNotAppliedToSmallFile(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "small.txt")
	if err := os.WriteFile(path, []byte("alpha\nbeta\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if res.Truncated {
		t.Error("small file should not be truncated")
	}
	if res.Content != "1: alpha\n2: beta" {
		t.Errorf("content = %q", res.Content)
	}
}

func TestReadFile_ByteCapRuneBoundary(t *testing.T) {
	resetTestCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "utf8.txt")
	// 3-byte runes so the cap almost certainly lands mid-rune.
	if err := os.WriteFile(path, []byte(strings.Repeat("世", 200*1024)), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := ReadFile(nil, ReadFileArgs{Path: path})
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !res.Truncated {
		t.Fatal("expected truncation")
	}
	if !utf8.ValidString(res.Content) {
		t.Error("truncated content is not valid UTF-8")
	}
}

// TestReadFile_LargeProcessFilePagesWithoutLoss: a 350 KB, 2,751-line
// workflow file (the Bot's real case) is read in pages that each fit the
// model's tool-result limit, and paging covers every line exactly once.
func TestReadFile_LargeProcessFilePagesWithoutLoss(t *testing.T) {
	resetTestCache(t)
	path := filepath.Join(t.TempDir(), "workflow.md")
	var b strings.Builder
	for i := 1; i <= 2751; i++ {
		b.WriteString("rule " + strconv.Itoa(i) + " " + strings.Repeat("w", 120) + "\n")
	}
	os.WriteFile(path, []byte(b.String()), 0644)
	next, pages := 1, 0
	for next <= 2751 {
		pages++
		if pages > 200 {
			t.Fatal("paging does not progress")
		}
		off := next
		res, err := ReadFile(nil, ReadFileArgs{Path: path, Offset: &off})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Content) > readFilePageBytes || res.Truncated {
			t.Fatalf("page at %d: %d bytes, truncated=%v", off, len(res.Content), res.Truncated)
		}
		n := strings.Count(res.Content, "\n") + 1
		if !strings.HasPrefix(res.Content, strconv.Itoa(off)+": rule "+strconv.Itoa(off)+" ") {
			t.Fatalf("page at %d starts with %.30q", off, res.Content)
		}
		next = off + n
		if next <= 2751 && !strings.Contains(res.Range, "NOT the whole file") {
			t.Fatalf("partial page at %d without the continue notice: %q", off, res.Range)
		}
	}
	if next != 2752 {
		t.Fatalf("paging ended at %d", next)
	}
}

// Factory/Bot roles share one container: one role's read must not make a
// different role get "unchanged", nor count as "seen" for its edit guard.
func TestFileReadCache_RoleSessionsAreIsolated(t *testing.T) {
	resetTestCache(t)
	oldCaller := currentCaller
	t.Cleanup(func() { currentCaller = oldCaller })
	dir := t.TempDir()
	path := filepath.Join(dir, "requirements.md")
	os.WriteFile(path, []byte("req"), 0644)

	currentCaller = "chat@role-architect"
	if r, err := ReadFile(nil, ReadFileArgs{Path: path}); err != nil || r.Unchanged || r.Content == "" {
		t.Fatalf("architect first read = %+v %v", r, err)
	}
	if r, _ := ReadFile(nil, ReadFileArgs{Path: path}); !r.Unchanged || !strings.Contains(r.Note, "force=true") {
		t.Fatalf("architect second read should be unchanged with a note: %+v", r)
	}

	currentCaller = "chat@role-ux"
	if r, err := ReadFile(nil, ReadFileArgs{Path: path}); err != nil || r.Unchanged || r.Content == "" {
		t.Fatalf("ux first read must return content, got %+v %v", r, err)
	}

	// The dev role has never read it: the architect's read does not count.
	other := filepath.Join(dir, "other.md")
	os.WriteFile(other, []byte("other"), 0644)
	currentCaller = "chat@role-architect"
	ReadFile(nil, ReadFileArgs{Path: other})
	currentCaller = "chat@role-dev"
	ReadFile(nil, ReadFileArgs{Path: path}) // dev has some reads, so the guard is active
	if _, err := EditFile(nil, EditFileArgs{Path: other, OldString: "other", NewString: "x"}); err == nil {
		t.Fatal("dev edit of a file only the architect read must be refused")
	}
	// A partial read counts as seen.
	if _, err := ReadFile(nil, ReadFileArgs{Path: other, Limit: intPtr(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := EditFile(nil, EditFileArgs{Path: other, OldString: "other", NewString: "x"}); err != nil {
		t.Fatalf("edit after a partial read: %v", err)
	}
}

func intPtr(v int) *int { return &v }

// A session whose first action is an edit has not seen the file: the guard
// must refuse it even though the session has no reads yet. Unscoped callers
// (local in-process tools) keep the lenient first-use behavior.
func TestEditGuard_SessionWithZeroReadsIsRefused(t *testing.T) {
	resetTestCache(t)
	oldCaller := currentCaller
	t.Cleanup(func() { currentCaller = oldCaller })
	path := filepath.Join(t.TempDir(), "a.js")
	os.WriteFile(path, []byte("old"), 0644)

	currentCaller = "chat@fresh-session"
	_, err := EditFile(nil, EditFileArgs{Path: path, OldString: "old", NewString: "new"})
	if err == nil || !strings.Contains(err.Error(), "no current read") {
		t.Fatalf("first edit of an unread file by a session = %v, want refusal", err)
	}
	if _, err := ReadFile(nil, ReadFileArgs{Path: path}); err != nil {
		t.Fatal(err)
	}
	if _, err := EditFile(nil, EditFileArgs{Path: path, OldString: "old", NewString: "new"}); err != nil {
		t.Fatalf("edit after read: %v", err)
	}

	currentCaller = ""
	os.WriteFile(path, []byte("old"), 0644)
	resetTestCache(t)
	if _, err := EditFile(nil, EditFileArgs{Path: path, OldString: "old", NewString: "new"}); err != nil {
		t.Fatalf("unscoped caller with an empty cache stays lenient: %v", err)
	}
}

// Session A's edit invalidates session B's read (B's copy is stale), so B's
// next edit is refused with a message that covers "changed since".
func TestEditGuard_OtherSessionEditInvalidatesRead(t *testing.T) {
	resetTestCache(t)
	oldCaller := currentCaller
	t.Cleanup(func() { currentCaller = oldCaller })
	path := filepath.Join(t.TempDir(), "a.js")
	os.WriteFile(path, []byte("one two"), 0644)

	currentCaller = "chat@b"
	ReadFile(nil, ReadFileArgs{Path: path})
	currentCaller = "chat@a"
	ReadFile(nil, ReadFileArgs{Path: path})
	if _, err := EditFile(nil, EditFileArgs{Path: path, OldString: "one", NewString: "1"}); err != nil {
		t.Fatal(err)
	}
	currentCaller = "chat@b"
	_, err := EditFile(nil, EditFileArgs{Path: path, OldString: "two", NewString: "2"})
	if err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("stale session edit = %v, want a refusal mentioning the change", err)
	}
}

// Eviction removes idle sessions' entries before an active session loses any.
func TestFileReadCache_EvictsIdleSessionsFirst(t *testing.T) {
	resetTestCache(t)
	oldCaller, oldNow := currentCaller, timeNowUnixNano
	t.Cleanup(func() { currentCaller, timeNowUnixNano = oldCaller, oldNow })
	var clock int64
	timeNowUnixNano = func() int64 { clock++; return clock }

	c := LoadFileReadCache()
	currentCaller = "chat@active"
	for i := 0; i < 10; i++ { // oldest entries, but the session stays active
		c.Set(buildCacheKey(fmt.Sprintf("/w/active-%d", i), 1, 0), CacheEntry{Source: "read"})
	}
	currentCaller = "chat@finished"
	for i := 0; i < maxCacheSize; i++ {
		c.Set(buildCacheKey(fmt.Sprintf("/w/done-%d", i), 1, 0), CacheEntry{Source: "read"})
	}
	currentCaller = "chat@active"
	c.Set(buildCacheKey("/w/active-new", 1, 0), CacheEntry{Source: "read"})
	c.Save()

	got := LoadFileReadCache()
	if len(got.Entries) != maxCacheSize {
		t.Fatalf("entries = %d, want %d", len(got.Entries), maxCacheSize)
	}
	currentCaller = "chat@active"
	for i := 0; i < 10; i++ {
		if !got.HasSeenEntry(fmt.Sprintf("/w/active-%d", i)) {
			t.Fatalf("active session lost /w/active-%d while an idle session had entries", i)
		}
	}
}

// The caller reaches the cache through ExecuteTool (as `astonish node`
// passes it), and a "|" in a caller cannot break the key format.
func TestExecuteTool_CallerScopesCache(t *testing.T) {
	resetTestCache(t)
	oldCaller := currentCaller
	t.Cleanup(func() { currentCaller = oldCaller })
	path := filepath.Join(t.TempDir(), "a.md")
	os.WriteFile(path, []byte("x"), 0644)
	read := func(caller string) ReadFileResult {
		t.Helper()
		out, err := ExecuteTool(context.Background(), "read_file", map[string]any{"path": path}, caller)
		if err != nil {
			t.Fatal(err)
		}
		r, ok := out.(ReadFileResult)
		if !ok {
			t.Fatalf("result type %T", out)
		}
		return r
	}
	if r := read("chat@one"); r.Unchanged {
		t.Fatal("first read unchanged")
	}
	if r := read("chat@one"); !r.Unchanged {
		t.Fatal("repeat read by the same session should be unchanged")
	}
	if r := read("chat@two|x"); r.Unchanged {
		t.Fatal("another session's first read must return content")
	}
	for k := range LoadFileReadCache().Entries {
		if parseCacheKeyPath(k) != path {
			t.Fatalf("key %q does not parse back to the path", k)
		}
	}
}
