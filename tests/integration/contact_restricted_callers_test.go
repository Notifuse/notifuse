//go:build integration
// +build integration

package integration

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	svix "github.com/standard-webhooks/standard-webhooks/libraries/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// keyClient returns a client that calls the API with a new API key of the workspace, which
// holds only the permissions given.
func (f *contactIdentityFixture) keyClient(permissions domain.UserPermissions) *testutil.APIClient {
	f.t.Helper()
	key, err := f.factory.CreateAPIKey(f.workspace.ID, testutil.WithAPIKeyPermissions(permissions))
	require.NoError(f.t, err)
	authService := f.suite.ServerManager.GetApp().GetAuthService().(*service.AuthService)
	client := testutil.NewAPIClient(f.serverURL)
	client.SetToken(authService.GenerateAPIAuthToken(key))
	client.SetWorkspaceID(f.workspace.ID)
	return client
}

// postAs posts fields, with the workspace, through client, and returns the status and the body.
func (f *contactIdentityFixture) postAs(client *testutil.APIClient, endpoint string, fields map[string]interface{}) (int, string) {
	f.t.Helper()
	fields["workspace_id"] = f.workspace.ID
	body, err := json.Marshal(fields)
	require.NoError(f.t, err)
	resp, err := client.PostRaw(endpoint, string(body))
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)
	return resp.StatusCode, string(raw)
}

// contactRow is the whole stored row of a contact, as JSON: two reads are equal only when no
// column changed in between.
func (f *contactIdentityFixture) contactRow(id string) string {
	f.t.Helper()
	var row string
	require.NoError(f.t, f.db.QueryRow(`SELECT to_jsonb(c)::text FROM contacts c WHERE c.id = $1::uuid`, id).Scan(&row))
	return row
}

// contactFields is contactRow without the two dates every write of the row moves: it changes
// only when a column the caller can set changed.
func (f *contactIdentityFixture) contactFields(id string) string {
	f.t.Helper()
	var row string
	require.NoError(f.t, f.db.QueryRow(`SELECT (to_jsonb(c) - 'updated_at' - 'db_updated_at')::text FROM contacts c WHERE c.id = $1::uuid`, id).Scan(&row))
	return row
}

// holderOf returns the id of the contact that holds an email, empty when nobody does.
func (f *contactIdentityFixture) holderOf(email string) string {
	f.t.Helper()
	stored, ok := f.byEmail(email)
	if !ok {
		return ""
	}
	return stored.ID
}

// memberships counts the rows of a list.
func (f *contactIdentityFixture) memberships(listID string) int {
	f.t.Helper()
	var n int
	require.NoError(f.t, f.db.QueryRow(`SELECT count(*) FROM contact_lists WHERE list_id = $1`, listID).Scan(&n))
	return n
}

// publicSubscribeForwardedFor gives each public sign-up its own client address, so that the
// form's rate limit by address does not refuse the calls of one test.
var publicSubscribeForwardedFor atomic.Int32

// publicSubscribe posts a sign-up to the public /subscribe route, without any token.
func (f *contactIdentityFixture) publicSubscribe(contact map[string]interface{}, listIDs ...string) (int, string) {
	f.t.Helper()
	payload, err := json.Marshal(map[string]interface{}{"workspace_id": f.workspace.ID, "contact": contact, "list_ids": listIDs})
	require.NoError(f.t, err)
	req, err := http.NewRequest(http.MethodPost, f.serverURL+"/subscribe", bytes.NewReader(payload))
	require.NoError(f.t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", publicSubscribeForwardedFor.Add(1)%250+1))
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)
	return resp.StatusCode, string(raw)
}

// transactionalNotification gives the workspace Mailpit as its email provider and a
// transactional notification, and returns the notification's id.
func (f *contactIdentityFixture) transactionalNotification() string {
	f.t.Helper()
	_, err := f.factory.SetupWorkspaceWithSMTPProvider(f.workspace.ID)
	require.NoError(f.t, err)
	template, err := f.factory.CreateTemplate(f.workspace.ID,
		testutil.WithTemplateName("Designation "+f.run),
		testutil.WithTemplateSubject("designation-"+f.run))
	require.NoError(f.t, err)
	notification, err := f.factory.CreateTransactionalNotification(f.workspace.ID,
		testutil.WithTransactionalNotificationID("designation"+f.run),
		testutil.WithTransactionalNotificationChannels(domain.ChannelTemplates{
			domain.TransactionalChannelEmail: domain.ChannelTemplate{TemplateID: template.ID},
		}))
	require.NoError(f.t, err)
	return notification.ID
}

