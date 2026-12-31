package main

import (
	"strings"
	"testing"
	"time"
)

func ev(typ string, data map[string]any) Event { return Event{Type: typ, Data: data} }

func TestMetricsFromChatCountsUsageCompactionTools(t *testing.T) {
	start := time.Unix(1000, 0)
	events := []Event{
		ev("usage", map[string]any{"input_tokens": 1000.0, "output_tokens": 50.0}),
		ev("usage", map[string]any{"input_tokens": 2000.0, "output_tokens": 70.0}),
		ev("compaction", map[string]any{"before_tokens": 160000.0, "after_tokens": 45000.0}),
		ev("usage", map[string]any{"input_tokens": 500.0, "output_tokens": 30.0}),
	}
	detail := &Detail{Messages: []Message{
		{Type: "user", Content: "do it"},
		{Type: "tool_call", ToolName: "read_file", ToolID: "1", ToolArgs: map[string]any{"path": "a.js"}},
		{Type: "tool_result", ToolName: "read_file", ToolID: "1", ToolResult: map[string]any{"content": "x"}},
		{Type: "tool_call", ToolName: "shell_command", ToolID: "2", ToolArgs: map[string]any{"command": "npm test"}},
		{Type: "tool_result", ToolName: "shell_command", ToolID: "2", ToolResult: "ok"},
		{Type: "agent", Content: "Done."},
	}, TotalUsage: &Usage{InputTokens: 1, OutputTokens: 1}}
	m := FromChat(events, detail, start, start.Add(90*time.Second))
	if m.WallSeconds != 90 || m.ModelCalls != 3 || m.InputTokens != 3500 || m.OutputTokens != 150 {
		t.Fatalf("usage metrics = %+v", m)
	}
	if m.Compactions != 1 || len(m.CompactionTokens) != 1 || m.CompactionTokens[0] != (CompactionSample{Before: 160000, After: 45000}) {
		t.Fatalf("compaction metrics = %+v", m)
	}
	if m.ToolCalls != 2 || m.ToolCounts["read_file"] != 1 || m.ToolCounts["shell_command"] != 1 {
		t.Fatalf("tool metrics = %+v", m)
	}
	if detail.FinalText() != "Done." {
		t.Fatalf("final text = %q", detail.FinalText())
	}
	// Without SSE usage, totals fall back to the session detail; without
	// detail tool messages, SSE tool events are used.
	m = FromChat([]Event{ev("tool_call", map[string]any{"name": "web_fetch", "args": map[string]any{"url": "u"}}), ev("tool_result", map[string]any{"name": "web_fetch", "result": "page"})}, &Detail{TotalUsage: &Usage{InputTokens: 7, OutputTokens: 3}}, start, start)
	if m.InputTokens != 7 || m.OutputTokens != 3 || m.ToolCounts["web_fetch"] != 1 || m.WallSeconds != 0 {
		t.Fatalf("fallbacks = %+v", m)
	}
}

func TestMetricsInvalidAndDiscoveryCalls(t *testing.T) {
	detail := &Detail{Messages: []Message{
		{Type: "tool_call", ToolName: "search_tools", ToolID: "a", ToolArgs: map[string]any{"query": "news"}},
		{Type: "tool_result", ToolID: "a", ToolResult: map[string]any{"results": []any{}}},
		{Type: "tool_call", ToolName: "execute_tool", ToolID: "b", ToolArgs: map[string]any{"tool_name": "web_fetch"}},
		{Type: "tool_result", ToolID: "b", ToolResult: map[string]any{"error": "missing required argument url"}},
		{Type: "tool_call", ToolName: "frobnicate", ToolID: "c"},
		{Type: "tool_result", ToolID: "c", ToolResult: map[string]any{"error": "Tool 'frobnicate' not found"}},
		{Type: "tool_call", ToolName: "shell_command", ToolID: "d", ToolArgs: map[string]any{"command": "false"}},
		{Type: "tool_result", ToolID: "d", ToolResult: map[string]any{"error": "exit status 1"}},
		{Type: "tool_call", ToolName: "read_file", ToolID: "e", ToolArgs: map[string]any{}},
		{Type: "tool_result", ToolID: "e", ToolResult: "Error: invalid arguments: path is required"},
	}}
	m := FromChat(nil, detail, time.Time{}, time.Time{})
	if m.DiscoveryCalls != 2 {
		t.Fatalf("discovery = %d", m.DiscoveryCalls)
	}
	// missing argument, unknown tool and invalid arguments count; an ordinary
	// failing command does not.
	if m.InvalidToolCalls != 3 {
		t.Fatalf("invalid = %d", m.InvalidToolCalls)
	}
}

