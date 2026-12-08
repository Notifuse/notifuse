package mcp

import (
	"encoding/base64"
	"net/http"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

const testContactID = "0190d5a4-1c2b-4000-8000-0000000000a1"

// janeWithID is the sample contact as the database returns it: with its id.
func janeWithID() *domain.Contact {
	contact := sampleContact()
	contact.ID = testContactID
	return contact
}

func validTimelineInnerCursor() string {
	return base64.StdEncoding.EncodeToString([]byte("2026-11-20T10:00:00Z|" + timelineEntryID))
}

func identityConflict() error {
	return &domain.ErrContactIdentityConflict{
		Lookup:        domain.ContactUpsertLookup{ID: testContactID, ByID: testContactID, Email: "bob@example.com"},
		RenameRefused: true,
	}
}

// The tools that act on one contact take contact_id beside email, and describe both.
func TestContactIDArgument_Definitions(t *testing.T) {
	for _, name := range []string{"get_contact", "get_contact_timeline", "delete_contact", "set_contact_list_status", "remove_contact_from_list", "get_automation_journey"} {
		properties := catalogueTool(t, name).InputSchema["properties"].(map[string]any)
		require.Contains(t, properties, "contact_id", name)
		require.Contains(t, properties, "email", name)
		assert.Equal(t, "string", properties["contact_id"].(map[string]any)["type"], name)
		assert.NotEmpty(t, properties["contact_id"].(map[string]any)["description"], name)
	}
	upsert := catalogueTool(t, "upsert_contact").InputSchema["properties"].(map[string]any)
	assert.Contains(t, upsert, "id")
	assert.NotContains(t, upsert, "contact_id")
	// Subscribing by id could change the address of the contact it designates: left to upsert_contact.
	assert.NotContains(t, catalogueTool(t, "subscribe_contact_to_list").InputSchema["properties"].(map[string]any), "contact_id")
	assert.Contains(t, catalogueTool(t, "search_messages").InputSchema["properties"].(map[string]any), "contact_id")
}

func TestContactArgument(t *testing.T) {
	for name, tc := range map[string]struct {
		args map[string]any
		want domain.ContactDesignation
	}{
		"the email alone":      {map[string]any{"email": " Jane@Example.com "}, domain.ContactDesignation{Email: "jane@example.com"}},
		"the id alone":         {map[string]any{"contact_id": " 0190D5A4-1C2B-4000-8000-0000000000A1 "}, domain.ContactDesignation{ContactID: testContactID}},
		"the id, blank email":  {map[string]any{"contact_id": testContactID, "email": "  "}, domain.ContactDesignation{ContactID: testContactID}},
		"the id and the email": {map[string]any{"contact_id": testContactID, "email": "jane@example.com"}, domain.ContactDesignation{ContactID: testContactID, Email: "jane@example.com"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, toolErr := contactArgument(tc.args)
			require.Nil(t, toolErr)
			assert.Equal(t, tc.want, got)
		})
	}
	for name, args := range map[string]map[string]any{
		"neither":                   {},
		"an id that is not one":     {"contact_id": "jane@example.com"},
		"an id with a bad email":    {"contact_id": testContactID, "email": "nobody"},
		"a bad email":               {"email": "nobody"},
		"an id of the wrong length": {"contact_id": "0190d5a41c2b400080000000000000a1"},
	} {
		t.Run(name, func(t *testing.T) {
			_, toolErr := contactArgument(args)
			require.NotNil(t, toolErr)
			assert.Equal(t, CodeValidation, toolErr.Code)
		})
	}
}

func TestGetContact_ByContactID(t *testing.T) {
	f := newFixture(t)
	f.reachable(contactsRead())
	f.contacts.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(janeWithID(), nil)

	var out struct {
		Contact struct {
			ID    string `json:"id"`
			Email string `json:"email"`
		} `json:"contact"`
	}
	f.callTool("get_contact", map[string]any{"workspace_id": testWorkspaceID, "contact_id": "0190D5A4-1C2B-4000-8000-0000000000A1"}).decode(t, &out)
	assert.Equal(t, testContactID, out.Contact.ID)
	assert.Equal(t, "jane@example.com", out.Contact.Email)

	f.contacts.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(nil, domain.ErrContactNotFound)
	toolErr := f.callTool("get_contact", map[string]any{"workspace_id": testWorkspaceID, "contact_id": testContactID}).errorOf(t)
	assert.Equal(t, ToolError{Code: CodeNotFound, Message: "contact not found"}, toolErr)

	for name, args := range map[string]map[string]any{
		"an id and an email":       {"contact_id": testContactID, "email": "jane@example.com"},
		"an id and an external id": {"contact_id": testContactID, "external_id": "u_123"},
		"an id that is not one":    {"contact_id": "u_123"},
	} {
		t.Run(name, func(t *testing.T) {
			args["workspace_id"] = testWorkspaceID
			assert.Equal(t, CodeValidation, f.callTool("get_contact", args).errorOf(t).Code)
		})
	}
}

func TestSearchContacts_ReturnsTheContactID(t *testing.T) {
	f := newFixture(t)
	f.reachable(contactsRead())
	f.contacts.EXPECT().GetContacts(gomock.Any(), gomock.Any()).Return(&domain.GetContactsResponse{Contacts: []*domain.Contact{janeWithID()}}, nil)

	var out struct {
		Contacts []struct {
			ID string `json:"id"`
		} `json:"contacts"`
	}
	f.callTool("search_contacts", map[string]any{"workspace_id": testWorkspaceID}).decode(t, &out)
	require.Len(t, out.Contacts, 1)
	assert.Equal(t, testContactID, out.Contacts[0].ID)
}

// With an id, upsert_contact needs no email, and the email it gives is the contact's new
// address.
func TestUpsertContact_ByIDOrExternalID(t *testing.T) {
	t.Run("the id alone updates the contact, and the audit row names it", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		audit := f.captureAudit()
		f.contacts.EXPECT().UpsertContact(gomock.Any(), testWorkspaceID, gomock.Any()).DoAndReturn(
			func(_ any, _ string, contact *domain.Contact, _ ...domain.ContactUpsertOption) domain.UpsertContactOperation {
				assert.Equal(t, testContactID, contact.ID)
				assert.Empty(t, contact.Email)
				assert.Equal(t, "Jane", contact.FirstName.String)
				return domain.UpsertContactOperation{ContactID: testContactID, Email: "jane@example.com", Action: domain.UpsertContactOperationUpdate, Contact: janeWithID()}
			})

		var out struct {
			Action  string `json:"action"`
			Contact struct {
				ID string `json:"id"`
			} `json:"contact"`
		}
		f.callTool("upsert_contact", map[string]any{"workspace_id": testWorkspaceID, "id": "0190D5A4-1C2B-4000-8000-0000000000A1", "first_name": "Jane"}).decode(t, &out)
		assert.Equal(t, "update", out.Action)
		assert.Equal(t, testContactID, out.Contact.ID)

		row := audit.last(t)
		assert.Equal(t, domain.AuditTargetContact, row.TargetType)
		assert.Equal(t, "jane@example.com", row.TargetID, "the address the contact holds, as a snapshot")
		assert.Equal(t, testContactID, row.Metadata[domain.AuditContactIDKey])
		assert.NotContains(t, row.Metadata, "email", "the call gave none")
	})

	t.Run("the id and an email change the contact's address", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		audit := f.captureAudit()
		f.contacts.EXPECT().UpsertContact(gomock.Any(), testWorkspaceID, gomock.Any()).DoAndReturn(
			func(_ any, _ string, contact *domain.Contact, _ ...domain.ContactUpsertOption) domain.UpsertContactOperation {
				assert.Equal(t, testContactID, contact.ID)
				assert.Equal(t, "new@example.com", contact.Email)
				return domain.UpsertContactOperation{ContactID: testContactID, Email: "new@example.com", Action: domain.UpsertContactOperationUpdate}
			})
		require.False(t, f.callTool("upsert_contact", map[string]any{"workspace_id": testWorkspaceID, "id": testContactID, "email": " New@Example.com "}).IsError)
		row := audit.last(t)
		assert.Equal(t, "new@example.com", row.TargetID)
		assert.Equal(t, testContactID, row.Metadata[domain.AuditContactIDKey])
	})

	t.Run("an external id alone designates the contact that has it", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		f.captureAudit()
		f.contacts.EXPECT().UpsertContact(gomock.Any(), testWorkspaceID, gomock.Any()).DoAndReturn(
			func(_ any, _ string, contact *domain.Contact, _ ...domain.ContactUpsertOption) domain.UpsertContactOperation {
				assert.Empty(t, contact.ID)
				assert.Empty(t, contact.Email)
				assert.Equal(t, "u_123", contact.ExternalID.String)
				return domain.UpsertContactOperation{ContactID: testContactID, Email: "jane@example.com", Action: domain.UpsertContactOperationUpdate}
			})
		require.False(t, f.callTool("upsert_contact", map[string]any{"workspace_id": testWorkspaceID, "external_id": "u_123", "language": "fr"}).IsError)
	})

	t.Run("identifiers of two contacts answer a conflict", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		audit := f.captureAudit()
		f.contacts.EXPECT().UpsertContact(gomock.Any(), testWorkspaceID, gomock.Any()).Return(domain.UpsertContactOperation{
			Action: domain.UpsertContactOperationError, Error: "conflict", Err: identityConflict(),
		})
		toolErr := f.callTool("upsert_contact", map[string]any{"workspace_id": testWorkspaceID, "id": testContactID, "email": "bob@example.com"}).errorOf(t)
		assert.Equal(t, CodeConflict, toolErr.Code)
		assert.Equal(t, http.StatusConflict, audit.last(t).StatusCode)
	})

	t.Run("an id nobody has, without an email, creates nothing", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		f.captureAudit()
		f.contacts.EXPECT().UpsertContact(gomock.Any(), testWorkspaceID, gomock.Any()).Return(domain.UpsertContactOperation{
			Action: domain.UpsertContactOperationError, Error: "email is required", Err: domain.ErrContactEmailRequired,
		})
		toolErr := f.callTool("upsert_contact", map[string]any{"workspace_id": testWorkspaceID, "external_id": "u_999"}).errorOf(t)
		assert.Equal(t, CodeValidation, toolErr.Code)
	})

	t.Run("refused before the service", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		f.captureAudit()
		for name, args := range map[string]map[string]any{
			"no identifier":         {"first_name": "Jane"},
			"an id that is not one": {"id": "u_123"},
			"an id and a bad email": {"id": testContactID, "email": "nobody"},
			"an empty external id":  {"external_id": ""},
		} {
			t.Run(name, func(t *testing.T) {
				args["workspace_id"] = testWorkspaceID
				assert.Equal(t, CodeValidation, f.callTool("upsert_contact", args).errorOf(t).Code)
			})
		}
	})
}

