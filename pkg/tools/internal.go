package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SAP/astonish/pkg/codeintel"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/email"
	astonishmcp "github.com/SAP/astonish/pkg/mcp"
	"github.com/SAP/astonish/pkg/pathscope"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

// --- Credential store file access protection ---

// protectedFileNames are filenames within the config directory that must never
// be accessed by LLM tools. These contain the encryption key and encrypted secrets.
var protectedFileNames = []string{".store_key", "credentials.enc"}

// --- Filesystem scope confinement (defense-in-depth) ---
//
// scopeRoot, when non-empty, is the absolute project root that shell_command
// operands must stay within. It is a SECONDARY guard: the primary enforcement
// is the code-mode folder-access gate in pkg/agent (SessionAuthPolicy), which
// prompts the user for out-of-scope paths. This guard exists so the boundary
// still holds on code paths that bypass the agent gate (e.g. the ReAct planner
// or scheduler auto-approve) and cannot surface an interactive prompt: there,
// an out-of-scope command is rejected outright rather than silently allowed.
//
// It is OFF by default (empty root) so personal/CLI and every existing test
// keep their current unrestricted behavior; the code-mode launcher opts in via
// SetScopeRoot.
var scopeRoot = struct {
	sync.RWMutex
	root string
}{}

// SetScopeRoot enables (non-empty) or disables (empty) shell_command filesystem
// confinement to the given project root. The root is normalized once.
func SetScopeRoot(root string) {
	scopeRoot.Lock()
	defer scopeRoot.Unlock()
	scopeRoot.root = pathscope.NormalizeDir(root)
}

// getScopeRoot returns the current confinement root ("" = disabled).
func getScopeRoot() string {
	scopeRoot.RLock()
	defer scopeRoot.RUnlock()
	return scopeRoot.root
}

// commandTouchesOutOfScope reports the first path operand in command that
// resolves outside root, or ("", false) if none / confinement disabled. Reuses
// the SAME extraction + containment logic as the agent gate (pkg/pathscope).
func commandTouchesOutOfScope(command, root string) (string, bool) {
	if root == "" {
		return "", false
	}
	for _, tok := range pathscope.ExtractCommandPaths(command) {
		abs := pathscope.NormalizePathInRoot(tok, root)
		if abs == "" {
			continue
		}
		if !pathscope.PathWithin(root, abs) {
			return abs, true
		}
	}
	return "", false
}

// isProtectedPath returns true if the given file path resolves to a protected
// credential store file inside the config directory.
func isProtectedPath(filePath string) bool {
	configDir, err := config.GetConfigDir()
	if err != nil {
		return false
	}

	// Resolve to absolute and follow symlinks to prevent bypass via relative paths or links
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		absPath = filePath
	}
	resolvedPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		resolvedPath = absPath
	}

	for _, name := range protectedFileNames {
		protectedPath := filepath.Join(configDir, name)
		resolvedProtected, err := filepath.EvalSymlinks(protectedPath)
		if err != nil {
			resolvedProtected = protectedPath
		}
		if resolvedPath == resolvedProtected || absPath == protectedPath {
			return true
		}
	}
	return false
}

// expandPath resolves ~ to the user's home directory. Delegates to
// pathscope.ExpandHome so tool path resolution and the authorization gate
// agree on the same expansion (single source of truth).
func expandPath(path string) string {
	return pathscope.ExpandHome(path)
}

// commandReferencesProtectedFile checks if a shell command string references
// protected credential store files. Returns true and the matched filename
// if found. This is a best-effort check for defense-in-depth — it catches
// common patterns like cat, cp, xxd, base64, etc.
func commandReferencesProtectedFile(command string) (bool, string) {
	configDir, err := config.GetConfigDir()
	if err != nil {
		return false, ""
	}

	for _, name := range protectedFileNames {
		// Full path match
		fullPath := filepath.Join(configDir, name)
		if strings.Contains(command, fullPath) {
			return true, name
		}
	}

	// Also check for the bare filename — catches cases where the command
	// uses cd or relative paths to reach the config dir
	for _, name := range protectedFileNames {
		if strings.Contains(command, name) {
			return true, name
		}
	}

	return false, ""
}

// --- Read File Tool ---

type ReadFileArgs struct {
	Path   string `json:"path" jsonschema:"Absolute path to the file to read"`
	Offset *int   `json:"offset,omitempty" jsonschema:"Line number to start reading from (1-indexed). Omit to start from line 1."`
	Limit  *int   `json:"limit,omitempty" jsonschema:"Maximum number of lines to read. Omit to read to end of file (large files are auto-capped; page with offset/limit)."`
	Force  bool   `json:"force,omitempty" jsonschema:"Bypass the read cache and always return file content even if unchanged since last read. Use when you no longer have the file content in your conversation history."`
}

// readFileSoftCapLines bounds how many lines an unbounded read_file returns for
// a large file. Reading whole large files repeatedly is the dominant cause of
// context bloat (and thus slow inference) in agentic coding loops, so an
// omitted Limit yields a paged window rather than the entire file. Callers can
// always page with offset/limit or pass an explicit large Limit.
const readFileSoftCapLines = 400

// readFileSoftCapBytes bounds the total bytes read_file returns. The line cap
// cannot catch a SINGLE pathological line (generated indexes, minified bundles,
// one-line JSON), which is exactly what blew up a session transcript. This is
// the last guard before tool output is persisted to the session JSONL.
const readFileSoftCapBytes = 256 * 1024

// readFilePageBytes bounds one read_file page (whole lines). It stays under
// the agent's 50 KB tool-result limit (agent.maxToolResponseBytes) with room
// for the JSON envelope, so a page reaches the model complete.
const readFilePageBytes = 40 * 1024

