package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func sampleCompany() *domain.Company {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	return &domain.Company{
		ID:            "c1",
		ExternalID:    &domain.NullableString{String: "crm-acme"},
		Name:          "Acme",
		Domains:       []string{"acme.fr", "acme.com"},
		PrimaryDomain: "acme.fr",
		City:          &domain.NullableString{String: "Lyon"},
		Country:       &domain.NullableString{IsNull: true},
		EmployeeCount: &domain.NullableFloat64{Float64: 120},
		CustomString1: &domain.NullableString{String: "Retail"},
		CustomNumber2: &domain.NullableFloat64{Float64: 3},
		CustomJSON1:   &domain.NullableJSON{Data: map[string]any{"tier": "gold"}},
		Stats:         &domain.CompanyStats{ContactCount: 2, PrimaryContactCount: 1},
		CreatedAt:     at,
		UpdatedAt:     at,
	}
}

func TestCompanyTools_Definitions(t *testing.T) {
	contactsReadPair := []Pair{{Resource: "contacts", Verb: "read"}}
	contactsWritePair := []Pair{{Resource: "contacts", Verb: "write"}}
	assertReadTool(t, catalogueTool(t, "list_companies"), "list_companies", contactsReadPair, []string{"workspace_id"})
	assertReadTool(t, catalogueTool(t, "get_company"), "get_company", contactsReadPair, []string{"workspace_id"})
	hints := writeHints{destructive: false, openWorld: false, idempotent: true}
	// A call that gives only a name creates a new company each time.
	upsertHints := writeHints{destructive: false, openWorld: false, idempotent: false}
	assertWriteTool(t, catalogueTool(t, "upsert_company"), "upsert_company", ClassWrite, upsertHints, contactsWritePair, "companies.upsert", []string{"workspace_id"})
	assertWriteTool(t, catalogueTool(t, "link_contact_to_company"), "link_contact_to_company", ClassWrite, hints, contactsWritePair, "companies.link", []string{"workspace_id"})
	assertWriteTool(t, catalogueTool(t, "unlink_contact_from_company"), "unlink_contact_from_company", ClassWrite, hints, contactsWritePair, "companies.unlink", []string{"workspace_id"})
	role := catalogueTool(t, "link_contact_to_company").InputSchema["properties"].(map[string]any)["role"].(map[string]any)
	assert.Contains(t, role["description"], fmt.Sprintf("at most %d characters", domain.MaxContactCompanyRoleLength), "the role limit is the column's")
	assert.Equal(t, []string{"company_id", "contact_id", "domain", "email", "external_id", "workspace_id"},
		sortedKeys(catalogueTool(t, "unlink_contact_from_company").InputSchema["properties"].(map[string]any)))
	// The server takes a whole number of employees: the schema says so, a client never sends 1.5.
	upsertProps := catalogueTool(t, "upsert_company").InputSchema["properties"].(map[string]any)
	assert.Equal(t, "integer", upsertProps["employee_count"].(map[string]any)["type"])
	assert.Equal(t, "number", upsertProps["annual_revenue"].(map[string]any)["type"])
}

