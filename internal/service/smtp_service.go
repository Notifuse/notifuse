package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/dkim"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/wneessen/go-mail"
	"golang.org/x/net/idna"
)

// getSMTPDialTimeout returns the SMTP dial timeout.
// Can be overridden via SMTP_DIAL_TIMEOUT environment variable for testing.
// Default is 30 seconds (industry standard for SMTP).
func getSMTPDialTimeout() time.Duration {
	if timeout := os.Getenv("SMTP_DIAL_TIMEOUT"); timeout != "" {
		if d, err := time.ParseDuration(timeout); err == nil {
			return d
		}
	}
	return 30 * time.Second
}

// implicitTLSPort is the port on which SMTP servers expect a TLS handshake
// immediately after the TCP connection is opened (SMTPS), before any SMTP
// greeting. Package variable so tests can substitute an ephemeral port.
var implicitTLSPort = 465

// smtpTLSConfig builds the client TLS configuration used for both implicit-TLS
// and STARTTLS connections. Package variable so tests can trust a self-signed
// certificate.
var smtpTLSConfig = func(host string) *tls.Config {
	return &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
	}
}

// smtpConnection wraps a connection to an SMTP server and provides low-level
// command sending that avoids the SMTP extension issues (BODY=8BITMIME, SMTPUTF8)
// that both go-mail and net/smtp.Client.Mail() add when the server advertises
// support for them. This causes problems with strict SMTP servers like Sender.net
// (issue #172).
type smtpConnection struct {
	conn   net.Conn
	reader *bufio.Reader
}

func newSMTPConnection(conn net.Conn) *smtpConnection {
	return &smtpConnection{
		conn:   conn,
		reader: bufio.NewReader(conn),
	}
}

// readResponse reads a reply to its last line, and returns the text of all its lines. Any reply
// can have several: a line left unread would be taken for the reply to the next command.
func (c *smtpConnection) readResponse() (int, string, error) {
	code, lines, err := c.readMultilineResponseWithLines()
	if err != nil {
		return 0, "", err
	}
	return code, smtpReplyText(lines), nil
}

// readMultilineResponseWithLines reads a reply and returns its text line by line (the part
// after the status code and its separator). The lines of the EHLO reply are the advertised
// ESMTP capabilities, in particular the AUTH mechanisms a server supports.
func (c *smtpConnection) readMultilineResponseWithLines() (int, []string, error) {
	var lines []string
	for {
		line, err := c.reader.ReadString('\n')
		if err != nil {
			return 0, nil, err
		}

		if len(line) < 4 {
			return 0, nil, fmt.Errorf("short response: %s", line)
		}

		code := 0
		if _, err := fmt.Sscanf(line[:3], "%d", &code); err != nil {
			return 0, nil, fmt.Errorf("invalid response code: %s", line)
		}

		lines = append(lines, strings.TrimSpace(line[4:]))

		// A dash after the code announces another line. Anything else ends the reply: a
		// space, or the end of the line when the server sends the code alone.
		if line[3] != '-' {
			return code, lines, nil
		}
	}
}

func (c *smtpConnection) sendCommand(cmd string) (int, string, error) {
	if _, err := fmt.Fprintf(c.conn, "%s\r\n", cmd); err != nil {
		return 0, "", err
	}
	return c.readResponse()
}

func (c *smtpConnection) sendCommandMultilineWithLines(cmd string) (int, []string, error) {
	if _, err := fmt.Fprintf(c.conn, "%s\r\n", cmd); err != nil {
		return 0, nil, err
	}
	return c.readMultilineResponseWithLines()
}

func (c *smtpConnection) Close() error {
	return c.conn.Close()
}

// OAuth2TokenProvider is an interface for getting OAuth2 access tokens
type OAuth2TokenProvider interface {
	GetAccessToken(ctx context.Context, settings *domain.SMTPSettings) (string, error)
	InvalidateCacheForSettings(settings *domain.SMTPSettings)
}

