package broadcast

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	bmocks "github.com/Notifuse/notifuse/internal/service/broadcast/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

const (
	companyContact1 = "00000000-0000-4000-8000-000000000001"
	companyContact2 = "00000000-0000-4000-8000-000000000002"
	companyContact3 = "00000000-0000-4000-8000-000000000003"
)

type companiesSendFixture struct {
	sender     MessageSender
	queueRepo  *mocks.MockEmailQueueRepository
	reader     *mocks.MockTemplateCompanyReader
	logger     *pkgmocks.MockLogger
	feed       *bmocks.MockDataFeedFetcher
	broadcast  *domain.Broadcast
	provider   *domain.EmailProvider
	senderID   string
	debugField map[string]interface{}
}

func newCompaniesSendFixture(t *testing.T) *companiesSendFixture {
	ctrl := gomock.NewController(t)
	f := &companiesSendFixture{
		queueRepo: mocks.NewMockEmailQueueRepository(ctrl),
		reader:    mocks.NewMockTemplateCompanyReader(ctrl),
		logger:    pkgmocks.NewMockLogger(ctrl),
		feed:      bmocks.NewMockDataFeedFetcher(ctrl),
	}
	broadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	emailSender := domain.NewEmailSender("sender@example.com", "Sender")
	f.senderID = emailSender.ID
	f.provider = &domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{emailSender}}
	f.broadcast = &domain.Broadcast{ID: "broadcast-1", WorkspaceID: "workspace-1", UTMParameters: &domain.UTMParameters{}}
	broadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-1", "broadcast-1").Return(f.broadcast, nil).AnyTimes()
	f.logger.EXPECT().WithFields(gomock.Any()).DoAndReturn(func(fields map[string]interface{}) *pkgmocks.MockLogger {
		if _, ok := fields["companies_fallback"]; ok {
			f.debugField = fields
		}
		return f.logger
	}).AnyTimes()
	f.logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(f.logger).AnyTimes()
	f.logger.EXPECT().Debug(gomock.Any()).AnyTimes()
	f.logger.EXPECT().Info(gomock.Any()).AnyTimes()
	f.sender = NewQueueMessageSender(f.queueRepo, broadcastRepo, mocks.NewMockMessageHistoryRepository(ctrl),
		mocks.NewMockTemplateRepository(ctrl), f.feed, f.logger, nil, "https://api.example.com", WithTemplateCompanyReader(f.reader))
	return f
}

func (f *companiesSendFixture) template(id, body string) *domain.Template {
	return &domain.Template{ID: id, Version: 1, Email: &domain.EmailTemplate{
		SenderID:         f.senderID,
		Subject:          "Subject",
		VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt", body)),
	}}
}

func (f *companiesSendFixture) send(t *testing.T, recipients []*domain.ContactWithList, templates map[string]*domain.Template, timeoutAt time.Time) (int, int, error) {
	t.Helper()
	return f.sender.SendBatch(context.Background(), "workspace-1", "integration-1", "secret", "https://api.example.com", "",
		testTrackingPolicy(false), nil, "broadcast-1", recipients, templates, f.provider, timeoutAt, "en")
}

func companyRecipient(id, email string) *domain.ContactWithList {
	return &domain.ContactWithList{Contact: &domain.Contact{ID: id, Email: email}, ListID: "list-1"}
}

func entryContact(t *testing.T, entry *domain.EmailQueueEntry) map[string]interface{} {
	t.Helper()
	switch c := entry.Payload.TemplateData["contact"].(type) {
	case domain.MapOfAny:
		return c
	case map[string]interface{}:
		return c
	}
	t.Fatalf("no contact map in %v", entry.Payload.TemplateData)
	return nil
}

