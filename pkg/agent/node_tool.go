package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/genai"
)

func (a *AstonishAgent) handleToolNode(ctx context.Context, node *config.Node, state session.State, yield func(*session.Event, error) bool) bool {
	resolvedArgs := make(map[string]interface{})
	for key, val := range node.Args {
		if strVal, ok := val.(string); ok {
			resolvedArgs[key] = a.renderString(strVal, state)
		} else if mapVal, ok := val.(map[string]interface{}); ok && len(mapVal) == 1 {
			// Handle map arguments (e.g. owner: {owner: str}) -> resolve from state
			var stateKey string
			for k := range mapVal {
				stateKey = k
				break
			}

			if stateVal, err := state.Get(stateKey); err == nil {
				resolvedArgs[key] = stateVal
			} else {
				if a.DebugMode {
					slog.Warn("state key not found", "stateKey", stateKey, "arg", key)
				}
				resolvedArgs[key] = nil
			}
		} else {
			resolvedArgs[key] = val
		}
	}

	if len(node.ToolsSelection) == 0 {
		yield(nil, fmt.Errorf("tool node '%s' missing tools_selection", node.Name))
		return false
	}
	toolName := node.ToolsSelection[0]

	approved := false
	if node.ToolsAutoApproval || a.AutoApprove {
		approved = true
	} else {
		approvalKey := fmt.Sprintf("approval:%s:%s", node.Name, toolName)
		val, _ := state.Get(approvalKey)
		if isApproved, ok := val.(bool); ok && isApproved {
			approved = true
		}
	}

	if !approved {
		state.Set("awaiting_approval", true)
		state.Set("approval_tool", toolName)
		state.Set("approval_args", resolvedArgs)

		approvalText := a.formatToolApprovalRequest(toolName, resolvedArgs)
		approvalEvent := &session.Event{
			LLMResponse: model.LLMResponse{
				Content: &genai.Content{
					Parts: []*genai.Part{{Text: approvalText}},
					Role:  "model",
				},
			},
			Actions: session.EventActions{
				StateDelta: map[string]any{
					"awaiting_approval": true,
					"current_node":      node.Name,
					"approval_tool":     toolName,
					"approval_args":     resolvedArgs,
					"approval_options":  []string{"Yes", "No"}, // Trigger interactive selection
				},
			},
		}
		yield(approvalEvent, nil)
		return false
	}

	var selectedTool tool.Tool
	for _, t := range a.Tools {
		if t.Name() == toolName {
			selectedTool = t
			break
		}
	}

	if selectedTool == nil && a.Toolsets != nil {
		roCtx := &minimalReadonlyContext{Context: ctx}
		for _, ts := range a.Toolsets {
			tools, err := ts.Tools(roCtx)
			if err == nil {
				for _, t := range tools {
					if t.Name() == toolName {
						selectedTool = t
						break
					}
				}
			}
			if selectedTool != nil {
				break
			}
		}
	}
	if selectedTool == nil {
		yield(nil, fmt.Errorf("tool '%s' not found", toolName))
		return false
	}

	if declTool, ok := selectedTool.(ToolWithDeclaration); ok {
		if a.DebugMode {
			slog.Debug("tool implements ToolWithDeclaration", "tool", toolName)
		}
		decl := declTool.Declaration()
		if decl != nil && decl.ParametersJsonSchema != nil {
			if a.DebugMode {
				slog.Debug("parameters json schema", "type", fmt.Sprintf("%T", decl.ParametersJsonSchema))
			}
			if schema, ok := decl.ParametersJsonSchema.(*genai.Schema); ok {
				if a.DebugMode {
					slog.Debug("schema type check", "schemaType", schema.Type, "expected", genai.TypeObject)
				}
				if schema.Type == genai.TypeObject {
					for key, val := range resolvedArgs {
						if strVal, ok := val.(string); ok {
							if prop, ok := schema.Properties[key]; ok {
								if prop.Type == genai.TypeNumber || prop.Type == genai.TypeInteger {
									if num, err := strconv.ParseFloat(strVal, 64); err == nil {
										resolvedArgs[key] = num
										if a.DebugMode {
											slog.Debug("converted arg to number", "arg", key, "value", num)
										}
									} else {
										// Fallback: Try to extract leading number (e.g. "709: Title" -> 709)
										re := regexp.MustCompile(`^(\d+)`)
										if match := re.FindStringSubmatch(strVal); len(match) > 1 {
											if num, err := strconv.ParseFloat(match[1], 64); err == nil {
												resolvedArgs[key] = num
												if a.DebugMode {
													slog.Debug("extracted number from arg", "arg", key, "value", num, "original", strVal)
												}
											}
										}
									}
								} else if prop.Type == genai.TypeBoolean {
									if b, err := strconv.ParseBool(strVal); err == nil {
										resolvedArgs[key] = b
										if a.DebugMode {
											slog.Debug("converted arg to boolean", "arg", key, "value", b)
										}
									}
								}
							}
						}
					}
				}
			} else if schemaMap, ok := decl.ParametersJsonSchema.(map[string]interface{}); ok {
				// Handle map[string]interface{} schema (common in MCP or other providers)

				if typeVal, ok := schemaMap["type"].(string); ok && typeVal == "object" {
					if props, ok := schemaMap["properties"].(map[string]interface{}); ok {
						for key, val := range resolvedArgs {
							if strVal, ok := val.(string); ok {
								if prop, ok := props[key].(map[string]interface{}); ok {
									propType, _ := prop["type"].(string)

									if propType == "number" || propType == "integer" {
										if num, err := strconv.ParseFloat(strVal, 64); err == nil {
											resolvedArgs[key] = num
										} else {
											// Fallback: Try to extract leading number (e.g. "709: Title" -> 709)
											re := regexp.MustCompile(`^(\d+)`)
											if match := re.FindStringSubmatch(strVal); len(match) > 1 {
												if num, err := strconv.ParseFloat(match[1], 64); err == nil {
													resolvedArgs[key] = num
												}
											}
										}
									} else if propType == "boolean" {
										if b, err := strconv.ParseBool(strVal); err == nil {
											resolvedArgs[key] = b
										}
									}
								}
							}
							if intVal, ok := val.(int); ok {
								if prop, ok := props[key].(map[string]interface{}); ok {
									propType, _ := prop["type"].(string)
									if propType == "number" {
										resolvedArgs[key] = float64(intVal)
									}
								}
							}
						}
					}
				}
			} else {
				if a.DebugMode {
					slog.Debug("parameters json schema is not *genai.Schema or map[string]interface{}")
				}
			}
		} else {
			if a.DebugMode {
				slog.Debug("declaration or parameters json schema is nil")
			}
		}
	} else {
		if a.DebugMode {
			slog.Debug("tool does not implement ToolWithDeclaration", "tool", toolName)
		}
	}

	// Create tool context with session ID for sandbox routing
	stateDelta := make(map[string]any)
	var sessID string
	if sc, ok := ctx.(interface{ SessionID() string }); ok {
		sessID = sc.SessionID()
	} else if ic, ok := ctx.(agent.InvocationContext); ok && ic.Session() != nil {
		sessID = ic.Session().ID()
	}
	toolCtx := &minimalReadonlyContext{
		Context:   ctx,
		actions:   &session.EventActions{StateDelta: stateDelta},
		state:     state,
		sessionID: sessID,
	}

	runnable, ok := selectedTool.(RunnableTool)
	if !ok {
		yield(nil, fmt.Errorf("tool '%s' does not implement Run method", toolName))
		return false
	}

	// Resolve {{CREDENTIAL:name:field}} placeholders in tool args.
	// Tool-type nodes bypass ADK's tool lifecycle (no BeforeToolCallback),
	// so we must substitute credentials here before execution.
	var resolver credentials.CredentialResolver
	if cs := store.CredentialStoreFromContext(ctx); cs != nil {
		resolver = credentials.NewStoreAdapter(cs)
	} else if a.CredentialStore != nil {
		resolver = a.CredentialStore
	}
	if resolver != nil {
		var shellFields []string
		if toolName == "shell_command" || toolName == "process_write" {
			shellFields = []string{"command"}
		}
		credentials.SubstituteAndRestore(resolvedArgs, resolver, shellFields...)
		// Note: we don't restore — tool nodes don't need to redact args
		// back into session history (they emit structured results, not raw args).
	}

	// Unresolved credential placeholders are left as literal text — this
	// handles documentation/code that describes the placeholder format.
	if unresolved := credentials.UnresolvedCredentialNames(resolvedArgs); len(unresolved) > 0 {
		slog.Debug("credential placeholders remain unresolved in flow tool (treating as literal text)",
			"component", "credentials", "tool", toolName, "unresolved", unresolved)
	}

	// Resolve <<<SECRET_N>>> tokens (pending secrets from interactive capture).
	if a.PendingSecrets != nil {
		a.PendingSecrets.SubstituteAndRestore(resolvedArgs)
	}

	toolResult, err := runnable.Run(toolCtx, resolvedArgs)
	if err != nil {
		if node.ContinueOnError {
			if a.DebugMode {
				slog.Debug("tool execution failed, continuing", "error", err)
			}
			toolResult = map[string]any{
				"error":   err.Error(),
				"success": false,
			}
		} else {
			errCtx := ErrorContext{
				NodeName:     node.Name,
				NodeType:     "tool",
				ErrorType:    "tool_execution_error",
				ErrorMessage: err.Error(),
				AttemptCount: 1,
				MaxRetries:   1, // Tool nodes don't retry by default
				ToolName:     toolName,
				ToolArgs:     resolvedArgs,
			}

			recovery := NewErrorRecoveryNode(a.LLM, a.DebugMode)
			decision, recoveryErr := recovery.Decide(ctx, errCtx)

			var title, reason, suggestion string
			if recoveryErr != nil {
				title = "Tool Execution Failed"
				reason = fmt.Sprintf("Tool '%s' failed to execute", toolName)
				suggestion = ""
			} else {
				title = decision.Title
				reason = decision.Reason
				suggestion = decision.Suggestion
			}

			yield(&session.Event{
				Actions: session.EventActions{
					StateDelta: map[string]any{
						"_failure_info": map[string]any{
							"title":          title,
							"reason":         reason,
							"suggestion":     suggestion,
							"original_error": err.Error(),
							"node":           node.Name,
							"tool":           toolName,
						},
						"_processing_info": true,
					},
				},
			}, nil)

			state.Set("_last_error", err.Error())
			state.Set("_error_node", node.Name)
			state.Set("_has_error", true)
			state.Set("_error_analysis", reason)

			return false
		}
	} else if node.ContinueOnError {
		if toolResult == nil {
			toolResult = make(map[string]any)
		}
		toolResult["success"] = true
	}

	// Redact credential values from tool output before storing in state.
	// resolve_credential now returns {{CREDENTIAL:...}} placeholders for
	// secret fields, so no exemption is needed.
	if a.Redactor != nil && toolResult != nil {
		toolResult = a.Redactor.RedactMap(toolResult)
	}

	resultMap := make(map[string]interface{})
	// Marshal/Unmarshal hack to convert struct to map
	resultBytes, _ := json.Marshal(toolResult)
	err = json.Unmarshal(resultBytes, &resultMap)

	if err != nil {
		if a.DebugMode {
			slog.Debug("json unmarshal error", "error", err)
		}
	}

	for key, mapping := range node.RawToolOutput {
		if val, ok := resultMap[mapping]; ok {
			stateDelta[key] = val
			state.Set(key, val)
		}
	}

	for key, typeName := range node.OutputModel {
		var val interface{}
		found := false

		keysToCheck := []string{"stdout", "output", "content", "formatted_diff", "result"}

		for _, k := range keysToCheck {
			if v, ok := resultMap[k]; ok {
				val = v
				found = true
				break
			}
		}

		if !found && len(resultMap) == 0 {
			val = toolResult
			found = true
		}

		if found {
			if typeName == "list" {
				switch v := val.(type) {
				case []interface{}:
					stateDelta[key] = v
					state.Set(key, v)
					continue
				case []string:
					var list []interface{}
					for _, s := range v {
						list = append(list, s)
					}
					stateDelta[key] = list
					state.Set(key, list)
					continue
				}

				valStr := fmt.Sprintf("%v", val)
				var list []any
				if err := json.Unmarshal([]byte(valStr), &list); err == nil {
					stateDelta[key] = list
					state.Set(key, list)
				} else {
					lines := strings.Split(strings.TrimSpace(valStr), "\n")
					var cleanLines []string
					for _, line := range lines {
						trimmedLine := strings.TrimSpace(line)
						if trimmedLine != "" {
							cleanLines = append(cleanLines, trimmedLine)
						}
					}
					stateDelta[key] = cleanLines
					state.Set(key, cleanLines)
				}
			} else if typeName == "any" {
				stateDelta[key] = val
				state.Set(key, val)
			} else {
				// Default to string
				valStr := fmt.Sprintf("%v", val)
				stateDelta[key] = valStr
				state.Set(key, valStr)
			}
		} else {
			if a.DebugMode {
				slog.Warn("could not find output for key in tool result", "key", key, "result", resultMap)
			}
		}
	}

	state.Set("awaiting_approval", false)

	// IMPORTANT: Clear tool approval AFTER execution to ensure loops require re-approval
	// This is critical for circular flows where the same tool node is executed multiple
	// times with different parameters (e.g., paginated API calls)
	if !node.ToolsAutoApproval {
		approvalKey := fmt.Sprintf("approval:%s:%s", node.Name, toolName)
		state.Set(approvalKey, false)
	}

	yield(&session.Event{
		Actions: session.EventActions{
			StateDelta: stateDelta,
		},
	}, nil)

	return true
}
