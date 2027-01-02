package service

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	pkglogger "github.com/Notifuse/notifuse/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockSMTPServer is a test SMTP server that captures commands and messages
type mockSMTPServer struct {
	listener        net.Listener
	mu              sync.Mutex
	commands        []string
	messages        []capturedMessage
	authSuccess     bool
	closed          bool
	wg              sync.WaitGroup
	mailFromCmd     string // captures the exact MAIL FROM command
	multilineBanner bool   // send multi-line 220 banner (RFC 5321 compliant)
	// authMode controls which AUTH mechanisms the mock advertises/accepts:
	//   "" / "plain_login" -> advertises "AUTH PLAIN LOGIN" (default)
	//   "login_only"       -> advertises "AUTH LOGIN" only, rejects PLAIN with 504 (Azure-like)
	//   "no_auth_mech"     -> advertises only "AUTH CRAM-MD5" (no PLAIN/LOGIN)
	authMode  string
	loginUser string // decoded username captured during an AUTH LOGIN handshake
	loginPass string // decoded password captured during an AUTH LOGIN handshake
	// tlsCert, when set, enables STARTTLS support: the mock advertises
	// STARTTLS and upgrades the connection with this certificate when the
	// client requests it.
	tlsCert *tls.Certificate
}

type capturedMessage struct {
	from       string
	recipients []string
	data       []byte
}

func newMockSMTPServer(t *testing.T, authSuccess bool) *mockSMTPServer {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	server := &mockSMTPServer{
		listener:    listener,
		authSuccess: authSuccess,
		commands:    make([]string, 0),
		messages:    make([]capturedMessage, 0),
	}

	server.wg.Add(1)
	go server.serve()
	return server
}

// newMockSMTPServerWithMultilineBanner creates a mock SMTP server that sends
// a multi-line 220 greeting banner (RFC 5321 Section 4.2 compliant).
// This tests the fix for issue #183.
func newMockSMTPServerWithMultilineBanner(t *testing.T, authSuccess bool) *mockSMTPServer {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	server := &mockSMTPServer{
		listener:        listener,
		authSuccess:     authSuccess,
		commands:        make([]string, 0),
		messages:        make([]capturedMessage, 0),
		multilineBanner: true,
	}

	server.wg.Add(1)
	go server.serve()
	return server
}

// newMockSMTPServerWithAuthMode creates a mock SMTP server with a specific AUTH
// advertisement/acceptance behavior (see mockSMTPServer.authMode). Used to model
// LOGIN-only servers such as Azure Communication Services.
func newMockSMTPServerWithAuthMode(t *testing.T, authSuccess bool, authMode string) *mockSMTPServer {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	server := &mockSMTPServer{
		listener:    listener,
		authSuccess: authSuccess,
		authMode:    authMode,
		commands:    make([]string, 0),
		messages:    make([]capturedMessage, 0),
	}

	server.wg.Add(1)
	go server.serve()
	return server
}

func (s *mockSMTPServer) serve() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return
			}
			continue
		}
		s.wg.Add(1)
		go s.handleConnection(conn)
	}
}

func (s *mockSMTPServer) handleConnection(conn net.Conn) {
	defer s.wg.Done()
	// Close via closure: conn may be reassigned to a TLS conn mid-session by
	// the STARTTLS case below, and the upgraded conn is the one to close.
	defer func() { conn.Close() }()

	// On a TLS listener the server-side handshake happens lazily on first
	// I/O; bound it so a peer that never sends a ClientHello cannot block
	// Close()'s wg.Wait() forever.
	if tlsConn, ok := conn.(*tls.Conn); ok {
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		if err := tlsConn.Handshake(); err != nil {
			return
		}
		conn.SetDeadline(time.Time{})
	}

	reader := bufio.NewReader(conn)

	// Send greeting (multi-line or single-line based on configuration)
	if s.multilineBanner {
		// RFC 5321 multi-line 220 banner (issue #183)
		// Realistic example based on enterprise SMTP relays and ISP servers
		conn.Write([]byte("220-mail.example.com ESMTP Postfix\r\n"))
		conn.Write([]byte("220-Authorized use only. All activity may be monitored.\r\n"))
		conn.Write([]byte("220 Service ready\r\n"))
	} else {
		conn.Write([]byte("220 localhost SMTP Mock Server\r\n"))
	}

	var from string
	var recipients []string
	var inData bool
	var dataBuffer strings.Builder
	// AUTH LOGIN handshake state. The username/password arrive as bare base64
	// lines with no command prefix, so they must be intercepted before the
	// command switch (otherwise they fall through to the default "500" branch).
	var awaitingLoginUser, awaitingLoginPass bool

	for {
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}

		// The message body is kept as received, dot-stuffing included, minus the line
		// ending: trimming it would unfold MIME headers and strip the leading spaces
		// of a plain-text part.
		rawLine := strings.TrimRight(line, "\r\n")
		line = strings.TrimSpace(line)
		s.mu.Lock()
		s.commands = append(s.commands, line)
		s.mu.Unlock()

		if inData {
			if rawLine == "." {
				inData = false
				s.mu.Lock()
				s.messages = append(s.messages, capturedMessage{
					from:       from,
					recipients: recipients,
					data:       []byte(dataBuffer.String()),
				})
				s.mu.Unlock()
				conn.Write([]byte("250 OK message queued\r\n"))
				continue
			}
			dataBuffer.WriteString(rawLine + "\r\n")
			continue
		}

		// AUTH LOGIN handshake interception (must run before the command switch).
		if awaitingLoginUser {
			awaitingLoginUser = false
			if decoded, derr := base64.StdEncoding.DecodeString(line); derr == nil {
				s.mu.Lock()
				s.loginUser = string(decoded)
				s.mu.Unlock()
			}
			conn.Write([]byte("334 UGFzc3dvcmQ6\r\n")) // base64("Password:")
			awaitingLoginPass = true
			continue
		}
		if awaitingLoginPass {
			awaitingLoginPass = false
			if decoded, derr := base64.StdEncoding.DecodeString(line); derr == nil {
				s.mu.Lock()
				s.loginPass = string(decoded)
				s.mu.Unlock()
			}
			if s.authSuccess {
				conn.Write([]byte("235 Authentication successful\r\n"))
			} else {
				conn.Write([]byte("535 Authentication failed\r\n"))
			}
			continue
		}

		upperLine := strings.ToUpper(line)

		switch {
		case strings.HasPrefix(upperLine, "EHLO") || strings.HasPrefix(upperLine, "HELO"):
			conn.Write([]byte("250-localhost\r\n"))
			conn.Write([]byte("250-8BITMIME\r\n")) // Advertise 8BITMIME to test that we don't use it
			conn.Write([]byte("250-SMTPUTF8\r\n")) // Advertise SMTPUTF8 to test that we don't use it
			conn.Write([]byte("250-SIZE 10485760\r\n"))
			if s.tlsCert != nil {
				conn.Write([]byte("250-STARTTLS\r\n"))
			}
			switch s.authMode {
			case "login_only":
				conn.Write([]byte("250 AUTH LOGIN\r\n"))
			case "no_auth_mech":
				conn.Write([]byte("250 AUTH CRAM-MD5\r\n"))
			default:
				conn.Write([]byte("250 AUTH PLAIN LOGIN\r\n"))
			}

		case strings.HasPrefix(upperLine, "STARTTLS"):
			if s.tlsCert == nil {
				conn.Write([]byte("454 TLS not available\r\n"))
				continue
			}
			conn.Write([]byte("220 Ready to start TLS\r\n"))
			tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*s.tlsCert}})
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn = tlsConn
			reader = bufio.NewReader(conn)

		case strings.HasPrefix(upperLine, "AUTH LOGIN"):
			// Prompt for the username; the username/password lines are handled by
			// the awaitingLogin* interception above.
			conn.Write([]byte("334 VXNlcm5hbWU6\r\n")) // base64("Username:")
			awaitingLoginUser = true

		case strings.HasPrefix(upperLine, "AUTH PLAIN"):
			if s.authMode == "login_only" {
				// Azure Communication Services advertises LOGIN only and rejects
				// the PLAIN mechanism before checking credentials.
				conn.Write([]byte("504 5.5.4 Unrecognized authentication type\r\n"))
			} else if s.authSuccess {
				conn.Write([]byte("235 Authentication successful\r\n"))
			} else {
				conn.Write([]byte("535 Authentication failed\r\n"))
			}

		case strings.HasPrefix(upperLine, "AUTH"):
			// Any other mechanism (e.g. XOAUTH2).
			if s.authSuccess {
				conn.Write([]byte("235 Authentication successful\r\n"))
			} else {
				conn.Write([]byte("535 Authentication failed\r\n"))
			}

		case strings.HasPrefix(upperLine, "MAIL FROM:"):
			s.mu.Lock()
			s.mailFromCmd = line // Capture the exact MAIL FROM command
			s.mu.Unlock()
			// Extract email from MAIL FROM:<email>
			start := strings.Index(line, "<")
			end := strings.Index(line, ">")
			if start != -1 && end != -1 && end > start {
				from = line[start+1 : end]
			}
			conn.Write([]byte("250 OK\r\n"))

		case strings.HasPrefix(upperLine, "RCPT TO:"):
			start := strings.Index(line, "<")
			end := strings.Index(line, ">")
			if start != -1 && end != -1 && end > start {
				recipients = append(recipients, line[start+1:end])
			}
			conn.Write([]byte("250 OK\r\n"))

		case strings.HasPrefix(upperLine, "DATA"):
			inData = true
			dataBuffer.Reset()
			conn.Write([]byte("354 Start mail input\r\n"))

		case strings.HasPrefix(upperLine, "QUIT"):
			conn.Write([]byte("221 Bye\r\n"))
			return

		case strings.HasPrefix(upperLine, "RSET"):
			from = ""
			recipients = nil
			conn.Write([]byte("250 OK\r\n"))

		case strings.HasPrefix(upperLine, "NOOP"):
			conn.Write([]byte("250 OK\r\n"))

		default:
			conn.Write([]byte("500 Command not recognized\r\n"))
		}
	}
}

