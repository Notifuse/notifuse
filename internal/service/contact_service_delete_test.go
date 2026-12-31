package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

const (
	deletionWorkspace = "test-workspace"
	deletedContactID  = "0190a1b2-0000-7000-8000-0000000000d1"
	deletedEmail      = "test@example.com"
	deletionRequestID = "0190a1b2-0000-7000-8000-0000000000e1"
)

// deletionHarness is a contact service with every repository a deletion writes to mocked,
// web analytics included.
type deletionHarness struct {
	ctx          context.Context
	service      *ContactService
	contacts     *mocks.MockContactRepository
	auth         *mocks.MockAuthService
	history      *mocks.MockMessageHistoryRepository
	inbound      *mocks.MockInboundWebhookEventRepository
	lists        *mocks.MockContactListRepository
	timeline     *mocks.MockContactTimelineRepository
	queue        *mocks.MockEmailQueueRepository
	customEvents *mocks.MockCustomEventRepository
	segments     *mocks.MockSegmentRepository
	segmentQueue *mocks.MockContactSegmentQueueRepository
	web          *mocks.MockWebAnalyticsRepository
	erasure      *mocks.MockContactErasureRepository
}

func newDeletionHarness(t *testing.T) *deletionHarness {
	t.Helper()
	ctrl := gomock.NewController(t)
	h := &deletionHarness{
		ctx:          context.Background(),
		contacts:     mocks.NewMockContactRepository(ctrl),
		auth:         mocks.NewMockAuthService(ctrl),
		history:      mocks.NewMockMessageHistoryRepository(ctrl),
		inbound:      mocks.NewMockInboundWebhookEventRepository(ctrl),
		lists:        mocks.NewMockContactListRepository(ctrl),
		timeline:     mocks.NewMockContactTimelineRepository(ctrl),
		queue:        mocks.NewMockEmailQueueRepository(ctrl),
		customEvents: mocks.NewMockCustomEventRepository(ctrl),
		segments:     mocks.NewMockSegmentRepository(ctrl),
		segmentQueue: mocks.NewMockContactSegmentQueueRepository(ctrl),
		web:          mocks.NewMockWebAnalyticsRepository(ctrl),
		erasure:      mocks.NewMockContactErasureRepository(ctrl),
	}
	logger := pkgmocks.NewMockLogger(ctrl)
	logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(logger).AnyTimes()
	logger.EXPECT().Error(gomock.Any()).AnyTimes()
	h.service = NewContactService(h.contacts, mocks.NewMockWorkspaceRepository(ctrl), h.auth, h.history, h.inbound,
		h.lists, h.timeline, h.web, h.queue, h.customEvents, h.segments, h.segmentQueue, logger)
	h.service.SetErasureRepository(h.erasure)
	return h
}

// authenticated lets the call through as a member who may write contacts.
func (h *deletionHarness) authenticated() {
	h.auth.EXPECT().AuthenticateUserForWorkspace(h.ctx, deletionWorkspace).Return(h.ctx, &domain.User{}, &domain.UserWorkspace{
		UserID: "user123", WorkspaceID: deletionWorkspace, Role: "member",
		Permissions: domain.UserPermissions{domain.PermissionResourceContacts: {Read: true, Write: true}},
	}, nil)
}

// Each step of a deletion, in the order DeleteContact runs them. A test that makes one fail
// expects the steps before it and none after.
const (
	stepOpenRequest = iota
	stepQueue
	stepHistory
	stepInbound
	stepContactRow
	stepRequestAge
	stepCustomEvents
	stepSegments
	stepTimeline
	stepSegmentQueue
	stepJourneys
	stepEngagement
	stepQueueAgain
	stepHistoryAgain
	stepInboundAgain
	stepWebhookDeliveries
	stepWebAnalytics
	stepCloseRequest
	stepCount
)

