package broadcast

import (
	"context"
	"time"

	"go.opencensus.io/trace"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/templatecompanies"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// SenderOption configures a message sender beyond its required collaborators.
type SenderOption func(*senderOptions)

type senderOptions struct {
	companyReader domain.TemplateCompanyReader
}

// WithTemplateCompanyReader gives the sender the reader of the companies its templates show
// (contact.company, contact.companies). Without it, templates see no company.
func WithTemplateCompanyReader(reader domain.TemplateCompanyReader) SenderOption {
	return func(o *senderOptions) { o.companyReader = reader }
}

func applySenderOptions(opts []SenderOption) senderOptions {
	var o senderOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// recipientLanguage is the contact's language as variant resolution reads it.
func recipientLanguage(contact *domain.Contact) string {
	if contact != nil && contact.Language != nil && !contact.Language.IsNull {
		return contact.Language.String
	}
	return ""
}

// loadBatchCompanies reads, in one call, the companies of the batch's recipients whose
// variation (chosen[i], already drawn for recipient i), in their language, references
// companies. It counts nothing: a recipient it skips is counted by the send loop, which
// keeps the broadcast cursor on what was really processed. concerned holds the contacts
// whose content references companies; fellBack is true when the read was skipped or failed,
// so that they go without companies. The send loop counts the fallbacks it really sends.
func loadBatchCompanies(
	ctx context.Context,
	reader domain.TemplateCompanyReader,
	log logger.Logger,
	workspaceID string,
	recipients []*domain.ContactWithList,
	chosen []*domain.Template,
	workspaceDefaultLanguage string,
	timeoutAt time.Time,
) (companies map[string][]domain.TemplateCompany, concerned map[string]bool, fellBack bool) {
	if reader == nil {
		return nil, nil, false
	}
	type contentKey struct {
		template *domain.Template
		language string
	}
	decisions := map[contentKey]bool{}
	concerned = map[string]bool{}
	var contactIDs []string
	for i, recipient := range recipients {
		if i >= len(chosen) || chosen[i] == nil || recipient == nil || recipient.Contact == nil || recipient.Contact.ID == "" {
			continue
		}
		template := chosen[i]
		key := contentKey{template: template, language: template.ResolvedLanguage(recipientLanguage(recipient.Contact), workspaceDefaultLanguage)}
		references, decided := decisions[key]
		if !decided {
			references = template.EmailContentForLanguage(key.language).ReferencesCompanies(nil, nil)
			decisions[key] = references
		}
		if references && !concerned[recipient.Contact.ID] {
			concerned[recipient.Contact.ID] = true
			contactIDs = append(contactIDs, recipient.Contact.ID)
		}
	}
	companies, fellBack = templatecompanies.Load(ctx, reader, log, workspaceID, contactIDs, timeoutAt, !timeoutAt.IsZero())
	return companies, concerned, fellBack
}

// recordCompaniesFallback puts on the batch's span the number of recipients sent without
// the companies their content shows.
func recordCompaniesFallback(ctx context.Context, fallback int) {
	if fallback == 0 {
		return
	}
	if span := trace.FromContext(ctx); span != nil {
		span.AddAttributes(trace.Int64Attribute("companies_fallback", int64(fallback)))
	}
}
