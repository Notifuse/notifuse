package broadcast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/templatecompanies"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
)

// broadcastUTM returns the UTM parameters of an email. It is a copy: the broadcast is shared across
// recipients, and utm_content, the template by default, differs between the variations of an A/B test.
func broadcastUTM(broadcast *domain.Broadcast, templateID string) domain.UTMParameters {
	var utm domain.UTMParameters
	if broadcast.UTMParameters != nil {
		utm = *broadcast.UTMParameters
	}
	if utm.Content == "" {
		utm.Content = templateID
	}
	return utm
}

// recipientDataInput is what the template data of a recipient is made from.
type recipientDataInput struct {
	WorkspaceID string
	SecretKey   string
	Endpoint    string
	WebsiteURL  string
	Broadcast   *domain.Broadcast
	TemplateID  string
	MessageID   string
	Recipient   *domain.ContactWithList
	Tracking    domain.EmailTrackingDecision
}

// recipientData builds the template data of a recipient, with the system variables (unsubscribe_url,
// notification_center_url, etc.). It mints no identity token: BuildTemplateData never looks at it, and
// renderEmail mints the one of this recipient for the link rewriter. A second one here would encrypt a
// live per-recipient credential once more per contact, and park it in a struct nothing reads.
func recipientData(in recipientDataInput) (domain.MapOfAny, error) {
	utm := broadcastUTM(in.Broadcast, in.TemplateID)
	tracking := notifuse_mjml.TrackingSettings{
		Endpoint:    in.Endpoint,
		UTMSource:   utm.Source,
		UTMMedium:   utm.Medium,
		UTMCampaign: utm.Campaign,
		UTMContent:  utm.Content,
		UTMTerm:     utm.Term,
		WorkspaceID: in.WorkspaceID,
		MessageID:   in.MessageID,
	}
	in.Tracking.Apply(&tracking)
	return domain.BuildTemplateData(domain.TemplateDataRequest{
		WorkspaceID:         in.WorkspaceID,
		WorkspaceSecretKey:  in.SecretKey,
		WorkspaceWebsiteURL: in.WebsiteURL,
		ContactWithList:     *in.Recipient,
		MessageID:           in.MessageID,
		TrackingSettings:    tracking,
		Broadcast:           in.Broadcast,
		WebVersion:          true,
	})
}

func recipientFeedPayload(workspaceID string, broadcast *domain.Broadcast, recipient *domain.ContactWithList) *domain.RecipientFeedRequestPayload {
	return &domain.RecipientFeedRequestPayload{
		Contact:   domain.BuildRecipientFeedContact(recipient.Contact),
		List:      domain.RecipientFeedList{ID: recipient.ListID, Name: recipient.ListName},
		Broadcast: domain.RecipientFeedBroadcast{ID: broadcast.ID, Name: broadcast.Name},
		Workspace: domain.RecipientFeedWorkspace{ID: workspaceID},
	}
}

// renderInput is what an email of a broadcast is rendered from.
type renderInput struct {
	WorkspaceID     string
	SecretKey       string
	Endpoint        string
	WebAnalytics    *domain.WebAnalyticsSettings
	DefaultLanguage string
	Broadcast       *domain.Broadcast
	Template        *domain.Template
	MessageID       string
	Email           string
	ContactID       string
	ContactLanguage string
	Data            map[string]interface{}
	Tracking        domain.EmailTrackingDecision
	// Sender returns the sender of the email. It is given the one of the template.
	Sender func(templateSenderID string) (*domain.EmailSender, error)
	// SharedTemplate tells that other emails are rendered from the same template meanwhile.
	SharedTemplate bool
}

// RenderedEmail is an email of a broadcast, rendered for a recipient.
type RenderedEmail struct {
	Sender   *domain.EmailSender
	Subject  string
	HTML     string
	Text     string
	ReplyTo  string
	Language string
	Tracking domain.EmailTrackingDecision
	Data     domain.MapOfAny
}

