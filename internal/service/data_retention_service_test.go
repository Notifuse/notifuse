package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

type retentionTestDeps struct {
	svc        *DataRetentionService
	workspaces *mocks.MockWorkspaceRepository
	settings   *mocks.MockSettingRepository
	repo       *mocks.MockDataRetentionRepository
	auth       *mocks.MockAuthService
	mailer     *pkgmocks.MockMailer
	eraser     *fakeEraser
	audit      *fakeAudit
	// entitlements grants data_retention unless a test takes it away.
	entitlements *fakeEntitlements
	now          time.Time
	// mirrors are the contact policies written for the segment condition (D13).
	mirrors []domain.ContactPolicyMirror
}

type fakeEraser struct {
	erased []domain.ErasureRequest
	err    error
}

const (
	retentionContactA = "0190a0b0-0000-7000-8000-00000000000a"
	retentionContactB = "0190a0b0-0000-7000-8000-00000000000b"
)

func (f *fakeEraser) EraseDeletedContacts(_ context.Context, _ string, requests []domain.ErasureRequest) map[string]error {
	f.erased = append(f.erased, requests...)
	errs := map[string]error{}
	for _, request := range requests {
		if f.err != nil {
			errs[request.ID] = f.err
		}
	}
	return errs
}

// fakeEntitlements counts the questions, so a test can show the run never asks.
type fakeEntitlements struct {
	revoked bool
	asked   int
}

func (f *fakeEntitlements) Entitlements() domain.Entitlements {
	f.asked++
	if f.revoked {
		return domain.CommunityEntitlements()
	}
	return domain.Entitlements{Tier: "enterprise", State: domain.LicenseStateActive, MaxWorkspaces: domain.UnlimitedWorkspaces,
		Features: []domain.Feature{domain.FeatureDataRetention}, ExpiresAt: time.Now().Add(24 * time.Hour)}
}

type fakeAudit struct{ logs []*domain.AuditLog }

func (f *fakeAudit) Record(_ context.Context, log *domain.AuditLog) { f.logs = append(f.logs, log) }

func newRetentionTest(t *testing.T) *retentionTestDeps {
	t.Helper()
	ctrl := gomock.NewController(t)
	d := &retentionTestDeps{
		workspaces:   mocks.NewMockWorkspaceRepository(ctrl),
		settings:     mocks.NewMockSettingRepository(ctrl),
		repo:         mocks.NewMockDataRetentionRepository(ctrl),
		auth:         mocks.NewMockAuthService(ctrl),
		mailer:       pkgmocks.NewMockMailer(ctrl),
		eraser:       &fakeEraser{},
		audit:        &fakeAudit{},
		entitlements: &fakeEntitlements{},
		now:          time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC),
	}
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()
	log.EXPECT().Warn(gomock.Any()).AnyTimes()
	d.svc = NewDataRetentionService(d.workspaces, d.settings, d.repo, d.eraser, d.auth, d.mailer, d.audit, d.entitlements, log)
	d.svc.SetClock(func() time.Time { return d.now })
	d.repo.EXPECT().SegmentsUsingRetentionCondition(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	d.settings.EXPECT().Set(gomock.Any(), DataRetentionLastRunSettingKey, gomock.Any()).Return(nil).AnyTimes()
	d.repo.EXPECT().WriteContactPolicyMirror(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, mirror domain.ContactPolicyMirror) error {
			d.mirrors = append(d.mirrors, mirror)
			return nil
		}).AnyTimes()
	return d
}

// withNoDefaults: root never set any deployment defaults.
func (d *retentionTestDeps) withNoDefaults() *retentionTestDeps {
	d.settings.EXPECT().Get(gomock.Any(), DataRetentionDefaultsSettingKey).
		Return(nil, &domain.ErrSettingNotFound{Key: DataRetentionDefaultsSettingKey}).AnyTimes()
	return d
}

func (d *retentionTestDeps) as(role string) {
	d.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").
		Return(context.Background(), &domain.User{Email: "owner@example.com"}, &domain.UserWorkspace{Role: role}, nil).AnyTimes()
}

func workspaceWith(settings *domain.DataRetentionSettings) *domain.Workspace {
	return &domain.Workspace{ID: "ws", Name: "Acme", Settings: domain.WorkspaceSettings{DataRetention: settings}}
}

func contactsPolicy(days int, exempt ...string) *domain.DataRetentionPolicy {
	return &domain.DataRetentionPolicy{Categories: map[domain.RetentionCategory]int{domain.RetentionInactiveContacts: days}, ExemptListIDs: exempt}
}

