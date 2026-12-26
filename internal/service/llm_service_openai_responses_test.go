package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang/mock/gomock"
	openaiopt "github.com/openai/openai-go/v3/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

const (
	responsesReasoningItem = `{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"gAAAA-opaque"}`
	responsesComment       = `{"id":"msg_0","type":"message","role":"assistant","status":"completed","phase":"commentary","content":[{"type":"output_text","text":"Let me read it.","annotations":[]}]}`
	responsesEmailCall     = `{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_email","name":"set_email_subject","arguments":"{\"subject\":\"Hello\"}"}`
	responsesScrapeCall    = `{"id":"fc_2","type":"function_call","status":"completed","call_id":"call_scrape","name":"scrape_url","arguments":"{\"url\":\"https://example.com\"}"}`
)

func responsesText(delta string) string {
	return fmt.Sprintf(`{"type":"response.output_text.delta","delta":%q,"item_id":"msg_1","output_index":0,"content_index":0,"logprobs":[],"sequence_number":1}`, delta)
}

// responsesEnd is the last event of a response: its type, status, details and output items.
func responsesEnd(status, incompleteDetails string, items ...string) string {
	return fmt.Sprintf(`{"type":"response.%s","sequence_number":9,"response":{"id":"resp_1","object":"response","status":%q,"incomplete_details":%s,"output":[%s],"usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120}}}`,
		status, status, incompleteDetails, strings.Join(items, ","))
}

type fakeOpenAIServer struct {
	url      string
	requests []map[string]any
}

// fakeOpenAI stands for api.openai.com: it answers each request to /responses with the
// next list of events, and refuses what the real API refuses, namely tools on Chat
// Completions and a function call that comes back without its output.
func fakeOpenAI(t *testing.T, rounds ...[]string) *fakeOpenAIServer {
	t.Helper()
	fake := &fakeOpenAIServer{}
	refuse := func(w http.ResponseWriter, message string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"error":{"message":%q,"type":"invalid_request_error"}}`, message)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			refuse(w, "Function tools are not supported with this model in "+r.URL.Path)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			refuse(w, err.Error())
			return
		}
		answered := map[any]bool{}
		input, _ := body["input"].([]any)
		for _, item := range input {
			if m := item.(map[string]any); m["type"] == "function_call_output" {
				answered[m["call_id"]] = true
			}
		}
		for _, item := range input {
			if m := item.(map[string]any); m["type"] == "function_call" && !answered[m["call_id"]] {
				refuse(w, fmt.Sprintf("No tool output found for function call %v.", m["call_id"]))
				return
			}
		}
		if len(fake.requests) >= len(rounds) {
			refuse(w, "unexpected request")
			return
		}
		events := rounds[len(fake.requests)]
		fake.requests = append(fake.requests, body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range events {
			var head struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal([]byte(event), &head)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", head.Type, event)
		}
	}))
	t.Cleanup(srv.Close)
	fake.url = srv.URL
	// A value set on the machine that runs the tests would choose Chat Completions
	t.Setenv("OPENAI_BASE_URL", "")
	return fake
}

// chatOpenAI runs one chat through an OpenAI integration without a base URL.
func chatOpenAI(t *testing.T, fake *fakeOpenAIServer, settings domain.OpenAISettings, firecrawl *domain.FirecrawlSettings, req domain.LLMChatRequest) ([]domain.LLMChatEvent, error) {
	t.Helper()
	service, mockAuthService, mockWorkspaceRepo := setupLLMServiceTest(t)
	service.openAIOptions = []openaiopt.RequestOption{openaiopt.WithBaseURL(fake.url)}
	settings.APIKey = "test-key"
	integrations := []domain.Integration{{
		ID:          "llm-integration",
		Type:        domain.IntegrationTypeLLM,
		LLMProvider: &domain.LLMProvider{Kind: domain.LLMProviderKindOpenAI, OpenAI: &settings},
	}}
	if firecrawl != nil {
		integrations = append(integrations, domain.Integration{
			ID: "firecrawl", Type: domain.IntegrationTypeFirecrawl, FirecrawlSettings: firecrawl,
		})
	}
	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "workspace123").
		Return(&domain.Workspace{ID: "workspace123", Integrations: integrations}, nil).AnyTimes()

	req.WorkspaceID, req.IntegrationID = "workspace123", "llm-integration"
	var events []domain.LLMChatEvent
	err := service.StreamChat(setupLLMContextWithAuth(mockAuthService, "workspace123", true, true), &req, func(e domain.LLMChatEvent) error {
		events = append(events, e)
		return nil
	})
	return events, err
}

func eventsOfType(events []domain.LLMChatEvent, kind string) []domain.LLMChatEvent {
	var out []domain.LLMChatEvent
	for _, e := range events {
		if e.Type == kind {
			out = append(out, e)
		}
	}
	return out
}

var subjectTool = domain.LLMTool{
	Name:        "set_email_subject",
	Description: "Sets the subject",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"subject":{"type":"string"},"preview":{"type":"string"}},"required":["subject"]}`),
}

