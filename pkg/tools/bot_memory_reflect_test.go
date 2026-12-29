package tools

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// replyLLM answers every request with a fixed text and records the request.
type replyLLM struct {
	reply string
	err   error
	reqs  []*model.LLMRequest
}

func (l *replyLLM) Name() string { return "reply" }

func (l *replyLLM) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	l.reqs = append(l.reqs, req)
	return func(yield func(*model.LLMResponse, error) bool) {
		if l.err != nil {
			yield(nil, l.err)
			return
		}
		yield(&model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{Text: l.reply}}}}, nil)
	}
}

func (l *replyLLM) input() string {
	if len(l.reqs) == 0 {
		return ""
	}
	return l.reqs[0].Contents[0].Parts[0].Text
}

func TestReflectBotMemoryAddsCorrection(t *testing.T) {
	ws := &fakeBotWorkspace{files: map[string]string{BotMemoryFile: "# Memory\n\nLasting facts and preferences I learned (newest last).\n"}}
	llm := &replyLLM{reply: "Sure:\n```json\n{\"updates\":[{\"section\":\"How I work with Rafael\",\"content\":\"- Fix and validate the team's process yourself; do not bring routine checks to me.\",\"replace\":false}]}\n```"}
	n, err := ReflectBotMemory(context.Background(), llm, ws, "b1", BotMemoryExchange{
		UserText: "If you keep bringing this to me, the bot is not doing its job.",
		Reply:    "Understood, the team will validate its own work.",
		Skills:   []BotSkill{{Name: "cinematic-explainer", Description: "Makes explainer videos"}},
	})
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	got := ws.files[BotMemoryFile]
	if !strings.Contains(got, "## How I work with Rafael\n- Fix and validate the team's process yourself") {
		t.Fatalf("MEMORY.md = %q", got)
	}
	in := llm.input()
	for _, want := range []string{"## Current MEMORY.md", "- cinematic-explainer: Makes explainer videos", "the bot is not doing its job", "the team will validate"} {
		if !strings.Contains(in, want) {
			t.Fatalf("reflection input lacks %q:\n%s", want, in)
		}
	}
	if llm.reqs[0].Config.Temperature != nil {
		t.Fatal("the review sets temperature; some models reject it")
	}
	if sys := llm.reqs[0].Config.SystemInstruction.Parts[0].Text; !strings.Contains(sys, "Anything a skill covers") {
		t.Fatalf("prompt does not keep skill content out of memory")
	}
}

func TestReflectBotMemoryNothingToSaveLeavesFile(t *testing.T) {
	const memory = "# Memory\n\n## Style\n- Short answers.\n"
	ws := &fakeBotWorkspace{files: map[string]string{BotMemoryFile: memory}}
	n, err := ReflectBotMemory(context.Background(), &replyLLM{reply: `{"updates":[]}`}, ws, "b1", BotMemoryExchange{UserText: "thanks", Reply: "You're welcome."})
	if err != nil || n != 0 || ws.files[BotMemoryFile] != memory {
		t.Fatalf("n=%d err=%v memory=%q", n, err, ws.files[BotMemoryFile])
	}
}

func TestReflectBotMemoryReplacesSection(t *testing.T) {
	ws := &fakeBotWorkspace{files: map[string]string{BotMemoryFile: "# Memory\n\n## Team roles\n- The Generalist writes scripts.\n\n## Style\n- Short answers.\n"}}
	llm := &replyLLM{reply: `{"updates":[{"section":"Team roles","content":"- The Video Producer writes every new script, in a new work.","replace":true}]}`}
	if _, err := ReflectBotMemory(context.Background(), llm, ws, "b1", BotMemoryExchange{UserText: "the video producer is responsible for that", Reply: "ok"}); err != nil {
		t.Fatal(err)
	}
	got := ws.files[BotMemoryFile]
	if strings.Contains(got, "Generalist writes scripts") || !strings.Contains(got, "Video Producer writes every new script") || !strings.Contains(got, "## Style\n- Short answers.") {
		t.Fatalf("MEMORY.md = %q", got)
	}
}

func TestReflectBotMemoryFailuresLeaveFile(t *testing.T) {
	const memory = "# Memory\n"
	for name, llm := range map[string]*replyLLM{
		"model error": {err: errors.New("503")},
		"not json":    {reply: "I think we should remember the preference."},
		"too large":   {reply: `{"updates":[{"section":"Big","content":"- ` + strings.Repeat("x", BotMemoryMaxBytes) + `"}]}`},
	} {
		ws := &fakeBotWorkspace{files: map[string]string{BotMemoryFile: memory}}
		if _, err := ReflectBotMemory(context.Background(), llm, ws, "b1", BotMemoryExchange{UserText: "remember this", Reply: "ok"}); err == nil {
			t.Fatalf("%s: want an error", name)
		}
		if ws.files[BotMemoryFile] != memory {
			t.Fatalf("%s: MEMORY.md changed to %q", name, ws.files[BotMemoryFile])
		}
	}
}

