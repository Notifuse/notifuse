package sending

import (
	"context"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// The reasons not to send an email again that are about its recipient, besides those of
// decision.CanRelaunch.
const (
	relaunchContactGone    = "contact_deleted"
	relaunchAddressChanged = "address_changed"
)

// Relaunch sends again an email that failed, with a new deadline and every attempt back. An
// email that may already have been taken by a provider goes to that provider only.
func (a *Admission) Relaunch(ctx context.Context, workspaceID, messageID string) (domain.DirectSendResult, error) {
	var role domain.SendRole
	var ambiguous bool
	writeCtx, cancel := context.WithTimeout(ctx, admissionTimeout)
	defer cancel()
	err := a.store.Relaunch(writeCtx, workspaceID, messageID, a.config.MaxWaiting, func(state domain.SendRelaunchState) (*domain.SendRequestPlan, error) {
		envelope, err := a.relaunchEnvelope(state, messageID)
		if err != nil {
			return nil, err
		}
		role, ambiguous = envelope.Role, state.Ambiguous
		request := requestOf(envelope, messageID)
		if state.Ambiguous {
			request.PinnedIntegrationID = state.IntegrationID
		}
		return &domain.SendRequestPlan{Request: request, Validity: envelope.Validity}, nil
	})
	if err != nil {
		return domain.DirectSendResult{}, a.busyWhenSlow(ctx, outOfTime(writeCtx, err))
	}
	a.announce(ctx, workspaceID, role)
	return domain.DirectSendResult{MessageID: messageID, Status: domain.MessageStatusPending, PossibleDuplicate: ambiguous}, nil
}

// relaunchEnvelope returns the envelope of an email that can be sent again, a
// *domain.ErrRelaunchRefused, or domain.ErrSendingBusy when only the queue is in the way.
func (a *Admission) relaunchEnvelope(state domain.SendRelaunchState, messageID string) (domain.SendEnvelope, error) {
	refusal := decision.CanRelaunch(decision.RelaunchRequest{
		Accepted: state.Accepted, Concluded: state.Concluded, HasInputs: state.HasInputs, ExternalIDFree: state.ExternalIDFree,
		DemoMode: a.config.DemoMode, Waiting: state.Waiting, Limit: a.config.MaxWaiting,
	})
	switch {
	case refusal == decision.RelaunchRefusedWhenBusy:
		return domain.SendEnvelope{}, domain.ErrSendingBusy
	case refusal != decision.RelaunchAllowed:
		return domain.SendEnvelope{}, &domain.ErrRelaunchRefused{Reason: string(refusal)}
	case state.ContactGone:
		return domain.SendEnvelope{}, &domain.ErrRelaunchRefused{Reason: relaunchContactGone}
	case state.AddressChanged:
		return domain.SendEnvelope{}, &domain.ErrRelaunchRefused{Reason: relaunchAddressChanged}
	}
	return openEnvelope(state.Envelope, messageID, append([]string{a.config.SecretKey}, a.config.PreviousSecretKeys...))
}
