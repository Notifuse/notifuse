package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
)

// maxOpenAIToolRounds bounds the requests that follow server-side tool calls.
const maxOpenAIToolRounds = 10

// isOpenAIEndpoint reports whether baseURL is OpenAI's own API: empty (the SDK's
// default), api.openai.com, or a regional host such as eu.api.openai.com.
func isOpenAIEndpoint(baseURL string) bool {
	if baseURL == "" {
		return true
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "api.openai.com" || strings.HasSuffix(host, ".api.openai.com")
}

// streamChatOpenAIResponses implements streaming chat with OpenAI's Responses API.
//
// OpenAI's current models refuse function tools on Chat Completions, and every
// assistant of the console works through tools. OpenAI-compatible services mostly
// implement Chat Completions only, so they stay on streamChatOpenAI.
func (s *LLMService) streamChatOpenAIResponses(
	ctx context.Context,
	client openai.Client,
	model string,
	req *domain.LLMChatRequest,
	settings *domain.OpenAISettings,
	firecrawlSettings *domain.FirecrawlSettings,
	onEvent func(domain.LLMChatEvent) error,
) error {
	input := make(responses.ResponseInputParam, 0, len(req.Messages)+1)
	// The system prompt is the first developer message rather than `instructions`,
	// which recent models read after the conversation and never cache.
	if req.SystemPrompt != "" {
		input = append(input, responses.ResponseInputItemParamOfMessage(req.SystemPrompt, responses.EasyInputMessageRoleDeveloper))
	}
	for _, msg := range req.Messages {
		role := responses.EasyInputMessageRoleAssistant
		if msg.Role == "user" {
			role = responses.EasyInputMessageRoleUser
		}
		input = append(input, responses.ResponseInputItemParamOfMessage(msg.Content, role))
	}

	maxTokens := int64(req.MaxTokens)
	if maxTokens == 0 {
		maxTokens = defaultMaxTokens
	}

	params := responses.ResponseNewParams{
		Model:           model,
		MaxOutputTokens: openai.Int(maxTokens),
		// The API keeps responses for 30 days unless told otherwise. The console sends
		// the whole conversation each time, so nothing needs to stay at OpenAI.
		Store: openai.Bool(false),
	}

	// Only when configured: models without reasoning refuse the parameter.
	if settings.ReasoningEffort != "" {
		params.Reasoning = shared.ReasoningParam{Effort: shared.ReasoningEffort(settings.ReasoningEffort)}
	}

	for _, t := range req.Tools {
		var schema map[string]any
		if err := json.Unmarshal(t.InputSchema, &schema); err != nil {
			return fmt.Errorf("failed to parse tool input schema: %w", err)
		}
		// Not strict: strict mode would make every optional property required.
		tool := responses.ToolParamOfFunction(t.Name, schema, false)
		tool.OfFunction.Description = openai.String(t.Description)
		params.Tools = append(params.Tools, tool)
	}

	var totalInputTokens, totalOutputTokens int64
	truncated := false

	for round := 0; ; round++ {
		params.Input = responses.ResponseNewParamsInputUnion{OfInputItemList: input}
		if round == maxOpenAIToolRounds {
			// The last request: the model answers with what the tools found so far
			params.ToolChoice = responses.ResponseNewParamsToolChoiceUnion{
				OfToolChoiceMode: param.NewOpt(responses.ToolChoiceOptionsNone),
			}
		}

		response, err := s.streamOpenAIResponse(ctx, client, params, onEvent)
		if err != nil {
			return err
		}

		totalInputTokens += response.Usage.InputTokens
		totalOutputTokens += response.Usage.OutputTokens

		// Reported as a flag of the "done" event, which keeps the text already shown.
		if response.IncompleteDetails.Reason == "max_output_tokens" {
			truncated = true
		} else if response.Status == responses.ResponseStatusIncomplete {
			return fmt.Errorf("OpenAI stopped the response before its end: %s", response.IncompleteDetails.Reason)
		}

		// The next request repeats every item as received: the model needs its own
		// reasoning items, which are encrypted, next to the calls they led to.
		// It is refused if one of the calls has no output, whoever ran the tool.
		var outputs responses.ResponseInputParam
		serverToolRan := false
		for _, item := range response.Output {
			input = append(input, param.Override[responses.ResponseInputItemUnionParam](json.RawMessage(item.RawJSON())))

			if item.Type != "function_call" {
				continue
			}
			call := item.AsFunctionCall()
			if call.Status == responses.ResponseFunctionToolCallStatusIncomplete || call.Status == responses.ResponseFunctionToolCallStatusInProgress {
				continue // Cut by the token limit, even when its arguments happen to parse
			}
			// A tool of the console runs in the browser, which sends back what it found, if
			// anything, in its next request
			output := "Sent to the user's browser. If this tool returns data, you do not have it yet: do not guess it. Do not call it again for the same change."

			var toolInput map[string]interface{}
			if err := json.Unmarshal([]byte(call.Arguments), &toolInput); err != nil {
				s.logger.WithField("error", err.Error()).Error("Failed to parse tool input")
				output = "Error: the arguments are not valid JSON"
			} else if firecrawlSettings != nil && s.toolRegistry != nil && s.toolRegistry.IsServerSideTool(call.Name) {
				// A response cut by the token limit is not continued: its last item is
				// incomplete. The calls of the console below still go out, each with its
				// full arguments, as with the other providers.
				if !truncated && round < maxOpenAIToolRounds {
					output = s.runOpenAIServerTool(ctx, firecrawlSettings, call.Name, toolInput, onEvent)
					serverToolRan = true
				}
			} else if err := onEvent(domain.LLMChatEvent{
				Type:      "tool_use",
				ToolName:  call.Name,
				ToolInput: toolInput,
			}); err != nil {
				return fmt.Errorf("failed to send tool_use event: %w", err)
			}

			outputs = append(outputs, responses.ResponseInputItemParamOfFunctionCallOutput(call.CallID, output))
		}

		if !serverToolRan {
			break
		}
		input = append(input, outputs...)
	}

	// Costs are 0 for a model without a known price
	inputCost, outputCost, totalCost := calculateCost(model, totalInputTokens, totalOutputTokens)

	return onEvent(domain.LLMChatEvent{
		Type:         "done",
		Truncated:    truncated,
		InputTokens:  &totalInputTokens,
		OutputTokens: &totalOutputTokens,
		InputCost:    &inputCost,
		OutputCost:   &outputCost,
		TotalCost:    &totalCost,
		Model:        model,
	})
}

// streamOpenAIResponse runs one request, sends its text as it arrives, and returns the
// finished response, complete or cut by the token limit.
func (s *LLMService) streamOpenAIResponse(
	ctx context.Context,
	client openai.Client,
	params responses.ResponseNewParams,
	onEvent func(domain.LLMChatEvent) error,
) (*responses.Response, error) {
	stream := client.Responses.NewStreaming(ctx, params)
	defer func() { _ = stream.Close() }()

	// A response can hold several messages, such as a comment before the answer
	lastMessageID := ""
	for stream.Next() {
		switch event := stream.Current().AsAny().(type) {
		case responses.ResponseTextDeltaEvent:
			text := event.Delta
			if lastMessageID != "" && event.ItemID != lastMessageID {
				text = "\n\n" + text
			}
			lastMessageID = event.ItemID
			if err := onEvent(domain.LLMChatEvent{Type: "text", Content: text}); err != nil {
				return nil, fmt.Errorf("failed to send event: %w", err)
			}
		case responses.ResponseRefusalDeltaEvent:
			// The model says why it declines: without it the answer would be empty
			if err := onEvent(domain.LLMChatEvent{Type: "text", Content: event.Delta}); err != nil {
				return nil, fmt.Errorf("failed to send event: %w", err)
			}
		case responses.ResponseCompletedEvent:
			return &event.Response, nil
		case responses.ResponseIncompleteEvent:
			return &event.Response, nil
		case responses.ResponseFailedEvent:
			s.logger.WithField("error", event.Response.Error.Message).Error("Response failed at OpenAI")
			return nil, fmt.Errorf("stream error: %s", event.Response.Error.Message)
		case responses.ResponseErrorEvent:
			s.logger.WithField("error", event.Message).Error("Stream error from OpenAI")
			return nil, fmt.Errorf("stream error: %s", event.Message)
		}
	}

	if err := stream.Err(); err != nil {
		s.logger.WithField("error", err.Error()).Error("Stream error from OpenAI")
		return nil, fmt.Errorf("stream error: %w", err)
	}
	return nil, fmt.Errorf("stream error: OpenAI closed the stream before the end of the response")
}

// runOpenAIServerTool executes a server-side tool, tells the console about it, and
// returns what the model reads: the result, or the error.
func (s *LLMService) runOpenAIServerTool(
	ctx context.Context,
	firecrawlSettings *domain.FirecrawlSettings,
	name string,
	toolInput map[string]interface{},
	onEvent func(domain.LLMChatEvent) error,
) string {
	if err := onEvent(domain.LLMChatEvent{
		Type:      "server_tool_start",
		ToolName:  name,
		ToolInput: toolInput,
	}); err != nil {
		s.logger.WithField("error", err.Error()).Warn("Failed to send server_tool_start event")
	}

	eventError := ""
	result, err := s.toolRegistry.ExecuteTool(ctx, firecrawlSettings, name, toolInput)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"tool_name": name,
			"error":     err.Error(),
		}).Warn("Server-side tool execution failed")
		result = fmt.Sprintf("Error: %s", err.Error())
		eventError = result
	}

	// The console only shows a summary; a scraped page can be very long
	summary := result
	if len(summary) > 500 {
		summary = summary[:500] + "..."
	}
	if err := onEvent(domain.LLMChatEvent{
		Type:     "server_tool_result",
		ToolName: name,
		Content:  summary,
		Error:    eventError,
	}); err != nil {
		s.logger.WithField("error", err.Error()).Warn("Failed to send server_tool_result event")
	}

	return result
}
