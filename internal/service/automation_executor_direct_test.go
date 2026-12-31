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
)

// directHarness runs a journey standing on an email step, with the sending engine. The mocks
// are strict: a write the test does not expect fails it.
type directHarness struct {
	repo        *mocks.MockAutomationRepository
	memberships *mocks.MockContactListRepository
	timeline    *mocks.MockContactTimelineRepository
	sender      *mocks.MockDirectSender
	executor    *AutomationExecutor
	automation  *domain.Automation
	journey     *domain.ContactAutomation
	contact     *domain.Contact
	token       time.Time
}

func newDirectHarness(t *testing.T, next *string) *directHarness {
	ctrl := gomock.NewController(t)
	h := &directHarness{
		repo: mocks.NewMockAutomationRepository(ctrl), memberships: mocks.NewMockContactListRepository(ctrl),
		timeline: mocks.NewMockContactTimelineRepository(ctrl), sender: mocks.NewMockDirectSender(ctrl),
		contact: &domain.Contact{ID: testContactIDFor("c@example.com"), Email: "c@example.com"}, token: time.Now().UTC().Add(inTickResumeLease),
	}
	h.automation = &domain.Automation{ID: "auto1", Name: "Welcome", ListID: "news", Status: domain.AutomationStatusLive, Nodes: []*domain.AutomationNode{
		{ID: "x", Type: domain.NodeTypeEmail, NextNodeID: next, Config: map[string]interface{}{"template_id": "tpl", "integration_id": "chosen"}},
		{ID: "y", Type: domain.NodeTypeEmail, Config: map[string]interface{}{"template_id": "tpl2"}},
	}}
	x := "x"
	h.journey = &domain.ContactAutomation{
		ID: "ca1", AutomationID: "auto1", ContactID: h.contact.ID, CurrentNodeID: &x, ScheduledAt: &h.token, Status: domain.ContactAutomationStatusActive,
		MaxRetries: 3, Context: map[string]interface{}{"trigger": map[string]interface{}{"name": "purchase"}},
	}
	contacts := mocks.NewMockContactRepository(ctrl)
	h.repo.EXPECT().GetByID(gomock.Any(), writesWorkspace, "auto1").Return(h.automation, nil).AnyTimes()
	h.repo.EXPECT().GetNodeExecutions(gomock.Any(), writesWorkspace, "ca1").Return(nil, nil).AnyTimes()
	contacts.EXPECT().GetContactByID(gomock.Any(), writesWorkspace, h.contact.ID).Return(h.contact, nil).AnyTimes()
	h.executor = NewAutomationExecutor(h.repo, contacts, mocks.NewMockWorkspaceRepository(ctrl), h.memberships, mocks.NewMockListRepository(ctrl),
		mocks.NewMockTemplateRepository(ctrl), mocks.NewMockEmailQueueRepository(ctrl), h.timeline, setupMockLogger(ctrl), "https://api.example.com", nil, nil)
	h.executor.SetDirectSender(h.sender)
	return h
}

func (h *directHarness) onList(status domain.ContactListStatus) {
	h.memberships.EXPECT().GetContactListIncludingRemoved(gomock.Any(), writesWorkspace, h.contact.ID, "news").
		Return(&domain.ContactList{Status: status}, nil).AnyTimes()
}

func (h *directHarness) answers(results ...error) *[]domain.DirectSend {
	var sent []domain.DirectSend
	h.sender.EXPECT().Send(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, send domain.DirectSend) (domain.DirectSendResult, error) {
		next := *send.Journey.Advance.Next
		journey := *send.Journey
		journey.Advance.Next = &next
		send.Journey = &journey
		sent = append(sent, send)
		if err := results[len(sent)-1]; err != nil {
			return domain.DirectSendResult{}, err
		}
		// The database keeps microseconds: what it wrote is not exactly what it was given.
		var written *time.Time
		if at := send.Journey.Advance.Next.ScheduledAt; at != nil {
			stored := at.Truncate(time.Microsecond).Add(time.Microsecond)
			written = &stored
		}
		return domain.DirectSendResult{MessageID: send.MessageID, JourneyScheduledAt: written}, nil
	}).Times(len(results))
	return &sent
}