func TestDataRetentionService_SetPolicy(t *testing.T) {
	t.Run("only an owner", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("member")
		_, err := d.svc.SetPolicy(context.Background(), "ws", contactsPolicy(365))
		var unauthorized *domain.ErrUnauthorized
		assert.ErrorAs(t, err, &unauthorized)
	})

	t.Run("an invalid policy is refused", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("owner")
		_, err := d.svc.SetPolicy(context.Background(), "ws", contactsPolicy(30))
		var validation domain.ValidationError
		assert.ErrorAs(t, err, &validation)
	})

	t.Run("deleting more waits 7 days and the owners are told", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("owner")
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(nil), nil)
		var written *domain.DataRetentionSettings
		d.workspaces.EXPECT().SetDataRetentionSettings(gomock.Any(), "ws", 0, gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, _ int, s *domain.DataRetentionSettings) (bool, error) {
				written = s
				return true, nil
			})
		d.workspaces.EXPECT().GetWorkspaceUsersWithEmail(gomock.Any(), "ws").Return([]*domain.UserWorkspaceWithEmail{
			{UserWorkspace: domain.UserWorkspace{Role: "owner"}, Email: "a@example.com", Language: "fr"},
			{UserWorkspace: domain.UserWorkspace{Role: "member"}, Email: "b@example.com"},
		}, nil)
		d.mailer.EXPECT().SendDataRetentionPending("a@example.com", "ws", "Acme", d.now.Add(domain.RetentionPendingDelay), "fr").Return(nil)

		got, err := d.svc.SetPolicy(context.Background(), "ws", contactsPolicy(365))
		require.NoError(t, err)
		assert.Same(t, written, got)
		assert.Nil(t, got.Policy, "nothing in force yet")
		require.NotNil(t, got.Pending)
		assert.Equal(t, d.now.Add(domain.RetentionPendingDelay), got.Pending.EffectiveAt)
		assert.Equal(t, "owner@example.com", got.Pending.RequestedBy)
		require.Len(t, d.mirrors, 1, "the segment condition reads the new policy")
		assert.Equal(t, domain.ContactPolicyMirror{Days: 0, PendingDays: 365, PendingAt: &got.Pending.EffectiveAt}, d.mirrors[0])
	})

	t.Run("saving the same waiting policy again keeps its date and tells nobody", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("owner")
		earlier := d.now.Add(-time.Hour).Add(domain.RetentionPendingDelay)
		stored := &domain.DataRetentionSettings{Revision: 3, Pending: &domain.PendingRetentionChange{Policy: contactsPolicy(365), EffectiveAt: earlier}}
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(stored), nil)
		d.workspaces.EXPECT().SetDataRetentionSettings(gomock.Any(), "ws", 3, gomock.Any()).Return(true, nil)
		got, err := d.svc.SetPolicy(context.Background(), "ws", contactsPolicy(365))
		require.NoError(t, err)
		assert.Equal(t, earlier, got.Pending.EffectiveAt)
	})

	t.Run("deleting less applies at once and clears what waited", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("owner")
		stored := &domain.DataRetentionSettings{Revision: 1, Policy: contactsPolicy(365),
			Pending: &domain.PendingRetentionChange{Policy: contactsPolicy(200), EffectiveAt: d.now.Add(time.Hour)}}
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(stored), nil)
		d.workspaces.EXPECT().SetDataRetentionSettings(gomock.Any(), "ws", 1, gomock.Any()).Return(true, nil)
		got, err := d.svc.SetPolicy(context.Background(), "ws", contactsPolicy(730, "vip"))
		require.NoError(t, err)
		assert.Equal(t, 730, got.Policy.Categories[domain.RetentionInactiveContacts])
		assert.Nil(t, got.Pending)
	})

	t.Run("a write that lost the race is a conflict", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("owner")
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(nil), nil)
		d.workspaces.EXPECT().SetDataRetentionSettings(gomock.Any(), "ws", 0, gomock.Any()).Return(false, nil)
		_, err := d.svc.SetPolicy(context.Background(), "ws", contactsPolicy(730))
		var conflict *domain.ErrRetentionConflict
		assert.ErrorAs(t, err, &conflict)
	})
}

func TestDataRetentionService_CancelPending(t *testing.T) {
	t.Run("drops what waits", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("owner")
		stored := &domain.DataRetentionSettings{Revision: 2, Policy: contactsPolicy(730),
			Pending: &domain.PendingRetentionChange{Policy: contactsPolicy(365), EffectiveAt: d.now.Add(time.Hour)}}
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(stored), nil)
		d.workspaces.EXPECT().SetDataRetentionSettings(gomock.Any(), "ws", 2, gomock.Any()).Return(true, nil)
		got, err := d.svc.CancelPending(context.Background(), "ws")
		require.NoError(t, err)
		assert.Nil(t, got.Pending)
		assert.Equal(t, 730, got.Policy.Categories[domain.RetentionInactiveContacts])
	})

	t.Run("too late once it applied", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("owner")
		stored := &domain.DataRetentionSettings{Pending: &domain.PendingRetentionChange{Policy: contactsPolicy(365), EffectiveAt: d.now.Add(-time.Hour)}}
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(stored), nil)
		_, err := d.svc.CancelPending(context.Background(), "ws")
		var validation domain.ValidationError
		assert.ErrorAs(t, err, &validation)
	})

	t.Run("only an owner", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("member")
		_, err := d.svc.CancelPending(context.Background(), "ws")
		var unauthorized *domain.ErrUnauthorized
		assert.ErrorAs(t, err, &unauthorized)
	})
}

