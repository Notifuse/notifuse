package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/geoip"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/ratelimiter"
)

type fakeGeoLookup struct {
	result geoip.Result
	err    error
	calls  int
}

func (f *fakeGeoLookup) Lookup(string) (geoip.Result, error) {
	f.calls++
	return f.result, f.err
}

func newWebAnalyticsServiceForTest(t *testing.T, settings *domain.WebAnalyticsSettings) (*WebAnalyticsService, *mocks.MockWorkspaceRepository, *mocks.MockWebAnalyticsRepository, *fakeGeoLookup) {
	t.Helper()
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	webRepo := mocks.NewMockWebAnalyticsRepository(ctrl)
	geo := &fakeGeoLookup{}

	if settings != nil {
		workspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").
			Return(&domain.Workspace{ID: "ws1", Settings: domain.WorkspaceSettings{WebAnalytics: settings}}, nil).
			Times(1) // the 60s cache must absorb repeat lookups
	}

	// Every successful flush projects now, and these tests set their own
	// FlushBatch expectations; this is a different method, so it cannot shadow
	// them.
	webRepo.EXPECT().ProjectContactNavigation(gomock.Any(), gomock.Any(), gomock.Any()).
		Return(nil).AnyTimes()
	buffer := NewWebAnalyticsBuffer(webRepo, logger.NewLogger(), WebAnalyticsBufferConfig{})
	svc := NewWebAnalyticsService(workspaceRepo, nil, buffer, geo, mocks.NewMockAuthService(ctrl), mocks.NewMockTaskRepository(ctrl), nil, logger.NewLogger())
	return svc, workspaceRepo, webRepo, geo
}

func webTrackTestPayload(t *testing.T, receivedAt time.Time) *domain.WebTrackPayload {
	t.Helper()
	sentAt := receivedAt.UnixMilli()
	return &domain.WebTrackPayload{
		WorkspaceID: "ws1",
		SessionID:   testUUIDv7At(receivedAt.Add(-time.Minute)),
		Seq:         1,
		CreatedAt:   receivedAt.Add(-time.Minute).UnixMilli(),
		UpdatedAt:   receivedAt.UnixMilli(),
		SentAt:      &sentAt,
		Attributes:  &domain.WebSessionAttributes{LandingPage: "https://shop.example.com/"},
		Actions: []domain.WebTrackAction{
			{Type: "pageview", Path: "/", PageNumber: 1, Duration: 500,
				EnteredAt: receivedAt.Add(-time.Minute).UnixMilli(), ExitedAt: receivedAt.UnixMilli()},
		},
	}
}