type ReadFileResult struct {
	Content    string `json:"content"`
	TotalLines int    `json:"total_lines"`
	Range      string `json:"range,omitempty"`
	Unchanged  bool   `json:"unchanged,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	Note       string `json:"note,omitempty"`
}

// readFileUnchangedNote explains an "unchanged" reply, which carries no content.
const readFileUnchangedNote = "Unchanged since your earlier read_file of this range; content omitted. If you no longer have it, use force=true."

func ReadFile(ctx tool.Context, args ReadFileArgs) (ReadFileResult, error) {
	if strings.TrimSpace(args.Path) == "" {
		return ReadFileResult{}, fmt.Errorf("path is required (use the read_file 'path' argument, not 'file_path')")
	}
	args.Path = expandPath(args.Path)
	if isProtectedPath(args.Path) {
		return ReadFileResult{}, fmt.Errorf("access denied: this file is part of the credential store and cannot be read")
	}
	if err := refuseBinaryFile(args.Path); err != nil {
		return ReadFileResult{}, err
	}

	// Determine offset and limit
	offset := 1
	if args.Offset != nil && *args.Offset > 0 {
		offset = *args.Offset
	}
	limit := 0 // 0 means "read to end"
	if args.Limit != nil && *args.Limit > 0 {
		limit = *args.Limit
	}

	// Soft cap: when the caller did NOT request an explicit line limit, avoid
	// dumping an entire large file into the model's context (which bloats the
	// prompt and slows inference). Read a bounded window instead and let the
	// Range notice guide the model to page (offset/limit) or jump with
	// grep_search / code_definition. An explicit Limit always wins; a caller
	// that truly wants the whole file can pass a large Limit.
	softCapped := false
	if args.Limit == nil {
		if info, statErr := os.Stat(args.Path); statErr == nil {
			// Cheap size gate first (avoids line-counting tiny files); ~120 chars/line
			// heuristic keeps the check O(1) before the real line count below.
			if info.Size() > int64(readFileSoftCapLines*120) {
				limit = readFileSoftCapLines
				softCapped = true
			}
		}
	}

	// Check the read cache (mtime-based dedup)
	if !args.Force {
		cache := LoadFileReadCache()
		if cache != nil {
			cacheKey := buildCacheKey(args.Path, offset, limit)
			if entry, ok := cache.Get(cacheKey); ok && entry.Source == "read" {
				// stat the file to compare mtime
				info, err := os.Stat(args.Path)
				if err == nil {
					currentMtime := info.ModTime().UnixNano()
					// Coarse filesystem timestamps can keep mtime equal across a
					// rewrite; a size change always invalidates the entry.
					if currentMtime == entry.MtimeNs && info.Size() == entry.SizeBytes {
						// Cache hit — file unchanged
						slog.Info("file_read_cache", "hit", true, "path", args.Path, "offset", offset, "limit", limit)
						rangeStr := ""
						if entry.TotalLines > 0 {
							if limit > 0 {
								end := offset + limit - 1
								if end > entry.TotalLines {
									end = entry.TotalLines
								}
								rangeStr = fmt.Sprintf("lines %d-%d of %d", offset, end, entry.TotalLines)
							} else {
								rangeStr = fmt.Sprintf("lines %d-%d of %d", offset, entry.TotalLines, entry.TotalLines)
							}
						}
						return ReadFileResult{
							Unchanged:  true,
							TotalLines: entry.TotalLines,
							Range:      rangeStr,
							Note:       readFileUnchangedNote,
						}, nil
					}
					slog.Info("file_read_cache", "hit", false, "path", args.Path, "reason", "mtime_changed")
				}
			}
		}
	}

	// Read the file
	data, err := os.ReadFile(args.Path)
	if err != nil {
		return ReadFileResult{}, fmt.Errorf("failed to read file: %w", err)
	}
	content := string(data)

	// Split into lines
	lines := strings.Split(content, "\n")
	totalLines := len(lines)
	// If the file ends with a newline, the last element is empty — don't count it as a line
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		totalLines = len(lines) - 1
		lines = lines[:totalLines]
	}

	// Apply range
	startIdx := offset - 1 // convert to 0-indexed
	if startIdx < 0 {
		startIdx = 0
	}
	if startIdx > totalLines {
		startIdx = totalLines
	}
	endIdx := totalLines
	if limit > 0 {
		endIdx = startIdx + limit
		if endIdx > totalLines {
			endIdx = totalLines
		}
	}

	// Add line numbers. A page ends on a whole line within readFilePageBytes,
	// so it always fits the model's tool-result limit and is never cut in the
	// middle; the range tells the model exactly where to continue.
	var sb strings.Builder
	pageCut := false
	for i := startIdx; i < endIdx; i++ {
		var line strings.Builder
		if i > startIdx {
			line.WriteByte('\n')
		}
		line.WriteString(strconv.Itoa(i + 1)) // 1-indexed
		line.WriteString(": ")
		line.WriteString(lines[i])
		if i > startIdx && sb.Len()+line.Len() > readFilePageBytes {
			endIdx, pageCut = i, true
			break
		}
		sb.WriteString(line.String())
	}

	// Build range string
	rangeStr := ""
	if limit > 0 || offset > 1 {
		rangeStr = fmt.Sprintf("lines %d-%d of %d", startIdx+1, endIdx, totalLines)
	}
	// When the read stopped before the end, tell the model how to get the rest.
	if (softCapped || pageCut) && endIdx < totalLines {
		rangeStr = fmt.Sprintf("lines %d-%d of %d (NOT the whole file: %d more lines. Continue with offset=%d until line %d to read all of it, or use grep_search to jump to one section)",
			startIdx+1, endIdx, totalLines, totalLines-endIdx, endIdx+1, totalLines)
	}

	// Update cache
	cache := LoadFileReadCache()
	if cache != nil {
		info, err := os.Stat(args.Path)
		if err == nil {
			cacheKey := buildCacheKey(args.Path, offset, limit)
			cache.Set(cacheKey, CacheEntry{
				MtimeNs:    info.ModTime().UnixNano(),
				SizeBytes:  info.Size(),
				TotalLines: totalLines,
				Offset:     offset,
				Limit:      limit,
				Source:     "read",
				Verified:   true,
			})
			cache.Save()
		}
	}

	// Byte cap: the line cap above cannot bound a file whose content is one
	// enormous line. Truncate on a UTF-8 rune boundary so the JSON response
	// stays valid.
	outContent := sb.String()
	truncated := false
	if len(outContent) > readFileSoftCapBytes {
		total := len(outContent)
		cut := readFileSoftCapBytes
		for cut > 0 && !utf8.ValidString(outContent[:cut]) {
			cut--
		}
		outContent = outContent[:cut] + fmt.Sprintf("\n\n[truncated: %d of %d bytes shown. This file has very long lines; use grep_search or offset/limit to target a region.]", cut, total)
		truncated = true
	}

	return ReadFileResult{
		Content:    outContent,
		TotalLines: totalLines,
		Range:      rangeStr,
		Truncated:  truncated,
	}, nil
}

// readFileBinarySampleBytes is how much of a file read_file inspects to decide
// whether it is text.
const readFileBinarySampleBytes = 8192

// refuseBinaryFile returns an error when path is a regular file whose leading
// sample contains a NUL byte or is not valid UTF-8. Missing files, directories
// and empty files return nil so the normal read path keeps its behavior.
func refuseBinaryFile(path string) error {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	buf := make([]byte, readFileBinarySampleBytes)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil
	}
	if !looksBinary(buf[:n], n == readFileBinarySampleBytes) {
		return nil
	}
	ext := filepath.Ext(path)
	switch strings.ToLower(ext) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return fmt.Errorf("%s is an image (%s, %d bytes); read_file only returns text. Use view_image to look at it", path, ext, info.Size())
	}
	if ext == "" {
		ext = "no extension"
	}
	return fmt.Errorf("%s is a binary file (%s, %d bytes); read_file only returns text. Use read_pdf for PDFs, shell tools (file, unzip -l, ffprobe, python) to inspect it, or the browser to view an image", path, ext, info.Size())
}

// looksBinary reports whether sample is not text. When the sample was cut at
// the sample limit, an incomplete rune at its end is tolerated.
func looksBinary(sample []byte, cut bool) bool {
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	if utf8.Valid(sample) {
		return false
	}
	if cut {
		for trim := 1; trim <= 3 && trim < len(sample); trim++ {
			if utf8.Valid(sample[:len(sample)-trim]) {
				return false
			}
		}
	}
	return true
}

// --- Load File Tool ---

type LoadFileArgs struct {
	Path  string `json:"path" jsonschema:"Absolute path to the file to publish to the user's Files section"`
	Title string `json:"title,omitempty" jsonschema:"Optional display title for the file in the Files section"`
}

type LoadFileResult struct {
	InspectedSHA256 string `json:"inspected_sha256,omitempty"`
	Path            string `json:"path,omitempty"`
	Title           string `json:"title,omitempty"`
	SizeBytes       int64  `json:"size_bytes,omitempty"`
	TotalLines      int    `json:"total_lines"`
}

// LoadFile publishes a file to the user-facing Files section WITHOUT returning
// its content to the model. It returns metadata only; the Studio browser fetches
// the complete file directly. The artifact itself is captured by the agent's
// after-tool callback keyed on the tool name "load_file". This is the counterpart
// to read_file: read_file loads content into the model's context, load_file loads
// the file for the user.
func LoadFile(ctx tool.Context, args LoadFileArgs) (LoadFileResult, error) {
	if strings.TrimSpace(args.Path) == "" {
		return LoadFileResult{}, fmt.Errorf("path is required (use the load_file 'path' argument)")
	}
	args.Path = expandPath(args.Path)
	if isProtectedPath(args.Path) {
		return LoadFileResult{}, fmt.Errorf("access denied: this file is part of the credential store and cannot be published")
	}
	info, err := os.Stat(args.Path)
	if err != nil {
		return LoadFileResult{}, fmt.Errorf("failed to inspect file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return LoadFileResult{}, fmt.Errorf("failed to publish file: path is not a regular file")
	}
	file, err := os.Open(args.Path)
	if err != nil {
		return LoadFileResult{}, fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()
	digest := sha256.New()
	var bytesRead int64
	buffer := make([]byte, 32*1024)
	totalLines := 0
	endsWithNewline := false
	for {
		n, readErr := file.Read(buffer)
		if n > 0 {
			chunk := buffer[:n]
			bytesRead += int64(n)
			_, _ = digest.Write(chunk)
			totalLines += bytes.Count(chunk, []byte{'\n'})
			endsWithNewline = bytes.HasSuffix(chunk, []byte{'\n'})
		}
		if readErr != nil {
			if readErr != io.EOF {
				return LoadFileResult{}, fmt.Errorf("failed to inspect file: %w", readErr)
			}
			break
		}
	}
	after, statErr := file.Stat()
	if statErr != nil || !os.SameFile(info, after) || after.Size() != bytesRead || info.Size() != bytesRead || !info.ModTime().Equal(after.ModTime()) {
		return LoadFileResult{}, fmt.Errorf("file changed during inspection")
	}
	if info.Size() > 0 && !endsWithNewline {
		totalLines++
	}
	return LoadFileResult{
		InspectedSHA256: hex.EncodeToString(digest.Sum(nil)),
		Path:            args.Path,
		Title:           strings.TrimSpace(args.Title),
		SizeBytes:       info.Size(),
		TotalLines:      totalLines,
	}, nil
}

// --- Write File Tool ---

type WriteFileArgs struct {
	FilePath string `json:"path" jsonschema:"The path to the file where content will be written."`
	Content  string `json:"content" jsonschema:"The content to write to the file."`
}

type WriteFileResult struct {
	ContentChanged      *bool  `json:"content_changed,omitempty"`
	ReadbackSHA256      string `json:"readback_sha256,omitempty"`
	Message             string `json:"message"`
	Path                string `json:"path,omitempty"`
	Created             bool   `json:"created,omitempty"`
	VerificationContext string `json:"verification_context,omitempty"`
}

// tryExtractStdout attempts to extract content from an 'stdout' key if the input
// is a JSON or dict-like string (e.g., from shell_command output).
func tryExtractStdout(input string) (string, bool) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", false
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return "", false
	}

	if stdout, ok := parsed["stdout"]; ok {
		switch v := stdout.(type) {
		case string:
			return v, true
		case []interface{}:
			var lines []string
			for _, item := range v {
				lines = append(lines, fmt.Sprintf("%v", item))
			}
			return strings.Join(lines, "\n"), true
		}
	}
	return "", false
}

func WriteFile(ctx tool.Context, args WriteFileArgs) (WriteFileResult, error) {
	if strings.TrimSpace(args.FilePath) == "" {
		return WriteFileResult{}, fmt.Errorf("path is required (use the write_file 'path' argument)")
	}
	args.FilePath = expandPath(args.FilePath)
	if isProtectedPath(args.FilePath) {
		return WriteFileResult{}, fmt.Errorf("access denied: this file is part of the credential store and cannot be modified")
	}

	// Try to extract stdout from JSON (for shell_command output)
	var finalContent string
	if extracted, ok := tryExtractStdout(args.Content); ok {
		finalContent = extracted
	} else {
		finalContent = args.Content
	}

	// Capture pre-write content so overwrite can return a unified-style hunk.
	var oldContent string
	existed := false
	prewriteKnown := true
	if data, err := os.ReadFile(args.FilePath); err == nil {
		existed = true
		oldContent = string(data)
	} else if !os.IsNotExist(err) {
		// Preserve write behavior, but do not attest a change without a baseline.
		prewriteKnown = false
		existed = false
	}

	// Ensure parent directories exist
	if dir := filepath.Dir(args.FilePath); dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return WriteFileResult{}, fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	// Write to file
	if err := os.WriteFile(args.FilePath, []byte(finalContent), 0644); err != nil {
		return WriteFileResult{}, fmt.Errorf("failed to write to file %s: %w", args.FilePath, err)
	}

	// Read back the actual node filesystem, not the supplied argument. This is
	// part of the same approved write operation, never a second tool dispatch.
	observed, verifyErr := os.ReadFile(args.FilePath)
	if verifyErr != nil || !bytes.Equal(observed, []byte(finalContent)) {
		return WriteFileResult{}, fmt.Errorf("write occurred but content readback could not be verified: %v", verifyErr)
	}
	digest := sha256.Sum256(observed)

	// Invalidate cache entries for this path and update with source="write"
	cache := LoadFileReadCache()
	if cache != nil {
		cache.InvalidatePath(args.FilePath)
		info, statErr := os.Stat(args.FilePath)
		if statErr == nil {
			lines := strings.Split(finalContent, "\n")
			totalLines := len(lines)
			if totalLines > 0 && lines[totalLines-1] == "" {
				totalLines--
			}
			cache.Set(buildCacheKey(args.FilePath, 1, 0), CacheEntry{
				MtimeNs:    info.ModTime().UnixNano(),
				TotalLines: totalLines,
				Offset:     1,
				Limit:      0,
				Source:     "write",
				Verified:   true,
			})
			cache.Save()
		}
	}
	if root, err := os.Getwd(); err == nil {
		codeintel.Invalidate(root)
	}

	created := !existed
	verificationCtx := buildWriteVerificationContext(args.FilePath, oldContent, finalContent, existed)
	msg := fmt.Sprintf("Overwrote %s", args.FilePath)
	if created {
		msg = fmt.Sprintf("Created %s", args.FilePath)
	}
	var contentChanged *bool
	if prewriteKnown {
		changed := !existed || oldContent != finalContent
		contentChanged = &changed
	}
	return WriteFileResult{
		ContentChanged:      contentChanged,
		ReadbackSHA256:      hex.EncodeToString(digest[:]),
		Message:             msg,
		Path:                args.FilePath,
		Created:             created,
		VerificationContext: verificationCtx,
	}, nil
}

type ShellCommandArgs struct {
	Command    string `json:"command" jsonschema:"The shell command to execute"`
	Timeout    int    `json:"timeout,omitempty" jsonschema:"Timeout in seconds. Default 120. Max 3600."`
	WorkingDir string `json:"working_dir,omitempty" jsonschema:"Working directory for the command. Defaults to the current directory."`
	Background bool   `json:"background,omitempty" jsonschema:"If true, start the command in the background and return a session_id immediately. Use process_read/process_write/process_kill to interact with it."`
}

type ShellCommandResult struct {
	Stdout          string `json:"stdout"`
	TimedOut        bool   `json:"timed_out,omitempty"`
	WaitingForInput bool   `json:"waiting_for_input,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	ExitCode        *int   `json:"exit_code,omitempty"`
	// Note explains a result that models commonly misread (a signal kill,
	// a job started with & that did not survive, a bash-only construct).
	Note string `json:"note,omitempty"`
}

