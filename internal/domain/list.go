package domain

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"time"

	"github.com/asaskevich/govalidator"
)

//go:generate mockgen -destination mocks/mock_list_service.go -package mocks github.com/Notifuse/notifuse/internal/domain ListService
//go:generate mockgen -destination mocks/mock_list_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain ListRepository

// List represents a subscription list
type List struct {
	ID                  string             `json:"id"`
	Name                string             `json:"name"`
	IsDoubleOptin       bool               `json:"is_double_optin" db:"is_double_optin"`
	IsPublic            bool               `json:"is_public" db:"is_public"`
	Description         string             `json:"description,omitempty"`
	DoubleOptInTemplate *TemplateReference `json:"double_optin_template,omitempty"`
	CreatedAt           time.Time          `json:"created_at"`
	UpdatedAt           time.Time          `json:"updated_at"`
	DeletedAt           *time.Time         `json:"-" db:"deleted_at"`

	// ActiveCount is the number of active subscribers, set only when lists.list is called
	// with with_counts.
	ActiveCount *int `json:"active_count,omitempty"`
}

// Validate performs validation on the list fields
func (l *List) Validate() error {
	if l.ID == "" {
		return fmt.Errorf("invalid list: id is required")
	}
	if !govalidator.IsAlphanumeric(l.ID) {
		return fmt.Errorf("invalid list: id must be alphanumeric")
	}
	if len(l.ID) > 32 {
		return fmt.Errorf("invalid list: id length must be between 1 and 32")
	}

	if l.Name == "" {
		return fmt.Errorf("invalid list: name is required")
	}
	if len(l.Name) > 255 {
		return fmt.Errorf("invalid list: name length must be between 1 and 255")
	}

	// Validate optional template references if they exist
	if l.DoubleOptInTemplate != nil {
		if err := l.DoubleOptInTemplate.Validate(); err != nil {
			return fmt.Errorf("invalid list: double opt-in template: %w", err)
		}
	}

	return nil
}

// For database scanning
type dbList struct {
	ID                  string
	Name                string
	IsDoubleOptin       bool
	IsPublic            bool
	Description         string
	DoubleOptInTemplate *TemplateReference
	CreatedAt           time.Time
	UpdatedAt           time.Time
	DeletedAt           *time.Time
}

// ScanList scans a list from the database
func ScanList(scanner interface {
	Scan(dest ...interface{}) error
}) (*List, error) {
	var dbl dbList
	if err := scanner.Scan(
		&dbl.ID,
		&dbl.Name,
		&dbl.IsDoubleOptin,
		&dbl.IsPublic,
		&dbl.Description,
		&dbl.DoubleOptInTemplate,
		&dbl.CreatedAt,
		&dbl.UpdatedAt,
		&dbl.DeletedAt,
	); err != nil {
		return nil, err
	}

	l := &List{
		ID:                  dbl.ID,
		Name:                dbl.Name,
		IsDoubleOptin:       dbl.IsDoubleOptin,
		IsPublic:            dbl.IsPublic,
		Description:         dbl.Description,
		DoubleOptInTemplate: dbl.DoubleOptInTemplate,
		CreatedAt:           dbl.CreatedAt,
		UpdatedAt:           dbl.UpdatedAt,
		DeletedAt:           dbl.DeletedAt,
	}

	return l, nil
}

// Request/Response types
type CreateListRequest struct {
	WorkspaceID         string             `json:"workspace_id"`
	ID                  string             `json:"id"`
	Name                string             `json:"name"`
	IsDoubleOptin       bool               `json:"is_double_optin"`
	IsPublic            bool               `json:"is_public"`
	Description         string             `json:"description,omitempty"`
	DoubleOptInTemplate *TemplateReference `json:"double_optin_template,omitempty"`
}

