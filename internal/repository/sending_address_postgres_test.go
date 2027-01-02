package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

var (
	sendingTestNow   = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	blockStep        = write(`INSERT INTO suppressions AS s`)
	countBounceStep  = write(`INSERT INTO soft_bounces`)
	liftStep         = write(`UPDATE suppressions SET active = false`)
	liftedAtText     = `SELECT lifted_at FROM suppressions`
	countedText      = `SELECT count(*), max(bounced_at) FROM soft_bounces`
	afterDeliverText = `DELETE FROM soft_bounces WHERE address_hash = $1 AND (message_id = $2 OR bounced_at <= $3)`
)

// lockAddressStep locks an address last delivered to, and last reset, so many minutes ago. A
// negative number is never.
func lockAddressStep(deliveredAgo, resetAgo int) sqlStep {
	at := func(minutes int) interface{} {
		if minutes < 0 {
			return nil
		}
		return minutesAgo(minutes)
	}
	return read(`INSERT INTO address_states AS a`, []byte("hash"), sendingTestNow, at(deliveredAgo), at(resetAgo))
}

func minutesAgo(minutes int) time.Time {
	return sendingTestNow.Add(-time.Duration(minutes) * time.Minute)
}

// aboutAnAddress runs a write about an address in a transaction of the engine.
func aboutAnAddress(write func(context.Context, *sql.Tx) error) func(*SendingRepository) error {
	return func(repo *SendingRepository) error {
		return repo.inTx(context.Background(), "ws", true, func(tx *sql.Tx) error { return write(context.Background(), tx) })
	}
}

func TestBlockAddress(t *testing.T) {
	block := func(at time.Time) func(*SendingRepository) error {
		return aboutAnAddress(func(ctx context.Context, tx *sql.Tx) error {
			return blockAddress(ctx, tx, "ada@example.test", domain.SuppressionCauseHardBounce, domain.SuppressionOriginProviderWebhook, at)
		})
	}
	before := []sqlStep{engineReady(), lockAddressStep(-1, -1)}
	requireAllOrNothing(t, with(before, read(liftedAtText, nil).empty(), blockStep), block(minutesAgo(5)))

	for name, tt := range map[string]struct {
		liftedAt interface{}
		blocks   bool
	}{
		"never lifted":              {nil, true},
		"lifted before":             {minutesAgo(6), true},
		"lifted at the same moment": {minutesAgo(5), false},
		"lifted since":              {minutesAgo(4), false},
	} {
		t.Run(name, func(t *testing.T) {
			steps := with(before, read(liftedAtText, tt.liftedAt))
			if tt.blocks {
				steps = with(steps, blockStep)
			}
			assert.NoError(t, runSending(t, true, steps, block(minutesAgo(5))))
		})
	}
	t.Run("without a date, it is a refusal of now", func(t *testing.T) {
		assert.NoError(t, runSending(t, true, with(before, read(liftedAtText, minutesAgo(1)), blockStep), block(time.Time{})))
	})
}

func TestCountSoftBounce(t *testing.T) {
	count := aboutAnAddress(func(ctx context.Context, tx *sql.Tx) error {
		return countSoftBounce(ctx, tx, "ada@example.test", "msg", minutesAgo(5))
	})
	fifth := []sqlStep{engineReady(), lockAddressStep(9, 8), countBounceStep, read(countedText, 5, minutesAgo(2)), blockStep}
	requireAllOrNothing(t, fifth, count)

	fourth := with(fifth[:3], read(countedText, 4, minutesAgo(2)))
	assert.NoError(t, runSending(t, true, fourth, count), "not enough of them")
	for name, lock := range map[string]sqlStep{
		"delivered since": lockAddressStep(4, -1), "delivered then": lockAddressStep(5, -1),
		"reset since": lockAddressStep(-1, 4), "reset then": lockAddressStep(9, 5),
	} {
		assert.NoError(t, runSending(t, true, []sqlStep{engineReady(), lock}, count), name)
	}
}

func TestRecordDelivery(t *testing.T) {
	deliver := aboutAnAddress(func(ctx context.Context, tx *sql.Tx) error {
		return recordDelivery(ctx, tx, "ada@example.test", "msg", domain.SendRoleMarketing, minutesAgo(5))
	})
	before := []sqlStep{engineReady(), lockAddressStep(5, -1)}
	requireAllOrNothing(t, with(before, read(afterDeliverText, 4, true, minutesAgo(1), "soft_bounce_threshold"), liftStep), deliver)
	requireAllOrNothing(t, with(before, read(afterDeliverText, 4, true, minutesAgo(5), "migration"), liftStep), deliver)
	assert.NoError(t, runSending(t, true, with(before, read(afterDeliverText, 0, true, minutesAgo(4), "migration")), deliver), "the upgrade blocked it since")
	assert.NoError(t, runSending(t, true, with(before, read(afterDeliverText, 0, false, nil, nil)), deliver), "nothing blocks the address")
	assert.NoError(t, runSending(t, true, with(before, read(afterDeliverText, 5, true, minutesAgo(1), "soft_bounce_threshold")), deliver), "enough of them came after")
}

// Requirements: SEND-024.
func TestLiftSuppression(t *testing.T) {
	lift := func(cause domain.SuppressionCause, want bool) func(*SendingRepository) error {
		return func(repo *SendingRepository) error {
			lifted, err := repo.LiftSuppression(context.Background(), "ws", "ada@example.test", cause, "user")
			assert.Equal(t, want && err == nil, lifted)
			return err
		}
	}
	before := []sqlStep{engineReady(), lockAddressStep(-1, -1)}
	requireAllOrNothing(t, with(before, write(`UPDATE address_states SET soft_bounce_reset_at = $2`), write(`DELETE FROM soft_bounces WHERE address_hash = $1`), liftStep),
		lift(domain.SuppressionCauseSoftBounce, true))
	requireAllOrNothing(t, with(before, liftStep), lift(domain.SuppressionCauseComplaint, true))
	assert.NoError(t, runSending(t, true, with(before, liftStep.empty()), lift(domain.SuppressionCauseHardBounce, false)), "it did not block the address")
}

func TestConcludeBlocksARefusedAddress(t *testing.T) {
	refused := domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseRecipientRefused, RefusedAddress: "ada@example.test"}
	conclude := func(repo *SendingRepository) error {
		return repo.Conclude(context.Background(), "ws", sendingTestClaim(), refused, nil)
	}
	blocks := []sqlStep{lockAddressStep(-1, -1), read(liftedAtText, nil).empty(), blockStep}
	requireAllOrNothing(t, with(with(heldSteps(), write(`WHERE id = $1 AND status = 'pending'`), write(`DELETE FROM send_requests`), write(`INSERT INTO outbox`)), blocks...), conclude)

	accepted := with(heldSteps(), write(`DELETE FROM send_requests`), write(`DELETE FROM send_request_inputs`))
	accepted[2] = read(lockTraceStep.text, "sent")
	require.ErrorIs(t, runSending(t, true, with(accepted, blocks...), conclude), domain.ErrSendAlreadyAccepted, "the refusal is about the address, not the email")
}