// sendTransactional sends the notification to the contact the body designates, through
// client, and returns the status, the body and the id of the message it answers.
func (f *contactIdentityFixture) sendTransactional(client *testutil.APIClient, notificationID string, contact map[string]interface{}) (int, string, string) {
	f.t.Helper()
	status, raw := f.postAs(client, "/api/transactional.send", map[string]interface{}{
		"notification": map[string]interface{}{"id": notificationID, "contact": contact, "channels": []string{"email"}},
	})
	var answer struct {
		MessageID string `json:"message_id"`
	}
	if status == http.StatusOK {
		require.NoError(f.t, json.Unmarshal([]byte(raw), &answer), raw)
	}
	return status, raw, answer.MessageID
}

// recipientOf reads the contact a message is recorded for and the address it was sent to.
func (f *contactIdentityFixture) recipientOf(messageID string) (contactID, email string) {
	f.t.Helper()
	var id sql.NullString
	require.NoError(f.t, f.db.QueryRow(`SELECT contact_id::text, contact_email FROM message_history WHERE id = $1`, messageID).
		Scan(&id, &email))
	return id.String, email
}

// mailpitDeliveriesTo counts the emails Mailpit received for an address.
func mailpitDeliveriesTo(t *testing.T, address string) int {
	t.Helper()
	ids, err := mailpitRecipientDeliveries(address)
	require.NoError(t, err)
	return len(ids)
}

func mailpitDeliveryIDs(t *testing.T, address string) []string {
	t.Helper()
	received, err := mailpitRecipientDeliveries(address)
	require.NoError(t, err)
	var ids []string
	for _, id := range received {
		message, err := testutil.GetMailpitMessage(t, id)
		require.NoError(t, err)
		ids = append(ids, deliveredHeader(t, message, "X-Message-ID"))
	}
	return ids
}

func mailpitRecipientDeliveries(address string) ([]string, error) {
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(
		"http://localhost:8025/api/v1/search?limit=500&query=" + url.QueryEscape("to:"+address))
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Mailpit returned HTTP %d", resp.StatusCode)
	}
	var found testutil.MailpitMessagesResponse
	if err := json.NewDecoder(resp.Body).Decode(&found); err != nil {
		return nil, err
	}
	var ids []string
	for _, message := range found.Messages {
		for _, to := range message.To {
			if strings.EqualFold(to.Address, address) {
				ids = append(ids, message.ID)
				break
			}
		}
	}
	return ids, nil
}

// requireDeliveredTo waits until Mailpit received an email for an address.
func requireDeliveredTo(t *testing.T, address string) {
	t.Helper()
	_, err := testutil.WaitForMailpitMessageByRecipient(t, address, 15*time.Second)
	require.NoError(t, err, "no email reached %s", address)
}