func TestWebAnalyticsServiceTrack(t *testing.T) {
	receivedAt := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	meta := domain.WebRequestMeta{
		Origin:     "https://shop.example.com",
		UserAgent:  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/126.0",
		ClientIP:   "203.0.113.10",
		ReceivedAt: receivedAt,
	}

	t.Run("happy path buffers the beat and caches workspace settings", func(t *testing.T) {
		svc, _, _, geo := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: true, GeoEnabled: true})

		require.NoError(t, svc.Track(context.Background(), webTrackTestPayload(t, receivedAt), meta))
		assert.Equal(t, 1, svc.buffer.PendingSessions("ws1"))
		assert.Equal(t, 1, geo.calls)

		// Second beat: GetByID must NOT be called again (Times(1) enforces it).
		payload := webTrackTestPayload(t, receivedAt)
		payload.Seq = 2
		require.NoError(t, svc.Track(context.Background(), payload, meta))
	})

	t.Run("disabled feature drops silently", func(t *testing.T) {
		svc, _, _, _ := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: false})
		require.NoError(t, svc.Track(context.Background(), webTrackTestPayload(t, receivedAt), meta))
		assert.Zero(t, svc.buffer.PendingSessions("ws1"))
	})

	t.Run("unknown workspace drops silently and caches the miss", func(t *testing.T) {
		svc, workspaceRepo, _, _ := newWebAnalyticsServiceForTest(t, nil)
		workspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(nil, errors.New("not found")).Times(1)

		require.NoError(t, svc.Track(context.Background(), webTrackTestPayload(t, receivedAt), meta))
		require.NoError(t, svc.Track(context.Background(), webTrackTestPayload(t, receivedAt), meta))
		assert.Zero(t, svc.buffer.PendingSessions("ws1"))
	})

	t.Run("allowed domains: origin wildcard matrix", func(t *testing.T) {
		settings := &domain.WebAnalyticsSettings{Enabled: true, AllowedDomains: []string{"*.example.com"}}

		cases := []struct {
			name     string
			meta     domain.WebRequestMeta
			buffered int
		}{
			{"subdomain origin allowed", domain.WebRequestMeta{Origin: "https://shop.example.com", ReceivedAt: receivedAt}, 1},
			{"apex origin allowed", domain.WebRequestMeta{Origin: "https://example.com", ReceivedAt: receivedAt}, 1},
			{"foreign origin rejected silently", domain.WebRequestMeta{Origin: "https://evil.io", ReceivedAt: receivedAt}, 0},
			{"referer fallback when origin missing", domain.WebRequestMeta{Referer: "https://app.example.com/page", ReceivedAt: receivedAt}, 1},
			{"no origin nor referer rejected", domain.WebRequestMeta{ReceivedAt: receivedAt}, 0},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				svc, _, _, _ := newWebAnalyticsServiceForTest(t, settings)
				require.NoError(t, svc.Track(context.Background(), webTrackTestPayload(t, receivedAt), tc.meta))
				assert.Equal(t, tc.buffered, svc.buffer.PendingSessions("ws1"))
			})
		}
	})

	t.Run("invalid payload returns the typed error", func(t *testing.T) {
		svc, _, _, _ := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: true})
		payload := webTrackTestPayload(t, receivedAt)
		payload.SessionID = "not-a-uuid"

		err := svc.Track(context.Background(), payload, meta)
		var invalid *ErrWebTrackInvalidPayload
		require.ErrorAs(t, err, &invalid)
		assert.Zero(t, svc.buffer.PendingSessions("ws1"))
	})

	t.Run("empty actions accepted without buffering", func(t *testing.T) {
		svc, _, _, _ := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: true})
		payload := webTrackTestPayload(t, receivedAt)
		payload.Actions = nil
		require.NoError(t, svc.Track(context.Background(), payload, meta))
		assert.Zero(t, svc.buffer.PendingSessions("ws1"))
	})

	t.Run("request user agent fills missing attribute", func(t *testing.T) {
		svc, _, webRepo, _ := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: true})
		payload := webTrackTestPayload(t, receivedAt)
		payload.Attributes.UserAgent = ""

		require.NoError(t, svc.Track(context.Background(), payload, meta))

		webRepo.EXPECT().FlushBatch(gomock.Any(), "ws1", gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, sessions []*domain.WebSession, _ []*domain.WebPage, _ []*domain.WebGoal) error {
				require.Len(t, sessions, 1)
				assert.Equal(t, meta.UserAgent, sessions[0].UserAgent)
				// The SDK parses device/browser/OS in the browser (Client
				// Hints); the server no longer re-parses the UA string, so a
				// payload without those fields yields the defaults.
				assert.Equal(t, "Unknown", sessions[0].OS)
				assert.Equal(t, "desktop", sessions[0].Device)
				return nil
			})
		svc.buffer.FlushAll(context.Background())
	})

	t.Run("geo lookup errors degrade to empty geo", func(t *testing.T) {
		svc, _, webRepo, geo := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: true, GeoEnabled: true})
		geo.err = errors.New("mmdb corrupted")

		require.NoError(t, svc.Track(context.Background(), webTrackTestPayload(t, receivedAt), meta))

		webRepo.EXPECT().FlushBatch(gomock.Any(), "ws1", gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, sessions []*domain.WebSession, _ []*domain.WebPage, _ []*domain.WebGoal) error {
				assert.Empty(t, sessions[0].Country)
				return nil
			})
		svc.buffer.FlushAll(context.Background())
	})

	t.Run("cache invalidation forces a fresh workspace read", func(t *testing.T) {
		svc, workspaceRepo, _, _ := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: true})
		require.NoError(t, svc.Track(context.Background(), webTrackTestPayload(t, receivedAt), meta))

		svc.InvalidateWorkspaceCache("ws1")
		workspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").
			Return(&domain.Workspace{ID: "ws1", Settings: domain.WorkspaceSettings{WebAnalytics: &domain.WebAnalyticsSettings{Enabled: false}}}, nil).
			Times(1)
		require.NoError(t, svc.Track(context.Background(), webTrackTestPayload(t, receivedAt), meta))
	})
}

// newWebAnalyticsIdentityService builds the service with the collaborators the
// identify() path actually uses: a contact repository and a rate limiter.
// newWebAnalyticsServiceForTest passes nil for both, which is why the identity
// path had no unit coverage at all before contact creation was added to it.
func newWebAnalyticsIdentityService(t *testing.T, settings *domain.WebAnalyticsSettings, secretKey string) (*WebAnalyticsService, *mocks.MockContactRepository, *ratelimiter.RateLimiter, *WebAnalyticsBuffer, *stampedIdentity) {
	t.Helper()
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").
		Return(&domain.Workspace{ID: "ws1", Settings: domain.WorkspaceSettings{
			WebAnalytics: settings,
			SecretKey:    secretKey,
		}}, nil).AnyTimes()

	contactRepo := mocks.NewMockContactRepository(ctrl)
	limiter := ratelimiter.NewRateLimiter()
	limiter.SetPolicy(webIdentifyEmailLimit, 1000, time.Minute)
	limiter.SetPolicy(webIdentifyIPLimit, 1000, time.Minute)
	limiter.SetPolicy(webIdentifyCreateLimit, 1000, time.Minute)

	// Capture what actually reached the buffer. Without this the "costs the
	// identity, never the beat" subtests can only assert the second half — and a
	// resolveContactIdentity that returned the email even when creation failed
	// would pass every one of them.
	stamped := &stampedIdentity{}
	webRepo := mocks.NewMockWebAnalyticsRepository(ctrl)
	webRepo.EXPECT().FlushBatch(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, sessions []*domain.WebSession, _ []*domain.WebPage, _ []*domain.WebGoal) error {
			for _, session := range sessions {
				stamped.sessions = append(stamped.sessions, session)
			}
			return nil
		}).AnyTimes()
	// The projection now runs on every flush — there is no opt-in to withhold it.
	webRepo.EXPECT().ProjectContactNavigation(gomock.Any(), gomock.Any(), gomock.Any()).
		Return(nil).AnyTimes()
	buffer := NewWebAnalyticsBuffer(webRepo, logger.NewLogger(), WebAnalyticsBufferConfig{})

	svc := NewWebAnalyticsService(workspaceRepo, contactRepo, buffer, &fakeGeoLookup{},
		mocks.NewMockAuthService(ctrl), mocks.NewMockTaskRepository(ctrl), limiter, logger.NewLogger())
	return svc, contactRepo, limiter, buffer, stamped
}

