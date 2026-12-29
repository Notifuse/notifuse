package mailer

import (
	"fmt"
	"html"
	"log"
	"strings"
	"time"

	"github.com/wneessen/go-mail"
)

//go:generate mockgen -destination=../mocks/mock_mailer.go -package=pkgmocks github.com/Notifuse/notifuse/pkg/mailer Mailer

// Mailer is the interface for sending emails. The trailing language argument
// selects the locale of the email content (see GetTranslations).
type Mailer interface {
	// SendWorkspaceInvitation sends an invitation email with the given token
	SendWorkspaceInvitation(email, workspaceName, inviterName, token, language string) error
	// SendMagicCode sends a magic code for authentication purposes
	SendMagicCode(email, code, language string) error
	// SendCircuitBreakerAlert sends a notification when a broadcast is paused due to circuit breaker
	SendCircuitBreakerAlert(email, workspaceName, broadcastName, reason, language string) error
	// SendSecurityNotice tells a person that something changed about the security of their
	// account (see SecurityNoticeKind)
	SendSecurityNotice(email string, notice SecurityNotice, language string) error
	// SendDataRetentionPending tells a workspace owner that a data retention change that
	// deletes more is scheduled, when it applies, and where to cancel it.
	SendDataRetentionPending(email, workspaceID, workspaceName string, effectiveAt time.Time, language string) error
	// SendChainDown tells a workspace owner that no integration can send the marketing emails
	// of a workspace, or its transactional ones.
	SendChainDown(email, workspaceName string, marketing bool, language string) error
}

// Config holds the configuration for the mailer
type Config struct {
	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	FromEmail    string
	FromName     string
	APIEndpoint  string
	UseTLS       bool
	EHLOHostname string
	// BrandName returns the name system emails print where they would print Notifuse: the
	// instance brand while a licence covers it. It is called at each send, so a brand or a
	// licence that changes needs no new mailer. nil or "" means DefaultBrandName.
	BrandName func() string
}

// DefaultBrandName is the name system emails print when no instance brand applies.
const DefaultBrandName = "Notifuse"

// ResolveBrandName calls a brand-name source and falls back to DefaultBrandName when there is
// none or it answers "".
func ResolveBrandName(source func() string) string {
	if source == nil {
		return DefaultBrandName
	}
	if name := source(); name != "" {
		return name
	}
	return DefaultBrandName
}

// SMTPMailer implements the Mailer interface using SMTP
type SMTPMailer struct {
	config   *Config
	testMode bool
}

// NewSMTPMailer creates a new SMTP mailer
func NewSMTPMailer(config *Config) *SMTPMailer {
	return &SMTPMailer{
		config:   config,
		testMode: false,
	}
}

// BrandName is the name this mailer prints where it would print Notifuse.
func (m *SMTPMailer) BrandName() string {
	return ResolveBrandName(m.config.BrandName)
}

// fromName is the sender name of system emails: the one set in the settings or the environment,
// else the brand name, read at each send.
func (m *SMTPMailer) fromName() string {
	if m.config.FromName != "" {
		return m.config.FromName
	}
	return m.BrandName()
}

// texts returns the strings of a language with the brand filled in, for subjects and text parts.
func (m *SMTPMailer) texts(language string) Translations {
	return GetTranslations(language).withBrand(m.BrandName())
}

// htmlTexts returns the same strings with the brand HTML-escaped, for HTML parts: a brand name
// may hold &, < or >.
func (m *SMTPMailer) htmlTexts(language string) Translations {
	return GetTranslations(language).withBrand(html.EscapeString(m.BrandName()))
}

// NewTestSMTPMailer creates a new SMTP mailer in test mode (won't connect to SMTP server)
func NewTestSMTPMailer(config *Config) *SMTPMailer {
	return &SMTPMailer{
		config:   config,
		testMode: true,
	}
}

