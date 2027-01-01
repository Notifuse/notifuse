//go:build integration

package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// stored reads the workspace as the sending engine does.
func (a *sendingApplication) stored() *domain.Workspace {
	a.T.Helper()
	workspace, err := a.DataFactory.GetWorkspace(a.workspaceID)
	require.NoError(a.T, err)
	return workspace
}

// smtpProvider is the body that sets up an integration through a relay of the test.
func (a *sendingApplication) smtpProvider(port int, senders ...string) map[string]interface{} {
	list := []map[string]interface{}{}
	for i, sender := range senders {
		list = append(list, map[string]interface{}{"id": fmt.Sprintf("11111111-1111-4111-8111-%012d", i), "email": sender, "name": "News", "is_default": i == 0})
	}
	return map[string]interface{}{"kind": "smtp", "rate_limit_per_minute": 6000, "senders": list,
		"smtp": map[string]interface{}{"host": "127.0.0.1", "port": port, "use_tls": false}}
}

// addIntegration sets up another integration through the API.
func (a *sendingApplication) addIntegration(name string, port int, senders ...string) string {
	a.T.Helper()
	status, answer := a.post("/api/workspaces.createIntegration", map[string]interface{}{"name": name, "type": "email", "provider": a.smtpProvider(port, senders...)})
	require.Equal(a.T, http.StatusCreated, status, answer)
	return answer["integration_id"].(string)
}

// saveSettings calls workspaces.update with the given settings, and what it requires.
func (a *sendingApplication) saveSettings(settings map[string]interface{}) (int, map[string]interface{}) {
	a.T.Helper()
	settings["timezone"], settings["default_language"], settings["languages"] = "UTC", "en", []string{"en"}
	return a.post("/api/workspaces.update", map[string]interface{}{"id": a.workspaceID, "name": "Acme", "settings": settings})
}

func (a *sendingApplication) saveSending(integrationID string, sending map[string]interface{}) (int, map[string]interface{}) {
	a.T.Helper()
	return a.post("/api/workspaces.updateIntegration", map[string]interface{}{"integration_id": integrationID, "name": "Mail", "sending": sending})
}

// Every one of these saves rewrites the whole workspace. They all start before the first one is
// written, and wait for each other on its row.
func TestSettingsWrittenTogetherKeepTheCaps(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	backup := a.addIntegration("Backup", a.relay.port, a.integration.EmailProvider.Senders[0].Email)
	system := a.DBManager.GetDB()

	held, err := system.Begin()
	require.NoError(t, err)
	defer func() { _ = held.Rollback() }()
	_, err = held.Exec(`SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, a.workspaceID)
	require.NoError(t, err)

	settings := func(extra string, value interface{}) map[string]interface{} {
		return map[string]interface{}{"timezone": "UTC", "default_language": "en", "languages": []string{"en"}, extra: value}
	}
	saves := []struct {
		path string
		body map[string]interface{}
	}{
		{"/api/workspaces.updateIntegration", map[string]interface{}{"integration_id": a.integration.ID, "name": "Mail", "sending": map[string]interface{}{"cap_24h": 100}}},
		{"/api/workspaces.updateIntegration", map[string]interface{}{"integration_id": a.integration.ID, "name": "Mail", "sending": map[string]interface{}{"cap_month": 900}}},
		{"/api/workspaces.updateIntegration", map[string]interface{}{"integration_id": backup, "name": "Renamed"}},
		{"/api/workspaces.createIntegration", map[string]interface{}{"name": "Third", "type": "email", "provider": a.smtpProvider(a.relay.port, "third@example.com")}},
		{"/api/workspaces.update", map[string]interface{}{"id": a.workspaceID, "name": "Acme", "settings": settings("transactional_fallback_ids", []string{backup})}},
		{"/api/workspaces.update", map[string]interface{}{"id": a.workspaceID, "name": "Acme", "settings": settings("website_url", "https://acme.example.com")}},
		{"/api/workspaces.setCustomFieldLabels", map[string]interface{}{"custom_field_labels": map[string]string{"custom_string_1": "Plan"}}},
		{"/api/workspaces.setBlogSettings", map[string]interface{}{"blog_enabled": true}},
		{"/api/templateBlocks.create", map[string]interface{}{"name": "Header", "block": map[string]interface{}{"id": "b1", "type": "mj-text", "content": "Hello", "attributes": map[string]interface{}{}}}},
	}
	type answer struct {
		path   string
		status int
		err    error
	}
	answers := make(chan answer, len(saves))
	for _, save := range saves {
		save.body["workspace_id"] = a.workspaceID
		go func() {
			resp, err := a.APIClient.Post(save.path, save.body)
			if err != nil {
				answers <- answer{save.path, 0, err}
				return
			}
			_ = resp.Body.Close()
			answers <- answer{save.path, resp.StatusCode, nil}
		}()
	}
	require.Eventually(t, func() bool {
		return queryInt(t, system, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND strpos(query, 'workspaces') > 0`) == len(saves)
	}, raceTimeout, 20*time.Millisecond, "every save waits for the workspace")
	require.NoError(t, held.Commit())
	for range saves {
		got := receiveWithin(t, answers, "a save")
		require.NoError(t, got.err, got.path)
		assert.Contains(t, []int{http.StatusOK, http.StatusCreated}, got.status, got.path)
	}

	workspace := a.stored()
	assert.Equal(t, domain.IntegrationSending{Cap24h: 100, CapMonth: 900}, workspace.GetIntegrationByID(a.integration.ID).SendingSettings())
	assert.Equal(t, "Renamed", workspace.GetIntegrationByID(backup).Name)
	require.Len(t, workspace.Integrations, 3)
	assert.Equal(t, []string{backup}, workspace.Settings.TransactionalFallbackIDs)
	assert.Equal(t, "https://acme.example.com", workspace.Settings.WebsiteURL)
	assert.Equal(t, map[string]string{"custom_string_1": "Plan"}, workspace.Settings.CustomFieldLabels)
	assert.True(t, workspace.Settings.BlogEnabled)
	assert.Len(t, workspace.Settings.TemplateBlocks, 1)
}

