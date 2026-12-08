package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

type ContactService struct {
	repo                    domain.ContactRepository
	workspaceRepo           domain.WorkspaceRepository
	authService             domain.AuthService
	messageHistoryRepo      domain.MessageHistoryRepository
	inboundWebhookEventRepo domain.InboundWebhookEventRepository
	contactListRepo         domain.ContactListRepository
	contactTimelineRepo     domain.ContactTimelineRepository
	// webAnalyticsRepo is optional: installs without the feature wired still
	// delete contacts normally.
	webAnalyticsRepo domain.WebAnalyticsRepository
	// emailQueueRepo is nil only in test harnesses that do not exercise deletion;
	// app wiring always supplies it.
	emailQueueRepo          domain.EmailQueueRepository
	customEventRepo         domain.CustomEventRepository
	segmentRepo             domain.SegmentRepository
	contactSegmentQueueRepo domain.ContactSegmentQueueRepository
	// erasureRepo holds the erasure steps no other repository owns: automation journeys,
	// webhook deliveries carrying the address, opt-out hashes. Set by
	// SetErasureRepository; app wiring always supplies it.
	erasureRepo domain.ContactErasureRepository
	logger      logger.Logger
}

// SetErasureRepository supplies the erasure steps that span tables no other repository
// owns. A setter rather than another positional constructor argument, which the comment on
// NewContactService warns against.
func (s *ContactService) SetErasureRepository(repo domain.ContactErasureRepository) {
	s.erasureRepo = repo
}

// NewContactService takes its dependencies positionally, which is defensible at
// this arity only because the repository types are distinct interfaces — swapping
// two of them does not compile.
//
// That stops being true if a fifth repository arrives, or if two of them ever
// share a method set. At that point move to an options struct: the failure mode
// otherwise is a purge that silently targets the wrong table, which no test would
// catch because every mock would still be satisfied.
func NewContactService(
	repo domain.ContactRepository,
	workspaceRepo domain.WorkspaceRepository,
	authService domain.AuthService,
	messageHistoryRepo domain.MessageHistoryRepository,
	inboundWebhookEventRepo domain.InboundWebhookEventRepository,
	contactListRepo domain.ContactListRepository,
	contactTimelineRepo domain.ContactTimelineRepository,
	webAnalyticsRepo domain.WebAnalyticsRepository,
	emailQueueRepo domain.EmailQueueRepository,
	customEventRepo domain.CustomEventRepository,
	segmentRepo domain.SegmentRepository,
	contactSegmentQueueRepo domain.ContactSegmentQueueRepository,
	logger logger.Logger,
) *ContactService {
	return &ContactService{
		repo:                    repo,
		workspaceRepo:           workspaceRepo,
		authService:             authService,
		messageHistoryRepo:      messageHistoryRepo,
		inboundWebhookEventRepo: inboundWebhookEventRepo,
		contactListRepo:         contactListRepo,
		contactTimelineRepo:     contactTimelineRepo,
		webAnalyticsRepo:        webAnalyticsRepo,
		emailQueueRepo:          emailQueueRepo,
		customEventRepo:         customEventRepo,
		segmentRepo:             segmentRepo,
		contactSegmentQueueRepo: contactSegmentQueueRepo,
		logger:                  logger,
	}
}

// GetContactByID retrieves a contact by its id, which stays the same when its email changes.
func (s *ContactService) GetContactByID(ctx context.Context, workspaceID string, id string) (*domain.Contact, error) {
	id = strings.ToLower(strings.TrimSpace(id))

	// Check if this is a system call (e.g., the send that follows an upsert)
	isSystemCall := ctx.Value(domain.SystemCallKey) != nil

	// Only authenticate and check permissions for non-system calls
	if !isSystemCall {
		var err error
		var userWorkspace *domain.UserWorkspace
		ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
		if err != nil {
			return nil, fmt.Errorf("failed to authenticate user: %w", err)
		}

		// Check permission for reading contacts
		if !userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeRead) {
			return nil, domain.NewPermissionError(
				domain.PermissionResourceContacts,
				domain.PermissionTypeRead,
				"Insufficient permissions: read access to contacts required",
			)
		}
	}

	contact, err := s.repo.GetContactByID(ctx, workspaceID, id)
	if err != nil {
		if errors.Is(err, domain.ErrContactNotFound) {
			return nil, err
		}
		s.logger.WithField("contact_id", id).Error(fmt.Sprintf("Failed to get contact by id: %v", err))
		return nil, fmt.Errorf("failed to get contact by id: %w", err)
	}

	return contact, nil
}

