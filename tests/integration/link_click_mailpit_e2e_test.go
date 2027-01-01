package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/notifuse/pkg/trackingtoken"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// TestLinkClickMailpitE2E exercises the full per-link click pipeline with a
// real email: a broadcast is sent through the SMTP provider to Mailpit, the
// delivered message is fetched from the Mailpit API, the rewritten /r/
// tracking links are extracted from its HTML and clicked against the running
// server, and the resulting clicked_links counters, timeline rows, and
// broadcastLinkStats aggregation are verified. Unlike TestLinkClickStats
// (which crafts tokens directly), this proves the send path actually rewrites
// links and that tokens minted at compile time round-trip through the click
// handler into the database.
func TestLinkClickMailpitE2E(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()

	baseURL := suite.ServerManager.GetURL()
	client := suite.APIClient
	factory := suite.DataFactory
	ctx := context.Background()

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, factory.EnableEmailTracking(workspace.ID))

	_, err = factory.SetupWorkspaceWithSMTPProvider(workspace.ID,
		testutil.WithIntegrationEmailProvider(domain.EmailProvider{
			Kind: domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{
				domain.NewEmailSender("noreply@notifuse.test", "Link Click E2E"),
			},
			SMTP: &domain.SMTPSettings{
				Host:     "localhost",
				Port:     1025,
				Username: "",
				Password: "",
				UseTLS:   false,
			},
			RateLimitPerMinute: 2000,
		}))
	require.NoError(t, err)

	workerCtx, cancelWorker := context.WithCancel(context.Background())
	defer cancelWorker()
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(workerCtx))
	time.Sleep(100 * time.Millisecond)

	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	require.NoError(t, testutil.ClearMailpitMessages(t))

	list, err := factory.CreateList(workspace.ID,
		testutil.WithListName("Link Click E2E List"))
	require.NoError(t, err)

	contactEmail := fmt.Sprintf("clicker-%s@example.com", uuid.New().String()[:8])
	contact, err := factory.CreateContact(workspace.ID,
		testutil.WithContactEmail(contactEmail),
		testutil.WithContactName("Link", "Clicker"))
	require.NoError(t, err)

	_, err = factory.CreateContactList(workspace.ID,
		testutil.WithContactListEmail(contact.Email),
		testutil.WithContactListListID(list.ID),
		testutil.WithContactListStatus(domain.ContactListStatusActive))
	require.NoError(t, err)

	// Three distinct destinations; the offer URL appears twice in the email
	// (text link + button) to mirror a realistic multi-CTA layout. The sale URL
	// holds a '%' that starts no escape: browsers open it and net/url refuses it.
	offerURL := "https://shop.example.com/offer?utm_source=newsletter"
	docsURL := "https://docs.example.com/getting-started"
	saleURL := "https://shop.example.com/50%off"
	mjmlSource := fmt.Sprintf(`<mjml><mj-body><mj-section><mj-column>
		<mj-text>Check <a href="%s">our offer</a> and read the <a href="%s">docs</a>.</mj-text>
		<mj-text>Don't miss the <a href="%s">sale</a>.</mj-text>
		<mj-button href="%s">Shop now</mj-button>
	</mj-column></mj-section></mj-body></mjml>`, offerURL, docsURL, saleURL, offerURL)

	template, err := factory.CreateTemplate(workspace.ID,
		testutil.WithTemplateName("Link Click E2E Template"),
		testutil.WithTemplateSubject(fmt.Sprintf("Link click e2e %s", uuid.New().String()[:8])),
		testutil.WithCodeModeTemplate(mjmlSource))
	require.NoError(t, err)

	broadcast, err := factory.CreateBroadcast(workspace.ID,
		testutil.WithBroadcastName("Link Click E2E Broadcast"),
		testutil.WithBroadcastTemplateID(template.ID),
		testutil.WithBroadcastAudience(domain.AudienceSettings{
			List:                list.ID,
			ExcludeUnsubscribed: true,
		}))
	require.NoError(t, err)

	t.Log("Scheduling broadcast...")
	scheduleResp, err := client.ScheduleBroadcast(map[string]interface{}{
		"workspace_id": workspace.ID,
		"id":           broadcast.ID,
		"send_now":     true,
	})
	require.NoError(t, err)
	scheduleResp.Body.Close()

	_, err = testutil.WaitForBroadcastStatus(t, client, broadcast.ID,
		[]string{"completed"}, 60*time.Second)
	require.NoError(t, err)

	t.Log("Fetching email from Mailpit...")
	email, err := testutil.WaitForMailpitMessageByRecipient(t, contactEmail, 30*time.Second)
	require.NoError(t, err, "the broadcast email must arrive in Mailpit")

	// The authored destinations must not appear as raw hrefs: every link is
	// expected to be rewritten through the encrypted /r/ redirect.
	assert.NotContains(t, email.HTML, `href="https://shop.example.com`,
		"offer link must be rewritten through the tracking redirect")
	assert.NotContains(t, email.HTML, `href="https://docs.example.com`,
		"docs link must be rewritten through the tracking redirect")
	assert.Contains(t, email.HTML, "/t/", "open-tracking pixel must be injected")

	// Extract the /r/{token} links and decrypt each token (instead of following
	// it, which would consume a click) to map destination URL -> click URL.
	linkRe := regexp.MustCompile(`href="([^"]*/r/([A-Za-z0-9_-]+))"`)
	matches := linkRe.FindAllStringSubmatch(email.HTML, -1)
	require.NotEmpty(t, matches, "email HTML must contain rewritten /r/ links")

	var messageID string
	var sentTs int64
	clickURLByDest := map[string]string{}
	for _, m := range matches {
		tok, err := trackingtoken.Parse(m[2], trackingtoken.PurposeClick)
		require.NoError(t, err)
		require.Equal(t, workspace.ID, tok.WorkspaceID, "token must carry the workspace ID")
		require.NotEmpty(t, tok.Tag, "links of a real send are signed")
		require.NotZero(t, tok.Timestamp, "the timestamp before the tag still feeds the bot check")
		if messageID == "" {
			messageID = tok.MessageID
			sentTs = tok.Timestamp
		} else {
			require.Equal(t, messageID, tok.MessageID, "all links of one email share the message ID")
		}
		// Click via the test server regardless of the endpoint host baked into
		// the email, so the test does not depend on endpoint configuration: the
		// signature binds no host.
		clickURLByDest[tok.URL] = fmt.Sprintf("%s/r/%s", baseURL, m[2])
	}
	// The send path appends utm_content=<templateID> to links that carry no
	// UTM parameters, and leaves links with author-set UTM params untouched —
	// per-link stats group by the URL as stored, so assert both behaviors.
	docsDest := fmt.Sprintf("%s?utm_content=%s", docsURL, template.ID)
	require.Contains(t, clickURLByDest, offerURL,
		"author-tagged link must keep its URL untouched")
	require.Contains(t, clickURLByDest, docsDest,
		"untagged link must gain the default utm_content")
	// The sale link is tagged too, its stray '%' kept as written.
	saleDest := fmt.Sprintf("%s?utm_content=%s", saleURL, template.ID)
	require.Contains(t, clickURLByDest, saleDest,
		"a link with a stray '%' must gain the default utm_content and keep its bytes")
	require.Len(t, clickURLByDest, 3)

	// Clicks within 7 seconds of the compile-time token timestamp are treated
	// as bot prefetch and not recorded — wait out the window.
	if wait := time.Until(time.Unix(sentTs, 0).Add(8 * time.Second)); wait > 0 {
		t.Logf("Waiting %s for the too-fast-click bot gate to pass...", wait.Round(time.Millisecond))
		time.Sleep(wait)
	}

	// The delivered pixel records the open on its own, before any click backfills it.
	pixelRe := regexp.MustCompile(`<img src="[^"]*(/t/[A-Za-z0-9_-]+)"`)
	pixel := pixelRe.FindStringSubmatch(email.HTML)
	require.NotNil(t, pixel, "the delivered email must carry the open pixel")
	openTok, err := trackingtoken.Parse(strings.TrimPrefix(pixel[1], "/t/"), trackingtoken.PurposeOpen)
	require.NoError(t, err)
	require.Equal(t, messageID, openTok.MessageID)
	require.NotEmpty(t, openTok.Tag, "the pixel of a real send is signed")
	pixelReq, err := http.NewRequest(http.MethodGet, baseURL+pixel[1], nil)
	require.NoError(t, err)
	pixelReq.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari/605.1.15")
	pixelResp, err := http.DefaultClient.Do(pixelReq)
	require.NoError(t, err)
	_ = pixelResp.Body.Close()
	require.Equal(t, http.StatusOK, pixelResp.StatusCode)
	{
		workspaceDB, err := factory.GetWorkspaceDB(workspace.ID)
		require.NoError(t, err)
		testutil.WaitForCondition(t, func() bool {
			var openedAt, clickedAt *time.Time
			_ = workspaceDB.QueryRowContext(ctx, `SELECT opened_at, clicked_at FROM message_history WHERE id = $1`,
				messageID).Scan(&openedAt, &clickedAt)
			return openedAt != nil && clickedAt == nil
		}, 5*time.Second, "opened_at set by the delivered pixel alone")
	}

	// The transport, not an http.Client: the client parses Location before
	// CheckRedirect runs and fails on the sale URL. The handler answers a
	// signed link with its URL exactly as minted, which browsers and curl
	// follow, and the Location assertion below pins that exact string.
	click := func(t *testing.T, dest string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, clickURLByDest[dest], nil)
		require.NoError(t, err)
		req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari/605.1.15")
		resp, err := http.DefaultTransport.RoundTrip(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusSeeOther, resp.StatusCode)
		assert.Equal(t, dest, resp.Header.Get("Location"), "redirect must point at the authored destination")
	}

	click(t, offerURL)
	time.Sleep(50 * time.Millisecond) // ensure last_at advances past first_at
	click(t, offerURL)
	click(t, docsDest)
	click(t, saleDest)

	workspaceDB, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)

	t.Run("clicks from the real email are recorded in clicked_links", func(t *testing.T) {
		var broadcastID *string
		var clickedAt, openedAt *time.Time
		var clickedLinksJSON []byte
		err := workspaceDB.QueryRowContext(ctx,
			`SELECT broadcast_id, clicked_at, opened_at, clicked_links FROM message_history WHERE id = $1`,
			messageID).Scan(&broadcastID, &clickedAt, &openedAt, &clickedLinksJSON)
		require.NoError(t, err)

		require.NotNil(t, broadcastID)
		assert.Equal(t, broadcast.ID, *broadcastID, "message must belong to the sent broadcast")
		require.NotNil(t, clickedAt, "clicked_at must be set")
		require.NotNil(t, openedAt, "opened_at must be backfilled by the click")

		var clickedLinks map[string]clickedLinkEntry
		require.NoError(t, json.Unmarshal(clickedLinksJSON, &clickedLinks))
		require.Len(t, clickedLinks, 3)

		offer, ok := clickedLinks[offerURL]
		require.True(t, ok, "offer URL must be recorded under its authored destination")
		assert.Equal(t, 2, offer.Count)
		assert.True(t, offer.LastAt.After(offer.FirstAt), "repeat click must refresh last_at")

		docs, ok := clickedLinks[docsDest]
		require.True(t, ok, "docs URL must be recorded under its stored (utm-augmented) destination")
		assert.Equal(t, 1, docs.Count)

		sale, ok := clickedLinks[saleDest]
		require.True(t, ok, "a link with a stray '%' must be recorded under the URL as written")
		assert.Equal(t, 1, sale.Count)
	})

	t.Run("triggers fire once despite repeated clicks", func(t *testing.T) {
		var clickRows, openRows int
		require.Eventually(t, func() bool {
			return queryInt(t, workspaceDB, `SELECT count(*) FROM outbox WHERE done_at IS NULL`) == 0
		}, 30*time.Second, 20*time.Millisecond, "the engine tells what it recorded")
		require.NoError(t, workspaceDB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM contact_timeline WHERE entity_id = $1 AND kind = 'email.clicked'`,
			messageID).Scan(&clickRows))
		require.NoError(t, workspaceDB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM contact_timeline WHERE entity_id = $1 AND kind = 'email.opened'`,
			messageID).Scan(&openRows))
		assert.Equal(t, 1, clickRows, "exactly one email.clicked timeline row despite repeated clicks")
		assert.Equal(t, 1, openRows, "exactly one email.opened timeline row from the backfill")
	})

	t.Run("broadcastLinkStats aggregates the real clicks", func(t *testing.T) {
		resp, err := client.Get("/api/messages.broadcastLinkStats", map[string]string{
			"workspace_id": workspace.ID,
			"broadcast_id": broadcast.ID,
		})
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)

		var result struct {
			LinkStats []struct {
				URL          string `json:"url"`
				TotalClicks  int64  `json:"total_clicks"`
				UniqueClicks int64  `json:"unique_clicks"`
			} `json:"link_stats"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
		require.Len(t, result.LinkStats, 3)

		assert.Equal(t, offerURL, result.LinkStats[0].URL)
		assert.Equal(t, int64(2), result.LinkStats[0].TotalClicks)
		assert.Equal(t, int64(1), result.LinkStats[0].UniqueClicks)
		assert.Equal(t, docsDest, result.LinkStats[1].URL)
		assert.Equal(t, int64(1), result.LinkStats[1].TotalClicks)
		assert.Equal(t, int64(1), result.LinkStats[1].UniqueClicks)
		// Ties on clicks are ordered by URL, so the docs link comes before the sale link.
		assert.Equal(t, saleDest, result.LinkStats[2].URL)
		assert.Equal(t, int64(1), result.LinkStats[2].TotalClicks)
		assert.Equal(t, int64(1), result.LinkStats[2].UniqueClicks)
	})
}

// TestLinkClickMailpitE2E_URLsWithQuotesOrCharacterReferences sends real
// broadcasts whose links contain a quote (B2, B17), or write a character as a
// numeric reference, and uses the delivered email the way a recipient does:
// the hrefs are read with an HTML parser, requested unchanged, and the
// redirect must point at the authored URL plus the default utm_content.
//
// It covers code-mode mj-text and mj-button links, a visual editor text block
// (whose rich text editor saves " as &quot;, next to a ' stored as &#39; as
// Liquid's escape filter and API-supplied HTML write it), visual editor
// buttons, links personalised with {{ contact.last_name }} = O'Brien, and
// links holding the &#038; WordPress writes for &. Before the fix the
// rewriter ended every URL at its first quote of either kind, so these links
// answered 400 "Invalid token" or redirected to a truncated URL; the # of
// &#038; started the URL's fragment, and an mj-button href holding &#X27;
// failed the whole compile.
func TestLinkClickMailpitE2E_URLsWithQuotesOrCharacterReferences(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()

	baseURL := suite.ServerManager.GetURL()
	client := suite.APIClient
	factory := suite.DataFactory

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, factory.EnableEmailTracking(workspace.ID))
	// The harness runs with an empty API endpoint, which puts relative URLs in
	// the email. Point the workspace endpoint at the live server so every
	// delivered link is absolute and can be requested as delivered.
	require.NoError(t, factory.SetWorkspaceCustomEndpointURL(workspace.ID, baseURL))

	_, err = factory.SetupWorkspaceWithSMTPProvider(workspace.ID,
		testutil.WithIntegrationEmailProvider(domain.EmailProvider{
			Kind: domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{
				domain.NewEmailSender("noreply@notifuse.test", "Link Quotes E2E"),
			},
			SMTP: &domain.SMTPSettings{
				Host:   "localhost",
				Port:   1025,
				UseTLS: false,
			},
			RateLimitPerMinute: 2000,
		}))
	require.NoError(t, err)

	workerCtx, cancelWorker := context.WithCancel(context.Background())
	defer cancelWorker()
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(workerCtx))
	time.Sleep(100 * time.Millisecond)

	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	list, err := factory.CreateList(workspace.ID, testutil.WithListName("Link Quotes E2E List"))
	require.NoError(t, err)

	contactEmail := fmt.Sprintf("obrien-%s@example.com", uuid.New().String()[:8])
	contact, err := factory.CreateContact(workspace.ID,
		testutil.WithContactEmail(contactEmail),
		testutil.WithContactName("Liam", "O'Brien"))
	require.NoError(t, err)
	_, err = factory.CreateContactList(workspace.ID,
		testutil.WithContactListEmail(contact.Email),
		testutil.WithContactListListID(list.ID),
		testutil.WithContactListStatus(domain.ContactListStatusActive))
	require.NoError(t, err)

	codeModeMJML := `<mjml><mj-body><mj-section><mj-column>
		<mj-text>
			<a href="https://example.com/blog/what's-new">code text apostrophe</a>
			<a href='https://example.com/search?q="exact"'>code text quote</a>
			<a href="https://example.com/hello?name={{ contact.last_name }}">code text liquid</a>
			<a href="https://example.com/?s=code&#038;post_type=post">code text numeric reference</a>
			<a href="https://example.com/trailing-space ">code text trailing space</a>
			<a href=" https://example.com/leading-space">code text leading space</a>
			<a href=" mailto:hello@example.com">code text mailto with a leading space</a>
		</mj-text>
		<mj-button href=" https://example.com/button-space ">code button spaces</mj-button>
		<mj-button href="https://example.com/blog/what's-new?from=button">code button apostrophe</mj-button>
		<mj-button href="https://example.com/blog/what&#X27;s-new?from=button-reference">code button numeric reference</mj-button>
	</mj-column></mj-section></mj-body></mjml>`

	visualTree := visualTreeWithLinks(t,
		`<p><a href="https://example.com/blog/what&#39;s-new?from=visual">visual text apostrophe</a> `+
			`<a href="https://example.com/search?q=&quot;visual&quot;">visual text quote</a> `+
			`<a href="https://example.com/hello?from=visual&amp;name={{ contact.last_name }}">visual text liquid</a> `+
			`<a href="https://example.com/?s=visual&#038;post_type=post">visual text numeric reference</a></p>`,
		map[string]string{
			"visual button apostrophe": "https://example.com/blog/what's-new?from=visual-button",
			"visual button quote":      `https://example.com/search?q="visual-button"`,
		})

	sends := []struct {
		name     string
		template testutil.TemplateOption
		// link text -> the URL its author wrote, as the recipient must land on it
		authored map[string]string
		// link text -> the href it must reach the recipient with, byte for byte:
		// links Notifuse leaves alone, never wrapped in a tracking redirect
		untracked map[string]string
	}{
		{
			name:     "code mode",
			template: testutil.WithCodeModeTemplate(codeModeMJML),
			authored: map[string]string{
				"code text apostrophe":          "https://example.com/blog/what's-new",
				"code text quote":               `https://example.com/search?q="exact"`,
				"code text liquid":              "https://example.com/hello?name=O'Brien",
				"code button apostrophe":        "https://example.com/blog/what's-new?from=button",
				"code text numeric reference":   "https://example.com/?s=code&post_type=post",
				"code button numeric reference": "https://example.com/blog/what's-new?from=button-reference",
				// Browsers trim the spaces around an href, so the recipient lands
				// on the trimmed URL, tagged like any other link.
				"code text trailing space": "https://example.com/trailing-space",
				"code text leading space":  "https://example.com/leading-space",
				"code button spaces":       "https://example.com/button-space",
			},
			untracked: map[string]string{"code text mailto with a leading space": " mailto:hello@example.com"},
		},
		{
			name: "visual editor",
			template: func(tpl *domain.Template) {
				tpl.Email.EditorMode = domain.EditorModeVisual
				tpl.Email.VisualEditorTree = visualTree
			},
			authored: map[string]string{
				"visual text apostrophe":        "https://example.com/blog/what's-new?from=visual",
				"visual text quote":             `https://example.com/search?q="visual"`,
				"visual text liquid":            "https://example.com/hello?from=visual&name=O'Brien",
				"visual button apostrophe":      "https://example.com/blog/what's-new?from=visual-button",
				"visual button quote":           `https://example.com/search?q="visual-button"`,
				"visual text numeric reference": "https://example.com/?s=visual&post_type=post",
			},
		},
	}

	redirectClient := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	for _, send := range sends {
		t.Run(send.name, func(t *testing.T) {
			require.NoError(t, testutil.ClearMailpitMessages(t))

			template, err := factory.CreateTemplate(workspace.ID,
				testutil.WithTemplateName("Link Quotes E2E "+send.name),
				testutil.WithTemplateSubject(fmt.Sprintf("Link quotes %s %s", send.name, uuid.New().String()[:8])),
				send.template)
			require.NoError(t, err)

			broadcast, err := factory.CreateBroadcast(workspace.ID,
				testutil.WithBroadcastName("Link Quotes E2E "+send.name),
				testutil.WithBroadcastTemplateID(template.ID),
				testutil.WithBroadcastAudience(domain.AudienceSettings{
					List:                list.ID,
					ExcludeUnsubscribed: true,
				}))
			require.NoError(t, err)

			scheduleResp, err := client.ScheduleBroadcast(map[string]interface{}{
				"workspace_id": workspace.ID,
				"id":           broadcast.ID,
				"send_now":     true,
			})
			require.NoError(t, err)
			scheduleResp.Body.Close()

			_, err = testutil.WaitForBroadcastStatus(t, client, broadcast.ID,
				[]string{"completed"}, 60*time.Second)
			require.NoError(t, err)

			email, err := testutil.WaitForMailpitMessageByRecipient(t, contactEmail, 30*time.Second)
			require.NoError(t, err, "the broadcast email must arrive in Mailpit")

			// Read every link as delivered before clicking any.
			hrefs := map[string]string{}
			for text := range send.authored {
				href := deliveredLinkHref(t, email.HTML, text)
				require.True(t, strings.HasPrefix(href, baseURL+"/r/"),
					"%q must be delivered as a tracking redirect on this server, got %q", text, href)
				hrefs[text] = href
			}

			for text, want := range send.untracked {
				assert.Equal(t, want, deliveredLinkHref(t, email.HTML, text),
					"%q must reach the recipient as written, without a tracking redirect", text)
			}

			// No wait for the bot window: a click inside it is redirected the
			// same way and only goes unrecorded, and this test checks the
			// redirect.

			for text, authored := range send.authored {
				req, err := http.NewRequest(http.MethodGet, hrefs[text], nil)
				require.NoError(t, err, "delivered href %q of %q is not a usable URL", hrefs[text], text)
				req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari/605.1.15")
				resp, err := redirectClient.Do(req)
				require.NoError(t, err)
				_ = resp.Body.Close()

				sep := "?"
				if strings.Contains(authored, "?") {
					sep = "&"
				}
				assert.Equal(t, http.StatusSeeOther, resp.StatusCode, "click on %q", text)
				assert.Equal(t, authored+sep+"utm_content="+template.ID, resp.Header.Get("Location"),
					"%q must redirect to its authored URL plus the default utm_content", text)
			}
		})
	}
}

