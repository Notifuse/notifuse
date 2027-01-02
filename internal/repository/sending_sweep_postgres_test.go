package repository

import (
	"context"
	"database/sql/driver"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestSweepCandidatesAreOnlyRead(t *testing.T) {
	var ids []string
	requireAllOrNothing(t, []sqlStep{engineReady(), {text: `UNION ALL`, rows: [][]driver.Value{{"a"}, {"b"}}}}, func(repo *SendingRepository) (err error) {
		ids, err = repo.SweepCandidates(context.Background(), "ws", 5)
		if err != nil {
			assert.Nil(t, ids)
			ids = []string{"a", "b"}
		}
		return err
	})
	assert.Equal(t, []string{"a", "b"}, ids)
}

func TestSweepDecidesUnderLock(t *testing.T) {
	now := time.Now().UTC()
	steps := []sqlStep{
		engineReady(), read(`SELECT contact_id, CASE WHEN source_kind = 'broadcast' THEN source_id END FROM send_requests WHERE id = $1`, sendingTestContact, nil), lockContactStep, lockTraceStep, lockRequestStep,
		read(`SELECT clock_timestamp(), role, status, lease_until, expires_at, attempts, max_attempts FROM send_requests`, now, "marketing", "queued", nil, now, 2, 8),
	}
	sweep := func(verdict domain.SendSweepVerdict) func(*SendingRepository) error {
		return func(repo *SendingRepository) error {
			return repo.SweepRequest(context.Background(), "ws", "msg", func(state domain.SendSweepState) domain.SendSweepVerdict {
				assert.Equal(t, domain.SendSweepState{Now: now, Role: "marketing", ExpiresAt: now, Status: "queued", MessageStatus: "pending", Attempts: 2, MaxAttempts: 8}, state)
				return verdict
			})
		}
	}
	request, inputs := write(`DELETE FROM send_requests`), write(`DELETE FROM send_request_inputs`)
	requireAllOrNothing(t, with(steps, write(`WHERE id = $1 AND status = 'pending'`), request, inputs, write(`INSERT INTO outbox`)),
		sweep(domain.SendSweepVerdict{Conclusion: &domain.SendConclusion{Status: domain.MessageStatusExpired}}))
	requireAllOrNothing(t, with(steps, request, inputs), sweep(domain.SendSweepVerdict{Delete: true}))
	requireAllOrNothing(t, steps, sweep(domain.SendSweepVerdict{}))

	// The inputs of a failed email are kept for a relaunch, unless its contact is gone.
	failed := func(contact sqlStep) []sqlStep {
		return []sqlStep{steps[0], steps[1], contact, read(lockTraceStep.text, "failed"), steps[4], steps[5], request}
	}
	remove := func(repo *SendingRepository) error {
		return repo.SweepRequest(context.Background(), "ws", "msg", func(domain.SendSweepState) domain.SendSweepVerdict {
			return domain.SendSweepVerdict{Delete: true}
		})
	}
	requireAllOrNothing(t, failed(lockContactStep), remove)
	requireAllOrNothing(t, with(failed(lockContactStep.empty()), inputs), remove)

	unexpected := func(repo *SendingRepository) error {
		return repo.SweepRequest(context.Background(), "ws", "msg", func(domain.SendSweepState) domain.SendSweepVerdict {
			t.Error("the request is gone")
			return domain.SendSweepVerdict{}
		})
	}
	require.NoError(t, runSending(t, true, []sqlStep{steps[0], steps[1].empty()}, unexpected), "concluded before")
	require.NoError(t, runSending(t, true, with(steps[:5], steps[5].empty()), unexpected), "concluded during the wait")
}

// The leases and the deadlines of the engine are read on the clock of PostgreSQL. The clock of the server only
// dates the contact of a preview.
//
// Requirements: SEND-187.
func TestSendingQueriesNeverReadTheClockOfTheServer(t *testing.T) {
	files, err := filepath.Glob("sending_*.go")
	require.NoError(t, err)
	var reads []string
	for _, file := range append(files, "workspace_work_postgres.go") {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		require.NoError(t, err)
		for _, line := range strings.Split(string(source), "\n") {
			if strings.Contains(line, "time.Now") || strings.Contains(line, "time.Since") {
				reads = append(reads, file+": "+strings.TrimSpace(line))
			}
		}
	}
	assert.Equal(t, []string{"sending_admission_postgres.go: now := time.Now().UTC()"}, reads)
}
