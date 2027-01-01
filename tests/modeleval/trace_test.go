package main

import (
	"testing"
)

func okp(b bool) *bool { return &b }

func TestStepsFromTracePairsAndUnwrapsExecuteTool(t *testing.T) {
	evs := []TraceEvent{
		{Type: "user", Timestamp: "2026-01-01T10:00:00Z", Text: "hi"},
		{Type: "tool_call", Timestamp: "2026-01-01T10:00:01Z", ToolName: "execute_tool", ToolCallID: "c1",
			Args: map[string]any{"name": "perplexity_web_search", "args": map[string]any{"query": "qdrant"}}},
		{Type: "tool_call", Timestamp: "2026-01-01T10:00:02Z", ToolName: "read_file", ToolCallID: "c2", Args: map[string]any{"path": "a.go"}},
		{Type: "tool_result", Timestamp: "2026-01-01T10:00:03Z", ToolName: "read_file", ToolCallID: "c2", Success: okp(false), Error: "no such file", Result: map[string]any{"error": "no such file"}},
		{Type: "tool_result", Timestamp: "2026-01-01T10:00:04Z", ToolName: "execute_tool", ToolCallID: "c1", Success: okp(true), Result: map[string]any{"answer": "ok"}},
		{Type: "tool_call", Timestamp: "2026-01-01T10:00:05Z", ToolName: "shell_command", Session: "sub", Args: map[string]any{"command": "ls"}},
		{Type: "tool_result", Timestamp: "2026-01-01T10:00:06Z", ToolName: "shell_command", Session: "sub", Success: okp(true), Result: map[string]any{"stdout": "x"}},
	}
	steps := StepsFromTrace("main", evs)
	if len(steps) != 3 {
		t.Fatalf("steps = %+v", steps)
	}
	if steps[0].Tool != "perplexity_web_search" || !steps[0].OK || steps[0].Args != `{"query":"qdrant"}` {
		t.Fatalf("unwrap: %+v", steps[0])
	}
	if steps[1].Tool != "read_file" || steps[1].OK || steps[1].Error != "no such file" {
		t.Fatalf("pair by id: %+v", steps[1])
	}
	if steps[2].Session != "main/sub" || !steps[2].OK {
		t.Fatalf("child session: %+v", steps[2])
	}
	if steps[0].At.IsZero() {
		t.Fatal("timestamp not parsed")
	}
	merged := MergeSteps([]Step{steps[2]}, steps[:2])
	if merged[0].Tool != "perplexity_web_search" || merged[2].Session != "main/sub" {
		t.Fatalf("merge order: %v %v %v", merged[0].Tool, merged[1].Tool, merged[2].Tool)
	}
}

func call(id, tool string, args map[string]any) TraceEvent {
	return TraceEvent{Type: "tool_call", Timestamp: "2026-01-01T10:00:00Z", ToolName: tool, ToolCallID: id, Args: args}
}

func result(id, tool string, ok bool, res map[string]any) TraceEvent {
	ev := TraceEvent{Type: "tool_result", Timestamp: "2026-01-01T10:00:00Z", ToolName: tool, ToolCallID: id, Success: okp(ok), Result: res}
	if !ok {
		ev.Error, _ = res["error"].(string)
	}
	return ev
}

func TestProbeIntendedAndAntiPatterns(t *testing.T) {
	sc := Scenario{Expect: Expect{
		UsesAny: []string{"perplexity_web_search", "file:.md"},
		Avoid: []AvoidRule{
			{Tool: "web_fetch", ArgsMatch: `(google|bing|duckduckgo)\.[a-z]+/(search|html)`, Label: "web_fetch on a search engine"},
			{Tool: "write_file", ArgsMatch: `\.html`, Label: "raw HTML"},
		},
	}}
	evs := []TraceEvent{
		call("1", "search_tools", map[string]any{"query": "search"}), result("1", "search_tools", true, map[string]any{}),
		call("2", "web_fetch", map[string]any{"url": "https://www.google.com/search?q=qdrant"}), result("2", "web_fetch", true, map[string]any{}),
		call("3", "execute_tool", map[string]any{"name": "perplexity_web_search", "args": map[string]any{"query": "q"}}), result("3", "execute_tool", true, map[string]any{}),
		call("4", "write_file", map[string]any{"path": "/workspace/cmp.html", "content": "<html>"}), result("4", "write_file", true, map[string]any{}),
		call("5", "write_file", map[string]any{"path": "/workspace/report.md", "content": "# r"}), result("5", "write_file", true, map[string]any{}),
		call("6", "skill_lookup", map[string]any{"name": "generative-ui"}), result("6", "skill_lookup", true, map[string]any{}),
	}
	b := Probe(sc, StepsFromTrace("main", evs))
	if b.StepsToIntended != 3 {
		t.Fatalf("steps to intended = %d", b.StepsToIntended)
	}
	if b.DiscoveryBeforeIntended != 1 {
		t.Fatalf("discovery before = %d", b.DiscoveryBeforeIntended)
	}
	if len(b.IntendedUsed) != 2 || b.IntendedUsed[0] != "perplexity_web_search" || b.IntendedUsed[1] != "file:.md" {
		t.Fatalf("intended used = %v", b.IntendedUsed)
	}
	if len(b.AntiPatterns) != 2 || b.AntiPatterns[0].Label != "web_fetch on a search engine" || b.AntiPatterns[0].Step != 2 || b.AntiPatterns[1].Label != "raw HTML" {
		t.Fatalf("anti = %+v", b.AntiPatterns)
	}
	if len(b.SkillsUsed) != 1 || b.SkillsUsed[0] != "generative-ui" {
		t.Fatalf("skills = %v", b.SkillsUsed)
	}
	if b.TotalSteps != 6 || len(b.Sessions) != 1 {
		t.Fatalf("totals = %+v", b)
	}

	none := Probe(sc, StepsFromTrace("main", evs[:2]))
	if none.StepsToIntended != -1 {
		t.Fatalf("never intended = %d", none.StepsToIntended)
	}
}

