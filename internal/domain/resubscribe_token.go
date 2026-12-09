package domain

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ResubscribeTokenTTL bounds the short-lived undo window after an unsubscribe so a contact
// who clicked by mistake can restore their membership (including on a private list) without
// turning a one-time undo into permanent access to private lists they left.
const ResubscribeTokenTTL = 30 * time.Minute

// resubscribeTokenV2 opens an undo token that carries the rows its unsubscribe ended.
const resubscribeTokenV2 = "v2"

// maxResubscribeTokenRows bounds the rows of one token: an unsubscribe link ends at most the
// row of the contact that holds its address and the row of the contact its message was
// sent to.
const maxResubscribeTokenRows = 2

// ListUnsubscription is one row an unsubscribe ended: what an undo needs to put it back as
// it was, and to tell that nothing changed it since.
type ListUnsubscription struct {
	ContactID string
	// PreviousStatus is the status the row had before: active or pending.
	PreviousStatus ContactListStatus
	// At is the updated_at the unsubscribe left on the row.
	At time.Time
}

// resubscribeTokenRow is a ListUnsubscription in a token.
type resubscribeTokenRow struct {
	ContactID      string `json:"c"`
	PreviousStatus string `json:"s"`
	AtMicros       int64  `json:"t"`
}

// resubscribeTokenKeyInfo separates the undo token signing key from email_hmac and tracking
// tokens derived from the same workspace secret key.
const resubscribeTokenKeyInfo = "notifuse-resubscribe-undo-v1"

var (
	// ErrResubscribeTokenInvalid reports a malformed or mismatched undo token.
	ErrResubscribeTokenInvalid = errors.New("invalid resubscribe token")
	// ErrResubscribeTokenExpired reports an undo token past its expiration window.
	ErrResubscribeTokenExpired = errors.New("resubscribe token expired")
	// ErrResubscribeNotAllowed reports that the membership can no longer be restored
	// (e.g. removed by the workspace, bounced, or complained).
	ErrResubscribeNotAllowed = errors.New("resubscribe not allowed")
)

func deriveResubscribeKey(workspaceSecretKey string) ([]byte, error) {
	if workspaceSecretKey == "" {
		return nil, errors.New("workspace secret key is empty")
	}
	return hkdf.Key(sha256.New, []byte(workspaceSecretKey), nil, resubscribeTokenKeyInfo, 32)
}

func computeResubscribeMAC(key []byte, parts ...string) []byte {
	mac := hmac.New(sha256.New, key)
	// Length-prefixed fields prevent any delimiter ambiguity regardless of email or ID characters.
	for _, part := range parts {
		_, _ = mac.Write([]byte(strconv.Itoa(len(part))))
		_, _ = mac.Write([]byte{':'})
		_, _ = mac.Write([]byte(part))
		_, _ = mac.Write([]byte{'|'})
	}
	return mac.Sum(nil)
}

// addressResubscribeMAC signs the token of releases before 46, bound to an address.
func addressResubscribeMAC(key []byte, workspaceID, email, listID string, exp int64) []byte {
	return computeResubscribeMAC(key, "resubscribe", workspaceID, email, listID, strconv.FormatInt(exp, 10))
}

// rowsResubscribeMAC signs a token that carries its rows. The email is the address of the
// link the unsubscribe came from: the undo is asked with that same link.
func rowsResubscribeMAC(key []byte, workspaceID, email, listID string, exp int64, rows string) []byte {
	return computeResubscribeMAC(key, "resubscribe-v2", workspaceID, email, listID, strconv.FormatInt(exp, 10), rows)
}

// MintResubscribeToken issues a stateless signed undo token valid for ResubscribeTokenTTL,
// bound to the rows the unsubscribe ended.
func MintResubscribeToken(workspaceSecretKey, workspaceID, email, listID string, rows []ListUnsubscription) (string, error) {
	return MintResubscribeTokenAt(workspaceSecretKey, workspaceID, email, listID, rows, time.Now().UTC())
}

// MintResubscribeTokenAt issues a signed undo token expiring at now + ResubscribeTokenTTL.
func MintResubscribeTokenAt(workspaceSecretKey, workspaceID, email, listID string, rows []ListUnsubscription, now time.Time) (string, error) {
	if workspaceID == "" || email == "" || listID == "" {
		return "", errors.New("workspace_id, email and list_id are required")
	}
	if len(rows) == 0 || len(rows) > maxResubscribeTokenRows {
		return "", fmt.Errorf("an undo token carries one to %d rows", maxResubscribeTokenRows)
	}
	carried := make([]resubscribeTokenRow, len(rows))
	for i, row := range rows {
		if !IsContactID(row.ContactID) || !isUndoableListStatus(row.PreviousStatus) || row.At.IsZero() {
			return "", errors.New("an undo token row needs a contact id, an active or pending previous status and the time of the unsubscribe")
		}
		carried[i] = resubscribeTokenRow{ContactID: row.ContactID, PreviousStatus: string(row.PreviousStatus), AtMicros: row.At.UnixMicro()}
	}
	encoded, err := json.Marshal(carried)
	if err != nil {
		return "", err
	}
	key, err := deriveResubscribeKey(workspaceSecretKey)
	if err != nil {
		return "", err
	}
	exp := now.UTC().Add(ResubscribeTokenTTL).Unix()
	payload := base64.RawURLEncoding.EncodeToString(encoded)
	sig := rowsResubscribeMAC(key, workspaceID, email, listID, exp, payload)
	return fmt.Sprintf("%s.%d.%s.%s", resubscribeTokenV2, exp, payload, base64.RawURLEncoding.EncodeToString(sig)), nil
}