func (s *mockSMTPServer) Port() int {
	return s.listener.Addr().(*net.TCPAddr).Port
}

func (s *mockSMTPServer) Addr() string {
	return s.listener.Addr().String()
}

func (s *mockSMTPServer) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.listener.Close()
	s.wg.Wait()
}

func (s *mockSMTPServer) GetMailFromCommand() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mailFromCmd
}

func (s *mockSMTPServer) GetMessages() []capturedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]capturedMessage, len(s.messages))
	copy(result, s.messages)
	return result
}

func (s *mockSMTPServer) GetCommands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]string, len(s.commands))
	copy(result, s.commands)
	return result
}

// GetLoginCredentials returns the username/password the mock decoded during an
// AUTH LOGIN handshake.
func (s *mockSMTPServer) GetLoginCredentials() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loginUser, s.loginPass
}

// noopLogger implements logger.Logger interface for testing
type noopLogger struct{}

func (l *noopLogger) Debug(msg string)                                          {}
func (l *noopLogger) Info(msg string)                                           {}
func (l *noopLogger) Warn(msg string)                                           {}
func (l *noopLogger) Error(msg string)                                          {}
func (l *noopLogger) Fatal(msg string)                                          {}
func (l *noopLogger) WithField(key string, value interface{}) pkglogger.Logger  { return l }
func (l *noopLogger) WithFields(fields map[string]interface{}) pkglogger.Logger { return l }

// ============================================================================
// Tests for sendRawEmail function - Core fix for issue #172
// ============================================================================

func TestSendRawEmail_NoExtensionsInMailFrom(t *testing.T) {
	// CRITICAL TEST: Verify MAIL FROM doesn't contain BODY=8BITMIME or SMTPUTF8
	// This is the core fix for issue #172

	server := newMockSMTPServer(t, true)
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", port, "", "", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.NoError(t, err)

	// Verify MAIL FROM command doesn't contain problematic extensions
	mailFromCmd := server.GetMailFromCommand()
	require.NotEmpty(t, mailFromCmd, "MAIL FROM command should be captured")

	assert.NotContains(t, mailFromCmd, "BODY=8BITMIME", "MAIL FROM should not contain BODY=8BITMIME")
	assert.NotContains(t, mailFromCmd, "SMTPUTF8", "MAIL FROM should not contain SMTPUTF8")
	assert.NotContains(t, mailFromCmd, "SIZE=", "MAIL FROM should not contain SIZE parameter")

	// Verify we got the message
	messages := server.GetMessages()
	require.Len(t, messages, 1)
	assert.Equal(t, "sender@example.com", messages[0].from)
}

func TestSendRawEmail_Success_NoTLS(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", port, "", "", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
	assert.Equal(t, "sender@example.com", messages[0].from)
	assert.Contains(t, messages[0].recipients, "recipient@example.com")
}

func TestSendRawEmail_WithAuth_NoTLS(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", port, "user", "pass", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
}

func TestSendRawEmail_AuthFailure(t *testing.T) {
	server := newMockSMTPServer(t, false) // Auth will fail
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", port, "user", "pass", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.Error(t, err)
}

func TestSendRawEmail_ConnectionError(t *testing.T) {
	// Try to connect to a port that's not listening
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", 59999, "", "", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.Error(t, err)
}

// ============================================================================
// Tests for AUTH mechanism negotiation (Azure Communication Services advertises
// AUTH LOGIN only, rejecting AUTH PLAIN with 504)
// ============================================================================

// indexOfCmd returns the index of the first command equal to needle, or -1.
func indexOfCmd(commands []string, needle string) int {
	for i, c := range commands {
		if c == needle {
			return i
		}
	}
	return -1
}

func TestSendRawEmail_AuthLogin_Success(t *testing.T) {
	// LOGIN-only server (ACS-like): the sender must use the AUTH LOGIN handshake.
	server := newMockSMTPServerWithAuthMode(t, true, "login_only")
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", port, "acsuser", "acspass", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.NoError(t, err)

	commands := server.GetCommands()
	expectedUser := base64.StdEncoding.EncodeToString([]byte("acsuser"))
	expectedPass := base64.StdEncoding.EncodeToString([]byte("acspass"))

	// LOGIN must be used, PLAIN must NOT be attempted.
	for _, cmd := range commands {
		assert.NotContains(t, cmd, "AUTH PLAIN", "must not attempt AUTH PLAIN on a LOGIN-only server")
	}

	// Verify the exact handshake order: AUTH LOGIN -> base64(user) -> base64(pass).
	authIdx := indexOfCmd(commands, "AUTH LOGIN")
	userIdx := indexOfCmd(commands, expectedUser)
	passIdx := indexOfCmd(commands, expectedPass)
	require.GreaterOrEqual(t, authIdx, 0, "AUTH LOGIN not sent: %v", commands)
	require.Greater(t, userIdx, authIdx, "base64(username) must follow AUTH LOGIN: %v", commands)
	require.Greater(t, passIdx, userIdx, "base64(password) must follow username: %v", commands)

	// Verify the wire bytes decoded to the intended credentials.
	gotUser, gotPass := server.GetLoginCredentials()
	assert.Equal(t, "acsuser", gotUser)
	assert.Equal(t, "acspass", gotPass)

	// And the message was delivered.
	require.Len(t, server.GetMessages(), 1)
}