// renderEmail renders an email. warned holds the template versions whose custom text could not be used and
// was already logged.
func renderEmail(in renderInput, log logger.Logger, warned *sync.Map) (*RenderedEmail, error) {
	utm := broadcastUTM(in.Broadcast, in.Template.ID)

	// This builds one email for one recipient, so the token minted here is that recipient's own. A
	// mint failure is logged and the email is built without it: an unidentified visit costs analytics
	// precision, a dropped email costs the email. No token is minted when the recipient's click consent
	// does not allow it.
	var identifyToken string
	var identifyAllowedHosts []string
	if in.Tracking.Identify {
		var err error
		identifyToken, identifyAllowedHosts, err = mintIdentifyToken(in.Email, in.ContactID, in.SecretKey, in.WebAnalytics)
		if err != nil {
			log.WithFields(map[string]interface{}{
				"broadcast_id": in.Broadcast.ID,
				"workspace_id": in.WorkspaceID,
				"contact_id":   in.ContactID,
				"error":        err.Error(),
			}).Warn("Failed to mint web analytics identity token, enqueueing without it")
		}
	}
	tracking := notifuse_mjml.TrackingSettings{
		Endpoint:             in.Endpoint,
		UTMSource:            utm.Source,
		UTMMedium:            utm.Medium,
		UTMCampaign:          utm.Campaign,
		UTMContent:           utm.Content,
		UTMTerm:              utm.Term,
		WorkspaceID:          in.WorkspaceID,
		MessageID:            in.MessageID,
		IdentifyToken:        identifyToken,
		IdentifyAllowedHosts: identifyAllowedHosts,
		SigningKey:           domain.TrackingSigningKey(in.SecretKey),
	}
	in.Tracking.Apply(&tracking)

	language := in.Template.ResolvedLanguage(in.ContactLanguage, in.DefaultLanguage)
	content := in.Template.EmailContentForLanguage(language)
	if content == nil {
		return nil, fmt.Errorf("email content not available after language resolution")
	}
	sender, err := in.Sender(content.SenderID)
	if err != nil {
		return nil, err
	}

	compileReq := notifuse_mjml.CompileTemplateRequest{
		WorkspaceID:      in.WorkspaceID,
		MessageID:        in.MessageID,
		TemplateData:     in.Data,
		TrackingSettings: tracking,
	}
	// Wires the resolved variant's tree/source + its inbox-preview override.
	content.ApplyToCompileRequest(&compileReq, nil)
	if in.SharedTemplate && compileReq.VisualEditorTree != nil && compileReq.SubjectPreviewOverride != nil {
		// The compilation writes the preview text in the tree.
		if compileReq.VisualEditorTree, err = copyTree(compileReq.VisualEditorTree); err != nil {
			return nil, err
		}
	}
	compiled, err := notifuse_mjml.CompileTemplate(compileReq)
	if err != nil {
		return nil, fmt.Errorf("failed to compile template: %w", err)
	}
	if !compiled.Success || compiled.HTML == nil {
		errMsg := "template compilation failed"
		if compiled.Error != nil {
			errMsg = compiled.Error.Message
		}
		return nil, errors.New(errMsg)
	}
	if compiled.TextError != "" {
		key := fmt.Sprintf("%s/%s/%d", in.WorkspaceID, in.Template.ID, in.Template.Version)
		if _, logged := warned.LoadOrStore(key, true); !logged {
			log.WithFields(map[string]interface{}{
				"broadcast_id":     in.Broadcast.ID,
				"workspace_id":     in.WorkspaceID,
				"template_id":      in.Template.ID,
				"template_version": in.Template.Version,
				"error":            compiled.TextError,
			}).Warn("Custom text version could not be used, sending the automatic one")
		}
	}

	subject, err := notifuse_mjml.ProcessLiquidTemplate(content.Subject, in.Data, "email_subject")
	if err != nil {
		return nil, fmt.Errorf("failed to process subject: %w", err)
	}
	return &RenderedEmail{
		Sender: sender, Subject: subject, HTML: *compiled.HTML, Text: compiled.CustomText(), ReplyTo: content.ReplyTo,
		Language: language, Tracking: in.Tracking, Data: in.Data,
	}, nil
}

func copyTree(tree notifuse_mjml.EmailBlock) (notifuse_mjml.EmailBlock, error) {
	written, err := json.Marshal(tree)
	if err != nil {
		return nil, fmt.Errorf("failed to copy the template: %w", err)
	}
	copied, err := notifuse_mjml.UnmarshalEmailBlock(written)
	if err != nil {
		return nil, fmt.Errorf("failed to copy the template: %w", err)
	}
	return copied, nil
}

// ErrRecipientFeed is a data feed that did not answer for a recipient.
var ErrRecipientFeed = errors.New("the data feed of the recipient failed")

// renderTimeout bounds the reads of a render.
const renderTimeout = 5 * time.Second

// EmailRenderer renders the emails of the broadcasts one by one, each when it leaves.
type EmailRenderer struct {
	feeds     DataFeedFetcher
	companies domain.TemplateCompanyReader
	logger    logger.Logger
	warned    sync.Map
}

// NewEmailRenderer returns an EmailRenderer.
func NewEmailRenderer(feeds DataFeedFetcher, companies domain.TemplateCompanyReader, logger logger.Logger) *EmailRenderer {
	return &EmailRenderer{feeds: feeds, companies: companies, logger: logger}
}

// EmailToRender is an email of a broadcast to render.
type EmailToRender struct {
	Workspace *domain.Workspace
	Endpoint  string
	Broadcast *domain.Broadcast
	Template  *domain.Template
	Recipient *domain.ContactWithList
	MessageID string
	// FeedTimeout is how long the data feed of the recipient has to answer.
	FeedTimeout time.Duration
	// Sender returns the sender of the email. It is given the one of the template.
	Sender func(templateSenderID string) (*domain.EmailSender, error)
}