// sendRawEmail sends an email using raw SMTP commands without the problematic
// SMTP extensions (BODY=8BITMIME, SMTPUTF8) that cause issues with strict SMTP
// servers like Sender.net (issue #172).
//
// Both go-mail and Go's standard library smtp.Client.Mail() automatically add
// these extensions when the server advertises support, so we need to bypass
// them by sending raw SMTP commands.
//
// Deprecated: Use sendRawEmailWithSettings for new code that needs OAuth2 support.
func sendRawEmail(host string, port int, username, password string, useTLS bool, from string, to []string, msg []byte) error {
	settings := &domain.SMTPSettings{
		Host:     host,
		Port:     port,
		Username: username,
		Password: password,
		UseTLS:   useTLS,
		AuthType: "basic",
	}
	return sendRawEmailWithSettings(context.Background(), settings, from, to, msg, nil)
}

// parseAuthMechanisms extracts the SASL mechanisms advertised in an EHLO reply.
// It handles both the standard "AUTH PLAIN LOGIN" form and the legacy "AUTH=LOGIN"
// (Exchange) form, and is case-insensitive. The returned set contains uppercased
// mechanism names. Lines that merely start with "AUTH" but are a different
// capability (e.g. "AUTHORIZE") are ignored.
func parseAuthMechanisms(ehloLines []string) map[string]bool {
	mechs := map[string]bool{}
	for _, line := range ehloLines {
		upper := strings.ToUpper(strings.TrimSpace(line))
		if !strings.HasPrefix(upper, "AUTH ") && !strings.HasPrefix(upper, "AUTH=") {
			continue
		}
		rest := strings.TrimPrefix(upper, "AUTH")
		for _, tok := range strings.FieldsFunc(rest, func(r rune) bool { return r == ' ' || r == '=' }) {
			if tok != "" {
				mechs[tok] = true
			}
		}
	}
	return mechs
}

// sortedKeys returns the keys of a set in deterministic (sorted) order, for
// stable error messages.
func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// smtpAuthPlain performs SASL PLAIN authentication in a single command.
func smtpAuthPlain(c *smtpConnection, username, password string) error {
	authString := fmt.Sprintf("\x00%s\x00%s", username, password)
	encoded := base64.StdEncoding.EncodeToString([]byte(authString))
	code, reply, err := c.sendCommand("AUTH PLAIN " + encoded)
	if err != nil {
		return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("AUTH failed: %w", err))
	}
	if code != 235 {
		return repliedAttempt(smtpStageAuth, code, reply, "", fmt.Errorf("authentication failed with code: %d", code))
	}
	return nil
}

// smtpAuthLogin performs the SASL LOGIN handshake. It is driven entirely by the
// 334/235 status codes rather than decoding the server's base64 challenge prompts
// (which are server-specific and may be localized). This is required for servers
// that advertise only AUTH LOGIN, such as Azure Communication Services.
func smtpAuthLogin(c *smtpConnection, username, password string) error {
	code, reply, err := c.sendCommand("AUTH LOGIN")
	if err != nil {
		return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("AUTH LOGIN failed: %w", err))
	}
	if code != 334 {
		return repliedAttempt(smtpStageAuth, code, reply, "", fmt.Errorf("authentication failed with code: %d", code))
	}
	code, reply, err = c.sendCommand(base64.StdEncoding.EncodeToString([]byte(username)))
	if err != nil {
		return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("AUTH LOGIN username failed: %w", err))
	}
	if code != 334 {
		return repliedAttempt(smtpStageAuth, code, reply, "", fmt.Errorf("authentication failed (username) with code: %d", code))
	}
	code, reply, err = c.sendCommand(base64.StdEncoding.EncodeToString([]byte(password)))
	if err != nil {
		return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("AUTH LOGIN password failed: %w", err))
	}
	if code != 235 {
		return repliedAttempt(smtpStageAuth, code, reply, "", fmt.Errorf("authentication failed with code: %d", code))
	}
	return nil
}