func TestSendRawEmail_AuthLogin_Failure(t *testing.T) {
	// LOGIN-only server that rejects the credentials at the final step.
	server := newMockSMTPServerWithAuthMode(t, false, "login_only")
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", port, "acsuser", "wrongpass", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "authentication failed with code: 535")
}

func TestSendRawEmail_PlainPreferredWhenBothAdvertised(t *testing.T) {
	// Default server advertises "AUTH PLAIN LOGIN"; PLAIN must win.
	server := newMockSMTPServer(t, true)
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", port, "user", "pass", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.NoError(t, err)

	commands := server.GetCommands()
	foundPlain := false
	for _, cmd := range commands {
		if strings.HasPrefix(cmd, "AUTH PLAIN") {
			foundPlain = true
		}
		assert.NotEqual(t, "AUTH LOGIN", cmd, "must prefer PLAIN when both are advertised")
	}
	assert.True(t, foundPlain, "expected AUTH PLAIN to be used when advertised")
}

func TestSendRawEmail_NoSupportedMechanism(t *testing.T) {
	// Server advertises only CRAM-MD5 (neither PLAIN nor LOGIN). With credentials
	// set, the sender must fail with a clear diagnostic rather than blind-firing
	// AUTH PLAIN (which would leak credentials / reproduce the opaque error).
	server := newMockSMTPServerWithAuthMode(t, true, "no_auth_mech")
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", port, "user", "pass", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no supported AUTH mechanism")
}

func TestParseAuthMechanisms(t *testing.T) {
	testCases := []struct {
		name     string
		lines    []string
		expected map[string]bool
	}{
		{
			name:     "plain and login",
			lines:    []string{"localhost", "8BITMIME", "AUTH PLAIN LOGIN"},
			expected: map[string]bool{"PLAIN": true, "LOGIN": true},
		},
		{
			name:     "login only",
			lines:    []string{"localhost", "AUTH LOGIN"},
			expected: map[string]bool{"LOGIN": true},
		},
		{
			name:     "legacy exchange equals syntax",
			lines:    []string{"AUTH=LOGIN"},
			expected: map[string]bool{"LOGIN": true},
		},
		{
			name:     "mixed case",
			lines:    []string{"auth Plain Login"},
			expected: map[string]bool{"PLAIN": true, "LOGIN": true},
		},
		{
			name:     "standard and legacy lines combined",
			lines:    []string{"AUTH PLAIN LOGIN XOAUTH2", "AUTH=PLAIN", "AUTH=LOGIN"},
			expected: map[string]bool{"PLAIN": true, "LOGIN": true, "XOAUTH2": true},
		},
		{
			name:     "blank continuation lines ignored",
			lines:    []string{"", "AUTH LOGIN", ""},
			expected: map[string]bool{"LOGIN": true},
		},
		{
			// Real EHLO capability set observed from Azure Communication Services
			// (smtp.azurecomm.net): advertises LOGIN + XOAUTH2 but not PLAIN.
			name: "azure communication services real capabilities",
			lines: []string{
				"ic3-transport Hello [1.2.3.4]",
				"SIZE 31457280",
				"ENHANCEDSTATUSCODES",
				"AUTH LOGIN XOAUTH2",
				"8BITMIME",
				"BINARYMIME",
				"CHUNKING",
				"SMTPUTF8",
			},
			expected: map[string]bool{"LOGIN": true, "XOAUTH2": true},
		},
		{
			name:     "no auth line",
			lines:    []string{"localhost", "8BITMIME", "SIZE 1024"},
			expected: map[string]bool{},
		},
		{
			name:     "auth-prefixed non-auth capability ignored",
			lines:    []string{"AUTHORIZE SOMETHING"},
			expected: map[string]bool{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, parseAuthMechanisms(tc.lines))
		})
	}
}

func TestSendRawEmail_MultipleRecipients(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: to@example.com\r\nCc: cc@example.com\r\n\r\nTest body")

	recipients := []string{"to@example.com", "cc@example.com", "bcc@example.com"}
	err := sendRawEmail("127.0.0.1", port, "", "", false, "sender@example.com", recipients, msg)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
	assert.Len(t, messages[0].recipients, 3)
}

func TestSendRawEmail_MultilineBanner(t *testing.T) {
	// Test fix for issue #183: Multi-line 220 banner handling
	// RFC 5321 Section 4.2 allows multi-line greetings like:
	// 220-smtp.example.com ESMTP
	// 220-Additional info
	// 220 Service ready

	server := newMockSMTPServerWithMultilineBanner(t, true)
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", port, "", "", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.NoError(t, err, "Should handle multi-line 220 banner without error")

	messages := server.GetMessages()
	require.Len(t, messages, 1)
	assert.Equal(t, "sender@example.com", messages[0].from)
	assert.Contains(t, messages[0].recipients, "recipient@example.com")
}

func TestSendRawEmail_MultilineBannerWithAuth(t *testing.T) {
	// Test multi-line banner with authentication
	server := newMockSMTPServerWithMultilineBanner(t, true)
	defer server.Close()

	port := server.Port()
	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmail("127.0.0.1", port, "user", "pass", false, "sender@example.com", []string{"recipient@example.com"}, msg)
	require.NoError(t, err, "Should handle multi-line 220 banner with auth without error")

	messages := server.GetMessages()
	require.Len(t, messages, 1)
}

// ============================================================================
// Tests for SMTPService.SendEmail with real message composition
// ============================================================================

func TestSMTPService_SendEmail_Integration(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     server.Port(),
			Username: "",
			Password: "",
			UseTLS:   false,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1><p>This is a test.</p>",
		Provider:      provider,
		EmailOptions:  domain.EmailOptions{},
	}

	err := service.SendEmail(context.Background(), request)
	require.NoError(t, err)

	// Verify message was sent
	messages := server.GetMessages()
	require.Len(t, messages, 1)
	assert.Equal(t, "sender@example.com", messages[0].from)

	// Verify no extensions in MAIL FROM (issue #172 fix)
	mailFromCmd := server.GetMailFromCommand()
	assert.NotContains(t, mailFromCmd, "BODY=8BITMIME")
	assert.NotContains(t, mailFromCmd, "SMTPUTF8")
}

func TestSMTPService_SendEmail_DefaultEhloUsesFromDomain(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     server.Port(),
			Username: "",
			Password: "",
			UseTLS:   false,
			// EHLOHostname left empty - should derive from from-email domain
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions:  domain.EmailOptions{},
	}

	err := service.SendEmail(context.Background(), request)
	require.NoError(t, err)

	// Verify EHLO used the domain from the from-email address
	commands := server.GetCommands()
	foundEhlo := false
	for _, cmd := range commands {
		if strings.HasPrefix(strings.ToUpper(cmd), "EHLO") {
			assert.Equal(t, "EHLO example.com", cmd)
			foundEhlo = true
			break
		}
	}
	assert.True(t, foundEhlo, "Should have sent an EHLO command")
}