func (s *ContactService) GetContactByEmail(ctx context.Context, workspaceID string, email string) (*domain.Contact, error) {
	// Normalize email for consistent lookups
	email = domain.NormalizeEmail(email)

	// Check if this is a system call (e.g., from Supabase webhook)
	isSystemCall := ctx.Value(domain.SystemCallKey) != nil

	// Only authenticate and check permissions for non-system calls
	if !isSystemCall {
		var err error
		var userWorkspace *domain.UserWorkspace
		ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
		if err != nil {
			return nil, fmt.Errorf("failed to authenticate user: %w", err)
		}

		// Check permission for reading contacts
		if !userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeRead) {
			return nil, domain.NewPermissionError(
				domain.PermissionResourceContacts,
				domain.PermissionTypeRead,
				"Insufficient permissions: read access to contacts required",
			)
		}
	}

	contact, err := s.repo.GetContactByEmail(ctx, workspaceID, email)
	if err != nil {
		if strings.Contains(err.Error(), "contact not found") {
			return nil, err
		}
		s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to get contact by email: %v", err))
		return nil, fmt.Errorf("failed to get contact by email: %w", err)
	}

	return contact, nil
}

func (s *ContactService) GetContactByExternalID(ctx context.Context, workspaceID string, externalID string) (*domain.Contact, error) {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading contacts
	if !userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceContacts,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to contacts required",
		)
	}

	contact, err := s.repo.GetContactByExternalID(ctx, workspaceID, externalID)
	if err != nil {
		if strings.Contains(err.Error(), "contact not found") {
			return nil, err
		}
		s.logger.WithField("external_id", externalID).Error(fmt.Sprintf("Failed to get contact by external ID: %v", err))
		return nil, fmt.Errorf("failed to get contact by external ID: %w", err)
	}

	return contact, nil
}

func (s *ContactService) GetContacts(ctx context.Context, req *domain.GetContactsRequest) (*domain.GetContactsResponse, error) {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, req.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading contacts
	if !userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceContacts,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to contacts required",
		)
	}

	response, err := s.repo.GetContacts(ctx, req)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to get contacts: %v", err))
		return nil, fmt.Errorf("failed to get contacts: %w", err)
	}

	return response, nil
}

