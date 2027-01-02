package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang/mock/gomock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

const sendingTestContact = "00000000-0000-4000-8000-0000000000cc"

var errSendingTest = errors.New("connection lost")

// sqlStep is a statement a transaction must run: a query when it has rows, else a write.
type sqlStep struct {
	text string
	rows [][]driver.Value
	// none makes a query find nothing, or a write change nothing.
	none bool
	err  error
}

func write(text string) sqlStep { return sqlStep{text: text} }
func read(text string, values ...driver.Value) sqlStep {
	return sqlStep{text: text, rows: [][]driver.Value{values}}
}
func (s sqlStep) empty() sqlStep            { s.none = true; return s }
func (s sqlStep) failing(err error) sqlStep { s.err = err; return s }

func (s sqlStep) expect(mock sqlmock.Sqlmock) {
	text := regexp.QuoteMeta(s.text)
	switch {
	case s.rows == nil && s.err != nil:
		mock.ExpectExec(text).WillReturnError(s.err)
	case s.rows == nil && s.none:
		mock.ExpectExec(text).WillReturnResult(sqlmock.NewResult(0, 0))
	case s.rows == nil:
		mock.ExpectExec(text).WillReturnResult(sqlmock.NewResult(0, 1))
	case s.err != nil:
		mock.ExpectQuery(text).WillReturnError(s.err)
	default:
		columns := make([]string, len(s.rows[0]))
		for i := range columns {
			columns[i] = fmt.Sprint("c", i)
		}
		rows := sqlmock.NewRows(columns)
		if !s.none {
			for _, values := range s.rows {
				rows.AddRow(values...)
			}
		}
		mock.ExpectQuery(text).WillReturnRows(rows)
	}
}

func engineReady() sqlStep {
	return read(`SELECT active_version, migration_status FROM engine_state WHERE id = 1`, 1, "ready")
}

func newSendingTestRepository(t *testing.T) (*SendingRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	workspaces := mocks.NewMockWorkspaceRepository(gomock.NewController(t))
	workspaces.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
	return NewSendingRepository(workspaces), mock
}

// runSending runs call against a transaction made of steps, in this order, and returns its error.
func runSending(t *testing.T, commits bool, steps []sqlStep, call func(*SendingRepository) error) error {
	t.Helper()
	repo, mock := newSendingTestRepository(t)
	mock.ExpectBegin()
	for _, step := range steps {
		step.expect(mock)
	}
	if commits {
		mock.ExpectCommit()
	} else {
		mock.ExpectRollback()
	}
	err := call(repo)
	require.NoError(t, mock.ExpectationsWereMet())
	return err
}

// requireAllOrNothing checks the order of the statements of call, then makes each of them fail:
// everything is undone, and the caller gets the reason.
func requireAllOrNothing(t *testing.T, steps []sqlStep, call func(*SendingRepository) error) {
	t.Helper()
	require.NoError(t, runSending(t, true, steps, call))
	for i, step := range steps {
		failed := append(append([]sqlStep{}, steps[:i]...), step.failing(errSendingTest))
		assert.ErrorIs(t, runSending(t, false, failed, call), errSendingTest, step.text)
	}
}

func sendingTestAdmission() domain.SendAdmission {
	key, node := "order-1", "mail"
	at := time.Now().UTC()
	return domain.SendAdmission{
		Request:         domain.SendRequest{ID: "msg", Source: domain.SendSourceAutomation, SourceID: "auto", Role: domain.SendRoleMarketing, MaxAttempts: 8},
		ExternalID:      &key,
		ContactIsStored: true,
		Contact:         &domain.Contact{ID: sendingTestContact, Email: "Ada@example.test"},
		Inputs:          domain.SealedSendInputs{Envelope: "e", TemplateData: "d"},
		Journey: &domain.JourneyAdvance{
			From: domain.JourneyPosition{NodeID: &node, ScheduledAt: &at}, Next: &domain.ContactAutomation{ID: "journey"},
			Execution: &domain.NodeExecution{ID: "execution"},
		},
	}
}

var (
	lockContactStep = read(`SELECT email FROM contacts WHERE id = $1 FOR KEY SHARE`, "ada@example.test")
	insertTraceStep = write(`ON CONFLICT (external_id) WHERE status = 'pending' DO NOTHING`)
	keyFreeStep     = read(`SELECT COALESCE(held.id, ''), COALESCE(held.status, ''), EXISTS (SELECT 1 FROM message_history WHERE external_id = $1 AND id <> $2 AND ambiguous_seen)`, "", "", true)
)

