package domain

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Notifuse/notifuse/pkg/crypto"
	"github.com/asaskevich/govalidator"
	"github.com/tidwall/gjson"
)

var (
	ErrContactNotFound = errors.New("contact not found")
)

//go:generate mockgen -destination mocks/mock_contact_service.go -package mocks github.com/Notifuse/notifuse/internal/domain ContactService
//go:generate mockgen -destination mocks/mock_contact_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain ContactRepository

// Contact represents a contact in the system
type Contact struct {
	// ID identifies the contact for as long as it exists: the database assigns it when the
	// contact is created and it never changes, while the email can. In an upsert it
	// designates the contact to update.
	ID string `json:"id,omitempty" valid:"optional"`

	// Email is unique among contacts and required to create one. An upsert that designates
	// its contact by id or external_id can leave it out, or give a new one.
	Email string `json:"email" valid:"optional,email"`

	// Optional fields
	ExternalID   *NullableString `json:"external_id,omitempty" valid:"optional"`
	Timezone     *NullableString `json:"timezone,omitempty" valid:"optional,timezone"`
	Language     *NullableString `json:"language,omitempty" valid:"optional"`
	FirstName    *NullableString `json:"first_name,omitempty" valid:"optional"`
	LastName     *NullableString `json:"last_name,omitempty" valid:"optional"`
	FullName     *NullableString `json:"full_name,omitempty" valid:"optional"`
	Phone        *NullableString `json:"phone,omitempty" valid:"optional"`
	AddressLine1 *NullableString `json:"address_line_1,omitempty" valid:"optional"`
	AddressLine2 *NullableString `json:"address_line_2,omitempty" valid:"optional"`
	Country      *NullableString `json:"country,omitempty" valid:"optional"`
	Postcode     *NullableString `json:"postcode,omitempty" valid:"optional"`
	State        *NullableString `json:"state,omitempty" valid:"optional"`
	JobTitle     *NullableString `json:"job_title,omitempty" valid:"optional"`

	// Custom fields
	CustomString1 *NullableString `json:"custom_string_1,omitempty" valid:"optional"`
	CustomString2 *NullableString `json:"custom_string_2,omitempty" valid:"optional"`
	CustomString3 *NullableString `json:"custom_string_3,omitempty" valid:"optional"`
	CustomString4 *NullableString `json:"custom_string_4,omitempty" valid:"optional"`
	CustomString5 *NullableString `json:"custom_string_5,omitempty" valid:"optional"`

	CustomNumber1 *NullableFloat64 `json:"custom_number_1,omitempty" valid:"optional"`
	CustomNumber2 *NullableFloat64 `json:"custom_number_2,omitempty" valid:"optional"`
	CustomNumber3 *NullableFloat64 `json:"custom_number_3,omitempty" valid:"optional"`
	CustomNumber4 *NullableFloat64 `json:"custom_number_4,omitempty" valid:"optional"`
	CustomNumber5 *NullableFloat64 `json:"custom_number_5,omitempty" valid:"optional"`

	CustomDatetime1 *NullableTime `json:"custom_datetime_1,omitempty" valid:"optional"`
	CustomDatetime2 *NullableTime `json:"custom_datetime_2,omitempty" valid:"optional"`
	CustomDatetime3 *NullableTime `json:"custom_datetime_3,omitempty" valid:"optional"`
	CustomDatetime4 *NullableTime `json:"custom_datetime_4,omitempty" valid:"optional"`
	CustomDatetime5 *NullableTime `json:"custom_datetime_5,omitempty" valid:"optional"`

	CustomJSON1 *NullableJSON `json:"custom_json_1,omitempty" valid:"optional"`
	CustomJSON2 *NullableJSON `json:"custom_json_2,omitempty" valid:"optional"`
	CustomJSON3 *NullableJSON `json:"custom_json_3,omitempty" valid:"optional"`
	CustomJSON4 *NullableJSON `json:"custom_json_4,omitempty" valid:"optional"`
	CustomJSON5 *NullableJSON `json:"custom_json_5,omitempty" valid:"optional"`

	// Tracking consent. A nil or null value is unknown: the workspace's
	// EmailTrackingSettings.UnknownConsent decides what it means.
	TrackingOpensConsent     *NullableString `json:"tracking_opens_consent,omitempty" valid:"optional"`
	TrackingClicksConsent    *NullableString `json:"tracking_clicks_consent,omitempty" valid:"optional"`
	TrackingConsentSource    *NullableString `json:"tracking_consent_source,omitempty" valid:"optional"`
	TrackingConsentUpdatedAt *NullableTime   `json:"tracking_consent_updated_at,omitempty" valid:"optional"`

	// Timestamps
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// Database timestamps for internal tracking (not exposed via JSON)
	DBCreatedAt time.Time `json:"-"`
	DBUpdatedAt time.Time `json:"-"`

	// Join contact_lists
	ContactLists []*ContactList `json:"contact_lists"`
	// Join contact_segments
	ContactSegments []*ContactSegment `json:"contact_segments"`
	// Not persisted
	EmailHMAC string `json:"email_hmac,omitempty"`

	// Companies is the companies field of contacts.upsert and of an import line: nil when
	// absent or null. It is never serialized with the contact.
	Companies *ContactCompaniesInput `json:"-"`

	// parseErr is why an import line could not be read: Validate reports it in place of the
	// checks of the fields the line could not give.
	parseErr error
}

// ErrContactIDNotUUID: the id given for a contact is not a UUID, so it cannot be a contact's.
var ErrContactIDNotUUID = errors.New("id must be a UUID")

// ValidateBeforeRights validates a contact for a request whose caller's rights are not known
// yet (lists.subscribe, transactional.send): an id that is not a UUID, beside an email, is left
// as given, since a caller that designates contacts by their email alone ignores it. The step
// that knows the rights refuses it for a caller that may designate a contact by its id.
func (c *Contact) ValidateBeforeRights() error {
	err := c.Validate()
	if !errors.Is(err, ErrContactIDNotUUID) || NormalizeEmail(c.Email) == "" {
		return err
	}
	given := c.ID
	c.ID = ""
	err = c.Validate()
	c.ID = given
	return err
}

// Validate ensures that the contact has all required fields
func (c *Contact) Validate() error {
	if c.parseErr != nil {
		return c.parseErr
	}
	c.ID = strings.ToLower(strings.TrimSpace(c.ID))
	if c.ID != "" && !IsContactID(c.ID) {
		return ErrContactIDNotUUID
	}
	// Normalize email to lowercase
	c.Email = NormalizeEmail(c.Email)
	if c.Email == "" {
		// An email is what creates a contact; an id or an external_id can only designate one.
		if c.ID == "" && !c.HasExternalID() {
			return fmt.Errorf("email is required")
		}
	} else if !govalidator.IsEmail(c.Email) {
		return fmt.Errorf("invalid email format")
	}
	c.TrackingOpensConsent = canonicalTrackingConsent(c.TrackingOpensConsent)
	c.TrackingClicksConsent = canonicalTrackingConsent(c.TrackingClicksConsent)
	if err := ValidateTrackingConsentValue(TrackingConsentValue(c.TrackingOpensConsent)); err != nil {
		return fmt.Errorf("tracking_opens_consent: %w", err)
	}
	if err := ValidateTrackingConsentValue(TrackingConsentValue(c.TrackingClicksConsent)); err != nil {
		return fmt.Errorf("tracking_clicks_consent: %w", err)
	}
	if source := TrackingConsentValue(c.TrackingConsentSource); len(source) > MaxTrackingConsentSourceLength {
		return fmt.Errorf("tracking_consent_source must be at most %d characters", MaxTrackingConsentSourceLength)
	}
	if err := c.Companies.validate(); err != nil {
		return err
	}

	return nil
}