// stampedIdentity records the sessions handed to the repository so a test can
// assert whether the beat carried an identity.
type stampedIdentity struct {
	sessions []*domain.WebSession
}

// only returns the single session this beat produced, failing loudly rather than
// silently asserting against nothing.
func (s *stampedIdentity) only(t *testing.T) *domain.WebSession {
	t.Helper()
	require.Len(t, s.sessions, 1, "expected exactly one session to reach the repository")
	return s.sessions[0]
}

// webTestContactID is the id of the contact these tests identify a beat as.
const webTestContactID = "00000000-0000-4000-8000-000000000001"

// expectContactCreatedByBeat arms the two reads of a beat that creates its
// contact: the lookup that finds nobody at the address, then the read that
// brings back the id the database gave the new contact.
func expectContactCreatedByBeat(repo *mocks.MockContactRepository, email string) {
	missing := repo.EXPECT().GetContactByEmail(gomock.Any(), "ws1", email).
		Return(nil, domain.ErrContactNotFound).Times(1)
	repo.EXPECT().GetContactByEmail(gomock.Any(), "ws1", email).
		Return(&domain.Contact{ID: webTestContactID, Email: email}, nil).Times(1).After(missing)
}

// TestWebAnalyticsIdentityCreatesContact covers the reversal of the original
// "known contacts only" gate: a signature proves the customer's own server
// vouched for the address, so an address it names becomes a contact.
//
// Every failure mode here must cost the IDENTITY at most, never the beat — a
// visitor's pageview is not the customer's to lose over a throttle or a database
// blip.
func TestWebAnalyticsIdentityCreatesContact(t *testing.T) {
	const secretKey = "workspace-secret-key-for-identify"
	settings := &domain.WebAnalyticsSettings{Enabled: true, Filters: domain.DefaultWebFilters()}
	receivedAt := time.Now().UTC()

	identifiedPayload := func(t *testing.T, email string) *domain.WebTrackPayload {
		t.Helper()
		payload := webTrackTestPayload(t, receivedAt)
		hmac := domain.ComputeWebIdentifyHMAC(email, secretKey)
		payload.ContactEmail = &email
		payload.ContactEmailHMAC = &hmac
		return payload
	}

	t.Run("an unknown verified address is created and identifies the beat", func(t *testing.T) {
		svc, contactRepo, _, buffer, stamped := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := identifiedPayload(t, "visitor@example.com")

		expectContactCreatedByBeat(contactRepo, "visitor@example.com")
		var created *domain.Contact
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), "ws1", gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, c *domain.Contact) (bool, error) {
				created = c
				return true, nil
			}).Times(1)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))
		require.NotNil(t, created, "the address must be created, not dropped")
		assert.Equal(t, "visitor@example.com", created.Email)

		buffer.FlushAll(context.Background())
		session := stamped.only(t)
		require.NotNil(t, session.ContactEmail, "the beat must carry the identity it just created")
		assert.Equal(t, "visitor@example.com", *session.ContactEmail)
		require.NotNil(t, session.ContactID, "and the id the database gave the contact")
		assert.Equal(t, webTestContactID, *session.ContactID)
	})

	t.Run("an existing contact is never modified", func(t *testing.T) {
		svc, contactRepo, _, _, _ := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := identifiedPayload(t, "known@example.com")

		contactRepo.EXPECT().GetContactByEmail(gomock.Any(), "ws1", "known@example.com").
			Return(&domain.Contact{ID: webTestContactID, Email: "known@example.com"}, nil).Times(1)
		// No CreateContactIfAbsent and no UpsertContact expectation: gomock fails
		// the test if either is called. A beat must never rewrite a stored profile.

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))
	})

	t.Run("a throttled creation costs the identity, never the beat", func(t *testing.T) {
		svc, contactRepo, limiter, buffer, stamped := newWebAnalyticsIdentityService(t, settings, secretKey)
		limiter.SetPolicy(webIdentifyCreateLimit, 0, time.Minute)
		payload := identifiedPayload(t, "flood@example.com")

		contactRepo.EXPECT().GetContactByEmail(gomock.Any(), "ws1", "flood@example.com").
			Return(nil, domain.ErrContactNotFound).AnyTimes()
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}),
			"a throttle must not turn into a rejected beat the SDK would retry")

		buffer.FlushAll(context.Background())
		assert.Nil(t, stamped.only(t).ContactEmail,
			"a session must never be stamped with an address the database does not hold")
	})

	t.Run("a failed creation does not identify the session", func(t *testing.T) {
		svc, contactRepo, _, buffer, stamped := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := identifiedPayload(t, "broken@example.com")

		contactRepo.EXPECT().GetContactByEmail(gomock.Any(), "ws1", "broken@example.com").
			Return(nil, domain.ErrContactNotFound).Times(1)
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), "ws1", gomock.Any()).
			Return(false, errors.New("connection reset")).Times(1)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))

		buffer.FlushAll(context.Background())
		assert.Nil(t, stamped.only(t).ContactEmail,
			"a failed create must leave the session anonymous, not name a contact that does not exist")
	})

	t.Run("an over-long seed field is dropped rather than failing the insert", func(t *testing.T) {
		// contacts.language is VARCHAR(50) and nothing upstream bounds the
		// browser's reported language, so storing it verbatim would make the
		// INSERT fail — and because the contact is then never created, every
		// later beat from that visitor retries and fails identically. A silent,
		// permanent identity outage for one address, in exchange for a field.
		svc, contactRepo, _, buffer, stamped := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := identifiedPayload(t, "verbose@example.com")
		payload.Attributes.Language = strings.Repeat("x", 51)
		// Note this is rejected by the supported-language allowlist, not by a
		// width check — there is no longer a width check for language, and a
		// test that passes for a reason other than its name is worth naming.
		payload.Attributes.Timezone = "Europe/Paris"

		expectContactCreatedByBeat(contactRepo, "verbose@example.com")
		var created *domain.Contact
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), "ws1", gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, c *domain.Contact) (bool, error) {
				created = c
				return true, nil
			}).Times(1)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))
		require.NotNil(t, created)
		assert.Nil(t, created.Language, "an unstorable language must be dropped, not truncated or passed through")
		require.NotNil(t, created.Timezone, "the fields that do fit are still seeded")
		assert.Equal(t, "Europe/Paris", created.Timezone.String)

		buffer.FlushAll(context.Background())
		session := stamped.only(t)
		require.NotNil(t, session.ContactEmail, "the visitor is still identified")
	})

	t.Run("a regional language tag keeps its region when the product supports it", func(t *testing.T) {
		// SupportedLanguages carries both "pt" and "pt-BR". Cutting at the hyphen
		// unconditionally stored "pt", which no pt-BR template translation can
		// ever match — the exact failure the seeding exists to avoid.
		svc, contactRepo, _, _, _ := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := identifiedPayload(t, "brasileira@example.com")
		payload.Attributes.Language = "pt-BR"

		expectContactCreatedByBeat(contactRepo, "brasileira@example.com")
		var created *domain.Contact
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), "ws1", gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, c *domain.Contact) (bool, error) {
				created = c
				return true, nil
			}).Times(1)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))
		require.NotNil(t, created)
		require.NotNil(t, created.Language)
		assert.Equal(t, "pt-BR", created.Language.String)
	})

	t.Run("an unsupported language is dropped rather than stored", func(t *testing.T) {
		svc, contactRepo, _, _, _ := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := identifiedPayload(t, "klingon@example.com")
		payload.Attributes.Language = "tlh"

		expectContactCreatedByBeat(contactRepo, "klingon@example.com")
		var created *domain.Contact
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), "ws1", gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, c *domain.Contact) (bool, error) {
				created = c
				return true, nil
			}).Times(1)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))
		require.NotNil(t, created)
		assert.Nil(t, created.Language)
	})

	t.Run("a timezone that is not a real zone is dropped", func(t *testing.T) {
		// "Local" is what time.LoadLocation accepts and an allowlist does not: it
		// is not a zone, it is whatever the server's own is. Stored on a contact
		// it would be a name nothing else in the product recognises — the
		// console's picker, the send-time scheduler and every template that
		// formats a date all expect an IANA name.
		svc, contactRepo, _, _, _ := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := identifiedPayload(t, "zoned@example.com")
		payload.Attributes.Timezone = "Local"

		expectContactCreatedByBeat(contactRepo, "zoned@example.com")
		var created *domain.Contact
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), "ws1", gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, c *domain.Contact) (bool, error) {
				created = c
				return true, nil
			}).Times(1)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))
		require.NotNil(t, created)
		assert.Nil(t, created.Timezone, "a name the allowlist rejects must not reach the contact")
	})

	t.Run("a real IANA timezone is kept", func(t *testing.T) {
		// The counterpart, so the guard cannot pass by rejecting everything.
		svc, contactRepo, _, _, _ := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := identifiedPayload(t, "parisian@example.com")
		payload.Attributes.Timezone = "Europe/Paris"

		expectContactCreatedByBeat(contactRepo, "parisian@example.com")
		var created *domain.Contact
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), "ws1", gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, c *domain.Contact) (bool, error) {
				created = c
				return true, nil
			}).Times(1)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))
		require.NotNil(t, created)
		require.NotNil(t, created.Timezone)
		assert.Equal(t, "Europe/Paris", created.Timezone.String)
	})

	t.Run("a forged signature creates nothing and never reaches the database", func(t *testing.T) {
		svc, contactRepo, _, buffer, stamped := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := identifiedPayload(t, "victim@example.com")
		forged := "00000000000000000000000000000000000000000000000000000000000000ff"
		payload.ContactEmailHMAC = &forged

		contactRepo.EXPECT().GetContactByEmail(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))

		buffer.FlushAll(context.Background())
		assert.Nil(t, stamped.only(t).ContactEmail, "a forged signature must not identify anyone")
	})
}