func admissionSteps(written time.Time) []sqlStep {
	return []sqlStep{
		engineReady(), lockContactStep, insertTraceStep, keyFreeStep, write(`INSERT INTO send_requests`), write(`INSERT INTO send_request_inputs`),
		write(`SELECT 1 FROM contact_automations WHERE id = $1 FOR UPDATE`),
		read(`AND current_node_id IS NOT DISTINCT FROM $11 AND scheduled_at IS NOT DISTINCT FROM $12 AND scheduled_at > clock_timestamp()`, written),
		write(`INSERT INTO automation_node_executions`),
	}
}

func TestAdmitWritesAnEmailWithItsJourney(t *testing.T) {
	written := time.Now().UTC()
	var result domain.DirectSendResult
	admit := func(repo *SendingRepository) (err error) {
		result, err = repo.Admit(context.Background(), "ws", sendingTestAdmission())
		return err
	}
	requireAllOrNothing(t, admissionSteps(written), admit)
	require.NoError(t, runSending(t, true, admissionSteps(written), admit))
	assert.Equal(t, domain.DirectSendResult{MessageID: "msg", Status: domain.MessageStatusPending, PossibleDuplicate: true, JourneyScheduledAt: &written}, result)
}

func TestAdmitUndoesEverythingWhenItLoses(t *testing.T) {
	steps := admissionSteps(time.Now())
	tests := map[string]struct {
		steps []sqlStep
		want  error
	}{
		"journey moved":        {append(append([]sqlStep{}, steps[:7]...), steps[7].empty()), domain.ErrJourneyMoved},
		"contact gone":         {[]sqlStep{engineReady(), lockContactStep.empty()}, domain.ErrContactNotFound},
		"address changed":      {[]sqlStep{engineReady(), read(lockContactStep.text, "other@example.test")}, domain.ErrSendRecipientChanged},
		"key taken meanwhile":  {[]sqlStep{engineReady(), lockContactStep, insertTraceStep.empty()}, domain.ErrSendAdmissionRetry},
		"concurrent contact":   {[]sqlStep{engineReady(), lockContactStep.failing(&pq.Error{Code: "40P01"})}, domain.ErrSendAdmissionRetry},
		"workspace upgraded":   {[]sqlStep{read(engineReady().text, 1, "draining")}, domain.ErrSendingDraining},
		"another engine there": {[]sqlStep{read(engineReady().text, 2, "ready")}, domain.ErrSendingDraining},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := runSending(t, false, tt.steps, func(repo *SendingRepository) error {
				result, err := repo.Admit(context.Background(), "ws", sendingTestAdmission())
				assert.Empty(t, result)
				return err
			})
			assert.ErrorIs(t, err, tt.want)
		})
	}

	t.Run("the key belongs to an email just sent", func(t *testing.T) {
		steps := []sqlStep{engineReady(), lockContactStep, insertTraceStep, read(keyFreeStep.text, "first", "sent", false)}
		require.NoError(t, runSending(t, false, steps, func(repo *SendingRepository) error {
			result, err := repo.Admit(context.Background(), "ws", sendingTestAdmission())
			assert.Equal(t, domain.DirectSendResult{MessageID: "first", AlreadyKnown: true, Status: domain.MessageStatusSent}, result)
			return err
		}))
	})
}

func TestReadsOfAnAdmission(t *testing.T) {
	ctx := context.Background()
	t.Run("the key", func(t *testing.T) {
		repo, mock := newSendingTestRepository(t)
		read(keyFreeStep.text, "first", "pending", true).expect(mock)
		state, err := repo.ExternalIDState(ctx, "ws", "order-1")
		require.NoError(t, err)
		assert.Equal(t, domain.SendKeyState{MessageID: "first", Status: domain.MessageStatusPending, Ambiguous: true}, state)
		keyFreeStep.failing(errSendingTest).expect(mock)
		_, err = repo.ExternalIDState(ctx, "ws", "order-1")
		assert.ErrorIs(t, err, errSendingTest)
	})
	t.Run("the waiting emails", func(t *testing.T) {
		repo, mock := newSendingTestRepository(t)
		read(`WHERE role = 'transactional' AND status IN ('queued', 'retry') LIMIT $1`, 7).expect(mock)
		waiting, err := repo.CountWaiting(ctx, "ws", 10)
		require.NoError(t, err)
		assert.Equal(t, 7, waiting)
	})
	t.Run("the settings of a notification", func(t *testing.T) {
		settings := read(`SELECT validity_duration, override_hard_bounce FROM transactional_notifications WHERE id = $1 AND deleted_at IS NULL`, 90, true)
		repo, mock := newSendingTestRepository(t)
		settings.expect(mock)
		got, err := repo.NotificationSettings(ctx, "ws", "order")
		require.NoError(t, err)
		assert.Equal(t, domain.SendNotificationSettings{Validity: 90 * time.Second, OverrideHardBounce: true}, got)

		read(settings.text, nil, false).expect(mock)
		got, err = repo.NotificationSettings(ctx, "ws", "order")
		require.NoError(t, err)
		assert.Empty(t, got)

		settings.empty().expect(mock)
		_, err = repo.NotificationSettings(ctx, "ws", "order")
		var missing *domain.ErrNotFound
		assert.ErrorAs(t, err, &missing)
	})
	t.Run("no connection", func(t *testing.T) {
		workspaces := mocks.NewMockWorkspaceRepository(gomock.NewController(t))
		workspaces.EXPECT().GetConnection(gomock.Any(), "ws").Return((*sql.DB)(nil), errSendingTest).AnyTimes()
		repo := NewSendingRepository(workspaces)
		_, err := repo.ExternalIDState(ctx, "ws", "order-1")
		assert.ErrorIs(t, err, errSendingTest)
		_, err = repo.Admit(ctx, "ws", sendingTestAdmission())
		assert.ErrorIs(t, err, errSendingTest)
	})
}

