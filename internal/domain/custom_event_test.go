package domain

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCustomEvent_Validate(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name    string
		event   CustomEvent
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid custom event with all fields",
			event: CustomEvent{
				ExternalID: "order_12345",
				Email:      "user@example.com",
				EventName:  "orders/fulfilled",
				Properties: map[string]interface{}{
					"total":    99.99,
					"items":    3,
					"currency": "USD",
				},
				OccurredAt: now,
				Source:     "api",
			},
			wantErr: false,
		},
		{
			name: "valid event with dotted notation",
			event: CustomEvent{
				ExternalID: "payment_123",
				Email:      "user@example.com",
				EventName:  "payment.succeeded",
				Properties: map[string]interface{}{"amount": 100},
				OccurredAt: now,
				Source:     "integration",
			},
			wantErr: false,
		},
		{
			name: "valid event with underscore notation",
			event: CustomEvent{
				ExternalID: "trial_123",
				Email:      "user@example.com",
				EventName:  "trial_started",
				Properties: map[string]interface{}{"plan": "pro"},
				OccurredAt: now,
				Source:     "import",
			},
			wantErr: false,
		},
		{
			name: "valid event with nil properties",
			event: CustomEvent{
				ExternalID: "event_123",
				Email:      "user@example.com",
				EventName:  "event.test",
				Properties: nil,
				OccurredAt: now,
				Source:     "api",
			},
			wantErr: false,
		},
		{
			name: "valid event with integration_id",
			event: CustomEvent{
				ExternalID: "webhook_123",
				Email:      "user@example.com",
				EventName:  "customers/create",
				Properties: map[string]interface{}{},
				OccurredAt: now,
				Source:     "integration",
				IntegrationID: func() *string {
					s := "shopify_integration_1"
					return &s
				}(),
			},
			wantErr: false,
		},
		{
			name: "missing external_id",
			event: CustomEvent{
				Email:      "user@example.com",
				EventName:  "test.event",
				Properties: map[string]interface{}{},
				OccurredAt: now,
				Source:     "api",
			},
			wantErr: true,
			errMsg:  "external_id is required",
		},
		{
			name: "missing email",
			event: CustomEvent{
				ExternalID: "event_123",
				EventName:  "test.event",
				Properties: map[string]interface{}{},
				OccurredAt: now,
				Source:     "api",
			},
			wantErr: true,
			errMsg:  "contact_id or email is required",
		},
		{
			name: "missing event_name",
			event: CustomEvent{
				ExternalID: "event_123",
				Email:      "user@example.com",
				Properties: map[string]interface{}{},
				OccurredAt: now,
				Source:     "api",
			},
			wantErr: true,
			errMsg:  "event_name is required",
		},
		{
			name: "event_name too long",
			event: CustomEvent{
				ExternalID: "event_123",
				Email:      "user@example.com",
				EventName:  "a_very_long_event_name_that_exceeds_the_maximum_allowed_length_of_one_hundred_characters_and_should_fail_validation_check",
				Properties: map[string]interface{}{},
				OccurredAt: now,
				Source:     "api",
			},
			wantErr: true,
			errMsg:  "event_name must be 100 characters or less",
		},
		{
			name: "invalid event_name with uppercase",
			event: CustomEvent{
				ExternalID: "event_123",
				Email:      "user@example.com",
				EventName:  "Orders/Fulfilled",
				Properties: map[string]interface{}{},
				OccurredAt: now,
				Source:     "api",
			},
			wantErr: true,
			errMsg:  "event_name must contain only lowercase letters, numbers, underscores, dots, and slashes",
		},
		{
			name: "invalid event_name with spaces",
			event: CustomEvent{
				ExternalID: "event_123",
				Email:      "user@example.com",
				EventName:  "order fulfilled",
				Properties: map[string]interface{}{},
				OccurredAt: now,
				Source:     "api",
			},
			wantErr: true,
			errMsg:  "event_name must contain only lowercase letters, numbers, underscores, dots, and slashes",
		},
		{
			name: "invalid event_name with special characters",
			event: CustomEvent{
				ExternalID: "event_123",
				Email:      "user@example.com",
				EventName:  "order@fulfilled!",
				Properties: map[string]interface{}{},
				OccurredAt: now,
				Source:     "api",
			},
			wantErr: true,
			errMsg:  "event_name must contain only lowercase letters, numbers, underscores, dots, and slashes",
		},
		{
			name: "missing occurred_at",
			event: CustomEvent{
				ExternalID: "event_123",
				Email:      "user@example.com",
				EventName:  "test.event",
				Properties: map[string]interface{}{},
				Source:     "api",
			},
			wantErr: true,
			errMsg:  "occurred_at is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Whether the caller supplied properties is the signal the upsert
			// reads to decide between rewriting the column and leaving it alone,
			// so validation must carry it through rather than fill it in.
			// Compared as nil-ness, not by value: an in-place mutation would make
			// a captured map compare against itself.
			wasProvided := tt.event.Properties != nil

			err := tt.event.Validate()
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				require.NoError(t, err)
				assert.Equal(t, wasProvided, tt.event.Properties != nil)
			}
		})
	}
}