// shellAmpersandJob matches a single & (not &&, |&, >&) ending a command or
// separating commands. Quotes are not parsed; the note is a hint only.
var shellAmpersandJob = regexp.MustCompile(`(^|[^&>|])&(\s*$|\s+[^&\s])`)

// shellWaitsForJobs matches a `wait` after an &: the jobs are waited for
// inside the same call, so they are not cut short.
var shellWaitsForJobs = regexp.MustCompile(`&[^&].*\bwait\b`)

// shellBashOnlyError matches the errors dash (the sandbox /bin/sh) prints
// for bash-only syntax: ${PIPESTATUS[0]} or ${x:0:1} (Bad substitution),
// [[ ]], arrays and `function f {}` (Syntax error), source and disown.
// Only these shell error lines count, never the word PIPESTATUS in output.
var shellBashOnlyError = regexp.MustCompile(`(?m)^\s*(?:/bin/)?sh: \d+: (?:Bad substitution|\[\[: not found|Syntax error: "[(){}]" unexpected|source: not found|disown: not found)`)

// shellResultNote returns a one-line explanation for results that look
// successful or empty but are not, or "" when the result is plain.
func shellResultNote(command string, res ShellCommandResult) string {
	var notes []string
	if res.ExitCode != nil && *res.ExitCode == -1 {
		notes = append(notes, "exit_code -1 means the command was terminated by a signal, not that it failed normally. A common cause is `pkill -f <pattern>` matching this command's own shell; kill by PID or use `pkill -x <name>`.")
	}
	if !res.TimedOut && !res.WaitingForInput && shellAmpersandJob.MatchString(command) && !shellWaitsForJobs.MatchString(command) {
		// Observed in the sandbox and on macOS/Linux hosts: jobs started
		// with &, including nohup and setsid ones, do not outlive the call.
		notes = append(notes, "Jobs started with & (also with nohup or setsid) run only until this call returns: later commands in this same call can use them, later calls cannot. For a server or watcher that later calls need, start it with background=true and read its output with process_read.")
	}
	if shellBashOnlyError.MatchString(res.Stdout) {
		notes = append(notes, "Commands run with sh -c (dash), not bash: PIPESTATUS, ${x:0:1}, arrays, [[ ]], `function`, source and disown are unavailable. Use POSIX sh syntax (e.g. `[ ]`, `.` instead of source, redirect to a file instead of PIPESTATUS), or wrap the command in bash -c '...' if bash is installed.")
	}
	return strings.Join(notes, " ")
}

