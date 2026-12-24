package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
)

func TestDemoCompanies_AreAcceptedByTheProduct(t *testing.T) {
	names, domains, tiers := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, c := range demoCompanies {
		record := demoCompanyRecord(i, c, time.Now())
		require.NoError(t, record.Validate(), c.name)
		assert.Equal(t, []string{c.domain()}, record.Domains, "%s's domain is not in its normalized form", c.name)
		assert.True(t, strings.HasSuffix(c.domain(), ".example"), "%s is not at a reserved example domain", c.name)
		assert.Contains(t, countries, c.country, c.name)
		assert.False(t, names[c.name] || domains[c.domain()], "%s is listed twice", c.name)
		names[c.name], domains[c.domain()], tiers[c.tier()] = true, true, true
	}
	assert.Len(t, tiers, 3, "the demo shows no company of one of the tiers")
	require.NoError(t, domain.ValidateCustomFieldLabelMap(demoCompanyFieldLabels))
}

func TestDemoCompanyOfContact_StaffsEveryCompany(t *testing.T) {
	staff, private := map[string]int{}, 0
	for i := 0; i < 1000; i++ {
		if c := demoCompanyOfContact(i); c != nil {
			staff[c.name]++
		} else {
			private++
		}
	}
	assert.Greater(t, private, 500, "most of the demo's contacts buy for themselves")
	for _, c := range demoCompanies {
		assert.Positive(t, staff[c.name], "%s has no contact", c.name)
	}
	assert.Greater(t, staff["Cedarline Health"], staff["Thistledown Yoga"], "a large company has more contacts than a small one")
}

func TestGenerateSampleContactsBatch_PlacesStaffAtTheirCompany(t *testing.T) {
	svc := &DemoService{logger: logger.NewLoggerWithLevel("disabled")}
	for i, contact := range svc.generateSampleContactsBatch(30, 60, map[string]bool{}) {
		company := demoCompanyOfContact(60 + i)
		if company == nil {
			assert.Contains(t, emailDomains, domain.EmailDomain(contact.Email))
			continue
		}
		assert.Equal(t, company.domain(), domain.EmailDomain(contact.Email))
		assert.Equal(t, company.country, contact.Country.String)
	}
}

func TestDemoCompanyLinks(t *testing.T) {
	ids := make([]string, len(demoCompanies))
	byDomain := map[string]int{}
	for i, c := range demoCompanies {
		ids[i], byDomain[c.domain()] = fmt.Sprintf("co%d", i), i
	}
	contacts := []*domain.Contact{{Email: "private@example.com"}}
	for i := 0; i < 20; i++ {
		contacts = append(contacts, &domain.Contact{Email: fmt.Sprintf("p%d@%s", i, demoCompanies[i%2].domain())})
	}

	requests := demoCompanyLinks("demo", contacts, ids, byDomain)
	main, second, sawSecond := map[string]string{}, map[string]string{}, false
	for _, r := range requests {
		require.NoError(t, r.Validate())
		require.NotNil(t, r.SetPrimary)
		for _, c := range r.Contacts {
			if *r.SetPrimary {
				assert.False(t, sawSecond, "a main company is linked after a second one")
				assert.Empty(t, main[c.Email], "%s has two main companies", c.Email)
				main[c.Email] = r.Company.ID
				continue
			}
			sawSecond = true
			second[c.Email] = r.Company.ID
			assert.Equal(t, demoAdvisorRole, r.Role.String)
		}
	}
	assert.Len(t, main, 20)
	assert.NotContains(t, main, "private@example.com")
	assert.Equal(t, "co0", main["p0@"+demoCompanies[0].domain()])
	assert.Len(t, second, 2)
	for email, id := range second {
		assert.NotEqual(t, main[email], id, "%s advises their own company", email)
	}
}