func TestSMTPService_SendEmail_CustomEHLOHostname(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:         "127.0.0.1",
			Port:         server.Port(),
			Username:     "",
			Password:     "",
			UseTLS:       false,
			EHLOHostname: "mail.example.com",
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions:  domain.EmailOptions{},
	}

	err := service.SendEmail(context.Background(), request)
	require.NoError(t, err)

	// Verify EHLO used the custom hostname
	commands := server.GetCommands()
	foundEhlo := false
	for _, cmd := range commands {
		if strings.HasPrefix(strings.ToUpper(cmd), "EHLO") {
			assert.Equal(t, "EHLO mail.example.com", cmd)
			foundEhlo = true
			break
		}
	}
	assert.True(t, foundEhlo, "Should have sent an EHLO command")
}

func TestSMTPService_SendEmail_WithCCAndBCC(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     server.Port(),
			Username: "",
			Password: "",
			UseTLS:   false,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "to@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions: domain.EmailOptions{
			CC:  []string{"cc1@example.com", "cc2@example.com"},
			BCC: []string{"bcc@example.com"},
		},
	}

	err := service.SendEmail(context.Background(), request)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
	// Should have 4 recipients: to + 2 CC + 1 BCC
	assert.Len(t, messages[0].recipients, 4)
}

func TestSMTPService_SendEmail_WithAttachment(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     server.Port(),
			Username: "",
			Password: "",
			UseTLS:   false,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test with Attachment",
		Content:       "<h1>See attached</h1>",
		Provider:      provider,
		EmailOptions: domain.EmailOptions{
			Attachments: []domain.Attachment{
				{
					Filename:    "test.txt",
					Content:     "SGVsbG8gV29ybGQh", // "Hello World!" in base64
					ContentType: "text/plain",
					Disposition: "attachment",
				},
			},
		},
	}

	err := service.SendEmail(context.Background(), request)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
	// Verify attachment is in the message data
	assert.Contains(t, string(messages[0].data), "test.txt")
}

func TestSMTPService_SendEmail_WithReplyTo(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     server.Port(),
			Username: "",
			Password: "",
			UseTLS:   false,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions: domain.EmailOptions{
			ReplyTo: "reply@example.com",
		},
	}

	err := service.SendEmail(context.Background(), request)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
	// Verify Reply-To header is in the message
	assert.Contains(t, string(messages[0].data), "Reply-To:")
}

func TestSMTPService_SendEmail_WithListUnsubscribe(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     server.Port(),
			Username: "",
			Password: "",
			UseTLS:   false,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions: domain.EmailOptions{
			ListUnsubscribeURL: "https://example.com/unsubscribe",
		},
	}

	err := service.SendEmail(context.Background(), request)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
	// Verify List-Unsubscribe headers are in the message
	assert.Contains(t, string(messages[0].data), "List-Unsubscribe:")
	assert.Contains(t, string(messages[0].data), "List-Unsubscribe-Post:")
}

func TestSMTPService_SendEmail_InlineAttachment(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     server.Port(),
			Username: "",
			Password: "",
			UseTLS:   false,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test with Inline Image",
		Content:       "<h1>See image</h1><img src=\"cid:logo.png\">",
		Provider:      provider,
		EmailOptions: domain.EmailOptions{
			Attachments: []domain.Attachment{
				{
					Filename:    "logo.png",
					Content:     "iVBORw0KGgo=", // minimal PNG header in base64
					ContentType: "image/png",
					Disposition: "inline",
				},
			},
		},
	}

	err := service.SendEmail(context.Background(), request)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
	assert.Contains(t, string(messages[0].data), "logo.png")
	// RFC 2045: the Content-ID header value must be wrapped in angle brackets,
	// or strict clients (Outlook desktop) won't resolve the cid: reference.
	assert.Contains(t, string(messages[0].data), "Content-Id: <logo.png>")
}

func TestSMTPService_SendEmail_InlineAttachmentWithContentID(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     server.Port(),
			Username: "",
			Password: "",
			UseTLS:   false,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test with Inline Image",
		Content:       "<h1>Your QR</h1><img src=\"cid:checkInQr\">",
		Provider:      provider,
		EmailOptions: domain.EmailOptions{
			Attachments: []domain.Attachment{
				{
					Filename:    "check-in-qr.png",
					Content:     "iVBORw0KGgo=", // minimal PNG header in base64
					ContentType: "image/png",
					Disposition: "inline",
					ContentID:   "checkInQr",
				},
			},
		},
	}

	err := service.SendEmail(context.Background(), request)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
	data := string(messages[0].data)
	// The caller-provided content_id is used, angle-bracketed per RFC 2045,
	// while the filename is preserved independently on Content-Disposition.
	assert.Contains(t, data, "Content-Id: <checkInQr>")
	assert.NotContains(t, data, "Content-Id: <check-in-qr.png>")
	assert.Contains(t, data, "check-in-qr.png")
}

// ============================================================================
// Validation tests
// ============================================================================

func TestSMTPService_SendEmail_MissingSMTPSettings(t *testing.T) {
	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: nil, // Missing SMTP settings
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions:  domain.EmailOptions{},
	}

	err := service.SendEmail(context.Background(), request)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SMTP settings required")
}

func TestSMTPService_SendEmail_EmptyMessageID(t *testing.T) {
	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     587,
			Username: "user",
			Password: "pass",
			UseTLS:   true,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "", // Empty message ID
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions:  domain.EmailOptions{},
	}

	err := service.SendEmail(context.Background(), request)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "message ID is required")
}

func TestSMTPService_SendEmail_EmptySubject(t *testing.T) {
	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     587,
			Username: "user",
			Password: "pass",
			UseTLS:   true,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "", // Empty subject
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions:  domain.EmailOptions{},
	}

	err := service.SendEmail(context.Background(), request)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "subject is required")
}

func TestSMTPService_SendEmail_EmptyContent(t *testing.T) {
	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     587,
			Username: "user",
			Password: "pass",
			UseTLS:   true,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test Subject",
		Content:       "", // Empty content
		Provider:      provider,
		EmailOptions:  domain.EmailOptions{},
	}

	err := service.SendEmail(context.Background(), request)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "content is required")
}

func TestSMTPService_SendEmail_InvalidBase64Attachment(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     server.Port(),
			Username: "",
			Password: "",
			UseTLS:   false,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions: domain.EmailOptions{
			Attachments: []domain.Attachment{
				{
					Filename:    "test.pdf",
					Content:     "not-valid-base64!@#$",
					ContentType: "application/pdf",
					Disposition: "attachment",
				},
			},
		},
	}

	err := service.SendEmail(context.Background(), request)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to decode content")
}

func TestSMTPService_SendEmail_ConnectionError(t *testing.T) {
	log := &noopLogger{}
	service := NewSMTPService(log)

	// Use a port that's not listening
	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     59999, // Unlikely to be in use
			Username: "",
			Password: "",
			UseTLS:   false,
		},
	}

	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "recipient@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions:  domain.EmailOptions{},
	}

	err := service.SendEmail(context.Background(), request)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to send email")
}

func TestNewSMTPService(t *testing.T) {
	log := &noopLogger{}
	service := NewSMTPService(log)

	require.NotNil(t, service)
	require.Equal(t, log, service.logger)
}