func TestDataRetentionService_SetDefaults(t *testing.T) {
	t.Run("a default that deletes more waits, and the inheriting workspaces' owners are told", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		var saved string
		d.settings.EXPECT().Set(gomock.Any(), DataRetentionDefaultsSettingKey, gomock.Any()).
			DoAndReturn(func(_ context.Context, _, value string) error { saved = value; return nil })
		inheriting := workspaceWith(nil)
		own := &domain.Workspace{ID: "ws2", Settings: domain.WorkspaceSettings{DataRetention: &domain.DataRetentionSettings{
			Policy: &domain.DataRetentionPolicy{Categories: map[domain.RetentionCategory]int{domain.RetentionMessageHistory: 1000}}}}}
		d.workspaces.EXPECT().List(gomock.Any()).Return([]*domain.Workspace{inheriting, own}, nil)
		d.workspaces.EXPECT().GetWorkspaceUsersWithEmail(gomock.Any(), "ws").Return([]*domain.UserWorkspaceWithEmail{
			{UserWorkspace: domain.UserWorkspace{Role: "owner"}, Email: "a@example.com"}}, nil)
		d.mailer.EXPECT().SendDataRetentionPending("a@example.com", "ws", "Acme", d.now.Add(domain.RetentionPendingDelay), "").Return(nil)

		got, err := d.svc.SetDefaults(context.Background(), map[domain.RetentionCategory]int{domain.RetentionMessageHistory: 365})
		require.NoError(t, err)
		require.NotNil(t, got.Pending)
		assert.Equal(t, 365, got.Pending.Categories[domain.RetentionMessageHistory])
		var back domain.RetentionDefaults
		require.NoError(t, json.Unmarshal([]byte(saved), &back))
		assert.Equal(t, d.now.Add(domain.RetentionPendingDelay), back.Pending.EffectiveAt.UTC())
	})

	t.Run("an invalid default is refused", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		_, err := d.svc.SetDefaults(context.Background(), map[domain.RetentionCategory]int{domain.RetentionWebhookDeliveries: 1})
		var validation domain.ValidationError
		assert.ErrorAs(t, err, &validation)
	})
}

func TestDataRetentionService_LicenceGate(t *testing.T) {
	unlicensed := func(t *testing.T) *retentionTestDeps {
		d := newRetentionTest(t).withNoDefaults()
		d.entitlements.revoked = true
		d.as("owner")
		return d
	}
	stored := &domain.DataRetentionSettings{Revision: 2, Policy: &domain.DataRetentionPolicy{
		Categories:    map[domain.RetentionCategory]int{domain.RetentionInactiveContacts: 365, domain.RetentionMessageHistory: 400},
		ExemptListIDs: []string{"vip"},
	}}

	t.Run("switching a category on is refused with 402, and nothing is written", func(t *testing.T) {
		d := unlicensed(t)
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(nil), nil)
		_, err := d.svc.SetPolicy(context.Background(), "ws", contactsPolicy(365))
		var notLicensed *domain.ErrFeatureNotLicensed
		require.ErrorAs(t, err, &notLicensed)
		assert.Equal(t, domain.FeatureDataRetention, notLicensed.Feature)
		assert.Empty(t, d.mirrors)
	})

	t.Run("changing a period is refused", func(t *testing.T) {
		d := unlicensed(t)
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(stored), nil)
		policy := stored.Policy.Clone()
		policy.Categories[domain.RetentionInactiveContacts] = 730
		_, err := d.svc.SetPolicy(context.Background(), "ws", policy)
		var notLicensed *domain.ErrFeatureNotLicensed
		assert.ErrorAs(t, err, &notLicensed)
	})

	t.Run("switching a category off and removing an exemption pass", func(t *testing.T) {
		d := unlicensed(t)
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(stored), nil)
		d.workspaces.EXPECT().SetDataRetentionSettings(gomock.Any(), "ws", 2, gomock.Any()).Return(true, nil)
		policy := stored.Policy.Clone()
		policy.Categories[domain.RetentionMessageHistory] = 0
		policy.ExemptListIDs = nil
		// Removing an exemption deletes more, so it waits and the owners are told.
		d.workspaces.EXPECT().GetWorkspaceUsersWithEmail(gomock.Any(), "ws").Return(nil, nil)
		got, err := d.svc.SetPolicy(context.Background(), "ws", policy)
		require.NoError(t, err)
		require.NotNil(t, got.Pending)
		assert.Equal(t, 0, got.Pending.Policy.Categories[domain.RetentionMessageHistory])
	})

	t.Run("cancelling a waiting change never asks", func(t *testing.T) {
		d := unlicensed(t)
		waiting := &domain.DataRetentionSettings{Revision: 1, Pending: &domain.PendingRetentionChange{Policy: contactsPolicy(365), EffectiveAt: d.now.Add(time.Hour)}}
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(waiting), nil)
		d.workspaces.EXPECT().SetDataRetentionSettings(gomock.Any(), "ws", 1, gomock.Any()).Return(true, nil)
		_, err := d.svc.CancelPending(context.Background(), "ws")
		require.NoError(t, err)
		assert.Zero(t, d.entitlements.asked)
	})

	t.Run("root: a default switched on is refused, and nothing is stored", func(t *testing.T) {
		d := unlicensed(t)
		_, err := d.svc.SetDefaults(context.Background(), map[domain.RetentionCategory]int{domain.RetentionMessageHistory: 365})
		var notLicensed *domain.ErrFeatureNotLicensed
		assert.ErrorAs(t, err, &notLicensed)
	})

	t.Run("root: a technical log switched off passes", func(t *testing.T) {
		d := unlicensed(t)
		d.settings.EXPECT().Set(gomock.Any(), DataRetentionDefaultsSettingKey, gomock.Any()).Return(nil)
		d.workspaces.EXPECT().List(gomock.Any()).Return(nil, nil)
		_, err := d.svc.SetDefaults(context.Background(), map[domain.RetentionCategory]int{domain.RetentionWebhookDeliveries: 0})
		require.NoError(t, err)
	})

	t.Run("licensed: the same first category is saved", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("owner")
		d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(nil), nil)
		d.workspaces.EXPECT().SetDataRetentionSettings(gomock.Any(), "ws", 0, gomock.Any()).Return(true, nil)
		d.workspaces.EXPECT().GetWorkspaceUsersWithEmail(gomock.Any(), "ws").Return(nil, nil)
		_, err := d.svc.SetPolicy(context.Background(), "ws", contactsPolicy(365))
		require.NoError(t, err)
		assert.Positive(t, d.entitlements.asked)
	})
}