// newSystemMessage builds a system email: the text is the main body and the HTML its
// alternative, so that multipart/alternative goes from the plainest part to the richest, as
// RFC 2046 section 5.1.4 asks (a client shows the last part it can display).
func (m *SMTPMailer) newSystemMessage(to, subject, plainBody, htmlBody string) (*mail.Msg, error) {
	msg := mail.NewMsg(mail.WithNoDefaultUserAgent())
	if err := msg.FromFormat(m.fromName(), m.config.FromEmail); err != nil {
		return nil, fmt.Errorf("failed to set email from address: %w", err)
	}
	if err := msg.To(to); err != nil {
		return nil, fmt.Errorf("failed to set email recipient: %w", err)
	}
	msg.Subject(subject)
	msg.SetBodyString(mail.TypeTextPlain, plainBody)
	msg.AddAlternativeString(mail.TypeTextHTML, htmlBody)
	return msg, nil
}

// invitationURL is the address a workspace invitation opens.
func (m *SMTPMailer) invitationURL(token string) string {
	// Strip trailing slash from API endpoint to avoid double slashes in URL
	endpoint := strings.TrimSuffix(m.config.APIEndpoint, "/")
	return fmt.Sprintf("%s/console/accept-invitation?token=%s", endpoint, token)
}

// SendWorkspaceInvitation sends an invitation email with the given token
func (m *SMTPMailer) SendWorkspaceInvitation(email, workspaceName, inviterName, token, language string) error {
	msg, err := m.invitationMessage(email, workspaceName, inviterName, token, language)
	if err != nil {
		return err
	}
	inviteURL := m.invitationURL(token)
	subject := fmt.Sprintf(m.texts(language).Invitation.Subject, workspaceName)

	// Create SMTP client
	client, err := m.createSMTPClient()
	if err != nil {
		return err
	}

	// For testing - log information if client is nil
	if client == nil {
		log.Printf("Sending invitation email to: %s", email)
		log.Printf("From: %s <%s>", m.fromName(), m.config.FromEmail)
		log.Printf("Subject: %s", subject)
		log.Printf("Invitation URL: %s", inviteURL)
		return nil
	}

	// Send the email
	if err := client.DialAndSend(msg); err != nil {
		return fmt.Errorf("failed to send invitation email: %w", err)
	}

	return nil
}

// invitationMessage builds the workspace invitation email.
func (m *SMTPMailer) invitationMessage(email, workspaceName, inviterName, token, language string) (*mail.Msg, error) {
	t := m.texts(language)
	h := m.htmlTexts(language)
	inviteURL := m.invitationURL(token)
	subject := fmt.Sprintf(t.Invitation.Subject, workspaceName)

	// Create HTML content
	htmlBody := fmt.Sprintf(`
	<html lang="%s">
		<body>
			<h1>%s</h1>
			<p>%s</p>
			<p>%s</p>
			<p>%s</p>
			<p><a href="%s">%s</a></p>
			<p>%s</p>
			<p>%s</p>
			<p>%s</p>
			<p>%s<br>%s</p>
		</body>
	</html>`,
		h.Lang,
		h.Invitation.Heading,
		h.Common.Greeting,
		fmt.Sprintf(h.Invitation.Body, html.EscapeString(inviterName), "<strong>"+html.EscapeString(workspaceName)+"</strong>"),
		h.Invitation.ClickPrompt,
		inviteURL, h.Invitation.LinkText,
		h.Invitation.FallbackURL,
		inviteURL,
		h.Invitation.Expiry,
		h.Invitation.SignOff, h.Common.TeamName)

	// The text version, sent as the main body
	plainBody := fmt.Sprintf("%s\n\n%s\n\n%s\n\n%s\n\n%s\n%s",
		t.Common.Greeting,
		fmt.Sprintf(t.Invitation.Body, inviterName, workspaceName),
		fmt.Sprintf(t.Invitation.PlainLink, inviteURL),
		t.Invitation.Expiry,
		t.Invitation.SignOff, t.Common.TeamName)

	return m.newSystemMessage(email, subject, plainBody, htmlBody)
}

