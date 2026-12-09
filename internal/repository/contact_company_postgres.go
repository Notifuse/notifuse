package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// contactLinkAttempts is how many times a link write runs its transaction: a deadlock at any
// statement (the commit included), a contact that changed under UpsertContactInTx, or an
// alias that moved between its two reads start it again.
const contactLinkAttempts = 3

type linkRetryCause int

const (
	linkRetryNone linkRetryCause = iota
	linkRetryDeadlock
	linkRetryIdentity
	linkRetryAlias
)

type linkRetry struct{ cause linkRetryCause }

func (e *linkRetry) Error() string { return "the contact's link write must start again" }

type contactCompanyRepository struct {
	workspaceRepo domain.WorkspaceRepository
}

// NewContactCompanyRepository returns the PostgreSQL repository of contact links.
func NewContactCompanyRepository(workspaceRepo domain.WorkspaceRepository) domain.ContactCompanyRepository {
	return &contactCompanyRepository{workspaceRepo: workspaceRepo}
}

var _ domain.ContactCompanyRepository = (*contactCompanyRepository)(nil)

func (r *contactCompanyRepository) WriteContactLinks(ctx context.Context, workspaceID string, request domain.ContactLinkRequest) (domain.ContactLinkResult, error) {
	if request.Operation != domain.ContactLinkOperationUpsert {
		if request.Contact.ContactID == "" && request.Contact.Email == "" {
			return domain.ContactLinkResult{}, fmt.Errorf("contact_id or email is required")
		}
		// An id that is not a UUID, or an email that is not one, designates nobody: no
		// transaction for it.
		if err := request.Contact.Validate(); err != nil {
			return domain.ContactLinkResult{}, domain.ErrContactNotFound
		}
		request.Contact.Email = domain.NormalizeEmail(request.Contact.Email)
	} else if request.Upsert == nil {
		return domain.ContactLinkResult{}, fmt.Errorf("an upsert needs a contact")
	}
	if (request.Operation == domain.ContactLinkOperationUnlink || request.Operation == domain.ContactLinkOperationSetPrimary) && len(request.Entries) != 1 {
		return domain.ContactLinkResult{}, fmt.Errorf("%s takes exactly one company", request.Operation)
	}
	if err := domain.ValidateContactCompanyEntries(request.Entries); err != nil {
		return domain.ContactLinkResult{}, err
	}
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return domain.ContactLinkResult{}, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	last := linkRetryNone
	for attempt := 1; attempt <= contactLinkAttempts; attempt++ {
		if attempt > 1 {
			contactLinksBeforeRetry(ctx, attempt)
		}
		result, err := r.writeContactLinksOnce(ctx, db, request, attempt == contactLinkAttempts)
		var retry *linkRetry
		if !errors.As(err, &retry) {
			if err == nil && request.Operation == domain.ContactLinkOperationUpsert {
				contactUpsertAfterCommit(ctx, result.ContactID)
			}
			return result, err
		}
		last = retry.cause
	}
	switch last {
	case linkRetryIdentity:
		options := domain.ContactUpsertOptions{}
		for _, opt := range request.UpsertOptions {
			opt(&options)
		}
		if options.EmailOnly || options.NoRename {
			return domain.ContactLinkResult{}, domain.ErrContactUpsertConflict
		}
		return domain.ContactLinkResult{}, &domain.ErrContactIdentityConflict{}
	case linkRetryAlias:
		return domain.ContactLinkResult{}, domain.ErrCompanyAliasConflict
	}
	return domain.ContactLinkResult{}, domain.ErrContactLinkRetryable
}

// linkRetryable turns a deadlock, at any statement, into a retry.
func linkRetryable(err error) error {
	var pqErr *pq.Error
	if err != nil && errors.As(err, &pqErr) && pqErr.Code == "40P01" {
		return &linkRetry{cause: linkRetryDeadlock}
	}
	return err
}

// cloneContact copies a contact and every value its pointer fields point to: an attempt that
// fails must leave the request as it was for the next one.
func cloneContact(c *domain.Contact) *domain.Contact {
	clone := *c
	v := reflect.ValueOf(&clone).Elem()
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if f.Kind() == reflect.Ptr && !f.IsNil() && f.CanSet() {
			copied := reflect.New(f.Elem().Type())
			copied.Elem().Set(f.Elem())
			f.Set(copied)
		}
	}
	return &clone
}