// waitsForWorkspace waits until a write of a workspace waits for its lock.
func (a *sendingApplication) waitsForWorkspace() {
	a.T.Helper()
	require.Eventually(a.T, func() bool {
		return queryInt(a.T, a.DBManager.GetDB(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND strpos(query, 'workspaces') > 0`) == 1
	}, raceTimeout, 20*time.Millisecond, "the write waits for the workspace")
}

// mailgunCalls answers for Mailgun, and counts what it is asked.
type mailgunCalls struct {
	next  http.RoundTripper
	count atomic.Int32
}

func (c *mailgunCalls) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Hostname() != "api.mailgun.net" {
		return c.next.RoundTrip(request)
	}
	c.count.Add(1)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"webhooks":{}}`)), Request: request}, nil
}

// A deletion refused because a role takes the integration meanwhile leaves what it has at its provider.
//
// Requirements: SEND-098.
func TestChoosingAFallbackDuringItsDeletionKeepsItsWebhooks(t *testing.T) {
	mailgun := &mailgunCalls{next: http.DefaultTransport}
	http.DefaultTransport = mailgun
	t.Cleanup(func() { http.DefaultTransport = mailgun.next })
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	status, answer := a.post("/api/workspaces.createIntegration", map[string]interface{}{"name": "Mailgun", "type": "email", "webhook_secret": "signing-key", "provider": map[string]interface{}{
		"kind": "mailgun", "rate_limit_per_minute": 25, "mailgun": map[string]interface{}{"domain": "example.com", "api_key": "key"},
		"senders": []map[string]interface{}{{"id": "11111111-1111-4111-8111-111111111111", "email": a.integration.EmailProvider.Senders[0].Email, "name": "News", "is_default": true}}}})
	require.Equal(t, http.StatusCreated, status, answer)
	id := answer["integration_id"].(string)
	require.Positive(t, mailgun.count.Swap(0), "its webhooks are registered")

	held, err := a.DBManager.GetDB().Begin()
	require.NoError(t, err)
	defer func() { _ = held.Rollback() }()
	_, err = held.Exec(`UPDATE workspaces SET settings = jsonb_set(settings, '{transactional_fallback_ids}', jsonb_build_array($2::text)) WHERE id = $1`, a.workspaceID, id)
	require.NoError(t, err)
	deletion := map[string]interface{}{"workspace_id": a.workspaceID, "integration_id": id}
	answers := make(chan int, 1)
	go func() {
		resp, err := a.APIClient.Post("/api/workspaces.deleteIntegration", deletion)
		if err != nil {
			answers <- 0
			return
		}
		_ = resp.Body.Close()
		answers <- resp.StatusCode
	}()
	a.waitsForWorkspace()
	require.NoError(t, held.Commit())
	assert.Equal(t, http.StatusConflict, receiveWithin(t, answers, "the deletion"))
	assert.NotNil(t, a.stored().GetIntegrationByID(id))
	assert.Zero(t, mailgun.count.Load(), "nothing is removed at the provider")

	status, answer = a.saveSettings(map[string]interface{}{"transactional_fallback_ids": []string{}})
	require.Equal(t, http.StatusOK, status, answer)
	status, answer = a.post("/api/workspaces.deleteIntegration", deletion)
	require.Equal(t, http.StatusOK, status, answer)
	assert.Nil(t, a.stored().GetIntegrationByID(id))
	assert.Positive(t, mailgun.count.Load(), "its webhooks go with it")
}

// What Amazon SES provisioned is written on its integration, also when the one before it goes meanwhile.
func TestDeletingAnIntegrationDuringASESPatchKeepsItsNeighbour(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	var ids []string
	for _, name := range []string{"First", "Second", "Third"} {
		ids = append(ids, a.addIntegration(name, a.relay.port, "news@example.com"))
	}
	held, err := a.DBManager.GetDB().Begin()
	require.NoError(t, err)
	defer func() { _ = held.Rollback() }()
	_, err = held.Exec(`UPDATE workspaces SET integrations = (SELECT jsonb_agg(one ORDER BY place) FROM jsonb_array_elements(integrations) WITH ORDINALITY AS i(one, place) WHERE one->>'id' <> $2) WHERE id = $1`, a.workspaceID, ids[0])
	require.NoError(t, err)
	patched := make(chan error, 1)
	go func() {
		patched <- a.ServerManager.GetApp().GetWorkspaceRepository().PatchIntegrationSESSettings(context.Background(), a.workspaceID, ids[1], map[string]interface{}{"managed_tenant_name": "acme"})
	}()
	a.waitsForWorkspace()
	require.NoError(t, held.Commit())
	require.NoError(t, receiveWithin(t, patched, "the patch"))
	assert.Equal(t, []string{a.integration.ID + " ", ids[1] + " acme", ids[2] + " "}, queryStrings(t, a.DBManager.GetDB(),
		`SELECT (one->>'id') || ' ' || COALESCE(one->'email_provider'->'ses'->>'managed_tenant_name', '') FROM workspaces, jsonb_array_elements(integrations) WITH ORDINALITY AS i(one, place) WHERE id = $1 ORDER BY place`, a.workspaceID))
}

// Requirements: SEND-035, SEND-098.
func TestInvalidChainIsRefused(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	sender, main := a.integration.EmailProvider.Senders[0].Email, a.integration.ID
	var backups []string
	for i := range 4 {
		backups = append(backups, a.addIntegration(fmt.Sprintf("Backup %d", i), a.relay.port, "other@example.com", sender))
	}
	stranger := a.addIntegration("Stranger", a.relay.port, "other@example.com")

	for name, tt := range map[string]struct {
		settings map[string]interface{}
		refusal  string
	}{
		"too many":             {map[string]interface{}{"marketing_fallback_ids": backups}, "at most 3 fallbacks"},
		"no main integration":  {map[string]interface{}{"marketing_email_provider_id": "", "marketing_fallback_ids": backups[:1]}, "choose a main integration"},
		"the main one twice":   {map[string]interface{}{"transactional_fallback_ids": []string{main}}, "appears twice"},
		"an unknown one":       {map[string]interface{}{"transactional_fallback_ids": []string{"gone"}}, "is not an email integration"},
		"a sender is missing":  {map[string]interface{}{"transactional_fallback_ids": []string{stranger}}, "add these senders to it first: " + sender},
		"an unknown main one":  {map[string]interface{}{"transactional_email_provider_id": "gone"}, "is not an email integration"},
		"one behind a strange": {map[string]interface{}{"transactional_email_provider_id": stranger, "transactional_fallback_ids": []string{backups[0], main}}, "add these senders to it first: other@example.com"},
	} {
		status, answer := a.saveSettings(tt.settings)
		assert.Equal(t, http.StatusBadRequest, status, name)
		assert.Contains(t, answer["error"], tt.refusal, name)
	}
	assert.Empty(t, a.stored().Settings.MarketingFallbackIDs)
	assert.Empty(t, a.stored().Settings.TransactionalFallbackIDs)

	status, answer := a.saveSettings(map[string]interface{}{"transactional_fallback_ids": backups[:3]})
	require.Equal(t, http.StatusOK, status, answer)

	// The integrations of a chain keep what it needs.
	status, answer = a.post("/api/workspaces.updateIntegration", map[string]interface{}{"integration_id": backups[0], "name": "Backup", "provider": a.smtpProvider(a.relay.port, "other@example.com")})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, answer["error"], "add these senders to it first: "+sender)
	status, answer = a.post("/api/workspaces.updateIntegration", map[string]interface{}{"integration_id": main, "name": "Mail", "provider": a.smtpProvider(a.relay.port, sender, "new@example.com")})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, answer["error"], "add these senders to it first: new@example.com")
	for _, id := range []string{main, backups[0]} {
		status, _ = a.post("/api/workspaces.deleteIntegration", map[string]interface{}{"integration_id": id})
		assert.Equal(t, http.StatusConflict, status, "a role relies on it")
	}
	status, _ = a.post("/api/workspaces.deleteIntegration", map[string]interface{}{"integration_id": backups[3]})
	assert.Equal(t, http.StatusOK, status, "no role relies on it")

	workspace := a.stored()
	assert.Equal(t, backups[:3], workspace.Settings.TransactionalFallbackIDs)
	assert.Len(t, workspace.GetIntegrationByID(backups[0]).EmailProvider.Senders, 2)
	assert.Len(t, workspace.GetIntegrationByID(main).EmailProvider.Senders, 1)
}

