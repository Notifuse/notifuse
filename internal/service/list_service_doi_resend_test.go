package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

// doiResendFixture is a list service whose collaborators are strict mocks, so that a read of
// the message history or a send that the test does not expect fails it.
type doiResendFixture struct {
	service         *ListService
	repo            *mocks.MockListRepository
	workspaceRepo   *mocks.MockWorkspaceRepository
	contactListRepo *mocks.MockContactListRepository
	contactRepo     *mocks.MockContactRepository
	historyRepo     *mocks.MockMessageHistoryRepository
	emailService    *mocks.MockEmailServiceInterface
	logger          *pkgmocks.MockLogger
	workspace       *domain.Workspace
}

const (
	doiResendWorkspaceID = "workspace123"
	doiResendEmail       = "test@example.com"
)

func newDoiResendFixture(t *testing.T) *doiResendFixture {
	ctrl := gomock.NewController(t)
	f := &doiResendFixture{
		repo:            mocks.NewMockListRepository(ctrl),
		workspaceRepo:   mocks.NewMockWorkspaceRepository(ctrl),
		contactListRepo: mocks.NewMockContactListRepository(ctrl),
		contactRepo:     mocks.NewMockContactRepository(ctrl),
		historyRepo:     mocks.NewMockMessageHistoryRepository(ctrl),
		emailService:    mocks.NewMockEmailServiceInterface(ctrl),
		logger:          pkgmocks.NewMockLogger(ctrl),
	}
	f.service = NewListService(f.repo, f.workspaceRepo, f.contactListRepo, f.contactRepo, f.historyRepo,
		mocks.NewMockAuthService(ctrl), f.emailService, f.logger, "https://api.example.com", pkgmocks.NewMockCache(ctrl))
	f.workspace = &domain.Workspace{
		ID: doiResendWorkspaceID,
		Settings: domain.WorkspaceSettings{
			SecretKey:                "test-secret-key",
			MarketingEmailProviderID: "marketing-provider",
		},
		Integrations: domain.Integrations{
			{
				ID:   "marketing-provider",
				Type: domain.IntegrationTypeEmail,
				EmailProvider: domain.EmailProvider{
					Kind:      domain.EmailProviderKindSparkPost,
					Senders:   []domain.EmailSender{domain.NewEmailSender("sender@example.com", "Sender")},
					SparkPost: &domain.SparkPostSettings{APIKey: "test-api-key"},
				},
			},
		},
	}
	f.workspaceRepo.EXPECT().GetByID(gomock.Any(), doiResendWorkspaceID).Return(f.workspace, nil).AnyTimes()
	return f
}

func doiList(id, templateID string) *domain.List {
	list := &domain.List{ID: id, Name: "List " + id, IsPublic: true, IsDoubleOptin: true}
	if templateID != "" {
		list.DoubleOptInTemplate = &domain.TemplateReference{ID: templateID, Version: 1}
	}
	return list
}

// lists makes the workspace hold lists and the contact hold rows (nil: no row) on them.
func (f *doiResendFixture) lists(lists []*domain.List, rows map[string]*domain.ContactList) {
	f.repo.EXPECT().GetLists(gomock.Any(), doiResendWorkspaceID).Return(lists, nil)
	for _, list := range lists {
		row := rows[list.ID]
		if row == nil {
			f.contactListRepo.EXPECT().GetContactListIncludingRemoved(gomock.Any(), doiResendWorkspaceID, doiResendEmail, list.ID).
				Return(nil, &domain.ErrContactListNotFound{Message: "not found"}).AnyTimes()
			continue
		}
		f.contactListRepo.EXPECT().GetContactListIncludingRemoved(gomock.Any(), doiResendWorkspaceID, doiResendEmail, list.ID).
			Return(row, nil).AnyTimes()
	}
}

// existingContact makes the address a known contact: the anonymous request may not write it.
func (f *doiResendFixture) existingContact() {
	f.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), doiResendWorkspaceID, doiResendEmail).
		Return(&domain.Contact{Email: doiResendEmail}, nil).AnyTimes()
}

