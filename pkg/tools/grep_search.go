package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"google.golang.org/adk/tool"

	"github.com/SAP/astonish/pkg/tools/ripgrep"
)

// grepSearchTimeout bounds how long a single grep_search may run. Without it, a
// recursive search over a huge tree outside the working directory (e.g. the Go
// module cache ~/go/pkg/mod, node_modules) can hang the agent turn for minutes
// with no way to recover except a manual cancel. On timeout the search is
// killed and a clear, actionable error is returned.
const grepSearchTimeout = 25 * time.Second

// errGrepTimeout signals that the search exceeded grepSearchTimeout.
var errGrepTimeout = errors.New("grep_search timed out")

// GrepSearchArgs defines arguments for the grep_search tool
type GrepSearchArgs struct {
	Pattern       string   `json:"pattern" jsonschema:"The search pattern (literal string by default, or regex if regex=true)"`
	SearchPath    string   `json:"search_path,omitempty" jsonschema:"Directory or file to search (default: current dir)"`
	IncludeGlobs  []string `json:"include_globs,omitempty" jsonschema:"File patterns to include (e.g., '*.go', '*.js')"`
	CaseSensitive bool     `json:"case_sensitive,omitempty" jsonschema:"Case-sensitive search (default: false)"`
	MaxResults    int      `json:"max_results,omitempty" jsonschema:"Maximum total results to return (default: 50)"`
	Regex         bool     `json:"regex,omitempty" jsonschema:"Treat pattern as a regular expression (default: false, literal search)"`
	Glob          string   `json:"glob,omitempty" jsonschema:"Single glob filter for file paths (e.g., '*.ts', 'src/**/*.go')"`
	Type          string   `json:"type,omitempty" jsonschema:"Ripgrep type filter (e.g., 'go', 'ts', 'py'). Requires ripgrep."`
	Context       int      `json:"context,omitempty" jsonschema:"Number of context lines before and after each match (symmetric)"`
	BeforeContext int      `json:"before_context,omitempty" jsonschema:"Number of context lines before each match"`
	AfterContext  int      `json:"after_context,omitempty" jsonschema:"Number of context lines after each match"`
	Multiline     bool     `json:"multiline,omitempty" jsonschema:"Enable multiline matching (dot matches newline). Requires ripgrep."`
	HeadLimit     int      `json:"head_limit,omitempty" jsonschema:"Stop reading output after this many bytes (default: 5MB). Prevents huge outputs."`
	Path          string   `json:"path,omitempty" jsonschema:"Alias of search_path"`
}

// GrepMatch represents a single search match or context line
type GrepMatch struct {
	File       string `json:"file"`
	LineNumber int    `json:"line_number"`
	Content    string `json:"content"`
	Kind       string `json:"kind"` // "match" or "context"
}

// GrepSearchResult is the result returned by the grep_search tool
type GrepSearchResult struct {
	Matches         []GrepMatch `json:"matches"`
	Total           int         `json:"total"`
	Capped          bool        `json:"capped"`
	SearchIn        string      `json:"search_in"`
	TruncatedReason string      `json:"truncated_reason,omitempty"`
	PatternMode     string      `json:"pattern_mode"`
	DurationMs      int64       `json:"duration_ms"`
	// Note explains a regex fallback (see looksLikeRegex).
	Note string `json:"note,omitempty"`
}

// regexIntent matches the constructs that show a pattern was written as a
// regex: alternation (a|b), escaped metacharacters (\( \. \[ \| \$ ...),
// character classes (\d \w \s \b), wildcards (.* .+), and anchors.
//
// Alternation only counts with no space on either side of the |: "a|b" is
// regex intent, while "x | y", "string | number" and markdown table rows
// ("| a | b |") are usually literal text.
var regexIntent = regexp.MustCompile(`[^|\\\s]\|[^|\s]|\\[()\[\]{}.|*+?^$dDwWsSb]|\.[*+]|^\^|[^\\]\$$`)

// looksLikeRegex reports whether a pattern sent in literal mode was probably
// meant as a regex. Models often write regex without regex=true; a literal
// search for "a|b" or "test\(" then finds nothing and says nothing.
func looksLikeRegex(pattern string) bool {
	if !regexIntent.MatchString(pattern) {
		return false
	}
	re, err := regexp.Compile(pattern)
	// A regex that matches the empty string (an empty alternative, "a|")
	// matches every line: a fallback would return noise, not an answer.
	return err == nil && !re.MatchString("")
}