func TestDeleteContact_ByContactID(t *testing.T) {
	t.Run("the contact is read and deleted by its id, and the audit row keeps its address", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		audit := f.captureAudit()
		f.contactRows.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(janeWithID(), nil)
		f.contacts.EXPECT().DeleteContact(gomock.Any(), testWorkspaceID, domain.ContactDesignation{ContactID: testContactID}, domain.DeleteContactOptions{}).Return(nil)

		result := f.callTool("delete_contact", map[string]any{"workspace_id": testWorkspaceID, "contact_id": "0190D5A4-1C2B-4000-8000-0000000000A1"})
		require.False(t, result.IsError, string(result.StructuredContent))
		assert.JSONEq(t, `{"workspace":{"id":"ws1","name":"Acme"},"deleted":true,"contact_id":"`+testContactID+`","email":"jane@example.com"}`, string(result.StructuredContent))
		row := audit.last(t)
		assert.Equal(t, domain.AuditTargetContact, row.TargetType)
		assert.Equal(t, "jane@example.com", row.TargetID)
		assert.Equal(t, testContactID, row.Metadata[domain.AuditContactIDKey])
	})

	t.Run("an id nobody has is not found, and nothing is deleted", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		audit := f.captureAudit()
		f.contactRows.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(nil, domain.ErrContactNotFound)

		toolErr := f.callTool("delete_contact", map[string]any{"workspace_id": testWorkspaceID, "contact_id": testContactID}).errorOf(t)
		assert.Equal(t, ToolError{Code: CodeNotFound, Message: "contact not found"}, toolErr)
		row := audit.last(t)
		assert.Equal(t, http.StatusNotFound, row.StatusCode)
		assert.Equal(t, testContactID, row.Metadata[domain.AuditContactIDKey])
	})

	t.Run("an id and the address of another contact are a conflict", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		f.captureAudit()
		f.contactRows.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(janeWithID(), nil)
		f.contacts.EXPECT().DeleteContact(gomock.Any(), testWorkspaceID, domain.ContactDesignation{ContactID: testContactID, Email: "bob@example.com"}, domain.DeleteContactOptions{}).
			Return(identityConflict())

		toolErr := f.callTool("delete_contact", map[string]any{"workspace_id": testWorkspaceID, "contact_id": testContactID, "email": "bob@example.com"}).errorOf(t)
		assert.Equal(t, CodeConflict, toolErr.Code)
	})

	t.Run("neither an id nor an email", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		f.captureAudit()
		assert.Equal(t, CodeValidation, f.callTool("delete_contact", map[string]any{"workspace_id": testWorkspaceID}).errorOf(t).Code)
	})
}