func TestDataRetentionService_RunWorkspace(t *testing.T) {
	inForce := &domain.DataRetentionSettings{Policy: &domain.DataRetentionPolicy{
		Categories:           map[domain.RetentionCategory]int{domain.RetentionInactiveContacts: 365, domain.RetentionContactTimeline: 90},
		ExemptListIDs:        []string{"vip"},
		EngagementEventNames: []string{"purchase"},
	}}

	expectRunRecorded := func(d *retentionTestDeps) *domain.RetentionRun {
		finished := &domain.RetentionRun{}
		d.repo.EXPECT().InsertRun(gomock.Any(), "ws", gomock.Any()).Return(nil)
		d.repo.EXPECT().FinishRun(gomock.Any(), "ws", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, run *domain.RetentionRun) error {
			*finished = *run
			return nil
		})
		return finished
	}

	t.Run("another server holds the lock: nothing, not even a report", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.repo.EXPECT().TryLock(gomock.Any(), "ws").Return(nil, false, nil)
		require.NoError(t, d.svc.RunWorkspace(context.Background(), workspaceWith(inForce), nil))
	})

	t.Run("deletes the expired contacts, erases their history, then runs the other categories", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.entitlements.revoked = true // a policy saved under a key keeps running after it lapses
		released := false
		d.repo.EXPECT().TryLock(gomock.Any(), "ws").Return(func() { released = true }, true, nil)
		run := expectRunRecorded(d)
		d.repo.EXPECT().BackfillCompleted(gomock.Any(), "ws").Return(true, nil)
		d.repo.EXPECT().MissingExemptions(gomock.Any(), "ws", []string{"vip"}, []string(nil)).Return(nil, nil)
		before := d.now.AddDate(0, 0, -365)
		d.repo.EXPECT().ListExpiredContacts(gomock.Any(), "ws", gomock.Any()).DoAndReturn(
			func(_ context.Context, _ string, q domain.ExpiredContactsQuery) ([]string, error) {
				assert.Equal(t, before, q.EngagedBefore)
				assert.Equal(t, []string{"vip"}, q.ExemptListIDs)
				assert.Equal(t, []string{"purchase"}, q.EngagementEventNames)
				assert.Empty(t, q.AfterContactID, "the first page starts at the beginning")
				return []string{retentionContactA, retentionContactB}, nil
			})
		d.repo.EXPECT().DeleteExpiredContacts(gomock.Any(), "ws", gomock.Any(), gomock.Any(), []string{retentionContactA, retentionContactB}).
			Return([]string{retentionContactA}, int64(2), nil) // b engaged meanwhile
		// The requests the repository serves are those whose contact is gone; the eraser
		// closes those it may, so the drain neither checks the contact nor dequeues.
		queued := []domain.ErasureRequest{
			{ID: "r-1", Email: "a@x", ContactID: retentionContactA},
			{ID: "r-2", Email: "c@x"}, // written before contacts had an id
		}
		d.expectDrain(retentionPage{requests: queued}, retentionPage{after: &queued[1]})
		d.repo.EXPECT().PurgeCategory(gomock.Any(), "ws", domain.RetentionContactTimeline, d.now.AddDate(0, 0, -90), retentionCategoryBatch, []string{"purchase"}).Return(int64(12), nil)
		d.repo.EXPECT().PurgeCategory(gomock.Any(), "ws", domain.RetentionWebhookDeliveries, gomock.Any(), gomock.Any(), gomock.Any()).Return(int64(0), nil)
		d.repo.EXPECT().PurgeCategory(gomock.Any(), "ws", domain.RetentionFailedEmails, gomock.Any(), gomock.Any(), gomock.Any()).Return(int64(0), nil)

		require.NoError(t, d.svc.RunWorkspace(context.Background(), workspaceWith(inForce), nil))
		assert.Zero(t, d.entitlements.asked, "the run never asks the licence")
		assert.True(t, released)
		require.NotEmpty(t, d.mirrors, "every run writes the mirror again")
		assert.Equal(t, 365, d.mirrors[0].Days)
		assert.Equal(t, []string{"vip"}, d.mirrors[0].ExemptListIDs)
		assert.Equal(t, queued, d.eraser.erased)
		assert.Equal(t, domain.RetentionRunCompleted, run.Status)
		assert.EqualValues(t, 1, run.Results[domain.RetentionInactiveContacts].Affected)
		assert.EqualValues(t, 2, run.Results[domain.RetentionInactiveContacts].OptOutsKept)
		assert.EqualValues(t, 12, run.Results[domain.RetentionContactTimeline].Affected)
		assert.Equal(t, "off", run.Results[domain.RetentionMessageHistory].Skipped)

		require.Len(t, d.audit.logs, 1)
		raw, err := json.Marshal(d.audit.logs[0].Metadata)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "@x", "counts, never an address")
		assert.Equal(t, domain.AuditActionRetentionPurged, d.audit.logs[0].Action)
	})

	t.Run("an exemption that cannot be trusted skips the contacts; a failing category leaves the others run", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.repo.EXPECT().TryLock(gomock.Any(), "ws").Return(func() {}, true, nil)
		run := expectRunRecorded(d)
		d.repo.EXPECT().BackfillCompleted(gomock.Any(), "ws").Return(true, nil)
		d.repo.EXPECT().MissingExemptions(gomock.Any(), "ws", gomock.Any(), gomock.Any()).Return([]string{"list:vip"}, nil)
		d.expectDrain(retentionPage{})
		d.repo.EXPECT().PurgeCategory(gomock.Any(), "ws", domain.RetentionContactTimeline, gomock.Any(), gomock.Any(), gomock.Any()).Return(int64(0), errors.New("lock timeout"))
		d.repo.EXPECT().PurgeCategory(gomock.Any(), "ws", domain.RetentionWebhookDeliveries, gomock.Any(), gomock.Any(), gomock.Any()).Return(int64(3), nil)
		d.repo.EXPECT().PurgeCategory(gomock.Any(), "ws", domain.RetentionFailedEmails, gomock.Any(), gomock.Any(), gomock.Any()).Return(int64(0), nil)

		require.NoError(t, d.svc.RunWorkspace(context.Background(), workspaceWith(inForce), nil))
		assert.Equal(t, "exemption_unavailable", run.Results[domain.RetentionInactiveContacts].Skipped)
		assert.Contains(t, run.Results[domain.RetentionContactTimeline].Error, "lock timeout")
		assert.EqualValues(t, 3, run.Results[domain.RetentionWebhookDeliveries].Affected)
		assert.Equal(t, domain.RetentionRunPartial, run.Status)
	})

	t.Run("the contacts wait for the engagement backfill", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.repo.EXPECT().TryLock(gomock.Any(), "ws").Return(func() {}, true, nil)
		run := expectRunRecorded(d)
		d.repo.EXPECT().BackfillCompleted(gomock.Any(), "ws").Return(false, nil)
		d.expectDrain(retentionPage{})
		d.repo.EXPECT().PurgeCategory(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(int64(0), nil).Times(3)
		require.NoError(t, d.svc.RunWorkspace(context.Background(), workspaceWith(inForce), nil))
		assert.Equal(t, "backfill_pending", run.Results[domain.RetentionInactiveContacts].Skipped)
		assert.Empty(t, d.audit.logs, "nothing happened: no audit row")
	})

	t.Run("a change whose date has come is written as the policy in force", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		due := &domain.DataRetentionSettings{Revision: 4, Pending: &domain.PendingRetentionChange{
			Policy: &domain.DataRetentionPolicy{Categories: map[domain.RetentionCategory]int{domain.RetentionWebhookDeliveries: 30}}, EffectiveAt: d.now.Add(-time.Minute)}}
		d.repo.EXPECT().TryLock(gomock.Any(), "ws").Return(func() {}, true, nil)
		d.workspaces.EXPECT().SetDataRetentionSettings(gomock.Any(), "ws", 4, gomock.Any()).DoAndReturn(
			func(_ context.Context, _ string, _ int, s *domain.DataRetentionSettings) (bool, error) {
				assert.Nil(t, s.Pending)
				assert.Equal(t, 30, s.Policy.Categories[domain.RetentionWebhookDeliveries])
				return true, nil
			})
		run := expectRunRecorded(d)
		d.expectDrain(retentionPage{})
		d.repo.EXPECT().PurgeCategory(gomock.Any(), "ws", domain.RetentionWebhookDeliveries, d.now.AddDate(0, 0, -30), gomock.Any(), gomock.Any()).Return(int64(0), nil)
		d.repo.EXPECT().PurgeCategory(gomock.Any(), "ws", domain.RetentionFailedEmails, gomock.Any(), gomock.Any(), gomock.Any()).Return(int64(0), nil)
		require.NoError(t, d.svc.RunWorkspace(context.Background(), workspaceWith(due), nil))
		assert.Equal(t, 30, run.Policy[domain.RetentionWebhookDeliveries])
	})
}

