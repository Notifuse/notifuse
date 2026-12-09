package domain

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const resubscribeTestContactID = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

func resubscribeTestRows(at time.Time) []ListUnsubscription {
	return []ListUnsubscription{
		{ContactID: resubscribeTestContactID, PreviousStatus: ContactListStatusActive, At: at},
		{ContactID: "0190a1b2-c3d4-7e5f-8a9b-ffffffffffff", PreviousStatus: ContactListStatusPending, At: at.Add(time.Microsecond)},
	}
}

// The token carries the rows the unsubscribe ended (contact, status before, time), signed
// with the address of the link, the list and the workspace.
func TestResubscribeToken_MintAndVerify(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	secret := "workspace-secret-key"
	ws := "ws123"
	email := "alice@example.com"
	listID := "vip"
	// PostgreSQL keeps microseconds: the time comes back as it was stored.
	at := time.Date(2026, 11, 27, 11, 59, 58, 123456000, time.UTC)
	rows := resubscribeTestRows(at)

	token, err := MintResubscribeTokenAt(secret, ws, email, listID, rows, now)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(token, "v2."))

	got, err := VerifyResubscribeTokenAt(secret, ws, email, listID, token, now)
	require.NoError(t, err)
	assert.Equal(t, rows, got)
	_, err = VerifyResubscribeTokenAt(secret, ws, email, listID, token, now.Add(ResubscribeTokenTTL))
	assert.NoError(t, err)

	verify := func(secret, ws, email, listID, token string, at time.Time) error {
		rows, err := VerifyResubscribeTokenAt(secret, ws, email, listID, token, at)
		if err != nil {
			assert.Nil(t, rows, "a refused token gives no row")
		}
		return err
	}

	// Expired one second past TTL
	assert.ErrorIs(t, verify(secret, ws, email, listID, token, now.Add(ResubscribeTokenTTL+time.Second)), ErrResubscribeTokenExpired)

	// Mismatched secret, workspace, email, or list must be rejected
	assert.ErrorIs(t, verify("other-secret", ws, email, listID, token, now), ErrResubscribeTokenInvalid)
	assert.ErrorIs(t, verify(secret, "other-ws", email, listID, token, now), ErrResubscribeTokenInvalid)
	assert.ErrorIs(t, verify(secret, ws, "bob@example.com", listID, token, now), ErrResubscribeTokenInvalid)
	assert.ErrorIs(t, verify(secret, ws, email, "other-list", token, now), ErrResubscribeTokenInvalid)

	// Malformed tokens and replay of email_hmac must be rejected
	assert.ErrorIs(t, verify(secret, ws, email, listID, "", now), ErrResubscribeTokenInvalid)
	assert.ErrorIs(t, verify(secret, ws, email, listID, "not-a-token", now), ErrResubscribeTokenInvalid)
	assert.ErrorIs(t, verify(secret, ws, email, listID, "v2.1.2", now), ErrResubscribeTokenInvalid)
	assert.ErrorIs(t, verify(secret, ws, email, listID, "v3.1.2.3", now), ErrResubscribeTokenInvalid)
	assert.ErrorIs(t, verify(secret, ws, email, listID, ComputeEmailHMAC(email, secret), now), ErrResubscribeTokenInvalid)

	// The rows are signed: another contact, status or time in the payload is refused.
	parts := strings.Split(token, ".")
	other, err := MintResubscribeTokenAt(secret, ws, email, listID, rows[:1], now)
	require.NoError(t, err)
	parts[2] = strings.Split(other, ".")[2]
	assert.ErrorIs(t, verify(secret, ws, email, listID, strings.Join(parts, "."), now), ErrResubscribeTokenInvalid)
	// So is a payload moved under the signature of a token bound to the address.
	old, err := MintAddressResubscribeTokenAt(secret, ws, email, listID, now)
	require.NoError(t, err)
	exp, sig, _ := strings.Cut(old, ".")
	assert.ErrorIs(t, verify(secret, ws, email, listID, "v2."+exp+"."+strings.Split(token, ".")[2]+"."+sig, now), ErrResubscribeTokenInvalid)
}