func TestSMTPService_SendEmail_EmptyCCAndBCCFiltering(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	log := &noopLogger{}
	service := NewSMTPService(log)

	provider := &domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP,
		SMTP: &domain.SMTPSettings{
			Host:     "127.0.0.1",
			Port:     server.Port(),
			Username: "",
			Password: "",
			UseTLS:   false,
		},
	}

	// CC and BCC with some empty strings that should be filtered out
	request := domain.SendEmailProviderRequest{
		WorkspaceID:   "workspace-123",
		IntegrationID: "integration-123",
		MessageID:     "message-123",
		FromAddress:   "sender@example.com",
		FromName:      "Test Sender",
		To:            "to@example.com",
		Subject:       "Test Subject",
		Content:       "<h1>Hello</h1>",
		Provider:      provider,
		EmailOptions: domain.EmailOptions{
			CC:  []string{"", "cc@example.com", ""},
			BCC: []string{"bcc@example.com", ""},
		},
	}

	err := service.SendEmail(context.Background(), request)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
	// Should have 3 recipients: to + 1 valid CC + 1 valid BCC (empty strings filtered)
	assert.Len(t, messages[0].recipients, 3)
}

// ============================================================================
// OAuth2 XOAUTH2 Authentication Tests
// ============================================================================

// mockOAuth2SMTPServer is a test SMTP server that accepts XOAUTH2 authentication
type mockOAuth2SMTPServer struct {
	*mockSMTPServer
	expectedToken    string
	expectedUsername string
	authCommands     []string
}

func newMockOAuth2SMTPServer(t *testing.T, expectedToken, expectedUsername string) *mockOAuth2SMTPServer {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	server := &mockOAuth2SMTPServer{
		mockSMTPServer: &mockSMTPServer{
			listener:    listener,
			authSuccess: true,
			commands:    make([]string, 0),
			messages:    make([]capturedMessage, 0),
		},
		expectedToken:    expectedToken,
		expectedUsername: expectedUsername,
		authCommands:     make([]string, 0),
	}

	server.wg.Add(1)
	go server.serveOAuth2()
	return server
}

func (s *mockOAuth2SMTPServer) serveOAuth2() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return
			}
			continue
		}
		s.wg.Add(1)
		go s.handleOAuth2Connection(conn)
	}
}

func (s *mockOAuth2SMTPServer) handleOAuth2Connection(conn net.Conn) {
	defer s.wg.Done()
	defer conn.Close()

	reader := bufio.NewReader(conn)

	// Send greeting
	conn.Write([]byte("220 localhost SMTP OAuth2 Mock Server\r\n"))

	var from string
	var recipients []string
	var inData bool
	var dataBuffer strings.Builder

	for {
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}

		line = strings.TrimSpace(line)
		s.mu.Lock()
		s.commands = append(s.commands, line)
		s.mu.Unlock()

		if inData {
			if line == "." {
				inData = false
				s.mu.Lock()
				s.messages = append(s.messages, capturedMessage{
					from:       from,
					recipients: recipients,
					data:       []byte(dataBuffer.String()),
				})
				s.mu.Unlock()
				conn.Write([]byte("250 OK message queued\r\n"))
				continue
			}
			dataBuffer.WriteString(line + "\r\n")
			continue
		}

		upperLine := strings.ToUpper(line)

		switch {
		case strings.HasPrefix(upperLine, "EHLO") || strings.HasPrefix(upperLine, "HELO"):
			conn.Write([]byte("250-localhost\r\n"))
			conn.Write([]byte("250-AUTH PLAIN LOGIN XOAUTH2\r\n")) // Advertise XOAUTH2
			conn.Write([]byte("250 SIZE 10485760\r\n"))

		case strings.HasPrefix(upperLine, "AUTH XOAUTH2"):
			s.mu.Lock()
			s.authCommands = append(s.authCommands, line)
			s.mu.Unlock()

			// Extract and validate the XOAUTH2 string
			parts := strings.SplitN(line, " ", 3)
			if len(parts) < 3 {
				conn.Write([]byte("535 5.7.8 Invalid XOAUTH2 token\r\n"))
				continue
			}

			// Decode the base64 XOAUTH2 string
			decoded, err := base64.StdEncoding.DecodeString(parts[2])
			if err != nil {
				conn.Write([]byte("535 5.7.8 Invalid base64 encoding\r\n"))
				continue
			}

			// Parse XOAUTH2 format: user=<email>\x01auth=Bearer <token>\x01\x01
			xoauth2Str := string(decoded)
			if !strings.HasPrefix(xoauth2Str, "user=") {
				conn.Write([]byte("535 5.7.8 Invalid XOAUTH2 format\r\n"))
				continue
			}

			// Extract username and token
			userEnd := strings.Index(xoauth2Str, "\x01")
			if userEnd == -1 {
				conn.Write([]byte("535 5.7.8 Invalid XOAUTH2 format\r\n"))
				continue
			}
			username := strings.TrimPrefix(xoauth2Str[:userEnd], "user=")

			authStart := strings.Index(xoauth2Str, "auth=Bearer ")
			if authStart == -1 {
				conn.Write([]byte("535 5.7.8 Invalid XOAUTH2 format\r\n"))
				continue
			}
			tokenStart := authStart + len("auth=Bearer ")
			tokenEnd := strings.Index(xoauth2Str[tokenStart:], "\x01")
			if tokenEnd == -1 {
				conn.Write([]byte("535 5.7.8 Invalid XOAUTH2 format\r\n"))
				continue
			}
			token := xoauth2Str[tokenStart : tokenStart+tokenEnd]

			// Validate credentials
			if username == s.expectedUsername && token == s.expectedToken {
				conn.Write([]byte("235 2.7.0 Authentication successful\r\n"))
			} else {
				conn.Write([]byte("535 5.7.3 Authentication unsuccessful\r\n"))
			}

		case strings.HasPrefix(upperLine, "AUTH"):
			// Basic AUTH PLAIN for fallback
			if s.authSuccess {
				conn.Write([]byte("235 Authentication successful\r\n"))
			} else {
				conn.Write([]byte("535 Authentication failed\r\n"))
			}

		case strings.HasPrefix(upperLine, "MAIL FROM:"):
			s.mu.Lock()
			s.mailFromCmd = line
			s.mu.Unlock()
			start := strings.Index(line, "<")
			end := strings.Index(line, ">")
			if start != -1 && end != -1 && end > start {
				from = line[start+1 : end]
			}
			conn.Write([]byte("250 OK\r\n"))

		case strings.HasPrefix(upperLine, "RCPT TO:"):
			start := strings.Index(line, "<")
			end := strings.Index(line, ">")
			if start != -1 && end != -1 && end > start {
				recipients = append(recipients, line[start+1:end])
			}
			conn.Write([]byte("250 OK\r\n"))

		case strings.HasPrefix(upperLine, "DATA"):
			inData = true
			dataBuffer.Reset()
			conn.Write([]byte("354 Start mail input\r\n"))

		case strings.HasPrefix(upperLine, "QUIT"):
			conn.Write([]byte("221 Bye\r\n"))
			return

		default:
			conn.Write([]byte("500 Command not recognized\r\n"))
		}
	}
}

func (s *mockOAuth2SMTPServer) GetAuthCommands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]string, len(s.authCommands))
	copy(result, s.authCommands)
	return result
}

func TestSendRawEmailWithSettings_OAuth2_XOAUTH2(t *testing.T) {
	expectedToken := "test-access-token-123"
	// expectedUsername is now the sender email (from parameter), not settings.Username
	expectedUsername := "sender@example.com"

	server := newMockOAuth2SMTPServer(t, expectedToken, expectedUsername)
	defer server.Close()

	settings := &domain.SMTPSettings{
		Host:               "127.0.0.1",
		Port:               server.Port(),
		UseTLS:             false,
		AuthType:           "oauth2",
		OAuth2Provider:     "microsoft",
		OAuth2TenantID:     "tenant-123",
		OAuth2ClientID:     "client-123",
		OAuth2ClientSecret: "secret-123",
		// Username is no longer required for OAuth2
	}

	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	// Mock OAuth2 token service
	mockTokenService := &mockOAuth2TokenService{
		token: expectedToken,
	}

	err := sendRawEmailWithSettings(context.Background(), settings, "sender@example.com", []string{"recipient@example.com"}, msg, mockTokenService)
	require.NoError(t, err)

	// Verify AUTH XOAUTH2 was sent
	authCommands := server.GetAuthCommands()
	require.Len(t, authCommands, 1, "Should have sent AUTH XOAUTH2 command")
	assert.Contains(t, authCommands[0], "AUTH XOAUTH2")

	// Verify message was sent
	messages := server.GetMessages()
	require.Len(t, messages, 1)
}