// expectDeletion expects the steps of the deletion of a contact that exists, from the
// request to its removal, and returns them in order. failAt is the step that fails, or -1.
// addressAtDeletion is the address read under the lock on the contact row.
func (h *deletionHarness) expectDeletion(forget bool, addressAtDeletion string, failAt int) []*gomock.Call {
	request := domain.ErasureRequest{ID: deletionRequestID, Email: deletedEmail, ContactID: deletedContactID}
	alive := domain.ErasureScope{ContactID: deletedContactID, Email: deletedEmail, ContactAlive: true}
	gone := domain.ErasureScope{ContactID: deletedContactID, Email: addressAtDeletion}
	ctx, ws := h.ctx, deletionWorkspace
	boom := errors.New("boom")
	failure := func(step int) error {
		if step == failAt {
			return boom
		}
		return nil
	}

	steps := []func() *gomock.Call{
		stepOpenRequest: func() *gomock.Call {
			if failAt == stepOpenRequest {
				return h.erasure.EXPECT().OpenRequest(ctx, ws, deletedContactID, deletedEmail).Return(nil, boom)
			}
			return h.erasure.EXPECT().OpenRequest(ctx, ws, deletedContactID, deletedEmail).Return(&request, nil)
		},
		stepQueue: func() *gomock.Call {
			return h.queue.EXPECT().DeleteForContact(ctx, ws, alive).Return(int64(0), failure(stepQueue))
		},
		stepHistory: func() *gomock.Call {
			return h.history.EXPECT().DeleteForContact(ctx, ws, alive).Return(failure(stepHistory))
		},
		stepInbound: func() *gomock.Call {
			return h.inbound.EXPECT().DeleteForContact(ctx, ws, alive).Return(failure(stepInbound))
		},
		stepContactRow: func() *gomock.Call {
			return h.erasure.EXPECT().DeleteContact(ctx, ws, request, forget, domain.OptOutHashSourceDelete).
				Return(addressAtDeletion, failAt != stepContactRow, failure(stepContactRow))
		},
		// Read before the first step it follows: read at the end, the age could count the pass.
		stepRequestAge: func() *gomock.Call {
			return h.erasure.EXPECT().RequestIsSettled(ctx, ws, deletionRequestID).Return(true, failure(stepRequestAge))
		},
		stepCustomEvents: func() *gomock.Call {
			return h.customEvents.EXPECT().DeleteForEmail(ctx, ws, deletedContactID).Return(failure(stepCustomEvents))
		},
		stepSegments: func() *gomock.Call {
			return h.segments.EXPECT().DeleteForEmail(ctx, ws, deletedContactID).Return(failure(stepSegments))
		},
		stepTimeline: func() *gomock.Call {
			return h.timeline.EXPECT().DeleteForEmail(ctx, ws, deletedContactID).Return(failure(stepTimeline))
		},
		stepSegmentQueue: func() *gomock.Call {
			return h.segmentQueue.EXPECT().RemoveFromQueue(ctx, ws, deletedContactID).Return(failure(stepSegmentQueue))
		},
		stepJourneys: func() *gomock.Call {
			return h.erasure.EXPECT().DeleteJourneys(ctx, ws, deletedContactID).Return(failure(stepJourneys))
		},
		stepEngagement: func() *gomock.Call {
			return h.erasure.EXPECT().DeleteEngagement(ctx, ws, deletedContactID).Return(failure(stepEngagement))
		},
		stepQueueAgain: func() *gomock.Call {
			return h.queue.EXPECT().DeleteForContact(ctx, ws, gone).Return(int64(0), failure(stepQueueAgain))
		},
		stepHistoryAgain: func() *gomock.Call {
			return h.history.EXPECT().DeleteForContact(ctx, ws, gone).Return(failure(stepHistoryAgain))
		},
		stepInboundAgain: func() *gomock.Call {
			return h.inbound.EXPECT().DeleteForContact(ctx, ws, gone).Return(failure(stepInboundAgain))
		},
		stepWebhookDeliveries: func() *gomock.Call {
			return h.erasure.EXPECT().DeleteWebhookDeliveries(ctx, ws, gone).Return(int64(0), failure(stepWebhookDeliveries))
		},
		stepWebAnalytics: func() *gomock.Call {
			return h.web.EXPECT().AnonymizeContact(ctx, ws, gone).Return(failure(stepWebAnalytics))
		},
		stepCloseRequest: func() *gomock.Call {
			return h.erasure.EXPECT().CloseRequest(ctx, ws, deletionRequestID).Return(failure(stepCloseRequest))
		},
	}
	var calls []*gomock.Call
	for step, expect := range steps {
		calls = append(calls, expect())
		if step == failAt {
			break
		}
	}
	return calls
}

func (h *deletionHarness) contact() *domain.Contact {
	return &domain.Contact{ID: deletedContactID, Email: deletedEmail}
}

