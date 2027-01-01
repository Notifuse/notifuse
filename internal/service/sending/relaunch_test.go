package sending

import (
	"context"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

func relaunchable(t *testing.T) domain.SendRelaunchState {
	request := testRequest()
	request.ForcedIntegrationID = "forced"
	inputs := testInputs(request)
	inputs.Envelope.ForcedIntegrationID, inputs.Envelope.Validity = "forced", decision.MinValidity
	sealed, err := SealInputs(inputs, request.ID, testSecret)
	require.NoError(t, err)
	return domain.SendRelaunchState{Concluded: true, HasInputs: true, ExternalIDFree: true, Envelope: sealed.Envelope}
}

func (m *admissionMocks) relaunches(state domain.SendRelaunchState, plan **domain.SendRequestPlan) {
	m.store.EXPECT().Relaunch(gomock.Any(), testWorkspace, "msg1", gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _ string, _ int, decide func(domain.SendRelaunchState) (*domain.SendRequestPlan, error)) error {
			var err error
			*plan, err = decide(state)
			return err
		})
}

// Requirements: SEND-048, SEND-103.
func TestRelaunchGivesReasonsToRefuse(t *testing.T) {
	tests := []struct {
		reason string
		demo   bool
		change func(*domain.SendRelaunchState)
	}{
		{reason: "already_accepted", change: func(s *domain.SendRelaunchState) { s.Accepted = true }},
		{reason: "still_running", change: func(s *domain.SendRelaunchState) { s.Concluded = false }},
		{reason: "inputs_gone", change: func(s *domain.SendRelaunchState) { s.HasInputs = false }},
		{reason: "external_id_reused", change: func(s *domain.SendRelaunchState) { s.ExternalIDFree = false }},
		{reason: "demo_mode", demo: true, change: func(*domain.SendRelaunchState) {}},
		{reason: "contact_deleted", change: func(s *domain.SendRelaunchState) { s.ContactGone = true }},
		{reason: "address_changed", change: func(s *domain.SendRelaunchState) { s.AddressChanged = true }},
	}
	for _, tt := range tests {
		t.Run(tt.reason, func(t *testing.T) {
			m := newAdmissionMocks(t, AdmissionConfig{DemoMode: tt.demo})
			state := relaunchable(t)
			tt.change(&state)
			var plan *domain.SendRequestPlan
			m.relaunches(state, &plan)
			_, err := m.admission.Relaunch(context.Background(), testWorkspace, "msg1")
			var refused *domain.ErrRelaunchRefused
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, tt.reason, refused.Reason)
			assert.Nil(t, plan)
		})
	}
}

// Requirements: SEND-048.
func TestRelaunchIsToldToComeBackWhenTheQueueIsFull(t *testing.T) {
	m := newAdmissionMocks(t, AdmissionConfig{})
	state := relaunchable(t)
	state.Waiting = maxWaiting
	var plan *domain.SendRequestPlan
	m.relaunches(state, &plan)
	_, err := m.admission.Relaunch(context.Background(), testWorkspace, "msg1")
	require.ErrorIs(t, err, domain.ErrSendingBusy)
	assert.Nil(t, plan)
}

// Requirements: SEND-008.
func TestRelaunchStaysWhereTheEmailMayHaveBeenTaken(t *testing.T) {
	for _, ambiguous := range []bool{false, true} {
		m := newAdmissionMocks(t, AdmissionConfig{})
		state := relaunchable(t)
		state.Ambiguous, state.IntegrationID = ambiguous, "first"
		var plan *domain.SendRequestPlan
		m.relaunches(state, &plan)
		m.hints.EXPECT().WorkAdded(gomock.Any(), testWorkspace, domain.SendRoleTransactional).Return(nil)
		result, err := m.admission.Relaunch(context.Background(), testWorkspace, "msg1")
		require.NoError(t, err)
		assert.Equal(t, domain.DirectSendResult{MessageID: "msg1", Status: domain.MessageStatusPending, PossibleDuplicate: ambiguous}, result)
		assert.Equal(t, decision.MinValidity, plan.Validity)
		assert.Zero(t, plan.Request.Attempts)
		assert.Equal(t, "forced", plan.Request.ForcedIntegrationID)
		if ambiguous {
			assert.Equal(t, "first", plan.Request.RequiredIntegrationID())
		} else {
			assert.Equal(t, "forced", plan.Request.RequiredIntegrationID())
		}
	}
}
