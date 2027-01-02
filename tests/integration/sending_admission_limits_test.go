//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// newLimitedAdmission returns an admission that lets few emails wait.
func (b *sendingBench) newLimitedAdmission(builder sending.Builder, maxWaiting int) *sending.Admission {
	return sending.NewAdmission(b.repo, builder, b.workspaces, repository.NewTransactionalNotificationRepository(b.workspaces), b.index, b.log,
		sending.AdmissionConfig{SecretKey: sendingSecret, MaxWaiting: maxWaiting})
}

// admissionRows is everything an admission or a relaunch writes.
func (b *sendingBench) admissionRows() []string {
	b.t.Helper()
	return queryStrings(b.t, b.db, `SELECT 'contact ' || to_jsonb(c)::text FROM contacts c UNION ALL SELECT 'history ' || to_jsonb(m)::text FROM message_history m
		UNION ALL SELECT 'request ' || to_jsonb(q)::text FROM send_requests q UNION ALL SELECT 'inputs ' || to_jsonb(i)::text FROM send_request_inputs i ORDER BY 1`)
}

// Requirements: SEND-046.
func TestFullQueueAnswersOnlyTheKeysItKnows(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	const limit = 2
	admission := b.newLimitedAdmission(b.builder, limit)
	var first string
	for i := range limit {
		result, err := admission.Send(context.Background(), order("ada@example.test", fmt.Sprintf("order-%d", i)))
		require.NoError(t, err)
		if i == 0 {
			first = result.MessageID
		}
	}
	before := b.admissionRows()

	result, err := admission.Send(context.Background(), order("ada@example.test", "order-0"))
	require.NoError(t, err)
	assert.Equal(t, domain.DirectSendResult{MessageID: first, AlreadyKnown: true, Status: domain.MessageStatusPending}, result)
	_, err = admission.Send(context.Background(), order("grace@example.test", "order-new"))
	assert.ErrorIs(t, err, domain.ErrSendingBusy)
	assert.Equal(t, before, b.admissionRows(), "neither call writes anything")

	b.attempt()
	_, err = admission.Send(context.Background(), order("grace@example.test", "order-new"))
	assert.NoError(t, err, "a place is free")
	b.requireConsistent()
}

// Requirements: SEND-046.
func TestIdentifiersOfTwoContactsAreRefused(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.addContact("ada@example.test", "Ada")
	b.addContact("grace@example.test", "Grace")
	mustExec(t, b.db, `UPDATE contacts SET external_id = 'grace' WHERE email = 'grace@example.test'`)
	before := b.admissionRows()
	send := order("ada@example.test", "order-1")
	send.Contact.ExternalID = &domain.NullableString{String: "grace"}
	_, err := b.admission.Send(context.Background(), send)
	var conflict *domain.ErrContactIdentityConflict
	assert.ErrorAs(t, err, &conflict)
	assert.Equal(t, before, b.admissionRows())
}

// meetingAdmissionBuilder makes the builds wait for each other: their admissions have all counted what waits.
type meetingAdmissionBuilder struct {
	sending.Builder
	*rendezvous
}

func (m meetingAdmissionBuilder) Build(ctx context.Context, request sending.BuildRequest) (*sending.BuiltEmail, error) {
	m.meet()
	return m.Builder.Build(ctx, request)
}

// Requirements: SEND-136.
func TestCallsThatCountTogetherPassTheLimitByTheirNumber(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	const limit, calls = 2, 3
	for i := range limit - 1 {
		b.send(order(fmt.Sprintf("waiting-%d@example.test", i), ""))
	}
	counted := newRendezvous(t, "the calls that read the queue", calls)
	admission := b.newLimitedAdmission(meetingAdmissionBuilder{b.builder, counted}, limit)
	var answers []func() answer
	for i := range calls {
		answers = append(answers, b.sendInBackground(context.Background(), admission, order(fmt.Sprintf("caller-%d@example.test", i), "")))
	}
	for _, wait := range answers {
		assert.NoError(t, wait().err)
	}
	assert.Equal(t, limit+calls-1, b.requests(), "the limit, and the other calls of the same moment")
	b.requireConsistent()

	_, err := admission.Send(context.Background(), order("late@example.test", ""))
	assert.ErrorIs(t, err, domain.ErrSendingBusy)
	assert.Equal(t, limit+calls-1, b.requests())
}