// TestWebAnalyticsIdentityFromEmailLink covers the identity a tracked link of an
// email carries. A link of an email sent to a contact since 46.0 names that
// contact: the visit is the contact's whatever address it holds when the link
// is opened, and nobody's once the contact is gone. A link sent before names an
// address, and identifies whoever holds it.
func TestWebAnalyticsIdentityFromEmailLink(t *testing.T) {
	const secretKey = "workspace-secret-key-for-identify"
	settings := &domain.WebAnalyticsSettings{Enabled: true, Filters: domain.DefaultWebFilters()}
	receivedAt := time.Now().UTC()

	linkPayload := func(t *testing.T, email, contactID string) *domain.WebTrackPayload {
		t.Helper()
		token, err := domain.BuildWebIdentifyToken(email, contactID, secretKey, domain.WebIdentifyTokenTTL, receivedAt)
		require.NoError(t, err)
		payload := webTrackTestPayload(t, receivedAt)
		payload.IdentifyToken = &token
		return payload
	}

	t.Run("a link that names a contact identifies it at the address it holds now", func(t *testing.T) {
		svc, contactRepo, _, buffer, stamped := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := linkPayload(t, "old@example.com", webTestContactID)

		// The contact changed address after the email was sent.
		contactRepo.EXPECT().GetContactByID(gomock.Any(), "ws1", webTestContactID).
			Return(&domain.Contact{ID: webTestContactID, Email: "new@example.com"}, nil).Times(1)
		// Nobody is looked up, and nobody created, at the address the email went to.
		contactRepo.EXPECT().GetContactByEmail(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))

		buffer.FlushAll(context.Background())
		session := stamped.only(t)
		require.NotNil(t, session.ContactID)
		assert.Equal(t, webTestContactID, *session.ContactID)
		require.NotNil(t, session.ContactEmail)
		assert.Equal(t, "new@example.com", *session.ContactEmail)
	})

	t.Run("a link that names a contact that is gone identifies nobody and creates nobody", func(t *testing.T) {
		svc, contactRepo, _, buffer, stamped := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := linkPayload(t, "gone@example.com", webTestContactID)

		contactRepo.EXPECT().GetContactByID(gomock.Any(), "ws1", webTestContactID).
			Return(nil, domain.ErrContactNotFound).Times(1)
		// Not the holder of the address either: another contact may hold it now.
		contactRepo.EXPECT().GetContactByEmail(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}),
			"the visit is still recorded, anonymous")

		buffer.FlushAll(context.Background())
		session := stamped.only(t)
		assert.Nil(t, session.ContactID)
		assert.Nil(t, session.ContactEmail)
	})

	t.Run("a link sent before 46.0 identifies the holder of its address", func(t *testing.T) {
		svc, contactRepo, _, buffer, stamped := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := linkPayload(t, "holder@example.com", "")

		contactRepo.EXPECT().GetContactByEmail(gomock.Any(), "ws1", "holder@example.com").
			Return(&domain.Contact{ID: webTestContactID, Email: "holder@example.com"}, nil).Times(1)
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))

		buffer.FlushAll(context.Background())
		session := stamped.only(t)
		require.NotNil(t, session.ContactID)
		assert.Equal(t, webTestContactID, *session.ContactID)
		require.NotNil(t, session.ContactEmail)
		assert.Equal(t, "holder@example.com", *session.ContactEmail)
	})

	t.Run("a link sent before 46.0 to an address nobody holds creates its contact, as a signed identify does", func(t *testing.T) {
		svc, contactRepo, _, buffer, stamped := newWebAnalyticsIdentityService(t, settings, secretKey)
		payload := linkPayload(t, "nobody@example.com", "")

		expectContactCreatedByBeat(contactRepo, "nobody@example.com")
		contactRepo.EXPECT().CreateContactIfAbsent(gomock.Any(), "ws1", gomock.Any()).Return(true, nil).Times(1)

		require.NoError(t, svc.Track(context.Background(), payload, domain.WebRequestMeta{ReceivedAt: receivedAt}))

		buffer.FlushAll(context.Background())
		session := stamped.only(t)
		require.NotNil(t, session.ContactID)
		assert.Equal(t, webTestContactID, *session.ContactID)
	})
}