// HasExternalID tells whether the contact carries an external_id that can designate it: an
// empty one is no key.
func (c *Contact) HasExternalID() bool {
	return c.ExternalID != nil && !c.ExternalID.IsNull && c.ExternalID.String != ""
}

// WithoutNulls returns a copy of the contact where every field given as null is a field
// not given: merged into a stored contact, it keeps the stored value instead of erasing it.
// An empty external_id, stored as none, is a field not given too, as in the import's single
// statement.
func (c *Contact) WithoutNulls() *Contact {
	kept := *c
	if kept.ExternalID != nil && !kept.HasExternalID() {
		kept.ExternalID = nil
	}
	fields := reflect.ValueOf(&kept).Elem()
	for i := 0; i < fields.NumField(); i++ {
		field := fields.Field(i)
		if field.Kind() != reflect.Ptr || field.IsNil() || field.Elem().Kind() != reflect.Struct {
			continue
		}
		if isNull := field.Elem().FieldByName("IsNull"); isNull.IsValid() && isNull.Kind() == reflect.Bool && isNull.Bool() {
			field.Set(reflect.Zero(field.Type()))
		}
	}
	return &kept
}

// Reference designates the contact to a repository that takes a contact reference: its id,
// or its email for a value that carries no id (the contact that holds that email).
func (c *Contact) Reference() string {
	if c.ID != "" {
		return c.ID
	}
	return c.Email
}

// IDPointer is the contact's id for a record that notes the contact it is about, nil for a
// value that carries no id: a recipient that is not a contact.
func (c *Contact) IDPointer() *string {
	if c == nil || c.ID == "" {
		return nil
	}
	id := c.ID
	return &id
}

// IsContactID tells whether s has the form of a contact id, a UUID in its canonical
// 36-character form.
func IsContactID(s string) bool {
	return len(s) == 36 && govalidator.IsUUID(s)
}

// canonicalTrackingConsent trims a consent value and reads an empty one as
// absent: no value given, so the stored choice stays. Kept as an empty string,
// it would escape the unknown filter, and as null it would erase a recorded
// choice.
func canonicalTrackingConsent(v *NullableString) *NullableString {
	if v == nil || v.IsNull {
		return v
	}
	trimmed := trimUnicodeSpace(v.String)
	if trimmed == "" {
		return nil
	}
	return &NullableString{String: trimmed}
}

// ProvidesTrackingConsent reports whether the contact names either consent at
// all, an explicit null included: a write that would touch the consent.
func (c *Contact) ProvidesTrackingConsent() bool {
	return c.TrackingOpensConsent != nil || c.TrackingClicksConsent != nil
}

// DefaultTrackingConsentSource sets the source a consent change is recorded
// with when the contact names a consent and no source of its own. A caller's
// source is kept: an API call or an import may carry over a history recorded
// elsewhere.
func (c *Contact) DefaultTrackingConsentSource(source string) {
	if c.ProvidesTrackingConsent() && TrackingConsentValue(c.TrackingConsentSource) == "" {
		c.TrackingConsentSource = &NullableString{String: source}
	}
}

// ImposeTrackingConsentSource records a consent change with source, whatever
// the caller sent, and drops any date the caller sent so the change is dated
// now. For writes from an unauthenticated caller, who could otherwise label
// their change "console" or backdate it.
func (c *Contact) ImposeTrackingConsentSource(source string) {
	c.TrackingConsentUpdatedAt = nil
	if c.ProvidesTrackingConsent() {
		c.TrackingConsentSource = &NullableString{String: source}
	} else {
		c.TrackingConsentSource = nil
	}
}

// TrackingConsentSourceForUser is the source of a consent written by an
// authenticated caller: "api" for an API key, "console" for a user.
func TrackingConsentSourceForUser(user *User) string {
	if user != nil && user.Type == UserTypeAPIKey {
		return TrackingConsentSourceAPI
	}
	return TrackingConsentSourceConsole
}

// TrackingConsentChanged reports whether either consent differs between before
// and after. A nil pointer and an explicit null are the same unknown value.
func TrackingConsentChanged(before, after *Contact) bool {
	var beforeOpens, beforeClicks, afterOpens, afterClicks string
	if before != nil {
		beforeOpens = TrackingConsentValue(before.TrackingOpensConsent)
		beforeClicks = TrackingConsentValue(before.TrackingClicksConsent)
	}
	if after != nil {
		afterOpens = TrackingConsentValue(after.TrackingOpensConsent)
		afterClicks = TrackingConsentValue(after.TrackingClicksConsent)
	}
	return beforeOpens != afterOpens || beforeClicks != afterClicks
}

// VerifyEmailHMAC verifies if the provided HMAC for an email is valid
func VerifyEmailHMAC(email string, providedHMAC string, secretKey string) bool {
	computedHMAC := ComputeEmailHMAC(email, secretKey)
	// Constant time, so the comparison does not reveal how much of a guess matches.
	return hmac.Equal([]byte(computedHMAC), []byte(providedHMAC))
}

// ComputeEmailHMAC computes an HMAC for an email address using the workspace secret key
func ComputeEmailHMAC(email string, secretKey string) string {
	return crypto.ComputeHMAC256([]byte(email), secretKey)
}

// For database scanning
type dbContact struct {
	ID         string
	Email      string
	ExternalID sql.NullString
	Timezone   sql.NullString
	Language   sql.NullString

	FirstName    sql.NullString
	LastName     sql.NullString
	FullName     sql.NullString
	Phone        sql.NullString
	AddressLine1 sql.NullString
	AddressLine2 sql.NullString
	Country      sql.NullString
	Postcode     sql.NullString
	State        sql.NullString
	JobTitle     sql.NullString

	CustomString1 sql.NullString
	CustomString2 sql.NullString
	CustomString3 sql.NullString
	CustomString4 sql.NullString
	CustomString5 sql.NullString

	CustomNumber1 sql.NullFloat64
	CustomNumber2 sql.NullFloat64
	CustomNumber3 sql.NullFloat64
	CustomNumber4 sql.NullFloat64
	CustomNumber5 sql.NullFloat64

	CustomDatetime1 sql.NullTime
	CustomDatetime2 sql.NullTime
	CustomDatetime3 sql.NullTime
	CustomDatetime4 sql.NullTime
	CustomDatetime5 sql.NullTime

	CustomJSON1 []byte
	CustomJSON2 []byte
	CustomJSON3 []byte
	CustomJSON4 []byte
	CustomJSON5 []byte

	CreatedAt   time.Time
	UpdatedAt   time.Time
	DBCreatedAt time.Time
	DBUpdatedAt time.Time

	TrackingOpensConsent     sql.NullString
	TrackingClicksConsent    sql.NullString
	TrackingConsentUpdatedAt sql.NullTime
	TrackingConsentSource    sql.NullString
}