// sendRawEmailWithSettings sends an email using raw SMTP commands with full settings support.
// It supports both basic authentication and OAuth2 (XOAUTH2) authentication.
//
// The send ends with ctx: the whole exchange has ctx's deadline, and a cancelled ctx closes the
// connection. An error from a send that ctx ended wraps ctx's error, so callers can tell a send
// cut short from a refusal. With no deadline and no cancellation the exchange is bounded only by
// the dial and TLS handshake timeouts, as before.
func sendRawEmailWithSettings(ctx context.Context, settings *domain.SMTPSettings, from string, to []string, msg []byte, oauth2Provider OAuth2TokenProvider) (err error) {
	addr := net.JoinHostPort(settings.Host, fmt.Sprintf("%d", settings.Port))
	deadline, hasDeadline := ctx.Deadline()
	defer func() {
		err = withContextCause(ctx, err, deadline, hasDeadline)
	}()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("failed to connect: %w", ctxErr))
	}

	// Connect to SMTP server with configurable timeout
	dialer := &net.Dialer{Timeout: getSMTPDialTimeout()}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("failed to connect: %w", err))
	}
	// The TCP connection itself: closing it also ends a TLS session over it, and conn is
	// replaced by the TLS connection below.
	rawConn := conn
	stopClosing := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	defer stopClosing()
	// Zero when ctx has no deadline: no deadline, as before.
	_ = conn.SetDeadline(deadline)

	// On the SMTPS port the server starts with a TLS handshake instead of a
	// plaintext greeting, so the connection must be upgraded before any SMTP
	// exchange. STARTTLS is skipped later on such connections.
	implicitTLS := settings.UseTLS && settings.Port == implicitTLSPort
	if implicitTLS {
		tlsConn := tls.Client(conn, smtpTLSConfig(settings.Host))
		// The dialer timeout only covers the TCP connect; bound the handshake
		// too, so a server that accepts the connection but never speaks TLS
		// cannot block the sender forever.
		_ = conn.SetDeadline(handshakeDeadline(deadline))
		if err := tlsConn.Handshake(); err != nil {
			conn.Close()
			return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("implicit TLS handshake failed: %w", err))
		}
		_ = conn.SetDeadline(deadline)
		conn = tlsConn
	}

	smtpConn := newSMTPConnection(conn)
	defer smtpConn.Close()

	// Read greeting (use multiline to handle RFC 5321 multi-line banners - issue #183)
	code, greeting, err := smtpConn.readMultilineResponseWithLines()
	if err != nil {
		return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("failed to read greeting: %w", err))
	}
	if code != 220 {
		return repliedAttempt(smtpStageConnect, code, smtpReplyText(greeting), "", fmt.Errorf("unexpected greeting code: %s", smtpReplyDetail(code, smtpReplyText(greeting))))
	}

	// Send EHLO - use configured hostname, fall back to from-email domain, then SMTP host
	hostname := settings.EHLOHostname
	if hostname == "" {
		if idx := strings.LastIndex(from, "@"); idx >= 0 {
			hostname = from[idx+1:]
		}
	}
	if hostname == "" {
		hostname = settings.Host
	}
	code, ehloLines, err := smtpConn.sendCommandMultilineWithLines(fmt.Sprintf("EHLO %s", hostname))
	if err != nil {
		return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("EHLO failed: %w", err))
	}
	if code != 250 {
		return repliedAttempt(smtpStageConnect, code, smtpReplyText(ehloLines), "", fmt.Errorf("EHLO rejected with code %s", smtpReplyDetail(code, strings.Join(ehloLines, " "))))
	}
	// Advertised AUTH mechanisms. On STARTTLS connections this is replaced by the
	// post-TLS EHLO below, since many servers only advertise AUTH after STARTTLS.
	authMechs := parseAuthMechanisms(ehloLines)

	// STARTTLS if enabled (implicit-TLS connections are already encrypted)
	if settings.UseTLS && !implicitTLS {
		var startTLSResp string
		code, startTLSResp, err = smtpConn.sendCommand("STARTTLS")
		if err != nil {
			return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("STARTTLS command failed: %w", err))
		}
		if code != 220 {
			return repliedAttempt(smtpStageConnect, code, startTLSResp, "", fmt.Errorf("STARTTLS rejected with code %s", smtpReplyDetail(code, startTLSResp)))
		}

		// Upgrade connection to TLS, bounding the handshake like the dial
		tlsConn := tls.Client(conn, smtpTLSConfig(settings.Host))
		_ = conn.SetDeadline(handshakeDeadline(deadline))
		if err := tlsConn.Handshake(); err != nil {
			return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("TLS handshake failed: %w", err))
		}
		_ = conn.SetDeadline(deadline)

		// Replace connection with TLS connection
		smtpConn = newSMTPConnection(tlsConn)
		defer smtpConn.Close()

		// Send EHLO again after TLS. Capabilities advertised here supersede the
		// pre-TLS set: many servers (including Azure Communication Services) only
		// advertise their AUTH mechanisms after STARTTLS.
		var tlsEhloLines []string
		code, tlsEhloLines, err = smtpConn.sendCommandMultilineWithLines(fmt.Sprintf("EHLO %s", hostname))
		if err != nil {
			return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("EHLO after TLS failed: %w", err))
		}
		if code != 250 {
			return repliedAttempt(smtpStageConnect, code, smtpReplyText(tlsEhloLines), "", fmt.Errorf("EHLO after TLS rejected with code %s", smtpReplyDetail(code, strings.Join(tlsEhloLines, " "))))
		}
		authMechs = parseAuthMechanisms(tlsEhloLines)
	}

	// Authentication
	if settings.AuthType == "oauth2" {
		// OAuth2 XOAUTH2 authentication
		if oauth2Provider == nil {
			return refusedAttempt(domain.RefusalTargetAccount, fmt.Errorf("OAuth2 authentication requires a token provider"))
		}

		accessToken, err := oauth2Provider.GetAccessToken(ctx, settings)
		if err != nil {
			return refusedAttempt(oauth2RefusalTarget(err), fmt.Errorf("failed to get OAuth2 token: %w", err))
		}

		// XOAUTH2 format: base64("user=" + email + "\x01auth=Bearer " + token + "\x01\x01")
		// Use the sender email (from) as the user, not settings.Username
		// This ensures emails are sent from the correct mailbox and stored in its Sent folder
		xoauth2String := fmt.Sprintf("user=%s\x01auth=Bearer %s\x01\x01", from, accessToken)
		encoded := base64.StdEncoding.EncodeToString([]byte(xoauth2String))

		code, response, err := smtpConn.sendCommand(fmt.Sprintf("AUTH XOAUTH2 %s", encoded))
		if err != nil {
			return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("XOAUTH2 AUTH failed: %w", err))
		}
		if code != 235 {
			// Try refresh once if this looks like a token expiry (535)
			if code == 535 && oauth2Provider != nil {
				oauth2Provider.InvalidateCacheForSettings(settings)
				if newToken, retryErr := oauth2Provider.GetAccessToken(ctx, settings); retryErr == nil {
					retryXoauth2 := fmt.Sprintf("user=%s\x01auth=Bearer %s\x01\x01", from, newToken)
					retryEncoded := base64.StdEncoding.EncodeToString([]byte(retryXoauth2))
					if retryCode, retryResponse, retryErr := smtpConn.sendCommand(fmt.Sprintf("AUTH XOAUTH2 %s", retryEncoded)); retryErr == nil {
						if retryCode == 235 {
							goto authComplete
						}
						code, response = retryCode, retryResponse
					}
				}
			}
			// Decode error response for debugging (XOAUTH2 errors may be base64-encoded JSON)
			// The response may include an enhanced status code like "5.7.8 <base64>" so try both
			responseToTry := response
			if parts := strings.SplitN(response, " ", 2); len(parts) == 2 {
				responseToTry = parts[1] // Try the part after the status code
			}
			if decoded, decodeErr := base64.StdEncoding.DecodeString(responseToTry); decodeErr == nil && len(decoded) > 0 {
				return repliedAttempt(smtpStageAuth, code, response, "", fmt.Errorf("XOAUTH2 authentication failed: %s", string(decoded)))
			}
			// Also try the full response in case it's just base64
			if decoded, decodeErr := base64.StdEncoding.DecodeString(response); decodeErr == nil && len(decoded) > 0 {
				return repliedAttempt(smtpStageAuth, code, response, "", fmt.Errorf("XOAUTH2 authentication failed: %s", string(decoded)))
			}
			return repliedAttempt(smtpStageAuth, code, response, "", fmt.Errorf("XOAUTH2 authentication failed with code: %d, response: %s", code, response))
		}
	authComplete:
	} else {
		// Basic authentication (default). Negotiate the mechanism from the AUTH
		// list the server advertised: prefer PLAIN, fall back to LOGIN for servers
		// that only support LOGIN such as Azure Communication Services.
		if settings.Username != "" && settings.Password != "" {
			switch {
			case authMechs["PLAIN"]:
				if err := smtpAuthPlain(smtpConn, settings.Username, settings.Password); err != nil {
					return err
				}
			case authMechs["LOGIN"]:
				if err := smtpAuthLogin(smtpConn, settings.Username, settings.Password); err != nil {
					return err
				}
			default:
				// No PLAIN/LOGIN advertised (or no AUTH line at all). Do not
				// blind-fire AUTH PLAIN: on a plaintext connection that would leak
				// credentials, and otherwise it only reproduces the opaque error
				// this negotiation exists to avoid. Fail with a diagnostic instead.
				return refusedAttempt(domain.RefusalTargetAccount, fmt.Errorf("SMTP server advertised no supported AUTH mechanism (PLAIN/LOGIN); offered: [%s]", strings.Join(sortedKeys(authMechs), " ")))
			}
		}
	}

	// MAIL FROM - without any extensions (this is the key fix for issue #172)
	code, mailFromResp, err := smtpConn.sendCommand(fmt.Sprintf("MAIL FROM:<%s>", from))
	if err != nil {
		return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("MAIL FROM failed: %w", err))
	}
	if code != 250 {
		return repliedAttempt(smtpStageMailFrom, code, mailFromResp, "", fmt.Errorf("MAIL FROM rejected with code %s", smtpReplyDetail(code, mailFromResp)))
	}

	// RCPT TO for each recipient
	for _, recipient := range to {
		if recipient == "" {
			continue
		}
		var rcptResp string
		code, rcptResp, err = smtpConn.sendCommand(fmt.Sprintf("RCPT TO:<%s>", recipient))
		if err != nil {
			return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("RCPT TO failed for %s: %w", recipient, err))
		}
		if code != 250 && code != 251 {
			return repliedAttempt(smtpStageRecipient, code, rcptResp, recipient, fmt.Errorf("RCPT TO rejected for %s with code %s", recipient, smtpReplyDetail(code, rcptResp)))
		}
	}

	// DATA
	var dataResp string
	code, dataResp, err = smtpConn.sendCommand("DATA")
	if err != nil {
		return refusedAttempt(domain.RefusalTargetProvider, fmt.Errorf("DATA command failed: %w", err))
	}
	if code != 354 {
		return repliedAttempt(smtpStageData, code, dataResp, "", fmt.Errorf("DATA rejected with code %s", smtpReplyDetail(code, dataResp)))
	}

	// Send message body using textproto.DotWriter for automatic dot-stuffing
	// Per RFC 5321 Section 4.5.2, lines starting with a period must be escaped
	// by doubling the period. This prevents the SMTP server from stripping
	// leading periods or misinterpreting them as end-of-message markers.
	// The DotWriter handles this automatically and also sends the terminating
	// CRLF.CRLF sequence when Close() is called.
	// See: https://datatracker.ietf.org/doc/html/rfc5321#section-4.5.2
	tw := textproto.NewWriter(bufio.NewWriter(smtpConn.conn))
	dw := tw.DotWriter()
	if _, err := dw.Write(msg); err != nil {
		dw.Close()
		return unansweredAttempt(fmt.Errorf("failed to write message: %w", err))
	}
	if err := dw.Close(); err != nil {
		return unansweredAttempt(fmt.Errorf("failed to close message: %w", err))
	}

	// Read response after DATA
	var sendResp string
	code, sendResp, err = smtpConn.readResponse()
	if err != nil {
		return unansweredAttempt(fmt.Errorf("failed to read DATA response: %w", err))
	}
	if code != 250 {
		return rejectedMessageAttempt(from, code, sendResp, fmt.Errorf("message rejected with code %s", smtpReplyDetail(code, sendResp)))
	}

	// QUIT
	_, _, _ = smtpConn.sendCommand("QUIT")

	return nil
}