// Requirements: SEND-095.
func TestProviderKindOfASetUpIntegrationCannotChange(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	before := a.stored().GetIntegrationByID(a.integration.ID).EmailProvider
	for _, kind := range []string{"postmark", ""} {
		provider := a.smtpProvider(a.relay.port, a.integration.EmailProvider.Senders[0].Email)
		provider["kind"], provider["postmark"] = kind, map[string]interface{}{"server_token": "token"}
		status, answer := a.post("/api/workspaces.updateIntegration", map[string]interface{}{"integration_id": a.integration.ID, "name": "Mail", "provider": provider})
		assert.Equal(t, http.StatusConflict, status, kind)
		assert.Contains(t, answer["error"], "add another integration, then replace this one")
	}
	assert.Equal(t, before, a.stored().GetIntegrationByID(a.integration.ID).EmailProvider)
}

// Requirements: SEND-034, SEND-041, SEND-042.
func TestFailoverSettingsReachTheEngine(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	backup := newSendingRelay(t)
	backupID := a.addIntegration("Backup", backup.port, a.integration.EmailProvider.Senders[0].Email)
	status, answer := a.saveSettings(map[string]interface{}{"transactional_fallback_ids": []string{backupID}})
	require.Equal(t, http.StatusOK, status, answer)
	a.startWorkers()

	a.relay.onMessage(answers("451 4.7.1 later"))
	_, id := a.send("ada@example.test")
	a.eventually("the fallback sends it", func() bool { return a.messageStatus(id) == "sent" })
	assert.Len(t, backup.received(), 1)
	assert.Equal(t, backupID, queryString(t, a.db, `SELECT integration_id FROM message_history WHERE id = $1`, id))

	// Each integration reaches its cap: the next email waits.
	a.relay.onMessage(nil)
	for _, integrationID := range []string{a.integration.ID, backupID} {
		status, answer = a.saveSending(integrationID, map[string]interface{}{"cap_24h": 1})
		require.Equal(t, http.StatusOK, status, answer)
		mustExec(t, a.db, `INSERT INTO integration_cap_buckets VALUES ($1, date_trunc('hour', clock_timestamp(), 'UTC'), 1) ON CONFLICT DO NOTHING`, integrationID)
	}
	_, id = a.send("grace@example.test")
	require.Never(t, func() bool { return a.messageStatus(id) != "pending" }, 2*time.Second, 20*time.Millisecond, "the email waits for a cap")

	status, answer = a.saveSending(backupID, map[string]interface{}{"cap_24h": 5})
	require.Equal(t, http.StatusOK, status, answer)
	a.eventually("the email leaves once a cap is raised", func() bool { return a.messageStatus(id) == "sent" })
	assert.Len(t, backup.received(), 2)
}