func TestUpsertCustomEventRequest_Validate(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name    string
		req     UpsertCustomEventRequest
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid request with all fields",
			req: UpsertCustomEventRequest{
				WorkspaceID: "workspace_123",
				Email:       "user@example.com",
				EventName:   "orders/fulfilled",
				ExternalID:  "order_12345",
				Properties: map[string]interface{}{
					"total": 99.99,
				},
				OccurredAt: &now,
			},
			wantErr: false,
		},
		{
			name: "valid request with minimal fields",
			req: UpsertCustomEventRequest{
				WorkspaceID: "workspace_123",
				Email:       "user@example.com",
				EventName:   "test.event",
				ExternalID:  "test_123",
			},
			wantErr: false,
		},
		{
			name: "valid request with nil properties",
			req: UpsertCustomEventRequest{
				WorkspaceID: "workspace_123",
				Email:       "user@example.com",
				EventName:   "test.event",
				ExternalID:  "test_123",
				Properties:  nil,
			},
			wantErr: false,
		},
		{
			name: "missing workspace_id",
			req: UpsertCustomEventRequest{
				Email:      "user@example.com",
				EventName:  "test.event",
				ExternalID: "test_123",
			},
			wantErr: true,
			errMsg:  "workspace_id is required",
		},
		{
			name: "missing email",
			req: UpsertCustomEventRequest{
				WorkspaceID: "workspace_123",
				EventName:   "test.event",
				ExternalID:  "test_123",
			},
			wantErr: true,
			errMsg:  "contact_id or email is required",
		},
		{
			name: "missing event_name",
			req: UpsertCustomEventRequest{
				WorkspaceID: "workspace_123",
				Email:       "user@example.com",
				ExternalID:  "test_123",
			},
			wantErr: true,
			errMsg:  "event_name is required",
		},
		{
			name: "missing external_id",
			req: UpsertCustomEventRequest{
				WorkspaceID: "workspace_123",
				Email:       "user@example.com",
				EventName:   "test.event",
			},
			wantErr: true,
			errMsg:  "external_id is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Same contract as CustomEvent.Validate above: a body that said
			// nothing about properties has to still look that way afterwards.
			wasProvided := tt.req.Properties != nil

			err := tt.req.Validate()
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				require.NoError(t, err)
				assert.Equal(t, wasProvided, tt.req.Properties != nil)
			}
		})
	}
}