func (r *CreateListRequest) Validate() (list *List, workspaceID string, err error) {
	if r.WorkspaceID == "" {
		return nil, "", fmt.Errorf("invalid create list request: workspace_id is required")
	}
	if r.ID == "" {
		return nil, "", fmt.Errorf("invalid create list request: id is required")
	}
	if !govalidator.IsAlphanumeric(r.ID) {
		return nil, "", fmt.Errorf("invalid create list request: id must be alphanumeric")
	}
	if len(r.ID) > 32 {
		return nil, "", fmt.Errorf("invalid create list request: id length must be between 1 and 32")
	}

	if r.Name == "" {
		return nil, "", fmt.Errorf("invalid create list request: name is required")
	}
	if len(r.Name) > 255 {
		return nil, "", fmt.Errorf("invalid create list request: name length must be between 1 and 255")
	}

	// Validate optional template references if they exist
	if r.DoubleOptInTemplate != nil {
		if err := r.DoubleOptInTemplate.Validate(); err != nil {
			return nil, "", fmt.Errorf("invalid create list request: double opt-in template: %w", err)
		}
	}

	if r.IsDoubleOptin && r.DoubleOptInTemplate == nil {
		return nil, "", fmt.Errorf("invalid create list request: double opt-in template is required when is_double_optin is true")
	}

	return &List{
		ID:                  r.ID,
		Name:                r.Name,
		IsDoubleOptin:       r.IsDoubleOptin,
		IsPublic:            r.IsPublic,
		Description:         r.Description,
		DoubleOptInTemplate: r.DoubleOptInTemplate,
	}, r.WorkspaceID, nil
}

type GetListsRequest struct {
	WorkspaceID string `json:"workspace_id"`
	WithCounts  bool   `json:"with_counts,omitempty"`
}

func (r *GetListsRequest) FromURLParams(queryParams url.Values) (err error) {
	r.WorkspaceID = queryParams.Get("workspace_id")
	if v := queryParams.Get("with_counts"); v != "" {
		if r.WithCounts, err = strconv.ParseBool(v); err != nil {
			return fmt.Errorf("invalid get lists request: with_counts must be a boolean")
		}
	}

	if r.WorkspaceID == "" {
		return fmt.Errorf("invalid get lists request: workspace_id is required")
	}
	if len(r.WorkspaceID) > 20 {
		return fmt.Errorf("invalid get lists request: workspace_id length must be between 1 and 20")
	}

	return nil
}

type GetListRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