// newContact makes the address unknown until the request inserts it.
func (f *doiResendFixture) newContact() {
	inserted := false
	f.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), doiResendWorkspaceID, doiResendEmail).
		DoAndReturn(func(context.Context, string, string) (*domain.Contact, error) {
			if !inserted {
				return nil, domain.ErrContactNotFound
			}
			return &domain.Contact{Email: doiResendEmail}, nil
		}).AnyTimes()
	f.contactListRepo.EXPECT().GetOptOutsRestoredOnInsert(gomock.Any(), doiResendWorkspaceID, doiResendEmail, gomock.Any()).Return(nil, nil).AnyTimes()
	f.contactRepo.EXPECT().UpsertContact(gomock.Any(), doiResendWorkspaceID, gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, string, *domain.Contact, ...domain.ContactUpsertOption) (bool, error) {
			inserted = true
			return true, nil
		}).AnyTimes()
}

// sends records the template of every confirmation email sent.
func (f *doiResendFixture) sends() *[]string {
	var sent []string
	f.emailService.EXPECT().SendEmailForTemplate(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, request domain.SendEmailRequest) error {
			sent = append(sent, request.TemplateConfig.TemplateID)
			return nil
		}).AnyTimes()
	return &sent
}

func anonymousSubscribe(listIDs ...string) *domain.SubscribeToListsRequest {
	return &domain.SubscribeToListsRequest{
		WorkspaceID: doiResendWorkspaceID,
		Contact:     domain.Contact{Email: doiResendEmail},
		ListIDs:     listIDs,
	}
}

func pendingRow(listID string) *domain.ContactList {
	return &domain.ContactList{Email: doiResendEmail, ListID: listID, Status: domain.ContactListStatusPending}
}