func TestDataRetentionService_ExportRuns(t *testing.T) {
	d := newRetentionTest(t).withNoDefaults()
	d.as("member")
	finished := d.now.Add(time.Minute)
	d.repo.EXPECT().ListRuns(gomock.Any(), "ws", 1000).Return([]*domain.RetentionRun{{
		ID: "run-1", StartedAt: d.now, FinishedAt: &finished, Status: domain.RetentionRunPartial,
		Results: map[domain.RetentionCategory]domain.RetentionCategoryResult{
			domain.RetentionInactiveContacts: {Days: 365, Affected: 4, OptOutsKept: 1},
			domain.RetentionContactTimeline:  {Days: 90, Error: "lock timeout"},
		},
	}}, nil)
	var buf bytes.Buffer
	require.NoError(t, d.svc.ExportRuns(context.Background(), "ws", &buf))
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	require.Len(t, lines, 3)
	assert.True(t, strings.HasPrefix(lines[0], "run_id,started_at"))
	assert.Contains(t, lines[1], "contact_timeline,90,0,0,false,,lock timeout")
	assert.Contains(t, lines[2], "inactive_contacts,365,4,1,false")
}

// Defaults that cannot be read are not the built-in ones: deleting with periods root may have
// changed is the one failure to avoid.
func TestDataRetentionService_UnreadableDefaults(t *testing.T) {
	d := newRetentionTest(t)
	d.settings.EXPECT().Get(gomock.Any(), DataRetentionDefaultsSettingKey).Return(nil, errors.New("connection reset")).AnyTimes()
	d.as("owner")

	assert.Zero(t, d.svc.EffectiveDays(context.Background(), workspaceWith(nil), domain.RetentionWebhookDeliveries), "the sweep keeps everything")

	d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(nil), nil)
	_, err := d.svc.SetPolicy(context.Background(), "ws", contactsPolicy(365))
	assert.Error(t, err)

	d.workspaces.EXPECT().List(gomock.Any()).Return([]*domain.Workspace{workspaceWith(nil)}, nil)
	d.svc.RunAll(context.Background()) // no lock taken, no run: the repository mock expects nothing
}

