package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

const readTargetsText = `WHERE (contact_id, list_id) IN (SELECT * FROM unnest($1::uuid[], $2::text[])) ORDER BY contact_id, list_id FOR UPDATE`

var (
	listSavepointStep   = write(`SAVEPOINT subscription`)
	endSubscriptionStep = read(`INSERT INTO contact_lists AS cl`, sendingTestNow)
	keepRefusalStep     = write(`INSERT INTO contact_opt_out_hashes AS o`)
	tellStep            = write(`INSERT INTO outbox`)
	markStep            = write(`UPDATE message_history SET unsubscribed_at = $2`)
	lockSubscriberStep  = read(`SELECT c.id, c.email FROM contacts c WHERE`, sendingTestContact, "ada@example.test")
	forgetRefusalStep   = write(`DELETE FROM contact_opt_out_hashes`)
)

func testUnsubscribe(change func(*domain.SendUnsubscribe)) domain.SendUnsubscribe {
	request := domain.SendUnsubscribe{Address: "ada@example.test", ListIDs: []string{"news"}, MessageID: "msg", EventID: "00000000-0000-4000-8000-0000000000ee"}
	if change != nil {
		change(&request)
	}
	return request
}

func unsubscribing(request domain.SendUnsubscribe, want *domain.SendUnsubscribed) func(*SendingRepository) error {
	return func(repo *SendingRepository) error {
		done, err := repo.Unsubscribe(context.Background(), "ws", request)
		if err == nil && want != nil && !assert.ObjectsAreEqual(*want, done) {
			return assert.AnError
		}
		return err
	}
}

// unsubscribeStarts are the steps of an unsubscribe by the holder of the address, up to the read of
// its subscription included.
func unsubscribeStarts(trace returnedTrace, status interface{}) []sqlStep {
	return []sqlStep{
		returnReady, registerStep(true, true, sendingTestContact),
		read(returnContactsText, sendingTestContact, "ada@example.test", true), trace.step(),
		read(readTargetsText, sendingTestContact, "news", status, false, nil),
	}
}

func TestUnsubscribeIsWrittenAtOnce(t *testing.T) {
	ended := &domain.SendUnsubscribed{Lists: []domain.SendUnsubscribedList{{ListID: "news", HolderEnded: true,
		Ended: []domain.ListUnsubscription{{ContactID: sendingTestContact, PreviousStatus: "active", At: sendingTestNow}}}}}
	nothing := &domain.SendUnsubscribed{}
	forNews := returnedTrace{list: "news"}
	absent := func(trace returnedTrace) []sqlStep {
		steps := unsubscribeStarts(trace, "active")
		steps[4] = steps[4].empty()
		return steps
	}
	nobody := []sqlStep{returnReady, read(registerText, true, true, nil, nil, sendingTestNow), returnedTrace{contact: "", list: "news"}.step()}
	known := []sqlStep{returnReady, registerStep(false, true, sendingTestContact)}

	for name, tt := range map[string]struct {
		steps []sqlStep
		want  *domain.SendUnsubscribed
	}{
		"a member":                   {with(unsubscribeStarts(forNews, "active"), listSavepointStep, endSubscriptionStep, markStep, tellStep), ended},
		"already told":               {with(unsubscribeStarts(returnedTrace{list: "news", unsubscribed: true}, "active"), listSavepointStep, endSubscriptionStep), ended},
		"already unsubscribed":       {with(unsubscribeStarts(forNews, "unsubscribed"), listSavepointStep, endSubscriptionStep, markStep, tellStep), nothing},
		"a bounce":                   {with(unsubscribeStarts(forNews, "bounced"), listSavepointStep, endSubscriptionStep, markStep, tellStep), nothing},
		"targeted, but not on it":    {with(absent(forNews), listSavepointStep, endSubscriptionStep, markStep, tellStep), nothing},
		"not on it":                  {with(absent(returnedTrace{list: "promo"}), keepRefusalStep, markStep, tellStep), nothing},
		"nobody has the address":     {with(nobody, keepRefusalStep, markStep, tellStep), nothing},
		"an event already applied":   {known, nothing},
		"subscribed again meanwhile": {with(unsubscribeStarts(forNews, "active"), listSavepointStep, endSubscriptionStep.empty(), markStep, tellStep), nothing},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, runSending(t, true, tt.steps, unsubscribing(testUnsubscribe(nil), tt.want)))
			for i, step := range tt.steps {
				failed := append(append([]sqlStep{}, tt.steps[:i]...), step.failing(errSendingTest))
				err := runSending(t, false, failed, unsubscribing(testUnsubscribe(nil), nil))
				assert.ErrorIs(t, err, errSendingTest, step.text)
				assert.ErrorIs(t, err, domain.ErrSendReturnRetry, step.text)
			}
		})
	}
}

