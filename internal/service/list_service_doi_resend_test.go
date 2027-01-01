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
	subscriptions   *mocks.MockSendSubscriptions
	sender          *mocks.MockDirectSender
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
		subscriptions:   mocks.NewMockSendSubscriptions(ctrl),
		sender:          mocks.NewMockDirectSender(ctrl),
		logger:          pkgmocks.NewMockLogger(ctrl),
	}
	f.service = NewListService(f.repo, f.workspaceRepo, f.contactListRepo, f.contactRepo, f.historyRepo,
		mocks.NewMockAuthService(ctrl), f.logger, "https://api.example.com", pkgmocks.NewMockCache(ctrl))
	f.service.SetSendSubscriptions(f.subscriptions)
	f.service.SetDirectSender(f.sender)
	f.workspace = &domain.Workspace{ID: doiResendWorkspaceID, Settings: domain.WorkspaceSettings{SecretKey: "test-secret-key"}}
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
	f.sender.EXPECT().Send(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, send domain.DirectSend) (domain.DirectSendResult, error) {
			sent = append(sent, send.TemplateID)
			return domain.DirectSendResult{MessageID: "confirmation"}, nil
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

// Anybody can fill the form for any address, so that a confirmation asked for again waits for ten minutes after the
// one before. A first subscription always gets its own.
func TestSubscribeToListsWithResults_DoubleOptInResend(t *testing.T) {
	unsubscribed := pendingRow("a")
	unsubscribed.Status = domain.ContactListStatusUnsubscribed
	single := doiList("a", "tpl")
	single.IsDoubleOptin = false
	for name, tt := range map[string]struct {
		lists []*domain.List
		rows  map[string]*domain.ContactList
		// recent has the templates whose history is read, and what is found there.
		recent  map[string]bool
		readErr error
		// added has the lists the contact is put on, and sent the templates sent.
		added, sent []string
	}{
		"waiting, asked for just before":        {lists: []*domain.List{doiList("a", "tpl")}, rows: map[string]*domain.ContactList{"a": pendingRow("a")}, recent: map[string]bool{"tpl": true}},
		"waiting, asked for longer ago":         {lists: []*domain.List{doiList("a", "tpl")}, rows: map[string]*domain.ContactList{"a": pendingRow("a")}, recent: map[string]bool{"tpl": false}, sent: []string{"tpl"}},
		"unsubscribed, asked for just before":   {lists: []*domain.List{single}, rows: map[string]*domain.ContactList{"a": unsubscribed}, recent: map[string]bool{"tpl": true}},
		"waiting, on a list without a template": {lists: []*domain.List{doiList("a", "")}, rows: map[string]*domain.ContactList{"a": pendingRow("a")}},
		"a first subscription":                  {lists: []*domain.List{doiList("a", "tpl")}, added: []string{"a"}, sent: []string{"tpl"}},
		"two lists sharing a template, asked for just before": {
			lists: []*domain.List{doiList("a", "tpl"), doiList("b", "tpl")}, rows: map[string]*domain.ContactList{"a": pendingRow("a"), "b": pendingRow("b")}, recent: map[string]bool{"tpl": true},
		},
		"two lists sharing a template, asked for longer ago": {
			lists: []*domain.List{doiList("a", "tpl"), doiList("b", "tpl")}, rows: map[string]*domain.ContactList{"a": pendingRow("a"), "b": pendingRow("b")}, recent: map[string]bool{"tpl": false}, sent: []string{"tpl", "tpl"},
		},
		"two templates, one asked for just before": {
			lists: []*domain.List{doiList("a", "tpl"), doiList("b", "other")}, rows: map[string]*domain.ContactList{"a": pendingRow("a"), "b": pendingRow("b")}, recent: map[string]bool{"tpl": true, "other": false}, sent: []string{"other"},
		},
		"a new list beside one asked for just before": {
			lists: []*domain.List{doiList("a", "tpl"), doiList("b", "tpl")}, rows: map[string]*domain.ContactList{"b": pendingRow("b")}, recent: map[string]bool{"tpl": true}, added: []string{"a"}, sent: []string{"tpl"},
		},
		"the history cannot be read": {
			lists: []*domain.List{doiList("a", "tpl")}, rows: map[string]*domain.ContactList{"a": pendingRow("a")}, recent: map[string]bool{"tpl": false}, readErr: errors.New("connection reset"), sent: []string{"tpl"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDoiResendFixture(t)
			f.lists(tt.lists, tt.rows)
			f.existingContact()
			f.logger.EXPECT().WithFields(gomock.Any()).Return(f.logger).AnyTimes()
			f.logger.EXPECT().Warn(gomock.Any()).AnyTimes()
			// Read once for each template, whatever the number of lists that share it.
			for template, recent := range tt.recent {
				f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, template, gomock.Any()).
					DoAndReturn(func(_ context.Context, _, _, _ string, since time.Time) (bool, error) {
						assert.WithinDuration(t, time.Now().Add(-10*time.Minute), since, 5*time.Second)
						return recent, tt.readErr
					})
			}
			var added []string
			f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).
				DoAndReturn(func(_ context.Context, _ string, row *domain.ContactList) error {
					added = append(added, row.ListID)
					return nil
				}).AnyTimes()
			sent := f.sends()

			var asked []string
			for _, list := range tt.lists {
				asked = append(asked, list.ID)
			}
			results, err := f.service.SubscribeToListsWithResults(context.Background(), anonymousSubscribe(asked...), false)
			require.NoError(t, err)
			assert.Equal(t, tt.added, added)
			assert.Equal(t, tt.sent, *sent)
			require.Len(t, results, len(tt.lists), "a confirmation that is not sent again is not told")
			for i, result := range results {
				want := domain.ContactListStatusPending
				if row := tt.rows[asked[i]]; row != nil {
					want = row.Status
				}
				assert.Equal(t, want, result.Status)
			}
		})
	}
}

// A list named twice is subscribed to once, at its first place in the request.
func TestSubscribeToListsWithResults_RepeatedListCountsOnce(t *testing.T) {
	f := newDoiResendFixture(t)
	f.lists([]*domain.List{doiList("a", "tpl"), doiList("b", "tpl")}, map[string]*domain.ContactList{"a": pendingRow("a")})
	f.existingContact()
	f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, "tpl", gomock.Any()).Return(false, nil)
	f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil)
	sent := f.sends()

	results, err := f.service.SubscribeToListsWithResults(context.Background(), anonymousSubscribe("b", "a", "b", "a"), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"tpl", "tpl"}, *sent)
	require.Len(t, results, 2)
	assert.Equal(t, []string{"b", "a"}, []string{results[0].ListID, results[1].ListID})
}