func TestGetContactTimeline_ByContactID(t *testing.T) {
	t.Run("the timeline of the contact the id designates", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsRead())
		f.contacts.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(janeWithID(), nil)
		f.timeline.EXPECT().List(gomock.Any(), testWorkspaceID, domain.ContactDesignation{ContactID: testContactID}, 20, nil, nil).
			Return([]*domain.ContactTimelineEntry{messageEntry()}, strPtr(validTimelineInnerCursor()), nil)

		var out struct {
			ContactID  string `json:"contact_id"`
			Email      string `json:"email"`
			NextCursor string `json:"next_cursor"`
		}
		f.callTool("get_contact_timeline", map[string]any{"workspace_id": testWorkspaceID, "contact_id": "0190D5A4-1C2B-4000-8000-0000000000A1"}).decode(t, &out)
		assert.Equal(t, testContactID, out.ContactID)
		assert.Equal(t, "jane@example.com", out.Email)
		require.NotEmpty(t, out.NextCursor)

		// The cursor is bound to the contact as the call designated it.
		toolErr := f.callTool("get_contact_timeline", map[string]any{"workspace_id": testWorkspaceID, "email": "jane@example.com", "cursor": out.NextCursor}).errorOf(t)
		assert.Equal(t, CodeValidation, toolErr.Code)
	})

	t.Run("an id nobody has is not found", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsRead())
		f.contacts.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(nil, domain.ErrContactNotFound)
		toolErr := f.callTool("get_contact_timeline", map[string]any{"workspace_id": testWorkspaceID, "contact_id": testContactID}).errorOf(t)
		assert.Equal(t, ToolError{Code: CodeNotFound, Message: "contact not found"}, toolErr)
	})

	t.Run("an id and the address of another contact are a conflict", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsRead())
		f.contacts.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(janeWithID(), nil)
		f.timeline.EXPECT().List(gomock.Any(), testWorkspaceID, domain.ContactDesignation{ContactID: testContactID, Email: "bob@example.com"}, 20, nil, nil).
			Return(nil, nil, identityConflict())
		toolErr := f.callTool("get_contact_timeline", map[string]any{"workspace_id": testWorkspaceID, "contact_id": testContactID, "email": "bob@example.com"}).errorOf(t)
		assert.Equal(t, CodeConflict, toolErr.Code)
	})
}