func TestQueueMessageSender_SendBatch_Companies(t *testing.T) {
	acme := map[string][]domain.TemplateCompany{
		companyContact1: {{ID: "co1", Name: "Acme"}},
		companyContact2: {{ID: "co2", Name: "Beta"}},
	}

	t.Run("one read for the concerned recipients, the name rendered and stored", func(t *testing.T) {
		f := newCompaniesSendFixture(t)
		f.reader.EXPECT().GetTemplateCompanies(gomock.Any(), "workspace-1", []string{companyContact1, companyContact2}).Return(acme, nil).Times(1)
		var entries []*domain.EmailQueueEntry
		f.queueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, e []*domain.EmailQueueEntry) error {
			entries = e
			return nil
		})
		recipients := []*domain.ContactWithList{companyRecipient(companyContact1, "a@example.com"), companyRecipient(companyContact2, "b@example.com"), companyRecipient(companyContact1, "a@example.com")}
		sent, failed, err := f.send(t, recipients, map[string]*domain.Template{"t1": f.template("t1", "Hello {{ contact.company.name | default: 'there' }}")}, time.Now().Add(time.Minute))
		require.NoError(t, err)
		assert.Equal(t, 3, sent)
		assert.Equal(t, 0, failed)
		require.Len(t, entries, 3)
		assert.Contains(t, entries[0].Payload.HTMLContent, "Hello Acme")
		assert.Contains(t, entries[1].Payload.HTMLContent, "Hello Beta")
		assert.Equal(t, "Acme", entryContact(t, entries[0])["company"].(map[string]any)["name"])
		assert.Len(t, entryContact(t, entries[0])["companies"], 1)
		assert.Equal(t, 0, f.debugField["companies_fallback"])
	})

	t.Run("a template without mention reads nothing and leaves the data as today", func(t *testing.T) {
		f := newCompaniesSendFixture(t)
		var entries []*domain.EmailQueueEntry
		f.queueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, e []*domain.EmailQueueEntry) error {
			entries = e
			return nil
		})
		_, _, err := f.send(t, []*domain.ContactWithList{companyRecipient(companyContact1, "a@example.com")},
			map[string]*domain.Template{"t1": f.template("t1", "Hello {{ contact.first_name }}")}, time.Now().Add(time.Minute))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.NotContains(t, entryContact(t, entries[0]), "company")
		assert.NotContains(t, entryContact(t, entries[0]), "companies")
	})

	t.Run("A/B: only the recipients of the variation that cites companies are read", func(t *testing.T) {
		f := newCompaniesSendFixture(t)
		templates := map[string]*domain.Template{
			"with":    f.template("with", "Hi {{ contact.company.name }}"),
			"without": f.template("without", "Hi there"),
		}
		var read []string
		f.reader.EXPECT().GetTemplateCompanies(gomock.Any(), "workspace-1", gomock.Any()).DoAndReturn(
			func(_ context.Context, _ string, ids []string) (map[string][]domain.TemplateCompany, error) {
				read = append([]string(nil), ids...)
				return acme, nil
			}).MaxTimes(1)
		var entries []*domain.EmailQueueEntry
		f.queueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, e []*domain.EmailQueueEntry) error {
			entries = e
			return nil
		})
		var recipients []*domain.ContactWithList
		for _, id := range []string{companyContact1, companyContact2, companyContact3} {
			recipients = append(recipients, companyRecipient(id, id+"@example.com"))
		}
		for i := 0; i < 3; i++ { // the draw is random: repeat to cover both outcomes
			recipients = append(recipients, recipients[i])
		}
		_, _, err := f.send(t, recipients, templates, time.Now().Add(time.Minute))
		require.NoError(t, err)
		var concerned []string
		seen := map[string]bool{}
		for i, e := range entries {
			if e.TemplateID == "with" && !seen[recipients[i].Contact.ID] {
				seen[recipients[i].Contact.ID] = true
				concerned = append(concerned, recipients[i].Contact.ID)
			}
			if e.TemplateID == "without" {
				assert.NotContains(t, e.Payload.HTMLContent, "Acme")
			}
		}
		sort.Strings(concerned)
		sort.Strings(read)
		if len(concerned) == 0 {
			assert.Empty(t, read)
		} else {
			assert.Equal(t, concerned, read, "the read covers the recipients the drawn variation concerns, and them only")
		}
	})

	t.Run("a language without content answers no, without panic", func(t *testing.T) {
		template := &domain.Template{ID: "t1", Translations: map[string]domain.TemplateTranslation{"fr": {}}}
		recipient := companyRecipient(companyContact1, "a@example.com")
		recipient.Contact.Language = &domain.NullableString{String: "fr"}
		reader := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
		companies, concerned, fellBack := loadBatchCompanies(context.Background(), reader, pkgmocks.NewMockLogger(gomock.NewController(t)), "ws",
			[]*domain.ContactWithList{recipient, nil, {Contact: nil}}, []*domain.Template{template, nil, template}, "en", time.Now().Add(time.Minute))
		assert.Nil(t, companies)
		assert.Empty(t, concerned)
		assert.False(t, fellBack)
	})

	t.Run("a failed read sends without companies and reports the recipients concerned", func(t *testing.T) {
		f := newCompaniesSendFixture(t)
		f.reader.EXPECT().GetTemplateCompanies(gomock.Any(), "workspace-1", gomock.Any()).Return(nil, errors.New("boom"))
		f.logger.EXPECT().Warn(gomock.Any()).Times(1)
		var entries []*domain.EmailQueueEntry
		f.queueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, e []*domain.EmailQueueEntry) error {
			entries = e
			return nil
		})
		sent, failed, err := f.send(t, []*domain.ContactWithList{companyRecipient(companyContact1, "a@example.com"), companyRecipient(companyContact2, "b@example.com")},
			map[string]*domain.Template{"t1": f.template("t1", "Hello {{ contact.company.name | default: 'there' }}")}, time.Now().Add(time.Minute))
		require.NoError(t, err)
		assert.Equal(t, 2, sent)
		assert.Equal(t, 0, failed)
		assert.Contains(t, entries[0].Payload.HTMLContent, "Hello there")
		assert.Equal(t, 2, f.debugField["companies_fallback"])
	})

	t.Run("a failed read counts only the recipients queued before the deadline", func(t *testing.T) {
		f := newCompaniesSendFixture(t)
		f.broadcast.DataFeed = &domain.DataFeedSettings{RecipientFeed: &domain.RecipientFeedSettings{Enabled: true, URL: "https://feed.example.com"}}
		timeoutAt := time.Now().Add(time.Second)
		f.feed.EXPECT().FetchRecipient(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
			func(context.Context, *domain.RecipientFeedSettings, *domain.RecipientFeedRequestPayload) (map[string]interface{}, error) {
				time.Sleep(time.Until(timeoutAt) + 50*time.Millisecond)
				return map[string]interface{}{}, nil
			}).Times(1)
		f.reader.EXPECT().GetTemplateCompanies(gomock.Any(), "workspace-1", gomock.Any()).Return(nil, errors.New("boom"))
		f.logger.EXPECT().Warn(gomock.Any()).Times(1)
		f.queueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).Return(nil)
		sent, failed, err := f.send(t, []*domain.ContactWithList{companyRecipient(companyContact1, "a@example.com"), companyRecipient(companyContact2, "b@example.com")},
			map[string]*domain.Template{"t1": f.template("t1", "Hello {{ contact.company.name | default: 'there' }}")}, timeoutAt)
		require.NoError(t, err)
		assert.Equal(t, 1, sent+failed)
		assert.Equal(t, 1, f.debugField["companies_fallback"], "the recipient the deadline cut off is not counted")
	})

	t.Run("a deadline reached mid-batch leaves the recipients after the cut uncounted", func(t *testing.T) {
		f := newCompaniesSendFixture(t)
		f.broadcast.DataFeed = &domain.DataFeedSettings{RecipientFeed: &domain.RecipientFeedSettings{Enabled: true, URL: "https://feed.example.com"}}
		timeoutAt := time.Now().Add(time.Second)
		// The first recipient's feed is slow: the deadline passes before the second is built.
		f.feed.EXPECT().FetchRecipient(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
			func(context.Context, *domain.RecipientFeedSettings, *domain.RecipientFeedRequestPayload) (map[string]interface{}, error) {
				time.Sleep(time.Until(timeoutAt) + 50*time.Millisecond)
				return map[string]interface{}{}, nil
			}).Times(1)
		f.reader.EXPECT().GetTemplateCompanies(gomock.Any(), "workspace-1", gomock.Any()).Return(acme, nil)
		f.queueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, e []*domain.EmailQueueEntry) error {
			require.Len(t, e, 1)
			return nil
		})
		// The second recipient's content cannot be built: it would count as a failure if
		// it were reached, and must not be counted by the read beforehand either.
		template := f.template("t1", "Hello {{ contact.company.name }}")
		template.Translations = map[string]domain.TemplateTranslation{"fr": {Email: &domain.EmailTemplate{
			SenderID: f.senderID, Subject: "{% if %}", VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt", "{{ contact.company.name }}")),
		}}}
		second := companyRecipient(companyContact2, "b@example.com")
		second.Contact.Language = &domain.NullableString{String: "fr"}
		sent, failed, err := f.send(t, []*domain.ContactWithList{companyRecipient(companyContact1, "a@example.com"), second}, map[string]*domain.Template{"t1": template}, timeoutAt)
		require.NoError(t, err)
		assert.Equal(t, 1, sent+failed, "sent + failed is the processed prefix: the broadcast cursor stops at the first recipient")
		assert.Equal(t, 1, sent)
	})
}