// SendMagicCode sends an authentication magic code email
func (m *SMTPMailer) SendMagicCode(email, code, language string) error {
	msg, err := m.magicCodeMessage(email, code, language)
	if err != nil {
		return err
	}
	subject := m.texts(language).MagicCode.Subject

	// Create SMTP client
	client, err := m.createSMTPClient()
	if err != nil {
		return err
	}

	// For testing - log information if client is nil
	if client == nil {
		log.Printf("Sending magic code to: %s", email)
		log.Printf("From: %s <%s>", m.fromName(), m.config.FromEmail)
		log.Printf("Subject: %s", subject)
		log.Printf("Code: %s", code)
		return nil
	}

	// Send the email
	if err := client.DialAndSend(msg); err != nil {
		return fmt.Errorf("failed to send magic code email: %w", err)
	}

	return nil
}

// magicCodeMessage builds the sign-in code email.
func (m *SMTPMailer) magicCodeMessage(email, code, language string) (*mail.Msg, error) {
	t := m.texts(language)
	h := m.htmlTexts(language)
	subject := t.MagicCode.Subject

	// Create HTML content
	htmlBody := fmt.Sprintf(`
	<html lang="%s">
		<body>
			<h1>%s</h1>
			<p>%s</p>
			<p>%s</p>
			<h2 style="font-size: 24px; letter-spacing: 3px; background-color: #f5f5f5; padding: 15px; display: inline-block; border-radius: 5px;">%s</h2>
			<p>%s</p>
			<p>%s</p>
			<p>%s<br>%s</p>
		</body>
	</html>`,
		h.Lang,
		h.MagicCode.Heading,
		h.Common.Greeting,
		h.MagicCode.Intro,
		code,
		h.MagicCode.Expiry,
		h.MagicCode.IgnoreNotice,
		h.MagicCode.SignOff, h.Common.TeamName)

	// The text version, sent as the main body
	plainBody := fmt.Sprintf("%s\n\n%s %s\n\n%s\n\n%s\n\n%s\n%s",
		t.Common.Greeting,
		t.MagicCode.Intro, code,
		t.MagicCode.Expiry,
		t.MagicCode.IgnoreNotice,
		t.MagicCode.SignOff, t.Common.TeamName)

	return m.newSystemMessage(email, subject, plainBody, htmlBody)
}

// SendCircuitBreakerAlert sends a notification when a broadcast is paused due to circuit breaker
func (m *SMTPMailer) SendCircuitBreakerAlert(email, workspaceName, broadcastName, reason, language string) error {
	msg, err := m.circuitBreakerAlertMessage(email, workspaceName, broadcastName, reason, language)
	if err != nil {
		return err
	}
	subject := fmt.Sprintf(m.texts(language).CircuitBreaker.Subject, broadcastName)

	// Create SMTP client
	client, err := m.createSMTPClient()
	if err != nil {
		return err
	}

	// For testing - log information if client is nil
	if client == nil {
		log.Printf("Sending circuit breaker alert to: %s", email)
		log.Printf("From: %s <%s>", m.fromName(), m.config.FromEmail)
		log.Printf("Subject: %s", subject)
		log.Printf("Broadcast: %s", broadcastName)
		log.Printf("Workspace: %s", workspaceName)
		log.Printf("Reason: %s", reason)
		return nil
	}

	// Send the email
	if err := client.DialAndSend(msg); err != nil {
		return fmt.Errorf("failed to send circuit breaker alert email: %w", err)
	}

	return nil
}

