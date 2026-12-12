package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/database"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/lib/pq"
)

// detachedStatementTimeout bounds the claim and requeue statements, which run on
// contexts detached from the caller's cancellation (see claimBatch/requeueBatch).
// Both are fast, indexed, non-lock-blocking statements — normal execution is
// milliseconds — so this only trips if the DB is unresponsive, where failing
// fast is correct. It also caps how long a detached call can delay shutdown.
const detachedStatementTimeout = 5 * time.Second

// ContactSegmentQueueProcessor processes queued contacts for segment recomputation
type ContactSegmentQueueProcessor struct {
	queueRepo     domain.ContactSegmentQueueRepository
	segmentRepo   domain.SegmentRepository
	contactRepo   domain.ContactRepository
	workspaceRepo domain.WorkspaceRepository
	queryBuilder  *QueryBuilder
	logger        logger.Logger
	batchSize     int
	// claimDelay is how long a request waits in the queue before it is claimed, so that the
	// writes of one burst are recomputed once.
	claimDelay time.Duration
}

// DefaultSegmentQueueClaimDelay is how long a request waits in the queue before it is claimed.
const DefaultSegmentQueueClaimDelay = 15 * time.Second

// ContactSegmentQueueProcessorOption configures a ContactSegmentQueueProcessor.
type ContactSegmentQueueProcessorOption func(*ContactSegmentQueueProcessor)

// WithClaimDelay sets how long a request waits in the queue before it is claimed
// (DefaultSegmentQueueClaimDelay when not given, or given zero or less).
func WithClaimDelay(delay time.Duration) ContactSegmentQueueProcessorOption {
	return func(p *ContactSegmentQueueProcessor) {
		if delay > 0 {
			p.claimDelay = delay
		}
	}
}

