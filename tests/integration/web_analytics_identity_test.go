//go:build integration
// +build integration

package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// TestWebAnalyticsIdentityStickiness locks down how a verified contact email
// attaches to a session, at the database level rather than by asserting on the
// generated SQL string.
//
// The rule is asymmetric on purpose and every half of it matters: a later beat
// that knows the contact must re-stamp the pages and goals that were already
// written anonymously (otherwise identifying someone mid-session loses the
// landing page and any earlier conversion), a later beat that does NOT know the
// contact must not erase it, and a beat carrying a DIFFERENT contact must win
// (a shared browser, a second login).
func TestWebAnalyticsIdentityStickiness(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()

	workspace, err := suite.DataFactory.CreateWorkspace(func(w *domain.Workspace) {
		w.Settings.WebAnalytics = &domain.WebAnalyticsSettings{
			Enabled: true,
			Filters: domain.DefaultWebFilters(),
		}
	})
	require.NoError(t, err)

	buffer := suite.ServerManager.GetApp().GetWebAnalyticsBuffer()
	wsDB, err := suite.DBManager.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)

	now := time.Now().UTC()
	sessionDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	sessionID := waUUIDv7At(now.Add(-6*time.Minute), 0x81)
	ctx := context.Background()

	alice, bob := "alice@example.com", "bob@example.com"
	contactIDs := map[string]string{}
	for _, email := range []string{alice, bob} {
		contact, err := suite.DataFactory.CreateContact(workspace.ID, testutil.WithContactEmail(email))
		require.NoError(t, err)
		require.NotEmpty(t, contact.ID)
		contactIDs[email] = contact.ID
	}

	// beat writes one cumulative snapshot straight through the buffer, which is
	// the same path ingest uses. Driving it here rather than over HTTP keeps this
	// test about the upsert rules alone. An identified beat names its contact by
	// id, with the address the contact holds, as ingest stamps it.
	beat := func(t *testing.T, seq int64, email *string) {
		t.Helper()
		var contactID *string
		if email != nil {
			id := contactIDs[*email]
			contactID = &id
		}
		session := &domain.WebSession{
			SessionDate: sessionDate, ID: sessionID, BeatSeq: seq,
			CreatedAt: now.Add(-6 * time.Minute), UpdatedAt: now,
			PageviewCount: 2, DurationMs: 3000,
			LandingPage:  "https://shop.example.com/landing",
			ContactEmail: email,
			ContactID:    contactID,
		}
		pages := []*domain.WebPage{
			{SessionDate: sessionDate, SessionID: sessionID, PageNumber: 1, BeatSeq: seq,
				Path: "/landing", EnteredAt: now.Add(-6 * time.Minute), ExitedAt: now.Add(-4 * time.Minute),
				DurationMs: 1000, ContactEmail: email, ContactID: contactID},
			{SessionDate: sessionDate, SessionID: sessionID, PageNumber: 2, BeatSeq: seq,
				Path: "/pricing", EnteredAt: now.Add(-4 * time.Minute), ExitedAt: now.Add(-1 * time.Minute),
				DurationMs: 2000, ContactEmail: email, ContactID: contactID},
		}
		goals := []*domain.WebGoal{
			{SessionDate: sessionDate, SessionID: sessionID, GoalName: "signup", ClientTsMs: 4242,
				BeatSeq: seq, GoalAt: now.Add(-2 * time.Minute), GoalValue: 5, ContactEmail: email, ContactID: contactID},
		}
		buffer.Add(workspace.ID, 0, session, pages, goals)
		buffer.FlushAll(ctx)
	}

	// Reads the identity off all three tables at once: the guarantee is that they
	// agree, so asserting only on web_sessions would miss a half-applied rule.
	// The address and the contact id of a row move together: every row names the
	// contact that holds its address, or nobody.
	identities := func(t *testing.T) (session *string, pages []*string, goal *string) {
		t.Helper()
		for _, table := range []string{"web_sessions", "web_pages", "web_goals"} {
			key := "session_id"
			if table == "web_sessions" {
				key = "id"
			}
			var split int
			require.NoError(t, wsDB.QueryRow(`SELECT count(*) FROM `+table+` w WHERE w.`+key+` = $1
				AND w.contact_id IS DISTINCT FROM (SELECT c.id FROM contacts c WHERE c.email = w.contact_email)`,
				sessionID).Scan(&split))
			require.Equal(t, 0, split, "%s: a row's contact id is not the contact that holds its address", table)
		}
		require.NoError(t, wsDB.QueryRow(
			`SELECT contact_email FROM web_sessions WHERE id = $1`, sessionID).Scan(&session))
		rows, err := wsDB.Query(
			`SELECT contact_email FROM web_pages WHERE session_id = $1 ORDER BY page_number`, sessionID)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var e *string
			require.NoError(t, rows.Scan(&e))
			pages = append(pages, e)
		}
		require.NoError(t, rows.Err())
		require.NoError(t, wsDB.QueryRow(
			`SELECT contact_email FROM web_goals WHERE session_id = $1`, sessionID).Scan(&goal))
		return session, pages, goal
	}

	t.Run("an anonymous session stores no identity", func(t *testing.T) {
		beat(t, 1, nil)
		session, pages, goal := identities(t)
		assert.Nil(t, session)
		assert.Equal(t, []*string{nil, nil}, pages)
		assert.Nil(t, goal)
	})

	t.Run("identifying mid-session re-stamps the rows already written", func(t *testing.T) {
		// This is why the SDK re-sends the whole cumulative action list: the
		// landing page and the earlier goal were stored anonymously and must
		// become attributed, not stay orphaned.
		beat(t, 2, &alice)
		session, pages, goal := identities(t)
		require.NotNil(t, session)
		assert.Equal(t, alice, *session)
		for i, p := range pages {
			require.NotNil(t, p, "page %d kept no identity", i+1)
			assert.Equal(t, alice, *p)
		}
		require.NotNil(t, goal)
		assert.Equal(t, alice, *goal)
	})

	t.Run("a later anonymous beat does not erase the identity", func(t *testing.T) {
		// A logout, or simply a beat built before the SDK read its stored
		// identity. Losing the contact here would silently un-attribute a
		// session that had already been linked.
		beat(t, 3, nil)
		session, pages, goal := identities(t)
		require.NotNil(t, session)
		assert.Equal(t, alice, *session)
		for _, p := range pages {
			require.NotNil(t, p)
			assert.Equal(t, alice, *p)
		}
		require.NotNil(t, goal)
		assert.Equal(t, alice, *goal)
	})

	t.Run("a different contact wins", func(t *testing.T) {
		// Shared browser, or a second login in the same session. Sticky must
		// mean "never cleared", not "never changed".
		beat(t, 4, &bob)
		session, pages, goal := identities(t)
		require.NotNil(t, session)
		assert.Equal(t, bob, *session)
		for _, p := range pages {
			require.NotNil(t, p)
			assert.Equal(t, bob, *p)
		}
		require.NotNil(t, goal)
		assert.Equal(t, bob, *goal)
	})
}