func TestReflectBotMemorySkipsWithoutUserText(t *testing.T) {
	llm := &replyLLM{reply: `{"updates":[{"section":"X","content":"- y"}]}`}
	ws := &fakeBotWorkspace{files: map[string]string{}}
	if n, err := ReflectBotMemory(context.Background(), llm, ws, "b1", BotMemoryExchange{UserText: "  ", Reply: "ok"}); n != 0 || err != nil || len(llm.reqs) != 0 {
		t.Fatalf("n=%d err=%v calls=%d", n, err, len(llm.reqs))
	}
}

func TestReflectBotMemoryCreatesMissingFile(t *testing.T) {
	ws := &fakeBotWorkspace{files: map[string]string{}}
	llm := &replyLLM{reply: `{"updates":[{"section":"People","content":"- Dots reviews my scripts."}]}`}
	if n, err := ReflectBotMemory(context.Background(), llm, ws, "b1", BotMemoryExchange{UserText: "New review from Dots below", Reply: "Applying it."}); n != 1 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if !strings.HasPrefix(ws.files[BotMemoryFile], "# Memory") || !strings.Contains(ws.files[BotMemoryFile], "- Dots reviews my scripts.") {
		t.Fatalf("MEMORY.md = %q", ws.files[BotMemoryFile])
	}
}

// blockingLLM waits on release before answering, so a test can write to
// MEMORY.md while the review's model call is in flight.
type blockingLLM struct {
	reply   string
	started chan struct{}
	release chan struct{}
}

func (l *blockingLLM) Name() string { return "blocking" }

func (l *blockingLLM) GenerateContent(_ context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		close(l.started)
		<-l.release
		yield(&model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{Text: l.reply}}}}, nil)
	}
}

// TestReflectBotMemoryKeepsConcurrentSave: a memory_save that lands while
// the review waits for the model is not overwritten by the review.
func TestReflectBotMemoryKeepsConcurrentSave(t *testing.T) {
	ws := &fakeBotWorkspace{files: map[string]string{BotMemoryFile: "# Memory\n"}}
	llm := &blockingLLM{reply: `{"updates":[{"section":"Style","content":"- Short answers."}]}`, started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := ReflectBotMemory(context.Background(), llm, ws, "b-race", BotMemoryExchange{UserText: "keep answers short", Reply: "ok"})
		done <- err
	}()
	<-llm.started
	if res, err := MemorySave()(botCtx(ws), MemorySaveArgs{Category: "People", Content: "- Dots reviews my scripts."}); err != nil || !res.Saved {
		t.Fatalf("save during review: %+v %v", res, err)
	}
	close(llm.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := ws.files[BotMemoryFile]
	if !strings.Contains(got, "Dots reviews my scripts") || !strings.Contains(got, "Short answers") {
		t.Fatalf("the review overwrote a concurrent save: %q", got)
	}
}

// TestReflectBotMemoryReplaceSkipsChangedSection: a replacement of the same
// section a memory_save changed while the review waited for the model would
// drop the newer text, so it is skipped; an append to another section still
// applies.
func TestReflectBotMemoryReplaceSkipsChangedSection(t *testing.T) {
	ws := &fakeBotWorkspace{files: map[string]string{BotMemoryFile: "# Memory\n\n## Style\n- Use bullet points.\n"}}
	llm := &blockingLLM{reply: `{"updates":[{"section":"Style","content":"- Use bullet points.\n- Short answers.","replace":true},{"section":"Tools","content":"- Uses Jira."}]}`,
		started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := ReflectBotMemory(context.Background(), llm, ws, "b-replace-race", BotMemoryExchange{UserText: "keep answers short", Reply: "ok"})
		done <- err
	}()
	<-llm.started
	if res, err := MemorySave()(botCtx(ws), MemorySaveArgs{Category: "Style", Content: "- Never use emoji."}); err != nil || !res.Saved {
		t.Fatalf("save during review: %+v %v", res, err)
	}
	close(llm.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := ws.files[BotMemoryFile]
	if !strings.Contains(got, "Never use emoji") || !strings.Contains(got, "Use bullet points") {
		t.Fatalf("the review replaced a section changed meanwhile: %q", got)
	}
	if strings.Contains(got, "Short answers") {
		t.Fatalf("a stale replacement was applied: %q", got)
	}
	if !strings.Contains(got, "## Tools\n- Uses Jira.") {
		t.Fatalf("an unrelated update was dropped: %q", got)
	}
}