func TestMetricsRepeatedReadsAndCacheUnchanged(t *testing.T) {
	var msgs []Message
	add := func(id, name string, args map[string]any, result any) {
		msgs = append(msgs, Message{Type: "tool_call", ToolName: name, ToolID: id, ToolArgs: args}, Message{Type: "tool_result", ToolID: id, ToolResult: result})
	}
	add("1", "read_file", map[string]any{"path": "js/table.js"}, map[string]any{"content": "..."})
	add("2", "read_file", map[string]any{"path": "js/table.js"}, map[string]any{"content": "", "unchanged": true})
	add("3", "shell_command", map[string]any{"command": "cat js/table.js && echo"}, "...")
	add("4", "shell_command", map[string]any{"command": "cd x; cat js/physics.js"}, "...")
	add("5", "execute_tool", map[string]any{"tool_name": "read_file", "args": map[string]any{"path": "js/table.js"}}, map[string]any{"unchanged": true})
	m := FromChat(nil, &Detail{Messages: msgs}, time.Time{}, time.Time{})
	if m.ReadsByPath["js/table.js"] != 4 || m.ReadsByPath["js/physics.js"] != 1 || m.MaxReadsSamePath != 4 {
		t.Fatalf("reads = %+v max=%d", m.ReadsByPath, m.MaxReadsSamePath)
	}
	if m.CacheUnchanged != 2 {
		t.Fatalf("unchanged = %d", m.CacheUnchanged)
	}
}

func TestMetricsScratchFiles(t *testing.T) {
	var msgs []Message
	for i, p := range []string{"/tmp/sim-1.mjs", ".scratch/probe.js", "tests/_reach.mjs", "src/sim-helper.js", "src/game.js", "test/game.test.js", "/tmp/sim-1.mjs"} {
		id := string(rune('a' + i))
		msgs = append(msgs, Message{Type: "tool_call", ToolName: "write_file", ToolID: id, ToolArgs: map[string]any{"path": p}}, Message{Type: "tool_result", ToolID: id, ToolResult: "ok"})
	}
	m := FromChat(nil, &Detail{Messages: msgs}, time.Time{}, time.Time{})
	if m.ScratchFiles != 4 {
		t.Fatalf("scratch = %d", m.ScratchFiles)
	}
	if IsScratchPath("src/game.js") || !IsScratchPath("/tmp/x.txt") {
		t.Fatal("IsScratchPath")
	}
}

func TestMetricsMerge(t *testing.T) {
	a := Metrics{WallSeconds: 10, ModelCalls: 2, InputTokens: 100, ToolCalls: 3, ToolCounts: map[string]int{"read_file": 2}, ReadsByPath: map[string]int{"a": 2}, Compactions: 1}
	b := Metrics{WallSeconds: 30, ModelCalls: 1, InputTokens: 50, ToolCalls: 1, ToolCounts: map[string]int{"read_file": 1, "web_fetch": 1}, ReadsByPath: map[string]int{"a": 2, "b": 1}}
	m := Merge(a, b)
	if m.WallSeconds != 30 || m.ModelCalls != 3 || m.InputTokens != 150 || m.ToolCalls != 4 || m.Compactions != 1 {
		t.Fatalf("merged = %+v", m)
	}
	if m.ToolCounts["read_file"] != 3 || m.ToolCounts["web_fetch"] != 1 || m.MaxReadsSamePath != 4 {
		t.Fatalf("merged maps = %+v", m)
	}
	if a.ToolCounts["read_file"] != 2 {
		t.Fatal("merge mutated its input")
	}
}

func TestMetricsCountsDelegationAndRuntimeBusy(t *testing.T) {
	d := &Detail{Messages: []Message{{Type: "subtask_execution", Tasks: []SubTask{{Name: "research", Description: "find releases"}}, Events: []SubTaskEvent{{Type: "task_text", TaskName: "research", Text: "gin v1.13"}}}}}
	m := FromChat(nil, d, time.Time{}, time.Time{})
	if m.ToolCounts["delegate_tasks"] != 1 || m.ToolCalls != 1 {
		t.Fatalf("delegation metrics = %+v", m)
	}
	tr := transcriptFor(Scenario{Message: "x"}, d, "done")
	if !strings.Contains(tr, `task "research"`) || !strings.Contains(tr, "gin v1.13") {
		t.Fatalf("transcript lacks sub-task work:\n%s", tr)
	}
	if !isRuntimeBusy(ChatResult{Err: "Failed to construct scoped Chat runtime"}) || isRuntimeBusy(ChatResult{Err: "rate limited"}) {
		t.Fatal("isRuntimeBusy")
	}
}
