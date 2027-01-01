package service

import (
	"context"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type listConsentMocks struct {
	repo          *mocks.MockListRepository
	auth          *mocks.MockAuthService
	workspaceRepo *mocks.MockWorkspaceRepository
	contactList   *mocks.MockContactListRepository
	contactRepo   *mocks.MockContactRepository
}

func newListConsentService(ctrl *gomock.Controller) (*ListService, listConsentMocks) {
	m := listConsentMocks{
		repo:          mocks.NewMockListRepository(ctrl),
		auth:          mocks.NewMockAuthService(ctrl),
		workspaceRepo: mocks.NewMockWorkspaceRepository(ctrl),
		contactList:   mocks.NewMockContactListRepository(ctrl),
		contactRepo:   mocks.NewMockContactRepository(ctrl),
	}
	logger := pkgmocks.NewMockLogger(ctrl)
	logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(logger).AnyTimes()
	logger.EXPECT().WithFields(gomock.Any()).Return(logger).AnyTimes()
	logger.EXPECT().Error(gomock.Any()).AnyTimes()
	logger.EXPECT().Info(gomock.Any()).AnyTimes()
	logger.EXPECT().Debug(gomock.Any()).AnyTimes()
	svc := NewListService(m.repo, m.workspaceRepo, m.contactList, m.contactRepo, mocks.NewMockMessageHistoryRepository(ctrl), m.auth, logger, "https://api.example.com", pkgmocks.NewMockCache(ctrl))
	return svc, m
}

func TestListService_SubscribeToLists_TrackingConsentSource(t *testing.T) {
	const workspaceID = "workspace123"
	const email = "new@example.com"
	backdated := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name        string
		bearer      bool
		userType    domain.UserType
		source      *domain.NullableString
		wantSource  string
		wantDateNil bool
	}{
		{name: "public form imposes subscribe_form and drops the date", source: &domain.NullableString{String: domain.TrackingConsentSourceConsole}, wantSource: domain.TrackingConsentSourceSubscribeForm, wantDateNil: true},
		{name: "API key defaults to api", bearer: true, userType: domain.UserTypeAPIKey, wantSource: domain.TrackingConsentSourceAPI},
		{name: "console user defaults to console", bearer: true, userType: domain.UserTypeUser, wantSource: domain.TrackingConsentSourceConsole},
		{name: "authenticated caller keeps its own source and date", bearer: true, userType: domain.UserTypeAPIKey, source: &domain.NullableString{String: "legacy_crm"}, wantSource: "legacy_crm"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			svc, m := newListConsentService(ctrl)

			m.workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID, Settings: domain.WorkspaceSettings{SecretKey: "k"}}, nil)
			if tc.bearer {
				m.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(context.Background(), &domain.User{ID: "u", Type: tc.userType}, &domain.UserWorkspace{
					UserID: "u", WorkspaceID: workspaceID, Role: "member",
					Permissions: domain.UserPermissions{domain.PermissionResourceLists: {Read: true, Write: true}},
				}, nil)
			} else {
				m.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, email).Return(nil, nil)
			}

			var upserted *domain.Contact
			m.contactRepo.EXPECT().UpsertContact(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _ string, c *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
				copied := *c
				upserted = &copied
				return true, nil
			})
			m.repo.EXPECT().GetLists(gomock.Any(), workspaceID).Return([]*domain.List{{ID: "list1", Name: "News", IsPublic: true}}, nil)
			m.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, email, "list1").Return(nil, &domain.ErrContactListNotFound{Message: "not found"}).Times(2)
			m.contactList.EXPECT().GetOptOutsRestoredOnInsert(gomock.Any(), workspaceID, email, []string{"list1"}).Return(nil, nil)
			m.contactList.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

			err := svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
				WorkspaceID: workspaceID,
				Contact: domain.Contact{
					Email:                    email,
					TrackingClicksConsent:    &domain.NullableString{String: domain.TrackingConsentDenied},
					TrackingConsentSource:    tc.source,
					TrackingConsentUpdatedAt: &domain.NullableTime{Time: backdated},
				},
				ListIDs: []string{"list1"},
			}, tc.bearer)
			require.NoError(t, err)

			require.NotNil(t, upserted)
			require.NotNil(t, upserted.TrackingClicksConsent)
			assert.Equal(t, domain.TrackingConsentDenied, upserted.TrackingClicksConsent.String)
			require.NotNil(t, upserted.TrackingConsentSource)
			assert.Equal(t, tc.wantSource, upserted.TrackingConsentSource.String)
			if tc.wantDateNil {
				assert.Nil(t, upserted.TrackingConsentUpdatedAt)
			} else {
				require.NotNil(t, upserted.TrackingConsentUpdatedAt)
				assert.True(t, upserted.TrackingConsentUpdatedAt.Time.Equal(backdated))
			}
		})
	}
}

// The confirmation email tracks what its recipient accepts, and its links carry no identifier of someone who refuses
// that their clicks are followed.
func TestDoubleOptInEmailFollowsTrackingConsent(t *testing.T) {
	denied := &domain.NullableString{String: domain.TrackingConsentDenied}
	for name, tt := range map[string]struct {
		contact        domain.Contact
		opens, clicks  bool
		wantUTMContent string
	}{
		"unknown":       {opens: true, clicks: true, wantUTMContent: builderMessageID},
		"clicks denied": {contact: domain.Contact{TrackingClicksConsent: denied}, opens: true},
		"opens denied":  {contact: domain.Contact{TrackingOpensConsent: denied}, clicks: true, wantUTMContent: builderMessageID},
	} {
		t.Run(name, func(t *testing.T) {
			tt.contact.Email = "new@example.com"
			tracking, _, err := doubleOptinEmailData(referenceWorkspace(), &tt.contact, "https://api.example.com", builderMessageID, "news", "News")
			require.NoError(t, err)
			assert.Equal(t, !tt.opens, tracking.SuppressOpens)
			assert.Equal(t, !tt.clicks, tracking.SuppressClicks)
			assert.Equal(t, !tt.clicks, tracking.SuppressIdentify)
			assert.Equal(t, tt.wantUTMContent, tracking.UTMContent)
		})
	}
}