func (s *ContactService) DeleteContact(ctx context.Context, workspaceID string, email string, opts domain.DeleteContactOptions) error {
	// Normalize email for consistent lookups
	email = domain.NormalizeEmail(email)

	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing contacts
	if !userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceContacts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to contacts required",
		)
	}

	// Queued mail goes first. Every other step below cleans up a row that already
	// exists; this is the only one that stops something from still happening, and
	// every moment it waits is a moment a worker can claim a row and send to the
	// address we were asked to erase.
	//
	// Fatal on error: reporting a contact as deleted while their mail is still on
	// its way to them is precisely the outcome this prevents.
	//
	// It does not close the window entirely. An entry already claimed by a worker
	// is held in memory and will still send — stopping that needs a contact check
	// in the send path itself, which costs a query per email.
	if s.emailQueueRepo != nil {
		if _, err := s.emailQueueRepo.DeleteForEmail(ctx, workspaceID, email); err != nil {
			s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete queued emails: %v", err))
			return fmt.Errorf("failed to delete queued emails: %w", err)
		}
	}

	// Delete related data first
	if err := s.messageHistoryRepo.DeleteForEmail(ctx, workspaceID, email); err != nil {
		s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete message history: %v", err))
		return fmt.Errorf("failed to delete message history: %w", err)
	}

	if err := s.inboundWebhookEventRepo.DeleteForEmail(ctx, workspaceID, email); err != nil {
		s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete webhook events: %v", err))
		return fmt.Errorf("failed to delete webhook events: %w", err)
	}

	// The contact's opt-outs survive them as hashes, written by the same statement that
	// deletes their contact_lists rows: a later import of the address must not subscribe
	// someone who unsubscribed, bounced or complained. Fatal: deleting the rows without
	// the hashes would forget the opt-outs for good. With forget_opt_outs, nothing is kept,
	// not even a hash an earlier, interrupted attempt recorded.
	if s.erasureRepo != nil {
		if opts.ForgetOptOuts {
			if err := s.erasureRepo.ForgetOptOutHashes(ctx, workspaceID, email); err != nil {
				s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to forget opt-out hashes: %v", err))
				return fmt.Errorf("failed to forget opt-out hashes: %w", err)
			}
		} else if _, err := s.erasureRepo.DeleteListRowsKeepingOptOuts(ctx, workspaceID, email, domain.OptOutHashSourceDelete); err != nil {
			s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to record opt-out hashes: %v", err))
			return fmt.Errorf("failed to record opt-out hashes: %w", err)
		}
	}

	if err := s.contactListRepo.DeleteForEmail(ctx, workspaceID, email); err != nil {
		s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete contact list relationships: %v", err))
		return fmt.Errorf("failed to delete contact list relationships: %w", err)
	}

	// The contact row goes first, and the order is load-bearing rather than
	// stylistic. Wrapping this in a transaction has been proposed and is WRONG:
	// inside one, the contact-row DELETE stays invisible to a concurrent buffered
	// beat until commit, so the projection's EXISTS guard would still pass and
	// re-insert timeline rows after the in-transaction purge had already run —
	// reintroducing precisely the bug described below.
	//
	// These are separate statements, not one transaction, and the web
	// analytics projection guards on EXISTS (SELECT 1 FROM contacts ...) — so
	// while the row survives, a beat buffered before the deletion can still flush
	// and re-insert the timeline rows just purged below, leaving a deleted
	// person's browsing history behind with no contact to reach it from.
	// Removing the row first makes that guard fail closed for anything in flight.
	if err := s.repo.DeleteContact(ctx, workspaceID, email); err != nil {
		// A contact row that is already gone must NOT abort the rest: the
		// dependent rows are deleted after it, so a run that removed the contact
		// and then failed part-way — a lock timeout, a dropped connection, an
		// evicted pod — can only be finished by retrying, and the repository
		// reports a zero-row delete as "contact not found". Short-circuiting here
		// would leave that contact's timeline and their address on the web
		// analytics rows with no supported way to remove either, since nothing
		// cascades from contacts.
		if !strings.Contains(err.Error(), "contact not found") {
			s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete contact: %v", err))
			return fmt.Errorf("failed to delete contact: %w", err)
		}
		s.logger.WithField("email", email).
			Info("Contact row already absent; continuing with dependent cleanup")
	}

	return s.eraseHistory(ctx, workspaceID, email)
}

// EraseHistoryOfDeletedContact erases what a contact deleted by the retention purge left
// behind: their messages (redacted), provider events, and everything eraseHistory removes.
// The purge has already deleted the contact row, their list rows (opt-outs kept as hashes),
// segment memberships and queued mail, in one transaction. List rows are not touched here:
// any that exist belong to the address created again since, and may be opt-outs the restore
// trigger just put back. It is idempotent, so a run that stopped half-way finishes it. It
// does not authenticate: the purge worker calls it, never a request.
func (s *ContactService) EraseHistoryOfDeletedContact(ctx context.Context, workspaceID, email string) error {
	if err := s.messageHistoryRepo.DeleteForEmail(ctx, workspaceID, email); err != nil {
		return fmt.Errorf("failed to delete message history: %w", err)
	}
	if err := s.inboundWebhookEventRepo.DeleteForEmail(ctx, workspaceID, email); err != nil {
		return fmt.Errorf("failed to delete webhook events: %w", err)
	}
	return s.eraseHistory(ctx, workspaceID, email)
}