func TestSendRawEmailWithSettings_OAuth2_InvalidToken(t *testing.T) {
	// Server expects sender email (from parameter) as user in XOAUTH2
	server := newMockOAuth2SMTPServer(t, "correct-token", "sender@example.com")
	defer server.Close()

	settings := &domain.SMTPSettings{
		Host:               "127.0.0.1",
		Port:               server.Port(),
		UseTLS:             false,
		AuthType:           "oauth2",
		OAuth2Provider:     "microsoft",
		OAuth2TenantID:     "tenant-123",
		OAuth2ClientID:     "client-123",
		OAuth2ClientSecret: "secret-123",
		// Username is no longer required for OAuth2
	}

	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	// Mock OAuth2 token service with wrong token
	mockTokenService := &mockOAuth2TokenService{
		token: "wrong-token",
	}

	err := sendRawEmailWithSettings(context.Background(), settings, "sender@example.com", []string{"recipient@example.com"}, msg, mockTokenService)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "authentication")
}

func TestSendRawEmailWithSettings_BasicAuth_Fallback(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	settings := &domain.SMTPSettings{
		Host:     "127.0.0.1",
		Port:     server.Port(),
		UseTLS:   false,
		AuthType: "basic",
		Username: "user",
		Password: "pass",
	}

	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmailWithSettings(context.Background(), settings, "sender@example.com", []string{"recipient@example.com"}, msg, nil)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
}

func TestSendRawEmailWithSettings_EmptyAuthType_DefaultsToBasic(t *testing.T) {
	server := newMockSMTPServer(t, true)
	defer server.Close()

	settings := &domain.SMTPSettings{
		Host:     "127.0.0.1",
		Port:     server.Port(),
		UseTLS:   false,
		AuthType: "", // Empty should default to basic
		Username: "user",
		Password: "pass",
	}

	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	err := sendRawEmailWithSettings(context.Background(), settings, "sender@example.com", []string{"recipient@example.com"}, msg, nil)
	require.NoError(t, err)

	messages := server.GetMessages()
	require.Len(t, messages, 1)
}

func TestXOAuth2StringFormat(t *testing.T) {
	// Test the exact format of XOAUTH2 string
	username := "user@example.com"
	token := "ya29.test-token"

	// Expected format: base64("user=" + email + "\x01auth=Bearer " + token + "\x01\x01")
	xoauth2String := fmt.Sprintf("user=%s\x01auth=Bearer %s\x01\x01", username, token)
	encoded := base64.StdEncoding.EncodeToString([]byte(xoauth2String))

	// Decode and verify format
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)

	decodedStr := string(decoded)
	assert.True(t, strings.HasPrefix(decodedStr, "user=user@example.com\x01"))
	assert.Contains(t, decodedStr, "auth=Bearer ya29.test-token")
	assert.True(t, strings.HasSuffix(decodedStr, "\x01\x01"))
}

func TestSendRawEmailWithSettings_OAuth2_TokenServiceError(t *testing.T) {
	// Server expects sender email (from parameter) as user in XOAUTH2
	server := newMockOAuth2SMTPServer(t, "token", "sender@example.com")
	defer server.Close()

	settings := &domain.SMTPSettings{
		Host:               "127.0.0.1",
		Port:               server.Port(),
		UseTLS:             false,
		AuthType:           "oauth2",
		OAuth2Provider:     "microsoft",
		OAuth2TenantID:     "tenant-123",
		OAuth2ClientID:     "client-123",
		OAuth2ClientSecret: "secret-123",
		// Username is no longer required for OAuth2
	}

	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	// Mock OAuth2 token service that returns an error
	mockTokenService := &mockOAuth2TokenService{
		err: fmt.Errorf("failed to get access token"),
	}

	err := sendRawEmailWithSettings(context.Background(), settings, "sender@example.com", []string{"recipient@example.com"}, msg, mockTokenService)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get OAuth2 token")
}

// mockOAuth2TokenService is a mock implementation of OAuth2TokenService for testing
type mockOAuth2TokenService struct {
	token            string
	err              error
	invalidateCalled bool
	callCount        int
	tokensOnRetry    []string // tokens to return on subsequent calls (for retry testing)
	lastCtx          context.Context
}

func (m *mockOAuth2TokenService) GetAccessToken(ctx context.Context, settings *domain.SMTPSettings) (string, error) {
	m.callCount++
	m.lastCtx = ctx
	if m.err != nil {
		return "", m.err
	}
	// If we have retry tokens configured and this isn't the first call, use them
	if len(m.tokensOnRetry) > 0 && m.callCount > 1 {
		idx := m.callCount - 2 // 0-indexed for tokensOnRetry
		if idx < len(m.tokensOnRetry) {
			return m.tokensOnRetry[idx], nil
		}
	}
	return m.token, nil
}

func (m *mockOAuth2TokenService) InvalidateCacheForSettings(settings *domain.SMTPSettings) {
	m.invalidateCalled = true
}

// mockOAuth2SMTPServerWithRetry is an SMTP server that fails the first auth attempt but succeeds on retry
type mockOAuth2SMTPServerWithRetry struct {
	*mockSMTPServer
	expectedToken    string
	expectedUsername string
	authAttempts     int
	authCommands     []string
	retryReply       string // the reply to the second attempt, when it is set
}

func newMockOAuth2SMTPServerWithRetry(t *testing.T, expectedToken, expectedUsername string) *mockOAuth2SMTPServerWithRetry {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	server := &mockOAuth2SMTPServerWithRetry{
		mockSMTPServer: &mockSMTPServer{
			listener:    listener,
			authSuccess: true,
			commands:    make([]string, 0),
			messages:    make([]capturedMessage, 0),
		},
		expectedToken:    expectedToken,
		expectedUsername: expectedUsername,
		authCommands:     make([]string, 0),
	}

	server.wg.Add(1)
	go server.serveWithRetry()
	return server
}

func (s *mockOAuth2SMTPServerWithRetry) serveWithRetry() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return
			}
			continue
		}
		s.wg.Add(1)
		go s.handleConnectionWithRetry(conn)
	}
}