// ScanContact scans a contact from the database
func ScanContact(scanner interface {
	Scan(dest ...interface{}) error
}) (*Contact, error) {
	var dbc dbContact

	// Try to scan with contact list fields first
	err := scanner.Scan(
		&dbc.ID,
		&dbc.Email,
		&dbc.ExternalID,
		&dbc.Timezone,
		&dbc.Language,
		&dbc.FirstName,
		&dbc.LastName,
		&dbc.FullName,
		&dbc.Phone,
		&dbc.AddressLine1,
		&dbc.AddressLine2,
		&dbc.Country,
		&dbc.Postcode,
		&dbc.State,
		&dbc.JobTitle,
		&dbc.CustomString1,
		&dbc.CustomString2,
		&dbc.CustomString3,
		&dbc.CustomString4,
		&dbc.CustomString5,
		&dbc.CustomNumber1,
		&dbc.CustomNumber2,
		&dbc.CustomNumber3,
		&dbc.CustomNumber4,
		&dbc.CustomNumber5,
		&dbc.CustomDatetime1,
		&dbc.CustomDatetime2,
		&dbc.CustomDatetime3,
		&dbc.CustomDatetime4,
		&dbc.CustomDatetime5,
		&dbc.CustomJSON1,
		&dbc.CustomJSON2,
		&dbc.CustomJSON3,
		&dbc.CustomJSON4,
		&dbc.CustomJSON5,
		&dbc.CreatedAt,
		&dbc.UpdatedAt,
		&dbc.DBCreatedAt,
		&dbc.DBUpdatedAt,
		&dbc.TrackingOpensConsent,
		&dbc.TrackingClicksConsent,
		&dbc.TrackingConsentUpdatedAt,
		&dbc.TrackingConsentSource,
	)

	if err != nil {
		return nil, fmt.Errorf("failed to scan contact: %w", err)
	}

	// Convert to domain model
	c := &Contact{
		ID:          dbc.ID,
		Email:       dbc.Email,
		CreatedAt:   dbc.CreatedAt,
		UpdatedAt:   dbc.UpdatedAt,
		DBCreatedAt: dbc.DBCreatedAt,
		DBUpdatedAt: dbc.DBUpdatedAt,
	}

	// Handle nullable fields
	if dbc.ExternalID.Valid {
		c.ExternalID = &NullableString{String: dbc.ExternalID.String, IsNull: false}
	}
	if dbc.Timezone.Valid {
		c.Timezone = &NullableString{String: dbc.Timezone.String, IsNull: false}
	}
	if dbc.Language.Valid {
		c.Language = &NullableString{String: dbc.Language.String, IsNull: false}
	}
	if dbc.FirstName.Valid {
		c.FirstName = &NullableString{String: dbc.FirstName.String, IsNull: false}
	}

	if dbc.LastName.Valid {
		c.LastName = &NullableString{String: dbc.LastName.String, IsNull: false}
	}

	if dbc.FullName.Valid {
		c.FullName = &NullableString{String: dbc.FullName.String, IsNull: false}
	}

	if dbc.Phone.Valid {
		c.Phone = &NullableString{String: dbc.Phone.String, IsNull: false}
	}

	if dbc.AddressLine1.Valid {
		c.AddressLine1 = &NullableString{String: dbc.AddressLine1.String, IsNull: false}
	}

	if dbc.AddressLine2.Valid {
		c.AddressLine2 = &NullableString{String: dbc.AddressLine2.String, IsNull: false}
	}

	if dbc.Country.Valid {
		c.Country = &NullableString{String: dbc.Country.String, IsNull: false}
	}

	if dbc.Postcode.Valid {
		c.Postcode = &NullableString{String: dbc.Postcode.String, IsNull: false}
	}

	if dbc.State.Valid {
		c.State = &NullableString{String: dbc.State.String, IsNull: false}
	}

	if dbc.JobTitle.Valid {
		c.JobTitle = &NullableString{String: dbc.JobTitle.String, IsNull: false}
	}

	if dbc.CustomString1.Valid {
		c.CustomString1 = &NullableString{String: dbc.CustomString1.String, IsNull: false}
	}

	if dbc.CustomString2.Valid {
		c.CustomString2 = &NullableString{String: dbc.CustomString2.String, IsNull: false}
	}

	if dbc.CustomString3.Valid {
		c.CustomString3 = &NullableString{String: dbc.CustomString3.String, IsNull: false}
	}

	if dbc.CustomString4.Valid {
		c.CustomString4 = &NullableString{String: dbc.CustomString4.String, IsNull: false}
	}

	if dbc.CustomString5.Valid {
		c.CustomString5 = &NullableString{String: dbc.CustomString5.String, IsNull: false}
	}

	if dbc.CustomNumber1.Valid {
		c.CustomNumber1 = &NullableFloat64{Float64: dbc.CustomNumber1.Float64, IsNull: false}
	}

	if dbc.CustomNumber2.Valid {
		c.CustomNumber2 = &NullableFloat64{Float64: dbc.CustomNumber2.Float64, IsNull: false}
	}

	if dbc.CustomNumber3.Valid {
		c.CustomNumber3 = &NullableFloat64{Float64: dbc.CustomNumber3.Float64, IsNull: false}
	}

	if dbc.CustomNumber4.Valid {
		c.CustomNumber4 = &NullableFloat64{Float64: dbc.CustomNumber4.Float64, IsNull: false}
	}

	if dbc.CustomNumber5.Valid {
		c.CustomNumber5 = &NullableFloat64{Float64: dbc.CustomNumber5.Float64, IsNull: false}
	}

	if dbc.CustomDatetime1.Valid {
		c.CustomDatetime1 = &NullableTime{Time: dbc.CustomDatetime1.Time, IsNull: false}
	}

	if dbc.CustomDatetime2.Valid {
		c.CustomDatetime2 = &NullableTime{Time: dbc.CustomDatetime2.Time, IsNull: false}
	}

	if dbc.CustomDatetime3.Valid {
		c.CustomDatetime3 = &NullableTime{Time: dbc.CustomDatetime3.Time, IsNull: false}
	}

	if dbc.CustomDatetime4.Valid {
		c.CustomDatetime4 = &NullableTime{Time: dbc.CustomDatetime4.Time, IsNull: false}
	}

	if dbc.CustomDatetime5.Valid {
		c.CustomDatetime5 = &NullableTime{Time: dbc.CustomDatetime5.Time, IsNull: false}
	}

	// Handle JSON fields
	if len(dbc.CustomJSON1) > 0 && string(dbc.CustomJSON1) != "null" {
		var data interface{}
		if err := json.Unmarshal(dbc.CustomJSON1, &data); err == nil {
			c.CustomJSON1 = &NullableJSON{Data: data, IsNull: false}
		}
	}
	if len(dbc.CustomJSON2) > 0 && string(dbc.CustomJSON2) != "null" {
		var data interface{}
		if err := json.Unmarshal(dbc.CustomJSON2, &data); err == nil {
			c.CustomJSON2 = &NullableJSON{Data: data, IsNull: false}
		}
	}
	if len(dbc.CustomJSON3) > 0 && string(dbc.CustomJSON3) != "null" {
		var data interface{}
		if err := json.Unmarshal(dbc.CustomJSON3, &data); err == nil {
			c.CustomJSON3 = &NullableJSON{Data: data, IsNull: false}
		}
	}
	if len(dbc.CustomJSON4) > 0 && string(dbc.CustomJSON4) != "null" {
		var data interface{}
		if err := json.Unmarshal(dbc.CustomJSON4, &data); err == nil {
			c.CustomJSON4 = &NullableJSON{Data: data, IsNull: false}
		}
	}
	if len(dbc.CustomJSON5) > 0 && string(dbc.CustomJSON5) != "null" {
		var data interface{}
		if err := json.Unmarshal(dbc.CustomJSON5, &data); err == nil {
			c.CustomJSON5 = &NullableJSON{Data: data, IsNull: false}
		}
	}

	if dbc.TrackingOpensConsent.Valid {
		c.TrackingOpensConsent = &NullableString{String: dbc.TrackingOpensConsent.String}
	}
	if dbc.TrackingClicksConsent.Valid {
		c.TrackingClicksConsent = &NullableString{String: dbc.TrackingClicksConsent.String}
	}
	if dbc.TrackingConsentUpdatedAt.Valid {
		c.TrackingConsentUpdatedAt = &NullableTime{Time: dbc.TrackingConsentUpdatedAt.Time}
	}
	if dbc.TrackingConsentSource.Valid {
		c.TrackingConsentSource = &NullableString{String: dbc.TrackingConsentSource.String}
	}

	return c, nil
}