// NewContactSegmentQueueProcessor creates a new contact segment queue processor
func NewContactSegmentQueueProcessor(
	queueRepo domain.ContactSegmentQueueRepository,
	segmentRepo domain.SegmentRepository,
	contactRepo domain.ContactRepository,
	workspaceRepo domain.WorkspaceRepository,
	logger logger.Logger,
	opts ...ContactSegmentQueueProcessorOption,
) *ContactSegmentQueueProcessor {
	p := &ContactSegmentQueueProcessor{
		queueRepo:     queueRepo,
		segmentRepo:   segmentRepo,
		contactRepo:   contactRepo,
		workspaceRepo: workspaceRepo,
		queryBuilder:  NewQueryBuilder(),
		logger:        logger,
		batchSize:     100, // Process up to 100 contacts at a time
		claimDelay:    DefaultSegmentQueueClaimDelay,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// ProcessQueue claims a batch of pending contacts and recomputes their segment
// memberships. Returns the number of contacts successfully processed.
//
// Rows are claimed by DELETING them in a single atomic statement (a DELETE ...
// RETURNING backed by a FOR UPDATE SKIP LOCKED sub-select) that commits on its
// own, so NO transaction is held open across the per-contact work. Holding the
// claim inside a transaction for the whole per-contact loop — while doing the
// actual work on a separate pooled connection — left that transaction idle in
// transaction with the queue rows still locked. Any concurrent write that
// re-enqueued a claimed contact (every broadcast's message_history insert reaches
// contact_segment_queue through the AFTER INSERT trigger cascade) then blocked
// behind the idle claimer, a wait invisible to Postgres's deadlock detector,
// freezing broadcasts and the task scheduler until the backend was killed.
//
// A contact whose recomputation fails (or is cut short by context cancellation)
// is re-enqueued so it is retried on a later pass; because the claim already
// removed it, nothing is silently dropped. A segment query raising on a value of
// the contact it cannot convert is not such a failure: the segment records the
// error and keeps the contact's membership as it was, the contact's other
// segments are written, and the contact is not re-enqueued (see processContact). A hard crash (or shutdown racing the
// connection-pool close) between the claim commit and processing drops that
// batch: those contacts recompute on their next event (or, for relative-date
// segments, the daily rebuild).
func (p *ContactSegmentQueueProcessor) ProcessQueue(ctx context.Context, workspaceID string) (int, error) {
	// A cancelled caller (task timeout, shutdown) must not claim new work: the
	// claim deliberately ignores cancellation once started (see claimBatch), so
	// gate entry here instead.
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	// Get workspace DB connection
	workspaceDB, err := p.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Claim a batch: atomically delete the rows and return their contact ids. The
	// FOR UPDATE SKIP LOCKED makes concurrent claimers take disjoint sets; the
	// surrounding DELETE removes exactly the claimed set. No open transaction is
	// held across processing, so nothing stays locked beyond this one statement.
	contactIDs, err := p.claimBatch(ctx, workspaceDB, p.batchSize)
	if err != nil {
		return 0, err // claimBatch already wraps with context
	}

	if len(contactIDs) == 0 {
		p.logger.WithField("workspace_id", workspaceID).Debug("No pending contacts to process")
		return 0, nil
	}

	p.logger.WithFields(map[string]interface{}{
		"workspace_id": workspaceID,
		"count":        len(contactIDs),
	}).Info("Processing contact segment queue")

	// Get all active segments for this workspace
	segments, err := p.segmentRepo.GetSegments(ctx, workspaceID, false)
	if err != nil {
		// The claimed rows are already removed; re-enqueue them so this batch is
		// retried rather than lost, then surface the error.
		p.requeueOrLog(ctx, workspaceDB, contactIDs)
		return 0, fmt.Errorf("failed to get segments: %w", err)
	}

	// Filter for active segments only
	activeSegments := make([]*domain.Segment, 0)
	for _, segment := range segments {
		if segment.Status == string(domain.SegmentStatusActive) {
			activeSegments = append(activeSegments, segment)
		}
	}

	if len(activeSegments) == 0 {
		// No segments to evaluate; the claimed rows are already removed.
		p.logger.WithField("workspace_id", workspaceID).Debug("No active segments found, queue cleared")
		return len(contactIDs), nil
	}

	// Process each claimed contact on the pooled connection. No locks are held,
	// so a concurrent broadcast send (or any other re-enqueueing write) is never
	// blocked by this worker.
	failedContactIDs := make([]string, 0)
	for i, contactID := range contactIDs {
		// Stop early if the caller's context is cancelled (e.g. the task hit its
		// runtime budget) and re-enqueue whatever remains so it is retried.
		if ctx.Err() != nil {
			failedContactIDs = append(failedContactIDs, contactIDs[i:]...)
			break
		}

		err := func() (procErr error) {
			// A panic evaluating one contact must not kill the process: this is
			// a permanent recurring task, so crashing here would re-claim the
			// same contact after the debounce and crash again, forever. Convert
			// to an error so the contact takes the normal failed-contact retry
			// path below.
			defer func() {
				if r := recover(); r != nil {
					procErr = fmt.Errorf("panic processing contact: %v\n%s", r, debug.Stack())
				}
			}()
			return p.processContact(ctx, workspaceID, workspaceDB, contactID, activeSegments)
		}()
		if err != nil {
			p.logger.WithFields(map[string]interface{}{
				"contact_id": contactID,
				"error":      err.Error(),
			}).Error("Failed to process contact")
			// Re-enqueue this contact so its recomputation is retried later.
			failedContactIDs = append(failedContactIDs, contactID)
			continue
		}
	}

	if len(failedContactIDs) > 0 {
		p.requeueOrLog(ctx, workspaceDB, failedContactIDs)
	}

	processedCount := len(contactIDs) - len(failedContactIDs)
	p.logger.WithFields(map[string]interface{}{
		"workspace_id":    workspaceID,
		"processed_count": processedCount,
		"failed_count":    len(failedContactIDs),
	}).Info("Completed processing contact segment queue")

	return processedCount, nil
}

// claimBatch atomically claims up to limit pending contacts: it deletes their
// contact_segment_queue rows and returns the contact ids. The FOR UPDATE SKIP LOCKED
// sub-select makes concurrent claimers take disjoint sets; the DELETE then
// removes exactly what was claimed. A 15-second debounce (queued_at older than
// 15s) avoids processing contacts that are being updated in rapid bursts.
//
// The claim runs on a context detached from the caller's cancellation, inside a
// short transaction of its own. Detachment: once the DELETE reaches the server,
// a caller-side cancel could commit the delete yet abort the row scan, losing
// the claimed contacts; the statement cannot lock-block (SKIP LOCKED), so the
// short detached timeout is a sufficient bound. The transaction makes the delete
// and the row scan succeed or fail as a unit: any scan failure rolls back and
// the rows survive for the next pass. Unlike the idle-in-transaction bug this
// file fixes, nothing runs inside this transaction but the claim itself —
// begin/query/scan/commit are consecutive statements on one connection, and the
// commit happens BEFORE any per-contact work starts, so no lock is held while
// contacts are processed.
func (p *ContactSegmentQueueProcessor) claimBatch(ctx context.Context, db *sql.DB, limit int) ([]string, error) {
	const query = `
		WITH claimed AS (
			SELECT contact_id
			FROM contact_segment_queue
			WHERE queued_at < NOW() - make_interval(secs => $2)
			ORDER BY queued_at ASC
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM contact_segment_queue q
		USING claimed
		WHERE q.contact_id = claimed.contact_id
		RETURNING q.contact_id::text
	`

	claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachedStatementTimeout)
	defer cancel()

	tx, err := db.BeginTx(claimCtx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to claim pending contacts: %w", err)
	}
	defer func() {
		_ = tx.Rollback() // no-op after a successful Commit
	}()

	rows, err := tx.QueryContext(claimCtx, query, limit, p.claimDelay.Seconds())
	if err != nil {
		return nil, fmt.Errorf("failed to claim pending contacts: %w", err)
	}
	defer func() {
		_ = rows.Close()
	}()

	var contactIDs []string
	for rows.Next() {
		var contactID string
		if err := rows.Scan(&contactID); err != nil {
			return nil, fmt.Errorf("failed to claim pending contacts: %w", err)
		}
		contactIDs = append(contactIDs, contactID)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to claim pending contacts: %w", err)
	}

	// The result set must be closed before the transaction can commit.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("failed to claim pending contacts: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to claim pending contacts: %w", err)
	}

	return contactIDs, nil
}