// handshakeDeadline bounds a TLS handshake by the dial timeout, and by the send's deadline when
// it comes first.
func handshakeDeadline(sendDeadline time.Time) time.Time {
	d := time.Now().Add(getSMTPDialTimeout())
	if !sendDeadline.IsZero() && sendDeadline.Before(d) {
		return sendDeadline
	}
	return d
}

// withContextCause makes the error of a send that ctx ended wrap ctx's error. The connection's
// deadline is ctx's, so a read can fail with a timeout an instant before ctx itself is done.
func withContextCause(ctx context.Context, err error, deadline time.Time, hasDeadline bool) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("%w (%w)", err, ctxErr)
	}
	if hasDeadline && errors.Is(err, os.ErrDeadlineExceeded) && !time.Now().Before(deadline) {
		return fmt.Errorf("%w (%w)", err, context.DeadlineExceeded)
	}
	return err
}

// smtpReplyDetail formats a rejection so the server's own explanation survives.
// The code comes first because status_info is stored truncated at 255 characters:
// whatever else is lost, the code has to reach the log. The text is bounded so one
// verbose server cannot crowd out the rest of the message.
func smtpReplyDetail(code int, response string) string {
	response = strings.TrimSpace(response)
	if response == "" {
		return fmt.Sprintf("%d", code)
	}
	// Cut on runes, not bytes. An SMTPUTF8 server answers in its own language, and a
	// byte slice through a multi-byte character yields invalid UTF-8 — which Postgres
	// refuses as a bind parameter, so the message-history upsert fails and the failed
	// recipient disappears from the logs entirely. The upsert only logs its errors.
	const maxDetail = 180
	if utf8.RuneCountInString(response) > maxDetail {
		response = string([]rune(response)[:maxDetail])
	}
	return fmt.Sprintf("%d: %s", code, response)
}

