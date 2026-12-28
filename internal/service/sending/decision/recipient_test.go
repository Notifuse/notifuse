package decision

import (
	"net/http"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/stretchr/testify/assert"
)

// The flags are hard bounce, complaint, soft bounces, unsubscribed, outside the audience, and
// the right to override a hard bounce.
func TestAuthorize(t *testing.T) {
	commercial := []flagRow[RecipientBlock]{
		{"y-----", RecipientHardBounced},
		{"ny----", RecipientComplained},
		{"nny---", RecipientSoftBounceBlocked},
		{"nnny--", RecipientUnsubscribed},
		{"nnnny-", RecipientOutsideAudience},
		{"nnnnn-", RecipientAllowed},
	}
	tests := map[Category][]flagRow[RecipientBlock]{
		CategoryTransactional: {
			{"y----n", RecipientHardBounced},
			{"y----y", RecipientAllowed},
			{"n-----", RecipientAllowed},
		},
		CategoryNonCommercialBroadcast: {
			{"y-----", RecipientHardBounced},
			{"n---y-", RecipientOutsideAudience},
			{"n---n-", RecipientAllowed},
		},
		CategoryCommercial: commercial,
		"":                 commercial,
		"something_else":   commercial,
	}
	for category, rows := range tests {
		t.Run(string(category), func(t *testing.T) {
			forEachFlags(t, rows, func(t *testing.T, flags []bool, want RecipientBlock) {
				assert.Equal(t, want, Authorize(category, RecipientState{
					HardBounced: flags[0], Complained: flags[1], SoftBounceBlocked: flags[2],
					Unsubscribed: flags[3], OutsideAudience: flags[4], OverridesHardBounce: flags[5],
				}))
			})
		})
	}
}

func TestSkipWithoutRecipient(t *testing.T) {
	assert.True(t, SkipWithoutRecipient(false, 0))
	assert.True(t, SkipWithoutRecipient(false, -1))
	assert.False(t, SkipWithoutRecipient(false, 1))
	assert.False(t, SkipWithoutRecipient(true, 0))
	assert.False(t, SkipWithoutRecipient(true, 3))
}

func TestStrongerListStatus(t *testing.T) {
	const (
		active, pending     = domain.ContactListStatusActive, domain.ContactListStatusPending
		unsubscribed        = domain.ContactListStatusUnsubscribed
		bounced, complained = domain.ContactListStatusBounced, domain.ContactListStatusComplained
		empty, other        = domain.ContactListStatus(""), domain.ContactListStatus("something_else")
	)
	statuses := []domain.ContactListStatus{active, pending, unsubscribed, bounced, complained, empty, other}
	// One row per status of the contact, one column per status kept for the address.
	want := map[domain.ContactListStatus][]domain.ContactListStatus{
		active:       {active, active, unsubscribed, bounced, complained, active, active},
		pending:      {pending, pending, unsubscribed, bounced, complained, pending, pending},
		unsubscribed: {unsubscribed, unsubscribed, unsubscribed, bounced, complained, unsubscribed, unsubscribed},
		bounced:      {bounced, bounced, bounced, bounced, complained, bounced, bounced},
		complained:   {complained, complained, complained, complained, complained, complained, complained},
		empty:        {active, pending, unsubscribed, bounced, complained, empty, empty},
		other:        {active, pending, unsubscribed, bounced, complained, other, other},
	}
	for _, contact := range statuses {
		for i, kept := range statuses {
			assert.Equal(t, want[contact][i], StrongerListStatus(contact, kept), "contact %q, kept %q", contact, kept)
		}
	}
}

func TestBlocksForSoftBounces(t *testing.T) {
	for emails, want := range map[int]bool{-1: false, 0: false, 4: false, 5: true, 6: true} {
		assert.Equal(t, want, BlocksForSoftBounces(emails), "%d emails", emails)
	}
}

func TestFeedbackScope(t *testing.T) {
	assert.Equal(t, ScopeList, FeedbackScope(FeedbackUnsubscribe, true))
	assert.Equal(t, ScopeAllLists, FeedbackScope(FeedbackUnsubscribe, false))
	for _, hasList := range []bool{false, true} {
		assert.Equal(t, ScopeEverything, FeedbackScope(FeedbackHardBounce, hasList))
		assert.Equal(t, ScopeMarketing, FeedbackScope(FeedbackComplaint, hasList))
		assert.Equal(t, ScopeNothing, FeedbackScope("", hasList))
		assert.Equal(t, ScopeNothing, FeedbackScope("something_else", hasList))
	}
}

func TestUnsubscribesOnMethod(t *testing.T) {
	assert.True(t, UnsubscribesOnMethod(http.MethodPost))
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, "post", ""} {
		assert.False(t, UnsubscribesOnMethod(method), "%q", method)
	}
}

func TestHasOneClickHeader(t *testing.T) {
	for category, want := range map[Category]bool{
		CategoryTransactional:          false,
		CategoryNonCommercialBroadcast: false,
		CategoryCommercial:             true,
		"":                             true,
		"something_else":               true,
	} {
		assert.Equal(t, want, HasOneClickHeader(category), "%q", category)
	}
}

// The flags are: the provider signs, a secret is held, the signature is right, the integration
// predates signing.
func TestAcceptsProviderEvent(t *testing.T) {
	forEachFlags(t, []flagRow[bool]{
		{"n---", true},
		{"yyy-", true},
		{"yyn-", false},
		{"yn-y", true},
		{"yn-n", false},
	}, func(t *testing.T, flags []bool, want bool) {
		assert.Equal(t, want, AcceptsProviderEvent(ProviderEventCheck{
			ProviderSigns: flags[0], HasSecret: flags[1], ValidSignature: flags[2], PredatesSigning: flags[3],
		}))
	})
}

func TestAcceptsAuthHook(t *testing.T) {
	forEachFlags(t, []flagRow[bool]{{"yy", true}, {"yn", false}, {"n-", false}},
		func(t *testing.T, flags []bool, want bool) {
			assert.Equal(t, want, AcceptsAuthHook(flags[0], flags[1]))
		})
}