// MintAddressResubscribeTokenAt issues the undo token of releases before 46, bound to an
// address and not to rows. Nothing issues it any more; it is still verified until the last
// one expires, and tests mint it to cover that.
func MintAddressResubscribeTokenAt(workspaceSecretKey, workspaceID, email, listID string, now time.Time) (string, error) {
	if workspaceID == "" || email == "" || listID == "" {
		return "", errors.New("workspace_id, email and list_id are required")
	}
	key, err := deriveResubscribeKey(workspaceSecretKey)
	if err != nil {
		return "", err
	}
	exp := now.UTC().Add(ResubscribeTokenTTL).Unix()
	sig := addressResubscribeMAC(key, workspaceID, email, listID, exp)
	return fmt.Sprintf("%d.%s", exp, base64.RawURLEncoding.EncodeToString(sig)), nil
}

// isUndoableListStatus tells whether an unsubscribe can have ended a row in status: the
// only statuses an undo puts back.
func isUndoableListStatus(status ContactListStatus) bool {
	return status == ContactListStatusActive || status == ContactListStatusPending
}

// VerifyResubscribeToken validates the signature, binding (workspace, email, list) and TTL
// of token, and returns the rows it carries. A token of a release before 46 carries none:
// it is bound to the address, so to the contact that holds it.
func VerifyResubscribeToken(workspaceSecretKey, workspaceID, email, listID, token string) ([]ListUnsubscription, error) {
	return VerifyResubscribeTokenAt(workspaceSecretKey, workspaceID, email, listID, token, time.Now().UTC())
}

// VerifyResubscribeTokenAt validates token against the given wall-clock time.
func VerifyResubscribeTokenAt(workspaceSecretKey, workspaceID, email, listID, token string, now time.Time) ([]ListUnsubscription, error) {
	var payload string
	parts := strings.Split(token, ".")
	switch {
	case len(parts) == 4 && parts[0] == resubscribeTokenV2:
		payload = parts[2]
		parts = []string{parts[1], parts[3]}
		if payload == "" {
			return nil, ErrResubscribeTokenInvalid
		}
	case len(parts) == 2:
	default:
		return nil, ErrResubscribeTokenInvalid
	}
	expStr, sigB64 := parts[0], parts[1]
	if expStr == "" || sigB64 == "" {
		return nil, ErrResubscribeTokenInvalid
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || exp <= 0 {
		return nil, ErrResubscribeTokenInvalid
	}
	providedSig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil || len(providedSig) != sha256.Size {
		return nil, ErrResubscribeTokenInvalid
	}
	key, err := deriveResubscribeKey(workspaceSecretKey)
	if err != nil {
		return nil, ErrResubscribeTokenInvalid
	}
	expectedSig := addressResubscribeMAC(key, workspaceID, email, listID, exp)
	if payload != "" {
		expectedSig = rowsResubscribeMAC(key, workspaceID, email, listID, exp, payload)
	}
	if !hmac.Equal(expectedSig, providedSig) {
		return nil, ErrResubscribeTokenInvalid
	}
	if now.UTC().Unix() > exp {
		return nil, ErrResubscribeTokenExpired
	}
	if payload == "" {
		return nil, nil
	}
	return decodeResubscribeTokenRows(payload)
}

// decodeResubscribeTokenRows reads the rows of a token whose signature was verified.
func decodeResubscribeTokenRows(payload string) ([]ListUnsubscription, error) {
	encoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, ErrResubscribeTokenInvalid
	}
	var carried []resubscribeTokenRow
	if err := json.Unmarshal(encoded, &carried); err != nil || len(carried) == 0 || len(carried) > maxResubscribeTokenRows {
		return nil, ErrResubscribeTokenInvalid
	}
	rows := make([]ListUnsubscription, len(carried))
	for i, row := range carried {
		status := ContactListStatus(row.PreviousStatus)
		if !IsContactID(row.ContactID) || !isUndoableListStatus(status) || row.AtMicros <= 0 {
			return nil, ErrResubscribeTokenInvalid
		}
		rows[i] = ListUnsubscription{ContactID: row.ContactID, PreviousStatus: status, At: time.UnixMicro(row.AtMicros).UTC()}
	}
	return rows, nil
}
