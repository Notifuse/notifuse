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
	// sendErasureRepo erases what the sending engine keeps. It is nil while the engine is not used. Set by
	// SetSendErasureRepository.
	sendErasureRepo domain.SendErasureRepository
	// companyRepo and companyLinkRepo write the companies field of contacts.upsert and of an
	// import line. Set by SetCompanyRepositories; app wiring always supplies them.
	companyRepo     domain.CompanyRepository
	companyLinkRepo domain.ContactCompanyRepository
	logger          logger.Logger
}

// SetCompanyRepositories supplies the repositories that link a contact to companies when an
// upsert or an import line carries a companies field.
func (s *ContactService) SetCompanyRepositories(companies domain.CompanyRepository, links domain.ContactCompanyRepository) {
	s.companyRepo = companies
	s.companyLinkRepo = links
}

// isCompanyLinkError tells whether err refuses the companies of an upsert: errors a caller
// acts on, each with its own status.
func isCompanyLinkError(err error) bool {
	return errors.Is(err, domain.ErrCompanyNotFound) ||
		errors.Is(err, domain.ErrTooManyCompanies) ||
		errors.Is(err, domain.ErrCompanyAliasConflict) ||
		errors.Is(err, domain.ErrContactLinkRetryable)
}

// hasCompanyEntries tells whether a contact asks to be linked to at least one company.
func hasCompanyEntries(c *domain.Contact) bool {
	return c.Companies != nil && len(c.Companies.Entries) > 0
}

// upsertWithCompanies writes the contact and its links in one transaction (the common link
// protocol). It leaves the stored id and email on the contact, as UpsertContact does.
func (s *ContactService) upsertWithCompanies(ctx context.Context, workspaceID string, contact *domain.Contact, source string, opts ...domain.ContactUpsertOption) (isNew bool, derivedLinks int, err error) {
	if s.companyLinkRepo == nil {
		return false, 0, fmt.Errorf("companies cannot be linked here")
	}
	result, err := s.companyLinkRepo.WriteContactLinks(ctx, workspaceID, domain.ContactLinkRequest{
		Operation:     domain.ContactLinkOperationUpsert,
		Upsert:        contact,
		UpsertOptions: opts,
		Entries:       contact.Companies.Entries,
		Source:        source,
	})
	if err != nil {
		return false, 0, err
	}
	contact.ID, contact.Email = result.ContactID, result.Email
	return result.ContactCreated, result.DerivedLinks, nil
}

// ContactsWithCompanies returns the contacts, in their order, each with its links to
// companies that are not being deleted: an empty list for a contact with none.
func (s *ContactService) ContactsWithCompanies(ctx context.Context, workspaceID string, contacts []*domain.Contact) ([]*domain.ContactWithCompanies, error) {
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}
	if !userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(domain.PermissionResourceContacts, domain.PermissionTypeRead,
			"Insufficient permissions: read access to contacts required")
	}
	out := make([]*domain.ContactWithCompanies, 0, len(contacts))
	if len(contacts) == 0 {
		return out, nil
	}
	if s.companyLinkRepo == nil {
		return nil, fmt.Errorf("companies cannot be read here")
	}
	ids := make([]string, 0, len(contacts))
	for _, c := range contacts {
		ids = append(ids, c.ID)
	}
	contactsWithCompaniesBeforeRead(ctx, ids)
	byContact, err := s.companyLinkRepo.ListContactCompanies(ctx, workspaceID, ids)
	if err != nil {
		return nil, fmt.Errorf("failed to read the contacts' companies: %w", err)
	}
	for _, c := range contacts {
		companies := byContact[c.ID]
		if companies == nil {
			companies = []domain.ContactCompany{}
		}
		out = append(out, &domain.ContactWithCompanies{Contact: c, Companies: companies})
	}
	return out, nil
}

// SetErasureRepository supplies the erasure steps that span tables no other repository
// owns. A setter rather than another positional constructor argument, which the comment on
// NewContactService warns against.
func (s *ContactService) SetErasureRepository(repo domain.ContactErasureRepository) {
	s.erasureRepo = repo
}