func (r *GetListRequest) FromURLParams(queryParams url.Values) (err error) {
	r.WorkspaceID = queryParams.Get("workspace_id")
	r.ID = queryParams.Get("id")

	if r.WorkspaceID == "" {
		return fmt.Errorf("invalid get list request: workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("invalid get list request: id is required")
	}
	if !govalidator.IsAlphanumeric(r.ID) {
		return fmt.Errorf("invalid get list request: id must be alphanumeric")
	}
	if len(r.ID) > 32 {
		return fmt.Errorf("invalid get list request: id length must be between 1 and 32")
	}

	return nil
}

// UpdateListRequest replaces the stored list wholesale: ListRepository.UpdateList
// writes every column from the List that Validate builds, so a field the body left
// out is written as its zero value rather than left alone.
//
// For the two booleans that is not survivable. is_double_optin off means new
// subscribers are activated without a confirmation email — a consent decision — and
// is_public off drops the list from the public subscription surfaces. Neither can be
// read out of silence, and the layer that could merge them with the stored row (the
// service) is not on this path, so the request records which of them the wire
// actually carried and Validate refuses the ones it did not.
type UpdateListRequest struct {
	WorkspaceID         string             `json:"workspace_id"`
	ID                  string             `json:"id"`
	Name                string             `json:"name"`
	IsDoubleOptin       bool               `json:"is_double_optin"`
	IsPublic            bool               `json:"is_public"`
	Description         string             `json:"description,omitempty"`
	DoubleOptInTemplate *TemplateReference `json:"double_optin_template,omitempty"`

	// Named for omission so that the zero value means "present": a request
	// assembled in Go has no body to read presence from, and a caller filling the
	// struct in by hand has stated every field.
	isDoubleOptinOmitted bool
	isPublicOmitted      bool
}

func (r *UpdateListRequest) UnmarshalJSON(data []byte) error {
	// The alias drops the methods, so this does not recurse.
	type alias UpdateListRequest
	if err := json.Unmarshal(data, (*alias)(r)); err != nil {
		return err
	}

	var sent map[string]json.RawMessage
	if err := json.Unmarshal(data, &sent); err != nil {
		return err
	}

	// A null counts as omitted: there is no bool a null could have meant, so it can only be a
	// serializer writing out an absent optional — and reading it as false is the silent "off"
	// this record exists to refuse.
	r.isDoubleOptinOmitted = jsonKeyOmitted(sent, "is_double_optin")
	r.isPublicOmitted = jsonKeyOmitted(sent, "is_public")

	return nil
}

func (r *UpdateListRequest) Validate() (list *List, workspaceID string, err error) {
	if r.WorkspaceID == "" {
		return nil, "", fmt.Errorf("invalid update list request: workspace_id is required")
	}
	if r.ID == "" {
		return nil, "", fmt.Errorf("invalid update list request: id is required")
	}
	if !govalidator.IsAlphanumeric(r.ID) {
		return nil, "", fmt.Errorf("invalid update list request: id must be alphanumeric")
	}
	if len(r.ID) > 32 {
		return nil, "", fmt.Errorf("invalid update list request: id length must be between 1 and 32")
	}

	if r.Name == "" {
		return nil, "", fmt.Errorf("invalid update list request: name is required")
	}
	if len(r.Name) > 255 {
		return nil, "", fmt.Errorf("invalid update list request: name length must be between 1 and 255")
	}

	// An explicit false still turns either flag off; only silence is refused.
	if r.isDoubleOptinOmitted {
		return nil, "", fmt.Errorf("invalid update list request: is_double_optin is required; omitting it would turn off confirmed opt-in and activate new subscribers without a confirmation email")
	}
	if r.isPublicOmitted {
		return nil, "", fmt.Errorf("invalid update list request: is_public is required; omitting it would hide the list from the public subscription pages")
	}

	// Validate optional template references if they exist
	if r.DoubleOptInTemplate != nil {
		if err := r.DoubleOptInTemplate.Validate(); err != nil {
			return nil, "", fmt.Errorf("invalid update list request: double opt-in template: %w", err)
		}
	}

	if r.IsDoubleOptin && r.DoubleOptInTemplate == nil {
		return nil, "", fmt.Errorf("invalid update list request: double opt-in template is required when is_double_optin is true")
	}

	return &List{
		ID:                  r.ID,
		Name:                r.Name,
		IsDoubleOptin:       r.IsDoubleOptin,
		IsPublic:            r.IsPublic,
		Description:         r.Description,
		DoubleOptInTemplate: r.DoubleOptInTemplate,
	}, r.WorkspaceID, nil
}

type DeleteListRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

func (r *DeleteListRequest) Validate() (workspaceID string, err error) {
	if r.WorkspaceID == "" {
		return "", fmt.Errorf("invalid delete list request: workspace_id is required")
	}

	if r.ID == "" {
		return "", fmt.Errorf("invalid delete list request: id is required")
	}
	if !govalidator.IsAlphanumeric(r.ID) {
		return "", fmt.Errorf("invalid delete list request: id must be alphanumeric")
	}
	if len(r.ID) > 32 {
		return "", fmt.Errorf("invalid delete list request: id length must be between 1 and 32")
	}

	return r.WorkspaceID, nil
}

type ListStats struct {
	TotalActive       int `json:"total_active"`
	TotalPending      int `json:"total_pending"`
	TotalUnsubscribed int `json:"total_unsubscribed"`
	TotalBounced      int `json:"total_bounced"`
	TotalComplained   int `json:"total_complained"`
}

type SubscribeToListsRequest struct {
	WorkspaceID string   `json:"workspace_id"`
	Contact     Contact  `json:"contact"`
	ListIDs     []string `json:"list_ids"`
	// Resubscribe sets a contact who unsubscribed from a list back to active, with no
	// double opt-in. Without it they stay unsubscribed. It clears an unsubscribe only,
	// never a bounce or a complaint, and the public subscribe route ignores it.
	Resubscribe bool `json:"resubscribe,omitempty"`
	// Honeypot is the hidden field of a sign-up form, which only a bot fills. The public
	// subscribe route drops a request that carries it; the authenticated route ignores it.
	Honeypot string `json:"honeypot,omitempty"`
	// BotProtectionToken is the Cloudflare Turnstile token of a sign-up form, checked on an
	// anonymous public subscribe when the workspace protects its sign-ups.
	BotProtectionToken string `json:"bot_protection_token,omitempty"`
	// RemoteIP is the client address the public route saw, passed on to the token check.
	// Set by the handler, never read from the body.
	RemoteIP string `json:"-"`
}

func (r *SubscribeToListsRequest) Validate() (err error) {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	// Who may designate the contact by its id is known later: an id that is not a UUID is
	// ignored for a caller that may not, and refused then for one that may.
	if err := r.Contact.ValidateBeforeRights(); err != nil {
		return fmt.Errorf("invalid contact: %w", err)
	}

	if len(r.ListIDs) == 0 {
		return fmt.Errorf("list_ids is required")
	}

	return nil
}

type UnsubscribeFromListsRequest struct {
	WorkspaceID string   `json:"wid"`
	Email       string   `json:"email"`
	EmailHMAC   string   `json:"email_hmac"`
	ListIDs     []string `json:"lids"`
	MessageID   string   `json:"mid"`
}

// from url params
func (r *UnsubscribeFromListsRequest) FromURLParams(queryParams url.Values) (err error) {
	r.WorkspaceID = queryParams.Get("workspace_id")
	r.Email = queryParams.Get("email")
	r.EmailHMAC = queryParams.Get("email_hmac")
	r.ListIDs = queryParams["list_ids"]
	r.MessageID = queryParams.Get("mid")

	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.Email == "" {
		return fmt.Errorf("email is required")
	}

	if r.MessageID == "" {
		return fmt.Errorf("message_id is required")
	}

	if len(r.ListIDs) == 0 {
		return fmt.Errorf("list_ids is required")
	}

	return nil
}

// FromOneClickURLParams parses an RFC 8058 one-click unsubscribe request from the
// List-Unsubscribe URL query string. Per RFC 8058 (section 2.1) the identifying
// parameters are carried in the URL query, not in the POST body, so the handler
// reads them from here and ignores the body. The keys match those emitted by
// BuildTemplateData when it builds the one-click unsubscribe URL (wid, email,
// email_hmac, lids, mid).
//
// email_hmac is deliberately not required here: authentication is owned by
// ListService.UnsubscribeFromLists, which verifies the HMAC against the workspace
// secret key. This method only validates that the request structurally identifies
// a contact and list(s) to act on.
func (r *UnsubscribeFromListsRequest) FromOneClickURLParams(queryParams url.Values) error {
	r.WorkspaceID = queryParams.Get("wid")
	r.Email = queryParams.Get("email")
	r.EmailHMAC = queryParams.Get("email_hmac")
	r.ListIDs = queryParams["lids"]
	r.MessageID = queryParams.Get("mid")

	if r.WorkspaceID == "" {
		return fmt.Errorf("wid is required")
	}

	if r.Email == "" {
		return fmt.Errorf("email is required")
	}

	if len(r.ListIDs) == 0 {
		return fmt.Errorf("lids is required")
	}

	return nil
}

// FromJSONBody parses a notification-center unsubscribe request from the first-party
// SPA's JSON body (the widget's "Unsubscribe" action and per-list toggle, and the
// console). Unlike the mail-client one-click POST (see FromOneClickURLParams), the SPA
// sends the identifying params as a JSON body with no query string and no
// "List-Unsubscribe=One-Click" token; the struct's json tags map the body keys
// (wid, email, email_hmac, lids, mid).
//
// email_hmac is deliberately not required here, matching FromOneClickURLParams:
// authentication is owned by ListService.UnsubscribeFromLists, which verifies the HMAC
// against the workspace secret key. This method only validates that the request
// structurally identifies a contact and list(s) to act on.
func (r *UnsubscribeFromListsRequest) FromJSONBody(body io.Reader) error {
	if err := json.NewDecoder(body).Decode(r); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}

	if r.WorkspaceID == "" {
		return fmt.Errorf("wid is required")
	}

	if r.Email == "" {
		return fmt.Errorf("email is required")
	}

	if len(r.ListIDs) == 0 {
		return fmt.Errorf("lids is required")
	}

	return nil
}

