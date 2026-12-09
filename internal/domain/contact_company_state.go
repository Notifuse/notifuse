package domain

import (
	"errors"
	"sort"
	"strings"
	"time"
)

// MaxCompaniesPerContact is the most links a contact can have to companies that are not
// being deleted.
const MaxCompaniesPerContact = 50

var (
	// ErrCompanyNotFound: the company does not exist, or is being deleted.
	ErrCompanyNotFound = errors.New("company not found")
	// ErrDuplicateCompany: two entries of one request designate the same company with
	// different roles or primary flags.
	ErrDuplicateCompany = errors.New("the same company is given twice with different values")
	// ErrMultiplePrimaryCompanies: more than one entry of one request asks to be the primary
	// company.
	ErrMultiplePrimaryCompanies = errors.New("only one company can be set as primary")
	// ErrTooManyCompanies: the request would link the contact to more than
	// MaxCompaniesPerContact companies.
	ErrTooManyCompanies = errors.New("a contact can be linked to at most 50 companies")
	// ErrContactNotLinked: the contact has no link to the company.
	ErrContactNotLinked = errors.New("the contact is not linked to this company")
)

// ContactCompanyLink is a stored link of a contact to a company, as read under the
// contact's lock: every link of the contact, including those to a company being deleted.
type ContactCompanyLink struct {
	CompanyID string
	// IsPrimary is the stored, explicit primary flag.
	IsPrimary bool
	Role      *string
	CreatedAt time.Time
	// CompanyDeleting: the company has deleting_at set. Such a link is invisible: it counts
	// neither in the cap nor for the effective primary.
	CompanyDeleting bool
}

// ContactCompanyLinkInput is one entry of a request that links a contact, its company
// already resolved to an id.
type ContactCompanyLinkInput struct {
	CompanyID string
	// Role: nil keeps the stored role (no role for a new link), null clears it, a value sets
	// it; a value that is empty once trimmed clears it.
	Role *NullableString
	// SetPrimary: nil leaves the primary as it is, true makes this company the explicit
	// primary, false takes the explicit flag off this link.
	SetPrimary *bool
}

// ContactCompanyWriteKind says whether a write inserts a link or updates one.
type ContactCompanyWriteKind string

const (
	ContactCompanyWriteInsert ContactCompanyWriteKind = "insert"
	ContactCompanyWriteUpdate ContactCompanyWriteKind = "update"
)

// ContactCompanyWrite is one write of contact_companies, with the final state of the link.
type ContactCompanyWrite struct {
	Kind      ContactCompanyWriteKind
	CompanyID string
	IsPrimary bool
	Role      *string
}

// ContactCompanyUnlinkAction is what an unlink does.
type ContactCompanyUnlinkAction string

const (
	ContactCompanyUnlinkDelete    ContactCompanyUnlinkAction = "delete"
	ContactCompanyUnlinkNotLinked ContactCompanyUnlinkAction = "not_linked"
)