// SetSendErasureRepository makes a deletion erase what the sending engine keeps of a contact.
func (s *ContactService) SetSendErasureRepository(repo domain.SendErasureRepository) {
	s.sendErasureRepo = repo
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

// DeleteContact deletes the contact a designation names (its id, the email it holds, or both)
// and erases what it left. The steps are separate statements in an order the comments
// explain, and an erasure request, written first, is what lets an interrupted deletion be
// finished: by a new call, or by the daily retention run.
//
// A call for a contact that is gone finishes the requests left for it. By id, a contact that
// neither exists nor left a request is domain.ErrContactNotFound. By an address nobody
// holds, the call succeeds as it always did, and erases what is still kept at that address.
func (s *ContactService) DeleteContact(ctx context.Context, workspaceID string, designation domain.ContactDesignation, opts domain.DeleteContactOptions) error {
	designation.ContactID = strings.ToLower(strings.TrimSpace(designation.ContactID))
	// Normalize email for consistent lookups
	designation.Email = domain.NormalizeEmail(designation.Email)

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
	if s.erasureRepo == nil {
		return fmt.Errorf("failed to delete contact: the erasure repository is not configured")
	}

	contact, err := s.contactToDelete(ctx, workspaceID, designation)
	if err != nil {
		return err
	}
	if contact == nil {
		return s.finishDeletionOfGoneContact(ctx, workspaceID, designation, opts)
	}
	domain.AuditFromContext(ctx).NameContact(contact.ID, contact.Email)

	// The request first: once the contact row is gone, it is what keeps the contact's id
	// and address, for the rest of this deletion and for whoever finishes it if it stops.
	request, err := s.erasureRepo.OpenRequest(ctx, workspaceID, contact.ID, contact.Email)
	if err != nil {
		s.logger.WithField("contact_id", contact.ID).Error(fmt.Sprintf("Failed to write the erasure request: %v", err))
		return fmt.Errorf("failed to write the erasure request: %w", err)
	}
	alive := domain.ErasureScope{ContactID: contact.ID, Email: contact.Email, ContactAlive: true}

	if s.sendErasureRepo != nil {
		if err := s.sendErasureRepo.EndContactEmails(ctx, workspaceID, alive); err != nil {
			s.logger.WithField("contact_id", contact.ID).Error(fmt.Sprintf("Failed to end the emails of the contact: %v", err))
			return fmt.Errorf("failed to end the emails of the contact: %w", err)
		}
	}

	// Queued mail goes next. Every other step below cleans up a row that already
	// exists; this is the only one that stops something from still happening, and
	// every moment it waits is a moment a worker can claim a row and send to the
	// address we were asked to erase.
	//
	// Fatal on error: reporting a contact as deleted while their mail is still on
	// its way to them is precisely the outcome this prevents.
	//
	// It does not close the window entirely: a row written after this step is removed
	// by the second pass that follows the contact row, and the send path checks the
	// contact before it sends.
	if s.emailQueueRepo != nil {
		if _, err := s.emailQueueRepo.DeleteForContact(ctx, workspaceID, alive); err != nil {
			s.logger.WithField("contact_id", contact.ID).Error(fmt.Sprintf("Failed to delete queued emails: %v", err))
			return fmt.Errorf("failed to delete queued emails: %w", err)
		}
	}

	// Delete related data first. The messages of the sending engine wait for the contact row to
	// be gone: an attempt under way would write in them again, and nothing would link them to
	// the contact any more.
	if s.sendErasureRepo == nil {
		if err := s.messageHistoryRepo.DeleteForContact(ctx, workspaceID, alive); err != nil {
			s.logger.WithField("contact_id", contact.ID).Error(fmt.Sprintf("Failed to delete message history: %v", err))
			return fmt.Errorf("failed to delete message history: %w", err)
		}
	}

	if err := s.inboundWebhookEventRepo.DeleteForContact(ctx, workspaceID, alive); err != nil {
		s.logger.WithField("contact_id", contact.ID).Error(fmt.Sprintf("Failed to delete webhook events: %v", err))
		return fmt.Errorf("failed to delete webhook events: %w", err)
	}

	// The contact row goes before the rest, and the order is load-bearing rather than
	// stylistic: the writers that add rows for a contact (the web analytics projection,
	// the timeline, the queue) hold a lock on its row while they write, so once the row
	// is deleted and committed, every such write has either landed, and the purge below
	// sees it, or finds no contact and writes nothing. Erasing in the same transaction
	// as the row would leave the writes that were waiting on it behind.
	//
	// One short transaction holds what must not be seen half-done: the contact's opt-outs
	// survive them as hashes, written by the statement that deletes their contact_lists
	// rows (a later import of the address must not subscribe someone who unsubscribed,
	// bounced or complained), under the address read again with the row locked; with
	// forget_opt_outs, nothing is kept, not even a hash an earlier, interrupted attempt
	// recorded. A contact already gone must NOT abort the rest: another call got there
	// first, and what follows is idempotent. But that call may have kept the opt-outs this
	// one was asked to forget, so this one is answered as if it had come after.
	email, deleted, err := s.erasureRepo.DeleteContact(ctx, workspaceID, *request, opts.ForgetOptOuts, domain.OptOutHashSourceDelete)
	if err != nil {
		s.logger.WithField("contact_id", contact.ID).Error(fmt.Sprintf("Failed to delete contact: %v", err))
		return fmt.Errorf("failed to delete contact: %w", err)
	}
	if !deleted && opts.ForgetOptOuts {
		return s.finishDeletionOfGoneContact(ctx, workspaceID, designation, opts)
	}
	request.Email = email

	return s.finishErasure(ctx, workspaceID, *request)
}

// contactToDelete reads the contact a deletion designates, nil when nobody is designated
// any more. An id given with an email its contact does not hold designates two contacts.
func (s *ContactService) contactToDelete(ctx context.Context, workspaceID string, designation domain.ContactDesignation) (*domain.Contact, error) {
	var contact *domain.Contact
	var err error
	if designation.ContactID != "" {
		contact, err = s.repo.GetContactByID(ctx, workspaceID, designation.ContactID)
	} else {
		contact, err = s.repo.GetContactByEmail(ctx, workspaceID, designation.Email)
	}
	if err != nil {
		if isContactNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get contact: %w", err)
	}
	if designation.ContactID != "" && designation.Email != "" && domain.NormalizeEmail(contact.Email) != designation.Email {
		return nil, &domain.ErrContactIdentityConflict{
			Lookup:        domain.ContactUpsertLookup{ID: designation.ContactID, ByID: contact.ID, Email: designation.Email},
			RenameRefused: true,
		}
	}
	return contact, nil
}

// isContactNotFound tells a contact read that found nobody from one that failed.
func isContactNotFound(err error) bool {
	return errors.Is(err, domain.ErrContactNotFound) || strings.Contains(err.Error(), "contact not found")
}

// finishDeletionOfGoneContact handles a deletion that designates no contact: it finishes the
// erasure requests left for it (a deletion interrupted after the contact row, or one the
// retention run has not finished yet), none of which names a contact that still exists.
//
// With forget_opt_outs, an id that designates nobody any more is not found, even when it left
// a request: that request is finished, but the opt-outs are kept. Hashes are kept by address
// alone: another contact may have held this one since, and left its own opt-outs there. Only a
// caller that names the address can have them forgotten.
func (s *ContactService) finishDeletionOfGoneContact(ctx context.Context, workspaceID string, designation domain.ContactDesignation, opts domain.DeleteContactOptions) error {
	requests, err := s.erasureRepo.ResumableRequests(ctx, workspaceID, designation)
	if err != nil {
		return fmt.Errorf("failed to read the erasure requests: %w", err)
	}

	if designation.ContactID != "" {
		if len(requests) == 0 {
			return domain.ErrContactNotFound
		}
	} else {
		// The operator names the address: with forget_opt_outs its hashes are forgotten
		// whether or not a request is left there, as before contacts had an id.
		if opts.ForgetOptOuts {
			if err := s.erasureRepo.ForgetOptOutHashes(ctx, workspaceID, designation.Email); err != nil {
				s.logger.WithField("email", designation.Email).Error(fmt.Sprintf("Failed to forget opt-out hashes: %v", err))
				return fmt.Errorf("failed to forget opt-out hashes: %w", err)
			}
		}
		// Nothing to resume: what is kept at an address nobody holds is erased all the
		// same (provider events that arrived after a deletion ended, the rest of a
		// deletion interrupted before requests existed), through a request of its own.
		if len(requests) == 0 {
			request, err := s.erasureRepo.OpenRequestForAddress(ctx, workspaceID, designation.Email)
			if err != nil {
				return fmt.Errorf("failed to write the erasure request: %w", err)
			}
			requests = []domain.ErasureRequest{*request}
		}
	}

	for _, request := range requests {
		if err := s.finishErasure(ctx, workspaceID, request); err != nil {
			return err
		}
	}
	if designation.ContactID != "" && opts.ForgetOptOuts {
		return domain.ErrContactNotFound
	}
	return nil
}

// EraseDeletedContact finishes an erasure request whose contact row is gone: the retention
// purge deleted it with its list rows (opt-outs kept as hashes), segment memberships and
// queued mail in one transaction, or a manual deletion stopped after it. List rows are not
// touched here: any that exist belong to a contact created since, and may be opt-outs the
// restore trigger just put back. It is idempotent, so a run that stopped half-way finishes
// it. It does not authenticate: the purge worker calls it, never a request.
func (s *ContactService) EraseDeletedContact(ctx context.Context, workspaceID string, request domain.ErasureRequest) error {
	if s.erasureRepo == nil {
		return fmt.Errorf("failed to erase the contact: the erasure repository is not configured")
	}
	return s.finishErasure(ctx, workspaceID, request)
}

// EraseDeletedContacts is EraseDeletedContact for several requests, and returns the errors of those that
// failed, by request. Finding the webhook deliveries of a contact reads their whole table: with the
// sending engine, which writes many, they are deleted for all the contacts at once, and no request is
// removed before that succeeded.
func (s *ContactService) EraseDeletedContacts(ctx context.Context, workspaceID string, requests []domain.ErasureRequest) map[string]error {
	failures := map[string]error{}
	if s.sendErasureRepo == nil || s.erasureRepo == nil {
		for _, request := range requests {
			if err := s.EraseDeletedContact(ctx, workspaceID, request); err != nil {
				failures[request.ID] = err
			}
		}
		return failures
	}
	var scopes []domain.ErasureScope
	var over, erased []domain.ErasureRequest
	for _, request := range requests {
		done, err := s.erase(ctx, workspaceID, request, false)
		if err != nil {
			failures[request.ID] = err
			continue
		}
		scopes, erased = append(scopes, request.Scope()), append(erased, request)
		if done {
			over = append(over, request)
		}
	}
	if len(erased) == 0 {
		return failures
	}
	if _, err := s.erasureRepo.DeleteWebhookDeliveriesOf(ctx, workspaceID, scopes); err != nil {
		for _, request := range erased {
			failures[request.ID] = fmt.Errorf("failed to delete webhook deliveries: %w", err)
		}
		return failures
	}
	for _, request := range over {
		if err := s.erasureRepo.CloseRequest(ctx, workspaceID, request.ID); err != nil {
			failures[request.ID] = fmt.Errorf("failed to remove the erasure request: %w", err)
		}
	}
	return failures
}

// finishErasure erases what follows the contact row in a deletion, then removes the request
// if it was settled when this pass began. A write in flight during the deletion can land
// behind a pass that follows it closely, so that pass leaves the request, and the next daily
// run erases again. The request is removed only once every step succeeded, and
// nowhere else: a request left behind is one somebody still has to finish.
func (s *ContactService) finishErasure(ctx context.Context, workspaceID string, request domain.ErasureRequest) error {
	done, err := s.erase(ctx, workspaceID, request, true)
	if err != nil || !done {
		return err
	}
	if err := s.erasureRepo.CloseRequest(ctx, workspaceID, request.ID); err != nil {
		return fmt.Errorf("failed to remove the erasure request: %w", err)
	}
	return nil
}

// erase runs the steps of finishErasure, with or without the webhook deliveries, and reports whether the
// request can be removed. Its age is read before the first step: read at the end, it could count
// the time this pass took.
func (s *ContactService) erase(ctx context.Context, workspaceID string, request domain.ErasureRequest, deliveries bool) (bool, error) {
	settled, err := s.erasureRepo.RequestIsSettled(ctx, workspaceID, request.ID)
	if err != nil {
		return false, err
	}
	if request.ContactID != "" {
		if err := s.eraseHistory(ctx, workspaceID, request.ContactID); err != nil {
			return false, err
		}
	}
	erased, err := s.eraseByAddress(ctx, workspaceID, request.Scope(), deliveries)
	return settled && erased, err
}

// eraseByAddress erases the request's rows in the tables that keep an address beside the
// contact id: queued emails, message history, provider events, webhook deliveries and web
// analytics rows. For a request with a contact id it is also the second pass over the first
// three: a row written between the first pass and the deletion of the contact row. It reports
// false while the sending engine still holds an email of the contact.
func (s *ContactService) eraseByAddress(ctx context.Context, workspaceID string, scope domain.ErasureScope, deliveries bool) (bool, error) {
	if s.emailQueueRepo != nil {
		if _, err := s.emailQueueRepo.DeleteForContact(ctx, workspaceID, scope); err != nil {
			return false, fmt.Errorf("failed to delete queued emails: %w", err)
		}
	}
	erased := true
	if s.sendErasureRepo == nil {
		if err := s.messageHistoryRepo.DeleteForContact(ctx, workspaceID, scope); err != nil {
			return false, fmt.Errorf("failed to delete message history: %w", err)
		}
	} else {
		var err error
		if erased, err = s.sendErasureRepo.EraseContactEmails(ctx, workspaceID, scope); err != nil {
			return false, fmt.Errorf("failed to erase the emails of the contact: %w", err)
		}
	}
	if err := s.inboundWebhookEventRepo.DeleteForContact(ctx, workspaceID, scope); err != nil {
		return false, fmt.Errorf("failed to delete webhook events: %w", err)
	}

	// Webhook deliveries that carry the contact and were queued before the deletion: a
	// contact.updated, list.* or custom event delivery would ship the data after the
	// erasure. The contact.deleted and segment.left deliveries the deletion itself queued
	// are kept: they are how subscribers learn of it.
	if deliveries {
		if _, err := s.erasureRepo.DeleteWebhookDeliveries(ctx, workspaceID, scope); err != nil {
			s.logger.WithField("workspace_id", workspaceID).Error(fmt.Sprintf("Failed to delete webhook deliveries: %v", err))
			return false, fmt.Errorf("failed to delete webhook deliveries: %w", err)
		}
	}

	// Web analytics rows are anonymized rather than deleted: once the identity is
	// gone they are ordinary anonymous traffic, and removing them would rewrite
	// historical session and pageview totals. A failure keeps the request, so the
	// next call or the daily run tries again.
	if s.webAnalyticsRepo != nil {
		if err := s.webAnalyticsRepo.AnonymizeContact(ctx, workspaceID, scope); err != nil {
			s.logger.WithField("workspace_id", workspaceID).Error(fmt.Sprintf("Failed to anonymize web analytics rows: %v", err))
			return false, fmt.Errorf("failed to anonymize web analytics rows: %w", err)
		}
	}
	return erased, nil
}

// eraseHistory erases the rows that belong to a contact by its id, once its row is gone, in
// an order the comments explain: custom events, segment memberships, timeline, segment
// queue, automation journeys, engagement date.
func (s *ContactService) eraseHistory(ctx context.Context, workspaceID, contactID string) error {
	// Deleting these does not corrupt revenue reporting, which is worth stating
	// because the web analytics comment below makes the opposite argument for its
	// own table. custom_events is read only per-contact — repository lists, and the
	// EXISTS subquery for segment membership — while workspace revenue dashboards
	// aggregate web_goals, whose goal_value is untouched here. So this destroys
	// only the erased contact's own history, exactly as contact_timeline already does.
	//
	// custom_events carries the contact in a NOT NULL column, so it cannot be
	// anonymised in place. Deleted rather than soft-deleted: the table has two
	// AFTER INSERT OR UPDATE triggers, so an UPDATE would re-insert timeline rows
	// for the address whose timeline is about to be purged, and fan the deleted
	// person's event out to webhook subscribers. A plain DELETE fires neither.
	if s.customEventRepo != nil {
		if err := s.customEventRepo.DeleteForEmail(ctx, workspaceID, contactID); err != nil {
			s.logger.WithField("contact_id", contactID).Error(fmt.Sprintf("Failed to delete custom events: %v", err))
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
		if err := s.segmentRepo.DeleteForEmail(ctx, workspaceID, contactID); err != nil {
			s.logger.WithField("contact_id", contactID).Error(fmt.Sprintf("Failed to delete contact segments: %v", err))
			return fmt.Errorf("failed to delete contact segments: %w", err)
		}
	}

	if err := s.contactTimelineRepo.DeleteForEmail(ctx, workspaceID, contactID); err != nil {
		s.logger.WithField("contact_id", contactID).Error(fmt.Sprintf("Failed to delete contact timeline: %v", err))
		return fmt.Errorf("failed to delete contact timeline: %w", err)
	}

	// Last, for the cascade reason above. Also sweeps anything the queue
	// processor was mid-flight on.
	if s.contactSegmentQueueRepo != nil {
		if err := s.contactSegmentQueueRepo.RemoveFromQueue(ctx, workspaceID, contactID); err != nil {
			s.logger.WithField("contact_id", contactID).Error(fmt.Sprintf("Failed to remove contact from the segment queue: %v", err))
			return fmt.Errorf("failed to remove contact from the segment queue: %w", err)
		}
	}

	// Their automation journeys (step executions cascade) and trigger log: the journey
	// context holds the triggering event, and step outputs the address. After the segment
	// step: its segment.left timeline rows start the automations listening for them. The
	// step statistics of the automations drop by this contact; the enrolled counter does not.
	if err := s.erasureRepo.DeleteJourneys(ctx, workspaceID, contactID); err != nil {
		s.logger.WithField("contact_id", contactID).Error(fmt.Sprintf("Failed to delete automation journeys: %v", err))
		return fmt.Errorf("failed to delete automation journeys: %w", err)
	}
	// Their engagement date (the data retention clock).
	if err := s.erasureRepo.DeleteEngagement(ctx, workspaceID, contactID); err != nil {
		s.logger.WithField("contact_id", contactID).Error(fmt.Sprintf("Failed to delete contact engagement: %v", err))
		return fmt.Errorf("failed to delete contact engagement: %w", err)
	}

	return nil
}

func (s *ContactService) BatchImportContacts(ctx context.Context, workspaceID string, contacts []*domain.Contact, listIDs []string, opts domain.ContactImportOptions) *domain.BatchImportContactsResponse {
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

	// The option links a line with an email and no companies field to the existing company
	// that owns the domain of that email: the line gets one derived entry, which designates
	// the company by its domain, resolved again under lock when the line is written. The
	// read decides only which lines get one; its error fails the call before any write.
	if opts.LinkCompaniesByEmailDomain && len(validContacts) > 0 {
		rows := make([]emailDomainImportRow, len(validContacts))
		for i, c := range validContacts {
			rows[i] = emailDomainImportRow{Valid: true, Email: c.Email, CompaniesDeclared: c.Companies != nil}
		}
		derived, _, err := planEmailDomainLinks(true, rows, func(domains []string) (map[string]bool, error) {
			if s.companyRepo == nil {
				return nil, fmt.Errorf("companies cannot be read here")
			}
			return s.companyRepo.FindVisibleCompanyDomains(ctx, workspaceID, domains)
		})
		if err != nil {
			s.logger.WithField("workspace_id", workspaceID).Error(fmt.Sprintf("Failed to read the companies' domains for an import: %v", err))
			response.Error = "failed to read the companies' domains"
			auditImport(ctx, contacts, listIDs, response)
			return response
		}
		for i, d := range derived {
			if d != "" {
				validContacts[i].Companies = &domain.ContactCompaniesInput{
					Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{Domain: d}, Derived: true}},
				}
			}
		}
		contactImportAfterDomainRead(ctx)
	}

	// A contact is designated by its email in the bulk statement. A row that carries an
	// id, an external_id, or no email, may designate its contact otherwise (an external_id
	// can move a contact to the email of the row, and free the address another row takes):
	// the whole import is then applied row by row, in the order of the file, so that two
	// rows designating the same contact are applied one after the other and the last one wins.
	// A row that asks for a link (declared or derived) sends the whole call row by row too,
	// so that each row sees what the rows before it wrote.
	rowByRow := false
	for _, contact := range validContacts {
		if contact.ID != "" || contact.Email == "" || contact.HasExternalID() || hasCompanyEntries(contact) {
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
				var isNew bool
				var err error
				if hasCompanyEntries(contact) {
					var derivedLinks int
					isNew, derivedLinks, err = s.upsertWithCompanies(ctx, workspaceID, contact, domain.ContactCompanySourceImport, domain.ContactUpsertKeepNulls())
					response.LinkedByEmailDomain += derivedLinks
				} else {
					isNew, err = s.repo.UpsertContact(ctx, workspaceID, contact, domain.ContactUpsertKeepNulls())
				}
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

	auditImport(ctx, contacts, listIDs, response)
	return response
}

// auditImport records on the audit row what an import was asked to write, and its refusal.
func auditImport(ctx context.Context, contacts []*domain.Contact, listIDs []string, response *domain.BatchImportContactsResponse) {
	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.AddMetadata("count", len(contacts))
		audit.AddMetadata("list_ids", listIDs)
		if response.Error != "" {
			audit.Fail("import_refused")
		}
	}
}

func (s *ContactService) UpsertContact(ctx context.Context, workspaceID string, contact *domain.Contact, opts ...domain.ContactUpsertOption) domain.UpsertContactOperation {
	operation := domain.UpsertContactOperation{
		Email:  contact.Email,
		Action: domain.UpsertContactOperationCreate,
	}

	// Check if this is a system call (e.g., from Supabase webhook)
	isSystemCall := ctx.Value(domain.SystemCallKey) != nil
	// A link written by this upsert is recorded as coming from the API or the console.
	linkSource := domain.ContactCompanySourceAPI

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
		if user == nil || user.Type != domain.UserTypeAPIKey {
			linkSource = domain.ContactCompanySourceConsole
		}
	}

	if err := contact.Validate(); err != nil {
		operation.Action = domain.UpsertContactOperationError
		operation.Error = err.Error()
		s.logger.WithField("email", contact.Email).Error(fmt.Sprintf("Invalid contact: %v", err))
		return operation
	}

	// CreatedAt and UpdatedAt are optional - if not provided, DB will use CURRENT_TIMESTAMP
	// If provided, the values will be used (allows historical imports)

	var isNew bool
	var err error
	if hasCompanyEntries(contact) {
		isNew, _, err = s.upsertWithCompanies(ctx, workspaceID, contact, linkSource, opts...)
	} else {
		isNew, err = s.repo.UpsertContact(ctx, workspaceID, contact, opts...)
	}
	if err != nil {
		operation.Action = domain.UpsertContactOperationError
		operation.Error = err.Error()
		// An id that designates nobody, a conflict between identifiers and a refused
		// company travel typed, so the handler can answer 404, 409 or 503.
		if isContactIdentityError(err) || isCompanyLinkError(err) {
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