// visualTreeWithLinks builds a visual editor tree holding one text block with
// the given rich-text content and one button per entry of buttons (link text
// -> href), the shape the console saves.
func visualTreeWithLinks(t *testing.T, textContent string, buttons map[string]string) notifuse_mjml.EmailBlock {
	t.Helper()
	children := []interface{}{map[string]interface{}{
		"id":         "text-1",
		"type":       "mj-text",
		"content":    textContent,
		"attributes": map[string]interface{}{},
		"children":   []interface{}{},
	}}
	i := 0
	for text, href := range buttons {
		i++
		children = append(children, map[string]interface{}{
			"id":         fmt.Sprintf("button-%d", i),
			"type":       "mj-button",
			"content":    text,
			"attributes": map[string]interface{}{"href": href},
			"children":   []interface{}{},
		})
	}
	wrap := func(id, kind string, child ...interface{}) map[string]interface{} {
		return map[string]interface{}{"id": id, "type": kind, "attributes": map[string]interface{}{}, "children": child}
	}
	column := wrap("column-1", "mj-column", children...)
	tree := wrap("mjml-1", "mjml", wrap("body-1", "mj-body", wrap("section-1", "mj-section", column)))

	raw, err := json.Marshal(tree)
	require.NoError(t, err)
	block, err := notifuse_mjml.UnmarshalEmailBlock(raw)
	require.NoError(t, err)
	return block
}