func TestGetAutomationJourney_ByContactID(t *testing.T) {
	f := newFixture(t)
	f.reachable(automationsReadPermission())
	journey, steps := journeyFixture()
	journey.ContactID = testContactID
	f.automations.EXPECT().GetContactNodeExecutions(gomock.Any(), testWorkspaceID, "a1", domain.ContactDesignation{ContactID: testContactID}).Return(journey, steps, nil)

	var out struct {
		Journey struct {
			ContactID    string `json:"contact_id"`
			ContactEmail string `json:"contact_email"`
		} `json:"journey"`
	}
	f.callTool("get_automation_journey", map[string]any{"workspace_id": testWorkspaceID, "automation_id": "a1", "contact_id": "0190D5A4-1C2B-4000-8000-0000000000A1"}).decode(t, &out)
	assert.Equal(t, testContactID, out.Journey.ContactID)
	assert.Equal(t, "jane@example.com", out.Journey.ContactEmail)

	f.automations.EXPECT().GetContactNodeExecutions(gomock.Any(), testWorkspaceID, "a1", domain.ContactDesignation{ContactID: testContactID}).Return(nil, nil, domain.ErrContactNotFound)
	assert.Equal(t, CodeNotFound, f.callTool("get_automation_journey", map[string]any{"workspace_id": testWorkspaceID, "automation_id": "a1", "contact_id": testContactID}).errorOf(t).Code)

	f.automations.EXPECT().GetContactNodeExecutions(gomock.Any(), testWorkspaceID, "a1", domain.ContactDesignation{ContactID: testContactID, Email: "bob@example.com"}).Return(nil, nil, identityConflict())
	assert.Equal(t, CodeConflict, f.callTool("get_automation_journey", map[string]any{"workspace_id": testWorkspaceID, "automation_id": "a1", "contact_id": testContactID, "email": "bob@example.com"}).errorOf(t).Code)

	assert.Equal(t, CodeValidation, f.callTool("get_automation_journey", map[string]any{"workspace_id": testWorkspaceID, "automation_id": "a1"}).errorOf(t).Code)
}