// The callers that may not write contacts (the public form, a signed link, an API key
// without contacts:write) designate a contact by its email alone: an id or an external_id
// they send next to another email is dropped. The contact those identifiers belong to is
// neither moved, nor changed, nor subscribed, and the membership goes to the contact that
// holds the email given. Without an email they are refused as a request with no email,
// whether or not the identifier belongs to someone, so they cannot learn which ids exist.
func TestRestrictedSubscribeIgnoresTheIDAndExternalIDOfAnotherContact(t *testing.T) {
	f := newContactIdentityFixture(t)

	victim, holder := f.email("victim"), f.email("holder")
	externalID := "victim-" + f.run
	victimID := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Ada", "last_name": "Lovelace"}`, victim, externalID))
	holderID := f.created(fmt.Sprintf(`{"email": %q, "first_name": "Bea"}`, holder))
	victimRow, holderRow := f.contactRow(victimID), f.contactRow(holderID)

	publicList, err := f.factory.CreateList(f.workspace.ID, testutil.WithListPublic(true))
	require.NoError(t, err)
	privateList := f.list()

	// unchanged checks that the contact whose identifiers were sent is as it was, and on no list.
	unchanged := func(t *testing.T) {
		t.Helper()
		assert.Equal(t, victimRow, f.contactRow(victimID), "the contact the identifiers designate is not changed")
		assert.Empty(t, f.listRows(victimID), "the contact the identifiers designate is subscribed to nothing")
	}
	// subscribedHolder checks that the address is held by a contact that is not the victim, and
	// that this contact is on the list.
	subscribedHolder := func(t *testing.T, email, listID string) string {
		t.Helper()
		id := f.holderOf(email)
		require.NotEmpty(t, id, "a contact holds %s", email)
		assert.NotEqual(t, victimID, id)
		assert.Equal(t, listRow{Status: "active"}, f.listRows(id)[listID], "the email holder has an active membership")
		return id
	}

	t.Run("the public form, with the id or the external_id beside a new email", func(t *testing.T) {
		for name, contact := range map[string]map[string]interface{}{
			"id":          {"id": victimID, "email": f.email("form-by-id"), "first_name": "Mallory"},
			"external_id": {"external_id": externalID, "email": f.email("form-by-external-id"), "first_name": "Mallory"},
		} {
			status, raw := f.publicSubscribe(contact, publicList.ID)
			require.Equalf(t, http.StatusOK, status, "%s: %s", name, raw)
			id := subscribedHolder(t, contact["email"].(string), publicList.ID)
			stored, _ := f.byID(id)
			assert.Empty(t, stored.ExternalID, "%s: the new contact does not take the victim's external_id", name)
		}
		unchanged(t)
	})

	t.Run("the public form, with the id beside the email of an existing contact", func(t *testing.T) {
		status, raw := f.publicSubscribe(map[string]interface{}{"id": victimID, "external_id": externalID, "email": holder, "first_name": "Mallory"}, publicList.ID)
		require.Equalf(t, http.StatusOK, status, "%s", raw)
		assert.Equal(t, holderID, subscribedHolder(t, holder, publicList.ID))
		assert.Equal(t, holderRow, f.contactRow(holderID), "an anonymous form writes nothing on an existing contact")
		unchanged(t)
	})

	t.Run("a signed link, with the id or the external_id beside its email", func(t *testing.T) {
		for name, contact := range map[string]map[string]interface{}{
			"id":          {"id": victimID},
			"external_id": {"external_id": externalID},
		} {
			email := f.email("signed-by-" + strings.ReplaceAll(name, "_", "-"))
			id := f.created(fmt.Sprintf(`{"email": %q}`, email))
			f.setRow(id, privateList, "pending", false, time.Now().UTC().Add(-time.Hour))
			contact["email"] = email

			status, raw := f.publicSubscribe(contact, privateList)
			require.GreaterOrEqual(t, status, http.StatusBadRequest, raw)
			require.Contains(t, raw, "list is not public")
			require.Equal(t, listRow{Status: "pending"}, f.listRows(id)[privateList])

			contact["email_hmac"] = domain.ComputeEmailHMAC(email, f.workspace.Settings.SecretKey)
			status, raw = f.publicSubscribe(contact, privateList)
			require.Equalf(t, http.StatusOK, status, "%s: %s", name, raw)
			assert.Equal(t, id, subscribedHolder(t, email, privateList))
			stored, _ := f.byID(id)
			assert.Empty(t, stored.ExternalID, "%s", name)
		}
		unchanged(t)
	})

	t.Run("the public form without an email is refused for a lack of email", func(t *testing.T) {
		before := f.memberships(publicList.ID)
		for name, contact := range map[string]map[string]interface{}{
			"the victim's id":          {"id": victimID},
			"an id that is nobody's":   {"id": uuid.New().String()},
			"the victim's external_id": {"external_id": externalID},
		} {
			status, raw := f.publicSubscribe(contact, publicList.ID)
			assert.Equalf(t, http.StatusBadRequest, status, "%s: %s", name, raw)
			assert.Contains(t, raw, "email is required", name)
		}
		assert.Equal(t, before, f.memberships(publicList.ID))
		unchanged(t)
	})

	lists := f.keyClient(domain.UserPermissions{
		domain.PermissionResourceLists:    {Read: true, Write: true},
		domain.PermissionResourceContacts: {Read: true},
	})
	subscribeAs := func(contact map[string]interface{}) (int, string) {
		return f.postAs(lists, "/api/lists.subscribe", map[string]interface{}{"contact": contact, "list_ids": []string{privateList}})
	}

	t.Run("an API key with lists:write and not contacts:write, beside a new email", func(t *testing.T) {
		for name, contact := range map[string]map[string]interface{}{
			"id":          {"id": victimID, "email": f.email("key-by-id"), "first_name": "Mallory"},
			"external_id": {"external_id": externalID, "email": f.email("key-by-external-id"), "first_name": "Mallory"},
		} {
			status, raw := subscribeAs(contact)
			require.Equalf(t, http.StatusOK, status, "%s: %s", name, raw)
			id := subscribedHolder(t, contact["email"].(string), privateList)
			stored, _ := f.byID(id)
			assert.Equal(t, "Mallory", stored.FirstName, "%s: the contact of the email takes the fields", name)
			assert.Empty(t, stored.ExternalID, "%s: and not the victim's external_id", name)
		}
		unchanged(t)
	})

	t.Run("an API key with lists:write and not contacts:write, beside an existing contact's email", func(t *testing.T) {
		status, raw := subscribeAs(map[string]interface{}{"external_id": externalID, "email": holder})
		require.Equalf(t, http.StatusOK, status, "%s", raw)
		assert.Equal(t, holderID, subscribedHolder(t, holder, privateList))
		stored, _ := f.byID(holderID)
		assert.Empty(t, stored.ExternalID, "the holder does not take the victim's external_id")
		unchanged(t)
	})

	t.Run("an API key without contacts:write and without an email is refused for a lack of email", func(t *testing.T) {
		before := f.memberships(privateList)
		answers := map[string]string{}
		for name, contact := range map[string]map[string]interface{}{
			"the victim's id":          {"id": victimID},
			"an id that is nobody's":   {"id": uuid.New().String()},
			"the victim's external_id": {"external_id": externalID},
		} {
			status, raw := subscribeAs(contact)
			assert.Equalf(t, http.StatusBadRequest, status, "%s: %s", name, raw)
			assert.Contains(t, raw, domain.ErrContactEmailRequired.Error(), name)
			answers[name] = raw
		}
		assert.Equal(t, answers["the victim's id"], answers["an id that is nobody's"],
			"an id that exists and one that does not are answered alike")
		assert.Equal(t, before, f.memberships(privateList))
		unchanged(t)
	})

	f.identifiersAreUnique()
}