func TestContactService_DeleteContact(t *testing.T) {
	// The order is the assertion. The request comes first, since it is what keeps the id
	// and the address once the row is gone. Queued mail goes next: it is the only step that
	// stops an email from being sent. The contact row goes before the rows that belong to
	// it, so that a write waiting on its lock finds no contact. Segment memberships go
	// before the timeline, since leaving a segment writes a timeline entry, and the segment
	// queue after it, since that entry queues the contact. The request is removed last.
	for _, forget := range []bool{false, true} {
		t.Run(fmt.Sprintf("by email, every step in order, forget opt-outs %v", forget), func(t *testing.T) {
			h := newDeletionHarness(t)
			h.authenticated()
			calls := []*gomock.Call{h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(h.contact(), nil)}
			gomock.InOrder(append(calls, h.expectDeletion(forget, deletedEmail, -1)...)...)

			require.NoError(t, h.service.DeleteContact(h.ctx, deletionWorkspace,
				domain.ContactDesignation{Email: " Test@Example.com "}, domain.DeleteContactOptions{ForgetOptOuts: forget}))
		})
	}

	t.Run("by id, the contact is read by its id in lower case", func(t *testing.T) {
		h := newDeletionHarness(t)
		record := domain.NewAuditRecord("", "", "")
		h.ctx = domain.WithAuditRecord(h.ctx, record)
		h.authenticated()
		calls := []*gomock.Call{h.contacts.EXPECT().GetContactByID(h.ctx, deletionWorkspace, deletedContactID).Return(h.contact(), nil)}
		gomock.InOrder(append(calls, h.expectDeletion(false, deletedEmail, -1)...)...)

		require.NoError(t, h.service.DeleteContact(h.ctx, deletionWorkspace,
			domain.ContactDesignation{ContactID: "0190A1B2-0000-7000-8000-0000000000D1"}, domain.DeleteContactOptions{}))

		// The audit record keeps the address the deleted contact held, and its id.
		event, _ := record.Finalize(200)
		assert.Equal(t, domain.AuditTargetContact, event.TargetType)
		assert.Equal(t, deletedEmail, event.TargetID)
		assert.Equal(t, deletedContactID, event.Metadata[domain.AuditContactIDKey])
	})

	t.Run("by id with the email the contact holds, whatever its case", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		calls := []*gomock.Call{h.contacts.EXPECT().GetContactByID(h.ctx, deletionWorkspace, deletedContactID).Return(h.contact(), nil)}
		gomock.InOrder(append(calls, h.expectDeletion(false, deletedEmail, -1)...)...)

		require.NoError(t, h.service.DeleteContact(h.ctx, deletionWorkspace,
			domain.ContactDesignation{ContactID: deletedContactID, Email: "TEST@example.com"}, domain.DeleteContactOptions{}))
	})

	t.Run("by id with an email the contact does not hold: a conflict, and nothing is written", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		h.contacts.EXPECT().GetContactByID(h.ctx, deletionWorkspace, deletedContactID).Return(h.contact(), nil)

		err := h.service.DeleteContact(h.ctx, deletionWorkspace,
			domain.ContactDesignation{ContactID: deletedContactID, Email: "other@example.com"}, domain.DeleteContactOptions{})
		var conflict *domain.ErrContactIdentityConflict
		require.ErrorAs(t, err, &conflict)
		assert.True(t, conflict.RenameRefused)
		assert.Equal(t, deletedContactID, conflict.Lookup.ByID)
	})

	t.Run("a contact renamed since it was read is erased at the address it held when its row went", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		calls := []*gomock.Call{h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(h.contact(), nil)}
		// expectDeletion expects the second pass, the webhook deliveries and the web rows
		// at the address the contact row was deleted with.
		gomock.InOrder(append(calls, h.expectDeletion(false, "renamed@example.com", -1)...)...)

		require.NoError(t, h.service.DeleteContact(h.ctx, deletionWorkspace,
			domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{}))
	})

	t.Run("authentication error", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.auth.EXPECT().AuthenticateUserForWorkspace(h.ctx, deletionWorkspace).Return(h.ctx, nil, nil, fmt.Errorf("auth error"))

		err := h.service.DeleteContact(h.ctx, deletionWorkspace, domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to authenticate user")
	})

	t.Run("a member who cannot write contacts is refused", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.auth.EXPECT().AuthenticateUserForWorkspace(h.ctx, deletionWorkspace).Return(h.ctx, &domain.User{}, &domain.UserWorkspace{
			UserID: "user123", WorkspaceID: deletionWorkspace, Role: "member",
			Permissions: domain.UserPermissions{domain.PermissionResourceContacts: {Read: true}},
		}, nil)

		err := h.service.DeleteContact(h.ctx, deletionWorkspace, domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{})
		var denied *domain.PermissionError
		require.ErrorAs(t, err, &denied)
	})

	t.Run("a contact that cannot be read stops the deletion", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(nil, errors.New("db down"))

		err := h.service.DeleteContact(h.ctx, deletionWorkspace, domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get contact")
	})

	t.Run("without an erasure repository nothing is deleted", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		h.service.SetErasureRepository(nil)

		err := h.service.DeleteContact(h.ctx, deletionWorkspace, domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "erasure repository is not configured")
	})
}