func (r *contactCompanyRepository) writeContactLinksOnce(ctx context.Context, db *sql.DB, request domain.ContactLinkRequest, lastAttempt bool) (domain.ContactLinkResult, error) {
	var result domain.ContactLinkResult
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return result, linkRetryable(fmt.Errorf("failed to begin the link write: %w", err))
	}
	defer func() { _ = tx.Rollback() }()

	// 1. The contact, locked by its id.
	switch request.Operation {
	case domain.ContactLinkOperationUpsert:
		attempt := cloneContact(request.Upsert)
		isNew, err := UpsertContactInTx(ctx, tx, attempt, request.UpsertOptions...)
		if err != nil {
			if errors.Is(err, domain.ErrContactUpsertRetry) {
				return result, &linkRetry{cause: linkRetryIdentity}
			}
			return result, linkRetryable(err)
		}
		result.ContactID, result.Email, result.ContactCreated = attempt.ID, attempt.Email, isNew
	default:
		var row *sql.Row
		if request.Contact.ContactID != "" {
			row = tx.QueryRowContext(ctx, `SELECT id::text, email FROM contacts WHERE id = $1::uuid FOR NO KEY UPDATE`, request.Contact.ContactID)
		} else {
			row = tx.QueryRowContext(ctx, `SELECT id::text, email FROM contacts WHERE email = $1 FOR NO KEY UPDATE`, request.Contact.Email)
		}
		if err := row.Scan(&result.ContactID, &result.Email); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return result, domain.ErrContactNotFound
			}
			return result, linkRetryable(fmt.Errorf("failed to lock the contact: %w", err))
		}
		if err := request.Contact.CheckLockedEmail(result.Email); err != nil {
			return result, err
		}
	}

	// 2. Every link of the contact, stable under its lock.
	existing, err := readContactLinks(ctx, tx, result.ContactID)
	if err != nil {
		return result, linkRetryable(err)
	}

	// 3. Aliases, read once, then the companies locked, then the aliases read again.
	entries := append([]domain.ContactCompanyEntry(nil), request.Entries...)
	externalIDs, domains := entryAliases(entries)
	aliases, err := resolveCompanyAliases(ctx, tx, externalIDs, domains)
	if err != nil {
		return result, linkRetryable(err)
	}
	contactLinksAfterAliasRead(ctx, result.ContactID, 1)
	lockIDs := map[string]bool{}
	for _, l := range existing {
		lockIDs[l.CompanyID] = true
	}
	for _, e := range entries {
		if e.Company.ID != "" {
			lockIDs[e.Company.ID] = true
		}
	}
	for _, id := range aliases {
		lockIDs[id] = true
	}
	deleting, err := lockCompaniesKeyShare(ctx, tx, lockIDs)
	if err != nil {
		return result, linkRetryable(err)
	}
	contactLinksBetweenAliasReads(ctx, result.ContactID)
	again, err := resolveCompanyAliases(ctx, tx, externalIDs, domains)
	if err != nil {
		return result, linkRetryable(err)
	}
	contactLinksAfterAliasRead(ctx, result.ContactID, 2)
	if !reflect.DeepEqual(aliases, again) {
		moved := movedAliases(aliases, again)
		if !lastAttempt || !onlyDerivedAliases(entries, moved) {
			return result, &linkRetry{cause: linkRetryAlias}
		}
		// Last attempt: a derived entry whose domain changed owner is dropped.
		entries = dropDerived(entries, func(e domain.ContactCompanyEntry) bool { return moved[aliasKey(e.Company)] })
	}
	for i := range existing {
		existing[i].CompanyDeleting = deleting[existing[i].CompanyID]
	}

	// 4. The requested companies, resolved to ids: a missing or deleting one is refused,
	// unless the entry is derived, which is dropped.
	var inputs []domain.ContactCompanyLinkInput
	var kept []domain.ContactCompanyEntry
	for _, e := range entries {
		id := e.Company.ID
		if id == "" {
			id = again[aliasKey(e.Company)]
		}
		isDeleting, locked := deleting[id]
		if id == "" || !locked || isDeleting {
			if e.Derived {
				continue
			}
			return result, domain.ErrCompanyNotFound
		}
		kept = append(kept, e)
		inputs = append(inputs, domain.ContactCompanyLinkInput{CompanyID: id, Role: e.Role, SetPrimary: e.SetPrimary})
	}

	// 5. The final state and its writes.
	var writes []domain.ContactCompanyWrite
	var deletes []string
	switch request.Operation {
	case domain.ContactLinkOperationLink, domain.ContactLinkOperationUpsert:
		writes, err = domain.PlanContactCompanyLinks(existing, inputs)
		if errors.Is(err, domain.ErrTooManyCompanies) && allDerived(kept) {
			writes, err = nil, nil
		}
	case domain.ContactLinkOperationUnlink:
		if len(inputs) == 1 && domain.PlanContactCompanyUnlink(existing, inputs[0].CompanyID) == domain.ContactCompanyUnlinkDelete {
			deletes = []string{inputs[0].CompanyID}
		}
	case domain.ContactLinkOperationSetPrimary:
		if len(inputs) == 1 {
			writes, err = domain.PlanContactCompanySetPrimary(existing, inputs[0].CompanyID)
		}
	}
	if err != nil {
		return result, err
	}
	result.Status = linkStatus(request.Operation, writes, deletes)

	if len(writes) == 0 && len(deletes) == 0 {
		if request.Operation != domain.ContactLinkOperationUpsert {
			return result, nil // ROLLBACK: nothing to write
		}
		if err := tx.Commit(); err != nil {
			// Nothing was written: no result, not even the id of a contact the upsert created.
			return domain.ContactLinkResult{}, linkRetryable(fmt.Errorf("failed to commit the contact: %w", err))
		}
		return result, nil
	}

	// 6. The contact's queue row before any link write, so before any automation row the
	// commit takes.
	if _, err := tx.ExecContext(ctx, `INSERT INTO contact_segment_queue (contact_id, queued_at) VALUES ($1::uuid, CURRENT_TIMESTAMP)
		ON CONFLICT (contact_id) DO UPDATE SET queued_at = EXCLUDED.queued_at`, result.ContactID); err != nil {
		return result, linkRetryable(fmt.Errorf("failed to queue the contact: %w", err))
	}
	derivedIDs := map[string]bool{}
	for i, e := range kept {
		if e.Derived {
			derivedIDs[inputs[i].CompanyID] = true
		}
	}
	derivedLinks := 0
	for _, w := range writes {
		var err error
		switch w.Kind {
		case domain.ContactCompanyWriteInsert:
			_, err = tx.ExecContext(ctx, `INSERT INTO contact_companies (contact_id, company_id, is_primary, role, source) VALUES ($1::uuid, $2, $3, $4, $5)`,
				result.ContactID, w.CompanyID, w.IsPrimary, w.Role, request.Source)
			if derivedIDs[w.CompanyID] {
				derivedLinks++
			}
		case domain.ContactCompanyWriteUpdate:
			_, err = tx.ExecContext(ctx, `UPDATE contact_companies SET is_primary = $3, role = $4, updated_at = clock_timestamp() WHERE contact_id = $1::uuid AND company_id = $2`,
				result.ContactID, w.CompanyID, w.IsPrimary, w.Role)
		}
		if err != nil {
			return result, linkRetryable(fmt.Errorf("failed to write a link: %w", err))
		}
	}
	for _, companyID := range deletes {
		if _, err := tx.ExecContext(ctx, `DELETE FROM contact_companies WHERE contact_id = $1::uuid AND company_id = $2`, result.ContactID, companyID); err != nil {
			return result, linkRetryable(fmt.Errorf("failed to remove a link: %w", err))
		}
	}
	contactLinksBeforeCommit(ctx, result.ContactID)
	if err := tx.Commit(); err != nil {
		// Nothing was written: no result, not even the id of a contact the upsert created.
		return domain.ContactLinkResult{}, linkRetryable(fmt.Errorf("failed to commit the links: %w", err))
	}
	result.DerivedLinks = derivedLinks
	return result, nil
}