// SMTPService implements the domain.EmailProviderService interface for SMTP
type SMTPService struct {
	logger         logger.Logger
	oauth2Provider OAuth2TokenProvider
}

// NewSMTPService creates a new instance of SMTPService
func NewSMTPService(logger logger.Logger) *SMTPService {
	return &SMTPService{
		logger: logger,
	}
}

// NewSMTPServiceWithOAuth2 creates a new instance of SMTPService with OAuth2 support
func NewSMTPServiceWithOAuth2(logger logger.Logger, oauth2Provider OAuth2TokenProvider) *SMTPService {
	return &SMTPService{
		logger:         logger,
		oauth2Provider: oauth2Provider,
	}
}

// SetOAuth2Provider sets the OAuth2 token provider for the SMTP service
func (s *SMTPService) SetOAuth2Provider(provider OAuth2TokenProvider) {
	s.oauth2Provider = provider
}

// SendEmail sends an email using SMTP
func (s *SMTPService) SendEmail(ctx context.Context, request domain.SendEmailProviderRequest) error {
	// Validate the request
	if err := request.Validate(); err != nil {
		return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("invalid request: %w", err))
	}

	if request.Provider.SMTP == nil {
		return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("SMTP settings required"))
	}

	smtpSettings := request.Provider.SMTP

	// An internationalized domain goes out in its ASCII form (bücher.de as
	// xn--bcher-kva.de): the envelope, the EHLO name and the From header carry no
	// 8-bit text without SMTPUTF8, which this client does not negotiate, and the From
	// domain then matches the d= of the DKIM signature.
	request.FromAddress = asciiEmailDomain(request.FromAddress)

	// Create and configure the message using go-mail for MIME composition
	msg := mail.NewMsg(mail.WithNoDefaultUserAgent())

	if err := msg.FromFormat(request.FromName, request.FromAddress); err != nil {
		return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("invalid sender: %w", err))
	}
	if request.To == "" {
		// Only copies are left. A message needs a visible recipient field, and this is the
		// one that names nobody (RFC 5322, appendix A.1.3).
		if !hasAddress(request.EmailOptions.CC) {
			msg.SetGenHeaderPreformatted("To", "undisclosed-recipients:;")
		}
	} else if err := msg.To(request.To); err != nil {
		return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("invalid recipient: %w", err))
	}

	// Collect all recipients for SMTP envelope
	var recipients []string
	if request.To != "" {
		recipients = append(recipients, request.To)
	}

	// Add CC recipients if specified (filter out empty strings)
	if len(request.EmailOptions.CC) > 0 {
		validCC := make([]string, 0, len(request.EmailOptions.CC))
		for _, ccAddr := range request.EmailOptions.CC {
			if ccAddr != "" {
				validCC = append(validCC, ccAddr)
			}
		}
		if len(validCC) > 0 {
			if err := msg.Cc(validCC...); err != nil {
				return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("invalid CC recipients: %w", err))
			}
			recipients = append(recipients, validCC...)
		}
	}

	// Add BCC recipients if specified (filter out empty strings)
	if len(request.EmailOptions.BCC) > 0 {
		validBCC := make([]string, 0, len(request.EmailOptions.BCC))
		for _, bccAddr := range request.EmailOptions.BCC {
			if bccAddr != "" {
				validBCC = append(validBCC, bccAddr)
			}
		}
		if len(validBCC) > 0 {
			if err := msg.Bcc(validBCC...); err != nil {
				return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("invalid BCC recipients: %w", err))
			}
			recipients = append(recipients, validBCC...)
		}
	}

	// Add Reply-To if specified
	if request.EmailOptions.ReplyTo != "" {
		if err := msg.ReplyTo(request.EmailOptions.ReplyTo); err != nil {
			return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("invalid reply-to address: %w", err))
		}
	}

	if len(request.EnvelopeRecipients) > 0 {
		recipients = request.EnvelopeRecipients
	}

	if request.SMTPMessageID != "" {
		msg.SetMessageIDWithValue(strings.Trim(request.SMTPMessageID, "<>"))
	}

	// Add message ID tracking header
	msg.SetGenHeader("X-Message-ID", request.MessageID)

	// Add RFC-8058 List-Unsubscribe headers for one-click unsubscribe
	if request.EmailOptions.ListUnsubscribeURL != "" {
		msg.SetGenHeader("List-Unsubscribe", fmt.Sprintf("<%s>", request.EmailOptions.ListUnsubscribeURL))
		msg.SetGenHeader("List-Unsubscribe-Post", "List-Unsubscribe=One-Click")
	}

	msg.Subject(request.Subject)
	// With a plain-text version the body is multipart/alternative, text first and HTML
	// last, since clients show the last alternative they can render.
	if request.TextContent != "" {
		msg.SetBodyString(mail.TypeTextPlain, request.TextContent)
		msg.AddAlternativeString(mail.TypeTextHTML, request.Content)
	} else {
		msg.SetBodyString(mail.TypeTextHTML, request.Content)
	}

	// Add attachments if specified
	for i, att := range request.EmailOptions.Attachments {
		// Decode base64 content
		content, err := att.DecodeContent()
		if err != nil {
			return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("attachment %d: failed to decode content: %w", i, err))
		}

		// Prepare file options for go-mail
		var fileOpts []mail.FileOption

		// Set content type if provided
		if att.ContentType != "" {
			fileOpts = append(fileOpts, mail.WithFileContentType(mail.ContentType(att.ContentType)))
		}

		// Add attachment or embed inline
		if att.Disposition == "inline" {
			// For inline attachments, set Content-ID for HTML references.
			// Use the caller-provided content_id when present, else the filename.
			// RFC 2045 requires the header value to be wrapped in angle brackets
			// (Content-ID: <id>); go-mail writes the value verbatim and only adds
			// brackets itself when no Content-ID was set, so wrap it here. Strict
			// clients (Outlook desktop) won't resolve a bracket-less Content-ID.
			contentID := att.EffectiveContentID()
			fileOpts = append(fileOpts, mail.WithFileContentID("<"+contentID+">"))
			if err := msg.EmbedReader(att.Filename, bytes.NewReader(content), fileOpts...); err != nil {
				return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("attachment %d: failed to embed inline: %w", i, err))
			}
		} else {
			if err := msg.AttachReader(att.Filename, bytes.NewReader(content), fileOpts...); err != nil {
				return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("attachment %d: failed to attach: %w", i, err))
			}
		}
	}

	// Write the composed message to a buffer
	var buf bytes.Buffer
	if _, err := msg.WriteTo(&buf); err != nil {
		return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("failed to write message: %w", err))
	}

	// Sign last, over the exact bytes sent. go-mail encodes every part in 7 bits
	// (quoted-printable, base64), so no relay re-encodes the body under the signature.
	message := buf.Bytes()
	if request.DKIM != nil {
		if domain.EmailDomain(request.FromAddress) != request.DKIM.Domain {
			return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("%w: the key of %s cannot sign for %s", dkim.ErrSign, request.DKIM.Domain, request.FromAddress))
		}
		signed, err := dkim.Sign(message, dkim.SignParams{
			Domain:   request.DKIM.Domain,
			Selector: request.DKIM.Selector,
			Key:      request.DKIM.Key,
		})
		if err != nil {
			return refusedAttempt(domain.RefusalTargetContent, err)
		}
		message = signed
	}

	// Send using native net/smtp (avoids BODY=8BITMIME extension issues - fix for issue #172)
	// Use sendRawEmailWithSettings for OAuth2 support
	if err := sendRawEmailWithSettings(
		ctx,
		smtpSettings,
		request.FromAddress,
		recipients,
		message,
		s.oauth2Provider,
	); err != nil {
		return fmt.Errorf("failed to send email: %w", err)
	}

	return nil
}

// asciiEmailDomain returns address with its domain in IDNA ASCII form. An address
// whose domain is already ASCII, or cannot be converted, is returned as is.
func asciiEmailDomain(address string) string {
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return address
	}
	domainPart := address[at+1:]
	for i := 0; i < len(domainPart); i++ {
		if domainPart[i] >= 0x80 {
			ascii, err := idna.Lookup.ToASCII(domainPart)
			if err != nil {
				return address
			}
			return address[:at+1] + ascii
		}
	}
	return address
}

// hasAddress reports whether one of the addresses is not empty.
func hasAddress(addresses []string) bool {
	for _, address := range addresses {
		if address != "" {
			return true
		}
	}
	return false
}

// oauth2RefusalTarget tells a token the identity provider refuses, which only a change of the
// account settles, from one it could not give now.
func oauth2RefusalTarget(err error) domain.RefusalTarget {
	var refused *oauth2TokenRefusedError
	if errors.As(err, &refused) {
		return domain.RefusalTargetAccount
	}
	return domain.RefusalTargetProvider
}