// A step that fails stops the deletion there: reporting a contact as erased while a copy of
// its address survives is what the whole sequence exists to prevent. The request is not
// removed, so a new call, or the daily run once the contact row is gone, finishes it.
func TestContactService_DeleteContactStopsAtTheStepThatFails(t *testing.T) {
	cases := []struct {
		step int
		want string
	}{
		{stepOpenRequest, "failed to write the erasure request"},
		{stepQueue, "failed to delete queued emails"},
		{stepHistory, "failed to delete message history"},
		{stepInbound, "failed to delete webhook events"},
		{stepContactRow, "failed to delete contact"},
		{stepRequestAge, "boom"},
		{stepCustomEvents, "failed to delete custom events"},
		{stepSegments, "failed to delete contact segments"},
		{stepTimeline, "failed to delete contact timeline"},
		{stepSegmentQueue, "failed to remove contact from the segment queue"},
		{stepJourneys, "failed to delete automation journeys"},
		{stepEngagement, "failed to delete contact engagement"},
		{stepQueueAgain, "failed to delete queued emails"},
		{stepHistoryAgain, "failed to delete message history"},
		{stepInboundAgain, "failed to delete webhook events"},
		{stepWebhookDeliveries, "failed to delete webhook deliveries"},
		{stepWebAnalytics, "failed to anonymize web analytics rows"},
		{stepCloseRequest, "failed to remove the erasure request"},
	}
	require.Len(t, cases, stepCount, "every step of the deletion has its failure case")

	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			h := newDeletionHarness(t)
			h.authenticated()
			calls := []*gomock.Call{h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(h.contact(), nil)}
			// The steps after the one that fails are not expected: the mock refuses them.
			gomock.InOrder(append(calls, h.expectDeletion(false, deletedEmail, tc.step)...)...)

			err := h.service.DeleteContact(h.ctx, deletionWorkspace, domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// expectErasure expects what finishes an erasure request whose contact row is gone, in
// order: the rows that belong to the contact by its id when the request names one, the
// rows kept by address, then the removal of the request.
func (h *deletionHarness) expectErasure(request domain.ErasureRequest) []*gomock.Call {
	calls := h.expectPass(request, true)
	return append(calls, h.erasure.EXPECT().CloseRequest(h.ctx, deletionWorkspace, request.ID).Return(nil))
}

// expectPass expects the same without the removal of the request.
func (h *deletionHarness) expectPass(request domain.ErasureRequest, settled bool) []*gomock.Call {
	ctx, ws := h.ctx, deletionWorkspace
	calls := []*gomock.Call{h.erasure.EXPECT().RequestIsSettled(ctx, ws, request.ID).Return(settled, nil)}
	if request.ContactID != "" {
		calls = append(calls,
			h.customEvents.EXPECT().DeleteForEmail(ctx, ws, request.ContactID).Return(nil),
			h.segments.EXPECT().DeleteForEmail(ctx, ws, request.ContactID).Return(nil),
			h.timeline.EXPECT().DeleteForEmail(ctx, ws, request.ContactID).Return(nil),
			h.segmentQueue.EXPECT().RemoveFromQueue(ctx, ws, request.ContactID).Return(nil),
			h.erasure.EXPECT().DeleteJourneys(ctx, ws, request.ContactID).Return(nil),
			h.erasure.EXPECT().DeleteEngagement(ctx, ws, request.ContactID).Return(nil),
		)
	}
	scope := domain.ErasureScope{ContactID: request.ContactID, Email: request.Email}
	return append(calls,
		h.queue.EXPECT().DeleteForContact(ctx, ws, scope).Return(int64(0), nil),
		h.history.EXPECT().DeleteForContact(ctx, ws, scope).Return(nil),
		h.inbound.EXPECT().DeleteForContact(ctx, ws, scope).Return(nil),
		h.erasure.EXPECT().DeleteWebhookDeliveries(ctx, ws, scope).Return(int64(0), nil),
		h.web.EXPECT().AnonymizeContact(ctx, ws, scope).Return(nil),
	)
}

func TestContactService_DeleteContactThatIsGone(t *testing.T) {
	notFound := fmt.Errorf("failed to get contact: %w", domain.ErrContactNotFound)
	withID := domain.ErasureRequest{ID: deletionRequestID, Email: deletedEmail, ContactID: deletedContactID}
	addressOnly := domain.ErasureRequest{ID: "0190a1b2-0000-7000-8000-0000000000e2", Email: deletedEmail}

	t.Run("by id, a deletion that stopped after the contact row is finished from its request", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		designation := domain.ContactDesignation{ContactID: deletedContactID}
		calls := []*gomock.Call{
			h.contacts.EXPECT().GetContactByID(h.ctx, deletionWorkspace, deletedContactID).Return(nil, notFound),
			h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, designation).Return([]domain.ErasureRequest{withID}, nil),
		}
		gomock.InOrder(append(calls, h.expectErasure(withID)...)...)

		require.NoError(t, h.service.DeleteContact(h.ctx, deletionWorkspace, designation, domain.DeleteContactOptions{}))
	})

	t.Run("by id with forget_opt_outs, a contact that is gone is not found, and its request is finished without forgetting", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		designation := domain.ContactDesignation{ContactID: deletedContactID}
		h.contacts.EXPECT().GetContactByID(h.ctx, deletionWorkspace, deletedContactID).Return(nil, notFound)
		h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, designation).Return([]domain.ErasureRequest{withID}, nil)
		gomock.InOrder(h.expectErasure(withID)...)

		err := h.service.DeleteContact(h.ctx, deletionWorkspace, designation, domain.DeleteContactOptions{ForgetOptOuts: true})
		assert.ErrorIs(t, err, domain.ErrContactNotFound)
	})

	// Another call deleted the contact between the read and the lock, and kept its opt-outs.
	for _, designation := range []domain.ContactDesignation{{ContactID: deletedContactID}, {Email: deletedEmail}} {
		t.Run(fmt.Sprintf("forget_opt_outs behind another deletion, by id %v", designation.ContactID != ""), func(t *testing.T) {
			h := newDeletionHarness(t)
			h.authenticated()
			alive := domain.ErasureScope{ContactID: deletedContactID, Email: deletedEmail, ContactAlive: true}
			if designation.ContactID != "" {
				h.contacts.EXPECT().GetContactByID(h.ctx, deletionWorkspace, deletedContactID).Return(h.contact(), nil)
			} else {
				h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(h.contact(), nil)
			}
			calls := []*gomock.Call{
				h.erasure.EXPECT().OpenRequest(h.ctx, deletionWorkspace, deletedContactID, deletedEmail).Return(&withID, nil),
				h.queue.EXPECT().DeleteForContact(h.ctx, deletionWorkspace, alive).Return(int64(0), nil),
				h.history.EXPECT().DeleteForContact(h.ctx, deletionWorkspace, alive).Return(nil),
				h.inbound.EXPECT().DeleteForContact(h.ctx, deletionWorkspace, alive).Return(nil),
				h.erasure.EXPECT().DeleteContact(h.ctx, deletionWorkspace, withID, true, domain.OptOutHashSourceDelete).Return(deletedEmail, false, nil),
				h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, designation).Return([]domain.ErasureRequest{withID}, nil),
			}
			if designation.ContactID == "" {
				calls = append(calls, h.erasure.EXPECT().ForgetOptOutHashes(h.ctx, deletionWorkspace, deletedEmail).Return(nil))
			}
			calls = append(calls, h.expectErasure(withID)...)
			gomock.InOrder(calls...)

			err := h.service.DeleteContact(h.ctx, deletionWorkspace, designation, domain.DeleteContactOptions{ForgetOptOuts: true})
			if designation.ContactID == "" {
				require.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, domain.ErrContactNotFound)
			}
		})
	}

	t.Run("by id, a contact that neither exists nor left a request is not found, and nothing is written", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		designation := domain.ContactDesignation{ContactID: deletedContactID}
		h.contacts.EXPECT().GetContactByID(h.ctx, deletionWorkspace, deletedContactID).Return(nil, notFound)
		h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, designation).Return(nil, nil)

		// Even with forget_opt_outs: an id names no address whose hashes could be forgotten.
		err := h.service.DeleteContact(h.ctx, deletionWorkspace, designation, domain.DeleteContactOptions{ForgetOptOuts: true})
		assert.ErrorIs(t, err, domain.ErrContactNotFound)
	})

	t.Run("by an address nobody holds, every request left at it is finished, and no other is written", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		designation := domain.ContactDesignation{Email: deletedEmail}
		calls := []*gomock.Call{
			h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(nil, errors.New("contact not found")),
			h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, designation).Return([]domain.ErasureRequest{withID, addressOnly}, nil),
		}
		calls = append(calls, h.expectErasure(withID)...)
		gomock.InOrder(append(calls, h.expectErasure(addressOnly)...)...)

		require.NoError(t, h.service.DeleteContact(h.ctx, deletionWorkspace, designation, domain.DeleteContactOptions{}))
	})

	t.Run("by an address nobody holds and with no request, what is kept at the address is erased through a new request", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		designation := domain.ContactDesignation{Email: deletedEmail}
		calls := []*gomock.Call{
			h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(nil, notFound),
			h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, designation).Return(nil, nil),
			h.erasure.EXPECT().OpenRequestForAddress(h.ctx, deletionWorkspace, deletedEmail).Return(&addressOnly, nil),
		}
		// A request that names no contact erases nothing by contact id.
		gomock.InOrder(append(calls, h.expectErasure(addressOnly)...)...)

		require.NoError(t, h.service.DeleteContact(h.ctx, deletionWorkspace, designation, domain.DeleteContactOptions{}))
	})

	for _, resumable := range []bool{false, true} {
		t.Run(fmt.Sprintf("forget_opt_outs forgets the hashes of the address named, request left there %v", resumable), func(t *testing.T) {
			h := newDeletionHarness(t)
			h.authenticated()
			designation := domain.ContactDesignation{Email: deletedEmail}
			calls := []*gomock.Call{h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(nil, notFound)}
			request := addressOnly
			if resumable {
				request = withID
				calls = append(calls,
					h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, designation).Return([]domain.ErasureRequest{withID}, nil),
					h.erasure.EXPECT().ForgetOptOutHashes(h.ctx, deletionWorkspace, deletedEmail).Return(nil))
			} else {
				calls = append(calls,
					h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, designation).Return(nil, nil),
					h.erasure.EXPECT().ForgetOptOutHashes(h.ctx, deletionWorkspace, deletedEmail).Return(nil),
					h.erasure.EXPECT().OpenRequestForAddress(h.ctx, deletionWorkspace, deletedEmail).Return(&addressOnly, nil))
			}
			gomock.InOrder(append(calls, h.expectErasure(request)...)...)

			require.NoError(t, h.service.DeleteContact(h.ctx, deletionWorkspace, designation, domain.DeleteContactOptions{ForgetOptOuts: true}))
		})
	}

	t.Run("requests that cannot be read stop the call", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(nil, notFound)
		h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, gomock.Any()).Return(nil, errors.New("boom"))

		err := h.service.DeleteContact(h.ctx, deletionWorkspace, domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to read the erasure requests")
	})

	t.Run("hashes that cannot be forgotten stop the call before anything is erased", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(nil, notFound)
		h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, gomock.Any()).Return([]domain.ErasureRequest{withID}, nil)
		h.erasure.EXPECT().ForgetOptOutHashes(h.ctx, deletionWorkspace, deletedEmail).Return(errors.New("boom"))

		err := h.service.DeleteContact(h.ctx, deletionWorkspace, domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{ForgetOptOuts: true})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to forget opt-out hashes")
	})

	t.Run("a request that cannot be written stops the call", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(nil, notFound)
		h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, gomock.Any()).Return(nil, nil)
		h.erasure.EXPECT().OpenRequestForAddress(h.ctx, deletionWorkspace, deletedEmail).Return(nil, errors.New("boom"))

		err := h.service.DeleteContact(h.ctx, deletionWorkspace, domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to write the erasure request")
	})

	t.Run("a request that fails keeps the ones after it for the next call", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.authenticated()
		h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(nil, notFound)
		h.erasure.EXPECT().ResumableRequests(h.ctx, deletionWorkspace, gomock.Any()).Return([]domain.ErasureRequest{addressOnly, withID}, nil)
		h.erasure.EXPECT().RequestIsSettled(h.ctx, deletionWorkspace, addressOnly.ID).Return(true, nil)
		h.queue.EXPECT().DeleteForContact(h.ctx, deletionWorkspace, addressOnly.Scope()).Return(int64(0), errors.New("boom"))

		err := h.service.DeleteContact(h.ctx, deletionWorkspace, domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete queued emails")
	})
}

