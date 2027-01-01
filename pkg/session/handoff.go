package session

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/genai"
)

// ErrNoModel is returned when a handoff summary is requested but no model
// is available to write it.
var ErrNoModel = errors.New("no model configured")

// ErrNothingToSummarize is returned when the session has no conversation
// content to summarize.
var ErrNothingToSummarize = errors.New("nothing to summarize")

// handoffMaxChars caps the returned handoff summary.
const handoffMaxChars = 8000

// HandoffInput describes where the work continues.
type HandoffInput struct {
	Title  string
	Branch string
	Repo   string
}

// handoffPromptHeader is the instruction block of the handoff prompt. The
// %s placeholders are repository, branch and session title, in that order.
const handoffPromptHeader = `You are writing a handoff note so that another coding agent can continue this work.

Repository: %s
Branch: %s
Session title: %s

The reader is another agent continuing on that branch in a fresh container. It has the repository checked out on the branch above, but it has NO access to this machine's file paths, processes, terminals, environment or local state. Describe work in terms of the repository (relative paths, commands to run in the repo), not this machine.

Do NOT include secrets, tokens, passwords, API keys or credentials of any kind, even if they appear in the conversation.

Write concise markdown with exactly these sections, in this order:
## Goal
## Decisions and constraints
## Done
## Left to do
## Known problems

Output only the markdown note. The conversation follows.

`

// SummarizeForHandoff asks llm to write a handoff summary of contents for
// an agent continuing the work on in.Branch. The transcript is rendered the
// same way as compaction summaries (role/text lines, capped). The result is
// trimmed and truncated to handoffMaxChars.
func SummarizeForHandoff(ctx context.Context, llm LLMFunc, contents []*genai.Content, in HandoffInput) (string, error) {
	if llm == nil {
		return "", ErrNoModel
	}
	if !hasTranscript(contents) {
		return "", ErrNothingToSummarize
	}
	prompt := buildHandoffPrompt(contents, in)
	out, err := llm(ctx, prompt)
	if err != nil {
		return "", fmt.Errorf("handoff summary: %w", err)
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return "", fmt.Errorf("handoff summary: model returned an empty summary")
	}
	if len(out) > handoffMaxChars {
		out = strings.TrimSpace(truncateUTF8(out, handoffMaxChars))
	}
	return out, nil
}

func buildHandoffPrompt(contents []*genai.Content, in HandoffInput) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf(handoffPromptHeader, orUnknown(in.Repo), orUnknown(in.Branch), orUnknown(in.Title)))
	var tr strings.Builder
	writeTranscript(&tr, contents)
	sb.WriteString(capSummarizationPrompt(tr.String()))
	return sb.String()
}

func orUnknown(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(unknown)"
	}
	return s
}

// hasTranscript reports whether contents has at least one non-nil part.
func hasTranscript(contents []*genai.Content) bool {
	for _, c := range contents {
		if c == nil {
			continue
		}
		for _, p := range c.Parts {
			if p != nil {
				return true
			}
		}
	}
	return false
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