func TestListCompanies_ProjectsAndPages(t *testing.T) {
	inner := domain.EncodeCompanyCursor(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), "c1")
	f := newFixture(t)
	f.reachable(contactsRead())
	f.companies.EXPECT().ListCompanies(gomock.Any(), testWorkspaceID, domain.CompanyListQuery{Search: "ac", Limit: 2, WithStats: true}).
		Return(&domain.CompanyListResponse{Companies: []*domain.Company{sampleCompany(), nil}, NextCursor: inner}, nil)

	result := f.callTool("list_companies", map[string]any{"workspace_id": testWorkspaceID, "search": "ac", "limit": 2})
	require.False(t, result.IsError, string(result.StructuredContent))
	var out struct {
		Workspace  WorkspaceRef     `json:"workspace"`
		Companies  []map[string]any `json:"companies"`
		NextCursor string           `json:"next_cursor"`
	}
	result.decode(t, &out)
	require.Len(t, out.Companies, 1)
	company, err := json.Marshal(out.Companies[0])
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"id":"c1","external_id":"crm-acme","name":"Acme","domains":["acme.fr","acme.com"],"primary_domain":"acme.fr",
		"employee_count":120,"city":"Lyon",
		"custom_fields":{"custom_string_1":"Retail","custom_number_2":3,"custom_json_1":{"tier":"gold"}},
		"stats":{"contact_count":2,"primary_contact_count":1},
		"created_at":"2026-12-01T09:00:00Z","updated_at":"2026-12-01T09:00:00Z"
	}`, string(company))
	require.NotEmpty(t, out.NextCursor)
	assert.NotEqual(t, inner, out.NextCursor, "the service's cursor is wrapped")

	// The next page carries the service's cursor back.
	f.companies.EXPECT().ListCompanies(gomock.Any(), testWorkspaceID, domain.CompanyListQuery{Search: "ac", Limit: 2, WithStats: true, Cursor: inner}).
		Return(&domain.CompanyListResponse{Companies: []*domain.Company{}}, nil)
	result = f.callTool("list_companies", map[string]any{"workspace_id": testWorkspaceID, "search": "ac", "limit": 2, "cursor": out.NextCursor})
	require.False(t, result.IsError, string(result.StructuredContent))
	assert.JSONEq(t, `{"workspace":{"id":"ws1","name":"Acme"},"companies":[]}`, string(result.StructuredContent))

	// A cursor issued for other filters is refused before the service.
	result = f.callTool("list_companies", map[string]any{"workspace_id": testWorkspaceID, "search": "other", "cursor": out.NextCursor})
	assert.Equal(t, CodeValidation, result.errorOf(t).Code)
}

func TestGetCompany_WithItsContacts(t *testing.T) {
	f := newFixture(t)
	f.reachable(contactsRead())
	role := "CTO"
	first := "Ada"
	f.companies.EXPECT().GetCompany(gomock.Any(), testWorkspaceID, domain.CompanyLookup{Domain: "acme.com"}).Return(sampleCompany(), nil)
	f.companies.EXPECT().ListCompanyContacts(gomock.Any(), testWorkspaceID, domain.CompanyContactsQuery{CompanyID: "c1", Limit: 20}).
		Return(&domain.CompanyContactsResponse{
			Contacts: []domain.CompanyContact{{
				ContactID: testContactID, Email: "ada@acme.com", FirstName: &first, Role: &role, IsPrimary: true,
				CreatedAt: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
			}},
			NextCursor: "after-ada",
		}, nil)

	result := f.callTool("get_company", map[string]any{"workspace_id": testWorkspaceID, "domain": "acme.com"})
	require.False(t, result.IsError, string(result.StructuredContent))
	var out struct {
		Company            map[string]any   `json:"company"`
		Contacts           []map[string]any `json:"contacts"`
		ContactsNextCursor string           `json:"contacts_next_cursor"`
	}
	result.decode(t, &out)
	assert.Equal(t, "c1", out.Company["id"])
	require.Len(t, out.Contacts, 1)
	contact, err := json.Marshal(out.Contacts[0])
	require.NoError(t, err)
	assert.JSONEq(t, `{"contact_id":"`+testContactID+`","email":"ada@acme.com","first_name":"Ada","role":"CTO","is_primary":true,"linked_at":"2026-12-02T10:00:00Z"}`, string(contact))
	require.NotEmpty(t, out.ContactsNextCursor)

	// The cursor pages this company's contacts only.
	f.companies.EXPECT().GetCompany(gomock.Any(), testWorkspaceID, domain.CompanyLookup{ID: "c1"}).Return(sampleCompany(), nil)
	f.companies.EXPECT().ListCompanyContacts(gomock.Any(), testWorkspaceID, domain.CompanyContactsQuery{CompanyID: "c1", Limit: 5, Cursor: "after-ada"}).
		Return(&domain.CompanyContactsResponse{}, nil)
	result = f.callTool("get_company", map[string]any{"workspace_id": testWorkspaceID, "company_id": "c1", "contacts_limit": 5, "contacts_cursor": out.ContactsNextCursor})
	require.False(t, result.IsError, string(result.StructuredContent))

	other := sampleCompany()
	other.ID = "c2"
	f.companies.EXPECT().GetCompany(gomock.Any(), testWorkspaceID, domain.CompanyLookup{ID: "c2"}).Return(other, nil)
	result = f.callTool("get_company", map[string]any{"workspace_id": testWorkspaceID, "company_id": "c2", "contacts_cursor": out.ContactsNextCursor})
	assert.Equal(t, CodeValidation, result.errorOf(t).Code)
}

func TestGetCompany_NeedsExactlyOneIdentifierAndAnswersNotFound(t *testing.T) {
	f := newFixture(t)
	f.reachable(contactsRead())
	for _, args := range []map[string]any{
		{"workspace_id": testWorkspaceID},
		{"workspace_id": testWorkspaceID, "company_id": "c1", "domain": "acme.com"},
	} {
		assert.Equal(t, CodeValidation, f.callTool("get_company", args).errorOf(t).Code)
	}
	f.companies.EXPECT().GetCompany(gomock.Any(), testWorkspaceID, domain.CompanyLookup{ExternalID: "nope"}).Return(nil, domain.ErrCompanyNotFound)
	toolErr := f.callTool("get_company", map[string]any{"workspace_id": testWorkspaceID, "external_id": "nope"}).errorOf(t)
	assert.Equal(t, CodeNotFound, toolErr.Code)
	assert.Equal(t, "company not found", toolErr.Message)
}

func TestUpsertCompany_WritesGivenAndClearedFields(t *testing.T) {
	f := newFixture(t)
	f.reachable(contactsWrite())
	audit := f.captureAudit()
	f.companies.EXPECT().UpsertCompany(gomock.Any(), testWorkspaceID, gomock.Any(), domain.UpsertCompanyOptions{}).
		DoAndReturn(func(_ context.Context, _ string, company *domain.Company, _ domain.UpsertCompanyOptions) (*domain.Company, bool, error) {
			assert.Equal(t, "Acme", company.Name)
			assert.Equal(t, []string{"acme.com"}, company.Domains)
			require.NotNil(t, company.City)
			assert.True(t, company.City.IsNull, "a cleared field is written as null")
			assert.Nil(t, company.Country, "a field left out is kept")
			require.NotNil(t, company.CustomNumber1)
			assert.Equal(t, 42.0, company.CustomNumber1.Float64)
			return sampleCompany(), true, nil
		})

	result := f.callTool("upsert_company", map[string]any{
		"workspace_id": testWorkspaceID, "name": "Acme", "domains": []string{"acme.com"}, "custom_number_1": 42, "clear_fields": []string{"city"},
	})
	require.False(t, result.IsError, string(result.StructuredContent))
	var out struct {
		Action  string         `json:"action"`
		Company map[string]any `json:"company"`
	}
	result.decode(t, &out)
	assert.Equal(t, "create", out.Action)
	assert.Equal(t, "c1", out.Company["id"])

	row := audit.last(t)
	assert.Equal(t, "companies.upsert", row.Action)
	assert.Equal(t, domain.AuditCategoryContacts, row.Category)
	assert.Equal(t, domain.AuditTargetCompany, row.TargetType)
	assert.Equal(t, "c1", row.TargetID)
	assert.Equal(t, "Acme", row.TargetName)
	assert.Equal(t, "create", row.Metadata["action"])
	assert.Equal(t, http.StatusOK, row.StatusCode)
}

func TestUpsertCompany_TakesAnyJSONInTheCustomJSONFields(t *testing.T) {
	f := newFixture(t)
	f.reachable(contactsWrite())
	f.captureAudit()
	f.companies.EXPECT().UpsertCompany(gomock.Any(), testWorkspaceID, gomock.Any(), domain.UpsertCompanyOptions{}).
		DoAndReturn(func(_ context.Context, _ string, company *domain.Company, _ domain.UpsertCompanyOptions) (*domain.Company, bool, error) {
			require.NotNil(t, company.CustomJSON1)
			assert.Equal(t, []any{"enterprise", "emea"}, company.CustomJSON1.Data)
			require.NotNil(t, company.CustomJSON2)
			assert.Equal(t, "tier-1", company.CustomJSON2.Data)
			return sampleCompany(), false, nil
		})
	result := f.callTool("upsert_company", map[string]any{
		"workspace_id": testWorkspaceID, "id": "c1", "custom_json_1": []string{"enterprise", "emea"}, "custom_json_2": "tier-1",
	})
	require.False(t, result.IsError, string(result.StructuredContent))
}

func TestUpsertCompany_RefusesBeforeTheService(t *testing.T) {
	f := newFixture(t)
	f.reachable(contactsWrite())
	f.captureAudit()
	for _, args := range []map[string]any{
		{"workspace_id": testWorkspaceID, "name": "Acme", "city": "Lyon", "clear_fields": []string{"city"}},
		{"workspace_id": testWorkspaceID, "name": "Acme", "custom_datetime_1": "yesterday"},
	} {
		assert.Equal(t, CodeValidation, f.callTool("upsert_company", args).errorOf(t).Code, args)
	}
}

func TestUpsertCompany_MapsTheCompanyErrors(t *testing.T) {
	cases := []struct {
		err  error
		code string
	}{
		{&domain.ErrCompanyDomainTaken{Domain: "acme.com"}, CodeConflict},
		{domain.ErrCompanyIdentityConflict, CodeConflict},
		{domain.ErrCompanyConflict, CodeConflict},
		{domain.ErrFreeMailCompanyDomain, CodeValidation},
		{domain.ErrCompanyNameRequired, CodeValidation},
		{domain.ErrPrimaryDomainNotOwned, CodeValidation},
		{domain.ErrCompanyNotFound, CodeNotFound},
	}
	for _, c := range cases {
		t.Run(c.err.Error(), func(t *testing.T) {
			f := newFixture(t)
			f.reachable(contactsWrite())
			f.captureAudit()
			f.companies.EXPECT().UpsertCompany(gomock.Any(), testWorkspaceID, gomock.Any(), domain.UpsertCompanyOptions{}).Return(nil, false, c.err)
			assert.Equal(t, c.code, f.callTool("upsert_company", map[string]any{"workspace_id": testWorkspaceID, "name": "Acme"}).errorOf(t).Code)
		})
	}
}

func TestLinkContactToCompany(t *testing.T) {
	t.Run("links one contact, with its role, and names it in the audit row", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		audit := f.captureAudit()
		f.companies.EXPECT().LinkContacts(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, request domain.CompanyLinkRequest) ([]domain.CompanyLinkResult, error) {
				assert.Equal(t, testWorkspaceID, request.WorkspaceID)
				assert.Equal(t, domain.CompanyRef{Domain: "acme.com"}, request.Company)
				assert.Equal(t, []domain.CompanyLinkContact{{Email: "ada@acme.com"}}, request.Contacts)
				require.NotNil(t, request.Role)
				assert.Equal(t, domain.NullableString{String: "CTO"}, *request.Role)
				require.NotNil(t, request.SetPrimary)
				assert.True(t, *request.SetPrimary)
				assert.Empty(t, request.Source, "the service sets the source from the MCP caller")
				return []domain.CompanyLinkResult{{ContactID: testContactID, Email: "ada@acme.com", Status: domain.CompanyLinkResultLinked}}, nil
			})

		result := f.callTool("link_contact_to_company", map[string]any{
			"workspace_id": testWorkspaceID, "domain": "acme.com", "email": "Ada@Acme.com", "role": " CTO ", "set_primary": true,
		})
		require.False(t, result.IsError, string(result.StructuredContent))
		assert.JSONEq(t, `{"workspace":{"id":"ws1","name":"Acme"},"company":{"domain":"acme.com"},"contact_id":"`+testContactID+`","email":"ada@acme.com","status":"linked"}`,
			string(result.StructuredContent))

		row := audit.last(t)
		assert.Equal(t, "companies.link", row.Action)
		assert.Equal(t, domain.AuditTargetContact, row.TargetType)
		assert.Equal(t, "ada@acme.com", row.TargetID)
		assert.Equal(t, testContactID, row.Metadata[domain.AuditContactIDKey])
		assert.Equal(t, map[string]string{"domain": "acme.com"}, row.Metadata["company"])
		assert.Equal(t, "linked", row.Metadata["status"])
	})

	t.Run("an empty role clears it, and a role left out is kept", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		f.captureAudit()
		gomock.InOrder(
			f.companies.EXPECT().LinkContacts(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, request domain.CompanyLinkRequest) ([]domain.CompanyLinkResult, error) {
					require.NotNil(t, request.Role)
					assert.True(t, request.Role.IsNull)
					return []domain.CompanyLinkResult{{ContactID: testContactID, Status: domain.CompanyLinkResultUpdated}}, nil
				}),
			f.companies.EXPECT().LinkContacts(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, request domain.CompanyLinkRequest) ([]domain.CompanyLinkResult, error) {
					assert.Nil(t, request.Role)
					assert.Nil(t, request.SetPrimary)
					return []domain.CompanyLinkResult{{ContactID: testContactID, Status: domain.CompanyLinkResultUnchanged}}, nil
				}),
		)
		assert.False(t, f.callTool("link_contact_to_company", map[string]any{"workspace_id": testWorkspaceID, "company_id": "c1", "contact_id": testContactID, "role": ""}).IsError)
		assert.False(t, f.callTool("link_contact_to_company", map[string]any{"workspace_id": testWorkspaceID, "company_id": "c1", "contact_id": testContactID}).IsError)
	})

	t.Run("a contact's result becomes the call's error", func(t *testing.T) {
		// The messages are the ones the service writes for each status.
		cases := []struct {
			status  domain.CompanyLinkResultStatus
			message string
			code    string
			want    string
		}{
			{domain.CompanyLinkResultContactNotFound, "", CodeNotFound, "contact not found"},
			{domain.CompanyLinkResultContactIdentityConflict, "contact_id and email designate different contacts", CodeConflict, "contact_id and email designate different contacts"},
			{domain.CompanyLinkResultTooManyCompanies, domain.ErrTooManyCompanies.Error(), CodeValidation, domain.ErrTooManyCompanies.Error()},
			{domain.CompanyLinkResultError, domain.ErrCompanyNotFound.Error(), CodeNotFound, "company not found"},
			{domain.CompanyLinkResultError, domain.ErrCompanyAliasConflict.Error(), CodeConflict, domain.ErrCompanyAliasConflict.Error()},
			{domain.CompanyLinkResultError, domain.ErrContactLinkRetryable.Error(), CodeConflict, domain.ErrContactLinkRetryable.Error()},
			{domain.CompanyLinkResultError, "failed to lock the contact: boom", CodeInternal, "internal error"},
		}
		for _, c := range cases {
			f := newFixture(t)
			f.reachable(contactsWrite())
			f.captureAudit()
			f.companies.EXPECT().LinkContacts(gomock.Any(), gomock.Any()).
				Return([]domain.CompanyLinkResult{{Email: "ada@acme.com", Status: c.status, Error: c.message}}, nil)
			result := f.callTool("link_contact_to_company", map[string]any{"workspace_id": testWorkspaceID, "company_id": "c1", "email": "ada@acme.com"})
			got := result.errorOf(t)
			assert.Equal(t, c.code, got.Code, "%s %s", c.status, c.message)
			assert.Equal(t, c.want, got.Message, "%s %s", c.status, c.message)
		}
	})

	t.Run("unlinking a contact that is not linked is not found", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		f.captureAudit()
		f.companies.EXPECT().UnlinkContacts(gomock.Any(), gomock.Any()).
			Return([]domain.CompanyLinkResult{{Email: "ada@acme.com", Status: domain.CompanyLinkResultError, Error: domain.ErrContactNotLinked.Error()}}, nil)
		result := f.callTool("unlink_contact_from_company", map[string]any{"workspace_id": testWorkspaceID, "company_id": "c1", "email": "ada@acme.com"})
		assert.Equal(t, CodeNotFound, result.errorOf(t).Code)
	})

	t.Run("refuses a call without one company and one contact", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		f.captureAudit()
		for _, args := range []map[string]any{
			{"workspace_id": testWorkspaceID, "email": "ada@acme.com"},
			{"workspace_id": testWorkspaceID, "company_id": "c1", "domain": "acme.com", "email": "ada@acme.com"},
			{"workspace_id": testWorkspaceID, "company_id": "c1"},
			{"workspace_id": testWorkspaceID, "company_id": "c1", "contact_id": "not-an-id"},
		} {
			assert.Equal(t, CodeValidation, f.callTool("link_contact_to_company", args).errorOf(t).Code, args)
		}
	})

	t.Run("an unknown company is not found", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(contactsWrite())
		f.captureAudit()
		f.companies.EXPECT().LinkContacts(gomock.Any(), gomock.Any()).Return(nil, domain.ErrCompanyNotFound)
		result := f.callTool("link_contact_to_company", map[string]any{"workspace_id": testWorkspaceID, "external_id": "nope", "email": "ada@acme.com"})
		assert.Equal(t, CodeNotFound, result.errorOf(t).Code)
	})
}

func TestUnlinkContactFromCompany(t *testing.T) {
	f := newFixture(t)
	f.reachable(contactsWrite())
	audit := f.captureAudit()
	f.companies.EXPECT().UnlinkContacts(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, request domain.CompanyLinkRequest) ([]domain.CompanyLinkResult, error) {
			assert.Equal(t, domain.CompanyRef{ID: "c1"}, request.Company)
			assert.Equal(t, []domain.CompanyLinkContact{{ContactID: testContactID}}, request.Contacts)
			assert.Nil(t, request.Role)
			assert.Nil(t, request.SetPrimary)
			return []domain.CompanyLinkResult{{ContactID: testContactID, Email: "ada@acme.com", Status: domain.CompanyLinkResultNotLinked}}, nil
		})

	result := f.callTool("unlink_contact_from_company", map[string]any{"workspace_id": testWorkspaceID, "company_id": "c1", "contact_id": testContactID})
	require.False(t, result.IsError, string(result.StructuredContent))
	var out companyLinkOutput
	result.decode(t, &out)
	assert.Equal(t, "not_linked", out.Status)

	row := audit.last(t)
	assert.Equal(t, "companies.unlink", row.Action)
	assert.Equal(t, "ada@acme.com", row.TargetID, "the address the contact holds, as a snapshot")
	assert.Equal(t, testContactID, row.Metadata[domain.AuditContactIDKey])
}

func TestCompanyRefArguments_NameWhatIsRefused(t *testing.T) {
	f := newFixture(t)
	f.reachable(contactsRead())
	f.captureAudit()
	got := f.callTool("get_company", map[string]any{"workspace_id": testWorkspaceID, "domain": "gmail.com"}).errorOf(t)
	assert.Equal(t, CodeValidation, got.Code)
	assert.Contains(t, got.Message, domain.ErrFreeMailCompanyDomain.Error(), "the one domain given is a webmail")
	got = f.callTool("get_company", map[string]any{"workspace_id": testWorkspaceID, "domain": "acme.com", "company_id": "c1"}).errorOf(t)
	assert.Equal(t, "give exactly one of company_id, external_id or domain", got.Message)
}