func ShellCommand(ctx tool.Context, args ShellCommandArgs) (ShellCommandResult, error) {
	// Block commands that reference credential store files
	if matched, fileName := commandReferencesProtectedFile(args.Command); matched {
		return ShellCommandResult{}, fmt.Errorf("access denied: command references credential store file '%s' which cannot be accessed", fileName)
	}

	// Filesystem scope confinement (defense-in-depth). When a scope root is
	// configured (code mode), reject a command whose operands resolve outside
	// the project root. The interactive folder-access gate in pkg/agent
	// normally prompts first; this catches non-interactive bypass paths.
	if root := getScopeRoot(); root != "" {
		if outside, blocked := commandTouchesOutOfScope(args.Command, root); blocked {
			return ShellCommandResult{}, fmt.Errorf("access denied: command references path '%s' outside the project directory '%s'; authorization required", outside, root)
		}
	}

	// Mark all cache entries as unverified — shell commands may modify files.
	// The next read_file will re-stat to confirm before returning cached results.
	if cache := LoadFileReadCache(); cache != nil {
		cache.MarkAllUnverified()
		cache.Save()
	}

	// Apply timeout defaults and bounds
	timeout := args.Timeout
	if timeout <= 0 {
		timeout = 120
	}
	if timeout > 3600 {
		timeout = 3600
	}

	// Inside a sandbox node every tool call is a separate process; background
	// commands run detached so later calls can still read and kill them.
	if d := detachedManager(); d != nil && args.Background {
		id, err := d.Start(args.Command, args.WorkingDir)
		if err != nil {
			return ShellCommandResult{}, err
		}
		time.Sleep(300 * time.Millisecond)
		first, _ := d.Read(id, 0)
		return ShellCommandResult{Stdout: first.Output, SessionID: id}, nil
	}

	pm := GetProcessManager()

	// Start process with PTY
	sess, err := pm.Start(args.Command, args.WorkingDir, 24, 80)
	if err != nil {
		return ShellCommandResult{}, fmt.Errorf("failed to start command: %w", err)
	}

	// Background mode: return immediately with session ID
	if args.Background {
		// Wait briefly for initial output
		time.Sleep(300 * time.Millisecond)
		data := sess.Output.Bytes()
		return ShellCommandResult{
			Stdout:    string(data),
			SessionID: sess.ID,
		}, nil
	}

	// One-shot mode: wait for completion, cancellation, timeout, or interactive
	// input detection.
	var waitCtx context.Context
	if ctx != nil {
		// tool.Context embeds context.Context; carry it through for cancellation.
		waitCtx = ctx
	}
	res, err := waitForShellSession(waitCtx, pm, sess, timeout)
	res.Note = shellResultNote(args.Command, res)
	return res, err
}