func TestIsOpenAIEndpoint(t *testing.T) {
	for baseURL, want := range map[string]bool{
		"":                                            true,
		"https://api.openai.com/v1":                   true,
		"https://API.OpenAI.com/v1/":                  true,
		"https://eu.api.openai.com/v1":                true,
		"https://openrouter.ai/api/v1":                false,
		"http://localhost:11434/v1":                   false,
		"https://name.openai.azure.com/v1":            false,
		"https://api.openai.com.example.org/v1":       false,
		"https://notapi.openai.com/v1":                false,
		"https://proxy.example.org/api.openai.com/v1": false,
		"://broken":                                   false,
	} {
		assert.Equal(t, want, isOpenAIEndpoint(baseURL), baseURL)
	}
}

func TestLLMService_StreamChat_OpenAIResponses_ToolsReachTheConsole(t *testing.T) {
	fake := fakeOpenAI(t, []string{
		responsesText("Here is "), responsesText("your email."),
		responsesEnd("completed", "null", responsesReasoningItem, responsesEmailCall),
	})

	events, err := chatOpenAI(t, fake, domain.OpenAISettings{}, nil, domain.LLMChatRequest{
		SystemPrompt: "You design emails",
		Messages: []domain.LLMMessage{
			{Role: "user", Content: "Hi"}, {Role: "assistant", Content: "Hello"}, {Role: "user", Content: "Write an email"},
		},
		Tools: []domain.LLMTool{subjectTool},
	})
	require.NoError(t, err)

	text := ""
	for _, e := range eventsOfType(events, "text") {
		text += e.Content
	}
	assert.Equal(t, "Here is your email.", text)

	calls := eventsOfType(events, "tool_use")
	require.Len(t, calls, 1)
	assert.Equal(t, "set_email_subject", calls[0].ToolName)
	assert.Equal(t, map[string]interface{}{"subject": "Hello"}, calls[0].ToolInput)

	done := events[len(events)-1]
	assert.Equal(t, "done", done.Type)
	assert.False(t, done.Truncated)
	assert.Equal(t, "gpt-6.2-sol", done.Model)
	assert.EqualValues(t, 100, *done.InputTokens)
	assert.EqualValues(t, 20, *done.OutputTokens)

	require.Len(t, fake.requests, 1, "a tool of the console needs no second request")
	body := (fake.requests)[0]
	assert.Equal(t, "gpt-6.2-sol", body["model"])
	assert.Equal(t, false, body["store"], "OpenAI must not keep the conversation")
	assert.EqualValues(t, defaultMaxTokens, body["max_output_tokens"])
	assert.NotContains(t, body, "reasoning", "models without reasoning refuse the parameter")
	assert.NotContains(t, body, "instructions")

	input := body["input"].([]any)
	require.Len(t, input, 4)
	for i, want := range [][2]string{
		{"developer", "You design emails"}, {"user", "Hi"}, {"assistant", "Hello"}, {"user", "Write an email"},
	} {
		message := input[i].(map[string]any)
		assert.Equal(t, want[0], message["role"])
		assert.Equal(t, want[1], message["content"])
	}

	tool := body["tools"].([]any)[0].(map[string]any)
	assert.Equal(t, "function", tool["type"])
	assert.Equal(t, "set_email_subject", tool["name"])
	assert.Equal(t, "Sets the subject", tool["description"])
	assert.Equal(t, false, tool["strict"], "strict mode would make the optional properties required")
	assert.Equal(t, []any{"subject"}, tool["parameters"].(map[string]any)["required"])
}

func TestLLMService_StreamChat_OpenAIResponses_SettingsAreSent(t *testing.T) {
	fake := fakeOpenAI(t, []string{responsesText("ok"), responsesEnd("completed", "null")})

	_, err := chatOpenAI(t, fake, domain.OpenAISettings{Model: "gpt-6.3-astra", ReasoningEffort: "low"}, nil, domain.LLMChatRequest{
		MaxTokens: 1234, Messages: []domain.LLMMessage{{Role: "user", Content: "Hi"}},
	})
	require.NoError(t, err)
	body := (fake.requests)[0]
	assert.Equal(t, "gpt-6.3-astra", body["model"])
	assert.EqualValues(t, 1234, body["max_output_tokens"])
	assert.Equal(t, map[string]any{"effort": "low"}, body["reasoning"])
}