// retentionPage is one read of the erasure queue: the request it starts after, and what it
// returns.
type retentionPage struct {
	after    *domain.ErasureRequest
	requests []domain.ErasureRequest
}

// expectDrain expects the bound to be read once, then these pages in order, all up to it.
func (d *retentionTestDeps) expectDrain(pages ...retentionPage) {
	bound := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	calls := []*gomock.Call{d.repo.EXPECT().ErasureQueueBound(gomock.Any(), "ws").Return(bound, nil)}
	for _, page := range pages {
		calls = append(calls, d.repo.EXPECT().ErasureQueue(gomock.Any(), "ws", bound, page.after, retentionDrainBatch).Return(page.requests, nil))
	}
	gomock.InOrder(calls...)
}

func TestDataRetentionService_DrainGoesOnPastAFailure(t *testing.T) {
	d := newRetentionTest(t).withNoDefaults()
	d.eraser.err = errors.New("boom")
	bad := domain.ErasureRequest{ID: "r-bad", Email: "bad@x", ContactID: retentionContactA}
	requeued := bad
	requeued.EnqueuedAt = time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	other := domain.ErasureRequest{ID: "r-other", Email: "other@x", EnqueuedAt: requeued.EnqueuedAt}
	// The failed request goes to the back of the queue by its id. Served again, exactly at the
	// bound, it is not tried again, and it does not hide the page after it.
	d.expectDrain(retentionPage{requests: []domain.ErasureRequest{bad}}, retentionPage{after: &bad, requests: []domain.ErasureRequest{requeued}},
		retentionPage{after: &requeued, requests: []domain.ErasureRequest{other}}, retentionPage{after: &other})
	d.repo.EXPECT().Requeue(gomock.Any(), "ws", "r-bad").Return(nil)
	d.repo.EXPECT().Requeue(gomock.Any(), "ws", "r-other").Return(nil)
	failures, remaining, err := d.svc.drainErasureQueue(context.Background(), "ws")
	require.NoError(t, err)
	assert.Equal(t, 2, failures)
	assert.False(t, remaining)
	assert.Equal(t, []domain.ErasureRequest{bad, other}, d.eraser.erased, "each tried once")
}

// Two requests at one address (two contacts held it, one after the other) are two requests:
// one that fails does not hide the other. Both stay in the queue when they were enqueued too
// recently to be closed, and the next page starts after them.
func TestDataRetentionService_DrainTellsRequestsApartByTheirID(t *testing.T) {
	d := newRetentionTest(t).withNoDefaults()
	first := domain.ErasureRequest{ID: "r-1", Email: "same@x", ContactID: retentionContactA}
	second := domain.ErasureRequest{ID: "r-2", Email: "same@x", ContactID: retentionContactB}
	d.expectDrain(retentionPage{requests: []domain.ErasureRequest{first, second}}, retentionPage{after: &second})
	failures, remaining, err := d.svc.drainErasureQueue(context.Background(), "ws")
	require.NoError(t, err)
	assert.Zero(t, failures)
	assert.False(t, remaining)
	assert.Equal(t, []domain.ErasureRequest{first, second}, d.eraser.erased)
}

// A run reads each request once, and no more of them than its budget.
func TestDataRetentionService_DrainStopsAtItsBudget(t *testing.T) {
	d := newRetentionTest(t).withNoDefaults()
	bound := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	queue := make([]domain.ErasureRequest, retentionDrainBudget+50)
	for i := range queue {
		queue[i] = domain.ErasureRequest{ID: fmt.Sprintf("r-%05d", i), Email: "a@x", EnqueuedAt: bound}
	}
	d.repo.EXPECT().ErasureQueueBound(gomock.Any(), "ws").Return(bound, nil)
	first := true
	d.repo.EXPECT().ErasureQueue(gomock.Any(), "ws", bound, gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, _ time.Time, after *domain.ErasureRequest, limit int) ([]domain.ErasureRequest, error) {
			from := 0
			if after != nil {
				from = slices.IndexFunc(queue, func(r domain.ErasureRequest) bool { return r.ID == after.ID }) + 1
			}
			if first { // a partial page: the next ones no longer end on a multiple of the batch
				first, limit = false, limit-1
			}
			return queue[from:min(from+limit, len(queue))], nil
		}).AnyTimes()

	failures, remaining, err := d.svc.drainErasureQueue(context.Background(), "ws")
	require.NoError(t, err)
	assert.Zero(t, failures)
	assert.True(t, remaining, "the rest waits for the next run")
	assert.Equal(t, queue[:retentionDrainBudget], d.eraser.erased)
}

