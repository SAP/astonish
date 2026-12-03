package agent

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/ui"
	"google.golang.org/adk/session"
)

func (a *AstonishAgent) getNode(name string) (*config.Node, bool) {
	for i := range a.Config.Nodes {
		if a.Config.Nodes[i].Name == name {
			return &a.Config.Nodes[i], true
		}
	}
	return nil, false
}

func (a *AstonishAgent) getNextNode(current string, state session.State) (string, error) {
	for _, item := range a.Config.Flow {
		if item.From == current {
			if item.To != "" {
				return item.To, nil
			}
			for _, edge := range item.Edges {
				result := a.evaluateCondition(edge.Condition, state)
				if result {
					return edge.To, nil
				}
			}
		}
	}
	if current == "START" {
		return "END", nil
	}
	return "", fmt.Errorf("no transition found from node: %s", current)
}

func (a *AstonishAgent) evaluateCondition(condition string, state session.State) bool {
	if condition == "true" {
		return true
	}

	stateMap := a.stateToMap(state)

	result, err := EvaluateCondition(condition, stateMap)
	if err != nil {
		if a.DebugMode {
			slog.Debug("condition evaluation error", "condition", condition, "error", err)
		}
		return false
	}

	return result
}

func (a *AstonishAgent) stateToMap(state session.State) map[string]interface{} {
	stateMap := make(map[string]interface{})

	for key, value := range state.All() {
		stateMap[key] = value
	}

	return stateMap
}

func (a *AstonishAgent) renderString(tmpl string, state session.State) string {
	// Use a regex that captures content inside {} but not nested {}
	// This allows for expressions like {comment["patch"]}
	re := regexp.MustCompile(`\{([^{}]+)\}`)

	// Protect {{CREDENTIAL:...}} and <<<SECRET_N>>> patterns from being
	// garbled by state variable interpolation. These placeholders are resolved
	// later at the tool execution boundary (BeforeToolCallback / node_tool).
	var credHoles []string
	credRe := regexp.MustCompile(`\{\{CREDENTIAL:[^}]+\}\}`)
	tmpl = credRe.ReplaceAllStringFunc(tmpl, func(m string) string {
		idx := len(credHoles)
		credHoles = append(credHoles, m)
		return fmt.Sprintf("\x00CRED_%d\x00", idx)
	})

	stateMap := a.stateToMap(state)

	result := re.ReplaceAllStringFunc(tmpl, func(match string) string {
		expr := match[1 : len(match)-1]

		val, err := EvaluateExpression(expr, stateMap)
		if err != nil {
			// If evaluation fails, the placeholder doesn't exist in state
			// Convert {var} to <var> to prevent ADK from trying to process it
			// This allows example text like "PR #{number}: {title}" to remain readable
			if a.DebugMode {
				slog.Debug("renderString: converting placeholder to angle brackets (not in state)", "expr", expr)
			}
			return "<" + expr + ">"
		}

		if val == nil {
			if a.DebugMode {
				slog.Debug("renderString: converting placeholder to angle brackets (value is nil)", "expr", expr)
			}
			return "<" + expr + ">"
		}

		formatted := ui.FormatAsYamlLike(val, 0)
		if a.DebugMode {
			slog.Debug("renderString: replaced placeholder", "expr", expr, "formatted", formatted)
		}
		return formatted
	})

	for i, orig := range credHoles {
		result = strings.Replace(result, fmt.Sprintf("\x00CRED_%d\x00", i), orig, 1)
	}

	return result
}

// resolveCredentialVarsInRawContext resolves state variable references that are
// nested inside {{CREDENTIAL:...}} placeholders within raw_context text.
// For example: {{CREDENTIAL:{credential_name}:password}} with state
// credential_name="openstack" becomes {{CREDENTIAL:openstack:password}}.
//
// Only state variables INSIDE credential placeholders are resolved — the rest
// of raw_context remains untouched to preserve shell syntax (${}, awk {}, etc.).
func (a *AstonishAgent) resolveCredentialVarsInRawContext(raw string, state session.State) string {
	// Match {{CREDENTIAL:{var}:field}} — nested state var inside credential placeholder.
	// The outer pattern is {{CREDENTIAL: ... : ... }} where the first segment
	// contains {state_var} that needs resolution.
	nestedRe := regexp.MustCompile(`\{\{CREDENTIAL:\{([^{}]+)\}:([^}]+)\}\}`)

	stateMap := a.stateToMap(state)

	return nestedRe.ReplaceAllStringFunc(raw, func(match string) string {
		parts := nestedRe.FindStringSubmatch(match)
		if len(parts) != 3 {
			return match
		}
		varName, field := parts[1], parts[2]

		// Resolve the state variable
		val, err := EvaluateExpression(varName, stateMap)
		if err != nil || val == nil {
			// Can't resolve — leave as-is so the error is visible
			return match
		}

		resolved := fmt.Sprintf("%v", val)
		return fmt.Sprintf("{{CREDENTIAL:%s:%s}}", resolved, field)
	})
}

func (a *AstonishAgent) cleanAndFixJson(input string) string {
	trimmed := strings.TrimSpace(input)

	// Find the first JSON object or array start character
	// This handles both pure JSON and markdown-wrapped JSON (```json ... ```)
	startIdx := -1
	startChar := ""
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if ch == '{' || ch == '[' {
			startIdx = i
			startChar = string(ch)
			break
		}
	}

	if startIdx == -1 {
		return trimmed
	}

	endChar := "]"
	if startChar == "{" {
		endChar = "}"
	}

	depth := 0
	endIdx := -1
	inString := false
	escapeNext := false

	for i := startIdx; i < len(trimmed); i++ {
		ch := trimmed[i]

		if escapeNext {
			escapeNext = false
			continue
		}
		if ch == '\\' {
			escapeNext = true
			continue
		}
		if ch == '"' {
			inString = !inString
			continue
		}

		if !inString {
			if string(ch) == startChar {
				depth++
			} else if string(ch) == endChar {
				depth--
				if depth == 0 {
					endIdx = i
					break
				}
			}
		}
	}

	if endIdx != -1 {
		return strings.TrimSpace(trimmed[startIdx : endIdx+1])
	}

	// If we couldn't find matching bracket, return from startIdx to end
	// This at least gives us partial JSON that might still be parseable
	return strings.TrimSpace(trimmed[startIdx:])
}

// getKeys returns the keys of a map as a slice
func getKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// getKeysStr returns the keys of a map[string]string as a slice
func getKeysStr(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func (a *AstonishAgent) emitNodeTransition(nodeName string, state session.State, yield func(*session.Event, error) bool) bool {
	if nodeName == "END" {
		event := &session.Event{
			Actions: session.EventActions{
				StateDelta: map[string]any{
					"current_node": "END",
					"node_type":    "END",
				},
			},
		}
		return yield(event, nil)
	}

	node, found := a.getNode(nodeName)
	if !found {
		return true
	}

	historyVal, _ := state.Get("temp:node_history")
	history, ok := historyVal.([]string)
	if !ok {
		history = []string{}
	}
	history = append(history, nodeName)

	event := &session.Event{
		// LLMResponse removed to prevent static "--- Node ---" log
		Actions: session.EventActions{
			StateDelta: map[string]any{
				"current_node":      nodeName,
				"temp:node_history": history,
				"temp:node_type":    node.Type,
				"node_type":         node.Type,
				"silent":            node.Silent,
			},
		},
	}

	return yield(event, nil)
}