func membershipRowOf(contactID string, status domain.ContactListStatus) *domain.ContactList {
	row := membershipRow(status, false)
	row.ContactID = contactID
	return row
}

func TestSetContactListStatus_ByContactID(t *testing.T) {
	t.Run("the membership is read and changed by the contact's id", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(listsAndContactsWrite())
		audit := f.captureAudit()
		f.memberships.EXPECT().GetContactListIncludingRemoved(gomock.Any(), testWorkspaceID, testContactID, "news").
			Return(membershipRowOf(testContactID, domain.ContactListStatusActive), nil)
		f.contactList.EXPECT().UpdateContactListStatus(gomock.Any(), testWorkspaceID, domain.ContactDesignation{ContactID: testContactID}, "news", domain.ContactListStatusUnsubscribed, false).
			Return(&domain.UpdateContactListStatusResult{Success: true, Found: true}, nil)

		result := f.callTool("set_contact_list_status", map[string]any{"workspace_id": testWorkspaceID, "contact_id": "0190D5A4-1C2B-4000-8000-0000000000A1", "list_id": "news", "status": "unsubscribed"})
		require.False(t, result.IsError, string(result.StructuredContent))
		assert.JSONEq(t, `{"workspace":{"id":"ws1","name":"Acme"},"contact_id":"`+testContactID+`","email":"jane@example.com","list_id":"news","status":"unsubscribed","previous_status":"active"}`,
			string(result.StructuredContent))
		row := audit.last(t)
		assert.Equal(t, domain.AuditTargetContact, row.TargetType)
		assert.Equal(t, "jane@example.com", row.TargetID)
		assert.Equal(t, testContactID, row.Metadata[domain.AuditContactIDKey])
	})

	t.Run("an id nobody has is not found", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(listsAndContactsWrite())
		f.captureAudit()
		f.memberships.EXPECT().GetContactListIncludingRemoved(gomock.Any(), testWorkspaceID, testContactID, "news").
			Return(nil, &domain.ErrContactListNotFound{Message: "contact list not found"})
		f.contactRows.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(nil, domain.ErrContactNotFound)
		toolErr := f.callTool("set_contact_list_status", map[string]any{"workspace_id": testWorkspaceID, "contact_id": testContactID, "list_id": "news", "status": "unsubscribed"}).errorOf(t)
		assert.Equal(t, CodeNotFound, toolErr.Code)
	})

	t.Run("an id and the address of another contact are a conflict", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(listsAndContactsWrite())
		f.captureAudit()
		f.memberships.EXPECT().GetContactListIncludingRemoved(gomock.Any(), testWorkspaceID, testContactID, "news").
			Return(membershipRowOf(testContactID, domain.ContactListStatusActive), nil)
		f.contactList.EXPECT().UpdateContactListStatus(gomock.Any(), testWorkspaceID, domain.ContactDesignation{ContactID: testContactID, Email: "bob@example.com"}, "news", domain.ContactListStatusUnsubscribed, false).
			Return(nil, identityConflict())
		toolErr := f.callTool("set_contact_list_status", map[string]any{"workspace_id": testWorkspaceID, "contact_id": testContactID, "email": "bob@example.com", "list_id": "news", "status": "unsubscribed"}).errorOf(t)
		assert.Equal(t, CodeConflict, toolErr.Code)
	})
}

