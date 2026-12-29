package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/SAP/astonish/pkg/provider/llmerror"
	"github.com/SAP/astonish/pkg/provider/streaming"
	"github.com/sashabaranov/go-openai"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// requiresResponsesAPI identifies OpenAI models whose tool calling is only
// supported through /v1/responses. Keep OpenAI-compatible providers on Chat
// Completions; only the first-party OpenAI factory enables this behavior.
func requiresResponsesAPI(modelName string) bool {
	name := strings.ToLower(strings.TrimSpace(modelName))
	return strings.HasPrefix(name, "gpt-6")
}

func toResponsesRequest(req *model.LLMRequest, modelName string, messages []openai.ChatCompletionMessage, tools []openai.Tool, maxOutputTokens int) openai.CreateResponseRequest {
	input := make([]any, 0, len(messages))
	instructions := ""

	for _, msg := range messages {
		switch msg.Role {
		case openai.ChatMessageRoleSystem, openai.ChatMessageRoleDeveloper:
			if instructions != "" {
				instructions += "\n"
			}
			instructions += msg.Content
		case openai.ChatMessageRoleTool:
			input = append(input, openai.ResponseFunctionCallOutput{
				Type:   "function_call_output",
				CallID: msg.ToolCallID,
				Output: msg.Content,
			})
		default:
			content := any(msg.Content)
			hasContent := msg.Content != ""
			if len(msg.MultiContent) > 0 {
				parts := make([]any, 0, len(msg.MultiContent))
				for _, part := range msg.MultiContent {
					switch part.Type {
					case openai.ChatMessagePartTypeText:
						parts = append(parts, openai.ResponseInputText{Type: "input_text", Text: part.Text})
					case openai.ChatMessagePartTypeImageURL:
						if part.ImageURL != nil {
							parts = append(parts, openai.ResponseInputImage{Type: "input_image", ImageURL: part.ImageURL.URL, Detail: string(part.ImageURL.Detail)})
						}
					}
				}
				content = parts
				hasContent = len(parts) > 0
			}
			if hasContent {
				input = append(input, openai.ResponseInputMessage{Type: "message", Role: msg.Role, Content: content})
			}
			for _, call := range msg.ToolCalls {
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   call.ID,
					"name":      call.Function.Name,
					"arguments": call.Function.Arguments,
				})
			}
		}
	}

	responseTools := make([]openai.ResponseTool, 0, len(tools))
	for _, tool := range tools {
		if tool.Function != nil {
			responseTools = append(responseTools, openai.NewResponseFunctionTool(*tool.Function))
		}
	}

	responseReq := openai.CreateResponseRequest{
		Model:           modelName,
		Instructions:    instructions,
		Input:           input,
		Tools:           responseTools,
		MaxOutputTokens: maxOutputTokens,
	}
	if req.Config != nil {
		responseReq.Temperature = req.Config.Temperature
		if req.Config.ResponseMIMEType == "application/json" && len(responseTools) == 0 {
			responseReq.Text = &openai.ResponseTextConfig{Format: &openai.ResponseTextFormat{Type: "json_object"}}
			if req.Config.ResponseJsonSchema != nil {
				responseReq.Text.Format = &openai.ResponseTextFormat{Type: "json_schema", Name: "structured_response", Schema: req.Config.ResponseJsonSchema, Strict: true}
			} else {
				// JSON-object validation checks input messages, not the separate
				// instructions field where flow system prompts are translated.
				// Keep the original prompts and history intact, and make the format
				// directive explicit in input for both streaming and ordinary calls.
				responseReq.Input = append([]any{openai.ResponseInputMessage{
					Type:    "message",
					Role:    openai.ChatMessageRoleDeveloper,
					Content: "Return only a valid JSON object, without markdown formatting or additional text.",
				}}, input...)
			}
		}
	}
	return responseReq
}

func (p *Provider) generateResponsesStream(ctx context.Context, req openai.CreateResponseRequest, emitPartials bool, yield func(*model.LLMResponse, error) bool) {
	stream, err := p.client.CreateResponseStream(ctx, req)
	if err != nil {
		yield(nil, responsesStreamError(ctx, err))
		return
	}
	defer stream.Close()

	var thinkingReported, toolsReported, outputSeen bool
	fail := func(err error) {
		if outputSeen {
			err = llmerror.NewInterruptedStream(err)
		}
		yield(nil, err)
	}
	for {
		event, err := stream.Recv()
		if ctx.Err() != nil {
			fail(context.Cause(ctx))
			return
		}
		if errors.Is(err, io.EOF) {
			fail(fmt.Errorf("OpenAI Responses stream ended without response.completed"))
			return
		}
		if err != nil {
			fail(responsesStreamError(ctx, err))
			return
		}

		streaming.ReportUpstreamActivity(ctx)
		switch event.Type {
		case openai.ResponseStreamEventOutputTextDelta:
			// Retry is suppressed only once output actually reached the
			// caller; an internal delta (partials off) keeps it retryable.
			outputSeen = outputSeen || (emitPartials && event.Delta != "")
			if emitPartials && event.Delta != "" && !yield(&model.LLMResponse{
				Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: event.Delta}}},
				Partial: true,
			}, nil) {
				return
			}
		case openai.ResponseStreamEventFunctionArgumentsDelta:
			if event.Delta != "" && !toolsReported {
				toolsReported = true
				streaming.Report(ctx, streaming.Progress{Phase: streaming.PhaseToolArguments})
			}
		case openai.ResponseStreamEventReasoningSummaryTextDelta, openai.ResponseStreamEventReasoningTextDelta:
			if event.Delta != "" && !thinkingReported {
				thinkingReported = true
				streaming.Report(ctx, streaming.Progress{Phase: streaming.PhaseThinking})
			}
			outputSeen = outputSeen || (emitPartials && event.Delta != "")
			if emitPartials && event.Delta != "" && !yield(&model.LLMResponse{
				Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: event.Delta, Thought: true}}},
				Partial: true,
			}, nil) {
				return
			}
		case openai.ResponseStreamEventCompleted:
			if event.Response == nil {
				fail(fmt.Errorf("OpenAI Responses response.completed missing response"))
				return
			}
			llmResp, convertErr := responseToLLMResponse(*event.Response)
			if convertErr != nil {
				fail(convertErr)
				return
			}
			yield(llmResp, nil)
			return // completed is terminal; the server need not close the socket.
		case openai.ResponseStreamEventFailed, openai.ResponseStreamEventIncomplete, openai.ResponseStreamEventError:
			fail(responsesTerminalError(event))
			return
		}
	}
}