// A round can call a tool of the server and one of the console: the request that follows
// repeats the model's items as received and gives an output for both calls.
func TestLLMService_StreamChat_OpenAIResponses_ServerToolContinuesTheConversation(t *testing.T) {
	firecrawl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"success":true,"data":{"markdown":"# Example page"}}`)
	}))
	defer firecrawl.Close()

	fake := fakeOpenAI(t,
		[]string{responsesEnd("completed", "null", responsesReasoningItem, responsesComment, responsesScrapeCall, responsesEmailCall)},
		[]string{responsesText("Done."), responsesEnd("completed", "null")},
	)
	events, err := chatOpenAI(t, fake, domain.OpenAISettings{}, &domain.FirecrawlSettings{APIKey: "fc-key", BaseURL: firecrawl.URL}, domain.LLMChatRequest{
		Messages: []domain.LLMMessage{{Role: "user", Content: "Read example.com and write an email"}},
		Tools:    []domain.LLMTool{subjectTool},
	})
	require.NoError(t, err)
	require.Len(t, fake.requests, 2)

	input := (fake.requests)[1]["input"].([]any)
	require.Len(t, input, 7)
	assert.Equal(t, "commentary", input[2].(map[string]any)["phase"], "the model's messages go back as received")
	assert.Equal(t, map[string]any{"id": "rs_1", "type": "reasoning", "summary": []any{}, "encrypted_content": "gAAAA-opaque"}, input[1])
	assert.Equal(t, "call_scrape", input[3].(map[string]any)["call_id"])
	assert.Equal(t, "call_email", input[4].(map[string]any)["call_id"])
	assert.Equal(t, "call_scrape", input[5].(map[string]any)["call_id"])
	assert.Contains(t, input[5].(map[string]any)["output"], "# Example page")
	assert.Equal(t, "call_email", input[6].(map[string]any)["call_id"])
	assert.Contains(t, input[6].(map[string]any)["output"], "do not guess", "the console has not run its tool yet")

	assert.Len(t, eventsOfType(events, "server_tool_start"), 1)
	results := eventsOfType(events, "server_tool_result")
	require.Len(t, results, 1)
	assert.Empty(t, results[0].Error)
	assert.Len(t, eventsOfType(events, "tool_use"), 1)

	done := events[len(events)-1]
	assert.EqualValues(t, 200, *done.InputTokens, "the usage of both requests counts")
	assert.EqualValues(t, 40, *done.OutputTokens)
}

func TestLLMService_StreamChat_OpenAIResponses_ServerToolErrorGoesToTheModel(t *testing.T) {
	callWithoutURL := `{"id":"fc_2","type":"function_call","status":"completed","call_id":"call_scrape","name":"scrape_url","arguments":"{}"}`
	fake := fakeOpenAI(t,
		[]string{responsesEnd("completed", "null", callWithoutURL)},
		[]string{responsesText("I could not read it."), responsesEnd("completed", "null")},
	)
	events, err := chatOpenAI(t, fake, domain.OpenAISettings{}, &domain.FirecrawlSettings{APIKey: "fc-key"}, domain.LLMChatRequest{
		Messages: []domain.LLMMessage{{Role: "user", Content: "Read example.com"}},
	})
	require.NoError(t, err)
	input := (fake.requests)[1]["input"].([]any)
	output := input[len(input)-1].(map[string]any)["output"]
	assert.Contains(t, output, "Error: ")
	assert.Equal(t, output, eventsOfType(events, "server_tool_result")[0].Error)
}

// A model that never stops calling server tools is cut, and the chat still ends normally.
func TestLLMService_StreamChat_OpenAIResponses_ServerToolRoundsAreBounded(t *testing.T) {
	firecrawl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"success":true,"data":{"markdown":"x"}}`)
	}))
	defer firecrawl.Close()
	rounds := make([][]string, maxOpenAIToolRounds+5)
	for i := range rounds {
		rounds[i] = []string{responsesEnd("completed", "null", responsesScrapeCall)}
	}
	fake := fakeOpenAI(t, rounds...)
	events, err := chatOpenAI(t, fake, domain.OpenAISettings{}, &domain.FirecrawlSettings{APIKey: "fc-key", BaseURL: firecrawl.URL}, domain.LLMChatRequest{
		Messages: []domain.LLMMessage{{Role: "user", Content: "Loop"}},
	})
	require.NoError(t, err)
	assert.Len(t, fake.requests, 11)
	assert.Len(t, eventsOfType(events, "server_tool_start"), 10)
	assert.NotContains(t, fake.requests[9], "tool_choice")
	assert.Equal(t, "none", fake.requests[10]["tool_choice"], "the last request must bring a written answer")
	assert.Equal(t, "done", events[len(events)-1].Type)
}