func (s *mockOAuth2SMTPServerWithRetry) handleConnectionWithRetry(conn net.Conn) {
	defer s.wg.Done()
	defer conn.Close()

	reader := bufio.NewReader(conn)

	// Send greeting
	conn.Write([]byte("220 localhost SMTP OAuth2 Retry Mock Server\r\n"))

	var from string
	var recipients []string
	var inData bool
	var dataBuffer strings.Builder

	for {
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}

		line = strings.TrimSpace(line)
		s.mu.Lock()
		s.commands = append(s.commands, line)
		s.mu.Unlock()

		if inData {
			if line == "." {
				inData = false
				s.mu.Lock()
				s.messages = append(s.messages, capturedMessage{
					from:       from,
					recipients: recipients,
					data:       []byte(dataBuffer.String()),
				})
				s.mu.Unlock()
				conn.Write([]byte("250 OK message queued\r\n"))
				continue
			}
			dataBuffer.WriteString(line + "\r\n")
			continue
		}

		upperLine := strings.ToUpper(line)

		switch {
		case strings.HasPrefix(upperLine, "EHLO") || strings.HasPrefix(upperLine, "HELO"):
			conn.Write([]byte("250-localhost\r\n"))
			conn.Write([]byte("250-AUTH PLAIN LOGIN XOAUTH2\r\n"))
			conn.Write([]byte("250 SIZE 10485760\r\n"))

		case strings.HasPrefix(upperLine, "AUTH XOAUTH2"):
			s.mu.Lock()
			s.authAttempts++
			attempt := s.authAttempts
			s.authCommands = append(s.authCommands, line)
			s.mu.Unlock()

			// First attempt fails with 535, second succeeds if correct token
			if attempt == 1 {
				conn.Write([]byte("535 5.7.3 Token expired\r\n"))
				continue
			}

			if s.retryReply != "" {
				conn.Write([]byte(s.retryReply + "\r\n"))
				continue
			}

			// Validate credentials on retry
			parts := strings.SplitN(line, " ", 3)
			if len(parts) < 3 {
				conn.Write([]byte("535 5.7.8 Invalid XOAUTH2 token\r\n"))
				continue
			}

			decoded, err := base64.StdEncoding.DecodeString(parts[2])
			if err != nil {
				conn.Write([]byte("535 5.7.8 Invalid base64 encoding\r\n"))
				continue
			}

			xoauth2Str := string(decoded)
			userEnd := strings.Index(xoauth2Str, "\x01")
			if userEnd == -1 || !strings.HasPrefix(xoauth2Str, "user=") {
				conn.Write([]byte("535 5.7.8 Invalid XOAUTH2 format\r\n"))
				continue
			}
			username := strings.TrimPrefix(xoauth2Str[:userEnd], "user=")

			authStart := strings.Index(xoauth2Str, "auth=Bearer ")
			if authStart == -1 {
				conn.Write([]byte("535 5.7.8 Invalid XOAUTH2 format\r\n"))
				continue
			}
			tokenStart := authStart + len("auth=Bearer ")
			tokenEnd := strings.Index(xoauth2Str[tokenStart:], "\x01")
			if tokenEnd == -1 {
				conn.Write([]byte("535 5.7.8 Invalid XOAUTH2 format\r\n"))
				continue
			}
			token := xoauth2Str[tokenStart : tokenStart+tokenEnd]

			if username == s.expectedUsername && token == s.expectedToken {
				conn.Write([]byte("235 2.7.0 Authentication successful\r\n"))
			} else {
				conn.Write([]byte("535 5.7.3 Authentication unsuccessful\r\n"))
			}

		case strings.HasPrefix(upperLine, "MAIL FROM:"):
			s.mu.Lock()
			s.mailFromCmd = line
			s.mu.Unlock()
			start := strings.Index(line, "<")
			end := strings.Index(line, ">")
			if start != -1 && end != -1 && end > start {
				from = line[start+1 : end]
			}
			conn.Write([]byte("250 OK\r\n"))

		case strings.HasPrefix(upperLine, "RCPT TO:"):
			start := strings.Index(line, "<")
			end := strings.Index(line, ">")
			if start != -1 && end != -1 && end > start {
				recipients = append(recipients, line[start+1:end])
			}
			conn.Write([]byte("250 OK\r\n"))

		case strings.HasPrefix(upperLine, "DATA"):
			inData = true
			dataBuffer.Reset()
			conn.Write([]byte("354 Start mail input\r\n"))

		case strings.HasPrefix(upperLine, "QUIT"):
			conn.Write([]byte("221 Bye\r\n"))
			return

		default:
			conn.Write([]byte("500 Command not recognized\r\n"))
		}
	}
}

func (s *mockOAuth2SMTPServerWithRetry) GetAuthAttempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authAttempts
}

func (s *mockOAuth2SMTPServerWithRetry) GetAuthCommands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]string, len(s.authCommands))
	copy(result, s.authCommands)
	return result
}

func TestSendRawEmailWithSettings_OAuth2_RetryOnExpiredToken(t *testing.T) {
	expectedToken := "new-valid-token"
	// expectedUsername is now the sender email (from parameter)
	expectedUsername := "sender@example.com"

	server := newMockOAuth2SMTPServerWithRetry(t, expectedToken, expectedUsername)
	defer server.Close()

	settings := &domain.SMTPSettings{
		Host:               "127.0.0.1",
		Port:               server.Port(),
		UseTLS:             false,
		AuthType:           "oauth2",
		OAuth2Provider:     "microsoft",
		OAuth2TenantID:     "tenant-123",
		OAuth2ClientID:     "client-123",
		OAuth2ClientSecret: "secret-123",
		// Username is no longer required for OAuth2
	}

	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	// Mock token service that returns expired token first, then valid token on retry
	mockTokenService := &mockOAuth2TokenService{
		token:         "expired-token",
		tokensOnRetry: []string{expectedToken},
	}

	err := sendRawEmailWithSettings(context.Background(), settings, "sender@example.com", []string{"recipient@example.com"}, msg, mockTokenService)
	require.NoError(t, err)

	// Verify retry happened
	assert.True(t, mockTokenService.invalidateCalled, "InvalidateCacheForSettings should have been called")
	assert.Equal(t, 2, mockTokenService.callCount, "GetAccessToken should have been called twice")
	assert.Equal(t, 2, server.GetAuthAttempts(), "Server should have received 2 auth attempts")

	// Verify message was sent
	messages := server.GetMessages()
	require.Len(t, messages, 1)
}

func TestSendRawEmailWithSettings_OAuth2_ErrorDecoding(t *testing.T) {
	// Create a server that returns a base64-encoded error response
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	// Start server in background
	var wg sync.WaitGroup
	wg.Add(1)
	closed := false
	var mu sync.Mutex

	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				mu.Lock()
				c := closed
				mu.Unlock()
				if c {
					return
				}
				continue
			}

			reader := bufio.NewReader(conn)
			conn.Write([]byte("220 localhost SMTP Error Test Server\r\n"))

			for {
				conn.SetReadDeadline(time.Now().Add(2 * time.Second))
				line, err := reader.ReadString('\n')
				if err != nil {
					conn.Close()
					break
				}

				upperLine := strings.ToUpper(strings.TrimSpace(line))

				switch {
				case strings.HasPrefix(upperLine, "EHLO"):
					conn.Write([]byte("250-localhost\r\n"))
					conn.Write([]byte("250 AUTH XOAUTH2\r\n"))
				case strings.HasPrefix(upperLine, "AUTH XOAUTH2"):
					// Return a base64-encoded error message
					errorJSON := `{"status":"401","schemes":"Bearer","scope":"https://mail.google.com/"}`
					encodedError := base64.StdEncoding.EncodeToString([]byte(errorJSON))
					conn.Write([]byte(fmt.Sprintf("535 5.7.8 %s\r\n", encodedError)))
				case strings.HasPrefix(upperLine, "QUIT"):
					conn.Write([]byte("221 Bye\r\n"))
					conn.Close()
					return
				default:
					conn.Write([]byte("500 Command not recognized\r\n"))
				}
			}
		}
	}()

	defer func() {
		mu.Lock()
		closed = true
		mu.Unlock()
		listener.Close()
		wg.Wait()
	}()

	port := listener.Addr().(*net.TCPAddr).Port
	settings := &domain.SMTPSettings{
		Host:               "127.0.0.1",
		Port:               port,
		UseTLS:             false,
		AuthType:           "oauth2",
		OAuth2Provider:     "google",
		OAuth2ClientID:     "client-123",
		OAuth2ClientSecret: "secret-123",
		OAuth2RefreshToken: "refresh-token",
		// Username is no longer required for OAuth2
	}

	msg := []byte("From: sender@example.com\r\nTo: recipient@example.com\r\nSubject: Test\r\n\r\nTest body")

	mockTokenService := &mockOAuth2TokenService{
		token: "some-token",
	}

	err = sendRawEmailWithSettings(context.Background(), settings, "sender@example.com", []string{"recipient@example.com"}, msg, mockTokenService)
	require.Error(t, err)
	// The error should contain the decoded JSON message
	assert.Contains(t, err.Error(), "status")
	assert.Contains(t, err.Error(), "401")
}