func TestSubscribeToListsWithResults_DoubleOptInResend(t *testing.T) {
	ctx := context.Background()

	t.Run("a pending contact who got the confirmation within ten minutes gets no other one", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("doi", "tpl")}, map[string]*domain.ContactList{"doi": pendingRow("doi")})
		f.existingContact()
		f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, "tpl", gomock.Any()).
			DoAndReturn(func(_ context.Context, _, _, _ string, since time.Time) (bool, error) {
				assert.WithinDuration(t, time.Now().Add(-10*time.Minute), since, 5*time.Second)
				return true, nil
			})
		sent := f.sends()

		results, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("doi"), false)
		require.NoError(t, err)
		assert.Empty(t, *sent)
		require.Len(t, results, 1)
		assert.Equal(t, domain.ContactListStatusPending, results[0].Status)
	})

	t.Run("an unsubscribed contact who got the confirmation within ten minutes gets no other one", func(t *testing.T) {
		f := newDoiResendFixture(t)
		list := doiList("doi", "tpl")
		list.IsDoubleOptin = false
		f.lists([]*domain.List{list}, map[string]*domain.ContactList{
			"doi": {Email: doiResendEmail, ListID: "doi", Status: domain.ContactListStatusUnsubscribed},
		})
		f.existingContact()
		f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, "tpl", gomock.Any()).Return(true, nil)
		sent := f.sends()

		results, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("doi"), false)
		require.NoError(t, err)
		assert.Empty(t, *sent)
		require.Len(t, results, 1)
		assert.Equal(t, domain.ContactListStatusUnsubscribed, results[0].Status)
	})

	t.Run("a pending contact whose last confirmation is older gets a new one", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("doi", "tpl")}, map[string]*domain.ContactList{"doi": pendingRow("doi")})
		f.existingContact()
		f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, "tpl", gomock.Any()).Return(false, nil)
		sent := f.sends()

		_, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("doi"), false)
		require.NoError(t, err)
		assert.Equal(t, []string{"tpl"}, *sent)
	})

	t.Run("a first subscription sends without reading the history", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("doi", "tpl")}, nil)
		f.newContact()
		f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil)
		sent := f.sends()

		_, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("doi"), false)
		require.NoError(t, err)
		assert.Equal(t, []string{"tpl"}, *sent)
	})

	t.Run("a first subscription to two lists sharing a template sends one email per list", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("a", "tpl"), doiList("b", "tpl")}, nil)
		f.newContact()
		f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil).Times(2)
		sent := f.sends()

		_, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("a", "b"), false)
		require.NoError(t, err)
		assert.Equal(t, []string{"tpl", "tpl"}, *sent)
	})

	t.Run("two pending lists sharing a recent template read the history once and send nothing", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("a", "tpl"), doiList("b", "tpl")},
			map[string]*domain.ContactList{"a": pendingRow("a"), "b": pendingRow("b")})
		f.existingContact()
		f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, "tpl", gomock.Any()).Return(true, nil).Times(1)
		sent := f.sends()

		results, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("a", "b"), false)
		require.NoError(t, err)
		assert.Empty(t, *sent)
		assert.Len(t, results, 2)
	})

	t.Run("two pending lists sharing an older template each get their email", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("a", "tpl"), doiList("b", "tpl")},
			map[string]*domain.ContactList{"a": pendingRow("a"), "b": pendingRow("b")})
		f.existingContact()
		f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, "tpl", gomock.Any()).Return(false, nil).Times(1)
		sent := f.sends()

		_, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("a", "b"), false)
		require.NoError(t, err)
		assert.Equal(t, []string{"tpl", "tpl"}, *sent)
	})

	t.Run("a new list and a recently confirmed pending one sharing the template send for the new list only", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("new", "tpl"), doiList("old", "tpl")},
			map[string]*domain.ContactList{"old": pendingRow("old")})
		f.existingContact()
		f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, "tpl", gomock.Any()).Return(true, nil)
		var addedTo []string
		f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, cl *domain.ContactList) error {
				addedTo = append(addedTo, cl.ListID)
				return nil
			})
		sent := f.sends()

		_, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("new", "old"), false)
		require.NoError(t, err)
		assert.Equal(t, []string{"new"}, addedTo)
		assert.Equal(t, []string{"tpl"}, *sent)
	})

	t.Run("a history read that fails does not hold the confirmation back", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("doi", "tpl")}, map[string]*domain.ContactList{"doi": pendingRow("doi")})
		f.existingContact()
		f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, "tpl", gomock.Any()).
			Return(false, errors.New("connection reset"))
		f.logger.EXPECT().WithFields(gomock.Any()).Return(f.logger)
		f.logger.EXPECT().Warn(gomock.Any())
		sent := f.sends()

		_, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("doi"), false)
		require.NoError(t, err)
		assert.Equal(t, []string{"tpl"}, *sent)
	})

	t.Run("a pending contact on a list without a confirmation template reads nothing and gets nothing", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("doi", "")}, map[string]*domain.ContactList{"doi": pendingRow("doi")})
		f.existingContact()
		sent := f.sends()

		results, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("doi"), false)
		require.NoError(t, err)
		assert.Empty(t, *sent)
		require.Len(t, results, 1)
	})
}

func TestSubscribeToListsWithResults_RepeatedListCountsOnce(t *testing.T) {
	ctx := context.Background()

	t.Run("a new address naming a list twice is added once and gets one confirmation", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("doi", "tpl")}, nil)
		f.newContact()
		f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil).Times(1)
		sent := f.sends()

		results, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("doi", "doi", "doi"), false)
		require.NoError(t, err)
		assert.Equal(t, []string{"tpl"}, *sent)
		require.Len(t, results, 1)
		assert.Equal(t, "doi", results[0].ListID)
	})

	t.Run("a pending contact naming a list twice gets one confirmation", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("doi", "tpl")}, map[string]*domain.ContactList{"doi": pendingRow("doi")})
		f.existingContact()
		f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, "tpl", gomock.Any()).Return(false, nil)
		sent := f.sends()

		_, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("doi", "doi"), false)
		require.NoError(t, err)
		assert.Equal(t, []string{"tpl"}, *sent)
	})

	t.Run("the order of first appearance is kept", func(t *testing.T) {
		f := newDoiResendFixture(t)
		f.lists([]*domain.List{doiList("a", "tpl"), doiList("b", "tpl")}, nil)
		f.newContact()
		f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil).Times(2)
		f.sends()

		results, err := f.service.SubscribeToListsWithResults(ctx, anonymousSubscribe("b", "a", "b"), false)
		require.NoError(t, err)
		require.Len(t, results, 2)
		assert.Equal(t, "b", results[0].ListID)
		assert.Equal(t, "a", results[1].ListID)
	})
}