func TestUnsubscribeFromTheEmailOfADeletedContactOnlyKeepsTheRefusal(t *testing.T) {
	steps := []sqlStep{returnReady, registerStep(true, true, nil), read(returnContactsText, nil, nil, nil).empty(), returnedTrace{list: "news", status: "pending"}.step(), keepRefusalStep}
	require.NoError(t, runSending(t, true, steps, unsubscribing(testUnsubscribe(nil), &domain.SendUnsubscribed{})))
}

func TestLateUnsubscribeLeavesANewerSubscription(t *testing.T) {
	steps := unsubscribeStarts(returnedTrace{list: "news"}, "active")
	steps[4] = read(readTargetsText, sendingTestContact, "news", "active", false, minutesAgo(2))
	request := testUnsubscribe(func(u *domain.SendUnsubscribe) { u.At = minutesAgo(5) })
	assert.NoError(t, runSending(t, true, steps, unsubscribing(request, &domain.SendUnsubscribed{})))
}

func TestUnsubscribeThatAListRefusesIsKeptBesideIt(t *testing.T) {
	broken := endSubscriptionStep.failing(&pq.Error{Code: "42703", Message: "ada@example.test"})
	steps := with(unsubscribeStarts(returnedTrace{list: "news"}, "active"), listSavepointStep, broken, write(`ROLLBACK TO SAVEPOINT subscription`), keepRefusalStep, markStep, tellStep)
	require.NoError(t, runSending(t, true, steps, func(repo *SendingRepository) error {
		done, err := repo.Unsubscribe(context.Background(), "ws", testUnsubscribe(nil))
		assert.Empty(t, done.Lists)
		if assert.Error(t, done.KeptAside) {
			assert.Contains(t, done.KeptAside.Error(), "42703")
			assert.NotContains(t, done.KeptAside.Error(), "ada@example.test")
		}
		return err
	}))

	for i := 6; i < len(steps); i++ {
		if steps[i].err == nil {
			failed := append(append([]sqlStep{}, steps[:i]...), steps[i].failing(errSendingTest))
			assert.ErrorIs(t, runSending(t, false, failed, unsubscribing(testUnsubscribe(nil), nil)), errSendingTest, steps[i].text)
		}
	}
}

// attempts runs call against several transactions.
type sendingAttempt struct {
	commits bool
	steps   []sqlStep
}

func runSendingAttempts(t *testing.T, attempts []sendingAttempt, call func(*SendingRepository) error) error {
	t.Helper()
	repo, mock := newSendingTestRepository(t)
	for _, attempt := range attempts {
		mock.ExpectBegin()
		for _, step := range attempt.steps {
			step.expect(mock)
		}
		if attempt.commits {
			mock.ExpectCommit()
		} else {
			mock.ExpectRollback()
		}
	}
	err := call(repo)
	require.NoError(t, mock.ExpectationsWereMet())
	return err
}

