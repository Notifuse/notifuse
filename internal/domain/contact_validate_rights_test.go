package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A request whose rights are not known yet (lists.subscribe, transactional.send) leaves an id
// that is not a UUID to the step that knows them: a caller that designates contacts by their
// email alone ignores it, one that may designate by id is refused then. Without an email, such
// an id is all the request gives, and it is refused at once.
func TestContactValidateBeforeRightsLeavesAnInvalidIDToTheCaller(t *testing.T) {
	t.Run("an invalid id beside an email passes, and the rest is normalized", func(t *testing.T) {
		c := &Contact{ID: "crm-42", Email: " Ann@Example.com "}
		require.NoError(t, c.ValidateBeforeRights())
		assert.Equal(t, "ann@example.com", c.Email)
		assert.Equal(t, "crm-42", c.ID, "the id stays for the step that knows the caller's rights")
	})

	t.Run("an invalid id alone is refused", func(t *testing.T) {
		err := (&Contact{ID: "crm-42"}).ValidateBeforeRights()
		assert.ErrorIs(t, err, ErrContactIDNotUUID)
	})

	t.Run("an invalid id beside an invalid email is refused for the email", func(t *testing.T) {
		err := (&Contact{ID: "crm-42", Email: "not-an-email"}).ValidateBeforeRights()
		require.Error(t, err)
		assert.EqualError(t, err, "invalid email format")
	})

	t.Run("a valid id is normalized as Validate does", func(t *testing.T) {
		c := &Contact{ID: " 0F8FAD5B-D9CB-469F-A165-70867728950E "}
		require.NoError(t, c.ValidateBeforeRights())
		assert.Equal(t, "0f8fad5b-d9cb-469f-a165-70867728950e", c.ID)
	})

	t.Run("Validate still refuses an invalid id, typed", func(t *testing.T) {
		err := (&Contact{ID: "crm-42", Email: "ann@example.com"}).Validate()
		assert.ErrorIs(t, err, ErrContactIDNotUUID)
		assert.EqualError(t, err, "id must be a UUID")
	})
}

func TestRequestsWhoseRightsAreNotKnownLeaveAnInvalidContactID(t *testing.T) {
	contact := func() *Contact { return &Contact{ID: "crm-42", Email: "ann@example.com"} }

	subscribe := &SubscribeToListsRequest{WorkspaceID: "ws", Contact: *contact(), ListIDs: []string{"news"}}
	assert.NoError(t, subscribe.Validate())

	send := &SendTransactionalRequest{WorkspaceID: "ws", Notification: TransactionalNotificationSendParams{
		ID: "welcome", Contact: contact(), Channels: []TransactionalChannel{TransactionalChannelEmail},
	}}
	assert.NoError(t, send.Validate())
}