// waitForShellSession blocks until the shell session exits, the context is
// cancelled, the timeout elapses, or the process is detected waiting for input.
// It is separated from ShellCommand so the wait/cancel behavior is unit-testable
// with a plain context.Context (ShellCommand's tool.Context embeds one).
func waitForShellSession(ctx context.Context, pm *ProcessManager, sess *ProcessSession, timeout int) (ShellCommandResult, error) {
	deadline := time.After(time.Duration(timeout) * time.Second)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	// A nil context yields a nil channel; a nil channel in select blocks forever,
	// which correctly disables the cancellation case when no context is provided.
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}

	for {
		select {
		case <-ctxDone:
			// The turn was cancelled (e.g. the user pressed Esc). Kill the child
			// process so a stuck/long command does not keep running after the
			// turn ends, and return promptly.
			_ = pm.Kill(sess.ID)
			data := sess.Output.Bytes()
			err := context.Canceled
			if ctx != nil && ctx.Err() != nil {
				err = ctx.Err()
			}
			return ShellCommandResult{
				Stdout:    string(data),
				SessionID: sess.ID,
			}, err

		case <-sess.done:
			// Process exited — return output
			data := sess.Output.Bytes()
			result := ShellCommandResult{
				Stdout:   string(data),
				ExitCode: sess.ExitCode,
			}
			return result, nil

		case <-deadline:
			// Timeout — kill process and return what we have
			_ = pm.Kill(sess.ID)
			data := sess.Output.Bytes()
			return ShellCommandResult{
				Stdout:    string(data),
				TimedOut:  true,
				SessionID: sess.ID,
			}, nil

		case <-ticker.C:
			// Check if process is waiting for input (alive but idle)
			if sess.IsRunning() && sess.IdleDuration() >= idleThreshold {
				data := sess.Output.Bytes()
				if len(data) > 0 && looksLikePrompt(string(data)) {
					return ShellCommandResult{
						Stdout:          string(data),
						WaitingForInput: true,
						SessionID:       sess.ID,
					}, nil
				}
			}
		}
	}
}

// looksLikePrompt checks if the output ends with something that looks like
// an interactive prompt waiting for user input.
func looksLikePrompt(output string) bool {
	trimmed := strings.TrimRight(output, " \t")
	if len(trimmed) == 0 {
		return false
	}

	// Check common prompt endings (check both with and without trailing whitespace)
	promptSuffixes := []string{
		"?", ":", ">", "$", "#", "%",
		"(yes/no)", "(y/n)", "(Y/n)", "(y/N)",
		"[yes/no]", "[y/n]", "[Y/n]", "[y/N]",
		"(yes/no/[fingerprint])",
		"password:", "Password:", "PASSWORD:",
		"passphrase:", "Passphrase:",
	}

	lower := strings.ToLower(trimmed)
	for _, suffix := range promptSuffixes {
		if strings.HasSuffix(trimmed, suffix) || strings.HasSuffix(lower, strings.ToLower(suffix)) {
			return true
		}
	}

	// Check if last line is short (< 200 chars) and ends with a prompt character
	lines := strings.Split(trimmed, "\n")
	lastLine := strings.TrimSpace(lines[len(lines)-1])
	if len(lastLine) > 0 && len(lastLine) < 200 {
		lastChar := lastLine[len(lastLine)-1]
		if lastChar == '?' || lastChar == ':' || lastChar == '>' || lastChar == '$' || lastChar == '#' || lastChar == '%' {
			return true
		}
	}

	return false
}