// requeueOrLog re-enqueues contacts whose processing did not complete, logging
// (but not failing) if the re-enqueue itself errors — a failed re-enqueue only
// means the contact waits for its next event, never a lost claim.
func (p *ContactSegmentQueueProcessor) requeueOrLog(ctx context.Context, db *sql.DB, contactIDs []string) {
	if err := p.requeueBatch(ctx, db, contactIDs); err != nil {
		p.logger.WithFields(map[string]interface{}{
			"count": len(contactIDs),
			"error": err.Error(),
		}).Error("Failed to re-enqueue contacts for segment recomputation")
	}
}

// requeueBatch re-inserts contacts into contact_segment_queue so they are retried.
// It runs on a context detached from the caller's cancellation/deadline: if the
// batch is being cancelled (e.g. task timeout), we still want the un-processed
// contacts back in the queue rather than silently dropped. ON CONFLICT refreshes
// queued_at, keeping the row a newer event may have re-created while it was in
// flight.
func (p *ContactSegmentQueueProcessor) requeueBatch(ctx context.Context, db *sql.DB, contactIDs []string) error {
	if len(contactIDs) == 0 {
		return nil
	}

	// Dedup: a multi-row ON CONFLICT (contact_id) DO UPDATE errors if the same key
	// appears twice. Callers pass unique ids today; this keeps it robust.
	contactIDs = dedupeStrings(contactIDs)

	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachedStatementTimeout)
	defer cancel()

	// Only contacts that still exist go back in the queue: a contact deleted while its
	// row was in flight has nothing left to compute, and a row for it would never be
	// removed. The contacts are locked in id order, the order every writer of several
	// contacts takes them in, and stay until the rows are written.
	const query = `
		INSERT INTO contact_segment_queue (contact_id, queued_at)
		SELECT c.id, NOW()
		FROM (
			SELECT id FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE
		) c
		ORDER BY c.id
		ON CONFLICT (contact_id) DO UPDATE SET queued_at = EXCLUDED.queued_at
	`
	args := []interface{}{pq.Array(contactIDs)}

	if _, err := db.ExecContext(reqCtx, query, args...); err != nil {
		return fmt.Errorf("failed to re-enqueue contacts: %w", err)
	}

	return nil
}