// eraseHistory erases what follows the contact row in a deletion, in an order the comments
// explain: custom events, segment memberships, timeline, segment queue, automation journeys,
// engagement date, webhook deliveries; web analytics rows are anonymised.
func (s *ContactService) eraseHistory(ctx context.Context, workspaceID, email string) error {
	// Deleting these does not corrupt revenue reporting, which is worth stating
	// because the web analytics comment below makes the opposite argument for its
	// own table. custom_events is read only per-contact — repository lists, and the
	// EXISTS subquery for segment membership — while workspace revenue dashboards
	// aggregate web_goals, whose goal_value is untouched here. So this destroys
	// only the erased contact's own history, exactly as contact_timeline already does.
	//
	// custom_events carries the address in a NOT NULL column, so it cannot be
	// anonymised in place. Deleted rather than soft-deleted: the table has two
	// AFTER INSERT OR UPDATE triggers, so an UPDATE would re-insert timeline rows
	// for the address whose timeline is about to be purged, and fan the deleted
	// person's event out to webhook subscribers. A plain DELETE fires neither.
	if s.customEventRepo != nil {
		if err := s.customEventRepo.DeleteForEmail(ctx, workspaceID, email); err != nil {
			s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete custom events: %v", err))
			return fmt.Errorf("failed to delete custom events: %w", err)
		}
	}

	// ORDERING, and it is a two-hop cascade rather than a preference:
	//
	//   contact_segments DELETE
	//     -> contact_segment_changes_trigger INSERTs a segment.left row into
	//        contact_timeline carrying OLD.email
	//        -> contact_timeline_queue_trigger INSERTs that address into
	//           contact_segment_queue
	//
	// So this runs BEFORE the timeline purge below — after it, the purge would
	// have already run and the address would sit back on a timeline that reads as
	// cleared — and the queue purge runs AFTER, once the rows the cascade creates
	// actually exist.
	if s.segmentRepo != nil {
		if err := s.segmentRepo.DeleteForEmail(ctx, workspaceID, email); err != nil {
			s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete contact segments: %v", err))
			return fmt.Errorf("failed to delete contact segments: %w", err)
		}
	}

	if err := s.contactTimelineRepo.DeleteForEmail(ctx, workspaceID, email); err != nil {
		s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete contact timeline: %v", err))
		return fmt.Errorf("failed to delete contact timeline: %w", err)
	}

	// Last, for the cascade reason above. Also sweeps anything the queue
	// processor was mid-flight on.
	if s.contactSegmentQueueRepo != nil {
		if err := s.contactSegmentQueueRepo.RemoveFromQueue(ctx, workspaceID, email); err != nil {
			s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to remove contact from the segment queue: %v", err))
			return fmt.Errorf("failed to remove contact from the segment queue: %w", err)
		}
	}

	// Their automation journeys (step executions cascade) and trigger log: the journey
	// context holds the triggering event, and step outputs the address. After the segment
	// step: its segment.left timeline rows start the automations listening for them, which
	// would enrol the contact again under their erased address. The step statistics of the
	// automations drop by this contact; the enrolled counter does not.
	if s.erasureRepo != nil {
		if err := s.erasureRepo.DeleteJourneysForEmail(ctx, workspaceID, email); err != nil {
			s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete automation journeys: %v", err))
			return fmt.Errorf("failed to delete automation journeys: %w", err)
		}
		// Their engagement date (the data retention clock), so a contact created again
		// with this address starts from their own collection.
		if err := s.erasureRepo.DeleteEngagementForEmail(ctx, workspaceID, email); err != nil {
			s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete contact engagement: %v", err))
			return fmt.Errorf("failed to delete contact engagement: %w", err)
		}
	}

	// Webhook deliveries that carry the address and were queued before the deletion: a
	// contact.updated, list.* or custom event delivery would ship the data after the
	// erasure. The contact.deleted and segment.left deliveries the deletion itself queued
	// are kept: they are how subscribers learn of it.
	if s.erasureRepo != nil {
		if _, err := s.erasureRepo.DeleteWebhookDeliveriesForEmail(ctx, workspaceID, email); err != nil {
			s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to delete webhook deliveries: %v", err))
			return fmt.Errorf("failed to delete webhook deliveries: %w", err)
		}
	}

	// Web analytics rows are anonymized rather than deleted: once the address is
	// gone they are ordinary anonymous traffic, and removing them would rewrite
	// historical session and pageview totals. Best-effort — the feature may not
	// be enabled, and a contact deletion must not fail because analytics did.
	if s.webAnalyticsRepo != nil {
		if err := s.webAnalyticsRepo.AnonymizeContact(ctx, workspaceID, email); err != nil {
			s.logger.WithField("email", email).Error(fmt.Sprintf("Failed to anonymize web analytics rows: %v", err))
		}
	}

	return nil
}