// unstorableStrings returns the path of every string reachable from v that
// PostgreSQL would refuse to store: one holding a NUL byte, or one that is not
// valid UTF-8. It visits struct fields, pointers, slices, and map keys and
// values, walking the rows instead of naming their fields, so a column added
// later is checked too.
func unstorableStrings(v reflect.Value, path string) []string {
	var found []string
	switch v.Kind() {
	case reflect.String:
		if strings.IndexByte(v.String(), 0) >= 0 || !utf8.ValidString(v.String()) {
			found = append(found, path)
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			found = unstorableStrings(v.Elem(), path)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if field := v.Type().Field(i); field.IsExported() {
				found = append(found, unstorableStrings(v.Field(i), path+"."+field.Name)...)
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			found = append(found, unstorableStrings(v.Index(i), fmt.Sprintf("%s[%d]", path, i))...)
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			entry := fmt.Sprintf("%s[%q]", path, iter.Key())
			found = append(found, unstorableStrings(iter.Key(), entry+" key")...)
			found = append(found, unstorableStrings(iter.Value(), entry)...)
		}
	}
	return found
}

// TestWebAnalyticsServiceTrackKeepsNULOutOfTheBuffer sends a NUL in every kind
// of string a beat can bring through the real Track, then checks every string of
// every row the buffer hands the repository. PostgreSQL stores U+0000 in neither
// text nor jsonb, and the flush writes the whole workspace batch in one
// transaction, so one such string used to cost every other visitor in it.
func TestWebAnalyticsServiceTrackKeepsNULOutOfTheBuffer(t *testing.T) {
	receivedAt := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)

	t.Run("the walker finds a NUL or a byte that is not UTF-8 wherever a row can hold one", func(t *testing.T) {
		// Without this the assertions below could pass on a walker that never
		// looked.
		email := "vis\x00itor@example.com"
		for _, row := range []interface{}{
			[]*domain.WebSession{{UTMSource: "goo\x00gle"}},
			[]*domain.WebSession{{ContactEmail: &email}},
			[]*domain.WebPage{{Path: "/\x00"}},
			[]*domain.WebGoal{{Properties: map[string]string{"pl\x00an": "pro"}}},
			[]*domain.WebGoal{{Properties: map[string]string{"plan": "pro\x00"}}},
			[]*domain.WebSession{{LandingPath: "/caf\xc3"}},
			[]*domain.WebPage{{SessionID: "\xff"}},
			[]*domain.WebGoal{{Properties: map[string]string{"pl\xffan": "pro"}}},
		} {
			assert.NotEmpty(t, unstorableStrings(reflect.ValueOf(row), "rows"), "%#v", row)
		}
		assert.Empty(t, unstorableStrings(reflect.ValueOf([]*domain.WebGoal{{GoalName: "signup", Path: "/café", Properties: map[string]string{"plan": "pro"}}}), "rows"))
	})

	t.Run("no string a beat carries reaches the repository with a NUL", func(t *testing.T) {
		svc, _, webRepo, _ := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: true, Filters: domain.DefaultWebFilters()})

		payload := webTrackTestPayload(t, receivedAt)
		attrs := reflect.ValueOf(payload.Attributes).Elem()
		for i := 0; i < attrs.NumField(); i++ {
			if attrs.Field(i).Kind() == reflect.String {
				attrs.Field(i).SetString("a\x00b")
			}
		}
		// A percent-encoded NUL is ordinary URL text that enrichment decodes to
		// the byte, and an empty user_agent sends enrichment to the header.
		payload.Attributes.LandingPage = "https://shop.example.com/sp%00ring\x00"
		payload.Attributes.Referrer = "https://news.example.org/a%00b"
		payload.Attributes.UserAgent = ""
		payload.SDKVersion = "1.0\x00"
		payload.Dimensions = map[string]string{"custom_1": "vari\x00ant"}
		ts := receivedAt.UnixMilli()
		goal := func(name, path string, tsOffset int64, props map[string]string) domain.WebTrackAction {
			return domain.WebTrackAction{Type: domain.WebActionTypeGoal, Name: name, GoalType: domain.GoalTypeLead,
				Path: path, PageNumber: 1, Timestamp: ts + tsOffset, Properties: props}
		}
		payload.Actions = append(payload.Actions,
			domain.WebTrackAction{Type: domain.WebActionTypePageview, Path: "/pri\x00cing", PageNumber: 2},
			goal("signup", "/", 0, map[string]string{"plan": "pro"}),
			goal("sign\x00up", "/", 1, nil),
			goal("lead", "/check\x00out", 2, nil),
			goal("purchase", "/", 3, map[string]string{"plan": "pro\x00"}),
			goal("trial", "/", 4, map[string]string{"pl\x00an": "pro"}),
		)
		meta := domain.WebRequestMeta{UserAgent: "Mozilla\x00/5.0", ReceivedAt: receivedAt}

		require.NoError(t, svc.Track(context.Background(), payload, meta))

		var sessions []*domain.WebSession
		var pages []*domain.WebPage
		var goals []*domain.WebGoal
		webRepo.EXPECT().FlushBatch(gomock.Any(), "ws1", gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, s []*domain.WebSession, p []*domain.WebPage, g []*domain.WebGoal) error {
				sessions, pages, goals = s, p, g
				return nil
			}).Times(1)
		svc.buffer.FlushAll(context.Background())

		assert.Empty(t, unstorableStrings(reflect.ValueOf(sessions), "sessions"))
		assert.Empty(t, unstorableStrings(reflect.ValueOf(pages), "pages"))
		assert.Empty(t, unstorableStrings(reflect.ValueOf(goals), "goals"))

		require.Len(t, pages, 1, "the pageview carrying a NUL is dropped, the clean one kept")
		assert.Equal(t, "/", pages[0].Path)
		require.Len(t, goals, 1, "every goal carrying a NUL is dropped, the clean one kept")
		assert.Equal(t, "signup", goals[0].GoalName)
		assert.Equal(t, map[string]string{"plan": "pro"}, goals[0].Properties)

		require.Len(t, sessions, 1)
		session := sessions[0]
		assert.Equal(t, "https://shop.example.com/sp%00ring", session.LandingPage)
		assert.Equal(t, "/sp%00ring", session.LandingPath, "the decoded path keeps the NUL written as the URL wrote it")
		assert.Equal(t, "/a%00b", session.ReferrerPath)
		assert.Equal(t, "Mozilla/5.0", session.UserAgent, "a header value is held to the same rule as the body's")
		assert.Equal(t, "1.0", session.SDKVersion)
		assert.Equal(t, "variant", session.Custom1)
		assert.Equal(t, "ab", session.UTMSource)
		assert.Equal(t, "ab", session.Browser)
		assert.Equal(t, 1, session.PageviewCount)
		assert.Equal(t, 1, session.GoalCount)
	})
}