func TestEmailStepIsStoredWithItsJourney(t *testing.T) {
	y := "y"
	h := newDirectHarness(t, &y)
	h.onList(domain.ContactListStatusActive)
	sent := h.answers(nil, nil)
	h.repo.EXPECT().IncrementAutomationStat(gomock.Any(), writesWorkspace, "auto1", "completed").Return(nil)
	h.timeline.EXPECT().Create(gomock.Any(), writesWorkspace, gomock.Any()).Return(nil)

	require.NoError(t, h.executor.Execute(context.Background(), writesWorkspace, h.journey))
	require.Len(t, *sent, 2)
	first, second := (*sent)[0], (*sent)[1]

	assert.Equal(t, domain.SendSourceAutomation, first.Source)
	assert.Equal(t, "tpl", first.TemplateID)
	assert.Equal(t, "chosen", first.IntegrationID)
	assert.Equal(t, "news", first.ListID)
	assert.Same(t, h.contact, first.Contact)
	assert.Empty(t, second.IntegrationID)

	assert.Equal(t, "Welcome", first.Journey.AutomationName)
	assert.Equal(t, map[string]interface{}{"name": "purchase"}, first.Journey.TriggerEvent)
	advance := first.Journey.Advance
	assert.Equal(t, "x", *advance.From.NodeID)
	assert.Equal(t, h.token, *advance.From.ScheduledAt)
	assert.Equal(t, "y", *advance.Next.CurrentNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, advance.Next.Status)
	assert.Equal(t, "x", advance.Execution.NodeID)
	assert.Equal(t, domain.NodeActionCompleted, advance.Execution.Action)
	assert.NotNil(t, advance.Execution.CompletedAt)
	assert.Equal(t, first.MessageID, advance.Execution.Output["message_id"])
	assert.Contains(t, first.MessageID, writesWorkspace+"_")

	// The second step requires what the first one wrote, as the database keeps it.
	from := second.Journey.Advance.From
	assert.Equal(t, "y", *from.NodeID)
	assert.Equal(t, advance.Next.ScheduledAt.Truncate(time.Microsecond).Add(time.Microsecond), *from.ScheduledAt)
	assert.Equal(t, domain.ContactAutomationStatusCompleted, second.Journey.Advance.Next.Status)
	assert.Nil(t, second.Journey.Advance.Next.ScheduledAt)
}

func TestFailedEmailStepStaysOnItsStep(t *testing.T) {
	y := "y"
	h := newDirectHarness(t, &y)
	h.onList(domain.ContactListStatusActive)
	h.answers(errors.New("database down"))
	h.repo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), writesWorkspace, gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, from domain.JourneyPosition, next *domain.ContactAutomation) (bool, error) {
			assert.Equal(t, "x", *from.NodeID)
			assert.Equal(t, h.token, *from.ScheduledAt)
			assert.Equal(t, "x", *next.CurrentNodeID)
			assert.Equal(t, domain.ContactAutomationStatusActive, next.Status)
			assert.Equal(t, 1, next.RetryCount)
			assert.True(t, next.ScheduledAt.After(time.Now()))
			return true, nil
		})
	h.repo.EXPECT().CreateNodeExecution(gomock.Any(), writesWorkspace, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, execution *domain.NodeExecution) error {
			assert.Equal(t, domain.NodeActionFailed, execution.Action)
			assert.Equal(t, domain.NodeTypeEmail, execution.NodeType)
			return nil
		})
	require.NoError(t, h.executor.Execute(context.Background(), writesWorkspace, h.journey))
}