// The retention run finishes a request in the order of a deletion, without authenticating
// and without touching list rows or opt-out hashes: any that exist at the address belong to
// a contact created since, and may be opt-outs the restore trigger just put back.
func TestContactService_EraseDeletedContact(t *testing.T) {
	withID := domain.ErasureRequest{ID: deletionRequestID, Email: "gone@example.com", ContactID: deletedContactID}

	t.Run("a request that names its contact", func(t *testing.T) {
		h := newDeletionHarness(t)
		gomock.InOrder(h.expectErasure(withID)...)
		require.NoError(t, h.service.EraseDeletedContact(h.ctx, deletionWorkspace, withID))
	})

	t.Run("a request too recent to be settled is erased and left for the next run", func(t *testing.T) {
		h := newDeletionHarness(t)
		gomock.InOrder(h.expectPass(withID, false)...)
		require.NoError(t, h.service.EraseDeletedContact(h.ctx, deletionWorkspace, withID))
	})

	t.Run("a request written before contacts had an id only erases by address", func(t *testing.T) {
		h := newDeletionHarness(t)
		request := domain.ErasureRequest{ID: deletionRequestID, Email: "gone@example.com"}
		gomock.InOrder(h.expectErasure(request)...)
		require.NoError(t, h.service.EraseDeletedContact(h.ctx, deletionWorkspace, request))
	})

	t.Run("a step that fails leaves the request in place", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.erasure.EXPECT().RequestIsSettled(h.ctx, deletionWorkspace, withID.ID).Return(true, nil)
		h.customEvents.EXPECT().DeleteForEmail(h.ctx, deletionWorkspace, deletedContactID).Return(nil)
		h.segments.EXPECT().DeleteForEmail(h.ctx, deletionWorkspace, deletedContactID).Return(nil)
		h.timeline.EXPECT().DeleteForEmail(h.ctx, deletionWorkspace, deletedContactID).Return(nil)
		h.segmentQueue.EXPECT().RemoveFromQueue(h.ctx, deletionWorkspace, deletedContactID).Return(nil)
		h.erasure.EXPECT().DeleteJourneys(h.ctx, deletionWorkspace, deletedContactID).Return(nil)
		h.erasure.EXPECT().DeleteEngagement(h.ctx, deletionWorkspace, deletedContactID).Return(nil)
		h.queue.EXPECT().DeleteForContact(h.ctx, deletionWorkspace, withID.Scope()).Return(int64(0), nil)
		h.history.EXPECT().DeleteForContact(h.ctx, deletionWorkspace, withID.Scope()).Return(nil)
		h.inbound.EXPECT().DeleteForContact(h.ctx, deletionWorkspace, withID.Scope()).Return(nil)
		h.erasure.EXPECT().DeleteWebhookDeliveries(h.ctx, deletionWorkspace, withID.Scope()).Return(int64(0), nil)
		h.web.EXPECT().AnonymizeContact(h.ctx, deletionWorkspace, withID.Scope()).Return(errors.New("partition locked"))

		err := h.service.EraseDeletedContact(h.ctx, deletionWorkspace, withID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to anonymize web analytics rows")
	})

	t.Run("without an erasure repository nothing is erased", func(t *testing.T) {
		h := newDeletionHarness(t)
		h.service.SetErasureRepository(nil)
		err := h.service.EraseDeletedContact(h.ctx, deletionWorkspace, withID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "erasure repository is not configured")
	})
}