// EffectivePrimaryCompany returns the company id of the effective primary among the
// visible links: the explicit primary, else the oldest link, ties broken by company id.
// It returns an empty string when no link is visible.
func EffectivePrimaryCompany(links []ContactCompanyLink) string {
	visible := make([]ContactCompanyLink, 0, len(links))
	for _, l := range links {
		if !l.CompanyDeleting {
			visible = append(visible, l)
		}
	}
	if len(visible) == 0 {
		return ""
	}
	sort.SliceStable(visible, func(i, j int) bool {
		a, b := visible[i], visible[j]
		if a.IsPrimary != b.IsPrimary {
			return a.IsPrimary
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.CompanyID < b.CompanyID
	})
	return visible[0].CompanyID
}

// PlanContactCompanyLinks computes, from every stored link of a contact and the entries of
// one request, the writes that bring the links to their final state. The write that takes
// the explicit flag off the old primary comes first, because the unique index on the
// primary would refuse the new one before it. A link that does not change gets no write.
// It writes nothing when it returns an error.
func PlanContactCompanyLinks(existing []ContactCompanyLink, inputs []ContactCompanyLinkInput) ([]ContactCompanyWrite, error) {
	entries, err := mergeContactCompanyInputs(inputs)
	if err != nil {
		return nil, err
	}

	stored := make(map[string]ContactCompanyLink, len(existing))
	visibleBefore := 0
	var oldPrimary string
	for _, l := range existing {
		stored[l.CompanyID] = l
		if !l.CompanyDeleting {
			visibleBefore++
		}
		if l.IsPrimary {
			oldPrimary = l.CompanyID
		}
	}

	added := 0
	for _, e := range entries {
		l, ok := stored[e.CompanyID]
		if ok && l.CompanyDeleting {
			return nil, ErrCompanyNotFound
		}
		if !ok {
			added++
		}
	}
	if added > 0 && visibleBefore+added > MaxCompaniesPerContact {
		return nil, ErrTooManyCompanies
	}

	newPrimary := finalExplicitPrimary(entries, stored, oldPrimary, visibleBefore)

	var writes []ContactCompanyWrite
	written := make(map[string]bool)
	byCompany := make(map[string]ContactCompanyLinkInput, len(entries))
	for _, e := range entries {
		byCompany[e.CompanyID] = e
	}

	if oldPrimary != "" && oldPrimary != newPrimary {
		l := stored[oldPrimary]
		role := l.Role
		if e, ok := byCompany[oldPrimary]; ok {
			role = finalRole(e.Role, l.Role, true)
		}
		writes = append(writes, ContactCompanyWrite{Kind: ContactCompanyWriteUpdate, CompanyID: oldPrimary, Role: role})
		written[oldPrimary] = true
	}

	for _, e := range entries {
		if written[e.CompanyID] {
			continue
		}
		isPrimary := e.CompanyID == newPrimary
		l, linked := stored[e.CompanyID]
		if !linked {
			writes = append(writes, ContactCompanyWrite{
				Kind: ContactCompanyWriteInsert, CompanyID: e.CompanyID, IsPrimary: isPrimary,
				Role: finalRole(e.Role, nil, false),
			})
			continue
		}
		role := finalRole(e.Role, l.Role, true)
		if l.IsPrimary == isPrimary && equalRole(role, l.Role) {
			continue
		}
		writes = append(writes, ContactCompanyWrite{
			Kind: ContactCompanyWriteUpdate, CompanyID: e.CompanyID, IsPrimary: isPrimary, Role: role,
		})
	}

	// A new primary that no entry names can only be the old primary itself, which needs no
	// write.
	return writes, nil
}

// PlanContactCompanyUnlink says whether unlinking the contact from the company deletes a
// link. A link to a company being deleted is invisible, so it counts as not linked. Removing
// the explicit primary promotes nobody: the oldest remaining link becomes the effective one.
func PlanContactCompanyUnlink(existing []ContactCompanyLink, companyID string) ContactCompanyUnlinkAction {
	for _, l := range existing {
		if l.CompanyID == companyID && !l.CompanyDeleting {
			return ContactCompanyUnlinkDelete
		}
	}
	return ContactCompanyUnlinkNotLinked
}

// PlanContactCompanySetPrimary computes the writes that make the company the explicit
// primary of the contact: the old primary first (even on a company being deleted), then the
// target. Roles are kept. No write when it already is the explicit primary.
func PlanContactCompanySetPrimary(existing []ContactCompanyLink, companyID string) ([]ContactCompanyWrite, error) {
	var target *ContactCompanyLink
	var oldPrimary *ContactCompanyLink
	for i := range existing {
		l := &existing[i]
		if l.CompanyID == companyID {
			target = l
		}
		if l.IsPrimary {
			oldPrimary = l
		}
	}
	if target != nil && target.CompanyDeleting {
		return nil, ErrCompanyNotFound
	}
	if target == nil {
		return nil, ErrContactNotLinked
	}
	if target.IsPrimary {
		return nil, nil
	}
	var writes []ContactCompanyWrite
	if oldPrimary != nil {
		writes = append(writes, ContactCompanyWrite{Kind: ContactCompanyWriteUpdate, CompanyID: oldPrimary.CompanyID, Role: oldPrimary.Role})
	}
	writes = append(writes, ContactCompanyWrite{Kind: ContactCompanyWriteUpdate, CompanyID: companyID, IsPrimary: true, Role: target.Role})
	return writes, nil
}

// mergeContactCompanyInputs keeps the first entry for each company, in request order. Two
// entries for the same company merge when they ask the same thing and are refused
// otherwise. At most one entry may ask to be the primary.
func mergeContactCompanyInputs(inputs []ContactCompanyLinkInput) ([]ContactCompanyLinkInput, error) {
	seen := make(map[string]ContactCompanyLinkInput, len(inputs))
	entries := make([]ContactCompanyLinkInput, 0, len(inputs))
	primaries := 0
	for _, in := range inputs {
		if in.CompanyID == "" {
			return nil, ErrCompanyNotFound
		}
		if prev, ok := seen[in.CompanyID]; ok {
			if !sameContactCompanyInput(prev, in) {
				return nil, ErrDuplicateCompany
			}
			continue
		}
		seen[in.CompanyID] = in
		entries = append(entries, in)
		if in.SetPrimary != nil && *in.SetPrimary {
			primaries++
		}
	}
	if primaries > 1 {
		return nil, ErrMultiplePrimaryCompanies
	}
	return entries, nil
}

func sameContactCompanyInput(a, b ContactCompanyLinkInput) bool {
	if (a.SetPrimary == nil) != (b.SetPrimary == nil) {
		return false
	}
	if a.SetPrimary != nil && *a.SetPrimary != *b.SetPrimary {
		return false
	}
	if (a.Role == nil) != (b.Role == nil) {
		return false
	}
	if a.Role == nil {
		return true
	}
	// null and a value that is empty once trimmed both clear the role.
	return equalRole(finalRole(a.Role, nil, false), finalRole(b.Role, nil, false))
}

// finalExplicitPrimary returns the company that holds the explicit flag once the request
// is applied, or an empty string for none.
func finalExplicitPrimary(entries []ContactCompanyLinkInput, stored map[string]ContactCompanyLink, oldPrimary string, visibleBefore int) string {
	for _, e := range entries {
		if e.SetPrimary != nil && *e.SetPrimary {
			return e.CompanyID
		}
	}
	if visibleBefore == 0 {
		for _, e := range entries {
			if e.SetPrimary == nil {
				return e.CompanyID
			}
		}
		return ""
	}
	// An explicit primary on a company being deleted stays as it is: it is not the effective
	// primary, and the deletion removes it.
	if oldPrimary == "" {
		return ""
	}
	for _, e := range entries {
		if e.CompanyID == oldPrimary && e.SetPrimary != nil && !*e.SetPrimary {
			return ""
		}
	}
	return oldPrimary
}

// finalRole applies a role input to the stored role of a link (linked) or of a new link.
func finalRole(in *NullableString, stored *string, linked bool) *string {
	if in == nil {
		if linked {
			return stored
		}
		return nil
	}
	if in.IsNull {
		return nil
	}
	v := strings.TrimSpace(in.String)
	if v == "" {
		return nil
	}
	return &v
}

func equalRole(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