func TestSMTPService_SetOAuth2Provider(t *testing.T) {
	log := &noopLogger{}
	service := NewSMTPService(log)

	mockProvider := &mockOAuth2TokenService{token: "test-token"}
	service.SetOAuth2Provider(mockProvider)

	assert.Equal(t, mockProvider, service.oauth2Provider)
}

func TestNewSMTPServiceWithOAuth2(t *testing.T) {
	log := &noopLogger{}
	mockProvider := &mockOAuth2TokenService{token: "test-token"}

	service := NewSMTPServiceWithOAuth2(log, mockProvider)

	require.NotNil(t, service)
	assert.Equal(t, log, service.logger)
	assert.Equal(t, mockProvider, service.oauth2Provider)
}

// TestDotStuffingIntegration tests that emails with URLs crossing line boundaries
// are properly handled by the SMTP sending logic using textproto.DotWriter.
// This verifies the fix for the URL corruption bug where dots after soft line
// breaks in quoted-printable encoded content were being stripped by SMTP servers.
func TestDotStuffingIntegration(t *testing.T) {
	// Create a mock server that captures the raw message data
	// The server starts serving automatically in newMockSMTPServer
	server := newMockSMTPServer(t, true)
	defer server.Close()

	// Wait for server to start
	time.Sleep(50 * time.Millisecond)

	host, portStr, _ := net.SplitHostPort(server.Addr())
	port := 0
	fmt.Sscanf(portStr, "%d", &port)

	// Create a message with content that would trigger the bug:
	// After quoted-printable encoding, a soft line break before ".com" results in
	// a line starting with ".com". Without proper dot-stuffing, SMTP servers
	// strip the leading dot, corrupting URLs.
	//
	// The test message simulates this by having a line that starts with a period.
	testMessage := []byte("Content-Type: text/html\r\n\r\n" +
		"Line one\r\n" +
		".com/path/to/image.png\r\n" + // This line starts with a dot
		"Line three\r\n")

	err := sendRawEmail(host, port, "user", "pass", false, "sender@test.com", []string{"recipient@test.com"}, testMessage)
	require.NoError(t, err)

	// Verify the message was received
	require.Len(t, server.messages, 1)
	receivedData := string(server.messages[0].data)

	// The SMTP server should have received the message with the dot doubled (dot-stuffed).
	// textproto.DotWriter automatically handles this per RFC 5321.
	// When the server receives "..com", it strips one dot to get ".com" back.
	// Our mock server stores the raw data as received (with dot-stuffing applied).
	assert.Contains(t, receivedData, "..com/path/to/image.png",
		"Expected dot-stuffed content (double dot) but got: %s", receivedData)
}

func TestSMTPService_SendEmail_PlainTextVersion(t *testing.T) {
	const text = "Hello Camille\n\nTrack your parcel (https://example.com/track)\n"
	const html = "<h1>Hello Camille</h1><img src=\"cid:logo.png\"><a href=\"https://example.com/track\">Track your parcel</a>"

	inline := domain.Attachment{Filename: "logo.png", Content: "iVBORw0KGgo=", ContentType: "image/png", Disposition: "inline"}
	regular := domain.Attachment{Filename: "invoice.pdf", Content: "JVBERi0xLjQ=", ContentType: "application/pdf", Disposition: "attachment"}

	tests := []struct {
		name        string
		text        string
		attachments []domain.Attachment
		wantShape   string
	}{
		{
			name:      "text and HTML are alternatives, HTML last",
			text:      text,
			wantShape: "multipart/alternative[text/plain,text/html]",
		},
		{
			name:        "inline image and attachment keep their places around the alternative",
			text:        text,
			attachments: []domain.Attachment{inline, regular},
			wantShape:   "multipart/mixed[multipart/related[multipart/alternative[text/plain,text/html],image/png],application/pdf]",
		},
		{
			name:      "no text keeps the HTML-only message",
			wantShape: "text/html",
		},
		{
			name:        "no text with attachments keeps the previous structure",
			attachments: []domain.Attachment{inline, regular},
			wantShape:   "multipart/mixed[multipart/related[text/html,image/png],application/pdf]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newMockSMTPServer(t, true)
			defer server.Close()

			service := NewSMTPService(&noopLogger{})
			request := domain.SendEmailProviderRequest{
				WorkspaceID:   "workspace-123",
				IntegrationID: "integration-123",
				MessageID:     "message-123",
				FromAddress:   "sender@example.com",
				FromName:      "Test Sender",
				To:            "recipient@example.com",
				Subject:       "Your order",
				Content:       html,
				TextContent:   tt.text,
				Provider: &domain.EmailProvider{
					Kind: domain.EmailProviderKindSMTP,
					SMTP: &domain.SMTPSettings{Host: "127.0.0.1", Port: server.Port()},
				},
				EmailOptions: domain.EmailOptions{Attachments: tt.attachments},
			}

			require.NoError(t, service.SendEmail(context.Background(), request))

			messages := server.GetMessages()
			require.Len(t, messages, 1)
			tree := parseMIMEMessage(t, messages[0].data)
			assert.Equal(t, tt.wantShape, tree.shape())

			htmlPart, ok := tree.find("text/html")
			require.True(t, ok)
			assert.Equal(t, html, strings.TrimRight(htmlPart.Body, "\n"))

			textPart, hasText := tree.find("text/plain")
			assert.Equal(t, tt.text != "", hasText)
			if hasText {
				assert.Equal(t, tt.text, textPart.Body)
				assert.Equal(t, "UTF-8", strings.ToUpper(textPart.Params["charset"]))
			}
		})
	}
}

func TestRefusalAfterATokenRefreshIsTheOneReported(t *testing.T) {
	server := newMockOAuth2SMTPServerWithRetry(t, "new-token", "sender@example.com")
	defer server.Close()
	server.retryReply = "432 4.3.2 Concurrent connections limit exceeded"
	settings := &domain.SMTPSettings{Host: "127.0.0.1", Port: server.Port(), AuthType: "oauth2", OAuth2Provider: "microsoft", OAuth2TenantID: "tenant", OAuth2ClientID: "client", OAuth2ClientSecret: "secret"}
	err := sendRawEmailWithSettings(context.Background(), settings, "sender@example.com", []string{"recipient@example.com"}, []byte("Subject: Test\r\n\r\nTest"),
		&mockOAuth2TokenService{token: "expired", tokensOnRetry: []string{"new-token"}})
	var attempt *domain.SendAttemptError
	require.ErrorAs(t, err, &attempt)
	assert.Equal(t, domain.RefusalTargetRate, attempt.Target)
	assert.ErrorContains(t, err, "432")
	assert.Equal(t, 2, server.GetAuthAttempts())
}