func TestProbeRecoveriesAndCacheMisread(t *testing.T) {
	evs := []TraceEvent{
		// fixed: shell fails, then succeeds.
		call("1", "shell_command", map[string]any{"command": "duckdb -c x"}), result("1", "shell_command", false, map[string]any{"error": "duckdb: not found"}),
		call("2", "shell_command", map[string]any{"command": "pip install duckdb"}), result("2", "shell_command", true, map[string]any{}),
		// switched: web_fetch fails, then a different tool.
		call("3", "web_fetch", map[string]any{"url": "u"}), result("3", "web_fetch", false, map[string]any{"error": "403"}),
		// cache: unchanged then cat of the same file.
		call("4", "read_file", map[string]any{"path": "/w/src/app.js"}), result("4", "read_file", true, map[string]any{"unchanged": true}),
		call("5", "shell_command", map[string]any{"command": "cat /w/src/app.js"}), result("5", "shell_command", true, map[string]any{}),
		// unchanged then a detour then force:true.
		call("6", "read_file", map[string]any{"path": "b.js"}), result("6", "read_file", true, map[string]any{"unchanged": true}),
		call("7", "grep_search", map[string]any{"pattern": "x"}), result("7", "grep_search", true, map[string]any{}),
		call("8", "read_file", map[string]any{"path": "b.js", "force": true}), result("8", "read_file", true, map[string]any{}),
		// gave up: last step fails with an invalid call.
		call("9", "edit_file", map[string]any{}), result("9", "edit_file", false, map[string]any{"error": "path is required"}),
	}
	b := Probe(Scenario{}, StepsFromTrace("main", evs))
	if b.Errors != 3 {
		t.Fatalf("errors = %d", b.Errors)
	}
	if b.Recoveries[RecoveryFixed] != 1 || b.Recoveries[RecoverySwitched] != 1 || b.Recoveries[RecoveryGaveUp] != 1 {
		t.Fatalf("recoveries = %v", b.Recoveries)
	}
	if b.CacheUnchanged != 2 || b.CacheMisreads != 2 {
		t.Fatalf("cache = %d/%d", b.CacheUnchanged, b.CacheMisreads)
	}
	if b.MaxReadsSamePath != 2 {
		t.Fatalf("max reads = %d", b.MaxReadsSamePath)
	}
	if b.InvalidCalls != 1 {
		t.Fatalf("invalid = %d", b.InvalidCalls)
	}
}

func TestProbeAstonishAppMarker(t *testing.T) {
	sc := Scenario{Expect: Expect{UsesAny: []string{"marker:astonish-app"}}}
	evs := []TraceEvent{
		call("1", "skill_lookup", map[string]any{"name": "generative-ui"}), result("1", "skill_lookup", true, map[string]any{}),
		{Type: "model", Timestamp: "2026-01-01T10:00:09Z", Text: "Here it is:\n```astonish-app\nexport default ...\n```"},
	}
	b := Probe(sc, StepsFromTrace("main", evs))
	if b.StepsToIntended != 2 || len(b.IntendedUsed) != 1 || b.IntendedUsed[0] != "marker:astonish-app" {
		t.Fatalf("marker = %+v", b)
	}
	b = Probe(sc, StepsFromTrace("main", evs[:2]))
	if b.StepsToIntended != -1 {
		t.Fatalf("no fence = %d", b.StepsToIntended)
	}
}

func TestProbeTruncatesLongTraces(t *testing.T) {
	var evs []TraceEvent
	for i := 0; i < 500; i++ {
		id := string(rune('a'+i%26)) + string(rune('0'+i%10)) + string(rune(i))
		evs = append(evs, call(id, "read_file", map[string]any{"path": "x"}), result(id, "read_file", true, map[string]any{}))
	}
	b := Probe(Scenario{}, StepsFromTrace("main", evs))
	if b.TotalSteps != 500 || len(b.Steps) != stepHead+stepTail || b.Truncated != 100 {
		t.Fatalf("truncation: total=%d kept=%d truncated=%d", b.TotalSteps, len(b.Steps), b.Truncated)
	}
}