// grepRunner runs one ripgrep pass (a variable so tests can simulate a
// timeout or cancellation of the regex retry).
var grepRunner = tryRipgrep

// relGlob turns an absolute glob under the search directory into one
// relative to it, because globs are matched relative to the directory rg
// runs from (see tryRipgrep). Other globs are returned unchanged.
func relGlob(glob, dir string) string {
	if dir == "" || !filepath.IsAbs(glob) {
		return glob
	}
	if rel, ok := strings.CutPrefix(glob, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator)); ok && rel != "" {
		return rel
	}
	return glob
}

// ripgrepMatch represents a match from ripgrep's JSON output
type ripgrepMatch struct {
	Type string `json:"type"`
	Data struct {
		Path struct {
			Text string `json:"text"`
		} `json:"path"`
		Lines struct {
			Text string `json:"text"`
		} `json:"lines"`
		LineNumber int `json:"line_number"`
	} `json:"data"`
}

// GrepSearch searches for text patterns in files using ripgrep.
func GrepSearch(ctx tool.Context, args GrepSearchArgs) (GrepSearchResult, error) {
	start := time.Now()

	// `path` is accepted as an alias of `search_path`; models frequently send
	// it, and ignoring it would silently search the current directory (or /).
	if strings.TrimSpace(args.SearchPath) == "" && strings.TrimSpace(args.Path) != "" {
		args.SearchPath = args.Path
	}

	// Set defaults
	maxResults := args.MaxResults
	if maxResults <= 0 {
		maxResults = 50
	}

	headLimit := args.HeadLimit
	if headLimit <= 0 {
		headLimit = 5 * 1024 * 1024 // 5MB
	}

	searchPath := args.SearchPath
	if searchPath == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return GrepSearchResult{}, err
		}
		searchPath = cwd
	}

	// Make path absolute
	absPath, err := filepath.Abs(expandPath(searchPath))
	if err != nil {
		return GrepSearchResult{}, err
	}

	patternMode := "literal"
	if args.Regex {
		patternMode = "regex"
	}

	// Validate regex pattern early
	if args.Regex {
		if _, err := regexp.Compile(args.Pattern); err != nil {
			return GrepSearchResult{}, fmt.Errorf("invalid regex pattern: %w", err)
		}
	}

	// Bound the total search time so a runaway walk (e.g. over ~/go/pkg/mod)
	// cannot hang the turn.
	// Preserve caller cancellation; nil remains supported for direct calls.
	parent := context.Context(ctx)
	if parent == nil {
		parent = context.Background()
	}
	runCtx, cancel := context.WithTimeoutCause(parent, grepSearchTimeout, errGrepTimeout)
	defer cancel()

	// Ripgrep is the only backend: it is gitignore-aware, fast, and supports
	// type filters, multiline, and context lines. It is guaranteed available by
	// pkg/tools/ripgrep (system rg or the pinned auto-provisioned build), so
	// there is no pure-Go fallback.
	matches, truncatedReason, err := grepRunner(runCtx, args, absPath, maxResults, headLimit)
	if err != nil {
		if errors.Is(err, errGrepTimeout) {
			return GrepSearchResult{}, grepTimeoutError(absPath)
		}
		return GrepSearchResult{}, err
	}

	// A literal search that found nothing for a pattern written as a regex
	// is retried once as a regex. Genuine literal searches lose nothing: the
	// retry only runs when the literal search found no matches.
	note := ""
	if !args.Regex && len(matches) == 0 && looksLikeRegex(args.Pattern) {
		rargs := args
		rargs.Regex = true
		rmatches, rtrunc, rerr := grepRunner(runCtx, rargs, absPath, maxResults, headLimit)
		switch {
		case rerr != nil && parent.Err() != nil:
			// The caller cancelled (or its own deadline passed): report
			// that, as the first pass would have.
			return GrepSearchResult{}, parent.Err()
		case rerr != nil && errors.Is(rerr, errGrepTimeout):
			// The retry is best-effort: it shares the search budget, so a
			// slow literal pass can leave too little time. The literal
			// result (no matches) is still valid.
			note = "No literal matches. A retry as a regex did not finish in time; narrow search_path or globs, or set regex=true."
		case rerr != nil:
			// The regex retry is best-effort; report the literal result.
			note = "No literal matches. A retry as a regex failed, so only the literal search ran; set regex=true to search as a regex."
		case len(rmatches) > 0:
			matches, truncatedReason = rmatches, rtrunc
			patternMode = "regex (fallback)"
			note = "No literal matches, so this regex-looking pattern was searched as a regex; these are the regex matches. Set regex=true for regex searches."
		default:
			note = "No matches as literal text or as a regex in the searched files. Files excluded by search_path, globs, .gitignore or the 5 MB size limit were not searched."
		}
	}

	capped := truncatedReason != ""

	elapsed := time.Since(start).Milliseconds()

	return GrepSearchResult{
		Matches:         matches,
		Total:           len(matches),
		Capped:          capped,
		SearchIn:        absPath,
		TruncatedReason: truncatedReason,
		PatternMode:     patternMode,
		DurationMs:      elapsed,
		Note:            note,
	}, nil
}

