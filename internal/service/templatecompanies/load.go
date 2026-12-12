// Package templatecompanies reads the companies a send shows in its templates
// (contact.company, contact.companies). It is shared by the broadcast senders, the
// automation email node and the transactional send path.
package templatecompanies

import (
	"context"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// now is the clock the budget is computed on; tests replace it.
var now = time.Now

// Load reads the companies of contactIDs within the budget domain.TemplateCompaniesBudget
// gives before deadline (a quarter of what remains, at most 2 s; 2 s without a deadline).
// It returns fallback = true when the read is skipped (under 100 ms of budget) or fails: the
// recipients are then sent without companies, and a warning gives the cause. One call reads
// one page or one send, so the warning comes once per page or send. Without contacts or
// without a reader it reads nothing and does not fall back.
func Load(ctx context.Context, reader domain.TemplateCompanyReader, log logger.Logger, workspaceID string, contactIDs []string, deadline time.Time, hasDeadline bool) (map[string][]domain.TemplateCompany, bool) {
	if len(contactIDs) == 0 || reader == nil {
		return nil, false
	}
	beforeRead(ctx, deadline)
	budget, read := domain.TemplateCompaniesBudget(now(), deadline, hasDeadline)
	if !read {
		log.WithFields(map[string]interface{}{
			"workspace_id": workspaceID,
			"recipients":   len(contactIDs),
		}).Warn("Companies not read for templates: too little time left before the deadline; sending without companies")
		return nil, true
	}
	readCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	companies, err := reader.GetTemplateCompanies(readCtx, workspaceID, contactIDs)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"workspace_id": workspaceID,
			"recipients":   len(contactIDs),
			"budget_ms":    budget.Milliseconds(),
			"error":        err.Error(),
		}).Warn("Companies not read for templates; sending without companies")
		return nil, true
	}
	return companies, false
}