// circuitBreakerAlertMessage builds the email sent when a broadcast is paused by the circuit
// breaker.
func (m *SMTPMailer) circuitBreakerAlertMessage(email, workspaceName, broadcastName, reason, language string) (*mail.Msg, error) {
	t := m.texts(language)
	h := m.htmlTexts(language)
	subject := fmt.Sprintf(t.CircuitBreaker.Subject, broadcastName)

	// Create HTML content
	htmlBody := fmt.Sprintf(`
	<html lang="%s">
		<body>
			<h1 style="color: #d32f2f;">%s</h1>
			<p>%s</p>
			<p>%s</p>

			<div style="background-color: #fff3cd; border: 1px solid #ffeaa7; padding: 15px; border-radius: 5px; margin: 20px 0;">
				<h3 style="color: #856404; margin-top: 0;">%s</h3>
				<p style="margin-bottom: 0; color: #856404;"><strong>%s</strong></p>
			</div>

			<p>%s<br>%s</p>
		</body>
	</html>`,
		h.Lang,
		h.CircuitBreaker.Heading,
		h.Common.Greeting,
		fmt.Sprintf(h.CircuitBreaker.Body, `<strong>"`+html.EscapeString(broadcastName)+`"</strong>`, "<strong>"+html.EscapeString(workspaceName)+"</strong>"),
		h.CircuitBreaker.ReasonLabel,
		html.EscapeString(reason),
		h.CircuitBreaker.SignOff, h.Common.TeamName)

	// The text version, sent as the main body
	plainBody := fmt.Sprintf("%s\n\n%s\n\n%s\n\n%s %s\n\n%s\n%s",
		t.CircuitBreaker.Heading,
		t.Common.Greeting,
		fmt.Sprintf(t.CircuitBreaker.Body, `"`+broadcastName+`"`, workspaceName),
		t.CircuitBreaker.ReasonLabel, reason,
		t.CircuitBreaker.SignOff, t.Common.TeamName)

	return m.newSystemMessage(email, subject, plainBody, htmlBody)
}

// implicitTLSPort is the port on which SMTP servers expect a TLS handshake
// immediately after the TCP connection is opened (SMTPS). Package variable
// so tests can substitute an ephemeral port.
var implicitTLSPort = 465

// createSMTPClient creates and configures a new SMTP client
func (m *SMTPMailer) createSMTPClient() (*mail.Client, error) {
	// In test mode, return nil client to avoid SMTP connections
	if m.testMode {
		return nil, nil
	}

	// Determine TLS policy based on config
	tlsPolicy := mail.TLSOpportunistic
	if !m.config.UseTLS {
		tlsPolicy = mail.NoTLS
	}

	// Build client options
	clientOptions := []mail.Option{
		mail.WithPort(m.config.SMTPPort),
		mail.WithTLSPolicy(tlsPolicy),
		mail.WithTimeout(10 * time.Second),
	}

	// On the SMTPS port the server expects TLS from the first byte; WithSSL
	// makes go-mail dial TLS-first and skip STARTTLS negotiation.
	if m.config.UseTLS && m.config.SMTPPort == implicitTLSPort {
		clientOptions = append(clientOptions, mail.WithSSL())
	}

	// Only add authentication if username and password are provided
	// This allows for unauthenticated SMTP servers (e.g., local relays, port 25)
	if m.config.SMTPUsername != "" && m.config.SMTPPassword != "" {
		clientOptions = append(clientOptions,
			mail.WithUsername(m.config.SMTPUsername),
			mail.WithPassword(m.config.SMTPPassword),
			mail.WithSMTPAuth(selectSMTPAuthType(m.config.UseTLS)),
		)
	}

	// Set custom EHLO hostname if configured, fall back to from-email domain, then SMTP host
	ehlo := m.config.EHLOHostname
	if ehlo == "" {
		if idx := strings.LastIndex(m.config.FromEmail, "@"); idx >= 0 {
			ehlo = m.config.FromEmail[idx+1:]
		}
	}
	if ehlo == "" {
		ehlo = m.config.SMTPHost
	}
	clientOptions = append(clientOptions, mail.WithHELO(ehlo))

	client, err := mail.NewClient(m.config.SMTPHost, clientOptions...)
	if err != nil {
		return nil, fmt.Errorf("failed to create SMTP client: %w", err)
	}

	return client, nil
}

// selectSMTPAuthType picks the SMTP authentication mechanism.
//
// When UseTLS is false, go-mail has two security gates that block PLAIN over
// an unencrypted connection: SMTPAuthAutoDiscover skips PLAIN/LOGIN at the
// mechanism-selection step, and SMTPAuthPlain refuses again at the AUTH step
// ("unencrypted connection" error). SMTPAuthPlainNoEnc bypasses both — the
// wire protocol is still standard "AUTH PLAIN", so any server that
// advertises AUTH PLAIN accepts it. The user already accepted plaintext
// transit by setting UseTLS=false, so this is consistent with their intent.
func selectSMTPAuthType(useTLS bool) mail.SMTPAuthType {
	if !useTLS {
		return mail.SMTPAuthPlainNoEnc
	}
	return mail.SMTPAuthAutoDiscover
}