// TestWebAnalyticsServiceTrackKeepsInvalidUTF8OutOfTheBuffer covers the strings
// a beat's JSON body cannot carry invalid but the pipeline produces itself: the
// paths and hosts it percent-decodes, the dimensions it caps, and a user agent
// it takes from the request header. PostgreSQL refuses a byte sequence that is
// not UTF-8 in text and jsonb, and the flush writes the whole workspace batch
// in one transaction.
func TestWebAnalyticsServiceTrackKeepsInvalidUTF8OutOfTheBuffer(t *testing.T) {
	receivedAt := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	svc, _, webRepo, _ := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: true, Filters: domain.DefaultWebFilters()})

	payload := webTrackTestPayload(t, receivedAt)
	// Ordinary URL text that decodes to bytes that are not UTF-8: an old link
	// encoded in Latin-1, a character cut short, a host byte above 0x7F (which
	// lowercasing the host turns into U+FFFD).
	payload.Attributes.LandingPage = "https://shop.example.com/r%E9sum%E9"
	payload.Attributes.Referrer = "https://%FF.example.org/caf%c3"
	// Longer than the cap, with a character across it.
	payload.Attributes.Browser = strings.Repeat("a", 199) + "é"
	payload.Attributes.OS = strings.Repeat("b", 197) + "😀"
	// An empty user_agent sends enrichment to the header, and a header can
	// carry bytes a JSON body cannot.
	payload.Attributes.UserAgent = ""
	payload.Actions = append(payload.Actions, domain.WebTrackAction{Type: domain.WebActionTypeGoal, Name: "signup",
		GoalType: domain.GoalTypeLead, Path: "/", PageNumber: 1, Timestamp: receivedAt.UnixMilli()})
	meta := domain.WebRequestMeta{UserAgent: "Mozilla/5.0 (\xff\xfe)", ReceivedAt: receivedAt}

	require.NoError(t, svc.Track(context.Background(), payload, meta))

	var sessions []*domain.WebSession
	var pages []*domain.WebPage
	var goals []*domain.WebGoal
	webRepo.EXPECT().FlushBatch(gomock.Any(), "ws1", gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, s []*domain.WebSession, p []*domain.WebPage, g []*domain.WebGoal) error {
			sessions, pages, goals = s, p, g
			return nil
		}).Times(1)
	svc.buffer.FlushAll(context.Background())

	assert.Empty(t, unstorableStrings(reflect.ValueOf(sessions), "sessions"))
	assert.Empty(t, unstorableStrings(reflect.ValueOf(pages), "pages"))
	assert.Empty(t, unstorableStrings(reflect.ValueOf(goals), "goals"))

	require.Len(t, sessions, 1)
	session := sessions[0]
	assert.Equal(t, "/r%E9sum%E9", session.LandingPath, "the bytes stay written as the URL wrote them")
	assert.Equal(t, "�.example.org", session.ReferrerDomain)
	assert.Equal(t, "/caf%C3", session.ReferrerPath)
	assert.Equal(t, strings.Repeat("a", 199), session.Browser, "capped where the character starts")
	assert.Equal(t, strings.Repeat("b", 197), session.OS)
	assert.Equal(t, "Mozilla/5.0 (%FF%FE)", session.UserAgent, "a header value is held to the same rule as the body's")
	require.Len(t, goals, 1)
	assert.Equal(t, "/r%E9sum%E9", goals[0].LandingPath, "the goal's attribution snapshot is the same text")
	assert.Equal(t, strings.Repeat("a", 199), goals[0].Browser)
	assert.Equal(t, "Mozilla/5.0 (%FF%FE)", goals[0].UserAgent)
}