// The mocks accept no write at all: neither a failed step, nor one left under way.
func TestEmailStepWritesNothingWhenTheJourneyIsNotItsOwn(t *testing.T) {
	for name, err := range map[string]error{
		"journey moved":      domain.ErrJourneyMoved,
		"workspace upgraded": domain.ErrSendingDraining,
	} {
		t.Run(name, func(t *testing.T) {
			y := "y"
			h := newDirectHarness(t, &y)
			h.onList(domain.ContactListStatusActive)
			h.answers(err)
			require.NoError(t, h.executor.Execute(context.Background(), writesWorkspace, h.journey))
			assert.Equal(t, "x", *h.journey.CurrentNodeID)
			assert.Zero(t, h.journey.RetryCount)
		})
	}
}

func TestEmailStepCutByTheEndOfTheRunSpendsNoRetry(t *testing.T) {
	h := newDirectHarness(t, nil)
	h.onList(domain.ContactListStatusActive)
	ctx, cancel := context.WithCancel(context.Background())
	h.sender.EXPECT().Send(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, domain.DirectSend) (domain.DirectSendResult, error) {
		cancel()
		return domain.DirectSendResult{}, context.Canceled
	})
	require.NoError(t, h.executor.Execute(ctx, writesWorkspace, h.journey))
	assert.Zero(t, h.journey.RetryCount)
}

func TestStopDuringEmailStepHandsTheJourneyBack(t *testing.T) {
	y := "y"
	h := newDirectHarness(t, &y)
	h.onList(domain.ContactListStatusActive)
	stop := make(chan struct{})
	written := time.Now().Add(inTickResumeLease)
	h.sender.EXPECT().Send(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, domain.DirectSend) (domain.DirectSendResult, error) {
		close(stop)
		return domain.DirectSendResult{JourneyScheduledAt: &written}, nil
	})
	h.repo.EXPECT().ReleaseContactAutomationClaim(gomock.Any(), writesWorkspace, "ca1", written).Return(true, nil)
	require.NoError(t, h.executor.execute(context.Background(), stop, writesWorkspace, h.journey))
	assert.Equal(t, "y", *h.journey.CurrentNodeID)
}

func TestJourneyGoesOnWithoutItsEmailInDemoMode(t *testing.T) {
	h := newDirectHarness(t, nil)
	h.onList(domain.ContactListStatusActive)
	h.answers(domain.ErrSendingDemo)
	h.repo.EXPECT().CreateNodeExecution(gomock.Any(), writesWorkspace, gomock.Any()).Return(nil)
	h.repo.EXPECT().UpdateNodeExecution(gomock.Any(), writesWorkspace, gomock.Any()).Return(nil)
	h.repo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), writesWorkspace, gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, _ domain.JourneyPosition, next *domain.ContactAutomation) (bool, error) {
			assert.Equal(t, domain.ContactAutomationStatusCompleted, next.Status)
			return true, nil
		})
	h.repo.EXPECT().IncrementAutomationStat(gomock.Any(), writesWorkspace, "auto1", "completed").Return(nil)
	h.timeline.EXPECT().Create(gomock.Any(), writesWorkspace, gomock.Any()).Return(nil)
	require.NoError(t, h.executor.Execute(context.Background(), writesWorkspace, h.journey))
}