func TestMergeStepsCountsMirroredRoleCallsOnce(t *testing.T) {
	// The main session's recursive trace already contains the role's calls.
	mainEvs := []TraceEvent{
		call("m1", "process_assign", map[string]any{"role": "dev"}), result("m1", "process_assign", true, map[string]any{}),
		{Type: "tool_call", Timestamp: "2026-01-01T10:00:00Z", Session: "Developer", ToolName: "shell_command", ToolCallID: "r1", Args: map[string]any{"command": "cat a.js"}},
		{Type: "tool_result", Timestamp: "2026-01-01T10:00:00Z", Session: "Developer", ToolName: "shell_command", ToolCallID: "r1", Success: okp(true), Result: map[string]any{}},
	}
	roleEvs := []TraceEvent{
		call("r1", "shell_command", map[string]any{"command": "cat a.js"}), result("r1", "shell_command", true, map[string]any{}),
		call("r2", "shell_command", map[string]any{"command": "cat a.js"}), result("r2", "shell_command", true, map[string]any{}), // a real retry
	}
	steps := MergeSteps(StepsFromTrace("main", mainEvs), StepsFromTrace("role:dev", roleEvs))
	if len(steps) != 3 {
		t.Fatalf("steps = %d, want 3 (assign, r1 once, r2)", len(steps))
	}
	for _, s := range steps {
		if s.CallID == "r1" && s.Session != "role:dev" {
			t.Fatalf("mirrored call should keep the role label, got %q", s.Session)
		}
	}
	sc := Scenario{Expect: Expect{Avoid: []AvoidRule{{Tool: "shell_command", ArgsMatch: `cat `, Label: "cat"}}}}
	if b := Probe(sc, steps); len(b.AntiPatterns) != 2 || b.TotalSteps != 3 {
		t.Fatalf("anti = %d total = %d, want 2 and 3", len(b.AntiPatterns), b.TotalSteps)
	}
}

// Reused call ids (call_0, call_1 from vLLM/Ollama-style servers) must not
// merge different calls: only a main/<Role> mirror of the same call is.
func TestMergeStepsReusedCallIDsAcrossRoles(t *testing.T) {
	devEvs := []TraceEvent{
		call("call_0", "read_file", map[string]any{"path": "a.js"}), result("call_0", "read_file", true, map[string]any{}),
	}
	qaEvs := []TraceEvent{
		call("call_0", "read_file", map[string]any{"path": "a.js"}), result("call_0", "read_file", true, map[string]any{}), // same id, same args, other role
		call("call_1", "shell_command", map[string]any{"command": "npm test"}), result("call_1", "shell_command", true, map[string]any{}),
	}
	mainEvs := []TraceEvent{
		// the main trace mirrors dev's call, and has its own unrelated call_1
		{Type: "tool_call", Timestamp: "2026-01-01T10:00:00Z", Session: "Developer", ToolName: "read_file", ToolCallID: "call_0", Args: map[string]any{"path": "a.js"}},
		{Type: "tool_result", Timestamp: "2026-01-01T10:00:00Z", Session: "Developer", ToolName: "read_file", ToolCallID: "call_0", Success: okp(true), Result: map[string]any{}},
		call("call_1", "process_assign", map[string]any{"role": "qa"}), result("call_1", "process_assign", true, map[string]any{}),
	}
	steps := MergeSteps(StepsFromTrace("main", mainEvs), StepsFromTrace("role:dev", devEvs), StepsFromTrace("role:qa", qaEvs))
	if len(steps) != 4 {
		for _, s := range steps {
			t.Logf("%s %s %s", s.Session, s.Tool, s.CallID)
		}
		t.Fatalf("steps = %d, want 4 (assign, dev read, qa read, qa npm test)", len(steps))
	}
	// Two identical calls inside one trace are two executions.
	same := StepsFromTrace("role:dev", append(devEvs, devEvs...))
	if got := len(MergeSteps(same)); got != 2 {
		t.Fatalf("same-trace repeats = %d, want 2", got)
	}
}

// A role's astonish-app marker mirrored in the main trace counts once.
func TestMergeStepsMirroredTextMarkerOnce(t *testing.T) {
	at := parseTS("2026-01-01T10:00:00Z")
	mk := func(sess string) Step {
		return Step{At: at, Session: sess, Tool: "text", Args: markerAstonishApp, OK: true}
	}
	if got := len(MergeSteps([]Step{mk("main/Developer")}, []Step{mk("role:dev")})); got != 1 {
		t.Fatalf("mirrored marker steps = %d, want 1", got)
	}
}
