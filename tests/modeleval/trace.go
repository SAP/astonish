package main

import (
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
)

// markerAstonishApp is the uses_any marker for an Astonish app fence.
const markerAstonishApp = "astonish-app"

// astonishFence is how a generative-ui app appears in agent text.
const astonishFence = "```astonish-app"

// stepCap bounds the stored steps (first stepHead + last stepTail).
const (
	stepHead = 150
	stepTail = 250
)

// clipArgs bounds a step's args and result text.
const clipArgs = 300

func compactJSON(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func parseTS(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// traceResultError returns an error string from a result payload.
func traceResultError(r any) string {
	m := asMap(r)
	if m == nil {
		if s, ok := r.(string); ok && strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "error:") {
			return s
		}
		return ""
	}
	if e, ok := m["error"]; ok && e != nil {
		if s, ok := e.(string); ok {
			return s
		}
		return compactJSON(e)
	}
	// execute_tool wraps the inner result.
	if inner, ok := m["result"]; ok {
		return traceResultError(inner)
	}
	return ""
}

// unchangedResult reports a read cache hit.
func unchangedResult(r any) bool {
	m := asMap(r)
	if m == nil {
		return false
	}
	if u, _ := m["unchanged"].(bool); u {
		return true
	}
	if inner, ok := m["result"]; ok {
		return unchangedResult(inner)
	}
	return false
}

// StepsFromTrace turns trace events into steps: tool calls paired with their
// results (by tool_call_id, else in order of the same tool), with
// execute_tool unwrapped, plus a pseudo-step for each model text containing
// an astonish-app fence. Child-session events keep their own label suffix.
func StepsFromTrace(label string, evs []TraceEvent) []Step {
	var steps []Step
	byID := map[string]int{}
	var pending []int
	for _, ev := range evs {
		sess := label
		if ev.Session != "" {
			sess = label + "/" + ev.Session
		}
		switch ev.Type {
		case "tool_call":
			name, args := effective(toolCall{Name: ev.ToolName, Args: ev.Args})
			full := compactJSON(args)
			steps = append(steps, Step{
				At: parseTS(ev.Timestamp), Session: sess, Tool: name, Args: clip(full, clipArgs),
				OK: true, rawArgs: args, fullArgs: full, CallID: ev.ToolCallID,
			})
			idx := len(steps) - 1
			if ev.ToolCallID != "" {
				byID[ev.ToolCallID] = idx
			} else {
				pending = append(pending, idx)
			}
		case "tool_result":
			idx := -1
			if i, ok := byID[ev.ToolCallID]; ok && ev.ToolCallID != "" {
				idx = i
				delete(byID, ev.ToolCallID)
			} else {
				for k, p := range pending {
					if steps[p].Session == sess {
						idx = p
						pending = append(pending[:k], pending[k+1:]...)
						break
					}
				}
			}
			if idx < 0 {
				continue
			}
			s := &steps[idx]
			errStr := ev.Error
			if errStr == "" {
				errStr = traceResultError(ev.Result)
			}
			s.OK = errStr == "" && (ev.Success == nil || *ev.Success)
			if !s.OK && errStr == "" {
				errStr = "failed"
			}
			s.Error = clip(errStr, clipArgs)
			s.Result = clip(compactJSON(ev.Result), clipArgs)
			s.unchanged = unchangedResult(ev.Result)
			s.invalid = s.Tool != "shell_command" && (isInvalidResult(ev.Result) || (errStr != "" && containsAny(strings.ToLower(errStr), invalidMarkers)))
		case "model":
			if strings.Contains(ev.Text, astonishFence) {
				steps = append(steps, Step{At: parseTS(ev.Timestamp), Session: sess, Tool: "text", Args: markerAstonishApp, OK: true})
			}
		}
	}
	return steps
}

// MergeSteps merges step groups by time (stable: ties keep group order).
// A tool call that appears in more than one trace (a role session's calls
// are also in its parent's recursive trace) is kept once, preferring the
// role session's label.
func MergeSteps(groups ...[]Step) []Step {
	var all []Step
	// candidates maps an identity to the merged steps that carry it; a step
	// is dropped only when it mirrors one of them (see isMirrorPair).
	candidates := map[string][]int{}
	for _, g := range groups {
		for _, st := range g {
			k := stepIdentity(st)
			if k == "" {
				all = append(all, st)
				continue
			}
			dup := false
			for _, i := range candidates[k] {
				if isMirrorPair(all[i], st) {
					if isRoleStep(st) {
						all[i] = st // keep the role label
					}
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			candidates[k] = append(candidates[k], len(all))
			all = append(all, st)
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].At.IsZero() || all[j].At.IsZero() {
			return false
		}
		return all[i].At.Before(all[j].At)
	})
	return all
}

// stepPath is the path argument of a file tool.
func stepPath(s Step) string {
	p, _ := s.rawArgs["path"].(string)
	if p == "" {
		p, _ = s.rawArgs["file_path"].(string)
	}
	return p
}

// matchesIntended reports which uses_any entry (if any) step s satisfies.
func matchesIntended(s Step, usesAny []string) string {
	for _, u := range usesAny {
		u = strings.TrimSpace(u)
		prefix, val, hasPrefix := strings.Cut(u, ":")
		switch {
		case hasPrefix && prefix == "marker":
			if s.Tool == "text" && s.Args == val {
				return u
			}
		case hasPrefix && prefix == "file":
			if (s.Tool == "write_file" || s.Tool == "edit_file") && strings.HasSuffix(stepPath(s), val) {
				return u
			}
		default:
			if s.Tool == u && s.OK {
				return u
			}
		}
	}
	return ""
}

// catTarget returns the file a shell command cats (first match).
func catTarget(s Step) string {
	if s.Tool != "shell_command" {
		return ""
	}
	cmd, _ := s.rawArgs["command"].(string)
	if m := catPath.FindStringSubmatch(cmd); m != nil {
		return m[1]
	}
	return ""
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	a, b = path.Clean(a), path.Clean(b)
	return a == b || strings.HasSuffix(a, "/"+b) || strings.HasSuffix(b, "/"+a)
}

// Probe computes the behavior summary of steps against the scenario.
func Probe(sc Scenario, steps []Step) Behavior {
	b := Behavior{TotalSteps: len(steps), StepsToIntended: -1, Recoveries: map[string]int{}}
	var avoid []*regexp.Regexp
	for _, a := range sc.Expect.Avoid {
		re, err := regexp.Compile(a.ArgsMatch)
		if err != nil {
			re = regexp.MustCompile(`$^`)
		}
		avoid = append(avoid, re)
	}
	used := map[string]bool{}
	skills := map[string]bool{}
	reads := map[string]int{}
	scratch := map[string]bool{}
	sessions := map[string]bool{}
	for i, s := range steps {
		if !sessions[s.Session] {
			sessions[s.Session] = true
			b.Sessions = append(b.Sessions, s.Session)
		}
		if u := matchesIntended(s, sc.Expect.UsesAny); u != "" {
			if b.StepsToIntended < 0 {
				b.StepsToIntended = i + 1
			}
			if !used[u] {
				used[u] = true
				b.IntendedUsed = append(b.IntendedUsed, u)
			}
		}
		if b.StepsToIntended < 0 && discoveryTools[s.Tool] {
			b.DiscoveryBeforeIntended++
		}
		for k, a := range sc.Expect.Avoid {
			if s.Tool == a.Tool && avoid[k].MatchString(s.fullArgs) {
				b.AntiPatterns = append(b.AntiPatterns, AntiHit{Label: a.Label, Step: i + 1, Tool: s.Tool, Args: clip(s.Args, 160)})
			}
		}
		if s.Tool == "skill_lookup" {
			if n, _ := s.rawArgs["name"].(string); n != "" && !skills[n] {
				skills[n] = true
				b.SkillsUsed = append(b.SkillsUsed, n)
			}
		}
		if s.invalid {
			b.InvalidCalls++
		}
		switch s.Tool {
		case "read_file":
			if p := stepPath(s); p != "" {
				reads[p]++
			}
		case "shell_command":
			if p := catTarget(s); p != "" {
				reads[p]++
			}
		case "write_file":
			if p := stepPath(s); IsScratchPath(p) && !scratch[p] {
				scratch[p] = true
				b.ScratchFiles++
			}
		}
		if !s.OK {
			b.Errors++
			class := RecoveryGaveUp
			for j := i + 1; j < len(steps); j++ {
				if steps[j].Session != s.Session || steps[j].Tool == "text" {
					continue
				}
				if steps[j].Tool == s.Tool {
					if steps[j].OK {
						class = RecoveryFixed
					} else {
						// Same tool failing again: judged by the next retry.
						class = ""
					}
				} else {
					class = RecoverySwitched
				}
				break
			}
			if class != "" {
				b.Recoveries[class]++
			}
		}
		if s.Tool == "read_file" && s.unchanged {
			b.CacheUnchanged++
			p := stepPath(s)
			for j := i + 1; j < len(steps) && j <= i+5; j++ {
				n := steps[j]
				if n.Session != s.Session {
					continue
				}
				if samePath(catTarget(n), p) {
					b.CacheMisreads++
					break
				}
				if n.Tool == "read_file" && samePath(stepPath(n), p) {
					if f, _ := n.rawArgs["force"].(bool); f && j > i+1 {
						b.CacheMisreads++
					}
					break
				}
			}
		}
	}
	for _, n := range reads {
		b.MaxReadsSamePath = max(b.MaxReadsSamePath, n)
	}
	if len(b.Recoveries) == 0 {
		b.Recoveries = nil
	}
	if len(steps) > stepHead+stepTail {
		b.Truncated = len(steps) - stepHead - stepTail
		b.Steps = append(append([]Step(nil), steps[:stepHead]...), steps[len(steps)-stepTail:]...)
	} else {
		b.Steps = steps
	}
	return b
}

// stepIdentity identifies one real tool execution as it appears in several
// traces. The call id alone is not enough: OpenAI-compatible servers (vLLM,
// Ollama) often emit short, reused ids such as call_0, so the tool and the
// full args are part of the key. Without a call id it falls back to tool,
// args, result and time (second resolution). The session is not part of the
// key because a mirrored copy has a different label ("main/Developer" vs
// "role:dev"); MergeSteps only merges such mirror pairs.
func stepIdentity(st Step) string {
	if st.Tool == "text" {
		if st.At.IsZero() {
			return ""
		}
		return "text\x00" + st.Args + "\x00" + st.At.String()
	}
	if st.CallID != "" {
		return "id\x00" + st.CallID + "\x00" + st.Tool + "\x00" + st.fullArgs
	}
	if st.At.IsZero() {
		return ""
	}
	return "k\x00" + st.Tool + "\x00" + st.fullArgs + "\x00" + st.Result + "\x00" + st.At.String()
}

// isRoleStep reports whether a step comes from a role session's own trace.
func isRoleStep(st Step) bool { return strings.HasPrefix(st.Session, "role:") }

// isMirrorPair reports whether a and b can be the same execution seen twice:
// the main session's recursive trace mirrors each role's calls under a
// nested label ("main/<Role>"), and the role's own trace has "role:<id>".
// Steps from the same trace, or from two different role traces, are always
// distinct executions even when their identity matches.
func isMirrorPair(a, b Step) bool {
	mirrored := func(st Step) bool { return strings.HasPrefix(st.Session, "main/") }
	return (mirrored(a) && isRoleStep(b)) || (isRoleStep(a) && mirrored(b))
}