// expectSendingPass expects the pass over a contact who is gone with the sending engine, without the webhook
// deliveries, and returns what the engine reports.
func (h *deletionHarness) expectSendingPass(engine *mocks.MockSendErasureRepository, request domain.ErasureRequest, settled, erased bool, err error) []*gomock.Call {
	ctx, ws, scope := h.ctx, deletionWorkspace, request.Scope()
	calls := []*gomock.Call{h.erasure.EXPECT().RequestIsSettled(ctx, ws, request.ID).Return(settled, nil)}
	if request.ContactID != "" {
		calls = append(calls,
			h.customEvents.EXPECT().DeleteForEmail(ctx, ws, request.ContactID).Return(nil), h.segments.EXPECT().DeleteForEmail(ctx, ws, request.ContactID).Return(nil),
			h.timeline.EXPECT().DeleteForEmail(ctx, ws, request.ContactID).Return(nil), h.segmentQueue.EXPECT().RemoveFromQueue(ctx, ws, request.ContactID).Return(nil),
			h.erasure.EXPECT().DeleteJourneys(ctx, ws, request.ContactID).Return(nil), h.erasure.EXPECT().DeleteEngagement(ctx, ws, request.ContactID).Return(nil))
	}
	calls = append(calls, h.queue.EXPECT().DeleteForContact(ctx, ws, scope).Return(int64(0), nil), engine.EXPECT().EraseContactEmails(ctx, ws, scope).Return(erased, err))
	if err != nil {
		return calls
	}
	return append(calls, h.inbound.EXPECT().DeleteForContact(ctx, ws, scope).Return(nil))
}

