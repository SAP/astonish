package main

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
	"time"
)

// discoveryTools are the progressive tool-discovery tools.
var discoveryTools = map[string]bool{"search_tools": true, "describe_tools": true, "execute_tool": true}

// invalidMarkers identify a tool result that reports a bad call (unknown tool,
// bad or missing arguments) rather than an ordinary failure of the work.
var invalidMarkers = []string{"not found", "unknown tool", "invalid", "required", "unmarshal", "no such tool"}

// scratchBase matches throwaway file names (sim-*.mjs, scratch.js, tmp_x, _reach.mjs).
var scratchBase = regexp.MustCompile(`^(sim|scratch|tmp|_)`)

// catPath finds `cat <path>` in shell commands.
var catPath = regexp.MustCompile(`(?:^|[;&|\s])cat\s+([^\s;&|<>]+)`)

// IsScratchPath reports whether a written file looks like a throwaway script.
func IsScratchPath(p string) bool {
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "/tmp/") || strings.Contains(p, "/.scratch/") || strings.HasPrefix(p, ".scratch/") {
		return true
	}
	return scratchBase.MatchString(path.Base(p))
}

// toolCall is one call paired with its result.
type toolCall struct {
	Name   string
	Args   map[string]any
	Result any
}

func asMap(v any) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return t
	case string:
		var m map[string]any
		if json.Unmarshal([]byte(t), &m) == nil {
			return m
		}
	}
	return nil
}

// callsFromDetail pairs tool_call/tool_result messages by tool id (or order).
func callsFromDetail(d *Detail) []toolCall {
	if d == nil {
		return nil
	}
	var calls []toolCall
	byID := map[string]int{}
	var pending []int
	for _, m := range d.Messages {
		switch m.Type {
		case "tool_call":
			calls = append(calls, toolCall{Name: m.ToolName, Args: asMap(m.ToolArgs)})
			idx := len(calls) - 1
			if m.ToolID != "" {
				byID[m.ToolID] = idx
			} else {
				pending = append(pending, idx)
			}
		case "tool_result":
			idx := -1
			if i, ok := byID[m.ToolID]; ok && m.ToolID != "" {
				idx = i
				delete(byID, m.ToolID)
			} else if len(pending) > 0 {
				idx, pending = pending[0], pending[1:]
			}
			if idx >= 0 {
				calls[idx].Result = m.ToolResult
			}
		}
	}
	return calls
}

// callsFromEvents pairs SSE tool_call/tool_result events in order.
func callsFromEvents(events []Event) []toolCall {
	var calls []toolCall
	var pending []int
	for _, ev := range events {
		switch ev.Type {
		case "tool_call":
			name, _ := ev.Data["name"].(string)
			calls = append(calls, toolCall{Name: name, Args: asMap(ev.Data["args"])})
			pending = append(pending, len(calls)-1)
		case "tool_result":
			name, _ := ev.Data["name"].(string)
			for i, idx := range pending {
				if calls[idx].Name == name {
					calls[idx].Result = ev.Data["result"]
					pending = append(pending[:i], pending[i+1:]...)
					break
				}
			}
		}
	}
	return calls
}

func num(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	}
	return 0
}