// TestWebAnalyticsIdentityCreatesUnknownContact covers the ingest path: a
// verified address that is not held yet becomes a contact.
//
// Only the customer's own server can mint the credential, so an address reaching
// here carries the same authority as an API contact.create call. What the
// signature does not carry is permission to REWRITE a stored profile, which is
// why the create is insert-if-absent and why this test pins "an existing contact
// is left exactly as it was".
//
// The cost is asserted too: erasure stops holding by construction. A deleted
// contact whose browser still holds the credential comes back on its next beat.
// That is the decision, and it is pinned here so it cannot change unnoticed.
func TestWebAnalyticsIdentityCreatesUnknownContact(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()

	workspace, err := suite.DataFactory.CreateWorkspace(func(w *domain.Workspace) {
		w.Settings.WebAnalytics = &domain.WebAnalyticsSettings{
			Enabled: true,
			Filters: domain.DefaultWebFilters(),
		}
	})
	require.NoError(t, err)
	require.NotEmpty(t, workspace.Settings.SecretKey, "the workspace secret is what signs an identity")

	baseURL := suite.ServerManager.GetURL()
	buffer := suite.ServerManager.GetApp().GetWebAnalyticsBuffer()
	wsDB, err := suite.DBManager.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	now := time.Now().UTC()

	identifiedBeat := func(t *testing.T, sessionID, email string, seq int64) {
		t.Helper()
		body, err := json.Marshal(map[string]interface{}{
			"workspace_id":       workspace.ID,
			"session_id":         sessionID,
			"contact_email":      email,
			"contact_email_hmac": domain.ComputeWebIdentifyHMAC(email, workspace.Settings.SecretKey),
			"actions":            []map[string]interface{}{waPageview("/pricing", 1, 1000, 20, now)},
			"attributes": map[string]interface{}{
				"landing_page": "https://shop.example.com/pricing",
				"user_agent":   "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/126.0.0.0 Safari/537.36",
			},
			"created_at":  now.Add(-2 * time.Minute).UnixMilli(),
			"updated_at":  now.UnixMilli(),
			"sent_at":     now.UnixMilli(),
			"sdk_version": "1.0.0",
			"seq":         seq,
		})
		require.NoError(t, err)
		decoded := waCloseAndDecode(t, waPostBeat(t, baseURL, body, nil))
		require.Equal(t, true, decoded["success"], "an identity must never cost the pageview: %v", decoded)
		buffer.FlushAll(context.Background())
	}

	stored := func(t *testing.T, sessionID string) *string {
		t.Helper()
		var email *string
		require.NoError(t, wsDB.QueryRow(
			`SELECT contact_email FROM web_sessions WHERE id = $1`, sessionID).Scan(&email))
		return email
	}

	t.Run("a signed address that is not a contact is created and identifies the session", func(t *testing.T) {
		sessionID := waUUIDv7At(now.Add(-3*time.Minute), 0x91)
		identifiedBeat(t, sessionID, "stranger@example.com", 1)

		got := stored(t, sessionID)
		require.NotNil(t, got, "a verified address must identify the session")
		assert.Equal(t, "stranger@example.com", *got)

		var contacts int
		require.NoError(t, wsDB.QueryRow(
			`SELECT count(*) FROM contacts WHERE email = $1`, "stranger@example.com").Scan(&contacts))
		assert.Equal(t, 1, contacts, "the verified address becomes a contact")

		// The contact.created timeline row is the trigger's work, not the
		// service's — asserting it here is what proves the contact was created
		// through the ordinary path and is visible in the drawer like any other.
		var timelineRows int
		require.NoError(t, wsDB.QueryRow(
			`SELECT count(*) FROM contact_timeline WHERE contact_id = (SELECT id FROM contacts WHERE email = $1) AND kind = 'contact.created'`,
			"stranger@example.com").Scan(&timelineRows))
		assert.Equal(t, 1, timelineRows)

		// A second beat for the same address must not create a second contact,
		// nor emit a contact.updated row: an identified visitor beats every
		// 10-30s, so anything per-beat here would be a write amplification bug.
		identifiedBeat(t, waUUIDv7At(now.Add(-2*time.Minute), 0x95), "stranger@example.com", 1)
		require.NoError(t, wsDB.QueryRow(
			`SELECT count(*) FROM contacts WHERE email = $1`, "stranger@example.com").Scan(&contacts))
		assert.Equal(t, 1, contacts, "repeat beats must not re-create the contact")
		var updatedRows int
		require.NoError(t, wsDB.QueryRow(
			`SELECT count(*) FROM contact_timeline WHERE contact_id = (SELECT id FROM contacts WHERE email = $1) AND kind = 'contact.updated'`,
			"stranger@example.com").Scan(&updatedRows))
		assert.Equal(t, 0, updatedRows, "a beat must never look like a profile edit")
	})

	t.Run("an existing contact is never rewritten by a beat", func(t *testing.T) {
		// The anti-injection rule. The credential authenticates the customer's
		// server, not the visitor, so anyone who lifts one HMAC out of a page must
		// not be able to overwrite that contact's stored profile by beating.
		_, err := suite.DataFactory.CreateContact(workspace.ID, func(c *domain.Contact) {
			c.Email = "curated@example.com"
			c.FirstName = &domain.NullableString{String: "Curated"}
			c.Country = &domain.NullableString{String: "JP"}
		})
		require.NoError(t, err)

		identifiedBeat(t, waUUIDv7At(now.Add(-3*time.Minute), 0x96), "curated@example.com", 1)

		var firstName, country *string
		require.NoError(t, wsDB.QueryRow(
			`SELECT first_name, country FROM contacts WHERE email = $1`,
			"curated@example.com").Scan(&firstName, &country))
		require.NotNil(t, firstName)
		assert.Equal(t, "Curated", *firstName, "a beat must not touch a stored profile")
		require.NotNil(t, country)
		assert.Equal(t, "JP", *country)
	})

	t.Run("the same beat identifies once the contact exists", func(t *testing.T) {
		_, err := suite.DataFactory.CreateContact(workspace.ID, func(c *domain.Contact) {
			c.Email = "known@example.com"
		})
		require.NoError(t, err)

		sessionID := waUUIDv7At(now.Add(-3*time.Minute), 0x92)
		identifiedBeat(t, sessionID, "known@example.com", 1)

		got := stored(t, sessionID)
		require.NotNil(t, got)
		assert.Equal(t, "known@example.com", *got)
	})

	t.Run("deleting the contact erases the identity from the analytics rows", func(t *testing.T) {
		// The erasure guarantee the whole design rests on. The ingest gate stops
		// NEW beats re-stamping a deleted contact, but the sticky COALESCE in the
		// upsert means nothing can ever clear what was already written — so the
		// deletion path has to do it explicitly.
		contact, err := suite.DataFactory.CreateContact(workspace.ID, func(c *domain.Contact) {
			c.Email = "erase-me@example.com"
		})
		require.NoError(t, err)

		sessionID := waUUIDv7At(now.Add(-3*time.Minute), 0x94)
		identifiedBeat(t, sessionID, contact.Email, 1)
		require.NotNil(t, stored(t, sessionID), "precondition: the session is identified")

		contactID, err := suite.DataFactory.ContactIDOf(workspace.ID, contact.Email)
		require.NoError(t, err)
		// The scope of a deletion's first pass: the contact still exists, so its rows are
		// reached by its id, and by its address while it holds it.
		require.NoError(t, suite.ServerManager.GetApp().GetWebAnalyticsRepository().
			AnonymizeContact(context.Background(), workspace.ID,
				domain.ErasureScope{ContactID: contactID, Email: contact.Email, ContactAlive: true}))

		assert.Nil(t, stored(t, sessionID), "the session must no longer name the deleted contact")
		var pages, goals int
		require.NoError(t, wsDB.QueryRow(
			`SELECT count(*) FROM web_pages WHERE contact_email = $1`, contact.Email).Scan(&pages))
		require.NoError(t, wsDB.QueryRow(
			`SELECT count(*) FROM web_goals WHERE contact_email = $1`, contact.Email).Scan(&goals))
		assert.Equal(t, 0, pages)
		assert.Equal(t, 0, goals)

		// The rows themselves survive: they are anonymous traffic now, and
		// deleting them would silently rewrite historical totals.
		var sessions int
		require.NoError(t, wsDB.QueryRow(
			`SELECT count(*) FROM web_sessions WHERE id = $1`, sessionID).Scan(&sessions))
		assert.Equal(t, 1, sessions)
	})

	t.Run("a deleted contact is re-created by the next beat", func(t *testing.T) {
		// The stated cost of creating on identify(). Erasure used to hold by
		// construction — the ingest gate dropped any address that was not already
		// a contact, so a deleted one stayed deleted. It no longer does: the
		// visitor's browser still holds the credential, and their next beat brings
		// the contact back. Only the customer can stop that, by no longer calling
		// identify() for the address.
		//
		// Uses an address that has not beaten before the deletion, so the 60s
		// existence cache is cold and the re-create is observed immediately rather
		// than a minute later.
		_, err := suite.DataFactory.CreateContact(workspace.ID, func(c *domain.Contact) {
			c.Email = "returning@example.com"
		})
		require.NoError(t, err)
		_, err = wsDB.Exec(`DELETE FROM contacts WHERE email = $1`, "returning@example.com")
		require.NoError(t, err)

		identifiedBeat(t, waUUIDv7At(now.Add(-3*time.Minute), 0x97), "returning@example.com", 1)

		var contacts int
		require.NoError(t, wsDB.QueryRow(
			`SELECT count(*) FROM contacts WHERE email = $1`, "returning@example.com").Scan(&contacts))
		assert.Equal(t, 1, contacts, "a still-valid credential re-creates the contact")
	})

	t.Run("a forged signature is ignored but the pageview still lands", func(t *testing.T) {
		sessionID := waUUIDv7At(now.Add(-3*time.Minute), 0x93)
		body, err := json.Marshal(map[string]interface{}{
			"workspace_id":       workspace.ID,
			"session_id":         sessionID,
			"contact_email":      "known@example.com",
			"contact_email_hmac": "0000000000000000000000000000000000000000000000000000000000000000",
			"actions":            []map[string]interface{}{waPageview("/pricing", 1, 1000, 20, now)},
			"attributes":         map[string]interface{}{"landing_page": "https://shop.example.com/pricing", "user_agent": "Mozilla/5.0 Chrome/126.0.0.0"},
			"created_at":         now.Add(-2 * time.Minute).UnixMilli(),
			"updated_at":         now.UnixMilli(),
			"sent_at":            now.UnixMilli(),
			"sdk_version":        "1.0.0",
			"seq":                1,
		})
		require.NoError(t, err)
		decoded := waCloseAndDecode(t, waPostBeat(t, baseURL, body, nil))
		require.Equal(t, true, decoded["success"])
		buffer.FlushAll(context.Background())

		assert.Nil(t, stored(t, sessionID), "a bad signature drops the identity, not the beat")
		var pages int
		require.NoError(t, wsDB.QueryRow(
			`SELECT count(*) FROM web_pages WHERE session_id = $1`, sessionID).Scan(&pages))
		assert.Equal(t, 1, pages)
	})
}