func TestDataRetentionService_DrainStopsWithoutTheTimeOfTheDatabase(t *testing.T) {
	d := newRetentionTest(t).withNoDefaults()
	d.repo.EXPECT().ErasureQueueBound(gomock.Any(), "ws").Return(time.Time{}, errors.New("connection reset"))
	_, _, err := d.svc.drainErasureQueue(context.Background(), "ws")
	require.Error(t, err)
	assert.Empty(t, d.eraser.erased)
}

// The purge pages through the expired contacts by id: each page starts after the last
// contact of the page before.
func TestDataRetentionService_PurgeContactsPagesByContactID(t *testing.T) {
	d := newRetentionTest(t).withNoDefaults()
	page := make([]string, retentionContactBatch)
	for i := range page {
		page[i] = fmt.Sprintf("0190a0b0-0000-7000-8000-%012x", i+1)
	}
	last := page[len(page)-1]
	var cursors []string
	d.repo.EXPECT().BackfillCompleted(gomock.Any(), "ws").Return(true, nil)
	d.repo.EXPECT().MissingExemptions(gomock.Any(), "ws", gomock.Any(), gomock.Any()).Return(nil, nil)
	d.repo.EXPECT().ListExpiredContacts(gomock.Any(), "ws", gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, q domain.ExpiredContactsQuery) ([]string, error) {
			cursors = append(cursors, q.AfterContactID)
			if q.AfterContactID == "" {
				return page, nil
			}
			return nil, nil
		}).Times(2)
	d.repo.EXPECT().DeleteExpiredContacts(gomock.Any(), "ws", "run-1", gomock.Any(), page).Return(page, int64(0), nil)

	result := d.svc.purgeContacts(context.Background(), "ws", "run-1", domain.EffectiveRetention{}, d.now.AddDate(0, 0, -365),
		domain.RetentionCategoryResult{})
	assert.Empty(t, result.Error)
	assert.EqualValues(t, retentionContactBatch, result.Affected)
	assert.Equal(t, []string{"", last}, cursors)
}

// The preview says what the save does: the same plan, the same date.
func TestDataRetentionService_PreviewAgreesWithTheSave(t *testing.T) {
	d := newRetentionTest(t).withNoDefaults()
	d.as("member")
	earlier := d.now.Add(time.Hour)
	stored := &domain.DataRetentionSettings{Pending: &domain.PendingRetentionChange{Policy: contactsPolicy(365), EffectiveAt: earlier}}
	d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(stored), nil)
	d.repo.EXPECT().BackfillCompleted(gomock.Any(), "ws").Return(true, nil)
	d.repo.EXPECT().CountExpiredContacts(gomock.Any(), "ws", gomock.Any()).Return(int64(4), int64(1), nil)
	d.repo.EXPECT().CountCategory(gomock.Any(), "ws", gomock.Any(), gomock.Any()).Return(int64(0), nil).Times(2)
	preview, err := d.svc.Preview(context.Background(), "ws", contactsPolicy(365))
	require.NoError(t, err)
	require.True(t, preview.Pending)
	assert.Equal(t, earlier, *preview.PendingAt, "the waiting change keeps its date")
}

// A category root leaves out goes back to its built-in default, now or when the change applies.
func TestDataRetentionService_SetDefaultsStoresTheWholeMap(t *testing.T) {
	d := newRetentionTest(t)
	stored := `{"categories": {"message_history": 365, "webhook_deliveries": 7, "failed_emails": 7}}`
	d.settings.EXPECT().Get(gomock.Any(), DataRetentionDefaultsSettingKey).Return(&domain.Setting{Value: stored}, nil).AnyTimes()
	var saved string
	d.settings.EXPECT().Set(gomock.Any(), DataRetentionDefaultsSettingKey, gomock.Any()).
		DoAndReturn(func(_ context.Context, _, value string) error { saved = value; return nil })
	d.workspaces.EXPECT().List(gomock.Any()).Return(nil, nil)

	got, err := d.svc.SetDefaults(context.Background(), map[domain.RetentionCategory]int{domain.RetentionInactiveContacts: 365})
	require.NoError(t, err)
	require.NotNil(t, got.Pending, "switching contacts on waits")
	assert.Equal(t, 0, got.Pending.Categories[domain.RetentionMessageHistory], "left out: back to off")
	var back domain.RetentionDefaults
	require.NoError(t, json.Unmarshal([]byte(saved), &back))
	assert.Equal(t, 0, back.ResolvedDefaults(d.now.Add(domain.RetentionPendingDelay))[domain.RetentionMessageHistory])
	assert.Equal(t, 365, back.ResolvedDefaults(d.now)[domain.RetentionMessageHistory], "the current defaults hold until then")
}