// processContact processes a single contact against all segments
// Uses a single query to evaluate all segments at once for better performance
//
// segments is the batch's snapshot of the active segments, shared by every contact of the batch.
// Their LastError is kept in step with what this processor records and clears, so a later contact
// of the batch sees it.
func (p *ContactSegmentQueueProcessor) processContact(ctx context.Context, workspaceID string, workspaceDB *sql.DB, contactID string, segments []*domain.Segment) error {
	if len(segments) == 0 {
		return nil
	}

	// Build a single query that checks all segments at once using UNION ALL
	// Each segment's stored SQL is used to check if the contact matches
	var queryParts []string
	var allArgs []interface{}
	argOffset := 1

	for _, segment := range segments {
		// Use the pre-generated SQL stored in the segment
		segmentSQL := segment.GeneratedSQL
		if segmentSQL == nil || *segmentSQL == "" {
			p.logger.WithField("segment_id", segment.ID).Warn("Segment has no generated SQL, skipping")
			continue
		}

		// Use the stored args directly (already in correct order)
		segmentArgs := segment.GeneratedArgs
		if segmentArgs == nil {
			segmentArgs = make([]interface{}, 0)
		}

		// Add the contact's id filter to the segment's SQL and rebind placeholders
		contactFilteredSQL := *segmentSQL + " AND id = $" + fmt.Sprintf("%d", len(segmentArgs)+1) + "::uuid"

		// Rebind placeholders to account for all previous args
		reboundSQL := p.rebindPlaceholders(contactFilteredSQL, argOffset)

		// Add to union query with segment ID
		queryParts = append(queryParts, fmt.Sprintf("SELECT '%s' as segment_id WHERE EXISTS (%s)", segment.ID, reboundSQL))

		// Add segment args and the contact's id to all args
		allArgs = append(allArgs, segmentArgs...)
		allArgs = append(allArgs, contactID)
		argOffset += len(segmentArgs) + 1
	}

	if len(queryParts) == 0 {
		return nil
	}

	// Combine all parts with UNION ALL
	fullQuery := "(" + queryParts[0] + ")"
	for i := 1; i < len(queryParts); i++ {
		fullQuery += " UNION ALL (" + queryParts[i] + ")"
	}

	// Execute the combined query to get all matching segment IDs. One segment raising on this
	// contact's value fails the whole statement, from the query or from a later row: each segment
	// is then evaluated alone, so the others still get the contact's memberships.
	matchingSegments, err := p.evaluateCombined(ctx, workspaceDB, fullQuery, allArgs)
	if err != nil {
		if database.IsDataConversionError(err) {
			return p.processContactSegmentBySegment(ctx, workspaceID, workspaceDB, contactID, segments)
		}
		return err
	}
	segmentQueueAfterEvaluate(ctx, workspaceID, contactID)

	// Now update segment memberships based on matches. Every segment is written even when one
	// fails; the errors are returned together so ProcessQueue re-enqueues the contact, whose queue
	// row the claim already deleted. Both writes are idempotent, so the retry rewriting the
	// segments that succeeded changes nothing: an add of a member is an upsert that inserts no
	// row, and a remove of a non-member deletes none.
	var writeErrs []error
	for _, segment := range segments {
		writeErrs = append(writeErrs, p.writeMembership(ctx, workspaceID, contactID, segment, matchingSegments[segment.ID])...)
	}

	return errors.Join(writeErrs...)
}

// evaluateCombined runs the UNION ALL of every segment's query for one contact and returns the
// segments it matches.
func (p *ContactSegmentQueueProcessor) evaluateCombined(ctx context.Context, workspaceDB *sql.DB, query string, args []interface{}) (map[string]bool, error) {
	rows, err := workspaceDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate segments: %w", err)
	}
	defer func() {
		_ = rows.Close()
	}()

	matchingSegments := make(map[string]bool)
	for rows.Next() {
		var segmentID string
		if err := rows.Scan(&segmentID); err != nil {
			return nil, fmt.Errorf("failed to scan segment ID: %w", err)
		}
		matchingSegments[segmentID] = true
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating segment matches: %w", err)
	}
	return matchingSegments, nil
}