// GetContactsRequest represents a request to get contacts with filters and pagination
type GetContactsRequest struct {
	// Required fields
	WorkspaceID string `json:"workspace_id" valid:"required,alphanum,stringlength(1|20)"`

	// Optional filters
	Email             string   `json:"email,omitempty" valid:"optional"`
	ExternalID        string   `json:"external_id,omitempty" valid:"optional"`
	FirstName         string   `json:"first_name,omitempty" valid:"optional"`
	LastName          string   `json:"last_name,omitempty" valid:"optional"`
	FullName          string   `json:"full_name,omitempty" valid:"optional"`
	Phone             string   `json:"phone,omitempty" valid:"optional"`
	Country           string   `json:"country,omitempty" valid:"optional"`
	Language          string   `json:"language,omitempty" valid:"optional"`
	ListID            string   `json:"list_id,omitempty" valid:"optional"`
	ContactListStatus string   `json:"contact_list_status,omitempty" valid:"optional"`
	Segments          []string `json:"segments,omitempty" valid:"optional"`
	// CompanyID keeps the contacts linked to this company, when it is not being deleted.
	CompanyID string `json:"company_id,omitempty" valid:"optional"`

	// Search matches email, first, last and full name, and external ID (case-insensitive
	// substring). It is trimmed and at most ContactSearchMaxLength characters.
	Search string `json:"search,omitempty" valid:"optional"`

	// Tracking consent filters: granted, denied or unknown (no value recorded).
	TrackingOpensConsent  string `json:"tracking_opens_consent,omitempty" valid:"optional"`
	TrackingClicksConsent string `json:"tracking_clicks_consent,omitempty" valid:"optional"`

	// Join contact_lists
	WithContactLists bool `json:"with_contact_lists,omitempty" valid:"optional"`
	// WithCompanies returns each contact with its companies.
	WithCompanies bool `json:"with_companies,omitempty" valid:"optional"`

	// Pagination
	Limit  int    `json:"limit,omitempty" valid:"optional,range(1|100)"`
	Cursor string `json:"cursor,omitempty" valid:"optional"`
}

// FromQueryParams populates the request from URL query parameters
func (r *GetContactsRequest) FromQueryParams(params url.Values) error {
	r.WorkspaceID = params.Get("workspace_id")
	r.Email = params.Get("email")
	r.ExternalID = params.Get("external_id")
	r.FirstName = params.Get("first_name")
	r.LastName = params.Get("last_name")
	r.FullName = params.Get("full_name")
	r.Phone = params.Get("phone")
	r.Country = params.Get("country")
	r.Language = params.Get("language")
	r.ListID = params.Get("list_id")
	r.ContactListStatus = params.Get("contact_list_status")
	r.CompanyID = strings.TrimSpace(params.Get("company_id"))
	r.WithCompanies = params.Get("with_companies") == "true"
	r.Cursor = params.Get("cursor")
	r.Search = strings.TrimSpace(params.Get("search"))
	if err := validateContactSearch(r.Search); err != nil {
		return err
	}
	r.TrackingOpensConsent = params.Get("tracking_opens_consent")
	r.TrackingClicksConsent = params.Get("tracking_clicks_consent")
	if err := validateTrackingConsentFilter("tracking_opens_consent", r.TrackingOpensConsent); err != nil {
		return err
	}
	if err := validateTrackingConsentFilter("tracking_clicks_consent", r.TrackingClicksConsent); err != nil {
		return err
	}

	// Parse segments array
	if segments, ok := params["segments[]"]; ok && len(segments) > 0 {
		r.Segments = segments
	}

	// Validate workspace ID
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	// Parse limit
	if limitStr := params.Get("limit"); limitStr != "" {
		limit, err := strconv.Atoi(limitStr)
		if err != nil {
			return fmt.Errorf("invalid limit: %w", err)
		}
		if limit < 1 || limit > 100 {
			return fmt.Errorf("limit must be between 1 and 100")
		}
		r.Limit = limit
	}

	// Parse with_contact_lists
	if withContactListsStr := params.Get("with_contact_lists"); withContactListsStr != "" {
		withContactLists, err := strconv.ParseBool(withContactListsStr)
		if err != nil {
			return fmt.Errorf("invalid with_contact_lists: %w", err)
		}
		r.WithContactLists = withContactLists
	}

	return nil
}

// ContactSearchMaxLength is the longest contacts.list search, in characters.
const ContactSearchMaxLength = 100

func validateContactSearch(search string) error {
	if !utf8.ValidString(search) || strings.ContainsRune(search, 0) {
		return fmt.Errorf("invalid search: must be valid UTF-8 text")
	}
	if utf8.RuneCountInString(search) > ContactSearchMaxLength {
		return fmt.Errorf("search must be at most %d characters", ContactSearchMaxLength)
	}
	return nil
}

// TrackingConsentFilterUnknown selects contacts with no consent recorded.
const TrackingConsentFilterUnknown = "unknown"

func validateTrackingConsentFilter(field, value string) error {
	switch value {
	case "", TrackingConsentGranted, TrackingConsentDenied, TrackingConsentFilterUnknown:
		return nil
	default:
		return fmt.Errorf("invalid %s %q: must be granted, denied or unknown", field, value)
	}
}