// TestWebAnalyticsServiceTrackCapsAUserAgentHeader covers a user agent the body
// limit does not bound: Track takes the user agent from the request header when
// the body has none, a header can be as long as the server reads, and the value
// is copied into the session and every goal row.
func TestWebAnalyticsServiceTrackCapsAUserAgentHeader(t *testing.T) {
	receivedAt := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	svc, _, webRepo, _ := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: true, Filters: domain.DefaultWebFilters()})

	payload := webTrackTestPayload(t, receivedAt)
	payload.Attributes.UserAgent = ""
	payload.Actions = append(payload.Actions, domain.WebTrackAction{Type: domain.WebActionTypeGoal, Name: "signup",
		GoalType: domain.GoalTypeLead, Path: "/", PageNumber: 1, Timestamp: receivedAt.UnixMilli()})
	const product = "Mozilla/5.0 "
	meta := domain.WebRequestMeta{UserAgent: product + strings.Repeat("\xff", 1<<20), ReceivedAt: receivedAt}

	require.NoError(t, svc.Track(context.Background(), payload, meta))

	var sessions []*domain.WebSession
	var goals []*domain.WebGoal
	webRepo.EXPECT().FlushBatch(gomock.Any(), "ws1", gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, s []*domain.WebSession, _ []*domain.WebPage, g []*domain.WebGoal) error {
			sessions, goals = s, g
			return nil
		}).Times(1)
	svc.buffer.FlushAll(context.Background())

	require.Len(t, sessions, 1)
	userAgent := sessions[0].UserAgent
	assert.Equal(t, product+strings.Repeat("%FF", (domain.WebTrackMaxUserAgentBytes-len(product))/3), userAgent,
		"cut to the escapes that fit whole within the cap")
	require.Len(t, goals, 1)
	assert.Equal(t, userAgent, goals[0].UserAgent, "the goal's snapshot is the same capped text")
}

