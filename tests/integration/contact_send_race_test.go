//go:build integration
// +build integration

package integration

import (
	"fmt"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An email is written for one contact. When that contact leaves its address and another
// contact takes it before the email goes out, the email is not sent: the new holder of the
// address would read what was written for someone else.
//
// The queue worker is stopped inside the statement that claims the email, so it has already
// read the entry, with the address the contact held then.
func TestQueuedMessageAfterAddressReuseIsNotSent(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	smtpServer := newQuotaSMTPServer(t, 0, nil)
	defer smtpServer.Close()
	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	integrationID := f.sendThrough(t, smtpServer)

	firstID, address := f.newContact(t, "first-holder")
	secondID, secondAddress := f.newContact(t, "second-holder")
	forFirst := f.queueEmail(t, integrationID, firstID, address)

	claim := holdRows(t, f.ctx, f.db, "email_queue", "UPDATE", textIs("OLD.id::text", forFirst.ID)+" AND NEW.status = 'processing'")
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(f.ctx))
	claim.waitHeld("the worker should stop while it claims the email")

	// The first contact moves, and the second one takes the address it left.
	status, body := f.rename(t, firstID, "moved-"+address)
	require.Equal(t, 200, status, body)
	status, body = f.rename(t, secondID, address)
	require.Equal(t, 200, status, body)
	forSecond := f.queueEmail(t, integrationID, secondID, address)

	require.Equal(t, 1, claim.held(), "the worker should still be stopped once the address has changed hands")
	claim.open()

	require.Eventually(t, func() bool {
		return f.count(t, `SELECT count(*) FROM email_queue WHERE id::text IN ($1, $2)`, forFirst.ID, forSecond.ID) == 0 &&
			f.count(t, `SELECT count(*) FROM message_history WHERE id = $1`, forSecond.MessageID) == 1
	}, 30*time.Second, 50*time.Millisecond, "both entries should leave the queue")

	assert.Equal(t, 1, smtpServer.deliveredTo(address), "the address gets the email of the contact that holds it, and that one alone")
	assert.Zero(t, smtpServer.deliveredTo("moved-"+address), "the email is not redirected to the new address either")
	assert.Zero(t, smtpServer.deliveredTo(secondAddress))
	assert.Zero(t, f.count(t, `SELECT count(*) FROM message_history WHERE id = $1`, forFirst.MessageID),
		"no message is recorded for an email that was not sent")
	assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM message_history WHERE id = $1 AND contact_id = $2::uuid AND contact_email = $3`,
		forSecond.MessageID, secondID, address))
}

// An email queued for a contact while that contact is being deleted, or once it is gone, is
// never sent. The first is removed by the deletion's second pass over the queue, the second
// by the worker when it finds no contact.
func TestEnqueueDuringDeleteSendsNothing(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	smtpServer := newQuotaSMTPServer(t, 0, nil)
	defer smtpServer.Close()
	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	integrationID := f.sendThrough(t, smtpServer)

	// Queued while the deletion runs. The deletion is stopped inside the statement that
	// empties the contact's messages: it has already emptied the queue, and the contact row
	// is still there, so the sender that queues now finds the contact.
	duringID, duringAddress := f.newContact(t, "during")
	f.leaveTrace(t, duringID, duringAddress)
	messages := holdRows(t, f.ctx, f.db, "message_history", "UPDATE", uuidIs("OLD.contact_id", duringID))
	type answer struct {
		status int
		body   string
	}
	deleted := make(chan answer, 1)
	go func() {
		status, body := f.delete(t, map[string]interface{}{"email": duringAddress})
		deleted <- answer{status, body}
	}()
	messages.waitHeld("the deletion should stop while it empties the messages")
	require.Zero(t, f.count(t, `SELECT count(*) FROM email_queue WHERE contact_id = $1::uuid`, duringID), "the first pass has emptied the queue")
	require.Equal(t, 1, f.count(t, `SELECT count(*) FROM contacts WHERE id = $1::uuid`, duringID))

	queuedDuring := f.queueEmail(t, integrationID, duringID, duringAddress)
	messages.open()
	got := <-deleted
	require.Equal(t, 200, got.status, got.body)
	assert.Zero(t, f.count(t, `SELECT count(*) FROM email_queue WHERE id::text = $1`, queuedDuring.ID),
		"the deletion removes what was queued while it ran")
	f.assertErased(t, duringID, duringAddress)

	// Queued once the contact is gone, by a sender that had read it before.
	afterID, afterAddress := f.newContact(t, "after")
	status, body := f.delete(t, map[string]interface{}{"contact_id": afterID})
	require.Equal(t, 200, status, body)
	queuedAfter := f.queueEmail(t, integrationID, afterID, afterAddress)

	// A contact that stays shows that the worker ran.
	stayingID, stayingAddress := f.newContact(t, "staying")
	control := f.queueEmail(t, integrationID, stayingID, stayingAddress)

	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(f.ctx))
	require.Eventually(t, func() bool {
		return smtpServer.deliveredTo(stayingAddress) == 1 &&
			f.count(t, `SELECT count(*) FROM email_queue WHERE id::text IN ($1, $2)`, queuedAfter.ID, control.ID) == 0
	}, 30*time.Second, 50*time.Millisecond, "the worker should send the email of the contact that stays, and drop the other")

	assert.Zero(t, smtpServer.deliveredTo(duringAddress))
	assert.Zero(t, smtpServer.deliveredTo(afterAddress))
	accepted, _ := smtpServer.counts()
	assert.Equal(t, 1, accepted)
	assert.Zero(t, f.count(t, `SELECT count(*) FROM message_history WHERE id IN ($1, $2)`, queuedDuring.MessageID, queuedAfter.MessageID))
	f.assertErased(t, afterID, afterAddress)
}

// A message written for a contact while that contact is being deleted keeps nothing of the
// contact. Whoever writes a message holds the contact row until the message is committed:
// the deletion waits for it, then empties it with the others, whether or not a retention
// policy is set (none is here). Only the anonymous row the statistics count stays.
func TestHistoryWriteDuringDeleteLeavesNoHistory(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	smtpServer := newQuotaSMTPServer(t, 0, nil)
	defer smtpServer.Close()
	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	integrationID := f.sendThrough(t, smtpServer)
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(f.ctx))

	type answer struct {
		status int
		body   string
	}
	// deleteWhileWriting starts the deletion once the writer is stopped inside its insert,
	// checks that the deletion waits for it, lets the writer finish and returns the
	// deletion's answer.
	assertAnonymous := func(t *testing.T, row messageRow) {
		t.Helper()
		assert.Equal(t, "DELETED_EMAIL", row.email)
		assert.Nil(t, row.contactID)
		assert.Equal(t, "{}", row.data)
		assert.Nil(t, row.statusInfo)
		assert.Nil(t, row.options)
		assert.Nil(t, row.attachments)
		assert.Nil(t, row.link)
	}
	deleteWhileWriting := func(t *testing.T, write *rowGate, contactID, address string) answer {
		t.Helper()
		write.waitHeld("the writer should stop inside the insert of its message")
		deleted := make(chan answer, 1)
		go func() {
			status, body := f.delete(t, map[string]interface{}{"email": address})
			deleted <- answer{status, body}
		}()
		require.Eventually(t, func() bool { return f.waitingOn("FROM contacts WHERE id = $1::uuid FOR UPDATE") == 1 },
			30*time.Second, 20*time.Millisecond, "the deletion should wait for the message being written")
		select {
		case got := <-deleted:
			t.Fatalf("the deletion finished while a message was being written: %d %s", got.status, got.body)
		default:
		}
		require.Zero(t, f.count(t, `SELECT count(*) FROM message_history WHERE contact_id = $1::uuid`, contactID),
			"the deletion's first pass ran before the message was committed")
		write.open()
		return <-deleted
	}

	t.Run("the queue worker records its send while the contact is being deleted", func(t *testing.T) {
		id, address := f.newContact(t, "queued")
		write := holdRows(t, f.ctx, f.db, "message_history", "INSERT", uuidIs("NEW.contact_id", id))
		entry := f.queueEmail(t, integrationID, id, address)

		got := deleteWhileWriting(t, write, id, address)
		require.Equal(t, 200, got.status, got.body)

		assert.Equal(t, 1, smtpServer.deliveredTo(address), "the email had been handed to the provider before the deletion started")
		require.Eventually(t, func() bool { return f.count(t, `SELECT count(*) FROM email_queue WHERE id::text = $1`, entry.ID) == 0 },
			10*time.Second, 50*time.Millisecond)
		assertAnonymous(t, f.message(t, entry.MessageID))
		assert.Zero(t, f.timelineOf(t, entry.MessageID))
		f.assertErased(t, id, address)
	})

	t.Run("a transactional send records its message while the contact is being deleted", func(t *testing.T) {
		template, err := suite.DataFactory.CreateTemplate(f.workspaceID, testutil.WithTemplateName("Receipt"), testutil.WithTemplateSubject("Your receipt"))
		require.NoError(t, err)
		notification, err := suite.DataFactory.CreateTransactionalNotification(f.workspaceID,
			testutil.WithTransactionalNotificationChannels(domain.ChannelTemplates{
				domain.TransactionalChannelEmail: domain.ChannelTemplate{TemplateID: template.ID},
			}))
		require.NoError(t, err)

		id, address := f.newContact(t, "receipt")
		write := holdRows(t, f.ctx, f.db, "message_history", "INSERT", uuidIs("NEW.contact_id", id))
		sent := make(chan answer, 1)
		go func() {
			resp, err := suite.APIClient.Post("/api/transactional.send", map[string]interface{}{
				"workspace_id": f.workspaceID,
				"notification": map[string]interface{}{
					"id": notification.ID, "contact": map[string]interface{}{"email": address}, "channels": []string{"email"},
				},
			})
			if err != nil {
				sent <- answer{0, err.Error()}
				return
			}
			body, _ := suite.APIClient.ReadBody(resp)
			_ = resp.Body.Close()
			sent <- answer{resp.StatusCode, body}
		}()

		got := deleteWhileWriting(t, write, id, address)
		require.Equal(t, 200, got.status, got.body)
		sending := <-sent
		require.Equal(t, 200, sending.status, fmt.Sprintf("transactional.send: %s", sending.body))

		var messageID string
		require.NoError(t, f.db.QueryRowContext(f.ctx,
			`SELECT id FROM message_history WHERE transactional_notification_id = $1`, notification.ID).Scan(&messageID))
		assertAnonymous(t, f.message(t, messageID))
		assert.Zero(t, f.timelineOf(t, messageID))
		f.assertErased(t, id, address)
	})
}