func newSendingDeletionHarness(t *testing.T) (*deletionHarness, *mocks.MockSendErasureRepository) {
	t.Helper()
	h := newDeletionHarness(t)
	engine := mocks.NewMockSendErasureRepository(gomock.NewController(t))
	h.service.SetSendErasureRepository(engine)
	return h, engine
}

func TestContactService_DeleteContactWithTheSendingEngine(t *testing.T) {
	request := domain.ErasureRequest{ID: deletionRequestID, Email: deletedEmail, ContactID: deletedContactID}
	alive := domain.ErasureScope{ContactID: deletedContactID, Email: deletedEmail, ContactAlive: true}
	// The emails that wait end first. The messages are emptied once the contact row is gone, and not before: the
	// mock of the history expects nothing.
	expect := func(h *deletionHarness, engine *mocks.MockSendErasureRepository, erased bool) []*gomock.Call {
		ctx, ws := h.ctx, deletionWorkspace
		h.authenticated()
		calls := []*gomock.Call{
			h.contacts.EXPECT().GetContactByEmail(ctx, ws, deletedEmail).Return(h.contact(), nil),
			h.erasure.EXPECT().OpenRequest(ctx, ws, deletedContactID, deletedEmail).Return(&request, nil),
			engine.EXPECT().EndContactEmails(ctx, ws, alive).Return(nil),
			h.queue.EXPECT().DeleteForContact(ctx, ws, alive).Return(int64(0), nil),
			h.inbound.EXPECT().DeleteForContact(ctx, ws, alive).Return(nil),
			h.erasure.EXPECT().DeleteContact(ctx, ws, request, false, domain.OptOutHashSourceDelete).Return(deletedEmail, true, nil),
		}
		calls = append(calls, h.expectSendingPass(engine, request, true, erased, nil)...)
		return append(calls,
			h.erasure.EXPECT().DeleteWebhookDeliveries(ctx, ws, request.Scope()).Return(int64(0), nil),
			h.web.EXPECT().AnonymizeContact(ctx, ws, request.Scope()).Return(nil))
	}
	remove := func(h *deletionHarness) error {
		return h.service.DeleteContact(h.ctx, deletionWorkspace, domain.ContactDesignation{Email: deletedEmail}, domain.DeleteContactOptions{})
	}
	t.Run("everything is erased", func(t *testing.T) {
		h, engine := newSendingDeletionHarness(t)
		calls := expect(h, engine, true)
		gomock.InOrder(append(calls, h.erasure.EXPECT().CloseRequest(h.ctx, deletionWorkspace, request.ID).Return(nil))...)
		require.NoError(t, remove(h))
	})
	t.Run("an email is leaving: the request stays", func(t *testing.T) {
		h, engine := newSendingDeletionHarness(t)
		gomock.InOrder(expect(h, engine, false)...)
		require.NoError(t, remove(h))
	})
	t.Run("the workspace is being upgraded: nothing is deleted", func(t *testing.T) {
		h, engine := newSendingDeletionHarness(t)
		h.authenticated()
		h.contacts.EXPECT().GetContactByEmail(h.ctx, deletionWorkspace, deletedEmail).Return(h.contact(), nil)
		h.erasure.EXPECT().OpenRequest(h.ctx, deletionWorkspace, deletedContactID, deletedEmail).Return(&request, nil)
		engine.EXPECT().EndContactEmails(h.ctx, deletionWorkspace, alive).Return(domain.ErrSendingBusy)
		require.ErrorIs(t, remove(h), domain.ErrSendingBusy)
	})
}