// --- Filter JSON Tool ---

type FilterJsonArgs struct {
	JsonData        string   `json:"json_data" jsonschema:"The JSON data to filter, as a JSON string."`
	FieldsToExtract []string `json:"fields_to_extract" jsonschema:"A list of fields to extract. Use dot notation for nested fields."`
}

type FilterJsonResult struct {
	Result interface{} `json:"result"`
}

func getNestedValue(data interface{}, path []string) interface{} {
	current := data
	for _, key := range path {
		if m, ok := current.(map[string]interface{}); ok {
			if val, exists := m[key]; exists {
				current = val
			} else {
				return nil
			}
		} else if l, ok := current.([]interface{}); ok {
			// Try to parse key as index
			if idx, err := strconv.Atoi(key); err == nil {
				if idx >= 0 && idx < len(l) {
					current = l[idx]
				} else {
					return nil
				}
			} else {
				return nil
			}
		} else {
			return nil
		}
	}
	return current
}

func setNestedValue(data map[string]interface{}, path []string, value interface{}) {
	current := data
	for i := 0; i < len(path)-1; i++ {
		key := path[i]
		if _, exists := current[key]; !exists {
			current[key] = make(map[string]interface{})
		}
		if nextMap, ok := current[key].(map[string]interface{}); ok {
			current = nextMap
		} else {
			// Conflict: trying to treat a non-map as a map. Overwrite or abort?
			// Python implementation uses setdefault, which implies it expects a dict.
			// If it's not a dict, we can't proceed down this path.
			// For simplicity, we'll overwrite if it's not a map, matching Python's likely behavior of "last write wins" or structure enforcement.
			newMap := make(map[string]interface{})
			current[key] = newMap
			current = newMap
		}
	}
	current[path[len(path)-1]] = value
}

func filterItem(item interface{}, fields []string) interface{} {
	if m, ok := item.(map[string]interface{}); ok {
		result := make(map[string]interface{})
		for _, field := range fields {
			path := strings.Split(field, ".")
			value := getNestedValue(m, path)
			if value != nil {
				setNestedValue(result, path, value)
			}
		}
		return result
	} else if l, ok := item.([]interface{}); ok {
		resultList := make([]interface{}, 0, len(l))
		for _, subItem := range l {
			if _, isDict := subItem.(map[string]interface{}); isDict {
				resultList = append(resultList, filterItem(subItem, fields))
			}
		}
		return resultList
	}
	return item
}

func FilterJson(ctx tool.Context, args FilterJsonArgs) (FilterJsonResult, error) {
	var data interface{}

	// 1. Parse the JSON string
	var parsed interface{}
	if err := json.Unmarshal([]byte(args.JsonData), &parsed); err != nil {
		return FilterJsonResult{Result: fmt.Sprintf("Error: Invalid JSON input - %v", err)}, nil
	}

	// Check for 'stdout' wrapping
	if m, ok := parsed.(map[string]interface{}); ok {
		if stdout, exists := m["stdout"]; exists {
			// If stdout is a string, try to parse IT as JSON
			if stdoutStr, ok := stdout.(string); ok {
				var innerParsed interface{}
				if err := json.Unmarshal([]byte(stdoutStr), &innerParsed); err == nil {
					data = innerParsed
				} else {
					data = stdoutStr
				}
			} else {
				data = stdout
			}
		} else {
			data = parsed
		}
	} else {
		data = parsed
	}

	// 2. Validate data type
	if _, isMap := data.(map[string]interface{}); !isMap {
		if _, isList := data.([]interface{}); !isList {
			return FilterJsonResult{Result: "Error: Parsed data must be a JSON object or a list of JSON objects."}, nil
		}
	}

	// 3. Filter
	var result interface{}
	if l, ok := data.([]interface{}); ok {
		// Filter list of dicts
		filteredList := make([]interface{}, 0)
		for _, item := range l {
			if _, isDict := item.(map[string]interface{}); isDict {
				filteredList = append(filteredList, filterItem(item, args.FieldsToExtract))
			}
		}
		result = filteredList
	} else {
		// Filter single dict
		result = filterItem(data, args.FieldsToExtract)
	}

	return FilterJsonResult{Result: result}, nil
}

// --- Get Pull Request Files Tool ---

func GetInternalTools() ([]tool.Tool, error) {
	return getInternalTools(true)
}

// GetIsolatedInternalTools constructs the same tool schemas without reading or
// mutating daemon-global configuration. Callers must sandbox effectful tools.
func GetIsolatedInternalTools() ([]tool.Tool, error) {
	return getInternalTools(false)
}