// isInvalidResult reports whether a tool result says the call itself was bad.
func isInvalidResult(r any) bool {
	if s, ok := r.(string); ok {
		if m := asMap(s); m != nil {
			return isInvalidResult(m)
		}
		ls := strings.ToLower(strings.TrimSpace(s))
		if strings.HasPrefix(ls, "error:") {
			return containsAny(ls, invalidMarkers)
		}
		return false
	}
	m := asMap(r)
	if m == nil {
		return false
	}
	e, ok := m["error"]
	if !ok {
		return false
	}
	es, _ := e.(string)
	return containsAny(strings.ToLower(es), invalidMarkers)
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// effective unwraps execute_tool to the tool it ran.
func effective(c toolCall) (string, map[string]any) {
	if c.Name == "execute_tool" {
		name, _ := c.Args["tool_name"].(string)
		if name == "" {
			name, _ = c.Args["name"].(string)
		}
		args := asMap(c.Args["args"])
		if args == nil {
			args = asMap(c.Args["arguments"])
		}
		if name != "" {
			return name, args
		}
	}
	return c.Name, c.Args
}

// FromChat derives metrics from a chat turn's SSE events and the session
// detail. Either may be nil.
func FromChat(events []Event, detail *Detail, start, end time.Time) Metrics {
	m := Metrics{ToolCounts: map[string]int{}, ReadsByPath: map[string]int{}}
	if !start.IsZero() && end.After(start) {
		m.WallSeconds = end.Sub(start).Seconds()
	}
	for _, ev := range events {
		switch ev.Type {
		case "usage":
			m.ModelCalls++
			m.InputTokens += num(ev.Data["input_tokens"])
			m.OutputTokens += num(ev.Data["output_tokens"])
		case "compaction":
			m.Compactions++
			m.CompactionTokens = append(m.CompactionTokens, CompactionSample{Before: num(ev.Data["before_tokens"]), After: num(ev.Data["after_tokens"])})
		}
	}
	if m.InputTokens+m.OutputTokens == 0 && detail != nil && detail.TotalUsage != nil {
		m.InputTokens, m.OutputTokens = detail.TotalUsage.InputTokens, detail.TotalUsage.OutputTokens
	}
	calls := callsFromDetail(detail)
	if len(calls) == 0 {
		calls = callsFromEvents(events)
	}
	if detail != nil {
		for _, msg := range detail.Messages {
			if msg.Type == "subtask_execution" {
				m.ToolCounts["delegate_tasks"]++
				m.ToolCalls++
			}
		}
	}
	scratch := map[string]bool{}
	for _, c := range calls {
		m.ToolCalls++
		m.ToolCounts[c.Name]++
		if discoveryTools[c.Name] {
			m.DiscoveryCalls++
		}
		if isInvalidResult(c.Result) {
			m.InvalidToolCalls++
		}
		name, args := effective(c)
		switch name {
		case "read_file":
			if p, _ := args["path"].(string); p != "" {
				m.ReadsByPath[p]++
			}
			if r := asMap(c.Result); r != nil {
				if u, _ := r["unchanged"].(bool); u {
					m.CacheUnchanged++
				}
			}
		case "shell_command":
			cmd, _ := args["command"].(string)
			for _, mm := range catPath.FindAllStringSubmatch(cmd, -1) {
				m.ReadsByPath[mm[1]]++
			}
		case "write_file":
			if p, _ := args["path"].(string); IsScratchPath(p) && !scratch[p] {
				scratch[p] = true
				m.ScratchFiles++
			}
		}
	}
	for _, n := range m.ReadsByPath {
		if n > m.MaxReadsSamePath {
			m.MaxReadsSamePath = n
		}
	}
	return m
}

// Merge adds b into a (Bot runs aggregate several sessions).
func Merge(a, b Metrics) Metrics {
	out := a
	out.WallSeconds = max(a.WallSeconds, b.WallSeconds)
	out.ModelCalls += b.ModelCalls
	out.InputTokens += b.InputTokens
	out.OutputTokens += b.OutputTokens
	out.Compactions += b.Compactions
	out.ToolCalls += b.ToolCalls
	out.InvalidToolCalls += b.InvalidToolCalls
	out.DiscoveryCalls += b.DiscoveryCalls
	out.CacheUnchanged += b.CacheUnchanged
	out.ScratchFiles += b.ScratchFiles
	out.CompactionTokens = append(append([]CompactionSample(nil), a.CompactionTokens...), b.CompactionTokens...)
	out.ToolCounts = map[string]int{}
	out.ReadsByPath = map[string]int{}
	for _, src := range []Metrics{a, b} {
		for k, v := range src.ToolCounts {
			out.ToolCounts[k] += v
		}
		for k, v := range src.ReadsByPath {
			out.ReadsByPath[k] += v
		}
	}
	out.MaxReadsSamePath = 0
	for _, n := range out.ReadsByPath {
		if n > out.MaxReadsSamePath {
			out.MaxReadsSamePath = n
		}
	}
	return out
}
