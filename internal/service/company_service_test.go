package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

type companyServiceMocks struct {
	companies *mocks.MockCompanyRepository
	links     *mocks.MockContactCompanyRepository
	auth      *mocks.MockAuthService
}

func newCompanyServiceForTest(t *testing.T, user *domain.User, perms domain.ResourcePermissions) (*CompanyService, companyServiceMocks) {
	ctrl := gomock.NewController(t)
	m := companyServiceMocks{
		companies: mocks.NewMockCompanyRepository(ctrl),
		links:     mocks.NewMockContactCompanyRepository(ctrl),
		auth:      mocks.NewMockAuthService(ctrl),
	}
	uw := &domain.UserWorkspace{UserID: "u", WorkspaceID: "ws", Role: "member",
		Permissions: domain.UserPermissions{domain.PermissionResourceContacts: perms}}
	m.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").Return(context.Background(), user, uw, nil).AnyTimes()
	return NewCompanyService(m.companies, m.links, m.auth, pkgmocks.NewMockLogger(ctrl)), m
}

var (
	companyAPIKey   = &domain.User{ID: "k", Type: domain.UserTypeAPIKey}
	companyPerson   = &domain.User{ID: "p", Type: domain.UserTypeUser}
	readWrite       = domain.ResourcePermissions{Read: true, Write: true}
	readOnly        = domain.ResourcePermissions{Read: true}
	noContactAccess = domain.ResourcePermissions{}
)

func assertPermissionError(t *testing.T, err error, perm domain.PermissionType) {
	t.Helper()
	var permErr *domain.PermissionError
	require.ErrorAs(t, err, &permErr)
	assert.Equal(t, domain.PermissionResourceContacts, permErr.Resource)
	assert.Equal(t, perm, permErr.Permission)
}

func TestCompanyServicePermissions(t *testing.T) {
	ctx := context.Background()
	link := domain.CompanyLinkRequest{WorkspaceID: "ws", Company: domain.CompanyRef{ID: "co"}, Contacts: []domain.CompanyLinkContact{{Email: "a@b.io"}}}
	reads := map[string]func(*CompanyService) error{
		"list": func(s *CompanyService) error {
			_, err := s.ListCompanies(ctx, "ws", domain.CompanyListQuery{})
			return err
		},
		"get": func(s *CompanyService) error {
			_, err := s.GetCompany(ctx, "ws", domain.CompanyLookup{ID: "co"})
			return err
		},
		"contacts": func(s *CompanyService) error {
			_, err := s.ListCompanyContacts(ctx, "ws", domain.CompanyContactsQuery{CompanyID: "co"})
			return err
		},
	}
	writes := map[string]func(*CompanyService) error{
		"upsert": func(s *CompanyService) error {
			_, _, err := s.UpsertCompany(ctx, "ws", &domain.Company{Name: "A"}, domain.UpsertCompanyOptions{})
			return err
		},
		"delete": func(s *CompanyService) error { return s.DeleteCompany(ctx, "ws", "co") },
		"import": func(s *CompanyService) error {
			_, err := s.ImportCompanies(ctx, "ws", []json.RawMessage{json.RawMessage(`{"name":"A"}`)})
			return err
		},
		"link":   func(s *CompanyService) error { _, err := s.LinkContacts(ctx, link); return err },
		"unlink": func(s *CompanyService) error { _, err := s.UnlinkContacts(ctx, link); return err },
		"setPrimary": func(s *CompanyService) error {
			_, err := s.SetPrimaryCompany(ctx, domain.SetPrimaryCompanyRequest{WorkspaceID: "ws", CompanyID: "co", Email: "a@b.io"})
			return err
		},
	}
	for name, call := range reads {
		t.Run(name+" needs contacts:read", func(t *testing.T) {
			s, _ := newCompanyServiceForTest(t, companyPerson, noContactAccess)
			assertPermissionError(t, call(s), domain.PermissionTypeRead)
		})
	}
	for name, call := range writes {
		t.Run(name+" needs contacts:write", func(t *testing.T) {
			s, _ := newCompanyServiceForTest(t, companyPerson, readOnly)
			assertPermissionError(t, call(s), domain.PermissionTypeWrite)
		})
	}
	t.Run("an authentication error is returned", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		auth := mocks.NewMockAuthService(ctrl)
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").Return(ctx, nil, nil, errors.New("bad token"))
		s := NewCompanyService(mocks.NewMockCompanyRepository(ctrl), mocks.NewMockContactCompanyRepository(ctrl), auth, pkgmocks.NewMockLogger(ctrl))
		_, err := s.ListCompanies(ctx, "ws", domain.CompanyListQuery{})
		assert.ErrorContains(t, err, "bad token")
	})
}