func getInternalTools(loadHostConfig bool) ([]tool.Tool, error) {
	readFileTool, err := functiontool.New(functiontool.Config{
		Name:        "read_file",
		Description: "Read a file's contents with line numbers into the model's context for inspection. Large files are auto-capped to a bounded window when no limit is given — page with offset/limit, or (preferred) use grep_search/code_definition to jump straight to the relevant lines. To publish a file to the user's Files section WITHOUT reading it into context, use load_file instead.",
	}, ReadFile)
	if err != nil {
		return nil, err
	}

	loadFileTool, err := functiontool.New(functiontool.Config{
		Name:        "load_file",
		Description: "Publish a file to the user's Files section so they can view or download it, WITHOUT transporting its content through the model. Returns metadata only (path, size, line count); the browser fetches the complete file directly. Use this to surface a report, log, or generated file to the user. To read a file's content into your own context instead, use read_file.",
	}, LoadFile)
	if err != nil {
		return nil, err
	}

	writeFileTool, err := functiontool.New(functiontool.Config{
		Name:        "write_file",
		Description: fmt.Sprintf("Write content to a file with intelligent 'stdout' extraction. If the content is the output from shell_command (containing 'stdout' key), it will extract and write only the stdout value. Direct writes are limited to %d KB (%d bytes); for larger content, create a bounded initial file ending in a unique continuation marker. Then repeatedly use edit_file to replace exactly that marker with the next bounded semantic section plus the same marker; the final edit removes the marker.", common.DirectWriteMaxBytes/1024, common.DirectWriteMaxBytes),
	}, WriteFile)
	if err != nil {
		return nil, err
	}

	shellCommandTool, err := functiontool.New(functiontool.Config{
		Name:        "shell_command",
		Description: `Execute a shell command with PTY support. Use for executing project behavior: builds, tests, linters, git, package managers, CLIs, servers, scripts, and live process/overlay diagnostics. For routine filesystem inspection use dedicated tools: LIST with find_files or file_tree; READ with read_file; SEARCH with grep_search; locate symbols with code_definition / code_references. Browser installation probes must inspect /usr/bin/chromium and PATH inside the composed sandbox overlay, not just the host or outer container. Use browser_navigate for live browser proof; executable presence alone is not enough. Returns stdout, exit_code (and a note when the result needs explaining). Commands run with sh -c (dash in the sandbox), so bash-only syntax such as PIPESTATUS, arrays, [[ ]] and brace expansion may be unavailable; use bash -c '...' when you need it. Start servers and watchers that later calls need with background=true: jobs started with & (also nohup/setsid) inside a normal call stop when the call returns. exit_code -1 means the command was killed by a signal. If the command waits for input, returns waiting_for_input=true with a session_id — use process_write to respond.`,
	}, ShellCommand)
	if err != nil {
		return nil, err
	}

	filterJsonTool, err := functiontool.New(functiontool.Config{
		Name:        "filter_json",
		Description: "Filters JSON data (either a single object or a list of objects) to include only a specified set of fields, supporting nested fields via dot notation.",
	}, FilterJson)
	if err != nil {
		return nil, err
	}

	gitDiffAddLineNumbersTool, err := functiontool.New(functiontool.Config{
		Name:        "git_diff_add_line_numbers",
		Description: "Parses a PR diff string or a patch snippet and adds line numbers to each line of change, returning the formatted result as a single string.",
	}, GitDiffAddLineNumbers)
	if err != nil {
		return nil, err
	}

	// Search tools
	fileTreeTool, err := functiontool.New(functiontool.Config{
		Name:        "file_tree",
		Description: "Get a budgeted directory tree for project orientation. Lists immediate children first, then recurses with budget limits. Large subtrees are automatically summarized with extension counts. Use max_depth, max_entries, max_output_chars to control output size. Returns JSON with paths, names, sizes, and optional subtree summaries.",
	}, FileTree)
	if err != nil {
		return nil, err
	}

	grepSearchTool, err := functiontool.New(functiontool.Config{
		Name:        "grep_search",
		Description: "Search for text/regex patterns in files. Default is literal search: | ( ) . * are matched as plain characters unless regex=true (a literal search with no matches for a regex-looking pattern is retried once as a regex, and pattern_mode says so). Supports context lines (context, before_context, after_context), file type filters (type='go'), glob filters, multiline mode, and case sensitivity. Returns file paths, line numbers, content, and match kind ('match' or 'context'). Uses ripgrep when available.",
	}, GrepSearch)
	if err != nil {
		return nil, err
	}

	findFilesTool, err := functiontool.New(functiontool.Config{
		Name:        "find_files",
		Description: "List or find files by name/path. By DEFAULT this lists only the immediate children (files and directories) of search_path — use it as the `ls` replacement for \"what is in this directory\". Set recursive=true (or give a pattern containing '/' or '**') to descend the whole tree. Supports glob patterns (e.g., '*.go', 'src/**/*.ts'), sort_by='mtime' for newest-first, and respects .gitignore when ripgrep is available. Returns matching paths with sizes.",
	}, FindFiles)
	if err != nil {
		return nil, err
	}

	editFileTool, err := functiontool.New(functiontool.Config{
		Name:        "edit_file",
		Description: "Edit a file by finding and replacing text. Supports exact string matching or regex patterns. Returns an error if old_string matches multiple locations without replace_all=true, so you can refine the match.",
	}, EditFile)
	if err != nil {
		return nil, err
	}

	codeIntelEnabled := true
	if loadHostConfig {
		if appCfg, cfgErr := config.LoadAppConfig(); cfgErr == nil && appCfg != nil {
			codeIntelEnabled = appCfg.CodeIntel.IsEnabled()
			if appCfg.CodeIntel.LibraryPath != "" {
				// Prefer configured path over the hard-coded default; the loader
				// in pkg/codeintel reads ASTONISH_TREESITTER_LIB.
				_ = os.Setenv("ASTONISH_TREESITTER_LIB", appCfg.CodeIntel.LibraryPath)
			}
			// Honor security.allow_private_networks for personal/CLI mode (no sandbox).
			// In sandbox mode this is set unconditionally by the node process.
			if appCfg.Security.IsPrivateNetworkAllowed() {
				SetAllowPrivateNetworks(true)
			}
		}
	}

	var codeIntelTools []tool.Tool
	if codeIntelEnabled {
		repoMapTool, err := functiontool.New(functiontool.Config{
			Name:        "repo_map",
			Description: "Build a structural map of supported source files using tree-sitter definitions and a reference graph. Use for orientation in unfamiliar repositories before broad edits. Supports Go, TypeScript/TSX, JavaScript/JSX, and Python.",
		}, codeintel.RepoMap)
		if err != nil {
			return nil, err
		}

		codeDefinitionTool, err := functiontool.New(functiontool.Config{
			Name:        "code_definition",
			Description: "Find structural definitions of a symbol in supported languages using tree-sitter. Prefer this over grep_search when locating a symbol declaration. Supports Go, TypeScript/TSX, JavaScript/JSX, and Python.",
		}, codeintel.CodeDefinition)
		if err != nil {
			return nil, err
		}

		codeReferencesTool, err := functiontool.New(functiontool.Config{
			Name:        "code_references",
			Description: "Find structural references to a symbol in supported languages using tree-sitter. Prefer this over grep_search before refactoring a symbol. Supports Go, TypeScript/TSX, JavaScript/JSX, and Python.",
		}, codeintel.CodeReferences)
		if err != nil {
			return nil, err
		}
		codeIntelTools = []tool.Tool{repoMapTool, codeDefinitionTool, codeReferencesTool}
	}

	webFetchTool, err := functiontool.New(functiontool.Config{
		Name:        "web_fetch",
		Description: "Fetch a URL and extract content as markdown, text, or HTML. Preferred tool for fetching specific URLs — try this first. Fast, free, no API key. If it returns empty content (JS-heavy pages), retry with browser tools or the configured MCP extract tool.",
	}, WebFetch)
	if err != nil {
		return nil, err
	}

	readPDFTool, err := functiontool.New(functiontool.Config{
		Name:        "read_pdf",
		Description: "Extract text content from a PDF file. Accepts a local file path or an HTTP/HTTPS URL. Returns plain text with page markers. Use this for reading PDF documents, reports, papers, etc.",
	}, ReadPDF)
	if err != nil {
		return nil, err
	}

	viewImageTool, err := functiontool.New(functiontool.Config{
		Name:        "view_image",
		Description: "Look at image files (png, jpg, gif, webp): returns them to you as images, resized to at most 1568 px. Use it to check what a picture, screenshot, chart or video frame shows (extract frames with ffmpeg first). Pass up to 4 paths at once. Use OCR only to extract exact text.",
	}, ViewImage)
	if err != nil {
		return nil, err
	}

	httpRequestTool, err := functiontool.New(functiontool.Config{
		Name:        "http_request",
		Description: `Make an HTTP request (GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS). Set 'credential' to a stored credential name for automatic auth header injection. JSON Content-Type is set automatically when body starts with { or [.`,
	}, HttpRequest)
	if err != nil {
		return nil, err
	}

	out := []tool.Tool{
		readFileTool, loadFileTool, writeFileTool, shellCommandTool, filterJsonTool, gitDiffAddLineNumbersTool,
		fileTreeTool, grepSearchTool, findFilesTool, editFileTool,
	}
	for i, candidate := range out {
		switch candidate.Name() {
		case "read_file", "write_file", "edit_file", "load_file":
			out[i] = &fileArgumentTool{Tool: candidate}
		}
	}
	out = append(out, codeIntelTools...)
	out = append(out, webFetchTool, readPDFTool, viewImageTool, httpRequestTool)
	return out, nil
}