// TestWebAnalyticsEmailLinkIdentityFollowsTheContact covers the identity a link of an email
// carries, over the public route. A link of an email sent to a contact names that contact:
// its visits stay the contact's when it changes address, and are nobody's once it is gone.
// A link sent before contacts had an id names an address, and identifies whoever holds it.
func TestWebAnalyticsEmailLinkIdentityFollowsTheContact(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()

	workspace, err := suite.DataFactory.CreateWorkspace(func(w *domain.Workspace) {
		w.Settings.WebAnalytics = &domain.WebAnalyticsSettings{
			Enabled: true,
			Filters: domain.DefaultWebFilters(),
		}
	})
	require.NoError(t, err)

	baseURL := suite.ServerManager.GetURL()
	buffer := suite.ServerManager.GetApp().GetWebAnalyticsBuffer()
	wsDB, err := suite.DBManager.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	now := time.Now().UTC()

	newContact := func(t *testing.T, email string) string {
		t.Helper()
		contact, err := suite.DataFactory.CreateContact(workspace.ID, testutil.WithContactEmail(email))
		require.NoError(t, err)
		require.NotEmpty(t, contact.ID)
		return contact.ID
	}
	// linkToken is the identity of a link in an email sent to an address: with the id of
	// the contact it was sent to, or without, as before contacts had one.
	linkToken := func(t *testing.T, email, contactID string) string {
		t.Helper()
		token, err := domain.BuildWebIdentifyToken(email, contactID, workspace.Settings.SecretKey, domain.WebIdentifyTokenTTL, now)
		require.NoError(t, err)
		return token
	}
	visitFromLink := func(t *testing.T, sessionID, token string) {
		t.Helper()
		body, err := json.Marshal(map[string]interface{}{
			"workspace_id":   workspace.ID,
			"session_id":     sessionID,
			"identify_token": token,
			"actions":        []map[string]interface{}{waPageview("/pricing", 1, 1000, 20, now)},
			"attributes": map[string]interface{}{
				"landing_page": "https://shop.example.com/pricing",
				"user_agent":   "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/126.0.0.0 Safari/537.36",
			},
			"created_at":  now.Add(-2 * time.Minute).UnixMilli(),
			"updated_at":  now.UnixMilli(),
			"sent_at":     now.UnixMilli(),
			"sdk_version": "1.0.0",
			"seq":         1,
		})
		require.NoError(t, err)
		decoded := waCloseAndDecode(t, waPostBeat(t, baseURL, body, nil))
		require.Equal(t, true, decoded["success"], "an identity must never cost the pageview: %v", decoded)
		buffer.FlushAll(context.Background())
	}
	// identity reads who the session's rows name: the contact, and the address stamped.
	identity := func(t *testing.T, sessionID string) (contactID, email *string) {
		t.Helper()
		require.NoError(t, wsDB.QueryRow(
			`SELECT contact_id::text, contact_email FROM web_sessions WHERE id = $1`, sessionID).Scan(&contactID, &email))
		var split int
		require.NoError(t, wsDB.QueryRow(`SELECT count(*) FROM web_pages
			WHERE session_id = $1 AND (contact_id::text IS DISTINCT FROM $2 OR contact_email IS DISTINCT FROM $3)`,
			sessionID, contactID, email).Scan(&split))
		require.Equal(t, 0, split, "the pages of the session name the same contact as the session")
		return contactID, email
	}
	count := func(t *testing.T, query string, args ...interface{}) int {
		t.Helper()
		var n int
		require.NoError(t, wsDB.QueryRow(query, args...).Scan(&n))
		return n
	}

	t.Run("a link opened after the contact changed address is still the contact's visit", func(t *testing.T) {
		const sentTo, movedTo = "moving@example.com", "moved@example.com"
		id := newContact(t, sentTo)
		token := linkToken(t, sentTo, id)
		_, err := wsDB.Exec(`UPDATE contacts SET email = $1 WHERE id = $2::uuid`, movedTo, id)
		require.NoError(t, err)

		sessionID := waUUIDv7At(now.Add(-3*time.Minute), 0xA1)
		visitFromLink(t, sessionID, token)

		contactID, email := identity(t, sessionID)
		require.NotNil(t, contactID, "the link identifies the contact it was sent to")
		assert.Equal(t, id, *contactID)
		require.NotNil(t, email)
		assert.Equal(t, movedTo, *email, "with the address the contact holds now")
		assert.Zero(t, count(t, `SELECT count(*) FROM contacts WHERE email = $1`, sentTo),
			"nobody is created at the address the email went to")
		assert.Equal(t, 1, count(t, `SELECT count(*) FROM contact_timeline WHERE contact_id = $1::uuid AND kind = 'web.session'`, id),
			"the visit is on the contact's timeline")
	})

	t.Run("a link opened once the address has another holder is not the new holder's visit", func(t *testing.T) {
		const address, movedTo = "handed.over@example.com", "handed.over.moved@example.com"
		first := newContact(t, address)
		token := linkToken(t, address, first)
		_, err := wsDB.Exec(`UPDATE contacts SET email = $1 WHERE id = $2::uuid`, movedTo, first)
		require.NoError(t, err)
		second := newContact(t, address)

		sessionID := waUUIDv7At(now.Add(-3*time.Minute), 0xA2)
		visitFromLink(t, sessionID, token)

		contactID, _ := identity(t, sessionID)
		require.NotNil(t, contactID)
		assert.Equal(t, first, *contactID, "the email was sent to the first contact")
		assert.Zero(t, count(t, `SELECT count(*) FROM contact_timeline WHERE contact_id = $1::uuid AND kind LIKE 'web.%'`, second))
	})

	t.Run("a link opened after the contact is gone identifies nobody and creates nobody", func(t *testing.T) {
		const address = "gone@example.com"
		id := newContact(t, address)
		token := linkToken(t, address, id)
		_, err := wsDB.Exec(`DELETE FROM contacts WHERE id = $1::uuid`, id)
		require.NoError(t, err)

		sessionID := waUUIDv7At(now.Add(-3*time.Minute), 0xA3)
		visitFromLink(t, sessionID, token)

		contactID, email := identity(t, sessionID)
		assert.Nil(t, contactID)
		assert.Nil(t, email)
		assert.Equal(t, 1, count(t, `SELECT count(*) FROM web_sessions WHERE id = $1`, sessionID), "the visit is kept, anonymous")
		assert.Zero(t, count(t, `SELECT count(*) FROM contacts WHERE email = $1`, address),
			"a link does not bring back a contact that was deleted")
	})

	t.Run("a link sent before contacts had an id identifies the holder of its address", func(t *testing.T) {
		const address = "holder@example.com"
		id := newContact(t, address)

		sessionID := waUUIDv7At(now.Add(-3*time.Minute), 0xA4)
		visitFromLink(t, sessionID, linkToken(t, address, ""))

		contactID, email := identity(t, sessionID)
		require.NotNil(t, contactID)
		assert.Equal(t, id, *contactID)
		require.NotNil(t, email)
		assert.Equal(t, address, *email)
	})
}