// GetContactsResponse represents the response from getting contacts
type GetContactsResponse struct {
	Contacts   []*Contact `json:"contacts"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

// Validate ensures that the request has all required fields and valid values
func (r *GetContactsRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if err := validateTrackingConsentFilter("tracking_opens_consent", r.TrackingOpensConsent); err != nil {
		return err
	}
	if err := validateTrackingConsentFilter("tracking_clicks_consent", r.TrackingClicksConsent); err != nil {
		return err
	}
	if utf8.RuneCountInString(r.CompanyID) > 32 {
		return fmt.Errorf("company_id must be at most 32 characters")
	}

	// Set default limit if not provided
	if r.Limit == 0 {
		r.Limit = 20
	}

	// Enforce maximum limit
	if r.Limit > 100 {
		r.Limit = 100
	}

	return nil
}

// Request/Response types
type GetContactByEmailRequest struct {
	WorkspaceID string `json:"workspace_id" valid:"required"`
	Email       string `json:"email" valid:"required,email"`
}

type GetContactByExternalIDRequest struct {
	WorkspaceID string `json:"workspace_id" valid:"required"`
	ExternalID  string `json:"external_id" valid:"required"`
}

type DeleteContactRequest struct {
	WorkspaceID string `json:"workspace_id" valid:"required"`
	// ContactID and Email designate the contact: one of them, or both. An email alone
	// also finishes the erasure of a contact already deleted at that address.
	ContactID string `json:"contact_id,omitempty"`
	Email     string `json:"email,omitempty"`
	// ForgetOptOuts also forgets the contact's unsubscribes, bounces and complaints,
	// which are otherwise kept as hashes for three years and put back if the address
	// returns. For test data, or a request that nothing at all remain.
	ForgetOptOuts bool `json:"forget_opt_outs,omitempty"`
}

// Contact is the contact the request designates.
func (r *DeleteContactRequest) Contact() ContactDesignation {
	return ContactDesignation{ContactID: r.ContactID, Email: r.Email}
}

// DeleteContactOptions are the choices a deletion offers.
type DeleteContactOptions struct {
	// ForgetOptOuts: keep no hash of the contact's opt-outs (DeleteContactRequest).
	ForgetOptOuts bool
}

func (r *DeleteContactRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if err := validateContactIDOrEmail(&r.ContactID, r.Email); err != nil {
		return err
	}
	if r.Email != "" && !govalidator.IsEmail(r.Email) {
		return fmt.Errorf("invalid email format")
	}
	return nil
}

// Add the request type for batch importing contacts
type BatchImportContactsRequest struct {
	WorkspaceID      string          `json:"workspace_id" valid:"required"`
	Contacts         json.RawMessage `json:"contacts" valid:"required"`
	SubscribeToLists []string        `json:"subscribe_to_lists,omitempty"` // Optional: subscribe contacts to these lists
	// LinkCompaniesByEmailDomain links each line that has an email and no companies field to
	// the existing company that owns the domain of that email, if any.
	LinkCompaniesByEmailDomain bool `json:"link_companies_by_email_domain,omitempty"`
}

// ContactImportOptions are the options of an import call beyond its lists.
type ContactImportOptions struct {
	LinkCompaniesByEmailDomain bool
}

func (r *BatchImportContactsRequest) Validate() (contacts []*Contact, workspaceID string, err error) {
	if r.WorkspaceID == "" {
		return nil, "", fmt.Errorf("workspace_id is required")
	}

	// Parse the raw JSON bytes directly as an array
	jsonResult := gjson.ParseBytes(r.Contacts)
	if !jsonResult.IsArray() {
		return nil, "", fmt.Errorf("contacts must be an array")
	}

	contactsArray := jsonResult.Array()
	if len(contactsArray) == 0 {
		return nil, "", fmt.Errorf("contacts array is empty")
	}

	// Parse each contact
	// Note: We don't validate individual contacts here - that's done in the service layer
	// This allows for partial success (some contacts succeed, some fail validation)
	contacts = make([]*Contact, 0, len(contactsArray))
	for _, contactJson := range contactsArray {
		contact, err := FromJSON(contactJson)
		if err != nil {
			// The line fails in the service with the reason it could not be read, and the
			// email it gave names it in the answer.
			contact = &Contact{Email: NormalizeEmail(contactJson.Get("email").String()), parseErr: err}
		}
		contact.Companies = ParseContactCompaniesInput(contactJson)
		contacts = append(contacts, contact)
	}
	return contacts, r.WorkspaceID, nil
}

type UpsertContactRequest struct {
	WorkspaceID string          `json:"workspace_id" valid:"required"`
	Contact     json.RawMessage `json:"contact" valid:"required"`
}

func (r *UpsertContactRequest) Validate() (contact *Contact, workspaceID string, err error) {
	if r.WorkspaceID == "" {
		return nil, "", fmt.Errorf("workspace_id is required")
	}
	jsonResult := gjson.ParseBytes(r.Contact)
	if !jsonResult.Exists() {
		return nil, "", fmt.Errorf("contact field is required")
	}
	contact, err = FromJSON(jsonResult)
	if err != nil {
		return nil, "", fmt.Errorf("invalid contact: %w", err)
	}
	contact.Companies = ParseContactCompaniesInput(jsonResult)
	return contact, r.WorkspaceID, nil
}

type BatchImportContactsResponse struct {
	Operations []*UpsertContactOperation `json:"operations"`
	Error      string                    `json:"error,omitempty"`
	// LinkedByEmailDomain counts the links the call created from the domains of the emails
	// (option link_companies_by_email_domain), once committed.
	LinkedByEmailDomain int `json:"linked_by_email_domain"`

	// Err carries the typed error behind Error when the import was refused — for
	// lack of a permission, or because the credential could not be authenticated
	// at all. Error is prose, so a typed error set there alone cannot be reached
	// by errors.As and the handler has nothing to answer 401 or 403 with, leaving
	// a revoked key reported as a client mistake. Not serialized: Error stays the
	// wire form every client already reads.
	Err error `json:"-"`
}

const (
	UpsertContactOperationCreate = "create"
	UpsertContactOperationUpdate = "update"
	UpsertContactOperationError  = "error"

	// BulkImportChunkSize is the max contacts per INSERT query.
	// 500 * 40 params = 20,000 (safely under PostgreSQL's 65,535 param limit).
	BulkImportChunkSize = 500

	// BulkListAssignMaxRows is the max rows (email x listID cross-product) per INSERT.
	// 13,000 * 5 params = 65,000 (safely under PostgreSQL's 65,535 param limit).
	BulkListAssignMaxRows = 13000
)

type UpsertContactOperation struct {
	// ContactID is the id of the contact created or updated; empty on an error.
	ContactID string `json:"contact_id,omitempty"`
	// Email is the email of the contact after the write. On an error it is the email the
	// request gave, which is empty when the request designated its contact otherwise.
	Email  string `json:"email"`
	Action string `json:"action"` // create or update or error
	Error  string `json:"error,omitempty"`

	// Contact is the stored row read back after the write. An upsert merges field
	// by field, so what the caller sent is not what the database now holds: the
	// resolved external_id, the timezone, the custom fields as merged and the
	// timestamps the database assigned are all unknowable from the request alone,
	// and an automation step chaining off this response has nothing else to map.
	//
	// omitempty because this is additive: a client that predates the field sees
	// the exact wire shape it saw before. It is also why a failed read-back leaves
	// this nil rather than failing the operation — the write has already committed,
	// and reporting an error there would invite a retry of a successful upsert.
	Contact *Contact `json:"contact,omitempty"`

	// Err carries the typed error behind Error when the upsert was refused — for
	// lack of a permission or for a failed authentication — for the same reason as
	// on BatchImportContactsResponse. A genuine per-contact failure (invalid
	// contact, repository error) leaves it nil and keeps reporting through Error
	// alone.
	Err error `json:"-"`
}

// ContactService provides operations for managing contacts
type ContactService interface {
	// GetContactByID retrieves a contact by its id
	GetContactByID(ctx context.Context, workspaceID string, id string) (*Contact, error)

	// GetContactByEmail retrieves a contact by email
	GetContactByEmail(ctx context.Context, workspaceID string, email string) (*Contact, error)

	// GetContactByExternalID retrieves a contact by external ID
	GetContactByExternalID(ctx context.Context, workspaceID string, externalID string) (*Contact, error)

	// GetContacts retrieves contacts with filters and pagination
	GetContacts(ctx context.Context, req *GetContactsRequest) (*GetContactsResponse, error)

	// ContactsWithCompanies returns the contacts, in their order, each with its links to
	// companies that are not being deleted. It needs contacts:read.
	ContactsWithCompanies(ctx context.Context, workspaceID string, contacts []*Contact) ([]*ContactWithCompanies, error)

	// DeleteContact deletes the contact a designation names and erases what it left. An
	// email nobody holds is not an error: the erasure of a contact already deleted at that
	// address is finished. An id nobody has, with no erasure left to finish, is
	// ErrContactNotFound.
	DeleteContact(ctx context.Context, workspaceID string, contact ContactDesignation, opts DeleteContactOptions) error

	// BatchImportContacts imports a batch of contacts (create or update)
	BatchImportContacts(ctx context.Context, workspaceID string, contacts []*Contact, listIDs []string, opts ContactImportOptions) *BatchImportContactsResponse

	// UpsertContact creates a new contact or updates the one its identifiers designate
	// (ResolveContactUpsert). The options narrow what the caller may designate and change.
	UpsertContact(ctx context.Context, workspaceID string, contact *Contact, opts ...ContactUpsertOption) UpsertContactOperation

	// CountContacts returns the total number of contacts in a workspace
	CountContacts(ctx context.Context, workspaceID string) (int, error)
}

// ContactRepository is the interface for contact operations
// BulkUpsertResult represents the result of a single contact upsert operation in a bulk operation
type BulkUpsertResult struct {
	ID    string
	Email string
	IsNew bool // true if inserted, false if updated
}

type ContactRepository interface {
	// GetContactByID retrieves a contact by its id. An id that is not a UUID designates
	// nobody: ErrContactNotFound.
	GetContactByID(ctx context.Context, workspaceID, id string) (*Contact, error)

	// GetContactByEmail retrieves a contact by email
	GetContactByEmail(ctx context.Context, workspaceID, email string) (*Contact, error)

	// GetContactByExternalID retrieves a contact by external ID
	GetContactByExternalID(ctx context.Context, workspaceID string, externalID string) (*Contact, error)

	// GetContacts retrieves contacts with filtering and pagination
	GetContacts(ctx context.Context, req *GetContactsRequest) (*GetContactsResponse, error)

	// DeleteContact deletes a contact
	DeleteContact(ctx context.Context, workspaceID string, email string) error

	// UpsertContact creates the contact, or updates the one its id, email and external_id
	// designate, and reports whether it created one. On success contact carries the id and
	// the email of the stored row, which is how a caller reads it back: the email of the
	// request can designate someone else a moment later.
	//
	// An id that designates nobody is ErrContactNotFound; identifiers that designate
	// several contacts, or a change of email the options refuse, are an
	// *ErrContactIdentityConflict; a write that keeps meeting concurrent ones is an
	// *ErrContactIdentityConflict without detail, or ErrContactUpsertConflict for a caller
	// that cannot change an email.
	UpsertContact(ctx context.Context, workspaceID string, contact *Contact, opts ...ContactUpsertOption) (bool, error)

	// CreateContactIfAbsent inserts the contact and reports whether it landed,
	// leaving an existing row untouched. For callers that may only ever ADD a
	// contact, never modify one — an unauthenticated caller must not be able to
	// rewrite a stored profile by naming its address.
	CreateContactIfAbsent(ctx context.Context, workspaceID string, contact *Contact) (bool, error)

	// BulkUpsertContacts creates or updates multiple contacts in a single operation. Its
	// contacts are designated by their email alone: none may carry an id, and an
	// external_id another contact holds fails the whole operation with
	// ErrContactUpsertConflict, for the caller to apply the contacts one by one.
	BulkUpsertContacts(ctx context.Context, workspaceID string, contacts []*Contact) ([]BulkUpsertResult, error)

	// GetContactsForBroadcast retrieves contacts based on broadcast audience settings, in the
	// order of their ids. afterID is the id of the last contact of the previous batch (empty
	// for the first batch): a contact whose email changes during the send is served once.
	GetContactsForBroadcast(ctx context.Context, workspaceID string, audience AudienceSettings, limit int, afterID string) ([]*ContactWithList, error)

	// CountContactsForBroadcast counts contacts based on broadcast audience settings
	CountContactsForBroadcast(ctx context.Context, workspaceID string, audience AudienceSettings) (int, error)

	// Count returns the total number of contacts in a workspace
	Count(ctx context.Context, workspaceID string) (int, error)

	// GetBatchForSegment retrieves a batch of contact ids for segment processing, in id order
	GetBatchForSegment(ctx context.Context, workspaceID string, offset int64, limit int) ([]string, error)

	// GetBatchForSegmentAfter retrieves up to limit contact ids greater than afterContactID, in
	// id order; an empty afterContactID starts from the first contact. Paging by the last id
	// seen, rather than by offset, keeps a contact deleted or created mid-scan from shifting the
	// window and making the scan skip another contact, and an id never changes.
	GetBatchForSegmentAfter(ctx context.Context, workspaceID string, afterContactID string, limit int) ([]string, error)

	// MarkEmailsAsBounced flips contact_lists.status to 'bounced' on every row
	// of the contact that holds each given email when it runs, except where the
	// row is already 'bounced' or
	// 'complained'. The row of a contact removed from a list takes the bounce
	// too and stays removed. The track_contact_list_changes trigger emits
	// list.bounced for a row still on the list; a removed row's bounce records
	// nothing. The webhook applies with it a bounce received for the first time;
	// one the provider posts again goes through MarkEmailsAsBouncedUnchangedSince.
	MarkEmailsAsBounced(ctx context.Context, workspaceID string, emails []string, at time.Time) error

	// MarkEmailsAsBouncedUnchangedSince is MarkEmailsAsBounced restricted, for
	// each email, to the rows whose updated_at is at or before that email's
	// reference time. It applies a bounce the provider posts again: a row
	// changed since Notifuse first received the bounce, such as a bounce
	// cleared or a contact subscribed again, keeps its status. An empty map
	// runs no query.
	MarkEmailsAsBouncedUnchangedSince(ctx context.Context, workspaceID string, since map[string]time.Time, at time.Time) error

	// MarkEmailsAsBouncedAt is MarkEmailsAsBounced with each email bounced at its own time,
	// in one statement: the demo seed applies the bounces of a history spread over days. An
	// empty map runs no query.
	MarkEmailsAsBouncedAt(ctx context.Context, workspaceID string, bouncedAt map[string]time.Time) error
}

// FromJSON parses JSON data into a Contact struct
// The JSON data can be provided as a []byte or as a gjson.Result
func FromJSON(data interface{}) (*Contact, error) {
	var jsonResult gjson.Result

	switch v := data.(type) {
	case []byte:
		jsonResult = gjson.ParseBytes(v)
	case gjson.Result:
		jsonResult = v
	case string:
		jsonResult = gjson.Parse(v)
	default:
		return nil, fmt.Errorf("unsupported data type: %T", data)
	}

	// The identifiers: an id, an email, an external_id, at least one. The email is
	// normalized for consistent storage and lookups.
	id := strings.ToLower(strings.TrimSpace(jsonResult.Get("id").String()))
	if id != "" && !IsContactID(id) {
		return nil, fmt.Errorf("id must be a UUID")
	}
	email := NormalizeEmail(jsonResult.Get("email").String())
	if email == "" {
		if id == "" && strings.TrimSpace(jsonResult.Get("external_id").String()) == "" {
			return nil, fmt.Errorf("email is required")
		}
	} else if !govalidator.IsEmail(email) {
		return nil, fmt.Errorf("invalid email format")
	}

	contact := &Contact{
		ID:    id,
		Email: email,
	}

	// Parse nullable string fields
	if err := parseNullableString(jsonResult, "external_id", &contact.ExternalID); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "timezone", &contact.Timezone); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "language", &contact.Language); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "first_name", &contact.FirstName); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "last_name", &contact.LastName); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "full_name", &contact.FullName); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "phone", &contact.Phone); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "address_line_1", &contact.AddressLine1); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "address_line_2", &contact.AddressLine2); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "country", &contact.Country); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "postcode", &contact.Postcode); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "state", &contact.State); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "job_title", &contact.JobTitle); err != nil {
		return nil, err
	}

	// Parse custom string fields
	if err := parseNullableString(jsonResult, "custom_string_1", &contact.CustomString1); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "custom_string_2", &contact.CustomString2); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "custom_string_3", &contact.CustomString3); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "custom_string_4", &contact.CustomString4); err != nil {
		return nil, err
	}
	if err := parseNullableString(jsonResult, "custom_string_5", &contact.CustomString5); err != nil {
		return nil, err
	}

	// Parse custom number fields
	if err := parseNullableFloat(jsonResult, "custom_number_1", &contact.CustomNumber1); err != nil {
		return nil, err
	}
	if err := parseNullableFloat(jsonResult, "custom_number_2", &contact.CustomNumber2); err != nil {
		return nil, err
	}
	if err := parseNullableFloat(jsonResult, "custom_number_3", &contact.CustomNumber3); err != nil {
		return nil, err
	}
	if err := parseNullableFloat(jsonResult, "custom_number_4", &contact.CustomNumber4); err != nil {
		return nil, err
	}
	if err := parseNullableFloat(jsonResult, "custom_number_5", &contact.CustomNumber5); err != nil {
		return nil, err
	}

	// Parse custom datetime fields
	if err := parseNullableTime(jsonResult, "custom_datetime_1", &contact.CustomDatetime1); err != nil {
		return nil, err
	}
	if err := parseNullableTime(jsonResult, "custom_datetime_2", &contact.CustomDatetime2); err != nil {
		return nil, err
	}
	if err := parseNullableTime(jsonResult, "custom_datetime_3", &contact.CustomDatetime3); err != nil {
		return nil, err
	}
	if err := parseNullableTime(jsonResult, "custom_datetime_4", &contact.CustomDatetime4); err != nil {
		return nil, err
	}
	if err := parseNullableTime(jsonResult, "custom_datetime_5", &contact.CustomDatetime5); err != nil {
		return nil, err
	}

	// Tracking consent
	if err := parseNullableString(jsonResult, "tracking_opens_consent", &contact.TrackingOpensConsent); err != nil {
		return nil, err
	}
	contact.TrackingOpensConsent = canonicalTrackingConsent(contact.TrackingOpensConsent)
	if err := ValidateTrackingConsentValue(TrackingConsentValue(contact.TrackingOpensConsent)); err != nil {
		return nil, fmt.Errorf("tracking_opens_consent: %w", err)
	}
	if err := parseNullableString(jsonResult, "tracking_clicks_consent", &contact.TrackingClicksConsent); err != nil {
		return nil, err
	}
	contact.TrackingClicksConsent = canonicalTrackingConsent(contact.TrackingClicksConsent)
	if err := ValidateTrackingConsentValue(TrackingConsentValue(contact.TrackingClicksConsent)); err != nil {
		return nil, fmt.Errorf("tracking_clicks_consent: %w", err)
	}
	if err := parseNullableString(jsonResult, "tracking_consent_source", &contact.TrackingConsentSource); err != nil {
		return nil, err
	}
	if err := parseNullableTime(jsonResult, "tracking_consent_updated_at", &contact.TrackingConsentUpdatedAt); err != nil {
		return nil, err
	}

	// Parse custom JSON fields if they exist
	for i := 1; i <= 5; i++ {
		field := fmt.Sprintf("custom_json_%d", i)
		if value := jsonResult.Get(field); value.Exists() {
			// Check if the value is explicitly null
			if value.Type == gjson.Null {
				// Set the field as null
				switch i {
				case 1:
					contact.CustomJSON1 = &NullableJSON{Data: nil, IsNull: true}
				case 2:
					contact.CustomJSON2 = &NullableJSON{Data: nil, IsNull: true}
				case 3:
					contact.CustomJSON3 = &NullableJSON{Data: nil, IsNull: true}
				case 4:
					contact.CustomJSON4 = &NullableJSON{Data: nil, IsNull: true}
				case 5:
					contact.CustomJSON5 = &NullableJSON{Data: nil, IsNull: true}
				}
				continue
			}

			// Any JSON value is stored, not objects and arrays alone.
			//
			// The column is jsonb, which holds a scalar perfectly well, and the
			// other endpoint that writes these slots already did: lists.subscribe
			// decodes its contact through encoding/json into NullableJSON, whose
			// UnmarshalJSON takes whatever parses. So the two endpoints disagreed
			// about the same five columns — the same body storing "gold" through
			// lists.subscribe and answering 400 through contacts.upsert or
			// contacts.import — and only this branch made them differ.
			//
			// Widening rather than tightening the other side because the strict
			// reading was never enforceable: the value is only ever read back with
			// jsonb subscripting and ->>, which answer NULL on a scalar rather
			// than raising.
			// Set the custom JSON field
			switch i {
			case 1:
				contact.CustomJSON1 = &NullableJSON{Data: value.Value(), IsNull: false}
			case 2:
				contact.CustomJSON2 = &NullableJSON{Data: value.Value(), IsNull: false}
			case 3:
				contact.CustomJSON3 = &NullableJSON{Data: value.Value(), IsNull: false}
			case 4:
				contact.CustomJSON4 = &NullableJSON{Data: value.Value(), IsNull: false}
			case 5:
				contact.CustomJSON5 = &NullableJSON{Data: value.Value(), IsNull: false}
			}
		}
	}

	return contact, nil
}

// trimUnicodeSpace trims all Unicode whitespace characters from a string,
// including non-breaking space (NBSP, U+00A0) which is not trimmed by strings.TrimSpace.
// This is important for CSV imports where NBSP characters can prevent email delivery.
func trimUnicodeSpace(s string) string {
	return strings.TrimFunc(s, unicode.IsSpace)
}

// NormalizeEmail normalizes an email address by trimming whitespace and converting to lowercase.
// This ensures consistent storage and lookups regardless of input case.
func NormalizeEmail(email string) string {
	return strings.ToLower(trimUnicodeSpace(email))
}

// Helper functions for parsing nullable fields from JSON
func parseNullableString(result gjson.Result, field string, target **NullableString) error {
	if value := result.Get(field); value.Exists() {
		switch value.Type {
		case gjson.Null:
			*target = &NullableString{IsNull: true}
		case gjson.String:
			*target = &NullableString{String: trimUnicodeSpace(value.String()), IsNull: false}
		default:
			return fmt.Errorf("invalid type for %s: expected string, got %s", field, value.Type)
		}
	}
	return nil
}

func parseNullableFloat(result gjson.Result, field string, target **NullableFloat64) error {
	if value := result.Get(field); value.Exists() {
		switch value.Type {
		case gjson.Null:
			*target = &NullableFloat64{IsNull: true}
		case gjson.Number:
			*target = &NullableFloat64{Float64: value.Float(), IsNull: false}
		default:
			return fmt.Errorf("invalid type for %s: expected number, got %s", field, value.Type)
		}
	}
	return nil
}

func parseNullableTime(result gjson.Result, field string, target **NullableTime) error {
	if value := result.Get(field); value.Exists() {
		switch value.Type {
		case gjson.Null:
			*target = &NullableTime{IsNull: true}
		case gjson.String:
			t, err := time.Parse(time.RFC3339, value.String())
			if err != nil {
				return fmt.Errorf("invalid time format for %s: %v", field, err)
			}
			*target = &NullableTime{Time: t, IsNull: false}
		default:
			return fmt.Errorf("invalid type for %s: expected string, got %s", field, value.Type)
		}
	}
	return nil
}

// Merge updates non-nil fields from another contact
func (c *Contact) Merge(other *Contact) {
	if other == nil {
		return
	}

	// Required fields
	if other.Email != "" {
		c.Email = other.Email
	}

	// Optional fields
	if other.ExternalID != nil {
		c.ExternalID = other.ExternalID
	}
	if other.Timezone != nil {
		c.Timezone = other.Timezone
	}
	if other.Language != nil {
		c.Language = other.Language
	}
	if other.FirstName != nil {
		c.FirstName = other.FirstName
	}
	if other.LastName != nil {
		c.LastName = other.LastName
	}
	if other.FullName != nil {
		c.FullName = other.FullName
	}
	if other.Phone != nil {
		c.Phone = other.Phone
	}
	if other.AddressLine1 != nil {
		c.AddressLine1 = other.AddressLine1
	}
	if other.AddressLine2 != nil {
		c.AddressLine2 = other.AddressLine2
	}
	if other.Country != nil {
		c.Country = other.Country
	}
	if other.Postcode != nil {
		c.Postcode = other.Postcode
	}
	if other.State != nil {
		c.State = other.State
	}
	if other.JobTitle != nil {
		c.JobTitle = other.JobTitle
	}

	// Custom string fields
	if other.CustomString1 != nil {
		c.CustomString1 = other.CustomString1
	}
	if other.CustomString2 != nil {
		c.CustomString2 = other.CustomString2
	}
	if other.CustomString3 != nil {
		c.CustomString3 = other.CustomString3
	}
	if other.CustomString4 != nil {
		c.CustomString4 = other.CustomString4
	}
	if other.CustomString5 != nil {
		c.CustomString5 = other.CustomString5
	}

	// Custom number fields
	if other.CustomNumber1 != nil {
		c.CustomNumber1 = other.CustomNumber1
	}
	if other.CustomNumber2 != nil {
		c.CustomNumber2 = other.CustomNumber2
	}
	if other.CustomNumber3 != nil {
		c.CustomNumber3 = other.CustomNumber3
	}
	if other.CustomNumber4 != nil {
		c.CustomNumber4 = other.CustomNumber4
	}
	if other.CustomNumber5 != nil {
		c.CustomNumber5 = other.CustomNumber5
	}

	// Custom datetime fields
	if other.CustomDatetime1 != nil {
		c.CustomDatetime1 = other.CustomDatetime1
	}
	if other.CustomDatetime2 != nil {
		c.CustomDatetime2 = other.CustomDatetime2
	}
	if other.CustomDatetime3 != nil {
		c.CustomDatetime3 = other.CustomDatetime3
	}
	if other.CustomDatetime4 != nil {
		c.CustomDatetime4 = other.CustomDatetime4
	}
	if other.CustomDatetime5 != nil {
		c.CustomDatetime5 = other.CustomDatetime5
	}

	// Custom JSON fields
	if other.CustomJSON1 != nil {
		c.CustomJSON1 = other.CustomJSON1
	}
	if other.CustomJSON2 != nil {
		c.CustomJSON2 = other.CustomJSON2
	}
	if other.CustomJSON3 != nil {
		c.CustomJSON3 = other.CustomJSON3
	}
	if other.CustomJSON4 != nil {
		c.CustomJSON4 = other.CustomJSON4
	}
	if other.CustomJSON5 != nil {
		c.CustomJSON5 = other.CustomJSON5
	}

	// Tracking consent
	if other.TrackingOpensConsent != nil {
		c.TrackingOpensConsent = other.TrackingOpensConsent
	}
	if other.TrackingClicksConsent != nil {
		c.TrackingClicksConsent = other.TrackingClicksConsent
	}
	if other.TrackingConsentSource != nil {
		c.TrackingConsentSource = other.TrackingConsentSource
	}
	if other.TrackingConsentUpdatedAt != nil {
		c.TrackingConsentUpdatedAt = other.TrackingConsentUpdatedAt
	}

	// Update timestamps
	if !other.CreatedAt.IsZero() {
		c.CreatedAt = other.CreatedAt
	}
	if !other.UpdatedAt.IsZero() {
		c.UpdatedAt = other.UpdatedAt
	}

	// Update DB timestamps
	if !other.DBCreatedAt.IsZero() {
		c.DBCreatedAt = other.DBCreatedAt
	}
	if !other.DBUpdatedAt.IsZero() {
		c.DBUpdatedAt = other.DBUpdatedAt
	}
}

// MergeContactLists merges a new contact list into the contact's existing lists
func (c *Contact) MergeContactLists(list *ContactList) {
	// If this is the first list, initialize the slice
	if c.ContactLists == nil {
		c.ContactLists = []*ContactList{list}
		return
	}

	// Check if the list already exists
	for i, existingList := range c.ContactLists {
		if existingList.ListID == list.ListID {
			// Update the existing list
			c.ContactLists[i] = list
			return
		}
	}

	// If we get here, this is a new list, so append it
	c.ContactLists = append(c.ContactLists, list)
}

// ToMapOfAny converts the contact to a MapOfAny using JSON marshal/unmarshal
// This is useful for template rendering or API responses
func (c *Contact) ToMapOfAny() (MapOfAny, error) {
	// Marshal the contact to JSON
	jsonBytes, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal contact: %w", err)
	}

	// Unmarshal the JSON bytes into a MapOfAny
	var result MapOfAny
	if err := json.Unmarshal(jsonBytes, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal contact to map: %w", err)
	}

	return result, nil
}

// ContactWithList represents a contact with information about which list it belongs to
type ContactWithList struct {
	Contact  *Contact `json:"contact"`   // The contact
	ListID   string   `json:"list_id"`   // ID of the list that the contact belongs to
	ListName string   `json:"list_name"` // Name of the list that the contact belongs to
}