// Requirements: SEND-126.
func TestUnsubscribeByALinkWaitsThenKeepsTheRefusal(t *testing.T) {
	starts := unsubscribeStarts(returnedTrace{list: "news"}, "active")
	found, trace := read(findContactStep.text, sendingTestContact, sendingTestContact, sendingTestNow), starts[3]
	locked := sendingAttempt{steps: []sqlStep{returnReady, found, read(returnContactsText, nil).failing(&pq.Error{Code: "55P03", Message: "ada@example.test"})}}
	unlockedTrace := trace
	unlockedTrace.text = `FROM message_history WHERE id = $1`
	aside := []sqlStep{
		returnReady, found, read(`FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id`, sendingTestContact, "ada@example.test", true), unlockedTrace,
		read(`ORDER BY contact_id, list_id`, sendingTestContact, "news", "active", false, nil), keepRefusalStep,
	}
	link := testUnsubscribe(func(u *domain.SendUnsubscribe) { u.EventID = "" })

	t.Run("the lock is freed", func(t *testing.T) {
		written := with([]sqlStep{returnReady, found, starts[2], trace, starts[4]}, listSavepointStep, endSubscriptionStep, markStep, tellStep)
		assert.NoError(t, runSendingAttempts(t, []sendingAttempt{locked, {commits: true, steps: written}}, unsubscribing(link, nil)))
	})
	t.Run("it never is", func(t *testing.T) {
		require.NoError(t, runSendingAttempts(t, []sendingAttempt{locked, locked, locked, {commits: true, steps: aside}}, func(repo *SendingRepository) error {
			done, err := repo.Unsubscribe(context.Background(), "ws", link)
			assert.Empty(t, done.Lists)
			assert.ErrorIs(t, done.KeptAside, domain.ErrSendReturnRetry)
			return err
		}))
	})
	t.Run("nothing can be kept", func(t *testing.T) {
		for i, step := range aside {
			failed := append(append([]sqlStep{}, aside[:i]...), step.failing(errSendingTest))
			err := runSendingAttempts(t, []sendingAttempt{locked, locked, locked, {steps: failed}}, unsubscribing(link, nil))
			assert.ErrorIs(t, err, errSendingTest, step.text)
		}
	})
	t.Run("a provider sends its event again", func(t *testing.T) {
		once := sendingAttempt{steps: with(starts[:2], locked.steps[2])}
		assert.ErrorIs(t, runSendingAttempts(t, []sendingAttempt{once}, unsubscribing(testUnsubscribe(nil), nil)), domain.ErrSendReturnRetry)
	})
	t.Run("the workspace is being upgraded", func(t *testing.T) {
		draining := sendingAttempt{steps: []sqlStep{read(returnReadyText, 1, "draining")}}
		assert.ErrorIs(t, runSendingAttempts(t, []sendingAttempt{draining}, unsubscribing(link, nil)), domain.ErrSendingDraining)
	})
}

func TestUnsubscribeTargets(t *testing.T) {
	addresses := map[string]string{"ada": "ada@new.test", "grace": "ada@example.test"}
	email := returnedEmail{messageID: "msg", contactID: "ada", address: "ada@example.test", listID: "news", sentFor: "news"}
	request := domain.SendUnsubscribe{Address: "Ada@example.test ", ListIDs: []string{"news", "promo", "news"}}
	for name, tt := range map[string]struct {
		contacts returnContacts
		email    returnedEmail
		targets  []unsubscribeTarget
		refusals []keptRefusal
	}{
		"the recipient still has the address": {returnContacts{recipient: "grace", holder: "grace", addresses: addresses},
			returnedEmail{contactID: "grace", address: "ada@example.test", listID: "news", sentFor: "news"},
			[]unsubscribeTarget{{contactID: "grace", address: "ada@example.test", listID: "news", holder: true, sent: true}, {contactID: "grace", address: "ada@example.test", listID: "promo", holder: true}}, nil},
		"someone else has it": {returnContacts{recipient: "ada", holder: "grace", addresses: addresses}, email,
			[]unsubscribeTarget{{contactID: "grace", address: "ada@example.test", listID: "news", holder: true, sent: true}, {contactID: "ada", address: "ada@new.test", listID: "news", sent: true},
				{contactID: "grace", address: "ada@example.test", listID: "promo", holder: true}}, nil},
		"nobody has it": {returnContacts{recipient: "ada", addresses: addresses}, email,
			[]unsubscribeTarget{{contactID: "ada", address: "ada@new.test", listID: "news", sent: true}},
			[]keptRefusal{{address: request.Address, listID: "news"}, {address: request.Address, listID: "promo", removed: true}}},
		"the recipient was deleted": {returnContacts{recipient: "ada", addresses: map[string]string{}}, email,
			nil, []keptRefusal{{address: request.Address, listID: "news"}, {address: request.Address, listID: "promo", removed: true}}},
		"the email went to another address": {returnContacts{recipient: "ada", addresses: addresses}, returnedEmail{contactID: "ada", address: "other@example.test", listID: "news", sentFor: "news"},
			nil, []keptRefusal{{address: request.Address, listID: "news", removed: true}, {address: request.Address, listID: "promo", removed: true}}},
		"an automation of the previous engine": {returnContacts{recipient: "ada", addresses: addresses}, returnedEmail{contactID: "ada", address: "ada@example.test", sentFor: "news"},
			nil, []keptRefusal{{address: request.Address, listID: "news"}, {address: request.Address, listID: "promo", removed: true}}},
	} {
		t.Run(name, func(t *testing.T) {
			targets, refusals := unsubscribeTargets(request, tt.contacts, tt.email)
			assert.Equal(t, tt.targets, targets)
			assert.Equal(t, tt.refusals, refusals)
		})
	}
}

