package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/repository/testutil"
)

func newCompanyRepo(t *testing.T) (*companyRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, cleanup := testutil.SetupMockDB(t)
	t.Cleanup(cleanup)
	workspaceRepo := mocks.NewMockWorkspaceRepository(gomock.NewController(t))
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
	return NewCompanyRepository(workspaceRepo).(*companyRepository), mock
}

func TestFindVisibleCompanyDomains(t *testing.T) {
	t.Run("reads nothing for an empty list", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		found, err := repo.FindVisibleCompanyDomains(context.Background(), "ws", nil)
		require.NoError(t, err)
		assert.Empty(t, found)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("only companies not being deleted", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		mock.ExpectQuery(`SELECT d\.domain FROM company_domains d JOIN companies c ON c\.id = d\.company_id\s+WHERE c\.deleting_at IS NULL AND d\.domain = ANY\(\$1::text\[\]\)`).
			WillReturnRows(sqlmock.NewRows([]string{"domain"}).AddRow("acme.com"))
		found, err := repo.FindVisibleCompanyDomains(context.Background(), "ws", []string{"acme.com", "beta.com"})
		require.NoError(t, err)
		assert.Equal(t, map[string]bool{"acme.com": true}, found)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("an error is returned", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		mock.ExpectQuery(`SELECT d\.domain`).WillReturnError(errors.New("boom"))
		_, err := repo.FindVisibleCompanyDomains(context.Background(), "ws", []string{"acme.com"})
		require.Error(t, err)
	})
}

func TestCompanyResolutionTarget(t *testing.T) {
	for _, tc := range []struct {
		name    string
		company domain.Company
		r       companyResolution
		want    string
		err     error
		taken   string
	}{
		{"nothing designated: creation", domain.Company{Name: "A"}, companyResolution{}, "", nil, ""},
		{"by id", domain.Company{ID: "a"}, companyResolution{byID: "a"}, "a", nil, ""},
		{"unknown id", domain.Company{ID: "a"}, companyResolution{}, "", domain.ErrCompanyNotFound, ""},
		{"id of a company being deleted", domain.Company{ID: "a"}, companyResolution{byID: "a", idDeleting: true}, "", domain.ErrCompanyNotFound, ""},
		{"by external_id", domain.Company{ExternalID: &domain.NullableString{String: "x"}}, companyResolution{byExternalID: "b"}, "b", nil, ""},
		{"by first domain", domain.Company{Domains: []string{"a.com"}}, companyResolution{byDomain: "c", owners: map[string]string{"a.com": "c"}}, "c", nil, ""},
		{"id and external_id agree", domain.Company{ID: "a"}, companyResolution{byID: "a", byExternalID: "a"}, "a", nil, ""},
		{"id and external_id disagree", domain.Company{ID: "a"}, companyResolution{byID: "a", byExternalID: "b"}, "", domain.ErrCompanyIdentityConflict, ""},
		{"external_id and domain disagree", domain.Company{Domains: []string{"a.com"}}, companyResolution{byExternalID: "b", byDomain: "c", owners: map[string]string{"a.com": "c"}}, "", domain.ErrCompanyIdentityConflict, ""},
		{"second domain owned by another", domain.Company{Domains: []string{"free.com", "taken.com"}}, companyResolution{owners: map[string]string{"taken.com": "z"}}, "", nil, "taken.com"},
		{"domain owned by the target", domain.Company{ID: "a", Domains: []string{"b.com", "a.com"}}, companyResolution{byID: "a", owners: map[string]string{"a.com": "a"}}, "a", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.r.target(&tc.company, domain.UpsertCompanyOptions{})
			if tc.taken != "" {
				var taken *domain.ErrCompanyDomainTaken
				require.True(t, errors.As(err, &taken), "got %v", err)
				assert.Equal(t, tc.taken, taken.Domain)
				return
			}
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestCompanyResolutionTargetCreateOnly(t *testing.T) {
	createOnly := domain.UpsertCompanyOptions{CreateOnly: true}
	extID := &domain.NullableString{String: "x"}
	for _, tc := range []struct {
		name     string
		company  domain.Company
		r        companyResolution
		existing string
		taken    string
		err      error
	}{
		{"nothing designated: creation", domain.Company{Name: "A", Domains: []string{"a.com"}}, companyResolution{}, "", "", nil},
		{"external_id taken", domain.Company{Name: "A", ExternalID: extID}, companyResolution{byExternalID: "b"}, "b", "", nil},
		{"first domain taken", domain.Company{Name: "A", Domains: []string{"a.com"}}, companyResolution{byDomain: "c", owners: map[string]string{"a.com": "c"}}, "c", "", nil},
		{"external_id and first domain of the same company", domain.Company{Name: "A", ExternalID: extID, Domains: []string{"a.com"}}, companyResolution{byExternalID: "c", byDomain: "c", owners: map[string]string{"a.com": "c"}}, "c", "", nil},
		{"second domain taken: the existing domain conflict", domain.Company{Name: "A", Domains: []string{"free.com", "taken.com"}}, companyResolution{owners: map[string]string{"taken.com": "z"}}, "", "taken.com", nil},
		{"external_id of one company, second domain of another: the company found comes first", domain.Company{Name: "A", ExternalID: extID, Domains: []string{"free.com", "taken.com"}}, companyResolution{byExternalID: "b", owners: map[string]string{"taken.com": "z"}}, "b", "", nil},
		{"external_id and first domain of two companies: identity conflict", domain.Company{Name: "A", ExternalID: extID, Domains: []string{"a.com"}}, companyResolution{byExternalID: "b", byDomain: "c", owners: map[string]string{"a.com": "c"}}, "", "", domain.ErrCompanyIdentityConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.r.target(&tc.company, createOnly)
			switch {
			case tc.existing != "":
				var exists *domain.ErrCompanyAlreadyExists
				require.True(t, errors.As(err, &exists), "got %v", err)
				assert.Equal(t, tc.existing, exists.CompanyID)
			case tc.taken != "":
				var taken *domain.ErrCompanyDomainTaken
				require.True(t, errors.As(err, &taken), "got %v", err)
				assert.Equal(t, tc.taken, taken.Domain)
			case tc.err != nil:
				assert.ErrorIs(t, err, tc.err)
			default:
				require.NoError(t, err)
				assert.Empty(t, got)
			}
		})
	}
}

func TestSameValue(t *testing.T) {
	now := time.Now()
	assert.True(t, sameValue(nil, nil))
	assert.False(t, sameValue(nil, "a"))
	assert.False(t, sameValue("a", nil))
	assert.True(t, sameValue("a", "a"))
	assert.True(t, sameValue(now, now.UTC()), "the same instant in two zones")
	assert.True(t, sameValue([]byte(`{"a":1,"b":[1,2]}`), []byte(`{"b": [1, 2], "a": 1}`)), "JSON compared by value")
	assert.False(t, sameValue([]byte(`{"a":1}`), []byte(`{"a":2}`)))
	assert.True(t, sameValue(1.5, 1.5))
	assert.False(t, sameValue(1.5, 2.0))
}