// processContactSegmentBySegment evaluates the contact against each segment alone, after the
// combined statement failed on a value it could not convert. A segment that answers gets the
// contact's membership written as usual. A segment that raises on the value gets no add and no
// remove: its membership stays as it was. The error is recorded on it (recordQueueValueError),
// and the contact is not re-enqueued for it, since evaluating it again would raise again until
// the value changes, which enqueues the contact anyway. A write error, or another error from a
// segment's query, is returned, so the contact is re-enqueued as usual.
func (p *ContactSegmentQueueProcessor) processContactSegmentBySegment(ctx context.Context, workspaceID string, workspaceDB *sql.DB, contactID string, segments []*domain.Segment) error {
	var errs []error
	for _, segment := range segments {
		matched := false
		if segment.GeneratedSQL != nil && *segment.GeneratedSQL != "" {
			m, err := p.evaluateSegment(ctx, workspaceDB, segment, contactID)
			if err != nil {
				if !database.IsDataConversionError(err) {
					errs = append(errs, err)
					continue
				}
				if recordErr := p.recordQueueValueError(ctx, workspaceID, workspaceDB, segment, contactID, err); recordErr != nil {
					errs = append(errs, recordErr)
				}
				continue
			}
			matched = m
		}
		errs = append(errs, p.writeMembership(ctx, workspaceID, contactID, segment, matched)...)
	}
	return errors.Join(errs...)
}

// evaluateSegment reports whether the contact matches one segment, with the segment's stored
// query and arguments as they are, the contact's id bound after them.
func (p *ContactSegmentQueueProcessor) evaluateSegment(ctx context.Context, workspaceDB *sql.DB, segment *domain.Segment, contactID string) (bool, error) {
	args := append([]interface{}{}, segment.GeneratedArgs...)
	query := "SELECT EXISTS (" + *segment.GeneratedSQL + " AND id = $" + strconv.Itoa(len(args)+1) + "::uuid)"
	args = append(args, contactID)
	var matched bool
	if err := workspaceDB.QueryRowContext(ctx, query, args...).Scan(&matched); err != nil {
		return false, fmt.Errorf("failed to evaluate segment %s: %w", segment.ID, err)
	}
	return matched, nil
}

// writeMembership writes the contact's membership of a segment it was evaluated against, then
// clears the segment's error when the queue recorded it for this contact: the contact's value now
// converts. The clear is gated on the batch's snapshot, so a segment without such an error costs
// no statement.
func (p *ContactSegmentQueueProcessor) writeMembership(ctx context.Context, workspaceID string, contactID string, segment *domain.Segment, matched bool) []error {
	var errs []error
	if matched {
		if err := p.segmentRepo.AddContactToSegment(ctx, workspaceID, contactID, segment.ID, segment.Version); err != nil {
			errs = append(errs, fmt.Errorf("failed to add contact to segment %s: %w", segment.ID, err))
		}
	} else {
		// A contact that is not a member deletes nothing, which is not an error.
		if err := p.segmentRepo.RemoveContactFromSegment(ctx, workspaceID, contactID, segment.ID); err != nil {
			errs = append(errs, fmt.Errorf("failed to remove contact from segment %s: %w", segment.ID, err))
		}
	}

	lastErr := segment.LastError
	if lastErr != nil && lastErr.Source == domain.SegmentLastErrorSourceContactQueue && lastErr.ContactID == contactID {
		cleared, err := p.segmentRepo.ClearSegmentLastErrorForContact(ctx, workspaceID, segment.ID, segment.Version, contactID)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to clear the last error of segment %s: %w", segment.ID, err))
		} else if cleared {
			segment.LastError = nil
			segment.LastErrorAt = nil
		}
	}
	return errs
}