// Requirements: SEND-157.
func TestAuthenticationHookSentAgainSendsAnotherEmail(t *testing.T) {
	b := newSendingBench(t)
	for _, source := range b.sources(b.admission) {
		if source.name != "authentication hook" {
			continue
		}
		require.NoError(t, source.ask())
		require.NoError(t, source.ask(), "the same event, signed again")
		assert.Equal(t, 2, b.requests())
		b.attempt()
		b.attempt()
		require.Len(t, b.transactional.received(), 2)
		for _, message := range b.transactional.received() {
			assert.Equal(t, []string{source.recipient}, message.Recipients)
		}
		b.requireConsistent()
		return
	}
	require.Fail(t, "no authentication hook")
}

// The write only moves the dates of the contact, which no caller gives.
//
// Requirements: SEND-047.
func TestCallerThatCannotWriteContactsChangesNone(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.addContact("ada@example.test", "Ada")
	mustExec(t, b.db, `UPDATE contacts SET external_id = 'ada'`)
	contacts := func() []string {
		return queryStrings(t, b.db, `SELECT (to_jsonb(c) - 'updated_at' - 'db_updated_at')::text FROM contacts c`)
	}
	before := contacts()

	send := named(order("ada@example.test", ""), "Changed")
	send.CanWriteContacts = false
	send.Contact.ExternalID = &domain.NullableString{String: "changed"}
	id := b.send(send)
	b.attempt()
	assert.Equal(t, "sent", b.status(id))
	require.Len(t, b.transactional.received(), 1)
	assert.Contains(t, b.transactional.received()[0].Data, "Subject: Order 42 for Ada")
	assert.Equal(t, before, contacts())
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contact_timeline WHERE kind = 'contact.updated' AND changes ? 'first_name'`))

	unnamed := order("", "")
	unnamed.CanWriteContacts = false
	unnamed.Contact.ExternalID = &domain.NullableString{String: "ada"}
	_, err := b.admission.Send(context.Background(), unnamed)
	assert.ErrorIs(t, err, domain.ErrContactEmailRequired)
	assert.Zero(t, b.requests())
	assert.Equal(t, before, contacts())
	b.requireConsistent()
}

// Requirements: SEND-044.
func TestTemplateThatDoesNotRenderCreatesNoEmail(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.addTemplate("broken", domain.TemplateCategoryTransactional, `Hello {% if %}`)
	mustExec(t, b.db, `UPDATE transactional_notifications SET channels = '{"email": {"template_id": "broken"}}'`)
	_, err := b.admission.Send(context.Background(), order("ada@example.test", "order-1"))
	var render *domain.TemplateRenderError
	assert.ErrorAs(t, err, &render)
	assert.Empty(t, b.admissionRows())
}

// Requirements: SEND-048, SEND-103.
func TestRefusedRelaunchWritesNothing(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	failed := b.failedOrder("order-1")
	waiting := b.send(order("ada@example.test", "order-2"))
	before := b.admissionRows()
	for name, tt := range map[string]struct {
		admission *sending.Admission
		id        string
		reason    string
	}{
		"an email still to be sent": {b.admission, waiting, "still_running"},
		"in demo mode":              {b.newAdmission(b.builder, b.index, true), failed, "demo_mode"},
		"a full queue":              {b.newLimitedAdmission(b.builder, 1), failed, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tt.admission.Relaunch(context.Background(), b.id, tt.id)
			if tt.reason == "" {
				assert.ErrorIs(t, err, domain.ErrSendingBusy)
			} else {
				requireRelaunchRefused(t, err, tt.reason)
			}
			assert.Equal(t, before, b.admissionRows())
		})
	}
	b.requireConsistent()
}