// ConsoleMailer is a development implementation that just logs emails
type ConsoleMailer struct {
	brandName func() string
}

// NewConsoleMailer creates a new console mailer for development
func NewConsoleMailer() *ConsoleMailer {
	return &ConsoleMailer{}
}

// NewConsoleMailerWithBrand creates a development mailer that prints the instance brand, like
// the SMTP mailer given the same source in Config.BrandName.
func NewConsoleMailerWithBrand(brandName func() string) *ConsoleMailer {
	return &ConsoleMailer{brandName: brandName}
}

// BrandName is the name this mailer prints where it would print Notifuse.
func (m *ConsoleMailer) BrandName() string {
	return ResolveBrandName(m.brandName)
}

// texts returns the strings of a language with the brand filled in.
func (m *ConsoleMailer) texts(language string) Translations {
	return GetTranslations(language).withBrand(m.BrandName())
}

// SendWorkspaceInvitation logs the invitation details to console
func (m *ConsoleMailer) SendWorkspaceInvitation(email, workspaceName, inviterName, token, language string) error {
	t := m.texts(language)
	fmt.Println("==============================================================")
	fmt.Println("                 WORKSPACE INVITATION EMAIL                   ")
	fmt.Println("==============================================================")
	fmt.Printf("To: %s\n", email)
	fmt.Printf("Subject: %s\n\n", fmt.Sprintf(t.Invitation.Subject, workspaceName))
	fmt.Println("Email Content:")
	fmt.Printf("%s\n\n", t.Common.Greeting)
	fmt.Printf("%s\n\n", fmt.Sprintf(t.Invitation.Body, inviterName, workspaceName))
	fmt.Printf("%s\n\n", fmt.Sprintf(t.Invitation.PlainLink, token))
	fmt.Printf("%s\n\n", t.Invitation.Expiry)
	fmt.Printf("%s\n%s\n", t.Invitation.SignOff, t.Common.TeamName)
	fmt.Println("==============================================================")

	return nil
}

// SendMagicCode logs the magic code details to console
func (m *ConsoleMailer) SendMagicCode(email, code, language string) error {
	t := m.texts(language)
	fmt.Println("==============================================================")
	fmt.Println("                 AUTHENTICATION MAGIC CODE                    ")
	fmt.Println("==============================================================")
	fmt.Printf("To: %s\n", email)
	fmt.Printf("Subject: %s\n\n", t.MagicCode.Subject)
	fmt.Println("Email Content:")
	fmt.Printf("%s\n\n", t.Common.Greeting)
	fmt.Printf("%s %s\n\n", t.MagicCode.Intro, code)
	fmt.Printf("%s\n\n", t.MagicCode.Expiry)
	fmt.Printf("%s\n\n", t.MagicCode.IgnoreNotice)
	fmt.Printf("%s\n%s\n", t.MagicCode.SignOff, t.Common.TeamName)
	fmt.Println("==============================================================")

	return nil
}

// SendCircuitBreakerAlert logs the circuit breaker alert details to console
func (m *ConsoleMailer) SendCircuitBreakerAlert(email, workspaceName, broadcastName, reason, language string) error {
	t := m.texts(language)
	fmt.Println("==============================================================")
	fmt.Println("                 CIRCUIT BREAKER ALERT EMAIL                  ")
	fmt.Println("==============================================================")
	fmt.Printf("To: %s\n", email)
	fmt.Printf("Subject: %s\n\n", fmt.Sprintf(t.CircuitBreaker.Subject, broadcastName))
	fmt.Println("Email Content:")
	fmt.Printf("%s\n\n", t.CircuitBreaker.Heading)
	fmt.Printf("%s\n\n", t.Common.Greeting)
	fmt.Printf("%s\n\n", fmt.Sprintf(t.CircuitBreaker.Body, `"`+broadcastName+`"`, workspaceName))
	fmt.Printf("%s %s\n\n", t.CircuitBreaker.ReasonLabel, reason)
	fmt.Printf("%s\n%s\n", t.CircuitBreaker.SignOff, t.Common.TeamName)
	fmt.Println("==============================================================")

	return nil
}