func (s *ContactService) BatchImportContacts(ctx context.Context, workspaceID string, contacts []*domain.Contact, listIDs []string) *domain.BatchImportContactsResponse {
	response := &domain.BatchImportContactsResponse{
		Operations: make([]*domain.UpsertContactOperation, 0, len(contacts)),
	}

	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		// Err as well as Error: the handler matches the typed error to pick a status
		// code, and a revoked key, a non-member and an unknown workspace are all
		// indistinguishable once flattened to prose. Setting only the string made
		// every authentication failure answer with the handler's generic fallback
		// status, so an integration whose key was revoked never saw the 401 that
		// tells it to re-authenticate.
		response.Error = fmt.Sprintf("failed to authenticate user: %v", err)
		response.Err = err
		return response
	}

	// Check permission for writing contacts
	if !userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeWrite) {
		permErr := domain.NewPermissionError(
			domain.PermissionResourceContacts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to contacts required",
		)
		response.Error = permErr.Error()
		response.Err = permErr
		return response
	}

	// If listIDs are provided, also check permission for writing lists
	if len(listIDs) > 0 {
		if !userWorkspace.HasPermission(domain.PermissionResourceLists, domain.PermissionTypeWrite) {
			permErr := domain.NewPermissionError(
				domain.PermissionResourceLists,
				domain.PermissionTypeWrite,
				"Insufficient permissions: write access to lists required",
			)
			response.Error = permErr.Error()
			response.Err = permErr
			return response
		}
	}

	// A tracking consent in an import is recorded with the source "import"
	// unless the row names its own.
	for _, contact := range contacts {
		if contact != nil {
			contact.DefaultTrackingConsentSource(domain.TrackingConsentSourceImport)
		}
	}

	// Pre-validate all contacts and separate valid from invalid
	// This allows us to provide immediate feedback on validation errors
	// while still processing valid contacts in bulk
	validContacts := make([]*domain.Contact, 0, len(contacts))
	validContactIndices := make([]int, 0, len(contacts))

	for i, contact := range contacts {
		// CreatedAt and UpdatedAt are optional - if not provided, DB will use CURRENT_TIMESTAMP
		// If provided, the values will be used (allows historical imports)

		if err := contact.Validate(); err != nil {
			// Record validation error
			operation := &domain.UpsertContactOperation{
				Email:  contact.Email,
				Action: domain.UpsertContactOperationError,
				Error:  fmt.Sprintf("invalid contact at index %d: %v", i, err),
			}
			response.Operations = append(response.Operations, operation)
		} else {
			// Add to valid contacts for bulk processing
			validContacts = append(validContacts, contact)
			validContactIndices = append(validContactIndices, i)
		}
	}

	// A contact is designated by its email in the bulk statement. A row that carries an
	// id, or no email, designates its contact otherwise: the whole import is then applied
	// row by row, in the order of the file, so that two rows designating the same contact
	// are applied one after the other and the last one wins.
	rowByRow := false
	for _, contact := range validContacts {
		if contact.ID != "" || contact.Email == "" {
			rowByRow = true
			break
		}
	}

	// Deduplicate contacts by email - keep the last occurrence
	// This prevents PostgreSQL "ON CONFLICT DO UPDATE cannot affect row a second time" error
	// when the same email appears multiple times in a single batch
	if !rowByRow && len(validContacts) > 1 {
		lastIndex := make(map[string]int, len(validContacts))
		for i, c := range validContacts {
			lastIndex[c.Email] = i
		}

		if len(lastIndex) < len(validContacts) {
			deduplicatedContacts := make([]*domain.Contact, 0, len(lastIndex))
			deduplicatedIndices := make([]int, 0, len(lastIndex))
			for i, c := range validContacts {
				if lastIndex[c.Email] == i {
					deduplicatedContacts = append(deduplicatedContacts, c)
					deduplicatedIndices = append(deduplicatedIndices, validContactIndices[i])
				}
			}
			validContacts = deduplicatedContacts
			validContactIndices = deduplicatedIndices
		}
	}

	// If there are valid contacts, perform bulk upsert in chunks
	if len(validContacts) > 0 {
		allResults := make([]domain.BulkUpsertResult, 0, len(validContacts))

		// upsertRows applies rows [from, to) one by one. An error is the error of its row
		// alone: the rows before and after it are written.
		upsertRows := func(from, to int) {
			for i := from; i < to; i++ {
				contact := validContacts[i]
				requestEmail := contact.Email
				// As in the bulk statement, a row writes the fields it fills: an empty
				// cell, sent as null, erases nothing.
				isNew, err := s.repo.UpsertContact(ctx, workspaceID, contact, domain.ContactUpsertKeepNulls())
				if err != nil {
					response.Operations = append(response.Operations, &domain.UpsertContactOperation{
						Email:  requestEmail,
						Action: domain.UpsertContactOperationError,
						Error:  fmt.Sprintf("failed to upsert contact at index %d: %v", validContactIndices[i], err),
					})
					continue
				}
				action := domain.UpsertContactOperationCreate
				if !isNew {
					action = domain.UpsertContactOperationUpdate
				}
				response.Operations = append(response.Operations, &domain.UpsertContactOperation{
					ContactID: contact.ID,
					Email:     contact.Email,
					Action:    action,
				})
				allResults = append(allResults, domain.BulkUpsertResult{ID: contact.ID, Email: contact.Email, IsNew: isNew})
			}
		}

		for chunkStart := 0; chunkStart < len(validContacts); chunkStart += domain.BulkImportChunkSize {
			chunkEnd := chunkStart + domain.BulkImportChunkSize
			if chunkEnd > len(validContacts) {
				chunkEnd = len(validContacts)
			}
			if rowByRow {
				upsertRows(chunkStart, chunkEnd)
				continue
			}
			chunk := validContacts[chunkStart:chunkEnd]

			bulkResults, err := s.repo.BulkUpsertContacts(ctx, workspaceID, chunk)
			if errors.Is(err, domain.ErrContactUpsertConflict) {
				// One row of the chunk carries an external_id another contact holds (the
				// bulk statement cannot say which, nor whether it renames that contact),
				// or the statement was ended to break a deadlock with another writer of
				// the same contacts.
				upsertRows(chunkStart, chunkEnd)
				continue
			}
			if err != nil {
				s.logger.Error(fmt.Sprintf("Bulk upsert failed for chunk %d-%d: %v", chunkStart, chunkEnd-1, err))
				for i := chunkStart; i < chunkEnd; i++ {
					operation := &domain.UpsertContactOperation{
						Email:  validContacts[i].Email,
						Action: domain.UpsertContactOperationError,
						Error:  fmt.Sprintf("failed to upsert contact at index %d: %v", validContactIndices[i], err),
					}
					response.Operations = append(response.Operations, operation)
				}
				continue
			}

			for _, result := range bulkResults {
				action := domain.UpsertContactOperationCreate
				if !result.IsNew {
					action = domain.UpsertContactOperationUpdate
				}
				operation := &domain.UpsertContactOperation{
					ContactID: result.ID,
					Email:     result.Email,
					Action:    action,
				}
				response.Operations = append(response.Operations, operation)
			}
			allResults = append(allResults, bulkResults...)
		}

		// If listIDs were provided, bulk subscribe successfully upserted contacts to lists
		if len(listIDs) > 0 && len(allResults) > 0 {
			// By id: the contacts just written, whatever email they hold by now.
			contactIDs := make([]string, len(allResults))
			for i, result := range allResults {
				contactIDs[i] = result.ID
			}

			err := s.contactListRepo.BulkAddContactsToLists(ctx, workspaceID, contactIDs, listIDs, domain.ContactListStatusActive)
			if err != nil {
				s.logger.Error(fmt.Sprintf("Failed to bulk add contacts to lists: %v", err))
			}
		}
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.AddMetadata("count", len(contacts))
		audit.AddMetadata("list_ids", listIDs)
		if response.Error != "" {
			audit.Fail("import_refused")
		}
	}

	return response
}