func TestLLMService_StreamChat_OpenAIResponses_Endings(t *testing.T) {
	cutCall := `{"id":"fc_1","type":"function_call","status":"incomplete","call_id":"call_email","name":"set_email_subject","arguments":"{\"subj"}`
	for name, tc := range map[string]struct {
		events    []string
		wantErr   string
		wantText  string
		truncated bool
	}{
		"cut by the token limit": {
			events:   []string{responsesText("partial"), responsesEnd("incomplete", `{"reason":"max_output_tokens"}`, cutCall)},
			wantText: "partial", truncated: true,
		},
		"cut by the content filter": {
			events:   []string{responsesText("partial"), responsesEnd("incomplete", `{"reason":"content_filter"}`, responsesEmailCall)},
			wantText: "partial", wantErr: "content_filter",
		},
		"several messages": {
			events: []string{
				responsesText("Let me check."), strings.Replace(responsesText("It is "), "msg_1", "msg_2", 1),
				strings.Replace(responsesText("ready."), "msg_1", "msg_2", 1), responsesEnd("completed", "null"),
			},
			wantText: "Let me check.\n\nIt is ready.",
		},
		"arguments that are not JSON": {
			events:   []string{responsesText("ok"), responsesEnd("completed", "null", strings.Replace(cutCall, "incomplete", "completed", 1))},
			wantText: "ok",
		},
		"refused": {
			events: []string{
				`{"type":"response.refusal.delta","delta":"I can't help with that.","item_id":"msg_1","output_index":0,"content_index":0,"sequence_number":1}`,
				responsesEnd("completed", "null"),
			},
			wantText: "I can't help with that.",
		},
		"failed": {
			events:  []string{`{"type":"response.failed","sequence_number":2,"response":{"id":"resp_1","status":"failed","error":{"code":"server_error","message":"The model crashed"},"output":[]}}`},
			wantErr: "The model crashed",
		},
		"error event": {
			events:  []string{`{"type":"error","code":"rate_limit_exceeded","message":"Slow down","param":null,"sequence_number":1}`},
			wantErr: "Slow down",
		},
		"closed too early": {
			events:   []string{responsesText("par")},
			wantText: "par", wantErr: "before the end of the response",
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake := fakeOpenAI(t, tc.events)
			events, err := chatOpenAI(t, fake, domain.OpenAISettings{}, nil, domain.LLMChatRequest{
				Messages: []domain.LLMMessage{{Role: "user", Content: "Hi"}}, Tools: []domain.LLMTool{subjectTool},
			})
			text := ""
			for _, e := range eventsOfType(events, "text") {
				text += e.Content
			}
			assert.Equal(t, tc.wantText, text)
			assert.Empty(t, eventsOfType(events, "tool_use"))
			done := eventsOfType(events, "done")
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Empty(t, done)
				return
			}
			require.NoError(t, err)
			require.Len(t, done, 1)
			assert.Equal(t, tc.truncated, done[0].Truncated)
		})
	}
}

func TestLLMService_StreamChat_OpenAIResponses_RequestRefused(t *testing.T) {
	fake := fakeOpenAI(t) // answers 400 to every request
	_, err := chatOpenAI(t, fake, domain.OpenAISettings{}, nil, domain.LLMChatRequest{
		Messages: []domain.LLMMessage{{Role: "user", Content: "Hi"}},
	})
	require.ErrorContains(t, err, "unexpected request")
}

func TestLLMService_StreamChat_OpenAIResponses_InvalidToolSchema(t *testing.T) {
	fake := fakeOpenAI(t)
	_, err := chatOpenAI(t, fake, domain.OpenAISettings{}, nil, domain.LLMChatRequest{
		Messages: []domain.LLMMessage{{Role: "user", Content: "Hi"}},
		Tools:    []domain.LLMTool{{Name: "broken", InputSchema: json.RawMessage(`[`)}},
	})
	require.ErrorContains(t, err, "failed to parse tool input schema")
	assert.Empty(t, fake.requests)
}