func linkStatus(op domain.ContactLinkOperation, writes []domain.ContactCompanyWrite, deletes []string) domain.ContactLinkStatus {
	switch op {
	case domain.ContactLinkOperationUnlink:
		if len(deletes) > 0 {
			return domain.ContactLinkStatusUnlinked
		}
		return domain.ContactLinkStatusNotLinked
	}
	if len(writes) == 0 {
		return domain.ContactLinkStatusUnchanged
	}
	for _, w := range writes {
		if w.Kind == domain.ContactCompanyWriteInsert {
			return domain.ContactLinkStatusLinked
		}
	}
	return domain.ContactLinkStatusUpdated
}

func readContactLinks(ctx context.Context, tx *sql.Tx, contactID string) ([]domain.ContactCompanyLink, error) {
	rows, err := tx.QueryContext(ctx, `SELECT company_id, is_primary, role, created_at FROM contact_companies WHERE contact_id = $1::uuid`, contactID)
	if err != nil {
		return nil, fmt.Errorf("failed to read the contact's links: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var links []domain.ContactCompanyLink
	for rows.Next() {
		var l domain.ContactCompanyLink
		var role sql.NullString
		var created time.Time
		if err := rows.Scan(&l.CompanyID, &l.IsPrimary, &role, &created); err != nil {
			return nil, err
		}
		if role.Valid {
			s := role.String
			l.Role = &s
		}
		l.CreatedAt = created
		links = append(links, l)
	}
	return links, rows.Err()
}

func aliasKey(ref domain.CompanyRef) string {
	if ref.ExternalID != "" {
		return "e:" + ref.ExternalID
	}
	if ref.Domain != "" {
		return "d:" + ref.Domain
	}
	return ""
}

func entryAliases(entries []domain.ContactCompanyEntry) (externalIDs, domains []string) {
	externalIDs, domains = []string{}, []string{}
	for _, e := range entries {
		if e.Company.ExternalID != "" {
			externalIDs = append(externalIDs, e.Company.ExternalID)
		}
		if e.Company.Domain != "" {
			domains = append(domains, e.Company.Domain)
		}
	}
	return externalIDs, domains
}

// resolveCompanyAliases reads, in one statement and so from one snapshot, the company each
// requested external_id (of a company not being deleted) and domain designates.
func resolveCompanyAliases(ctx context.Context, tx *sql.Tx, externalIDs, domains []string) (map[string]string, error) {
	aliases := map[string]string{}
	if len(externalIDs) == 0 && len(domains) == 0 {
		return aliases, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT 'e:' || c.external_id, c.id FROM companies c WHERE c.external_id = ANY($1::text[]) AND c.deleting_at IS NULL
		UNION ALL
		SELECT 'd:' || d.domain, d.company_id FROM company_domains d WHERE d.domain = ANY($2::text[])`, pq.Array(externalIDs), pq.Array(domains))
	if err != nil {
		return nil, fmt.Errorf("failed to resolve company identifiers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			return nil, err
		}
		aliases[key] = id
	}
	return aliases, rows.Err()
}

// lockCompaniesKeyShare locks the companies in id order in FOR KEY SHARE, which the deletion
// mark (FOR UPDATE) waits for and company updates (FOR NO KEY UPDATE) do not, and returns
// which are being deleted. A company that does not exist is absent from the map.
func lockCompaniesKeyShare(ctx context.Context, tx *sql.Tx, ids map[string]bool) (map[string]bool, error) {
	deleting := map[string]bool{}
	if len(ids) == 0 {
		return deleting, nil
	}
	list := make([]string, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, deleting_at IS NOT NULL FROM companies WHERE id = ANY($1::text[]) ORDER BY id FOR KEY SHARE`, pq.Array(list))
	if err != nil {
		return nil, fmt.Errorf("failed to lock the companies: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var d bool
		if err := rows.Scan(&id, &d); err != nil {
			return nil, err
		}
		deleting[id] = d
	}
	return deleting, rows.Err()
}

func movedAliases(before, after map[string]string) map[string]bool {
	moved := map[string]bool{}
	for k, v := range before {
		if after[k] != v {
			moved[k] = true
		}
	}
	for k, v := range after {
		if before[k] != v {
			moved[k] = true
		}
	}
	return moved
}

func onlyDerivedAliases(entries []domain.ContactCompanyEntry, moved map[string]bool) bool {
	for _, e := range entries {
		if moved[aliasKey(e.Company)] && !e.Derived {
			return false
		}
	}
	return true
}

func dropDerived(entries []domain.ContactCompanyEntry, drop func(domain.ContactCompanyEntry) bool) []domain.ContactCompanyEntry {
	var kept []domain.ContactCompanyEntry
	for _, e := range entries {
		if e.Derived && drop(e) {
			continue
		}
		kept = append(kept, e)
	}
	return kept
}

func allDerived(entries []domain.ContactCompanyEntry) bool {
	if len(entries) == 0 {
		return false
	}
	for _, e := range entries {
		if !e.Derived {
			return false
		}
	}
	return true
}