func TestCompanyServiceReads(t *testing.T) {
	ctx := context.Background()

	t.Run("list validates the query and never answers a null list", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readOnly)
		m.companies.EXPECT().ListCompanies(gomock.Any(), "ws", domain.CompanyListQuery{Domain: "acme.com", Limit: 20}).Return(nil, "", nil, nil)
		got, err := s.ListCompanies(ctx, "ws", domain.CompanyListQuery{Domain: "WWW.Acme.com"})
		require.NoError(t, err)
		assert.NotNil(t, got.Companies)
		assert.Nil(t, got.Total)
		_, err = s.ListCompanies(ctx, "ws", domain.CompanyListQuery{Limit: 101})
		var v domain.ValidationError
		assert.ErrorAs(t, err, &v)
	})

	t.Run("list passes with_total and answers the count", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readOnly)
		seven := 7
		m.companies.EXPECT().ListCompanies(gomock.Any(), "ws", domain.CompanyListQuery{Search: "ac", Limit: 20, WithTotal: true}).
			Return([]*domain.Company{{ID: "co"}}, "n", &seven, nil)
		got, err := s.ListCompanies(ctx, "ws", domain.CompanyListQuery{Search: "ac", WithTotal: true})
		require.NoError(t, err)
		require.NotNil(t, got.Total)
		assert.Equal(t, 7, *got.Total)
		assert.Equal(t, "n", got.NextCursor)
	})

	t.Run("get adds the card's stats, zero for a company without contacts", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readOnly)
		m.companies.EXPECT().GetCompany(gomock.Any(), "ws", domain.CompanyLookup{Domain: "acme.com"}).Return(&domain.Company{ID: "co"}, nil)
		m.companies.EXPECT().CompanyStats(gomock.Any(), "ws", []string{"co"}).Return(map[string]domain.CompanyStats{}, nil)
		got, err := s.GetCompany(ctx, "ws", domain.CompanyLookup{Domain: " Acme.com "})
		require.NoError(t, err)
		require.NotNil(t, got.Stats)
		assert.Zero(t, got.Stats.ContactCount)
	})

	t.Run("get takes exactly one identifier", func(t *testing.T) {
		s, _ := newCompanyServiceForTest(t, companyPerson, readOnly)
		_, err := s.GetCompany(ctx, "ws", domain.CompanyLookup{ID: "a", Domain: "b.com"})
		var v domain.ValidationError
		assert.ErrorAs(t, err, &v)
		_, err = s.GetCompany(ctx, "ws", domain.CompanyLookup{})
		assert.ErrorAs(t, err, &v)
	})

	t.Run("get passes a not-found through", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readOnly)
		m.companies.EXPECT().GetCompany(gomock.Any(), "ws", gomock.Any()).Return(nil, domain.ErrCompanyNotFound)
		_, err := s.GetCompany(ctx, "ws", domain.CompanyLookup{ID: "co"})
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
	})

	t.Run("contacts of an unknown company answer not found, not an empty page", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readOnly)
		m.companies.EXPECT().GetCompany(gomock.Any(), "ws", domain.CompanyLookup{ID: "co"}).Return(nil, domain.ErrCompanyNotFound)
		_, err := s.ListCompanyContacts(ctx, "ws", domain.CompanyContactsQuery{CompanyID: "co"})
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
	})

	t.Run("contacts of a company, a page", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readOnly)
		m.companies.EXPECT().GetCompany(gomock.Any(), "ws", domain.CompanyLookup{ID: "co"}).Return(&domain.Company{ID: "co"}, nil)
		m.links.EXPECT().ListCompanyContacts(gomock.Any(), "ws", domain.CompanyContactsQuery{CompanyID: "co", Limit: domain.DefaultCompanyContactsLimit}).Return(nil, "", nil)
		got, err := s.ListCompanyContacts(ctx, "ws", domain.CompanyContactsQuery{CompanyID: "co"})
		require.NoError(t, err)
		assert.NotNil(t, got.Contacts)
	})
}