// The browser can close the page at any moment: the chat stops at the first event it
// cannot deliver.
func TestLLMService_StreamChat_OpenAIResponses_ClientGone(t *testing.T) {
	for name, event := range map[string]string{
		"text": responsesText("Hi"),
		"tool": responsesEnd("completed", "null", responsesEmailCall),
	} {
		t.Run(name, func(t *testing.T) {
			fake := fakeOpenAI(t, []string{event})
			service, mockAuthService, mockWorkspaceRepo := setupLLMServiceTest(t)
			service.openAIOptions = []openaiopt.RequestOption{openaiopt.WithBaseURL(fake.url)}
			mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "workspace123").Return(&domain.Workspace{
				ID: "workspace123",
				Integrations: []domain.Integration{{
					ID: "llm-integration", Type: domain.IntegrationTypeLLM,
					LLMProvider: &domain.LLMProvider{Kind: domain.LLMProviderKindOpenAI, OpenAI: &domain.OpenAISettings{APIKey: "test-key"}},
				}},
			}, nil).AnyTimes()
			gone := errors.New("client gone")
			err := service.StreamChat(setupLLMContextWithAuth(mockAuthService, "workspace123", true, true), &domain.LLMChatRequest{
				WorkspaceID: "workspace123", IntegrationID: "llm-integration",
				Messages: []domain.LLMMessage{{Role: "user", Content: "Hi"}},
			}, func(domain.LLMChatEvent) error { return gone })
			require.ErrorIs(t, err, gone)
		})
	}
}

// OPENAI_BASE_URL, which the SDK reads, can point an instance at a proxy that only knows
// Chat Completions.
func TestLLMService_StreamChat_OpenAI_EnvironmentBaseURLKeepsChatCompletions(t *testing.T) {
	srv := sseChatServer(t, `{"id":"1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"from the proxy"},"finish_reason":"stop"}]}`)
	defer srv.Close()
	t.Setenv("OPENAI_BASE_URL", srv.URL)

	events, err := chatOpenAI(t, &fakeOpenAIServer{url: srv.URL}, domain.OpenAISettings{}, nil, domain.LLMChatRequest{
		Messages: []domain.LLMMessage{{Role: "user", Content: "Hi"}},
	})
	require.NoError(t, err)
	text := eventsOfType(events, "text")
	require.Len(t, text, 1)
	assert.Equal(t, "from the proxy", text[0].Content)
}

// The token limit can cut a response after complete calls: the console gets its own, whose
// result the user asked for, and nothing else runs.
func TestLLMService_StreamChat_OpenAIResponses_CutResponseIsNotContinued(t *testing.T) {
	cutCall := `{"id":"fc_3","type":"function_call","status":"incomplete","call_id":"call_cut","name":"set_email_subject","arguments":"{}"}`
	fake := fakeOpenAI(t, []string{
		responsesEnd("incomplete", `{"reason":"max_output_tokens"}`, responsesEmailCall, responsesScrapeCall, cutCall),
	})
	events, err := chatOpenAI(t, fake, domain.OpenAISettings{}, &domain.FirecrawlSettings{APIKey: "fc-key", BaseURL: "http://127.0.0.1:1"}, domain.LLMChatRequest{
		Messages: []domain.LLMMessage{{Role: "user", Content: "Write an email"}}, Tools: []domain.LLMTool{subjectTool},
	})
	require.NoError(t, err)
	assert.Len(t, fake.requests, 1)
	assert.Empty(t, eventsOfType(events, "server_tool_start"))
	assert.Len(t, eventsOfType(events, "tool_use"), 1)
	assert.True(t, events[len(events)-1].Truncated)
}

// A base URL typed in the integration wins over the environment.
func TestLLMService_StreamChat_OpenAIResponses_ExplicitOpenAIBaseURL(t *testing.T) {
	fake := fakeOpenAI(t, []string{responsesText("ok"), responsesEnd("completed", "null")})
	t.Setenv("OPENAI_BASE_URL", "http://proxy.example.org/v1")
	_, err := chatOpenAI(t, fake, domain.OpenAISettings{BaseURL: "https://api.openai.com/v1"}, nil, domain.LLMChatRequest{
		Messages: []domain.LLMMessage{{Role: "user", Content: "Hi"}},
	})
	require.NoError(t, err)
	assert.Len(t, fake.requests, 1)
}