// TestWebAnalyticsServiceTrackBuffersEverySpellingOfASessionIDAsOne sends one
// session's beats under spellings of its id that uuid.Parse accepts. They are
// one session, so they must be one writer: two would put the same rows in one
// statement of the flush, which PostgreSQL refuses for the whole batch.
func TestWebAnalyticsServiceTrackBuffersEverySpellingOfASessionIDAsOne(t *testing.T) {
	receivedAt := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	meta := domain.WebRequestMeta{UserAgent: "Mozilla/5.0", ReceivedAt: receivedAt}
	svc, _, webRepo, _ := newWebAnalyticsServiceForTest(t, &domain.WebAnalyticsSettings{Enabled: true})

	canonical := webTrackTestPayload(t, receivedAt).SessionID
	spellings := []string{canonical, "{" + canonical + "}", "urn:uuid:" + canonical,
		strings.ToUpper(canonical), strings.ReplaceAll(canonical, "-", "")}
	for i, spelling := range spellings {
		payload := webTrackTestPayload(t, receivedAt)
		payload.SessionID = spelling
		payload.Seq = int64(i + 1)
		require.NoError(t, svc.Track(context.Background(), payload, meta), spelling)
	}
	assert.Equal(t, 1, svc.buffer.PendingSessions("ws1"), "one session, one writer")

	webRepo.EXPECT().FlushBatch(gomock.Any(), "ws1", gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, sessions []*domain.WebSession, pages []*domain.WebPage, _ []*domain.WebGoal) error {
			require.Len(t, sessions, 1)
			assert.Equal(t, canonical, sessions[0].ID, "stored in canonical form")
			assert.Equal(t, int64(len(spellings)), sessions[0].BeatSeq, "the latest beat won, whatever its spelling")
			require.Len(t, pages, 1)
			assert.Equal(t, canonical, pages[0].SessionID)
			return nil
		}).Times(1)
	svc.buffer.FlushAll(context.Background())
}

func TestWebSupportedLanguage(t *testing.T) {
	tests := []struct {
		tag  string
		want string
	}{
		{"sk-SK", "sk"},
		{"sk", "sk"},
		{"cs-CZ", "cs"},
		{"cs", "cs"},
		{"pt-BR", "pt-BR"},
		{"fr-FR", "fr"},
		{" de ", "de"},
		{"xx", ""},
		{"xx-SK", ""},
		{"", ""},
	}

	for _, tc := range tests {
		t.Run(tc.tag, func(t *testing.T) {
			assert.Equal(t, tc.want, webSupportedLanguage(tc.tag))
		})
	}
}