// UnsubscribedListResult reports a list a contact just unsubscribed from along with the
// short-lived undo token that lets them restore their membership on that list.
type UnsubscribedListResult struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	ResubscribeToken string `json:"resubscribe_token,omitempty"`
}

// ResubscribeRequest carries the credentials for the notification center's undo
// resubscribe endpoint (POST /resubscribe): the contact's email_hmac and the short-lived
// token minted when they unsubscribed from the list.
type ResubscribeRequest struct {
	WorkspaceID string `json:"wid"`
	Email       string `json:"email"`
	EmailHMAC   string `json:"email_hmac"`
	ListID      string `json:"lid"`
	Token       string `json:"token"`
}

func (r *ResubscribeRequest) FromJSONBody(body io.Reader) error {
	if err := json.NewDecoder(body).Decode(r); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	if r.WorkspaceID == "" {
		return fmt.Errorf("wid is required")
	}
	if r.Email == "" {
		return fmt.Errorf("email is required")
	}
	if r.EmailHMAC == "" {
		return fmt.Errorf("email_hmac is required")
	}
	if r.ListID == "" {
		return fmt.Errorf("lid is required")
	}
	if r.Token == "" {
		return fmt.Errorf("token is required")
	}
	return nil
}

// ListService provides operations for managing lists
type ListService interface {
	// SubscribeToLists subscribes a contact to a list
	SubscribeToLists(ctx context.Context, payload *SubscribeToListsRequest, hasBearerToken bool) error

	// UnsubscribeFromLists unsubscribes a contact from a list
	UnsubscribeFromLists(ctx context.Context, payload *UnsubscribeFromListsRequest, hasBearerToken bool) error

	// CreateList creates a new list
	CreateList(ctx context.Context, workspaceID string, list *List) error

	// GetListByID retrieves a list by ID
	GetListByID(ctx context.Context, workspaceID string, id string) (*List, error)

	// GetLists retrieves all lists. withCounts also sets each list's ActiveCount.
	GetLists(ctx context.Context, workspaceID string, withCounts bool) ([]*List, error)

	// UpdateList updates an existing list
	UpdateList(ctx context.Context, workspaceID string, list *List) error

	// DeleteList deletes a list by ID. While live automations use the list it deletes nothing
	// and returns *ErrListInUse, which names them only to a caller who may read automations.
	DeleteList(ctx context.Context, workspaceID string, id string) error

	GetListStats(ctx context.Context, workspaceID string, id string) (*ListStats, error)
}

