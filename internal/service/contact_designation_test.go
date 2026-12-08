package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const designatedID = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

func TestDesignatedContactRef(t *testing.T) {
	ctx := context.Background()
	stored := &domain.Contact{ID: designatedID, Email: "now@example.com"}

	t.Run("an email alone is returned without a read", func(t *testing.T) {
		contacts := mocks.NewMockContactRepository(gomock.NewController(t))

		ref, err := designatedContactRef(ctx, contacts, "ws", domain.ContactDesignation{Email: "Someone@Example.com"})
		require.NoError(t, err)
		assert.Equal(t, "Someone@Example.com", ref)
	})

	t.Run("an id designates its contact", func(t *testing.T) {
		contacts := mocks.NewMockContactRepository(gomock.NewController(t))
		contacts.EXPECT().GetContactByID(gomock.Any(), "ws", designatedID).Return(stored, nil)

		ref, err := designatedContactRef(ctx, contacts, "ws", domain.ContactDesignation{ContactID: designatedID})
		require.NoError(t, err)
		assert.Equal(t, designatedID, ref)
	})

	t.Run("an id with the email its contact holds, whatever its case", func(t *testing.T) {
		contacts := mocks.NewMockContactRepository(gomock.NewController(t))
		contacts.EXPECT().GetContactByID(gomock.Any(), "ws", designatedID).Return(stored, nil)

		ref, err := designatedContactRef(ctx, contacts, "ws", domain.ContactDesignation{ContactID: designatedID, Email: " Now@Example.com"})
		require.NoError(t, err)
		assert.Equal(t, designatedID, ref)
	})

	t.Run("an id with an email its contact does not hold is a conflict", func(t *testing.T) {
		contacts := mocks.NewMockContactRepository(gomock.NewController(t))
		contacts.EXPECT().GetContactByID(gomock.Any(), "ws", designatedID).Return(stored, nil)

		_, err := designatedContactRef(ctx, contacts, "ws", domain.ContactDesignation{ContactID: designatedID, Email: "before@example.com"})
		var conflict *domain.ErrContactIdentityConflict
		require.ErrorAs(t, err, &conflict)
		assert.True(t, conflict.RenameRefused)
		assert.Contains(t, err.Error(), designatedID)
		assert.Contains(t, err.Error(), "before@example.com")
		assert.NotContains(t, err.Error(), "now@example.com", "the email the contact holds is not told")
	})

	t.Run("an id that designates nobody, whatever the email", func(t *testing.T) {
		for _, email := range []string{"", "now@example.com"} {
			contacts := mocks.NewMockContactRepository(gomock.NewController(t))
			contacts.EXPECT().GetContactByID(gomock.Any(), "ws", designatedID).Return(nil, domain.ErrContactNotFound)

			_, err := designatedContactRef(ctx, contacts, "ws", domain.ContactDesignation{ContactID: designatedID, Email: email})
			require.ErrorIs(t, err, domain.ErrContactNotFound)
		}
	})

	t.Run("a contact that cannot be read", func(t *testing.T) {
		contacts := mocks.NewMockContactRepository(gomock.NewController(t))
		contacts.EXPECT().GetContactByID(gomock.Any(), "ws", designatedID).Return(nil, errors.New("connection refused"))

		_, err := designatedContactRef(ctx, contacts, "ws", domain.ContactDesignation{ContactID: designatedID})
		require.ErrorContains(t, err, "failed to get contact")
		assert.NotErrorIs(t, err, domain.ErrContactNotFound)
	})
}