// recordQueueValueError records on a segment that its query raised on this contact's value,
// looking for the value within this contact alone. A segment that already holds an error is left
// as it is, without a diagnosis: the first error recorded stays until it is cleared, and the
// write would be refused anyway. The write is conditional on the snapshot's version.
func (p *ContactSegmentQueueProcessor) recordQueueValueError(ctx context.Context, workspaceID string, workspaceDB *sql.DB, segment *domain.Segment, contactID string, queryErr error) error {
	if segment.LastError != nil {
		return nil
	}

	var lastErr *domain.SegmentLastError
	var cause *pq.Error
	if errors.As(queryErr, &cause) {
		diagCtx, cancel := context.WithTimeout(ctx, segmentDiagnosisTimeout)
		valueErr := diagnoseSegmentValue(diagCtx, workspaceDB, segment.Tree, cause, []string{contactID})
		cancel()
		if valueErr != nil {
			lastErr = valueErr.LastError(domain.SegmentLastErrorSourceContactQueue)
		} else {
			lastErr = domain.NewOtherSegmentLastError(domain.SegmentLastErrorSourceContactQueue, cause.Message)
		}
	} else {
		lastErr = domain.NewOtherSegmentLastError(domain.SegmentLastErrorSourceContactQueue, queryErr.Error())
	}

	// The query raised on this contact, so the error names it even when the diagnosis could not
	// find the value: that is what lets the queue clear it once the contact's value converts.
	// Its email is read for the person who reads the error; a failed read leaves it empty.
	if lastErr.ContactID == "" {
		lastErr.ContactID = contactID
		emailCtx, cancel := context.WithTimeout(ctx, segmentDiagnosisTimeout)
		_ = workspaceDB.QueryRowContext(emailCtx,
			`SELECT email FROM contacts WHERE id = $1::uuid`, contactID).Scan(&lastErr.Email)
		cancel()
	}

	p.logger.WithFields(map[string]interface{}{
		"segment_id": segment.ID,
		"column":     lastErr.Column,
		"path":       lastErr.Path,
		"type":       lastErr.Type,
	}).Warn("Segment query cannot convert a contact's value, membership left unchanged")

	if _, err := p.segmentRepo.SetSegmentLastError(ctx, workspaceID, segment.ID, segment.Version, lastErr); err != nil {
		return fmt.Errorf("failed to record the last error of segment %s: %w", segment.ID, err)
	}
	// Written, or refused because another pass recorded one first: either way the segment holds
	// an error now, and the rest of the batch leaves it alone.
	segment.LastError = lastErr
	return nil
}

// rebindPlaceholders shifts SQL placeholders by the given offset, so a segment query written
// against $1..$n can be spliced into a larger UNION that already consumed argOffset-1 args.
// e.g., $1, $2, $3 becomes $5, $6, $7 if offset is 5.
//
// The shift is computed from each placeholder's own number, not from the order it appears in.
// Renumbering by occurrence silently corrupts any query that references the same placeholder
// twice — which the query builder does whenever a JSONB key is bound once and used in two
// comparisons (a multi-value `contains`, or a NULL-inclusive relative-date filter). Such a query
// would gain a placeholder it has no argument for and fail to bind, taking down segment
// evaluation for the whole contact, since every segment is checked in one UNION.
func (p *ContactSegmentQueueProcessor) rebindPlaceholders(sql string, offset int) string {
	var result strings.Builder
	i := 0

	for i < len(sql) {
		if sql[i] == '$' && i+1 < len(sql) && sql[i+1] >= '0' && sql[i+1] <= '9' {
			// Found a placeholder, extract the number
			j := i + 1
			for j < len(sql) && sql[j] >= '0' && sql[j] <= '9' {
				j++
			}

			num, err := strconv.Atoi(sql[i+1 : j])
			if err != nil {
				// Not a number we can shift; emit verbatim rather than corrupt the query.
				result.WriteString(sql[i:j])
				i = j
				continue
			}

			result.WriteString(fmt.Sprintf("$%d", offset+num-1))
			i = j
		} else {
			result.WriteByte(sql[i])
			i++
		}
	}

	return result.String()
}

// ClaimDelay is how long a request waits in the queue before it is claimed.
func (p *ContactSegmentQueueProcessor) ClaimDelay() time.Duration { return p.claimDelay }

// NextClaimable tells when the workspace's oldest request becomes claimable, with the
// processor's claim delay.
func (p *ContactSegmentQueueProcessor) NextClaimable(ctx context.Context, workspaceID string) (domain.ContactSegmentQueueClaimState, error) {
	return p.queueRepo.NextClaimable(ctx, workspaceID, p.claimDelay)
}

// GetQueueSize returns the number of contacts waiting to be processed
func (p *ContactSegmentQueueProcessor) GetQueueSize(ctx context.Context, workspaceID string) (int, error) {
	return p.queueRepo.GetQueueSize(ctx, workspaceID)
}