func TestRemoveContactFromList_ByContactID(t *testing.T) {
	f := newFixture(t)
	f.reachable(listsAndContactsWrite())
	audit := f.captureAudit()
	f.memberships.EXPECT().GetContactListIncludingRemoved(gomock.Any(), testWorkspaceID, testContactID, "news").
		Return(membershipRowOf(testContactID, domain.ContactListStatusActive), nil)
	f.contactList.EXPECT().RemoveContactFromList(gomock.Any(), testWorkspaceID, domain.ContactDesignation{ContactID: testContactID}, "news").Return(nil)

	result := f.callTool("remove_contact_from_list", map[string]any{"workspace_id": testWorkspaceID, "contact_id": testContactID, "list_id": "news"})
	require.False(t, result.IsError, string(result.StructuredContent))
	assert.JSONEq(t, `{"workspace":{"id":"ws1","name":"Acme"},"removed":true,"contact_id":"`+testContactID+`","email":"jane@example.com","list_id":"news","status":"active"}`,
		string(result.StructuredContent))
	row := audit.last(t)
	assert.Equal(t, "jane@example.com", row.TargetID)
	assert.Equal(t, testContactID, row.Metadata[domain.AuditContactIDKey])
}

func TestSearchMessages_ByContactID(t *testing.T) {
	f := newFixture(t)
	f.reachable(messagesReadPermission())
	message := fullMessage()
	message.ContactID = strPtr(testContactID)
	f.messages.EXPECT().ListMessages(gomock.Any(), testWorkspaceID, domain.MessageListParams{Limit: 20, ContactID: testContactID}).
		Return(&domain.MessageListResult{Messages: []*domain.MessageHistory{message}}, nil)

	var out struct {
		Messages []struct {
			ContactID *string `json:"contact_id"`
		} `json:"messages"`
	}
	f.callTool("search_messages", map[string]any{"workspace_id": testWorkspaceID, "contact_id": " 0190D5A4-1C2B-4000-8000-0000000000A1 "}).decode(t, &out)
	require.Len(t, out.Messages, 1)
	require.NotNil(t, out.Messages[0].ContactID)
	assert.Equal(t, testContactID, *out.Messages[0].ContactID)

	toolErr := f.callTool("search_messages", map[string]any{"workspace_id": testWorkspaceID, "contact_id": "jane@example.com"}).errorOf(t)
	assert.Equal(t, CodeValidation, toolErr.Code)
}