func ExecuteTool(ctx context.Context, name string, args map[string]interface{}, caller string) (any, error) {
	var err error
	args, err = common.NormalizeFileToolArguments(name, args)
	if err != nil {
		return nil, err
	}
	// Set the current caller for cache scoping. Safe because each astonish
	// node process serves one request at a time (see currentCaller).
	currentCaller = caller

	// Helper to marshal map to struct
	toStruct := func(input map[string]interface{}, target interface{}) error {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, target)
	}

	switch name {
	case "read_file":
		var toolArgs ReadFileArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for read_file: %w", err)
		}
		// We need a tool.Context. For now, we can pass a dummy or the real one if available.
		// But ReadFile expects tool.Context.
		// We can cast the passed context if it implements it, or create a wrapper.
		// Since we are calling from handleToolNode, we have a context.Context.
		// But ReadFile needs tool.Context.
		// Let's assume for now we can pass nil or a basic wrapper if the tool doesn't use it heavily.
		// ReadFile doesn't use ctx.
		// ShellCommand doesn't use ctx.
		return ReadFile(nil, toolArgs)

	case "load_file":
		var toolArgs LoadFileArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for load_file: %w", err)
		}
		return LoadFile(nil, toolArgs)

	case "write_file":
		var toolArgs WriteFileArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for write_file: %w", err)
		}
		return WriteFile(nil, toolArgs)

	case "shell_command":
		var toolArgs ShellCommandArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for shell_command: %w", err)
		}
		return ShellCommand(nil, toolArgs)

	case "filter_json":
		var toolArgs FilterJsonArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for filter_json: %w", err)
		}
		return FilterJson(nil, toolArgs)

	case "git_diff_add_line_numbers":
		var toolArgs GitDiffAddLineNumbersArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for git_diff_add_line_numbers: %w", err)
		}
		return GitDiffAddLineNumbers(nil, toolArgs)

	case "file_tree":
		var toolArgs FileTreeArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for file_tree: %w", err)
		}
		return FileTree(nil, toolArgs)

	case "grep_search":
		var toolArgs GrepSearchArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for grep_search: %w", err)
		}
		return GrepSearch(nil, toolArgs)

	case "find_files":
		var toolArgs FindFilesArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for find_files: %w", err)
		}
		return FindFiles(nil, toolArgs)

	case "edit_file":
		var toolArgs EditFileArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for edit_file: %w", err)
		}
		return EditFile(nil, toolArgs)

	case "repo_map":
		var toolArgs codeintel.RepoMapArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for repo_map: %w", err)
		}
		return codeintel.RepoMap(nil, toolArgs)

	case "code_definition":
		var toolArgs codeintel.CodeDefinitionArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for code_definition: %w", err)
		}
		return codeintel.CodeDefinition(nil, toolArgs)

	case "code_references":
		var toolArgs codeintel.CodeReferencesArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for code_references: %w", err)
		}
		return codeintel.CodeReferences(nil, toolArgs)

	case "web_fetch":
		var toolArgs WebFetchArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for web_fetch: %w", err)
		}
		return WebFetch(nil, toolArgs)

	case "read_pdf":
		var toolArgs ReadPDFArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for read_pdf: %w", err)
		}
		return ReadPDF(nil, toolArgs)

	case "view_image":
		var toolArgs ViewImageArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for view_image: %w", err)
		}
		return ViewImage(nil, toolArgs)

	case "process_read":
		var toolArgs ProcessReadArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for process_read: %w", err)
		}
		return processRead(nil, toolArgs)

	case "process_write":
		var toolArgs ProcessWriteArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for process_write: %w", err)
		}
		return processWrite(nil, toolArgs)

	case "process_list":
		var toolArgs ProcessListArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for process_list: %w", err)
		}
		return processList(nil, toolArgs)

	case "process_kill":
		var toolArgs ProcessKillArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for process_kill: %w", err)
		}
		return processKill(nil, toolArgs)

	case email.NodeOperation:
		var request email.NodeRequest
		if err := toStruct(args, &request); err != nil {
			return nil, err
		}
		return nodeEmail(ctx, request)

	case astonishmcp.NodeOperation:
		var request astonishmcp.NodeRequest
		if err := toStruct(args, &request); err != nil {
			return nil, err
		}
		return nodeMCP(ctx, request)

	case "http_request":
		var toolArgs HttpRequestArgs
		if err := toStruct(args, &toolArgs); err != nil {
			return nil, fmt.Errorf("invalid args for http_request: %w", err)
		}
		return httpRequest(ctx, toolArgs)

	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}