// responsesTerminalError reports why a Responses stream failed. The reason
// usually sits in response.error or response.incomplete_details, not on the
// event itself. Server-side failures (server_error, rate_limit_exceeded,
// overloaded) are retryable; refusals, content filters, invalid requests and
// token limits are not, so they never replay.
func responsesTerminalError(event openai.ResponseStreamEvent) error {
	message, code := event.Message, event.Code
	if event.Error != nil {
		message, code = firstNonEmpty(event.Error.Message, message), firstNonEmpty(event.Error.Code, code)
	}
	if resp := event.Response; resp != nil {
		if resp.Error != nil {
			message, code = firstNonEmpty(message, resp.Error.Message), firstNonEmpty(code, resp.Error.Code)
		}
		if resp.IncompleteDetails != nil && resp.IncompleteDetails.Reason != "" {
			message = firstNonEmpty(message, "incomplete: "+resp.IncompleteDetails.Reason)
		}
	}
	text := string(event.Type)
	if code != "" {
		text += " (" + code + ")"
	}
	if message != "" {
		text += ": " + message
	}
	status := 0
	switch strings.ToLower(code) {
	case "server_error", "internal_error", "overloaded", "overloaded_error", "service_unavailable", "timeout":
		status = http.StatusServiceUnavailable
	case "rate_limit_exceeded", "rate_limit_error":
		status = http.StatusTooManyRequests
	}
	if status != 0 {
		return llmerror.NewLLMError("openai", status, "OpenAI Responses stream failed: "+text, "")
	}
	return fmt.Errorf("OpenAI Responses stream failed: %s", text)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// Preserve request-local health cancellation causes through SDK wrapping.
func responsesStreamError(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return wrapOpenAIError(err)
}

func responseToLLMResponse(resp openai.CreateResponseResponse) (*model.LLMResponse, error) {
	if resp.Error != nil {
		return nil, fmt.Errorf("OpenAI response failed: %s", resp.Error.Message)
	}
	if resp.Status == openai.ResponseStatusIncomplete {
		reason := "unknown reason"
		if resp.IncompleteDetails != nil && resp.IncompleteDetails.Reason != "" {
			reason = resp.IncompleteDetails.Reason
		}
		return nil, fmt.Errorf("OpenAI response incomplete: %s", reason)
	}

	if resp.Status != openai.ResponseStatusCompleted {
		return nil, fmt.Errorf("OpenAI response did not complete successfully: %s", resp.Status)
	}

	parts := make([]*genai.Part, 0, len(resp.Output))
	for _, raw := range resp.Output {
		data, err := json.Marshal(raw)
		if err != nil {
			return nil, fmt.Errorf("marshal OpenAI response output: %w", err)
		}
		var item openai.ResponseOutputItem
		if err := json.Unmarshal(data, &item); err != nil {
			return nil, fmt.Errorf("decode OpenAI response output: %w", err)
		}
		switch item.Type {
		case "message":
			for _, content := range item.Content {
				if content.Text != "" {
					parts = append(parts, &genai.Part{Text: content.Text})
				} else if content.Refusal != "" {
					parts = append(parts, &genai.Part{Text: content.Refusal})
				}
			}
		case "function_call":
			call, err := validatedFunctionCall(item.CallID, item.Name, item.Arguments)
			if err != nil {
				return nil, err
			}
			parts = append(parts, &genai.Part{FunctionCall: call})
		}
	}

	var usage *genai.GenerateContentResponseUsageMetadata
	if resp.Usage != nil {
		usage = &genai.GenerateContentResponseUsageMetadata{
			PromptTokenCount:     int32(resp.Usage.InputTokens),
			CandidatesTokenCount: int32(resp.Usage.OutputTokens),
			TotalTokenCount:      int32(resp.Usage.TotalTokens),
		}
		if resp.Usage.InputTokensDetails != nil {
			usage.CachedContentTokenCount = int32(resp.Usage.InputTokensDetails.CachedTokens)
		}
	}
	// Upstream completion was validated above. Preserve it for consumers that
	// distinguish a final answer from unconfirmed text (including Bot synthesis).
	return &model.LLMResponse{
		Content:       &genai.Content{Role: "model", Parts: parts},
		UsageMetadata: usage,
		TurnComplete:  true,
		FinishReason:  genai.FinishReasonStop,
	}, nil
}