// Render renders an email. Several can be rendered at once from the same template. It calls the data feed of
// the recipient once, and returns ErrRecipientFeed when it fails: the caller decides what to do then.
func (r *EmailRenderer) Render(ctx context.Context, in EmailToRender) (*RenderedEmail, error) {
	settings, contact := in.Workspace.Settings, in.Recipient.Contact
	tracking := domain.ResolveEmailTracking(settings.TrackingPolicy(), contact, in.Broadcast.TrackingMode)
	data, err := recipientData(recipientDataInput{
		WorkspaceID: in.Workspace.ID, SecretKey: settings.SecretKey, Endpoint: in.Endpoint, WebsiteURL: settings.WebsiteURL,
		Broadcast: in.Broadcast, TemplateID: in.Template.ID, MessageID: in.MessageID, Recipient: in.Recipient, Tracking: tracking,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to build template data: %w", err)
	}

	language := recipientLanguage(contact)
	var companies map[string][]domain.TemplateCompany
	content := in.Template.EmailContentForLanguage(in.Template.ResolvedLanguage(language, settings.DefaultLanguage))
	if r.companies != nil && contact.ID != "" && content.ReferencesCompanies(nil, nil) {
		companies, _ = templatecompanies.Load(ctx, r.companies, r.logger, in.Workspace.ID, []string{contact.ID}, time.Now().Add(renderTimeout), true)
	}
	domain.AddCompaniesToTemplateData(data, companies[contact.ID])

	if feed := in.Broadcast.DataFeed; feed != nil && feed.RecipientFeed != nil && feed.RecipientFeed.Enabled {
		answer, err := r.feeds.FetchRecipientOnce(ctx, feed.RecipientFeed, recipientFeedPayload(in.Workspace.ID, in.Broadcast, in.Recipient), in.FeedTimeout)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrRecipientFeed, err)
		}
		data["recipient_feed"] = answer
	}

	return renderEmail(renderInput{
		WorkspaceID: in.Workspace.ID, SecretKey: settings.SecretKey, Endpoint: in.Endpoint, WebAnalytics: settings.WebAnalytics, DefaultLanguage: settings.DefaultLanguage,
		Broadcast: in.Broadcast, Template: in.Template, MessageID: in.MessageID, Email: contact.Email, ContactID: contact.ID, ContactLanguage: language,
		Data: data, Tracking: tracking, Sender: in.Sender, SharedTemplate: true,
	}, r.logger, &r.warned)
}

// recipientLanguage is the contact's language as variant resolution reads it.
func recipientLanguage(contact *domain.Contact) string {
	if contact != nil && contact.Language != nil && !contact.Language.IsNull {
		return contact.Language.String
	}
	return ""
}

// mintIdentifyToken builds the web analytics identity of ONE recipient — the
// encrypted nf_id appended to tracked links, which identifies the visitor on
// landing without a line of customer code — together with the hosts it may be
// handed to.
//
// It belongs where the email is about to be compiled for a single contact,
// because only the settings handed to the compiler carry the token onto the
// links. The token names the contact it
// was minted for, so one minted per batch instead of per recipient would
// attribute every visit of the campaign to its first recipient.
//
// contactID is the recipient's contact id: the token then names the contact as
// well as the address, and its visits stay with the contact whatever address it
// holds later. Empty, for a send that names no contact, the token carries the
// address alone.
//
// An empty allowlist is not "no opinion": the workspace-level reading of the
// same list, WebAnalyticsSettings.MatchesAllowedDomain, answers true for every
// hostname when it is empty, so a workspace that enabled web analytics without
// declaring a domain must mint nothing here rather than inherit that fail-open.
// The link rewriter reads the list the opposite way — notifuse_mjml.
// MatchesAllowedHost treats empty as "no host at all" — but leaving the whole
// gate to it would still mint a live per-recipient credential, and hold it out
// of the email's links by that one downstream check alone.
func mintIdentifyToken(email string, contactID string, workspaceSecretKey string, webAnalytics *domain.WebAnalyticsSettings) (token string, allowedHosts []string, err error) {
	// The workspace has to have asked for this. Every other identity path starts
	// in the customer's own code — identify() takes their secret to sign —
	// whereas this token is minted by us, for every recipient of every tracked
	// send, and identifying someone ties their browsing to their contact record:
	// timeline entries, goals, automation enrolments. Enabling web analytics and
	// leaving link tracking on is not a decision to do that.
	if workspaceSecretKey == "" || !webAnalytics.CanIdentifyFromEmailLinks() {
		return "", nil, nil
	}

	token, err = domain.BuildWebIdentifyToken(email, contactID, workspaceSecretKey, domain.WebIdentifyTokenTTL, time.Now().UTC())
	if err != nil {
		return "", nil, err
	}

	return token, webAnalytics.AllowedDomains, nil
}
