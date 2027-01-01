package service

import (
	"context"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

// fakeBotProtection records the checks it is asked for and answers with err.
type fakeBotProtection struct {
	err    error
	calls  int
	token  string
	ip     string
	wsSeen *domain.Workspace
}

var _ botProtectionVerifier = (*fakeBotProtection)(nil)

func (f *fakeBotProtection) Verify(_ context.Context, ws *domain.Workspace, token, remoteIP string) error {
	f.calls++
	f.wsSeen = ws
	f.token = token
	f.ip = remoteIP
	return f.err
}

func TestSubscribeToListsWithResults_BotProtection(t *testing.T) {
	ctx := context.Background()

	t.Run("a refused anonymous sign-up reads and writes nothing about the contact", func(t *testing.T) {
		f := newDoiResendFixture(t)
		verifier := &fakeBotProtection{err: domain.ErrBotProtectionRequired}
		f.service.SetBotProtectionVerifier(verifier)
		// Strict mocks: no GetLists, GetContactByEmail, UpsertContact or AddContactToList is expected.

		payload := anonymousSubscribe("doi")
		payload.RemoteIP = "203.0.113.9"
		_, err := f.service.SubscribeToListsWithResults(ctx, payload, false)
		require.ErrorIs(t, err, domain.ErrBotProtectionRequired)
		assert.Equal(t, 1, verifier.calls)
		assert.Equal(t, "203.0.113.9", verifier.ip)
		assert.Same(t, f.workspace, verifier.wsSeen)
	})

	t.Run("an accepted token lets the sign-up through", func(t *testing.T) {
		f := newDoiResendFixture(t)
		verifier := &fakeBotProtection{}
		f.service.SetBotProtectionVerifier(verifier)
		f.lists([]*domain.List{doiList("doi", "tpl")}, nil)
		f.newContact()
		f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil)
		sent := f.sends()

		payload := anonymousSubscribe("doi")
		payload.BotProtectionToken = "token"
		_, err := f.service.SubscribeToListsWithResults(ctx, payload, false)
		require.NoError(t, err)
		assert.Equal(t, "token", verifier.token)
		assert.Equal(t, []string{"tpl"}, *sent)
	})

	t.Run("a signed request is not checked", func(t *testing.T) {
		f := newDoiResendFixture(t)
		verifier := &fakeBotProtection{err: domain.ErrBotProtectionRequired}
		f.service.SetBotProtectionVerifier(verifier)
		f.lists([]*domain.List{doiList("doi", "tpl")}, map[string]*domain.ContactList{"doi": pendingRow("doi")})
		f.contactRepo.EXPECT().UpsertContact(gomock.Any(), doiResendWorkspaceID, gomock.Any(), gomock.Any()).Return(false, nil)
		f.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), doiResendWorkspaceID, doiResendEmail).Return(&domain.Contact{Email: doiResendEmail}, nil).AnyTimes()
		f.subscriptions.EXPECT().Subscribe(gomock.Any(), doiResendWorkspaceID, domain.SendSubscribe{Contact: doiResendEmail, ListID: "doi", Confirmed: true}).Return(domain.SendSubscribed{}, nil)
		f.sends()

		payload := anonymousSubscribe("doi")
		payload.Contact.EmailHMAC = domain.ComputeEmailHMAC(doiResendEmail, "test-secret-key")
		_, err := f.service.SubscribeToListsWithResults(ctx, payload, false)
		require.NoError(t, err)
		assert.Zero(t, verifier.calls)
	})

	t.Run("a bearer-token call is not checked", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		f := newDoiResendFixture(t)
		auth := mocks.NewMockAuthService(ctrl)
		f.service.authService = auth
		verifier := &fakeBotProtection{err: domain.ErrBotProtectionRequired}
		f.service.SetBotProtectionVerifier(verifier)
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), doiResendWorkspaceID).Return(ctx, &domain.User{ID: "u1"},
			&domain.UserWorkspace{UserID: "u1", WorkspaceID: doiResendWorkspaceID, Role: "owner"}, nil)
		f.lists([]*domain.List{doiList("a", "tpl")}, nil)
		f.contactRepo.EXPECT().UpsertContact(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(true, nil)
		f.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), doiResendWorkspaceID, doiResendEmail).Return(&domain.Contact{Email: doiResendEmail}, nil).AnyTimes()
		f.contactListRepo.EXPECT().GetOptOutsRestoredOnInsert(gomock.Any(), doiResendWorkspaceID, doiResendEmail, gomock.Any()).Return(nil, nil)
		f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil).Times(1)

		results, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("a", "a"), true)
		require.NoError(t, err)
		assert.Zero(t, verifier.calls)
		assert.Len(t, results, 1, "a bearer-token call naming a list twice gets one membership")
	})

	t.Run("without a verifier the sign-up is not checked", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("doi", "tpl")}, nil)
		f.newContact()
		f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil)
		f.sends()

		_, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("doi"), false)
		require.NoError(t, err)
	})
}