func TestTrackCustomEvent_NamesTheContact(t *testing.T) {
	f := newFixture(t)
	f.reachable(contactsWrite())
	audit := f.captureAudit()
	f.events.EXPECT().UpsertEvent(gomock.Any(), gomock.Any()).Return(&domain.CustomEvent{
		ExternalID: "order-1", ContactID: testContactID, Email: "jane@example.com", EventName: "order.completed",
	}, nil)

	var out struct {
		Event struct {
			ContactID string `json:"contact_id"`
		} `json:"event"`
	}
	f.callTool("track_custom_event", map[string]any{
		"workspace_id": testWorkspaceID, "email": "jane@example.com", "event_name": "order.completed", "external_id": "order-1", "occurred_at": "2026-11-20T09:00:00Z",
	}).decode(t, &out)
	assert.Equal(t, testContactID, out.Event.ContactID)
	assert.Equal(t, testContactID, audit.last(t).Metadata[domain.AuditContactIDKey])
}

// Off the list, the call still answers for the contact it designates: an id nobody has is a
// contact not found, an id and the address of another contact a conflict, and only a contact
// that exists, as designated, is "not on this list".
func TestMembershipToolsOffTheListAnswerForTheContact(t *testing.T) {
	offList := []struct {
		name string
		row  func() (*domain.ContactList, error)
	}{
		{"no row", func() (*domain.ContactList, error) {
			return nil, &domain.ErrContactListNotFound{Message: "contact list not found"}
		}},
		{"a row removed without an opt-out", func() (*domain.ContactList, error) {
			row := membershipRowOf(testContactID, domain.ContactListStatusActive)
			removed := row.UpdatedAt
			row.DeletedAt = &removed
			return row, nil
		}},
	}
	tools := map[string]map[string]any{
		"set_contact_list_status":  {"list_id": "news", "status": "unsubscribed"},
		"remove_contact_from_list": {"list_id": "news"},
	}
	for tool, base := range tools {
		for _, off := range offList {
			args := func(extra map[string]any) map[string]any {
				out := map[string]any{"workspace_id": testWorkspaceID}
				for k, v := range base {
					out[k] = v
				}
				for k, v := range extra {
					out[k] = v
				}
				return out
			}
			setup := func(t *testing.T) *fixture {
				f := newFixture(t)
				f.reachable(listsAndContactsWrite())
				f.captureAudit()
				f.memberships.EXPECT().GetContactListIncludingRemoved(gomock.Any(), testWorkspaceID, testContactID, "news").Return(off.row())
				return f
			}

			t.Run(tool+", "+off.name+": an id nobody has", func(t *testing.T) {
				f := setup(t)
				f.contactRows.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(nil, domain.ErrContactNotFound)
				toolErr := f.callTool(tool, args(map[string]any{"contact_id": testContactID})).errorOf(t)
				assert.Equal(t, ToolError{Code: CodeNotFound, Message: "contact not found"}, toolErr)
			})

			t.Run(tool+", "+off.name+": an id and the address of another contact", func(t *testing.T) {
				f := setup(t)
				f.contactRows.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(janeWithID(), nil)
				toolErr := f.callTool(tool, args(map[string]any{"contact_id": testContactID, "email": "bob@example.com"})).errorOf(t)
				assert.Equal(t, CodeConflict, toolErr.Code)
			})

			t.Run(tool+", "+off.name+": the contact of the id", func(t *testing.T) {
				f := setup(t)
				f.contactRows.EXPECT().GetContactByID(gomock.Any(), testWorkspaceID, testContactID).Return(janeWithID(), nil)
				toolErr := f.callTool(tool, args(map[string]any{"contact_id": testContactID, "email": "jane@example.com"})).errorOf(t)
				assert.Equal(t, ToolError{Code: CodeNotFound, Message: "the contact is not on this list"}, toolErr)
			})
		}
	}
}