func TestCompanyServiceWrites(t *testing.T) {
	ctx := context.Background()

	t.Run("upsert validates before writing", func(t *testing.T) {
		s, _ := newCompanyServiceForTest(t, companyPerson, readWrite)
		_, _, err := s.UpsertCompany(ctx, "ws", &domain.Company{Name: "A", Domains: []string{"gmail.com"}}, domain.UpsertCompanyOptions{})
		var v domain.ValidationError
		require.ErrorAs(t, err, &v)
		_, _, err = s.UpsertCompany(ctx, "ws", nil, domain.UpsertCompanyOptions{})
		require.ErrorAs(t, err, &v)
	})

	t.Run("upsert passes typed errors through", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readWrite)
		m.companies.EXPECT().UpsertCompany(gomock.Any(), "ws", gomock.Any(), domain.UpsertCompanyOptions{}).Return(nil, false, domain.ErrCompanyIdentityConflict)
		_, _, err := s.UpsertCompany(ctx, "ws", &domain.Company{ID: "a", Name: "A"}, domain.UpsertCompanyOptions{})
		assert.ErrorIs(t, err, domain.ErrCompanyIdentityConflict)
	})

	t.Run("upsert passes create_only to the repository", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readWrite)
		m.companies.EXPECT().UpsertCompany(gomock.Any(), "ws", gomock.Any(), domain.UpsertCompanyOptions{CreateOnly: true}).
			Return(nil, false, &domain.ErrCompanyAlreadyExists{CompanyID: "co"})
		_, _, err := s.UpsertCompany(ctx, "ws", &domain.Company{Name: "A"}, domain.UpsertCompanyOptions{CreateOnly: true})
		var exists *domain.ErrCompanyAlreadyExists
		require.ErrorAs(t, err, &exists)
		assert.Equal(t, "co", exists.CompanyID)
	})

	t.Run("create_only with an id is refused before writing", func(t *testing.T) {
		s, _ := newCompanyServiceForTest(t, companyPerson, readWrite)
		_, _, err := s.UpsertCompany(ctx, "ws", &domain.Company{ID: "co", Name: "A"}, domain.UpsertCompanyOptions{CreateOnly: true})
		var v domain.ValidationError
		require.ErrorAs(t, err, &v)
		assert.Equal(t, "create_only cannot be used with an id", v.Message)
	})

	t.Run("delete starts the deletion; one already under way is not an error", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readWrite)
		m.companies.EXPECT().MarkCompanyDeleting(gomock.Any(), "ws", "co").Return(true, nil)
		assert.NoError(t, s.DeleteCompany(ctx, "ws", " co "))
		m.companies.EXPECT().MarkCompanyDeleting(gomock.Any(), "ws", "nope").Return(false, domain.ErrCompanyNotFound)
		assert.ErrorIs(t, s.DeleteCompany(ctx, "ws", "nope"), domain.ErrCompanyNotFound)
		var v domain.ValidationError
		assert.ErrorAs(t, s.DeleteCompany(ctx, "ws", " "), &v)
	})

	t.Run("import writes each row on its own and reports it", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readWrite)
		gomock.InOrder(
			m.companies.EXPECT().UpsertCompany(gomock.Any(), "ws", gomock.Any(), domain.UpsertCompanyOptions{}).DoAndReturn(func(_ context.Context, _ string, c *domain.Company, _ domain.UpsertCompanyOptions) (*domain.Company, bool, error) {
				assert.Equal(t, "A", c.Name)
				require.NotNil(t, c.City)
				assert.True(t, c.City.IsNull, "a null cell clears")
				return &domain.Company{ID: "a"}, true, nil
			}),
			m.companies.EXPECT().UpsertCompany(gomock.Any(), "ws", gomock.Any(), domain.UpsertCompanyOptions{}).Return(nil, false, &domain.ErrCompanyDomainTaken{Domain: "b.com", CompanyID: "x"}),
			m.companies.EXPECT().UpsertCompany(gomock.Any(), "ws", gomock.Any(), domain.UpsertCompanyOptions{}).Return(nil, false, errors.New("failed to upsert: "+domain.ErrCompanyNameRequired.Error())),
			m.companies.EXPECT().UpsertCompany(gomock.Any(), "ws", gomock.Any(), domain.UpsertCompanyOptions{}).Return(&domain.Company{ID: "d"}, false, nil),
		)
		got, err := s.ImportCompanies(ctx, "ws", []json.RawMessage{
			json.RawMessage(`{"name":"A","city":null}`),
			json.RawMessage(`{"name":"B","domains":["b.com"]}`),
			json.RawMessage(`{"name":1}`),
			json.RawMessage(`{"domains":["gmail.com"]}`),
			json.RawMessage(`{"name":"C"}`),
			json.RawMessage(`{"id":"d","name":"D"}`),
		})
		require.NoError(t, err)
		require.Len(t, got, 6)
		assert.Equal(t, domain.CompanyImportResult{Index: 0, Action: domain.CompanyImportActionCreate, CompanyID: "a"}, got[0])
		assert.Equal(t, domain.CompanyImportActionError, got[1].Action)
		assert.Equal(t, "domain b.com already belongs to company x", got[1].Error)
		assert.Equal(t, domain.CompanyImportActionError, got[2].Action)
		assert.Contains(t, got[2].Error, "invalid company")
		assert.Equal(t, domain.CompanyImportActionError, got[3].Action)
		assert.Contains(t, got[3].Error, "webmail")
		assert.Equal(t, domain.CompanyImportActionError, got[4].Action)
		assert.Equal(t, domain.CompanyImportResult{Index: 5, Action: domain.CompanyImportActionUpdate, CompanyID: "d"}, got[5])
	})

	t.Run("import bounds the call", func(t *testing.T) {
		s, _ := newCompanyServiceForTest(t, companyPerson, readWrite)
		var v domain.ValidationError
		_, err := s.ImportCompanies(ctx, "ws", nil)
		assert.ErrorAs(t, err, &v)
		_, err = s.ImportCompanies(ctx, "ws", make([]json.RawMessage, domain.MaxCompaniesPerImport+1))
		assert.ErrorAs(t, err, &v)
	})

	t.Run("import stops when the caller is gone", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readWrite)
		m.companies.EXPECT().UpsertCompany(gomock.Any(), "ws", gomock.Any(), domain.UpsertCompanyOptions{}).Return(nil, false, context.Canceled)
		_, err := s.ImportCompanies(ctx, "ws", []json.RawMessage{json.RawMessage(`{"name":"A"}`), json.RawMessage(`{"name":"B"}`)})
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestCompanyServiceLinks(t *testing.T) {
	ctx := context.Background()
	contactA := "0b5f1a7e-3c6d-4e8f-9a1b-2c3d4e5f6a7b"
	role := &domain.NullableString{String: " CTO "}
	primary := true

	for _, tc := range []struct {
		name   string
		user   *domain.User
		mcp    bool
		source string
		want   string
	}{
		{"an API key links as api", companyAPIKey, false, "", domain.ContactCompanySourceAPI},
		{"a person links as console", companyPerson, false, "", domain.ContactCompanySourceConsole},
		{"an MCP tool links as mcp", companyAPIKey, true, "", domain.ContactCompanySourceMCP},
		{"a source given by the caller wins", companyAPIKey, false, domain.ContactCompanySourceImport, domain.ContactCompanySourceImport},
	} {
		t.Run(tc.name+": one write per contact, in order, each result after its commit", func(t *testing.T) {
			s, m := newCompanyServiceForTest(t, tc.user, readWrite)
			m.companies.EXPECT().GetCompany(gomock.Any(), "ws", domain.CompanyLookup{Domain: "acme.com"}).Return(&domain.Company{ID: "co"}, nil)
			var seen []domain.ContactDesignation
			m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).Times(6).DoAndReturn(
				func(_ context.Context, _ string, req domain.ContactLinkRequest) (domain.ContactLinkResult, error) {
					assert.Equal(t, domain.ContactLinkOperationLink, req.Operation)
					assert.Equal(t, tc.want, req.Source)
					require.Len(t, req.Entries, 1)
					assert.Equal(t, domain.CompanyRef{Domain: "acme.com"}, req.Entries[0].Company, "the alias is resolved again by each contact")
					assert.Equal(t, "CTO", req.Entries[0].Role.String)
					assert.True(t, *req.Entries[0].SetPrimary)
					seen = append(seen, req.Contact)
					switch len(seen) {
					case 1:
						return domain.ContactLinkResult{ContactID: contactA, Email: "a@b.io", Status: domain.ContactLinkStatusLinked}, nil
					case 2:
						return domain.ContactLinkResult{}, domain.ErrContactNotFound
					case 3:
						// The write read the contact under its id, with its own email.
						return domain.ContactLinkResult{ContactID: contactA, Email: "stored@b.io"}, &domain.ErrContactIdentityConflict{}
					case 4:
						return domain.ContactLinkResult{}, domain.ErrTooManyCompanies
					case 5:
						return domain.ContactLinkResult{}, domain.ErrCompanyNotFound
					default:
						return domain.ContactLinkResult{ContactID: contactA, Email: "a@b.io", Status: domain.ContactLinkStatusUnchanged}, nil
					}
				})
			callCtx := ctx
			if tc.mcp {
				callCtx = domain.WithMCPCaller(ctx, &domain.MCPCaller{Kind: domain.MCPCredentialHeader, APIKeyUserID: "key"})
			}
			got, err := s.LinkContacts(callCtx, domain.CompanyLinkRequest{
				WorkspaceID: "ws", Company: domain.CompanyRef{Domain: "Acme.com"}, Role: role, SetPrimary: &primary, Source: tc.source,
				Contacts: []domain.CompanyLinkContact{{Email: "a@b.io"}, {ContactID: "nope"}, {ContactID: contactA, Email: "x@b.io"}, {Email: "full@b.io"}, {Email: "late@b.io"}, {ContactID: contactA}},
			})
			require.NoError(t, err)
			assert.Equal(t, []domain.ContactDesignation{{Email: "a@b.io"}, {ContactID: "nope"}, {ContactID: contactA, Email: "x@b.io"}, {Email: "full@b.io"}, {Email: "late@b.io"}, {ContactID: contactA}}, seen)
			assert.Equal(t, []domain.CompanyLinkResult{
				{ContactID: contactA, Email: "a@b.io", Status: domain.CompanyLinkResultLinked},
				{ContactID: "nope", Status: domain.CompanyLinkResultContactNotFound},
				{ContactID: contactA, Email: "x@b.io", Status: domain.CompanyLinkResultContactIdentityConflict, Error: "contact_id and email designate different contacts"},
				{Email: "full@b.io", Status: domain.CompanyLinkResultTooManyCompanies, Error: domain.ErrTooManyCompanies.Error()},
				{Email: "late@b.io", Status: domain.CompanyLinkResultError, Error: domain.ErrCompanyNotFound.Error()},
				{ContactID: contactA, Email: "a@b.io", Status: domain.CompanyLinkResultUnchanged},
			}, got)
		})
	}

	t.Run("an unexpected failure answers a generic error and is logged", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		m := companyServiceMocks{companies: mocks.NewMockCompanyRepository(ctrl), links: mocks.NewMockContactCompanyRepository(ctrl), auth: mocks.NewMockAuthService(ctrl)}
		uw := &domain.UserWorkspace{UserID: "u", WorkspaceID: "ws", Role: "member", Permissions: domain.UserPermissions{domain.PermissionResourceContacts: readWrite}}
		m.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").Return(context.Background(), companyAPIKey, uw, nil)
		log := pkgmocks.NewMockLogger(ctrl)
		log.EXPECT().WithField("workspace_id", "ws").Return(log)
		log.EXPECT().Error(gomock.Any()).Do(func(msg string) { assert.Contains(t, msg, `pq: column "x" does not exist`) })
		s := NewCompanyService(m.companies, m.links, m.auth, log)
		m.companies.EXPECT().GetCompany(gomock.Any(), "ws", gomock.Any()).Return(&domain.Company{ID: "co"}, nil)
		m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).Return(domain.ContactLinkResult{}, errors.New(`failed to commit the links: pq: column "x" does not exist`))
		got, err := s.LinkContacts(ctx, domain.CompanyLinkRequest{WorkspaceID: "ws", Company: domain.CompanyRef{ID: "co"}, Contacts: []domain.CompanyLinkContact{{Email: "a@b.io"}}})
		require.NoError(t, err)
		assert.Equal(t, []domain.CompanyLinkResult{{Email: "a@b.io", Status: domain.CompanyLinkResultError, Error: "the contact's link could not be written"}}, got)
	})

	t.Run("an unknown company fails the call before any write", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyAPIKey, readWrite)
		m.companies.EXPECT().GetCompany(gomock.Any(), "ws", domain.CompanyLookup{ID: "co"}).Return(nil, domain.ErrCompanyNotFound)
		_, err := s.LinkContacts(ctx, domain.CompanyLinkRequest{WorkspaceID: "ws", Company: domain.CompanyRef{ID: "co"}, Contacts: []domain.CompanyLinkContact{{Email: "a@b.io"}}})
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
	})

	t.Run("an invalid request writes nothing", func(t *testing.T) {
		s, _ := newCompanyServiceForTest(t, companyAPIKey, readWrite)
		_, err := s.LinkContacts(ctx, domain.CompanyLinkRequest{WorkspaceID: "ws", Company: domain.CompanyRef{ID: "co"}})
		var v domain.ValidationError
		assert.ErrorAs(t, err, &v)
	})

	t.Run("the caller gone stops the call", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyAPIKey, readWrite)
		m.companies.EXPECT().GetCompany(gomock.Any(), "ws", gomock.Any()).Return(&domain.Company{ID: "co"}, nil)
		m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).Return(domain.ContactLinkResult{}, context.DeadlineExceeded)
		_, err := s.LinkContacts(ctx, domain.CompanyLinkRequest{WorkspaceID: "ws", Company: domain.CompanyRef{ID: "co"}, Contacts: []domain.CompanyLinkContact{{Email: "a@b.io"}, {Email: "b@b.io"}}})
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("unlink drops the role and the primary flag", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyAPIKey, readWrite)
		m.companies.EXPECT().GetCompany(gomock.Any(), "ws", gomock.Any()).Return(&domain.Company{ID: "co"}, nil)
		m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).DoAndReturn(
			func(_ context.Context, _ string, req domain.ContactLinkRequest) (domain.ContactLinkResult, error) {
				assert.Equal(t, domain.ContactLinkOperationUnlink, req.Operation)
				assert.Nil(t, req.Entries[0].Role)
				assert.Nil(t, req.Entries[0].SetPrimary)
				return domain.ContactLinkResult{ContactID: contactA, Email: "a@b.io", Status: domain.ContactLinkStatusNotLinked}, nil
			})
		got, err := s.UnlinkContacts(ctx, domain.CompanyLinkRequest{WorkspaceID: "ws", Company: domain.CompanyRef{ID: "co"}, Role: role, SetPrimary: &primary,
			Contacts: []domain.CompanyLinkContact{{Email: "a@b.io"}}})
		require.NoError(t, err)
		assert.Equal(t, domain.CompanyLinkResultNotLinked, got[0].Status)
	})

	t.Run("setPrimary returns the write's errors as the call's", func(t *testing.T) {
		for _, wantErr := range []error{domain.ErrContactNotFound, domain.ErrCompanyNotFound, domain.ErrContactNotLinked, &domain.ErrContactIdentityConflict{}} {
			s, m := newCompanyServiceForTest(t, companyAPIKey, readWrite)
			m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).Return(domain.ContactLinkResult{}, wantErr)
			_, err := s.SetPrimaryCompany(ctx, domain.SetPrimaryCompanyRequest{WorkspaceID: "ws", CompanyID: "co", Email: "a@b.io"})
			assert.ErrorIs(t, err, wantErr)
		}
	})

	t.Run("setPrimary writes one entry for the contact", func(t *testing.T) {
		s, m := newCompanyServiceForTest(t, companyPerson, readWrite)
		m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).DoAndReturn(
			func(_ context.Context, _ string, req domain.ContactLinkRequest) (domain.ContactLinkResult, error) {
				assert.Equal(t, domain.ContactLinkOperationSetPrimary, req.Operation)
				assert.Equal(t, domain.ContactDesignation{ContactID: contactA}, req.Contact)
				assert.Equal(t, []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ExternalID: "crm-1"}}}, req.Entries)
				assert.Equal(t, domain.ContactCompanySourceConsole, req.Source)
				return domain.ContactLinkResult{ContactID: contactA, Email: "a@b.io", Status: domain.ContactLinkStatusUpdated}, nil
			})
		got, err := s.SetPrimaryCompany(ctx, domain.SetPrimaryCompanyRequest{WorkspaceID: "ws", ExternalID: " crm-1 ", ContactID: contactA})
		require.NoError(t, err)
		assert.Equal(t, &domain.CompanyLinkResult{ContactID: contactA, Email: "a@b.io", Status: domain.CompanyLinkResultUpdated}, got)
	})
}