func TestResubscribeToken_MintRefusesRowsAnUndoCannotPutBack(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	valid := resubscribeTestRows(now)[0]
	mint := func(rows ...ListUnsubscription) error {
		_, err := MintResubscribeTokenAt("secret", "ws", "a@example.com", "vip", rows, now)
		return err
	}
	require.NoError(t, mint(valid))

	assert.Error(t, mint(), "no row")
	assert.Error(t, mint(valid, valid, valid), "more rows than an unsubscribe link ends")
	for name, change := range map[string]func(*ListUnsubscription){
		"an email in place of the contact id": func(r *ListUnsubscription) { r.ContactID = "a@example.com" },
		"no contact":                          func(r *ListUnsubscription) { r.ContactID = "" },
		"a status an unsubscribe cannot end":  func(r *ListUnsubscription) { r.PreviousStatus = ContactListStatusBounced },
		"no status":                           func(r *ListUnsubscription) { r.PreviousStatus = "" },
		"no time":                             func(r *ListUnsubscription) { r.At = time.Time{} },
	} {
		row := valid
		change(&row)
		assert.Error(t, mint(row), name)
	}

	for name, args := range map[string][3]string{"no workspace": {"", "a@example.com", "vip"}, "no email": {"ws", "", "vip"}, "no list": {"ws", "a@example.com", ""}} {
		_, err := MintResubscribeTokenAt("secret", args[0], args[1], args[2], []ListUnsubscription{valid}, now)
		assert.Error(t, err, name)
	}
	_, err := MintResubscribeTokenAt("", "ws", "a@example.com", "vip", []ListUnsubscription{valid}, now)
	assert.Error(t, err, "no secret key")
}

// A signed payload that is not a list of rows an undo can put back is refused: the
// signature proves who wrote it, not that this release can read it.
func TestResubscribeToken_VerifyRefusesAPayloadItCannotRead(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	key, err := deriveResubscribeKey("secret")
	require.NoError(t, err)
	exp := now.Add(ResubscribeTokenTTL).Unix()
	signed := func(payload string) string {
		sig := rowsResubscribeMAC(key, "ws", "a@example.com", "vip", exp, payload)
		return strings.Join([]string{"v2", strconv.FormatInt(exp, 10), payload, base64.RawURLEncoding.EncodeToString(sig)}, ".")
	}
	encode := func(json string) string { return base64.RawURLEncoding.EncodeToString([]byte(json)) }

	for name, payload := range map[string]string{
		"not base64":          "***",
		"not JSON":            encode("rows"),
		"no row":              encode("[]"),
		"too many rows":       encode(`[{"c":"` + resubscribeTestContactID + `","s":"active","t":1},{"c":"` + resubscribeTestContactID + `","s":"active","t":1},{"c":"` + resubscribeTestContactID + `","s":"active","t":1}]`),
		"not a contact id":    encode(`[{"c":"a@example.com","s":"active","t":1}]`),
		"a status not undone": encode(`[{"c":"` + resubscribeTestContactID + `","s":"complained","t":1}]`),
		"no time":             encode(`[{"c":"` + resubscribeTestContactID + `","s":"active","t":0}]`),
	} {
		_, err := VerifyResubscribeTokenAt("secret", "ws", "a@example.com", "vip", signed(payload), now)
		assert.ErrorIs(t, err, ErrResubscribeTokenInvalid, name)
	}

	// The same signer reads a payload this release can read.
	rows, err := VerifyResubscribeTokenAt("secret", "ws", "a@example.com", "vip", signed(encode(`[{"c":"`+resubscribeTestContactID+`","s":"pending","t":1764244798123456}]`)), now)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, ContactListStatusPending, rows[0].PreviousStatus)
}

// A token issued before 46 is bound to the address: it verifies, and carries no row.
func TestResubscribeToken_AddressTokenOfAnEarlierRelease(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	token, err := MintAddressResubscribeTokenAt("secret", "ws", "a@example.com", "vip", now)
	require.NoError(t, err)

	rows, err := VerifyResubscribeTokenAt("secret", "ws", "a@example.com", "vip", token, now)
	require.NoError(t, err)
	assert.Nil(t, rows)

	_, err = VerifyResubscribeTokenAt("secret", "ws", "b@example.com", "vip", token, now)
	assert.ErrorIs(t, err, ErrResubscribeTokenInvalid)
	_, err = VerifyResubscribeTokenAt("secret", "ws", "a@example.com", "vip", token, now.Add(ResubscribeTokenTTL+time.Second))
	assert.ErrorIs(t, err, ErrResubscribeTokenExpired)

	for name, args := range map[string][3]string{"no workspace": {"", "a@example.com", "vip"}, "no email": {"ws", "", "vip"}, "no list": {"ws", "a@example.com", ""}} {
		_, err := MintAddressResubscribeTokenAt("secret", args[0], args[1], args[2], now)
		assert.Error(t, err, name)
	}
	_, err = MintAddressResubscribeTokenAt("", "ws", "a@example.com", "vip", now)
	assert.Error(t, err)
}