// dataRetentionURL is the console page of a workspace's data retention settings.
func (m *SMTPMailer) dataRetentionURL(workspaceID string) string {
	endpoint := strings.TrimSuffix(m.config.APIEndpoint, "/")
	return fmt.Sprintf("%s/console/workspace/%s/settings/data-retention", endpoint, workspaceID)
}

// dataRetentionPendingMessage builds the email that tells an owner a data retention change
// that deletes more is scheduled. The date is the UTC day it applies.
func (m *SMTPMailer) dataRetentionPendingMessage(email, workspaceID, workspaceName string, effectiveAt time.Time, language string) (*mail.Msg, error) {
	t := m.texts(language)
	h := m.htmlTexts(language)
	subject := fmt.Sprintf(t.RetentionPending.Subject, workspaceName)
	date := effectiveAt.UTC().Format("2006-01-02")
	link := m.dataRetentionURL(workspaceID)
	body := fmt.Sprintf(h.RetentionPending.Body, "<strong>"+html.EscapeString(workspaceName)+"</strong>", "<strong>"+date+"</strong>")
	htmlBody := fmt.Sprintf(`
	<html lang="%s">
		<body>
			<h1>%s</h1>
			<p>%s</p>
			<p>%s</p>
			<p>%s</p>
			<p><a href="%s" style="display: inline-block; background-color: #4f46e5; color: #ffffff; padding: 10px 20px; text-decoration: none; border-radius: 5px;">%s</a></p>
			<p>%s<br>%s</p>
		</body>
	</html>`,
		h.Lang, h.RetentionPending.Heading, h.Common.Greeting, body, h.RetentionPending.CancelNote,
		link, h.RetentionPending.LinkText, h.RetentionPending.SignOff, h.Common.TeamName)
	plain := fmt.Sprintf("%s\n\n%s\n\n%s\n\n%s: %s\n\n%s\n%s",
		t.Common.Greeting, fmt.Sprintf(t.RetentionPending.Body, workspaceName, date), t.RetentionPending.CancelNote,
		t.RetentionPending.LinkText, link, t.RetentionPending.SignOff, t.Common.TeamName)
	return m.newSystemMessage(email, subject, plain, htmlBody)
}

// SendDataRetentionPending implements Mailer.
func (m *SMTPMailer) SendDataRetentionPending(email, workspaceID, workspaceName string, effectiveAt time.Time, language string) error {
	msg, err := m.dataRetentionPendingMessage(email, workspaceID, workspaceName, effectiveAt, language)
	if err != nil {
		return err
	}
	client, err := m.createSMTPClient()
	if err != nil {
		return err
	}
	if client == nil {
		log.Printf("Sending data retention notice to: %s (workspace %s, applies %s)", email, workspaceName, effectiveAt.UTC().Format("2006-01-02"))
		return nil
	}
	if err := client.DialAndSend(msg); err != nil {
		return fmt.Errorf("failed to send data retention notice: %w", err)
	}
	return nil
}

// SendDataRetentionPending prints the data retention notice to the console.
func (m *ConsoleMailer) SendDataRetentionPending(email, workspaceID, workspaceName string, effectiveAt time.Time, language string) error {
	t := m.texts(language)
	date := effectiveAt.UTC().Format("2006-01-02")
	fmt.Println("==============================================================")
	fmt.Println("                DATA RETENTION CHANGE SCHEDULED               ")
	fmt.Println("==============================================================")
	fmt.Printf("To: %s\n", email)
	fmt.Printf("Subject: %s\n\n", fmt.Sprintf(t.RetentionPending.Subject, workspaceName))
	fmt.Printf("%s\n\n%s\n\n", t.RetentionPending.Heading, t.Common.Greeting)
	fmt.Printf("%s\n\n%s\n\n", fmt.Sprintf(t.RetentionPending.Body, workspaceName, date), t.RetentionPending.CancelNote)
	fmt.Printf("Workspace: %s\n\n%s\n%s\n", workspaceID, t.RetentionPending.SignOff, t.Common.TeamName)
	fmt.Println("==============================================================")
	return nil
}