func TestRecordUnsubscribeIsWrittenAtOnce(t *testing.T) {
	record := func(repo *SendingRepository) error { return repo.RecordUnsubscribe(context.Background(), "ws", "msg") }
	starts := []sqlStep{returnReady, findContactStep,
		read(returnContactsText, sendingTestContact, "ada@example.test", nil)}
	requireAllOrNothing(t, with(starts, returnedTrace{}.step(), markStep, tellStep), record)
	assert.NoError(t, runSending(t, true, with(starts, returnedTrace{unsubscribed: true}.step()), record))
	assert.NoError(t, runSending(t, true, with(starts, returnedTrace{}.step().empty()), record), "the email was deleted")
	gone := with(starts, returnedTrace{}.step())
	gone[2] = gone[2].empty()
	assert.NoError(t, runSending(t, true, gone, record), "the contact was deleted, its history not erased yet")
}

func TestSubscribeIsWrittenAtOnce(t *testing.T) {
	subscribe := func(confirmed bool) func(*SendingRepository) error {
		return func(repo *SendingRepository) error {
			_, err := repo.Subscribe(context.Background(), "ws", domain.SendSubscribe{Contact: "ada@example.test", ListID: "news", Confirmed: confirmed})
			return err
		}
	}
	upsert := write(`INSERT INTO contact_lists AS cl`)
	starts := []sqlStep{returnReady, lockSubscriberStep}
	requireAllOrNothing(t, with(starts, upsert, forgetRefusalStep), subscribe(false))
	requireAllOrNothing(t, with(starts, lockAddressStep(-1, -1), write(`UPDATE address_states SET soft_bounce_reset_at`), write(`DELETE FROM soft_bounces`), liftStep, upsert, forgetRefusalStep),
		subscribe(true))
	assert.ErrorIs(t, runSending(t, false, with(starts[:1], lockSubscriberStep.empty()), subscribe(false)), domain.ErrContactNotFound)

	t.Run("only a member of the list", func(t *testing.T) {
		member := func(repo *SendingRepository) error {
			_, err := repo.Subscribe(context.Background(), "ws", domain.SendSubscribe{Contact: "ada@example.test", ListID: "news", MembersOnly: true})
			return err
		}
		requireAllOrNothing(t, with(starts, write(`UPDATE contact_lists SET status = 'active'`), forgetRefusalStep), member)
		repo, mock := newSendingTestRepository(t)
		mock.ExpectBegin()
		for _, step := range starts {
			step.expect(mock)
		}
		mock.ExpectExec(`UPDATE contact_lists SET status = 'active'.*deleted_at IS NULL AND status <> 'unsubscribed'`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectRollback()
		assert.ErrorIs(t, member(repo), domain.ErrNotOnList)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestUndoUnsubscribeIsWrittenAtOnce(t *testing.T) {
	undo := func(request domain.SendUndo, want bool) func(*SendingRepository) error {
		return func(repo *SendingRepository) error {
			written, err := repo.UndoUnsubscribe(context.Background(), "ws", request)
			if err == nil && written != want {
				return assert.AnError
			}
			return err
		}
	}
	request := domain.SendUndo{Contact: sendingTestContact, ListID: "news", To: domain.ContactListStatusPending, LeftAt: minutesAgo(5)}
	starts := []sqlStep{returnReady, lockSubscriberStep}
	restore := read(`UPDATE contact_lists cl SET status = $3`, minutesAgo(5))
	requireAllOrNothing(t, with(starts, restore, forgetRefusalStep), undo(request, true))
	assert.NoError(t, runSending(t, false, with(starts, restore.empty()), undo(request, false)), "written since")
	assert.NoError(t, runSending(t, false, with(starts[:1], lockSubscriberStep.empty()), undo(request, false)), "the contact is gone")

	for _, status := range []domain.ContactListStatus{"", "unknown", domain.ContactListStatusUnsubscribed, domain.ContactListStatusBounced, domain.ContactListStatusComplained} {
		repo, mock := newSendingTestRepository(t)
		refused := request
		refused.To = status
		assert.Error(t, undo(refused, false)(repo), string(status))
		assert.NoError(t, mock.ExpectationsWereMet())
	}

	t.Run("the refusals that came later stay", func(t *testing.T) {
		repo, mock := newSendingTestRepository(t)
		mock.ExpectBegin()
		for _, step := range with(starts, restore) {
			step.expect(mock)
		}
		mock.ExpectExec(`DELETE FROM contact_opt_out_hashes`).WithArgs("ada@example.test", "news", minutesAgo(5)).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
		undated := request
		undated.LeftAt = time.Time{}
		require.NoError(t, undo(undated, true)(repo))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