// grepTimeoutError builds an actionable error for a timed-out search.
func grepTimeoutError(searchPath string) error {
	return fmt.Errorf("grep_search timed out after %s while scanning %q. "+
		"Narrow the search: set search_path to a specific directory or file, add include_globs/type to limit files, "+
		"or avoid scanning large trees outside the project (e.g. ~/go/pkg/mod, node_modules)",
		grepSearchTimeout, searchPath)
}

// tryRipgrep attempts to use ripgrep for searching
func tryRipgrep(ctx context.Context, args GrepSearchArgs, searchPath string, maxResults, headLimit int) ([]GrepMatch, string, error) {
	if err := grepContextError(ctx); err != nil {
		return nil, "", err
	}
	// Resolve rg: an installed rg on PATH, else the managed (auto-provisioned)
	// copy. This makes ripgrep effectively always available for code search.
	rgPath, err := ripgrep.ResolvePath()
	if err != nil {
		return nil, "", fmt.Errorf("ripgrep not found: %w", err)
	}

	// Build rg command
	rgArgs := []string{
		"--json",
		"--no-heading",
		"--max-filesize", "5M",
	}

	// Case sensitivity
	if !args.CaseSensitive {
		rgArgs = append(rgArgs, "--ignore-case")
	}

	// Pattern mode: literal (fixed strings) or regex
	if !args.Regex {
		rgArgs = append(rgArgs, "--fixed-strings")
	}

	// Multiline
	if args.Multiline {
		rgArgs = append(rgArgs, "--multiline", "--multiline-dotall")
	}

	// Type filter
	if args.Type != "" {
		rgArgs = append(rgArgs, "--type", args.Type)
	}

	// Context lines
	if args.Context > 0 {
		rgArgs = append(rgArgs, fmt.Sprintf("-C%d", args.Context))
	} else {
		if args.BeforeContext > 0 {
			rgArgs = append(rgArgs, fmt.Sprintf("-B%d", args.BeforeContext))
		}
		if args.AfterContext > 0 {
			rgArgs = append(rgArgs, fmt.Sprintf("-A%d", args.AfterContext))
		}
	}

	// A directory is searched from inside (".") so
	// globs with a slash (include_globs ["test/*.js"]) are matched relative
	// to search_path, as models and the schema examples expect: ripgrep
	// matches them against the path it prints, which for an absolute search
	// path is absolute and never matches. Printed paths are made absolute
	// again below.
	rgDir := ""
	target := searchPath
	if fi, statErr := os.Stat(searchPath); statErr == nil && fi.IsDir() {
		rgDir, target = searchPath, "."
	}
	// Include globs (from both IncludeGlobs and Glob field).
	for _, glob := range args.IncludeGlobs {
		rgArgs = append(rgArgs, "--glob", relGlob(glob, rgDir))
	}
	if args.Glob != "" {
		rgArgs = append(rgArgs, "--glob", relGlob(args.Glob, rgDir))
	}

	// Add pattern and path.
	rgArgs = append(rgArgs, "--", args.Pattern, target)

	cmd := exec.CommandContext(ctx, rgPath, rgArgs...)
	cmd.Dir = rgDir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", fmt.Errorf("ripgrep pipe setup failed: %w", err)
	}
	cmd.Stderr = nil // we'll check exit code instead

	if err := cmd.Start(); err != nil {
		if ctxErr := grepContextError(ctx); ctxErr != nil {
			return nil, "", ctxErr
		}
		return nil, "", fmt.Errorf("ripgrep start failed: %w", err)
	}

	matches, truncatedReason, readErr := parseRipgrepOutput(stdout, maxResults, headLimit)
	if rgDir != "" {
		for i := range matches {
			if !filepath.IsAbs(matches[i].File) {
				matches[i].File = filepath.Join(rgDir, matches[i].File)
			}
		}
	}
	if truncatedReason != "" || readErr != nil {
		// Never Wait with an unread pipe and a live producer: rg may be
		// blocked writing. Kill instead of draining an arbitrarily large search.
		_ = cmd.Process.Kill()
		_ = stdout.Close()
	}
	// Every successfully started child is reaped exactly once, including caps,
	// malformed output, read failures, and CommandContext cancellation.
	waitErr := cmd.Wait()
	if err := grepContextError(ctx); err != nil {
		return nil, "", err
	}
	if readErr != nil {
		return nil, "", readErr
	}
	if waitErr != nil {
		if exitErr, ok := waitErr.(*exec.ExitError); ok {
			switch exitErr.ExitCode() {
			case 1:
				if truncatedReason == "" {
					return []GrepMatch{}, "", nil
				}
			case 2:
				return nil, "", fmt.Errorf("ripgrep error (exit 2): check type/pattern validity")
			}
		}
		if truncatedReason == "" {
			return nil, "", fmt.Errorf("ripgrep execution failed: %w", waitErr)
		}
	}
	return matches, truncatedReason, nil
}