func TestImportCustomEventsRequest_Validate(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name    string
		req     ImportCustomEventsRequest
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid batch with single event",
			req: ImportCustomEventsRequest{
				WorkspaceID: "workspace_123",
				Events: []*CustomEvent{
					{
						ExternalID: "event_1",
						Email:      "user@example.com",
						EventName:  "test.event",
						Properties: map[string]interface{}{},
						OccurredAt: now,
						Source:     "api",
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid batch with 50 events (max)",
			req: ImportCustomEventsRequest{
				WorkspaceID: "workspace_123",
				Events: func() []*CustomEvent {
					events := make([]*CustomEvent, 50)
					for i := 0; i < 50; i++ {
						events[i] = &CustomEvent{
							ExternalID: "event_" + string(rune(i)),
							Email:      "user@example.com",
							EventName:  "test.event",
							Properties: map[string]interface{}{},
							OccurredAt: now,
							Source:     "api",
						}
					}
					return events
				}(),
			},
			wantErr: false,
		},
		{
			name: "valid batch with multiple events",
			req: ImportCustomEventsRequest{
				WorkspaceID: "workspace_123",
				Events: []*CustomEvent{
					{
						ExternalID: "event_1",
						Email:      "user1@example.com",
						EventName:  "orders/fulfilled",
						Properties: map[string]interface{}{"total": 99.99},
						OccurredAt: now,
						Source:     "api",
					},
					{
						ExternalID: "event_2",
						Email:      "user2@example.com",
						EventName:  "payment.succeeded",
						Properties: map[string]interface{}{"amount": 50.00},
						OccurredAt: now,
						Source:     "integration",
					},
				},
			},
			wantErr: false,
		},
		{
			name: "missing workspace_id",
			req: ImportCustomEventsRequest{
				Events: []*CustomEvent{
					{
						ExternalID: "event_1",
						Email:      "user@example.com",
						EventName:  "test.event",
						Properties: map[string]interface{}{},
						OccurredAt: now,
						Source:     "api",
					},
				},
			},
			wantErr: true,
			errMsg:  "workspace_id is required",
		},
		{
			name: "empty events array",
			req: ImportCustomEventsRequest{
				WorkspaceID: "workspace_123",
				Events:      []*CustomEvent{},
			},
			wantErr: true,
			errMsg:  "events array cannot be empty",
		},
		{
			name: "too many events (51)",
			req: ImportCustomEventsRequest{
				WorkspaceID: "workspace_123",
				Events: func() []*CustomEvent {
					events := make([]*CustomEvent, 51)
					for i := 0; i < 51; i++ {
						events[i] = &CustomEvent{
							ExternalID: "event_" + string(rune(i)),
							Email:      "user@example.com",
							EventName:  "test.event",
							Properties: map[string]interface{}{},
							OccurredAt: now,
							Source:     "api",
						}
					}
					return events
				}(),
			},
			wantErr: true,
			errMsg:  "cannot import more than 50 events at once",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestListCustomEventsRequest_Validate(t *testing.T) {
	eventName := "test.event"

	tests := []struct {
		name    string
		req     ListCustomEventsRequest
		wantErr bool
		errMsg  string
		check   func(*testing.T, ListCustomEventsRequest)
	}{
		{
			name: "valid request with email",
			req: ListCustomEventsRequest{
				WorkspaceID: "workspace_123",
				Email:       "user@example.com",
				Limit:       50,
				Offset:      0,
			},
			wantErr: false,
		},
		{
			name: "valid request with event_name",
			req: ListCustomEventsRequest{
				WorkspaceID: "workspace_123",
				EventName:   &eventName,
				Limit:       50,
				Offset:      0,
			},
			wantErr: false,
		},
		{
			name: "valid request with both email and event_name",
			req: ListCustomEventsRequest{
				WorkspaceID: "workspace_123",
				Email:       "user@example.com",
				EventName:   &eventName,
				Limit:       25,
				Offset:      10,
			},
			wantErr: false,
		},
		{
			name: "defaults limit when zero",
			req: ListCustomEventsRequest{
				WorkspaceID: "workspace_123",
				Email:       "user@example.com",
				Limit:       0,
			},
			wantErr: false,
			check: func(t *testing.T, req ListCustomEventsRequest) {
				assert.Equal(t, 50, req.Limit, "should default to 50")
			},
		},
		{
			name: "caps limit at 100",
			req: ListCustomEventsRequest{
				WorkspaceID: "workspace_123",
				Email:       "user@example.com",
				Limit:       200,
			},
			wantErr: false,
			check: func(t *testing.T, req ListCustomEventsRequest) {
				assert.Equal(t, 100, req.Limit, "should cap at 100")
			},
		},
		{
			name: "resets negative offset to zero",
			req: ListCustomEventsRequest{
				WorkspaceID: "workspace_123",
				Email:       "user@example.com",
				Limit:       50,
				Offset:      -10,
			},
			wantErr: false,
			check: func(t *testing.T, req ListCustomEventsRequest) {
				assert.Equal(t, 0, req.Offset, "should reset negative offset to 0")
			},
		},
		{
			name: "missing workspace_id",
			req: ListCustomEventsRequest{
				Email: "user@example.com",
			},
			wantErr: true,
			errMsg:  "workspace_id is required",
		},
		{
			name: "missing contact_id, email and event_name",
			req: ListCustomEventsRequest{
				WorkspaceID: "workspace_123",
			},
			wantErr: true,
			errMsg:  "either contact_id, email or event_name is required",
		},
		{
			name: "valid request with contact_id, written in its canonical form",
			req: ListCustomEventsRequest{
				WorkspaceID: "workspace_123",
				ContactID:   " 0198C0DE-0000-7000-8000-00000000000A ",
			},
			wantErr: false,
			check: func(t *testing.T, req ListCustomEventsRequest) {
				assert.Equal(t, "0198c0de-0000-7000-8000-00000000000a", req.ContactID)
			},
		},
		{
			name: "contact_id that is not an id",
			req: ListCustomEventsRequest{
				WorkspaceID: "workspace_123",
				ContactID:   "user@example.com",
			},
			wantErr: true,
			errMsg:  "invalid contact_id format",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				require.NoError(t, err)
				if tt.check != nil {
					tt.check(t, tt.req)
				}
			}
		})
	}
}

func TestIsValidEventName(t *testing.T) {
	tests := []struct {
		name      string
		eventName string
		want      bool
	}{
		// Valid formats
		{"webhook slash notation", "orders/fulfilled", true},
		{"dotted notation", "payment.succeeded", true},
		{"underscore notation", "trial_started", true},
		{"mixed notation", "shopify.orders/fulfilled", true},
		{"with numbers", "event123.test456", true},
		{"all lowercase letters", "event", true},
		{"all numbers", "123456", true},
		{"complex valid format", "app_v2.orders/created_2025", true},

		// Invalid formats
		{"uppercase letters", "Orders/Fulfilled", false},
		{"spaces", "order fulfilled", false},
		{"special character @", "order@fulfilled", false},
		{"special character !", "order!fulfilled", false},
		{"special character #", "order#fulfilled", false},
		{"special character $", "order$fulfilled", false},
		{"special character %", "order%fulfilled", false},
		{"special character &", "order&fulfilled", false},
		{"special character *", "order*fulfilled", false},
		{"special character +", "order+fulfilled", false},
		{"special character =", "order=fulfilled", false},
		{"parentheses", "order(fulfilled)", false},
		{"brackets", "order[fulfilled]", false},
		{"braces", "order{fulfilled}", false},
		{"pipe", "order|fulfilled", false},
		{"backslash", "order\\fulfilled", false},
		{"colon", "order:fulfilled", false},
		{"semicolon", "order;fulfilled", false},
		{"question mark", "order?fulfilled", false},
		{"comma", "order,fulfilled", false},
		{"empty string", "", false},
		{"only spaces", "   ", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isValidEventName(tt.eventName)
			assert.Equal(t, tt.want, got, "isValidEventName(%q) = %v, want %v", tt.eventName, got, tt.want)
		})
	}
}

// properties carries the whole state of the external resource, and the upsert
// writes it over the stored row. Coercing an absent key to an empty map here
// destroys the only signal that separates "I am not touching properties" from
// "empty them", before any layer downstream can act on it. The bodies are raw
// JSON because a struct literal cannot leave a key out.
func TestUpsertCustomEventRequest_ValidateKeepsPropertiesAbsenceIntact(t *testing.T) {
	const base = `"workspace_id":"ws1","email":"user@example.com","event_name":"order.completed","external_id":"order_1"`

	t.Run("omitted properties stay nil", func(t *testing.T) {
		var req UpsertCustomEventRequest
		require.NoError(t, json.Unmarshal([]byte(`{`+base+`}`), &req))

		require.NoError(t, req.Validate())
		assert.Nil(t, req.Properties, "an absent properties key must not become an empty map")
	})

	t.Run("explicit empty object still clears", func(t *testing.T) {
		var req UpsertCustomEventRequest
		require.NoError(t, json.Unmarshal([]byte(`{`+base+`,"properties":{}}`), &req))

		require.NoError(t, req.Validate())
		require.NotNil(t, req.Properties, "an explicit {} must stay expressible")
		assert.Empty(t, req.Properties)
	})

	t.Run("explicit null clears nothing", func(t *testing.T) {
		var req UpsertCustomEventRequest
		require.NoError(t, json.Unmarshal([]byte(`{`+base+`,"properties":null}`), &req))

		require.NoError(t, req.Validate())
		assert.Nil(t, req.Properties)
	})
}

// CustomEvent.Validate sits between the request and the repository on both the
// upsert and the import paths, so it has to preserve the same distinction.
func TestCustomEvent_ValidateKeepsPropertiesAbsenceIntact(t *testing.T) {
	t.Run("nil properties stay nil", func(t *testing.T) {
		event := CustomEvent{
			ExternalID: "order_1",
			Email:      "user@example.com",
			EventName:  "order.completed",
			OccurredAt: time.Now(),
		}

		require.NoError(t, event.Validate())
		assert.Nil(t, event.Properties)
	})

	t.Run("empty properties stay empty", func(t *testing.T) {
		event := CustomEvent{
			ExternalID: "order_1",
			Email:      "user@example.com",
			EventName:  "order.completed",
			OccurredAt: time.Now(),
			Properties: map[string]interface{}{},
		}

		require.NoError(t, event.Validate())
		require.NotNil(t, event.Properties)
		assert.Empty(t, event.Properties)
	})
}

// An event and a request to write one designate their contact by its id, by an email or by
// both; the id is checked and written in its canonical form.
func TestCustomEvent_ValidateAcceptsAContactID(t *testing.T) {
	const contactID = "0198c0de-0000-7000-8000-00000000000a"

	t.Run("an event with a contact id and no email", func(t *testing.T) {
		event := CustomEvent{ExternalID: "order_1", ContactID: " 0198C0DE-0000-7000-8000-00000000000A", EventName: "purchase", OccurredAt: time.Now()}
		require.NoError(t, event.Validate())
		assert.Equal(t, contactID, event.ContactID)
		assert.Equal(t, ContactDesignation{ContactID: contactID}, event.Contact())
	})

	t.Run("an event whose contact id is not an id", func(t *testing.T) {
		event := CustomEvent{ExternalID: "order_1", ContactID: "not-an-id", Email: "user@example.com", EventName: "purchase", OccurredAt: time.Now()}
		require.EqualError(t, event.Validate(), "invalid contact_id format")
	})

	t.Run("a request with a contact id and no email", func(t *testing.T) {
		req := UpsertCustomEventRequest{WorkspaceID: "ws", ContactID: "0198C0DE-0000-7000-8000-00000000000A", EventName: "purchase", ExternalID: "order_1"}
		require.NoError(t, req.Validate())
		assert.Equal(t, contactID, req.ContactID)
	})

	t.Run("a request with both keeps both", func(t *testing.T) {
		req := UpsertCustomEventRequest{WorkspaceID: "ws", ContactID: contactID, Email: "user@example.com", EventName: "purchase", ExternalID: "order_1"}
		require.NoError(t, req.Validate())
		assert.Equal(t, contactID, req.ContactID)
		assert.Equal(t, "user@example.com", req.Email)
	})

	t.Run("a request whose contact id is not an id", func(t *testing.T) {
		req := UpsertCustomEventRequest{WorkspaceID: "ws", ContactID: "42", EventName: "purchase", ExternalID: "order_1"}
		require.EqualError(t, req.Validate(), "invalid contact_id format")
	})
}