func relaunchSteps() []sqlStep {
	return []sqlStep{
		engineReady(), read(`SELECT contact_id FROM message_history WHERE id = $1`, sendingTestContact), lockContactStep,
		read(`FROM message_history WHERE id = $1 FOR UPDATE`, sendingTestContact, "ada@example.test", "order-1", "failed", true, "tx"),
		read(`AND m.status = 'failed' AND m.failed_at > clock_timestamp() - $2::interval`, true, "envelope"),
		read(`LIMIT $1 ) waiting`, 3), write(`WHERE id = $1 AND status = 'failed'`), keyFreeStep, write(`INSERT INTO send_requests`),
	}
}

func TestRelaunchPutsAFailedEmailBack(t *testing.T) {
	var seen domain.SendRelaunchState
	relaunch := func(repo *SendingRepository) error {
		return repo.Relaunch(context.Background(), "ws", "msg", 10, func(state domain.SendRelaunchState) (*domain.SendRequestPlan, error) {
			seen = state
			return &domain.SendRequestPlan{Request: domain.SendRequest{ID: "msg"}, Validity: time.Hour}, nil
		})
	}
	requireAllOrNothing(t, relaunchSteps(), relaunch)
	assert.Equal(t, domain.SendRelaunchState{Ambiguous: true, IntegrationID: "tx", Concluded: true, HasInputs: true, Envelope: "envelope", Waiting: 3, ExternalIDFree: true}, seen)
}

func TestRefusedRelaunchChangesNothing(t *testing.T) {
	refusal := &domain.ErrRelaunchRefused{Reason: "no"}
	steps := relaunchSteps()
	held := &pq.Error{Code: "23505", Constraint: schema.MessageHistoryPendingExternalIDIndexName}
	replace := func(at int, step sqlStep, until int) []sqlStep {
		changed := append([]sqlStep{}, steps[:until]...)
		changed[at] = step
		return changed
	}
	for name, tt := range map[string]struct {
		steps []sqlStep
		want  func(domain.SendRelaunchState) bool
	}{
		"contact gone":              {replace(2, lockContactStep.empty(), 8), func(s domain.SendRelaunchState) bool { return s.ContactGone && !s.AddressChanged }},
		"address changed":           {replace(2, read(lockContactStep.text, "other@example.test"), 8), func(s domain.SendRelaunchState) bool { return s.AddressChanged }},
		"already sent":              {replace(3, read(steps[3].text, sendingTestContact, "ada@example.test", "order-1", "sent", false, "tx"), 8), func(s domain.SendRelaunchState) bool { return s.Accepted }},
		"inputs gone":               {replace(4, read(steps[4].text, true, nil), 8), func(s domain.SendRelaunchState) bool { return !s.HasInputs }},
		"key held by an email sent": {replace(7, read(keyFreeStep.text, "other", "sent", false), 8), func(s domain.SendRelaunchState) bool { return !s.ExternalIDFree }},
		"key held by one waiting":   {replace(6, steps[6].failing(held), 7), func(s domain.SendRelaunchState) bool { return !s.ExternalIDFree }},
	} {
		t.Run(name, func(t *testing.T) {
			err := runSending(t, false, tt.steps, func(repo *SendingRepository) error {
				return repo.Relaunch(context.Background(), "ws", "msg", 10, func(state domain.SendRelaunchState) (*domain.SendRequestPlan, error) {
					assert.True(t, tt.want(state), "%+v", state)
					return nil, refusal
				})
			})
			assert.Equal(t, refusal, err)
		})
	}
	for name, steps := range map[string][]sqlStep{"unknown": replace(1, steps[1].empty(), 2), "deleted meanwhile": replace(3, steps[3].empty(), 4)} {
		t.Run(name, func(t *testing.T) {
			err := runSending(t, false, steps, func(repo *SendingRepository) error { return repo.Relaunch(context.Background(), "ws", "msg", 10, nil) })
			assert.ErrorIs(t, err, domain.ErrMessageHistoryNotFound)
		})
	}
}
