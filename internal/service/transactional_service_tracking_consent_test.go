package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// What a recipient chose decides what the email tracks: only a key that may write the contacts can
// change it. TestTransactionalEmailMatchesItsReference covers what the email then holds.
func TestSendNotificationWritesTheConsentOfItsContact(t *testing.T) {
	text := func(s string) *domain.NullableString { return &domain.NullableString{String: s} }
	granted, denied := text(domain.TrackingConsentGranted), text(domain.TrackingConsentDenied)
	for name, tt := range map[string]struct {
		permissions domain.UserPermissions
		posted      domain.Contact
		written     domain.Contact
		opens       bool // whether the email built tracks its opens; the stored contact refused
	}{
		"recorded with the source api": {
			permissions: sendAndContacts(), posted: domain.Contact{TrackingOpensConsent: granted},
			written: domain.Contact{TrackingOpensConsent: granted, TrackingConsentSource: text(domain.TrackingConsentSourceAPI)}, opens: true,
		},
		"with the source of the caller": {
			permissions: sendAndContacts(), posted: domain.Contact{TrackingClicksConsent: denied, TrackingConsentSource: text("legacy_crm")},
			written: domain.Contact{TrackingClicksConsent: denied, TrackingConsentSource: text("legacy_crm")},
		},
		"no consent, no source": {
			permissions: sendAndContacts(), posted: domain.Contact{FirstName: text("Ann")}, written: domain.Contact{FirstName: text("Ann")},
		},
		"dropped from a key that can only send": {
			permissions: sendOnly(), posted: domain.Contact{TrackingOpensConsent: granted, TrackingClicksConsent: granted},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNotificationFixture(t)
			f.permissions = tt.permissions
			f.contact.TrackingOpensConsent = denied
			tt.posted.Email, tt.written.Email = f.contact.Email, f.contact.Email
			posted := tt.posted
			_, err := f.service.SendNotification(context.Background(), "ws", domain.TransactionalNotificationSendParams{ID: "order", Contact: &tt.posted})
			require.NoError(t, err)

			require.Len(t, f.taken, 1)
			assert.Equal(t, &tt.written, f.taken[0].Contact)
			assert.Equal(t, posted, tt.posted, "the contact of the caller is not changed")
			built, err := f.sendingBuilderFixture.Build(context.Background(), f.build)
			require.NoError(t, err)
			require.NotNil(t, built.OpensTracked)
			assert.Equal(t, tt.opens, *built.OpensTracked)
			assert.Empty(t, f.notification.TrackingSettings, "the settings of the notification are not changed")
		})
	}
}