type ListRepository interface {
	// CreateList creates a new list in the database
	CreateList(ctx context.Context, workspaceID string, list *List) error

	// GetListByID retrieves a list by its ID
	GetListByID(ctx context.Context, workspaceID string, id string) (*List, error)

	// GetLists retrieves all lists
	GetLists(ctx context.Context, workspaceID string) ([]*List, error)

	// CountActiveContactsByList returns the number of active subscribers of each list
	// that has any, keyed by list ID.
	CountActiveContactsByList(ctx context.Context, workspaceID string) (map[string]int, error)

	// UpdateList updates an existing list
	UpdateList(ctx context.Context, workspaceID string, list *List) error

	// DeleteList deletes a list and removes its members. While live automations use the list
	// (Automation.RequiredListIDs) it deletes nothing and returns *ErrListInUse naming them,
	// checked in the deletion's own transaction.
	DeleteList(ctx context.Context, workspaceID string, id string) error

	GetListStats(ctx context.Context, workspaceID string, id string) (*ListStats, error)
}

// ErrListNotFound is returned when a list is not found
type ErrListNotFound struct {
	Message string
}

func (e *ErrListNotFound) Error() string {
	return e.Message
}

// ErrListExists is returned on a UNIQUE violation (PG 23505) of the lists primary key:
// the id is taken. The handler turns it into a 400 naming the problem; without it the
// caller gets a 500 "Failed to create list" and no way to learn the id is in use.
//
// Deleted reports that the id belongs to a soft-deleted list. Deletion only stamps
// deleted_at, so the row keeps its id while lists.get and lists.list no longer show it:
// without saying so, the author is told the id is in use by a list nobody can see.
type ErrListExists struct {
	Message string
	Deleted bool
}

