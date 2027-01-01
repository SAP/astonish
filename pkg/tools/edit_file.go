package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/SAP/astonish/pkg/codeintel"
	"google.golang.org/adk/tool"
)

// EditFileArgs are the arguments for the edit_file tool.
type EditFileArgs struct {
	Path       string `json:"path" jsonschema:"Absolute path to the file to edit"`
	OldString  string `json:"old_string" jsonschema:"Text to find in the file. Exact string match by default or a regex pattern if regex is true"`
	NewString  string `json:"new_string" jsonschema:"Replacement text. For regex mode use $1 etc. to reference capture groups"`
	Regex      bool   `json:"regex,omitempty" jsonschema:"Treat old_string as a regular expression pattern (default false)"`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"Replace all occurrences instead of just the first (default false)"`
}

// EditFileResult is the result of the edit_file tool.
type EditFileResult struct {
	Success             bool   `json:"success"`
	Path                string `json:"path"`
	Replacements        int    `json:"replacements"`
	Message             string `json:"message"`
	VerificationContext string `json:"verification_context,omitempty"`
}

// EditFile performs a find-and-replace operation on a file.
func EditFile(ctx tool.Context, args EditFileArgs) (EditFileResult, error) {
	if args.Path == "" {
		return EditFileResult{}, fmt.Errorf("path is required")
	}
	if args.OldString == "" {
		return EditFileResult{}, fmt.Errorf("old_string is required")
	}

	args.Path = expandPath(args.Path)

	// Must-read-before-edit guard: if the cache is active (has any read entries),
	// verify that this specific file has been observed before allowing edits.
	// This prevents hallucinated edits where the LLM guesses file content. A
	// prior read, edit, OR write counts as "observed" — a successful edit/write
	// leaves the agent knowing the file's current content, so consecutive edits
	// to the same file must not be blocked (that false positive forced needless
	// re-reads). See EditGuardActive for when the guard applies.
	cache := LoadFileReadCache()
	if cache != nil && cache.EditGuardActive() && !cache.HasSeenEntry(args.Path) {
		// An error, not a success-shaped result: models must see the edit
		// did not happen. Covers both causes: never read by this session, or
		// changed (and so invalidated) since its read.
		return EditFileResult{}, fmt.Errorf("edit refused: this session has no current read of %s (never read here, or the file changed since); call read_file on it first, then retry the edit", args.Path)
	}

	// Read the file
	data, err := os.ReadFile(args.Path)
	if err != nil {
		return EditFileResult{}, fmt.Errorf("failed to read file: %w", err)
	}
	content := string(data)

	var newContent string
	var replacements int

	if args.Regex {
		newContent, replacements, err = editFileRegex(content, args.OldString, args.NewString, args.ReplaceAll)
		if err != nil {
			return EditFileResult{}, err
		}
	} else {
		newContent, replacements, err = editFileExact(content, args.OldString, args.NewString, args.ReplaceAll)
		if err != nil {
			return EditFileResult{}, err
		}
	}

	// Write the modified content back
	if err := os.WriteFile(args.Path, []byte(newContent), 0644); err != nil {
		return EditFileResult{}, fmt.Errorf("failed to write file: %w", err)
	}

	// Build a unified-style hunk around the first edit site (pre-edit location).
	verificationCtx, editLine := buildVerificationContext(
		args.Path, content, newContent, args.OldString, args.NewString, args.Regex,
	)

	// Invalidate cache entries for this path
	if cache != nil {
		cache.InvalidatePath(args.Path)
		// Update with new mtime, source="edit"
		info, statErr := os.Stat(args.Path)
		if statErr == nil {
			lines := strings.Split(newContent, "\n")
			totalLines := len(lines)
			if totalLines > 0 && lines[totalLines-1] == "" {
				totalLines--
			}
			cache.Set(buildCacheKey(args.Path, 1, 0), CacheEntry{
				MtimeNs:    info.ModTime().UnixNano(),
				TotalLines: totalLines,
				Offset:     1,
				Limit:      0,
				Source:     "edit",
				Verified:   true,
			})
			cache.Save()
		}
	}
	if root, err := os.Getwd(); err == nil {
		codeintel.Invalidate(root)
	}

	msg := fmt.Sprintf("Replaced %d occurrence(s) in %s", replacements, args.Path)
	if editLine > 0 {
		msg = fmt.Sprintf("Replaced %d occurrence(s) in %s (line %d)", replacements, args.Path, editLine)
	}
	return EditFileResult{
		Success:             true,
		Path:                args.Path,
		Replacements:        replacements,
		Message:             msg,
		VerificationContext: verificationCtx,
	}, nil
}

// buildVerificationContext builds a compact unified-style hunk around the first
// replacement site. Location is always derived from the pre-edit file so
// deletions (empty newString) and short replacements that also appear earlier
// in the file still point at the correct region.
//
// Returns the hunk text and the 1-based start line of the edit (0 if unknown).
func buildVerificationContext(path, oldContent, newContent, oldString, newString string, isRegex bool) (string, int) {
	matchStart, removedText, addedText, ok := locateFirstEdit(oldContent, oldString, newString, isRegex)
	if !ok {
		return "", 0
	}

	oldLines := splitFileLines(oldContent)
	newLines := splitFileLines(newContent)
	removedLines := splitMatchLines(removedText)
	addedLines := splitMatchLines(addedText)

	// 0-based line index of the first character of the match.
	startLine0 := 0
	if matchStart > 0 {
		startLine0 = strings.Count(oldContent[:matchStart], "\n")
	}
	startLine1 := startLine0 + 1 // 1-based for display / header

	const contextRadius = 3
	const maxBodyLines = 30

	beforeStart := startLine0 - contextRadius
	if beforeStart < 0 {
		beforeStart = 0
	}
	// After-context in the new file begins just past the inserted lines.
	afterStartNew := startLine0 + len(addedLines)
	afterEndNew := afterStartNew + contextRadius
	if afterEndNew > len(newLines) {
		afterEndNew = len(newLines)
	}

	// Budget: prefer showing the change itself; trim context if needed.
	changeLines := len(removedLines) + len(addedLines)
	beforeBudget := contextRadius
	afterBudget := contextRadius
	if changeLines+beforeBudget+afterBudget > maxBodyLines {
		// Give leftover to context evenly; always keep the change when possible.
		remaining := maxBodyLines - changeLines
		if remaining < 0 {
			// Extremely large replacement: truncate change blocks below.
			beforeBudget = 0
			afterBudget = 0
		} else {
			beforeBudget = remaining / 2
			afterBudget = remaining - beforeBudget
		}
	}
	if startLine0-beforeStart > beforeBudget {
		beforeStart = startLine0 - beforeBudget
	}
	if afterEndNew-afterStartNew > afterBudget {
		afterEndNew = afterStartNew + afterBudget
	}

	name := filepath.Base(path)
	if name == "" || name == "." {
		name = path
	}

	var sb strings.Builder
	sb.WriteString("@@ ")
	sb.WriteString(name)
	sb.WriteByte(':')
	sb.WriteString(strconv.Itoa(startLine1))
	sb.WriteByte('\n')

	// Context before (old line numbers; unchanged lines share the same numbers).
	for i := beforeStart; i < startLine0 && i < len(oldLines); i++ {
		writeHunkLine(&sb, ' ', i+1, oldLines[i])
	}

	// Diff the removed/added blocks line-by-line so unchanged lines within the
	// replacement are shown as context rather than as a paired -/+ churn. Only
	// the lines that actually differ carry a - or + marker.
	changeRows := diffMatchLines(removedLines, addedLines, startLine1)
	if changeLines > maxBodyLines {
		changeRows = truncateChangeRows(changeRows, maxBodyLines)
	}
	for _, row := range changeRows {
		if row.text == "…" {
			sb.WriteString("  …\n")
			continue
		}
		writeHunkLine(&sb, row.marker, row.lineNum, row.text)
	}

	// Context after (new line numbers post-edit).
	for i := afterStartNew; i < afterEndNew; i++ {
		writeHunkLine(&sb, ' ', i+1, newLines[i])
	}

	return strings.TrimRight(sb.String(), "\n"), startLine1
}

// locateFirstEdit finds the first replacement site in oldContent and returns
// the byte offset, the removed text, and the text that replaces it.
func locateFirstEdit(oldContent, oldString, newString string, isRegex bool) (matchStart int, removed, added string, ok bool) {
	if isRegex {
		re, err := regexp.Compile(oldString)
		if err != nil {
			return 0, "", "", false
		}
		loc := re.FindStringIndex(oldContent)
		if loc == nil {
			return 0, "", "", false
		}
		matched := oldContent[loc[0]:loc[1]]
		return loc[0], matched, re.ReplaceAllString(matched, newString), true
	}
	idx := strings.Index(oldContent, oldString)
	if idx < 0 {
		return 0, "", "", false
	}
	return idx, oldString, newString, true
}

func splitFileLines(content string) []string {
	if content == "" {
		return nil
	}
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// splitMatchLines splits a match/replacement fragment into display lines.
// An empty string means no lines (pure insertion or pure deletion).
func splitMatchLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// changeRow is one line of a line-level diff between the removed and added
// blocks of an edit. Context (unchanged) lines carry a space marker and their
// old line number; removed lines carry '-' with old numbering; added lines
// carry '+' with new numbering.
type changeRow struct {
	marker  rune
	lineNum int
	text    string
}

// diffMatchLines computes a line-level LCS diff of the removed vs. added blocks
// so unchanged lines inside a replacement render as context instead of a paired
// -/+ churn. startLine1 is the 1-based file line where the block begins; old and
// new numbering advance independently as the diff is walked.
func diffMatchLines(removed, added []string, startLine1 int) []changeRow {
	m, n := len(removed), len(added)
	// LCS length table.
	lcs := make([][]int, m+1)
	for i := range lcs {
		lcs[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if removed[i] == added[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	var rows []changeRow
	i, j := 0, 0
	oldN, newN := startLine1, startLine1
	for i < m && j < n {
		switch {
		case removed[i] == added[j]:
			rows = append(rows, changeRow{marker: ' ', lineNum: oldN, text: removed[i]})
			i, j, oldN, newN = i+1, j+1, oldN+1, newN+1
		case lcs[i+1][j] >= lcs[i][j+1]:
			rows = append(rows, changeRow{marker: '-', lineNum: oldN, text: removed[i]})
			i, oldN = i+1, oldN+1
		default:
			rows = append(rows, changeRow{marker: '+', lineNum: newN, text: added[j]})
			j, newN = j+1, newN+1
		}
	}
	for ; i < m; i++ {
		rows = append(rows, changeRow{marker: '-', lineNum: oldN, text: removed[i]})
		oldN++
	}
	for ; j < n; j++ {
		rows = append(rows, changeRow{marker: '+', lineNum: newN, text: added[j]})
		newN++
	}
	return rows
}

// truncateChangeRows keeps a balanced sample of a large change block, inserting
// a single "…" gap row when rows are dropped.
func truncateChangeRows(rows []changeRow, maxRows int) []changeRow {
	if len(rows) <= maxRows || maxRows < 2 {
		return rows
	}
	head := maxRows / 2
	tail := maxRows - head - 1 // reserve one slot for the gap marker
	out := make([]changeRow, 0, maxRows)
	out = append(out, rows[:head]...)
	out = append(out, changeRow{text: "…"})
	out = append(out, rows[len(rows)-tail:]...)
	return out
}

func writeHunkLine(sb *strings.Builder, marker rune, lineNum int, text string) {
	sb.WriteRune(marker)
	sb.WriteByte(' ')
	sb.WriteString(strconv.Itoa(lineNum))
	sb.WriteString("| ")
	sb.WriteString(text)
	sb.WriteByte('\n')
}

const verificationMaxBodyLines = 30

// buildWriteVerificationContext builds a compact unified-style hunk for write_file.
// Create: all '+' lines. Overwrite: '-' old lines then '+' new lines (both capped).
func buildWriteVerificationContext(path, oldContent, newContent string, existed bool) string {
	name := filepath.Base(path)
	if name == "" || name == "." {
		name = path
	}
	oldLines := splitFileLines(oldContent)
	newLines := splitFileLines(newContent)

	var sb strings.Builder
	if !existed || len(oldLines) == 0 {
		sb.WriteString("@@ ")
		sb.WriteString(name)
		sb.WriteString(":1 (created)\n")
		writeTruncatedHunkLines(&sb, '+', newLines, verificationMaxBodyLines)
		return strings.TrimRight(sb.String(), "\n")
	}

	sb.WriteString("@@ ")
	sb.WriteString(name)
	sb.WriteString(":1 (overwritten, ")
	sb.WriteString(strconv.Itoa(len(oldLines)))
	sb.WriteString("→")
	sb.WriteString(strconv.Itoa(len(newLines)))
	sb.WriteString(" lines)\n")

	// Split budget evenly between removals and additions.
	maxEach := verificationMaxBodyLines / 2
	if maxEach < 1 {
		maxEach = 1
	}
	writeTruncatedHunkLines(&sb, '-', oldLines, maxEach)
	writeTruncatedHunkLines(&sb, '+', newLines, maxEach)
	return strings.TrimRight(sb.String(), "\n")
}

// writeTruncatedHunkLines emits marker lines with 1-based numbering, appending
// a "…" row when lines exceeds maxLines.
func writeTruncatedHunkLines(sb *strings.Builder, marker rune, lines []string, maxLines int) {
	if maxLines < 1 {
		maxLines = 1
	}
	n := len(lines)
	show := n
	truncated := false
	if show > maxLines {
		show = maxLines
		truncated = true
	}
	for i := 0; i < show; i++ {
		writeHunkLine(sb, marker, i+1, lines[i])
	}
	if truncated {
		sb.WriteString("  …\n")
	}
}

// editFileExact performs exact string matching and replacement.
func editFileExact(content, oldString, newString string, replaceAll bool) (string, int, error) {
	count := strings.Count(content, oldString)
	if count == 0 {
		return "", 0, fmt.Errorf("old_string not found in file: %s", editNotFoundHint(content, oldString))
	}

	if count > 1 && !replaceAll {
		return "", 0, fmt.Errorf("found %d matches for old_string; set replace_all=true to replace all, or provide more context to match uniquely", count)
	}

	if replaceAll {
		return strings.ReplaceAll(content, oldString, newString), count, nil
	}

	// Replace first occurrence only
	result := strings.Replace(content, oldString, newString, 1)
	return result, 1, nil
}

// editFileRegex performs regex-based matching and replacement.
func editFileRegex(content, pattern, replacement string, replaceAll bool) (string, int, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", 0, fmt.Errorf("invalid regex pattern: %w", err)
	}

	matches := re.FindAllStringIndex(content, -1)
	count := len(matches)
	if count == 0 {
		return "", 0, fmt.Errorf("regex pattern matched no occurrences in file")
	}

	if count > 1 && !replaceAll {
		return "", 0, fmt.Errorf("regex matched %d occurrences; set replace_all=true to replace all, or refine the pattern", count)
	}

	if replaceAll {
		result := re.ReplaceAllString(content, replacement)
		return result, count, nil
	}

	// Replace first occurrence only
	firstMatch := re.FindStringIndex(content)
	if firstMatch == nil {
		return "", 0, fmt.Errorf("regex pattern matched no occurrences in file")
	}
	matched := content[firstMatch[0]:firstMatch[1]]
	replaced := re.ReplaceAllString(matched, replacement)
	result := content[:firstMatch[0]] + replaced + content[firstMatch[1]:]
	return result, 1, nil
}

// collapseSpace maps every run of whitespace to one space.
func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// editNotFoundHint says why an exact old_string is not in content, so the
// next attempt copies the right text instead of guessing again (models
// looped on "old_string not found" for guessed headings and reflowed
// lines).
func editNotFoundHint(content, oldString string) string {
	if strings.Contains(content, "\r\n") && !strings.Contains(oldString, "\r") &&
		strings.Contains(strings.ReplaceAll(content, "\r\n", "\n"), oldString) {
		return "the file uses CRLF (\\r\\n) line endings and old_string uses \\n; include the \\r or edit line by line"
	}
	lineOf := func(idx int) int { return strings.Count(content[:idx], "\n") + 1 }
	// The whitespace-insensitive search copies the file; skip it for huge
	// files (the hint is only a convenience on the failure path).
	if len(content) <= editHintMaxBytes {
		if i := indexIgnoringSpace(content, oldString); i >= 0 {
			return fmt.Sprintf("the text exists with different whitespace or line breaks (near line %d); read_file that range and copy old_string exactly", lineOf(i))
		}
	}
	// Anchor on the first line of old_string that occurs exactly once in the
	// file: a common line (`if err != nil {`, `</div>`) would point at the
	// wrong place.
	common := ""
	for _, l := range strings.Split(oldString, "\n") {
		l = strings.TrimSpace(l)
		if len(l) < 4 {
			continue
		}
		switch n := strings.Count(content, l); {
		case n == 1:
			i := strings.Index(content, l)
			return fmt.Sprintf("its line %q is at line %d, but the text around it differs; read_file around line %d and copy old_string exactly", clipHint(l), lineOf(i), lineOf(i))
		case n > 1 && common == "":
			common = fmt.Sprintf("its line %q appears %d times (first at line %d) and no line of it is unique, so the location is unclear; read_file the region you mean and copy old_string exactly", clipHint(l), n, lineOf(strings.Index(content, l)))
		}
	}
	if common != "" {
		return common
	}
	return "none of its lines is in the file (the text may be guessed, or the file changed); read_file the file again before editing"
}

// indexIgnoringSpace returns the byte offset in content where needle
// starts when runs of whitespace are treated as equal, or -1.
func indexIgnoringSpace(content, needle string) int {
	want := collapseSpace(needle)
	if want == "" {
		return -1
	}
	// Collapse content while remembering each kept byte's original offset.
	var b strings.Builder
	offs := make([]int, 0, len(content))
	inSpace := true // drop leading whitespace
	for i, r := range content {
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				offs = append(offs, i)
				inSpace = true
			}
			continue
		}
		inSpace = false
		n := b.Len()
		b.WriteRune(r)
		for ; n < b.Len(); n++ {
			offs = append(offs, i)
		}
	}
	at := strings.Index(b.String(), want)
	if at < 0 {
		return -1
	}
	return offs[at]
}

// editHintMaxBytes bounds the file size for the whitespace-insensitive hint.
const editHintMaxBytes = 4 << 20

// clipHint shortens s to 60 characters (runes, not bytes).
func clipHint(s string) string {
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}