// Requirements: SEND-191.
func TestFallbackNeedsALicenceAndSendingDoesNot(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, unlicensed(nil)))
	backup := newSendingRelay(t)
	backupID := a.addIntegration("Backup", backup.port, a.integration.EmailProvider.Senders[0].Email)
	refused := func(status int, answer map[string]interface{}) {
		t.Helper()
		assert.Equal(t, http.StatusPaymentRequired, status)
		assert.Equal(t, string(domain.FeatureFallback), answer["feature"])
	}
	refused(a.saveSettings(map[string]interface{}{"transactional_fallback_ids": []string{backupID}}))
	refused(a.saveSending(a.integration.ID, map[string]interface{}{"cap_24h": 10}))
	refused(a.post("/api/workspaces.createIntegration", map[string]interface{}{"name": "Capped", "type": "email", "provider": a.smtpProvider(backup.port, "x@example.com"),
		"sending": map[string]interface{}{"cap_month": 10}}))

	// What a licence allowed before it ended.
	workspace := a.stored()
	workspace.Settings.TransactionalFallbackIDs = []string{backupID}
	workspace.GetIntegrationByID(a.integration.ID).Sending = &domain.IntegrationSending{Cap24h: 10}
	require.NoError(t, a.DataFactory.SaveWorkspace(workspace))
	a.startWorkers()
	a.relay.onMessage(answers("451 4.7.1 later"))
	_, id := a.send("ada@example.test")
	a.eventually("the fallback sends it", func() bool { return a.messageStatus(id) == "sent" })
	assert.Len(t, backup.received(), 1)
	status, answer := a.saveSending(a.integration.ID, map[string]interface{}{"cap_24h": 9})
	assert.Equal(t, http.StatusOK, status, answer)
	status, answer = a.saveSettings(map[string]interface{}{"transactional_fallback_ids": []string{}})
	assert.Equal(t, http.StatusOK, status, answer)
	assert.Empty(t, a.stored().Settings.TransactionalFallbackIDs)
}

