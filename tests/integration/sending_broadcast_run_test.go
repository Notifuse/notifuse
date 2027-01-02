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

// Requirements: SEND-053.
func TestBroadcastEffectsReachTheirEnd(t *testing.T) {
	b := newSendingBench(t)
	b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello {{ contact.first_name }}`)
	b.addList("news", false)
	b.addSubscribers("news", 30)
	mustExec(t, b.db, `INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled) VALUES ('hook', 'hook', 'https://hooks.acme.test', 's', '{"event_types": ["broadcast.finished"]}', true)`)
	id := b.addBroadcast(testBroadcast{})
	require.NoError(t, b.index.WorkAdded(context.Background(), b.id, domain.SendRoleMarketing))
	b.start(sending.WorkerConfig{})

	b.eventually("the broadcast ends", func() bool { return b.broadcastField(id, "status") == "completed" })
	assert.Len(t, b.marketing.received(), 30)
	b.eventually("every effect is carried out", func() bool { return b.effectsLeft() == 0 })
	assert.Equal(t, "The letter|broadcast|"+id, queryString(t, b.db, `SELECT title || '|' || source || '|' || source_id FROM annotations`))
	assert.Equal(t, `{"sent": 30}`, queryString(t, b.db, `SELECT payload->>'emails' FROM webhook_deliveries WHERE event_type = 'broadcast.finished'`))
	b.requireConsistent()
}
