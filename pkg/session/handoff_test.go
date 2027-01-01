package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/genai"
)

func TestSummarizeForHandoffPrompt(t *testing.T) {
	var got string
	llm := func(_ context.Context, prompt string) (string, error) {
		got = prompt
		return "  ## Goal\nShip it\n  ", nil
	}
	contents := []*genai.Content{
		genai.NewContentFromText("please fix the parser", genai.RoleUser),
		genai.NewContentFromText(strings.Repeat("x", 2000), genai.RoleModel),
	}
	out, err := SummarizeForHandoff(context.Background(), llm, contents, HandoffInput{Title: "Fix parser", Branch: "astonish/fix-parser-1234abcd", Repo: "astonish"})
	if err != nil {
		t.Fatal(err)
	}
	if out != "## Goal\nShip it" {
		t.Fatalf("output not trimmed: %q", out)
	}
	for _, want := range []string{"## Goal", "## Decisions and constraints", "## Done", "## Left to do", "## Known problems",
		"astonish/fix-parser-1234abcd", "Repository: astonish", "Fix parser", "fresh container", "secrets",
		"[user]: please fix the parser"} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
	// Per-message cap of 500 characters, same as the compaction renderer.
	if strings.Contains(got, strings.Repeat("x", 600)) {
		t.Error("message text not capped at 500 chars")
	}
}

func TestSummarizeForHandoffTranscriptCap(t *testing.T) {
	var got string
	llm := func(_ context.Context, prompt string) (string, error) { got = prompt; return "ok", nil }
	var contents []*genai.Content
	for i := 0; i < 200; i++ {
		contents = append(contents, genai.NewContentFromText(strings.Repeat("y", 400), genai.RoleUser))
	}
	if _, err := SummarizeForHandoff(context.Background(), llm, contents, HandoffInput{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "earlier conversation truncated for the handoff") {
		t.Fatal("transcript not capped")
	}
	if len(got) > handoffTranscriptMax+len(handoffPromptHeader)+500 {
		t.Fatalf("prompt too long: %d", len(got))
	}
}

// The handoff needs the latest state: a long transcript keeps its first and
// its last messages and drops the middle.
func TestSummarizeForHandoffKeepsHeadAndTail(t *testing.T) {
	var got string
	llm := func(_ context.Context, prompt string) (string, error) { got = prompt; return "ok", nil }
	contents := []*genai.Content{genai.NewContentFromText("FIRST-GOAL build the thing", genai.RoleUser)}
	for i := 0; i < 300; i++ {
		contents = append(contents, genai.NewContentFromText(fmt.Sprintf("middle %03d %s", i, strings.Repeat("é", 150)), genai.RoleModel))
	}
	contents = append(contents, genai.NewContentFromText("LAST-STATE tests still fail in pkg/x", genai.RoleUser))
	if _, err := SummarizeForHandoff(context.Background(), llm, contents, HandoffInput{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"FIRST-GOAL", "LAST-STATE tests still fail in pkg/x", "earlier conversation truncated"} {
		if !strings.Contains(got, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
	// The head budget ends early in the 300 middle messages and the tail
	// starts late in them: message 150 is in the dropped middle.
	if strings.Contains(got, "middle 150 ") {
		t.Fatal("middle of the transcript was not dropped")
	}
	if !strings.Contains(got, "middle 299 ") {
		t.Fatal("the last middle message before the end was dropped")
	}
	if !utf8.ValidString(got) {
		t.Fatal("prompt is not valid UTF-8")
	}
}

func TestSummarizeForHandoffOutputTruncated(t *testing.T) {
	llm := func(context.Context, string) (string, error) { return strings.Repeat("z", 20000), nil }
	out, err := SummarizeForHandoff(context.Background(), llm, []*genai.Content{genai.NewContentFromText("hi", genai.RoleUser)}, HandoffInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != handoffMaxBytes {
		t.Fatalf("len = %d", len(out))
	}
}

func TestSummarizeForHandoffErrors(t *testing.T) {
	c := []*genai.Content{genai.NewContentFromText("hi", genai.RoleUser)}
	if _, err := SummarizeForHandoff(context.Background(), nil, c, HandoffInput{}); !errors.Is(err, ErrNoModel) {
		t.Fatalf("nil llm: %v", err)
	}
	ok := func(context.Context, string) (string, error) { return "s", nil }
	if _, err := SummarizeForHandoff(context.Background(), ok, nil, HandoffInput{}); !errors.Is(err, ErrNothingToSummarize) {
		t.Fatalf("empty: %v", err)
	}
	boom := errors.New("boom")
	bad := func(context.Context, string) (string, error) { return "", boom }
	if _, err := SummarizeForHandoff(context.Background(), bad, c, HandoffInput{}); !errors.Is(err, boom) {
		t.Fatalf("llm error: %v", err)
	}
}