// grepContextError distinguishes the tool's own safety timeout from caller
// deadlines/cancellation. Killing a capped child does not cancel this context.
func grepContextError(ctx context.Context) error {
	if ctx.Err() == nil {
		return nil
	}
	if errors.Is(context.Cause(ctx), errGrepTimeout) {
		return errGrepTimeout
	}
	return ctx.Err()
}

// parseRipgrepOutput streams complete JSON records within a total byte budget.
// A record may exceed Scanner's default 64KiB, but cannot allocate beyond the
// output budget. A cap discards only the unfinished record, with an explicit
// reason; malformed JSON or unexpected read failures are never silently lost.
func parseRipgrepOutput(output io.Reader, maxResults, headLimit int) ([]GrepMatch, string, error) {
	var matches []GrepMatch
	matchCount := 0
	limited := &io.LimitedReader{R: output, N: int64(headLimit)}
	reader := bufio.NewReader(limited)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, "", fmt.Errorf("read ripgrep output: %w", err)
		}
		if errors.Is(err, io.EOF) && limited.N == 0 {
			// At most one extra byte distinguishes exact EOF from a byte cap.
			var probe [1]byte
			n, probeErr := output.Read(probe[:])
			if n > 0 {
				return matches, fmt.Sprintf("output truncated at %d bytes (only complete JSON records retained)", headLimit), nil
			}
			if probeErr != nil && !errors.Is(probeErr, io.EOF) {
				return nil, "", fmt.Errorf("read ripgrep output: %w", probeErr)
			}
		}
		if len(line) > 0 && string(line) != "\n" {
			var rg ripgrepMatch
			if jsonErr := json.Unmarshal(line, &rg); jsonErr != nil {
				return nil, "", fmt.Errorf("invalid ripgrep JSON record: %w", jsonErr)
			}
			switch rg.Type {
			case "match", "context":
				matches = append(matches, GrepMatch{
					File:       rg.Data.Path.Text,
					LineNumber: rg.Data.LineNumber,
					Content:    strings.TrimRight(rg.Data.Lines.Text, "\n\r"),
					Kind:       rg.Type,
				})
				if rg.Type == "match" {
					matchCount++
				}
				// Keep the existing prefix semantics: context is free, and
				// output ends at the maxResults-th match (not its after-context).
				if matchCount >= maxResults {
					return matches, fmt.Sprintf("result limit reached (%d)", maxResults), nil
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return matches, "", nil
		}
	}
}