func (s *ContactService) UpsertContact(ctx context.Context, workspaceID string, contact *domain.Contact, opts ...domain.ContactUpsertOption) domain.UpsertContactOperation {
	operation := domain.UpsertContactOperation{
		Email:  contact.Email,
		Action: domain.UpsertContactOperationCreate,
	}

	// Check if this is a system call (e.g., from Supabase webhook)
	isSystemCall := ctx.Value(domain.SystemCallKey) != nil

	// Only authenticate and check permissions for non-system calls
	if !isSystemCall {
		var err error
		var user *domain.User
		var userWorkspace *domain.UserWorkspace
		ctx, user, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
		if err != nil {
			operation.Action = domain.UpsertContactOperationError
			operation.Error = err.Error()
			// See BatchImportContacts: the string alone cannot be matched by
			// errors.Is/As, so the handler fell through to its catch-all status and
			// reported a revoked key as a bad request.
			operation.Err = err
			s.logger.WithField("email", contact.Email).Error(fmt.Sprintf("Failed to authenticate user: %v", err))
			return operation
		}

		// Check permission for writing contacts
		if !userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeWrite) {
			permErr := domain.NewPermissionError(
				domain.PermissionResourceContacts,
				domain.PermissionTypeWrite,
				"Insufficient permissions: write access to contacts required",
			)
			operation.Action = domain.UpsertContactOperationError
			operation.Error = permErr.Error()
			operation.Err = permErr
			s.logger.WithField("email", contact.Email).Error(permErr.Error())
			return operation
		}

		// A tracking consent change is recorded as coming from the API or the
		// console unless the caller names its own source. A system caller
		// (transactional send, custom events) attributes its own.
		contact.DefaultTrackingConsentSource(domain.TrackingConsentSourceForUser(user))
	}

	if err := contact.Validate(); err != nil {
		operation.Action = domain.UpsertContactOperationError
		operation.Error = err.Error()
		s.logger.WithField("email", contact.Email).Error(fmt.Sprintf("Invalid contact: %v", err))
		return operation
	}

	// CreatedAt and UpdatedAt are optional - if not provided, DB will use CURRENT_TIMESTAMP
	// If provided, the values will be used (allows historical imports)

	isNew, err := s.repo.UpsertContact(ctx, workspaceID, contact, opts...)
	if err != nil {
		operation.Action = domain.UpsertContactOperationError
		operation.Error = err.Error()
		// An id that designates nobody and a conflict between identifiers travel typed, so
		// the handler can answer 404 and 409.
		if isContactIdentityError(err) {
			operation.Err = err
		}
		s.logger.WithField("email", contact.Email).Error(fmt.Sprintf("Failed to upsert contact: %v", err))
		return operation
	}

	if !isNew {
		operation.Action = domain.UpsertContactOperationUpdate
	}
	// The repository left the id and the email of the stored row on the contact.
	operation.ContactID = contact.ID
	operation.Email = contact.Email

	// Read the row back so the caller learns what was actually stored. The
	// repository merges an update field by field and the database fills in the
	// timestamps, so the struct passed in describes the request, not the result.
	// By id: the email of the request can designate another contact by now.
	// Best effort on purpose: the write is committed by now, and turning a failed
	// read into an error would report a successful upsert as a failure and invite
	// the caller to retry it.
	stored, err := s.repo.GetContactByID(ctx, workspaceID, contact.ID)
	if err != nil {
		s.logger.WithField("contact_id", contact.ID).Error(fmt.Sprintf("Failed to read back upserted contact: %v", err))
	} else {
		operation.Contact = stored
	}

	return operation
}

// isContactIdentityError tells whether err says that the identifiers of an upsert do not
// designate one contact the request may write: errors a caller acts on, each with its own
// status.
func isContactIdentityError(err error) bool {
	var conflict *domain.ErrContactIdentityConflict
	return errors.As(err, &conflict) ||
		errors.Is(err, domain.ErrContactUpsertConflict) ||
		errors.Is(err, domain.ErrContactNotFound) ||
		errors.Is(err, domain.ErrContactEmailRequired)
}

func (s *ContactService) CountContacts(ctx context.Context, workspaceID string) (int, error) {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading contacts
	if !userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeRead) {
		return 0, domain.NewPermissionError(
			domain.PermissionResourceContacts,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to contacts required",
		)
	}

	count, err := s.repo.Count(ctx, workspaceID)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to count contacts: %v", err))
		return 0, fmt.Errorf("failed to count contacts: %w", err)
	}

	return count, nil
}