func TestEveryEmailOfAnAutomationRespectsRefusals(t *testing.T) {
	t.Run("unsubscribed", func(t *testing.T) {
		y := "y"
		h := newDirectHarness(t, &y)
		h.onList(domain.ContactListStatusUnsubscribed)
		h.repo.EXPECT().CreateNodeExecution(gomock.Any(), writesWorkspace, gomock.Any()).Return(nil)
		h.repo.EXPECT().UpdateNodeExecution(gomock.Any(), writesWorkspace, gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, execution *domain.NodeExecution) error {
				assert.Equal(t, true, execution.Output["skipped"])
				return nil
			})
		h.repo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), writesWorkspace, gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, _ domain.JourneyPosition, next *domain.ContactAutomation) (bool, error) {
				assert.Equal(t, domain.ContactAutomationStatusExited, next.Status)
				assert.Equal(t, "unsubscribed", *next.ExitReason)
				return true, nil
			})
		h.repo.EXPECT().IncrementAutomationStat(gomock.Any(), writesWorkspace, "auto1", "exited").Return(nil)
		h.timeline.EXPECT().Create(gomock.Any(), writesWorkspace, gomock.Any()).Return(nil)
		require.NoError(t, h.executor.Execute(context.Background(), writesWorkspace, h.journey))
	})

	// What blocks an address is known to the engine, not to the list.
	for _, status := range []domain.ContactListStatus{
		domain.ContactListStatusActive, domain.ContactListStatusPending, domain.ContactListStatusBounced, domain.ContactListStatusComplained, "",
	} {
		t.Run("the engine decides for the status "+string(status), func(t *testing.T) {
			h := newDirectHarness(t, nil)
			h.onList(status)
			sent := h.answers(nil)
			h.repo.EXPECT().IncrementAutomationStat(gomock.Any(), writesWorkspace, "auto1", "completed").Return(nil)
			h.timeline.EXPECT().Create(gomock.Any(), writesWorkspace, gomock.Any()).Return(nil)
			require.NoError(t, h.executor.Execute(context.Background(), writesWorkspace, h.journey))
			assert.Len(t, *sent, 1)
		})
	}

	t.Run("no list, no refusal to read", func(t *testing.T) {
		h := newDirectHarness(t, nil)
		h.automation.ListID = ""
		sent := h.answers(nil)
		h.repo.EXPECT().IncrementAutomationStat(gomock.Any(), writesWorkspace, "auto1", "completed").Return(nil)
		h.timeline.EXPECT().Create(gomock.Any(), writesWorkspace, gomock.Any()).Return(nil)
		require.NoError(t, h.executor.Execute(context.Background(), writesWorkspace, h.journey))
		assert.Empty(t, (*sent)[0].ListID)
	})

	t.Run("a list that cannot be read is a failed attempt", func(t *testing.T) {
		h := newDirectHarness(t, nil)
		h.memberships.EXPECT().GetContactListIncludingRemoved(gomock.Any(), writesWorkspace, h.contact.ID, "news").Return(nil, errors.New("database down"))
		h.repo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), writesWorkspace, gomock.Any(), gomock.Any()).Return(true, nil)
		h.repo.EXPECT().CreateNodeExecution(gomock.Any(), writesWorkspace, gomock.Any()).Return(nil)
		require.NoError(t, h.executor.Execute(context.Background(), writesWorkspace, h.journey))
		assert.Equal(t, 1, h.journey.RetryCount)
	})
}

// Without the engine, a transactional template still goes out whatever the list says: the list
// is not even read.
func TestTransactionalTemplateIgnoresTheListWithoutTheEngine(t *testing.T) {
	ctrl := gomock.NewController(t)
	template := referenceTemplate(domain.TemplateCategoryTransactional)
	email := newReferenceEmailService(t, ctrl, referenceWorkspace(), template)
	templates := mocks.NewMockTemplateRepository(ctrl)
	templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", int64(0)).Return(template, nil)
	lists := mocks.NewMockListRepository(ctrl)
	lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(&domain.List{ID: "news", Name: "News list"}, nil).AnyTimes()
	queue := mocks.NewMockEmailQueueRepository(ctrl)
	queue.EXPECT().Enqueue(gomock.Any(), "ws", gomock.Len(1)).Return(nil)
	node := NewEmailNodeExecutor(queue, templates, email.workspaceRepo, lists, mocks.NewMockContactListRepository(ctrl), "https://api.example.com", email.logger, email.companyReader)
	result, err := node.Execute(context.Background(), NodeExecutionParams{
		WorkspaceID: "ws", Node: &domain.AutomationNode{ID: "x", Type: domain.NodeTypeEmail, Config: map[string]interface{}{"template_id": "tpl"}},
		Contact: &domain.ContactAutomation{ID: "ca1"}, ContactData: referenceContact(), Automation: &domain.Automation{ID: "auto1", ListID: "news"},
	})
	require.NoError(t, err)
	assert.Nil(t, result.Email)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
}
