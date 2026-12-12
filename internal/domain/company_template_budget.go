package domain

import "time"

// Bounds of the time a send gives to reading the companies of its recipients.
const (
	templateCompaniesMaxBudget = 2 * time.Second
	templateCompaniesMinBudget = 100 * time.Millisecond
)

// TemplateCompaniesBudget is the time a send may spend reading companies: a quarter of what
// remains before its deadline, at most 2 s, and 2 s without a deadline. Under 100 ms it says
// not to read: the recipients are then sent without companies.
func TemplateCompaniesBudget(now time.Time, deadline time.Time, hasDeadline bool) (time.Duration, bool) {
	if !hasDeadline {
		return templateCompaniesMaxBudget, true
	}
	budget := deadline.Sub(now) / 4
	if budget > templateCompaniesMaxBudget {
		budget = templateCompaniesMaxBudget
	}
	if budget < templateCompaniesMinBudget {
		return 0, false
	}
	return budget, true
}
