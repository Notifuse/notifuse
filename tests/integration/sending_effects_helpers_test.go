package integration

import (
	"context"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// tellSent writes in the timeline and to the webhooks that an email the test put in the history
// left, as the sending engine does for its own.
func tellSent(t *testing.T, factory *testutil.TestDataFactory, workspaceID, messageID string) {
	t.Helper()
	db, err := factory.GetWorkspaceDB(workspaceID)
	require.NoError(t, err)
	for _, kind := range []domain.SendEffectKind{domain.SendEffectKindTimelineEvent, domain.SendEffectKindOutgoingWebhook} {
		mustExec(t, db, `INSERT INTO outbox (id, idempotency_key, kind, contact_id, payload)
			SELECT $1::uuid, $1::text, $2, m.contact_id, jsonb_build_object('message_id', m.id, 'event', 'sent', 'at', m.sent_at) FROM message_history m WHERE m.id = $3`,
			uuid.NewString(), kind, messageID)
	}
	require.NotZero(t, tellWhatWaits(t, factory, workspaceID))
}

// tellWhatWaits applies what the engine still has to write about the emails, and returns how many
// there were.
func tellWhatWaits(t *testing.T, factory *testutil.TestDataFactory, workspaceID string) int {
	t.Helper()
	sendings := repository.NewSendingRepository(factory.WorkspaceRepository())
	effects := claimTold(t, sendings, workspaceID)
	require.NoError(t, sendings.ApplyEffects(context.Background(), workspaceID, effects))
	return len(effects)
}

func claimTold(t *testing.T, sendings *repository.SendingRepository, workspaceID string) []domain.SendEffect {
	t.Helper()
	effects, err := sendings.ClaimEffects(context.Background(), workspaceID,
		[]domain.SendEffectKind{domain.SendEffectKindTimelineEvent, domain.SendEffectKindOutgoingWebhook}, 100)
	require.NoError(t, err)
	return effects
}
