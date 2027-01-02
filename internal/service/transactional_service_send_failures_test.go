package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// A send that cannot go out returns an error instead of a message ID, so the caller knows to
// correct it, and neither the contact nor the email is written. The handler reads the type of the
// error.
func TestSendNotificationThatCannotGoOutWritesNothing(t *testing.T) {
	away := errors.New(`pq: relation "message_history" not found`)
	var notFound *domain.ErrNotFound
	var render *domain.TemplateRenderError
	for name, tt := range map[string]struct {
		edit    func(*notificationFixture, *domain.TransactionalNotificationSendParams)
		wantErr string
		wantIs  error
		wantAs  any
	}{
		"unknown notification": {
			edit:    func(_ *notificationFixture, p *domain.TransactionalNotificationSendParams) { p.ID = "gone" },
			wantErr: "failed to get notification", wantAs: &notFound,
		},
		"requested channel not configured on the notification": {
			edit: func(_ *notificationFixture, p *domain.TransactionalNotificationSendParams) {
				p.Channels = []domain.TransactionalChannel{"sms"}
			},
			wantErr: "no valid channels",
		},
		"notification without an email channel": {
			edit: func(f *notificationFixture, _ *domain.TransactionalNotificationSendParams) {
				f.notification.Channels = nil
			},
			wantErr: "no valid channels",
		},
		"no transactional provider selected": {
			edit: func(f *notificationFixture, _ *domain.TransactionalNotificationSendParams) {
				f.workspace.Settings.TransactionalEmailProviderID = ""
			},
			wantErr: "no email provider configured", wantIs: domain.ErrSendingNoProvider,
		},
		"selected provider deleted": {
			edit: func(f *notificationFixture, _ *domain.TransactionalNotificationSendParams) {
				f.workspace.Settings.TransactionalEmailProviderID = "gone"
			},
			wantErr: "integration with ID gone not found",
		},
		"chosen sender unknown, never replaced by the default one": {
			edit: func(_ *notificationFixture, p *domain.TransactionalNotificationSendParams) {
				p.EmailOptions.SenderID = "no-such-sender"
			},
			wantErr: "sender not found: no-such-sender", wantIs: domain.ErrSenderNotFound,
		},
		"template that does not render with this data": {
			edit: func(f *notificationFixture, _ *domain.TransactionalNotificationSendParams) {
				f.template.Email.Subject = "{% if %}"
			},
			wantErr: "failed to process subject with Liquid", wantAs: &render,
		},
		"key that cannot be looked up, not taken for a new one": {
			edit: func(f *notificationFixture, p *domain.TransactionalNotificationSendParams) {
				p.ExternalID, f.keyError = strPtr("order-42"), away
			},
			wantErr: "failed to check for existing message", wantIs: away,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNotificationFixture(t)
			params := domain.TransactionalNotificationSendParams{ID: "order", Contact: &domain.Contact{Email: "ada@example.com"}}
			tt.edit(f, &params)
			id, err := f.service.SendNotification(context.Background(), "ws", params)
			require.ErrorContains(t, err, tt.wantErr)
			if tt.wantIs != nil {
				assert.ErrorIs(t, err, tt.wantIs)
			}
			if tt.wantAs != nil {
				assert.ErrorAs(t, err, tt.wantAs)
			}
			assert.Empty(t, id)
			assert.Empty(t, f.taken)
		})
	}
}

func TestSendNotificationWithAnEmptyExternalIDHasNoKey(t *testing.T) {
	f := newNotificationFixture(t)
	f.keyError = errors.New("an empty key is not looked up")
	params := domain.TransactionalNotificationSendParams{ID: "order", Contact: &domain.Contact{Email: "ada@example.com"}, ExternalID: strPtr("")}
	first, err := f.service.SendNotification(context.Background(), "ws", params)
	require.NoError(t, err)
	second, err := f.service.SendNotification(context.Background(), "ws", params)
	require.NoError(t, err)
	assert.NotEqual(t, first, second)
	require.Len(t, f.taken, 2)
	assert.Nil(t, f.taken[0].ExternalID)
	assert.Nil(t, f.taken[1].ExternalID)
}