// Requirements: SEND-094.
func TestNewIntegrationRefusesEventsUntilItCanCheckThem(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	status, answer := a.post("/api/workspaces.createIntegration", map[string]interface{}{"name": "Mailgun", "type": "email", "provider": map[string]interface{}{
		"kind": "mailgun", "rate_limit_per_minute": 25, "mailgun": map[string]interface{}{"domain": "example.com", "api_key": "key"},
		"senders": []map[string]interface{}{{"id": "s", "email": "news@example.com", "name": "News", "is_default": true}}}})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, answer["error"], "webhook_secret is required")

	// As the creation of a SendGrid integration leaves it when SendGrid cannot be reached.
	workspace := a.stored()
	integration := workspace.GetIntegrationByID(a.integration.ID)
	integration.EmailProvider.Kind, integration.EmailProvider.SMTP = domain.EmailProviderKindSendGrid, nil
	integration.EmailProvider.SendGrid = &domain.SendGridSettings{APIKey: "SG.key"}
	require.NoError(t, integration.RequireWebhookSecret())
	require.NoError(t, a.DataFactory.SaveWorkspace(workspace))
	mustExec(t, a.db, `INSERT INTO message_history (id, contact_email, integration_id, template_id, channel, message_data, status, sent_at, created_at, updated_at)
		VALUES ('sent', 'ada@example.test', $1, 'order', 'email', '{}', 'sent', now(), now(), now())`, a.integration.ID)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	deliver := func(signed bool) int {
		t.Helper()
		body := sendGridDelivery(sendGridEvent("ada@example.test", "sent", nil))
		req, err := http.NewRequest(http.MethodPost, a.ServerManager.GetURL()+"/webhooks/email?provider=sendgrid&workspace_id="+a.workspaceID+"&integration_id="+a.integration.ID, strings.NewReader(body))
		require.NoError(t, err)
		if signed {
			digest := sha256.Sum256([]byte("1767000000" + body))
			signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
			require.NoError(t, err)
			req.Header.Set("X-Twilio-Email-Event-Webhook-Signature", base64.StdEncoding.EncodeToString(signature))
			req.Header.Set("X-Twilio-Email-Event-Webhook-Timestamp", "1767000000")
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}
	blocked := func() int { return queryInt(t, a.db, `SELECT count(*) FROM suppressions WHERE active`) }
	assert.Equal(t, http.StatusUnauthorized, deliver(false))
	assert.Equal(t, http.StatusUnauthorized, deliver(true), "the key is not known yet")

	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	give := func(secret string) (int, map[string]interface{}) {
		return a.post("/api/workspaces.updateIntegration", map[string]interface{}{"integration_id": a.integration.ID, "name": "SendGrid", "webhook_secret": secret})
	}
	status, answer = give("SG.key")
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, answer["error"], "public key that SendGrid shows")
	status, answer = give(base64.StdEncoding.EncodeToString(public))
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, http.StatusUnauthorized, deliver(false))
	assert.Zero(t, blocked())
	assert.Equal(t, http.StatusOK, deliver(true))
	a.eventually("the event is applied", func() bool { return blocked() == 1 })
	status, answer = give("")
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, http.StatusOK, deliver(true), "an update that gives no key keeps it")
}
