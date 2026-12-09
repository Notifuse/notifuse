package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func roleValue(s string) *NullableString { return &NullableString{String: s} }

func roleNull() *NullableString { return &NullableString{IsNull: true} }

var linkTime = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func existingLink(companyID string, primary bool, role *string, minute int) ContactCompanyLink {
	return ContactCompanyLink{
		CompanyID: companyID,
		IsPrimary: primary,
		Role:      role,
		CreatedAt: linkTime.Add(time.Duration(minute) * time.Minute),
	}
}

func visibleLinks(n int) []ContactCompanyLink {
	links := make([]ContactCompanyLink, n)
	for i := range links {
		links[i] = existingLink(companyIDAt(i), false, nil, i)
	}
	return links
}

func companyIDAt(i int) string {
	return "c" + string(rune('a'+i/26)) + string(rune('a'+i%26))
}

func TestLinkFinalStateCases(t *testing.T) {
	tests := []struct {
		name     string
		existing []ContactCompanyLink
		inputs   []ContactCompanyLinkInput
		want     []ContactCompanyWrite
		wantErr  error
	}{
		{
			name:     "relinking an existing company at the cap succeeds",
			existing: visibleLinks(MaxCompaniesPerContact),
			inputs:   []ContactCompanyLinkInput{{CompanyID: companyIDAt(3), Role: roleValue("CTO")}},
			want:     []ContactCompanyWrite{{Kind: ContactCompanyWriteUpdate, CompanyID: companyIDAt(3), Role: strPtr("CTO")}},
		},
		{
			name:     "a new link beyond the cap is refused",
			existing: visibleLinks(MaxCompaniesPerContact),
			inputs:   []ContactCompanyLinkInput{{CompanyID: "new"}},
			wantErr:  ErrTooManyCompanies,
		},
		{
			name: "links to a company being deleted do not count in the cap",
			existing: append(visibleLinks(MaxCompaniesPerContact-1), ContactCompanyLink{
				CompanyID: "gone", CreatedAt: linkTime, CompanyDeleting: true,
			}),
			inputs: []ContactCompanyLinkInput{{CompanyID: "new"}},
			want:   []ContactCompanyWrite{{Kind: ContactCompanyWriteInsert, CompanyID: "new"}},
		},
		{
			name:     "two identical entries for the same company merge",
			existing: []ContactCompanyLink{existingLink("a", true, nil, 0)},
			inputs: []ContactCompanyLinkInput{
				{CompanyID: "b", Role: roleValue("Buyer")},
				{CompanyID: "b", Role: roleValue("Buyer")},
			},
			want: []ContactCompanyWrite{{Kind: ContactCompanyWriteInsert, CompanyID: "b", Role: strPtr("Buyer")}},
		},
		{
			name: "two entries for the same company with different roles are refused",
			inputs: []ContactCompanyLinkInput{
				{CompanyID: "b", Role: roleValue("Buyer")},
				{CompanyID: "b", Role: roleValue("CTO")},
			},
			wantErr: ErrDuplicateCompany,
		},
		{
			name: "two entries for the same company with different set_primary are refused",
			inputs: []ContactCompanyLinkInput{
				{CompanyID: "b", SetPrimary: boolPtr(true)},
				{CompanyID: "b"},
			},
			wantErr: ErrDuplicateCompany,
		},
		{
			name: "two companies marked primary are refused",
			inputs: []ContactCompanyLinkInput{
				{CompanyID: "a", SetPrimary: boolPtr(true)},
				{CompanyID: "b", SetPrimary: boolPtr(true)},
			},
			wantErr: ErrMultiplePrimaryCompanies,
		},
		{
			name: "a contact without links gets the entry marked primary, even second",
			inputs: []ContactCompanyLinkInput{
				{CompanyID: "a"},
				{CompanyID: "b", SetPrimary: boolPtr(true)},
			},
			want: []ContactCompanyWrite{
				{Kind: ContactCompanyWriteInsert, CompanyID: "a"},
				{Kind: ContactCompanyWriteInsert, CompanyID: "b", IsPrimary: true},
			},
		},
		{
			name: "a contact without links gets its first entry as primary",
			inputs: []ContactCompanyLinkInput{
				{CompanyID: "a"},
				{CompanyID: "b"},
			},
			want: []ContactCompanyWrite{
				{Kind: ContactCompanyWriteInsert, CompanyID: "a", IsPrimary: true},
				{Kind: ContactCompanyWriteInsert, CompanyID: "b"},
			},
		},
		{
			name: "a first entry with set_primary false gives way to the next one",
			inputs: []ContactCompanyLinkInput{
				{CompanyID: "a", SetPrimary: boolPtr(false)},
				{CompanyID: "b"},
			},
			want: []ContactCompanyWrite{
				{Kind: ContactCompanyWriteInsert, CompanyID: "a"},
				{Kind: ContactCompanyWriteInsert, CompanyID: "b", IsPrimary: true},
			},
		},
		{
			name: "every entry with set_primary false leaves no explicit primary",
			inputs: []ContactCompanyLinkInput{
				{CompanyID: "a", SetPrimary: boolPtr(false)},
			},
			want: []ContactCompanyWrite{{Kind: ContactCompanyWriteInsert, CompanyID: "a"}},
		},
		{
			name:     "set_primary false on the explicit primary clears it",
			existing: []ContactCompanyLink{existingLink("a", true, nil, 0), existingLink("b", false, nil, 1)},
			inputs:   []ContactCompanyLinkInput{{CompanyID: "a", SetPrimary: boolPtr(false)}},
			want:     []ContactCompanyWrite{{Kind: ContactCompanyWriteUpdate, CompanyID: "a"}},
		},
		{
			name:     "set_primary false on another link keeps the explicit primary",
			existing: []ContactCompanyLink{existingLink("a", true, nil, 0), existingLink("b", false, nil, 1)},
			inputs:   []ContactCompanyLinkInput{{CompanyID: "b", SetPrimary: boolPtr(false)}},
			want:     nil,
		},
		{
			name:     "a new primary demotes the old one first",
			existing: []ContactCompanyLink{existingLink("a", true, strPtr("CTO"), 0)},
			inputs:   []ContactCompanyLinkInput{{CompanyID: "b", SetPrimary: boolPtr(true)}},
			want: []ContactCompanyWrite{
				{Kind: ContactCompanyWriteUpdate, CompanyID: "a", Role: strPtr("CTO")},
				{Kind: ContactCompanyWriteInsert, CompanyID: "b", IsPrimary: true},
			},
		},
		{
			name:     "the demoted primary carries its final role in the same write",
			existing: []ContactCompanyLink{existingLink("a", true, strPtr("CTO"), 0)},
			inputs: []ContactCompanyLinkInput{
				{CompanyID: "b", SetPrimary: boolPtr(true)},
				{CompanyID: "a", Role: roleValue("Advisor")},
			},
			want: []ContactCompanyWrite{
				{Kind: ContactCompanyWriteUpdate, CompanyID: "a", Role: strPtr("Advisor")},
				{Kind: ContactCompanyWriteInsert, CompanyID: "b", IsPrimary: true},
			},
		},
		{
			name: "an explicit primary on a company being deleted is left as it is when no entry asks for a primary",
			existing: []ContactCompanyLink{
				{CompanyID: "gone", IsPrimary: true, CreatedAt: linkTime, CompanyDeleting: true},
				existingLink("a", false, nil, 1),
			},
			inputs: []ContactCompanyLinkInput{{CompanyID: "b"}},
			want: []ContactCompanyWrite{
				{Kind: ContactCompanyWriteInsert, CompanyID: "b"},
			},
		},
		{
			name: "relinking a visible company with an explicit primary on a company being deleted writes nothing",
			existing: []ContactCompanyLink{
				{CompanyID: "gone", IsPrimary: true, CreatedAt: linkTime, CompanyDeleting: true},
				existingLink("a", false, nil, 1),
			},
			inputs: []ContactCompanyLinkInput{{CompanyID: "a"}},
			want:   nil,
		},
		{
			name: "a new explicit primary demotes the old one on a company being deleted first",
			existing: []ContactCompanyLink{
				{CompanyID: "gone", IsPrimary: true, CreatedAt: linkTime, CompanyDeleting: true},
				existingLink("a", false, nil, 1),
			},
			inputs: []ContactCompanyLinkInput{{CompanyID: "b", SetPrimary: boolPtr(true)}},
			want: []ContactCompanyWrite{
				{Kind: ContactCompanyWriteUpdate, CompanyID: "gone"},
				{Kind: ContactCompanyWriteInsert, CompanyID: "b", IsPrimary: true},
			},
		},
		{
			name: "a contact whose only link is to a company being deleted counts as without links",
			existing: []ContactCompanyLink{
				{CompanyID: "gone", IsPrimary: true, CreatedAt: linkTime, CompanyDeleting: true},
			},
			inputs: []ContactCompanyLinkInput{{CompanyID: "b"}},
			want: []ContactCompanyWrite{
				{Kind: ContactCompanyWriteUpdate, CompanyID: "gone"},
				{Kind: ContactCompanyWriteInsert, CompanyID: "b", IsPrimary: true},
			},
		},
		{
			name:     "an unchanged link writes nothing",
			existing: []ContactCompanyLink{existingLink("a", true, strPtr("CTO"), 0)},
			inputs:   []ContactCompanyLinkInput{{CompanyID: "a", Role: roleValue(" CTO ")}},
			want:     nil,
		},
		{
			name:     "an entry for a company being deleted is refused",
			existing: []ContactCompanyLink{{CompanyID: "gone", CreatedAt: linkTime, CompanyDeleting: true}},
			inputs:   []ContactCompanyLinkInput{{CompanyID: "gone"}},
			wantErr:  ErrCompanyNotFound,
		},
		{
			name:    "an entry without a company is refused",
			inputs:  []ContactCompanyLinkInput{{CompanyID: ""}},
			wantErr: ErrCompanyNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := PlanContactCompanyLinks(tt.existing, tt.inputs)
			if tt.wantErr != nil {
				require.Error(t, err)
				assert.True(t, errors.Is(err, tt.wantErr), "got %v", err)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Every combination of role (absent, null, value, empty) × set_primary (absent, true, false)
// × link existing or not, on a contact whose explicit primary is another company "p".
func TestLinkFinalStateRoleAndPrimaryCombinations(t *testing.T) {
	type roleCase struct {
		name  string
		input *NullableString
		// final role of a new link, and of an existing link whose role was "Old"
		newRole      *string
		existingRole *string
	}
	roles := []roleCase{
		{name: "absent", input: nil, newRole: nil, existingRole: strPtr("Old")},
		{name: "null", input: roleNull(), newRole: nil, existingRole: nil},
		{name: "value", input: roleValue(" New "), newRole: strPtr("New"), existingRole: strPtr("New")},
		{name: "empty", input: roleValue("  "), newRole: nil, existingRole: nil},
	}
	primaries := []struct {
		name  string
		input *bool
	}{
		{name: "absent", input: nil},
		{name: "true", input: boolPtr(true)},
		{name: "false", input: boolPtr(false)},
	}

	for _, r := range roles {
		for _, p := range primaries {
			for _, linked := range []bool{false, true} {
				name := "role " + r.name + ", set_primary " + p.name
				if linked {
					name += ", existing link"
				} else {
					name += ", new link"
				}
				t.Run(name, func(t *testing.T) {
					existing := []ContactCompanyLink{existingLink("p", true, nil, 0)}
					if linked {
						existing = append(existing, existingLink("x", false, strPtr("Old"), 1))
					}
					got, err := PlanContactCompanyLinks(existing, []ContactCompanyLinkInput{
						{CompanyID: "x", Role: r.input, SetPrimary: p.input},
					})
					require.NoError(t, err)

					wantRole := r.newRole
					if linked {
						wantRole = r.existingRole
					}
					wantPrimary := p.input != nil && *p.input

					var want []ContactCompanyWrite
					if wantPrimary {
						want = append(want, ContactCompanyWrite{Kind: ContactCompanyWriteUpdate, CompanyID: "p"})
					}
					kind := ContactCompanyWriteInsert
					if linked {
						kind = ContactCompanyWriteUpdate
					}
					changed := !linked || wantPrimary || !equalRole(wantRole, strPtr("Old"))
					if changed {
						want = append(want, ContactCompanyWrite{Kind: kind, CompanyID: "x", IsPrimary: wantPrimary, Role: wantRole})
					}
					assert.Equal(t, want, got)
				})
			}
		}
	}
}

func TestEffectivePrimaryCompany(t *testing.T) {
	tests := []struct {
		name  string
		links []ContactCompanyLink
		want  string
	}{
		{name: "no link", links: nil, want: ""},
		{name: "one link without explicit primary", links: []ContactCompanyLink{existingLink("a", false, nil, 0)}, want: "a"},
		{
			name:  "explicit primary wins over an older link",
			links: []ContactCompanyLink{existingLink("a", false, nil, 0), existingLink("b", true, nil, 5)},
			want:  "b",
		},
		{
			name:  "oldest link without explicit primary",
			links: []ContactCompanyLink{existingLink("b", false, nil, 5), existingLink("a", false, nil, 1)},
			want:  "a",
		},
		{
			name:  "equal created_at is decided by company id",
			links: []ContactCompanyLink{existingLink("b", false, nil, 0), existingLink("a", false, nil, 0)},
			want:  "a",
		},
		{
			name: "an explicit primary on a company being deleted is skipped",
			links: []ContactCompanyLink{
				{CompanyID: "gone", IsPrimary: true, CreatedAt: linkTime, CompanyDeleting: true},
				existingLink("b", false, nil, 3),
			},
			want: "b",
		},
		{
			name:  "only links to a company being deleted",
			links: []ContactCompanyLink{{CompanyID: "gone", CreatedAt: linkTime, CompanyDeleting: true}},
			want:  "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, EffectivePrimaryCompany(tt.links))
		})
	}
}

func TestPlanContactCompanyUnlink(t *testing.T) {
	existing := []ContactCompanyLink{
		existingLink("a", true, nil, 0),
		existingLink("b", false, nil, 1),
		{CompanyID: "gone", CreatedAt: linkTime, CompanyDeleting: true},
	}
	assert.Equal(t, ContactCompanyUnlinkDelete, PlanContactCompanyUnlink(existing, "a"))
	assert.Equal(t, ContactCompanyUnlinkDelete, PlanContactCompanyUnlink(existing, "b"))
	assert.Equal(t, ContactCompanyUnlinkNotLinked, PlanContactCompanyUnlink(existing, "z"))
	assert.Equal(t, ContactCompanyUnlinkNotLinked, PlanContactCompanyUnlink(existing, "gone"))
	assert.Equal(t, ContactCompanyUnlinkNotLinked, PlanContactCompanyUnlink(nil, "a"))
}

func TestPlanContactCompanySetPrimary(t *testing.T) {
	tests := []struct {
		name     string
		existing []ContactCompanyLink
		target   string
		want     []ContactCompanyWrite
		wantErr  error
	}{
		{
			name:     "not linked",
			existing: []ContactCompanyLink{existingLink("a", true, nil, 0)},
			target:   "b",
			wantErr:  ErrContactNotLinked,
		},
		{
			name:     "linked to a company being deleted",
			existing: []ContactCompanyLink{{CompanyID: "gone", CreatedAt: linkTime, CompanyDeleting: true}},
			target:   "gone",
			wantErr:  ErrCompanyNotFound,
		},
		{
			name:     "already the explicit primary",
			existing: []ContactCompanyLink{existingLink("a", true, nil, 0)},
			target:   "a",
			want:     nil,
		},
		{
			name:     "effective but not explicit primary becomes explicit",
			existing: []ContactCompanyLink{existingLink("a", false, strPtr("CTO"), 0)},
			target:   "a",
			want:     []ContactCompanyWrite{{Kind: ContactCompanyWriteUpdate, CompanyID: "a", IsPrimary: true, Role: strPtr("CTO")}},
		},
		{
			name:     "old primary demoted first, keeping roles",
			existing: []ContactCompanyLink{existingLink("a", true, strPtr("CTO"), 0), existingLink("b", false, strPtr("Advisor"), 1)},
			target:   "b",
			want: []ContactCompanyWrite{
				{Kind: ContactCompanyWriteUpdate, CompanyID: "a", Role: strPtr("CTO")},
				{Kind: ContactCompanyWriteUpdate, CompanyID: "b", IsPrimary: true, Role: strPtr("Advisor")},
			},
		},
		{
			name: "old primary on a company being deleted demoted first",
			existing: []ContactCompanyLink{
				{CompanyID: "gone", IsPrimary: true, CreatedAt: linkTime, CompanyDeleting: true},
				existingLink("b", false, nil, 1),
			},
			target: "b",
			want: []ContactCompanyWrite{
				{Kind: ContactCompanyWriteUpdate, CompanyID: "gone"},
				{Kind: ContactCompanyWriteUpdate, CompanyID: "b", IsPrimary: true},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := PlanContactCompanySetPrimary(tt.existing, tt.target)
			if tt.wantErr != nil {
				assert.True(t, errors.Is(err, tt.wantErr), "got %v", err)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