func (e *ErrListExists) Error() string {
	return e.Message
}

// ListRef names a list in an answer that has to tell the caller which ones are involved.
type ListRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Missing marks a list with no row at all, named by its id: one that does not exist,
	// rather than one that was deleted.
	Missing bool `json:"missing,omitempty"`
}

// label is how a message names the list: by name, or by id when there is no row to take a
// name from.
func (l ListRef) label() string {
	if l.Name != "" {
		return l.Name
	}
	return l.ID
}

// ErrListInUse refuses the deletion of a list that live automations require (see
// Automation.RequiredListIDs). Paused and draft automations do not hold a list: they cannot go
// live again while it is deleted.
//
// It answers 409: nothing is wrong with the request, the list is in use, and pausing the
// automations it names, or counts, is what lets the deletion through.
type ErrListInUse struct {
	ListID   string
	ListName string
	// Automations names the live automations that use the list. It is empty in the refusal
	// given to a caller who may not read automations (WithoutAutomations), which counts them
	// instead.
	Automations []AutomationRef
	// AutomationCount is how many live automations use the list, whether or not they are named.
	AutomationCount int
}

// NewErrListInUse refuses the deletion of a list, naming the live automations that use it.
func NewErrListInUse(listID, listName string, automations []AutomationRef) *ErrListInUse {
	return &ErrListInUse{
		ListID:          listID,
		ListName:        listName,
		Automations:     automations,
		AutomationCount: len(automations),
	}
}

// WithoutAutomations is the same refusal for a caller who may not read automations: it says how
// many use the list and names none of them, since a name or an id would disclose an automation
// across a permission the caller does not have.
func (e *ErrListInUse) WithoutAutomations() *ErrListInUse {
	return &ErrListInUse{ListID: e.ListID, ListName: e.ListName, AutomationCount: e.AutomationCount}
}

func (e *ErrListInUse) Error() string {
	list := quoted(ListRef{ID: e.ListID, Name: e.ListName}.label())
	if len(e.Automations) == 0 {
		if e.AutomationCount == 1 {
			return fmt.Sprintf("cannot delete list %s while 1 live automation uses it: ask someone with access to automations to pause it", list)
		}
		return fmt.Sprintf("cannot delete list %s while %d live automations use it: ask someone with access to automations to pause them",
			list, e.AutomationCount)
	}

	names := make([]string, len(e.Automations))
	for i, automation := range e.Automations {
		names[i] = automation.Name
	}
	if len(names) == 1 {
		return fmt.Sprintf("cannot delete list %s while the live automation %s uses it: pause the automation first, or change it to stop using the list",
			list, quotedNames(names))
	}
	return fmt.Sprintf("cannot delete list %s while the live automations %s use it: pause the automations first, or change them to stop using the list",
		list, quotedNames(names))
}