// A send-only API key (transactional:write, no contacts:write) designates the recipient by its
// email alone: an id or an external_id next to another email is dropped. The email goes to the
// address given, the message is recorded for the contact that holds it, and the contact the
// identifiers belong to receives nothing and is not changed.
func TestTransactionalSendWithoutContactsWriteIgnoresTheIDAndExternalID(t *testing.T) {
	f := newContactIdentityFixture(t)
	require.NoError(t, f.suite.ServerManager.StartBackgroundWorkers(context.Background()))
	notificationID := f.transactionalNotification()

	victim, holder := f.email("victim"), f.email("holder")
	externalID := "victim-" + f.run
	victimID := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Ada"}`, victim, externalID))
	holderID := f.created(fmt.Sprintf(`{"email": %q, "first_name": "Bea"}`, holder))
	victimRow, holderFields := f.contactRow(victimID), f.contactFields(holderID)

	sendOnly := f.keyClient(domain.UserPermissions{domain.PermissionResourceTransactional: {Read: true, Write: true}})

	t.Run("the id or the external_id beside a new email", func(t *testing.T) {
		for name, contact := range map[string]map[string]interface{}{
			"id":          {"id": victimID, "email": f.email("send-by-id"), "first_name": "Mallory"},
			"external_id": {"external_id": externalID, "email": f.email("send-by-external-id"), "first_name": "Mallory"},
		} {
			email := contact["email"].(string)
			status, raw, messageID := f.sendTransactional(sendOnly, notificationID, contact)
			require.Equalf(t, http.StatusOK, status, "%s: %s", name, raw)
			recipient := f.holderOf(email)
			require.NotEmpty(t, recipient, "%s: the send creates the contact of the address", name)
			assert.NotEqual(t, victimID, recipient, name)
			contactID, sentTo := f.recipientOf(messageID)
			assert.Equal(t, recipient, contactID, "%s: the message is recorded for the contact of the address", name)
			assert.Equal(t, email, sentTo, name)
			stored, _ := f.byID(recipient)
			assert.Empty(t, stored.ExternalID, "%s: the new contact does not take the victim's external_id", name)
			requireDeliveredTo(t, email)
			assert.Equal(t, []string{messageID}, mailpitDeliveryIDs(t, email))
		}
	})

	t.Run("the id and the external_id beside the email of an existing contact", func(t *testing.T) {
		status, raw, messageID := f.sendTransactional(sendOnly, notificationID,
			map[string]interface{}{"id": victimID, "external_id": externalID, "email": holder, "first_name": "Mallory"})
		require.Equalf(t, http.StatusOK, status, "%s", raw)
		contactID, sentTo := f.recipientOf(messageID)
		assert.Equal(t, holderID, contactID)
		assert.Equal(t, holder, sentTo)
		requireDeliveredTo(t, holder)
		assert.Equal(t, []string{messageID}, mailpitDeliveryIDs(t, holder))
		assert.Equal(t, holderFields, f.contactFields(holderID), "a key that may not write contacts writes no field on the recipient")
	})

	t.Run("without an email, the send is refused for a lack of email", func(t *testing.T) {
		answers := map[string]string{}
		for name, contact := range map[string]map[string]interface{}{
			"the victim's id":          {"id": victimID},
			"an id that is nobody's":   {"id": uuid.New().String()},
			"the victim's external_id": {"external_id": externalID},
		} {
			status, raw, _ := f.sendTransactional(sendOnly, notificationID, contact)
			assert.Equalf(t, http.StatusBadRequest, status, "%s: %s", name, raw)
			assert.Contains(t, raw, domain.ErrContactEmailRequired.Error(), name)
			answers[name] = raw
		}
		assert.Equal(t, answers["the victim's id"], answers["an id that is nobody's"],
			"an id that exists and one that does not are answered alike")
	})

	assert.Equal(t, victimRow, f.contactRow(victimID), "the contact the identifiers designate is not changed")
	var toVictim int
	require.NoError(t, f.db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM message_history WHERE contact_id = $1::uuid OR contact_email = $2`, victimID, victim).Scan(&toVictim))
	assert.Zero(t, toVictim, "no message is recorded for the contact the identifiers designate")
	assert.Zero(t, mailpitDeliveriesTo(t, victim), "no email reached the address of the contact the identifiers designate")
	f.identifiersAreUnique()
}

// The Supabase sign-up hook gives the contact the user's id as its external_id, and may not
// change the email of a contact: a sign-up whose user id is the external_id of a contact at
// another address leaves that contact where it is, creates nobody at the new address, and
// subscribes nobody. The hook still answers 204, so the sign-up itself is not blocked.
func TestSupabaseSignupWithTheExternalIDOfAnotherContactKeepsThatContact(t *testing.T) {
	f := newContactIdentityFixture(t)
	listID := f.list()
	signatureKey := generateWebhookSecret()
	integrationID := setupSupabaseIntegrationWithUserCreatedHook(t, f.suite, f.workspace.ID, signatureKey, listID)

	signUp := func(t *testing.T, userID, email string) int {
		t.Helper()
		now := time.Now().UTC().Format(time.RFC3339)
		payload, err := json.Marshal(domain.SupabaseBeforeUserCreatedWebhook{
			Metadata: domain.SupabaseWebhookMetadata{UUID: uuid.New().String(), Time: now, Name: "before-user-created", IPAddress: "192.0.2.10"},
			User: domain.SupabaseUser{
				ID: userID, Aud: "authenticated", Role: "authenticated", Email: email, Phone: "+15550001111",
				AppMetadata:  map[string]interface{}{"provider": "email"},
				UserMetadata: map[string]interface{}{"first_name": "Mallory"},
				Identities:   []interface{}{}, CreatedAt: now, UpdatedAt: now,
			},
		})
		require.NoError(t, err)
		webhookID := "webhook_" + uuid.New().String()
		timestamp := time.Now()
		wh, err := svix.NewWebhook(signatureKey)
		require.NoError(t, err)
		signature, err := wh.Sign(webhookID, timestamp, payload)
		require.NoError(t, err)

		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/webhooks/supabase/before-user-created?workspace_id=%s&integration_id=%s",
			f.serverURL, f.workspace.ID, integrationID), bytes.NewReader(payload))
		require.NoError(t, err)
		req.Header.Set("webhook-id", webhookID)
		req.Header.Set("webhook-timestamp", strconv.FormatInt(timestamp.Unix(), 10))
		req.Header.Set("webhook-signature", signature)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	t.Run("the hook is wired: a new user is created and subscribed", func(t *testing.T) {
		userID, email := uuid.New().String(), f.email("new-user")
		require.Equal(t, http.StatusNoContent, signUp(t, userID, email))
		id := f.holderOf(email)
		require.NotEmpty(t, id, "the sign-up created its contact")
		stored, _ := f.byID(id)
		assert.Equal(t, userID, stored.ExternalID)
		assert.Equal(t, listRow{Status: "active"}, f.listRows(id)[listID])
	})

	t.Run("a user whose id is the external_id of a contact at another address", func(t *testing.T) {
		userID, imported, signedUp := uuid.New().String(), f.email("imported"), f.email("signed-up")
		id := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Ada"}`, imported, userID))
		row := f.contactRow(id)
		before := f.memberships(listID)

		assert.Equal(t, http.StatusNoContent, signUp(t, userID, signedUp), "the sign-up is not blocked")

		assert.Equal(t, row, f.contactRow(id), "the contact keeps its email and its fields")
		assert.Empty(t, f.holderOf(signedUp), "nobody is created at the address of the sign-up")
		assert.Empty(t, f.listRows(id), "the contact is not subscribed")
		assert.Equal(t, before, f.memberships(listID), "nobody is subscribed")
	})

	f.identifiersAreUnique()
}

