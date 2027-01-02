package domain

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestSendReturnTokenID(t *testing.T) {
	id := SendReturnTokenID("integration", "token")
	_, err := uuid.Parse(id)
	assert.NoError(t, err)
	assert.Equal(t, id, SendReturnTokenID("integration", "token"), "the same token must be recognized")
	assert.NotContains(t, id, "token")
	for _, other := range [][2]string{{"integration", "token2"}, {"integration2", "token"}, {"integrationt", "oken"}, {"integration", ""}} {
		assert.NotEqual(t, id, SendReturnTokenID(other[0], other[1]), "%v", other)
	}
	// It never meets the identifier of an event, which shares its table.
	assert.NotEqual(t, id, ProviderEventID("integration", WebhookSourceMailgun, EmailEventDelivered, "token"))
}

// The registry outlives a release: an identifier that changed would let a used token pass again.
func TestSendReturnTokenIDNeverChanges(t *testing.T) {
	assert.Equal(t, uuid.NewSHA1(uuid.MustParse("b7c1f0de-5a92-5c3e-8f14-62d09a7be351"), []byte("integration\x00token")).String(),
		SendReturnTokenID("integration", "token"))
}