// Any member reads the policy, what is in force, the runs and the event names to pick from.
func TestDataRetentionService_Get(t *testing.T) {
	d := newRetentionTest(t).withNoDefaults()
	d.as("member")
	d.workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(workspaceWith(&domain.DataRetentionSettings{Policy: contactsPolicy(1095)}), nil)
	d.repo.EXPECT().BackfillCompleted(gomock.Any(), "ws").Return(true, nil)
	d.repo.EXPECT().ListRuns(gomock.Any(), "ws", retentionRunsShown).Return(nil, nil)
	d.repo.EXPECT().CustomEventNames(gomock.Any(), "ws", retentionEventNamesShown).Return([]string{"purchase"}, nil)
	view, err := d.svc.Get(context.Background(), "ws")
	require.NoError(t, err)
	assert.Equal(t, 1095, view.InForce[domain.RetentionInactiveContacts])
	assert.Equal(t, 7, view.Defaults[domain.RetentionWebhookDeliveries])
	assert.Equal(t, []string{"purchase"}, view.EventNames)
	assert.NotNil(t, view.Runs, "an empty list, not null")
	assert.True(t, view.BackfillReady)
}

type fakeBackfillTasks struct {
	tasks   []*domain.Task
	updated *domain.Task
	filter  domain.TaskFilter
}

func (f *fakeBackfillTasks) List(_ context.Context, _ string, filter domain.TaskFilter) ([]*domain.Task, int, error) {
	f.filter = filter
	return f.tasks, len(f.tasks), nil
}
func (f *fakeBackfillTasks) Update(_ context.Context, _ string, task *domain.Task) error {
	f.updated = task
	return nil
}

func TestDataRetentionService_RetryBackfill(t *testing.T) {
	t.Run("puts the failed backfill back in the queue", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("owner")
		failure := "connection reset"
		tasks := &fakeBackfillTasks{tasks: []*domain.Task{{ID: "t1", Status: domain.TaskStatusFailed, RetryCount: 10, ErrorMessage: &failure}}}
		d.svc.SetTaskRepository(tasks)
		require.NoError(t, d.svc.RetryBackfill(context.Background(), "ws"))
		assert.Equal(t, []string{domain.DataRetentionBackfillTaskType}, tasks.filter.Type)
		require.NotNil(t, tasks.updated)
		assert.Equal(t, domain.TaskStatusPending, tasks.updated.Status)
		assert.Zero(t, tasks.updated.RetryCount)
		assert.Nil(t, tasks.updated.ErrorMessage)
		assert.Equal(t, d.now, *tasks.updated.NextRunAfter)
	})

	t.Run("nothing failed: a validation error", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("owner")
		d.svc.SetTaskRepository(&fakeBackfillTasks{})
		var validation domain.ValidationError
		assert.ErrorAs(t, d.svc.RetryBackfill(context.Background(), "ws"), &validation)
	})

	t.Run("owners only", func(t *testing.T) {
		d := newRetentionTest(t).withNoDefaults()
		d.as("member")
		d.svc.SetTaskRepository(&fakeBackfillTasks{})
		var unauthorized *domain.ErrUnauthorized
		assert.ErrorAs(t, d.svc.RetryBackfill(context.Background(), "ws"), &unauthorized)
	})
}

func TestDataRetentionService_EmptyOldMessages(t *testing.T) {
	before := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(id string) domain.OldMessagesPosition {
		return domain.OldMessagesPosition{At: before, ID: id, Passed: true}
	}
	boom := errors.New("boom")

	t.Run("goes on past the messages that wait, to the last one", func(t *testing.T) {
		d := newRetentionTest(t)
		gomock.InOrder(
			d.repo.EXPECT().EmptyOldMessages(gomock.Any(), "ws", before, domain.OldMessagesPosition{}, retentionCategoryBatch).Return(int64(0), at("a"), true, nil),
			d.repo.EXPECT().EmptyOldMessages(gomock.Any(), "ws", before, at("a"), retentionCategoryBatch).Return(int64(7), at("b"), false, nil))
		got := d.svc.emptyOldMessages(context.Background(), "ws", before, domain.RetentionCategoryResult{})
		assert.Equal(t, domain.RetentionCategoryResult{Affected: 7}, got)
	})
	t.Run("stops at the budget, and says so", func(t *testing.T) {
		d := newRetentionTest(t)
		runs := 0
		d.repo.EXPECT().EmptyOldMessages(gomock.Any(), "ws", before, gomock.Any(), retentionCategoryBatch).DoAndReturn(
			func(context.Context, string, time.Time, domain.OldMessagesPosition, int) (int64, domain.OldMessagesPosition, bool, error) {
				runs++
				return 0, at("a"), true, nil
			}).AnyTimes()
		assert.True(t, d.svc.emptyOldMessages(context.Background(), "ws", before, domain.RetentionCategoryResult{}).Remaining, "messages that wait count too")
		assert.Equal(t, retentionCategoryBudget, runs*retentionCategoryBatch)
	})
	t.Run("an error keeps what was done", func(t *testing.T) {
		d := newRetentionTest(t)
		d.repo.EXPECT().EmptyOldMessages(gomock.Any(), "ws", before, gomock.Any(), gomock.Any()).Return(int64(3), at("a"), true, nil)
		d.repo.EXPECT().EmptyOldMessages(gomock.Any(), "ws", before, at("a"), gomock.Any()).Return(int64(0), at("a"), false, boom)
		got := d.svc.emptyOldMessages(context.Background(), "ws", before, domain.RetentionCategoryResult{})
		assert.EqualValues(t, 3, got.Affected)
		assert.Contains(t, got.Error, "boom")
	})
	t.Run("a server that stops", func(t *testing.T) {
		d := newRetentionTest(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		assert.True(t, d.svc.emptyOldMessages(ctx, "ws", before, domain.RetentionCategoryResult{}).Remaining)
	})
}
