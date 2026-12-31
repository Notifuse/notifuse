//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// blocks returns what blocks an address, or "".
func (b *sendingBench) blocks(address string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT COALESCE(string_agg(cause || ':' || origin, ',' ORDER BY cause), '') FROM suppressions
		WHERE address_hash = contact_opt_out_hash($1) AND active`, address)
}

func (b *sendingBench) lift(address string, cause domain.SuppressionCause) bool {
	b.t.Helper()
	lifted, err := b.repo.LiftSuppression(context.Background(), b.id, address, cause, "owner")
	require.NoError(b.t, err)
	return lifted
}

// Requirements: SEND-031.
func TestUnknownRecipientOverSMTPBlocksTheAddress(t *testing.T) {
	const refusedOverSMTP = "hard_bounce:smtp_rcpt_refusal"
	refuse := func(b *sendingBench, reply string) { b.transactional.onRecipient(func() string { return reply }) }

	t.Run("the recipient", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.send(order("Ada@example.test", ""))
		refuse(b, refusedForGood)
		b.attempt()
		assert.Equal(t, "failed:recipient_refused", b.status(id))
		assert.Equal(t, refusedOverSMTP, b.blocks("ada@example.test"))
		assert.Empty(t, queryStrings(t, b.db, `SELECT status FROM contact_lists`))
		b.requireConsistent()

		// Nothing goes there any more, until someone lifts it.
		b.transactional.onRecipient(nil)
		next := b.send(order("ada@example.test", ""))
		b.attempt()
		assert.Equal(t, "skipped:hard_bounce", b.status(next))
		assert.True(t, b.lift("ada@example.test", domain.SuppressionCauseHardBounce))
		assert.False(t, b.lift("ada@example.test", domain.SuppressionCauseHardBounce), "only once")
		last := b.send(order("ada@example.test", ""))
		b.attempt()
		assert.Equal(t, "sent", b.status(last))
	})

	t.Run("a copy", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		send := order("ada@example.test", "")
		send.EmailOptions.BCC = []string{"gone@example.test"}
		b.send(send)
		replies := &callsInOrder{}
		b.transactional.onRecipient(replies.reply("rcpt", "250 ok", refusedForGood))
		b.attempt()
		assert.Len(t, replies.list(), 2)
		assert.Equal(t, "", b.blocks("ada@example.test"))
		assert.Equal(t, refusedOverSMTP, b.blocks("gone@example.test"))
	})

	for reply, blocked := range map[string]string{
		"550 5.4.1 Recipient address rejected: Access denied": refusedOverSMTP,
		"550 5.7.1 blocked by policy":                         "",
		"550 5.1.8 bad sender":                                "",
	} {
		t.Run(reply, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.send(order("ada@example.test", ""))
			refuse(b, reply)
			b.attempt()
			assert.Equal(t, blocked, b.blocks("ada@example.test"))
		})
	}

	t.Run("while an earlier attempt turns out to be taken", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.ambiguousOrder("order-1")
		refuse(b, refusedForGood)
		answered := newBarrier(t, "the answer of the provider")
		sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
		attempt := inBackground(t, "the second attempt", func() { b.attempt() })
		answered.wait()
		require.NoError(t, b.learnAcceptance(id))
		answered.open()
		attempt()
		assert.Equal(t, "sent", b.status(id))
		assert.Equal(t, refusedOverSMTP, b.blocks("ada@example.test"))
		assert.Equal(t, 0, b.requests())
		b.requireConsistent()
	})
}