// A sign-up at a disposable mail domain answers 200 and writes nothing, from the public form
// and from the API; one whose name only looks like such a domain is subscribed.
func TestSubscribeDropsDisposableAddresses(t *testing.T) {
	f := newContactIdentityFixture(t)
	listID := f.list()

	disposable := "jane-" + f.run + "@Yopmail.com"
	status, raw := f.publicSubscribe(map[string]interface{}{"email": disposable}, listID)
	require.Equalf(t, http.StatusOK, status, "%s", raw)
	status, raw = f.postStatus("/api/lists.subscribe", map[string]interface{}{
		"contact": map[string]interface{}{"email": disposable}, "list_ids": []string{listID},
	})
	require.Equalf(t, http.StatusOK, status, "%s", raw)
	assert.JSONEq(t, `{"success": true, "contact_lists": []}`, raw)
	assert.Zero(t, f.count(`SELECT count(*) FROM contacts WHERE lower(email) = lower($1)`, disposable), "no contact is created")
	assert.Zero(t, f.count(`SELECT count(*) FROM contact_lists WHERE list_id = $1`, listID))

	kept := "yopmail.com-" + f.run + "@example.com"
	status, raw = f.postStatus("/api/lists.subscribe", map[string]interface{}{
		"contact": map[string]interface{}{"email": kept}, "list_ids": []string{listID},
	})
	require.Equalf(t, http.StatusOK, status, "%s", raw)
	contact, found := f.byEmail(kept)
	require.True(t, found)
	assert.Equal(t, map[string]listRow{listID: {Status: "active"}}, f.listRows(contact.ID))
}
