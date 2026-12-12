package tui

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/SAP/astonish/pkg/execution"
)

type botActionParameterState uint8

const (
	botActionParametersEmpty botActionParameterState = iota
	botActionParametersReady
	botActionParametersInvalid
	botActionSkillLookup   = "skill_lookup"
	botActionBrowserResize = "browser_resize"
)

func botActionText(text string) string {
	if strings.Contains(text, "SECRET_") {
		return "[redacted]"
	}
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	runes := []rune(text)
	if len(runes) > 240 {
		return string(runes[:240]) + "…"
	}
	return text
}

func botActionWords(text string) string { return strings.NewReplacer("_", " ", "-", " ").Replace(text) }
func botActionLabel(text string) string {
	runes := []rune(botActionWords(text))
	if len(runes) > 0 {
		runes[0] = unicode.ToUpper(runes[0])
	}
	return botActionText(string(runes))
}
func botActionPrivateField(key string) bool {
	key = strings.ToLower(key)
	for _, part := range []string{"secret", "token", "password", "credential", "authorization", "checkpoint", "private"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	return false
}

func botActionArguments(raw json.RawMessage) (map[string]any, botActionParameterState) {
	if len(raw) == 0 {
		return nil, botActionParametersEmpty
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil, botActionParametersInvalid
	}
	// Some adapters save arguments as a JSON-encoded string. Decode before redacting.
	if encoded, ok := value.(string); ok {
		if json.Unmarshal([]byte(encoded), &value) != nil {
			return nil, botActionParametersInvalid
		}
	}
	if value == nil {
		return nil, botActionParametersEmpty
	}
	args, ok := value.(map[string]any)
	if !ok {
		return nil, botActionParametersInvalid
	}
	if len(args) == 0 {
		return args, botActionParametersEmpty
	}
	return args, botActionParametersReady
}

// Presentation only: this never changes the saved descriptor or its approval digest.
func renderBotActionDescription(action execution.ActionDescriptor) string {
	args, state := botActionArguments(action.Arguments)
	title := "Review saved action"
	if action.Tool != "" {
		title = "Run " + botActionWords(action.Tool)
	}
	switch action.Tool {
	case botActionSkillLookup:
		title = "Load skill"
		if name, ok := args["name"].(string); ok && strings.TrimSpace(name) != "" {
			title += " " + botActionText(name)
		}
	case botActionBrowserResize:
		title = "Resize browser"
		width, wok := args["width"].(float64)
		height, hok := args["height"].(float64)
		if wok && hok && width > 0 && height > 0 && math.Trunc(width) == width && math.Trunc(height) == height {
			title += fmt.Sprintf(" to %.0f × %.0f", width, height)
		}
	}
	var out strings.Builder
	out.WriteString(botActionText(title) + "\n")
	rows, omitted := 0, false
	var appendValue func(any, string, int)
	appendValue = func(value any, path string, depth int) {
		if rows >= 8 {
			omitted = true
			return
		}
		row := func(text string) { fmt.Fprintf(&out, "%s: %s\n", botActionText(path), botActionText(text)); rows++ }
		switch v := value.(type) {
		case map[string]any:
			if depth >= 4 {
				row("Nested parameters omitted.")
				return
			}
			keys := make([]string, 0, len(v))
			for key := range v {
				if !botActionPrivateField(key) {
					keys = append(keys, key)
				}
			}
			sort.Strings(keys)
			for _, key := range keys {
				label := botActionLabel(key)
				if path != "" {
					label = path + " · " + label
				}
				appendValue(v[key], label, depth+1)
			}
		case []any:
			if depth >= 4 {
				row("Nested parameters omitted.")
				return
			}
			if len(v) == 0 {
				row("None")
			}
			for i, item := range v {
				appendValue(item, fmt.Sprintf("%s · %d", path, i+1), depth+1)
			}
		case nil:
			row("Not provided")
		default:
			row(fmt.Sprint(v))
		}
	}
	appendValue(args, "", 0)
	// Only public descriptor fields are presented, matching Studio's projection.
	if action.Effect != "" && action.Effect != "unknown" {
		appendValue(string(action.Effect), "Effect", 0)
	}
	for _, field := range []struct{ label, value string }{{"Recipient", action.Recipient}, {"Merchant", action.Merchant}, {"Currency", action.Currency}} {
		if field.value != "" {
			appendValue(field.value, field.label, 0)
		}
	}
	if action.SpendMinor != 0 {
		appendValue(action.SpendMinor, "Spend minor", 0)
	}
	if action.TargetFingerprint != "" {
		appendValue(action.TargetFingerprint, "Target fingerprint", 0)
	}
	if len(action.TargetSnapshot) > 0 {
		var snapshot any
		if json.Unmarshal(action.TargetSnapshot, &snapshot) == nil {
			appendValue(snapshot, "Target snapshot", 0)
		}
	}
	if state == botActionParametersInvalid {
		out.WriteString("Saved action parameters could not be read.\n")
	} else if rows == 0 {
		out.WriteString("No action parameters were provided.\n")
	}
	if omitted {
		out.WriteString("More parameters omitted.\n")
	}
	return out.String()
}