func TestContactService_EraseDeletedContacts(t *testing.T) {
	first := domain.ErasureRequest{ID: "a", Email: "a@example.com", ContactID: deletedContactID}
	second := domain.ErasureRequest{ID: "b", Email: "b@example.com"}
	third := domain.ErasureRequest{ID: "c", Email: "c@example.com"}
	boom := errors.New("boom")

	t.Run("without the sending engine, one by one", func(t *testing.T) {
		h := newDeletionHarness(t)
		calls := h.expectErasure(first)
		calls = append(calls, h.erasure.EXPECT().RequestIsSettled(h.ctx, deletionWorkspace, second.ID).Return(false, boom))
		gomock.InOrder(append(calls, h.expectErasure(third)...)...)
		failures := h.service.EraseDeletedContacts(h.ctx, deletionWorkspace, []domain.ErasureRequest{first, second, third})
		require.Len(t, failures, 1)
		assert.ErrorIs(t, failures["b"], boom)
	})
	t.Run("the deliveries of all of them at once, before any request is removed", func(t *testing.T) {
		h, engine := newSendingDeletionHarness(t)
		ctx, ws := h.ctx, deletionWorkspace
		calls := append(h.expectSendingPass(engine, first, true, true, nil), h.web.EXPECT().AnonymizeContact(ctx, ws, first.Scope()).Return(nil))
		calls = append(calls, h.expectSendingPass(engine, second, true, true, boom)...)
		calls = append(append(calls, h.expectSendingPass(engine, third, false, true, nil)...), h.web.EXPECT().AnonymizeContact(ctx, ws, third.Scope()).Return(nil))
		gomock.InOrder(append(calls,
			h.erasure.EXPECT().DeleteWebhookDeliveriesOf(ctx, ws, []domain.ErasureScope{first.Scope(), third.Scope()}).Return(int64(1), nil),
			h.erasure.EXPECT().CloseRequest(ctx, ws, first.ID).Return(boom))...)
		failures := h.service.EraseDeletedContacts(ctx, ws, []domain.ErasureRequest{first, second, third})
		require.Len(t, failures, 2, "the third one is recent: it stays, and nothing failed")
		assert.ErrorIs(t, failures["a"], boom)
		assert.ErrorIs(t, failures["b"], boom)
	})
	t.Run("deliveries that cannot be deleted keep every request", func(t *testing.T) {
		h, engine := newSendingDeletionHarness(t)
		h.expectSendingPass(engine, second, true, true, nil)
		h.expectSendingPass(engine, third, true, false, nil)
		h.web.EXPECT().AnonymizeContact(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(2)
		h.erasure.EXPECT().DeleteWebhookDeliveriesOf(h.ctx, deletionWorkspace, gomock.Any()).Return(int64(0), boom)
		failures := h.service.EraseDeletedContacts(h.ctx, deletionWorkspace, []domain.ErasureRequest{second, third})
		assert.ErrorIs(t, failures["b"], boom)
		assert.ErrorIs(t, failures["c"], boom)
	})
	t.Run("nobody", func(t *testing.T) {
		h, _ := newSendingDeletionHarness(t)
		assert.Empty(t, h.service.EraseDeletedContacts(h.ctx, deletionWorkspace, nil))
	})
}
