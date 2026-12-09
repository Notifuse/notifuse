package domain

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const designationContactID = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

func TestContactDesignationValidate(t *testing.T) {
	tests := []struct {
		name    string
		given   ContactDesignation
		want    ContactDesignation
		wantErr string
	}{
		{"an email", ContactDesignation{Email: "a@example.com"}, ContactDesignation{Email: "a@example.com"}, ""},
		{"an id", ContactDesignation{ContactID: designationContactID}, ContactDesignation{ContactID: designationContactID}, ""},
		{"both", ContactDesignation{ContactID: designationContactID, Email: "a@example.com"},
			ContactDesignation{ContactID: designationContactID, Email: "a@example.com"}, ""},
		{"an id in capitals, with spaces around", ContactDesignation{ContactID: " 0190A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B "},
			ContactDesignation{ContactID: designationContactID}, ""},
		{"neither", ContactDesignation{}, ContactDesignation{}, "contact_id or email is required"},
		{"an id that is not one", ContactDesignation{ContactID: "a@example.com"}, ContactDesignation{}, "invalid contact_id format"},
		{"an id that is not one, with an email", ContactDesignation{ContactID: "42", Email: "a@example.com"}, ContactDesignation{}, "invalid contact_id format"},
		{"an email that is not one", ContactDesignation{Email: "nobody"}, ContactDesignation{}, "invalid email format: nobody"},
		{"an email that is not one, with an id", ContactDesignation{ContactID: designationContactID, Email: "nobody"}, ContactDesignation{}, "invalid email format: nobody"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := tc.given
			err := d.Validate()
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, d)
		})
	}
}

// Every contactLists request designates its contact by contact_id, by email, or by both.
func TestContactListRequestsDesignateAContactByItsIDOrEmail(t *testing.T) {
	designations := []struct {
		name      string
		id, email string
		want      ContactDesignation
		wantErr   string
	}{
		{"email", "", "a@example.com", ContactDesignation{Email: "a@example.com"}, ""},
		{"contact_id", designationContactID, "", ContactDesignation{ContactID: designationContactID}, ""},
		{"both", designationContactID, "a@example.com", ContactDesignation{ContactID: designationContactID, Email: "a@example.com"}, ""},
		{"neither", "", "", ContactDesignation{}, "contact_id or email is required"},
		{"bad contact_id", "nope", "", ContactDesignation{}, "invalid contact_id format"},
		{"bad email", "", "nope", ContactDesignation{}, "invalid email format: nope"},
	}
	check := func(t *testing.T, got ContactDesignation, err error, want ContactDesignation, wantErr string) {
		t.Helper()
		if wantErr != "" {
			require.EqualError(t, err, wantErr)
			return
		}
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}

	for _, tc := range designations {
		t.Run("getByIDs, "+tc.name, func(t *testing.T) {
			var req GetContactListRequest
			err := req.FromURLParams(url.Values{"workspace_id": {"ws"}, "list_id": {"list1"}, "contact_id": {tc.id}, "email": {tc.email}})
			check(t, req.Contact(), err, tc.want, tc.wantErr)
		})
		t.Run("getListsByContact, "+tc.name, func(t *testing.T) {
			var req GetListsByContactRequest
			err := req.FromURLParams(url.Values{"workspace_id": {"ws"}, "contact_id": {tc.id}, "email": {tc.email}})
			check(t, req.Contact(), err, tc.want, tc.wantErr)
		})
		t.Run("updateStatus, "+tc.name, func(t *testing.T) {
			req := UpdateContactListStatusRequest{WorkspaceID: "ws", ContactID: tc.id, Email: tc.email, ListID: "list1", Status: "unsubscribed"}
			_, row, err := req.Validate()
			if tc.wantErr == "" {
				require.NoError(t, err)
				assert.Equal(t, tc.want.ContactID, row.ContactID)
				assert.Equal(t, tc.want.Email, row.Email)
			}
			check(t, req.Contact(), err, tc.want, tc.wantErr)
		})
		t.Run("removeContact, "+tc.name, func(t *testing.T) {
			req := RemoveContactFromListRequest{WorkspaceID: "ws", ContactID: tc.id, Email: tc.email, ListID: "list1"}
			err := req.Validate()
			check(t, req.Contact(), err, tc.want, tc.wantErr)
		})
	}
}