func TestDemoService_SeedCompanies(t *testing.T) {
	ctx := context.Background()
	staff := "ann@" + demoCompanies[0].domain()

	// The services the step goes through, the labels and the contacts read for real.
	setup := func(t *testing.T) (*DemoService, *mocks.MockCompanyService, *mocks.MockWorkspaceRepository, sqlmock.Sqlmock) {
		ctrl := gomock.NewController(t)
		log := logger.NewLoggerWithLevel("disabled")
		auth := mocks.NewMockAuthService(ctrl)
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "demo").
			Return(ctx, &domain.User{ID: "u"}, &domain.UserWorkspace{Role: "owner"}, nil).AnyTimes()
		repo := mocks.NewMockWorkspaceRepository(ctrl)
		repo.EXPECT().GetByID(gomock.Any(), "demo").Return(&domain.Workspace{ID: "demo"}, nil).AnyTimes()
		repo.EXPECT().SetCompanyCustomFieldLabels(gomock.Any(), "demo", demoCompanyFieldLabels).Return(nil)
		contactRepo := mocks.NewMockContactRepository(ctrl)
		// The staff member is on the second page.
		contactRepo.EXPECT().GetContacts(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, r *domain.GetContactsRequest) (*domain.GetContactsResponse, error) {
				if r.Cursor == "" {
					return &domain.GetContactsResponse{Contacts: []*domain.Contact{{Email: "private@example.com"}}, NextCursor: "next"}, nil
				}
				return &domain.GetContactsResponse{Contacts: []*domain.Contact{{Email: staff}}}, nil
			}).AnyTimes()
		companies := mocks.NewMockCompanyService(ctrl)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		repo.EXPECT().GetConnection(gomock.Any(), "demo").Return(db, nil).AnyTimes()
		return &DemoService{
			logger:           log,
			workspaceRepo:    repo,
			workspaceService: &WorkspaceService{repo: repo, authService: auth, logger: log},
			contactService:   &ContactService{repo: contactRepo, authService: auth, logger: log},
			companyService:   companies,
		}, companies, repo, mock
	}
	created := func(_ context.Context, _ string, c *domain.Company, _ domain.UpsertCompanyOptions) (*domain.Company, bool, error) {
		c.ID = "id-" + c.Domains[0]
		return c, true, nil
	}

	t.Run("creates the companies, links their staff and dates them", func(t *testing.T) {
		svc, companies, _, mock := setup(t)
		companies.EXPECT().UpsertCompany(gomock.Any(), "demo", gomock.Any(), gomock.Any()).DoAndReturn(created).Times(len(demoCompanies))
		companies.EXPECT().LinkContacts(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, r domain.CompanyLinkRequest) ([]domain.CompanyLinkResult, error) {
				assert.Equal(t, "id-"+demoCompanies[0].domain(), r.Company.ID)
				assert.Equal(t, []domain.CompanyLinkContact{{Email: staff}}, r.Contacts)
				return []domain.CompanyLinkResult{{Email: staff, Status: domain.CompanyLinkResultLinked}}, nil
			}).Times(1)
		mock.ExpectExec("UPDATE contact_companies").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec("UPDATE contact_timeline").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec("UPDATE companies").WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, svc.seedCompanies(ctx, "demo", time.Now()))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a refused company fails the seed", func(t *testing.T) {
		svc, companies, _, _ := setup(t)
		companies.EXPECT().UpsertCompany(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, false, errors.New("refused"))
		assert.ErrorContains(t, svc.seedCompanies(ctx, "demo", time.Now()), "refused")
	})

	t.Run("a contact left unlinked fails the seed", func(t *testing.T) {
		svc, companies, _, _ := setup(t)
		companies.EXPECT().UpsertCompany(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(created).AnyTimes()
		companies.EXPECT().LinkContacts(gomock.Any(), gomock.Any()).
			Return([]domain.CompanyLinkResult{{Email: staff, Status: domain.CompanyLinkResultContactNotFound}}, nil)
		assert.ErrorContains(t, svc.seedCompanies(ctx, "demo", time.Now()), "contact_not_found")
	})

	t.Run("a failed dating fails the seed", func(t *testing.T) {
		svc, companies, _, mock := setup(t)
		companies.EXPECT().UpsertCompany(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(created).AnyTimes()
		companies.EXPECT().LinkContacts(gomock.Any(), gomock.Any()).
			Return([]domain.CompanyLinkResult{{Status: domain.CompanyLinkResultLinked}}, nil).AnyTimes()
		mock.ExpectExec("UPDATE contact_companies").WillReturnError(errors.New("locked"))
		assert.EqualError(t, svc.seedCompanies(ctx, "demo", time.Now()), "failed to date the demo companies: locked")
	})
}
