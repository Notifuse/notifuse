package service

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

const closeConnection = "close"

// scriptedSMTPServer answers each step of an exchange with the reply of its script, or with a
// success when the script says nothing of the step. A reply can have several lines. The steps
// are greeting, EHLO, AUTH, "MAIL FROM", "RCPT TO", DATA, message (the final reply) and QUIT.
type scriptedSMTPServer struct {
	port int

	mu       sync.Mutex
	commands []string
	message  string
}

func newScriptedSMTPServer(t *testing.T, script map[string]string) *scriptedSMTPServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	s := &scriptedSMTPServer{port: listener.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go s.handle(conn, script)
		}
	}()
	return s
}

func (s *scriptedSMTPServer) handle(conn net.Conn, script map[string]string) {
	defer func() { _ = conn.Close() }()
	reply := func(step, success string) bool {
		text, ok := script[step]
		if !ok {
			text = success
		}
		if text == closeConnection {
			return false
		}
		_, err := conn.Write([]byte(text))
		return err == nil && strings.HasSuffix(text, "\r\n")
	}
	if !reply("greeting", "220 ready\r\n") {
		return
	}
	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		s.mu.Lock()
		s.commands = append(s.commands, line)
		s.mu.Unlock()
		switch {
		case strings.HasPrefix(line, "EHLO"):
			if !reply("EHLO", "250-relay\r\n250 AUTH PLAIN\r\n") {
				return
			}
		case strings.HasPrefix(line, "AUTH"):
			if !reply("AUTH", "235 ok\r\n") {
				return
			}
		case strings.HasPrefix(line, "MAIL FROM"):
			if !reply("MAIL FROM", "250 ok\r\n") {
				return
			}
		case strings.HasPrefix(line, "RCPT TO"):
			if !reply("RCPT TO", "250 ok\r\n") {
				return
			}
		case line == "DATA":
			if !reply("DATA", "354 go ahead\r\n") {
				return
			}
			if text, ok := script["DATA"]; ok && !strings.Contains(text, "354") {
				continue
			}
			var message strings.Builder
			for {
				part, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if part == ".\r\n" {
					break
				}
				message.WriteString(part)
			}
			s.mu.Lock()
			s.message = message.String()
			s.mu.Unlock()
			if !reply("message", "250 queued\r\n") {
				return
			}
		case line == "QUIT":
			reply("QUIT", "221 bye\r\n")
			return
		}
	}
}

func (s *scriptedSMTPServer) recipients() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []string
	for _, command := range s.commands {
		if address, ok := strings.CutPrefix(command, "RCPT TO:"); ok {
			found = append(found, strings.Trim(address, "<>"))
		}
	}
	return found
}

func (s *scriptedSMTPServer) received() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.message
}

func scriptedRequest(s *scriptedSMTPServer) domain.SendEmailProviderRequest {
	return domain.SendEmailProviderRequest{
		WorkspaceID: "ws", IntegrationID: "int", MessageID: "msg", FromAddress: "from@example.com", FromName: "From", To: "to@example.com",
		Subject: "Hello", Content: "<p>Hello</p>", TextContent: "Hello",
		Provider: &domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, SMTP: &domain.SMTPSettings{
			Host: "127.0.0.1", Port: s.port, Username: "user", Password: "pass",
		}},
	}
}

func TestSMTPAttemptPhaseAndTarget(t *testing.T) {
	const (
		refused  = domain.AttemptPhaseRefused
		noAnswer = domain.AttemptPhaseNoAnswer
		unknown  = domain.AttemptPhaseUnknown

		provider  = domain.RefusalTargetProvider
		account   = domain.RefusalTargetAccount
		recipient = domain.RefusalTargetRecipient
		content   = domain.RefusalTargetContent
		local     = domain.RefusalTargetLocal
		rate      = domain.RefusalTargetRate
		quota     = domain.RefusalTargetDailyQuota
	)
	cases := []struct {
		step, reply string
		phase       domain.AttemptPhase
		target      domain.RefusalTarget
		text        string
	}{
		{"greeting", "554 no service", refused, provider, "unexpected greeting code: 554: no service"},
		{"greeting", "421 4.7.0 Error: too many connections from 192.0.2.1", refused, rate, "unexpected greeting code: 421: 4.7.0 Error: too many connections"},
		{"greeting", "421 4.3.2 service not available", refused, provider, "unexpected greeting code: 421"},
		{"greeting", "554 too many connections", refused, provider, "unexpected greeting code: 554"},
		{"EHLO", "421 too many concurrent SMTP connections", refused, rate, "EHLO rejected with code 421"},
		{"AUTH", "432 4.3.2 Concurrent connections limit exceeded", refused, rate, "authentication failed with code: 432"},
		{"AUTH", "535 too many connections", refused, account, "authentication failed with code: 535"},
		{"MAIL FROM", "432 4.3.2 STOREDRV.ClientSubmit; sender thread limit exceeded", refused, rate, "MAIL FROM rejected with code 432"},
		{"RCPT TO", "450 4.4.0 the next server has too many connections", refused, local, "RCPT TO rejected for to@example.com with code 450"},
		{"RCPT TO", "421 4.7.0 Error: too many connections from 192.0.2.1", refused, rate, "RCPT TO rejected for to@example.com with code 421"},
		{"MAIL FROM", "451 4.7.0 Daily connection limit exceeded", refused, domain.RefusalTargetDailyQuota, "MAIL FROM rejected with code 451"},
		{"message", "421 4.3.2 Connection rate limit exceeded", refused, rate, "message rejected with code 421"},
		{"greeting", closeConnection, refused, provider, "failed to read greeting"},
		{"EHLO", "502 what", refused, provider, "EHLO rejected with code 502: what"},
		{"EHLO", closeConnection, refused, provider, "EHLO failed"},
		{"EHLO", "250 AUTH CRAM-MD5", refused, account, "no supported AUTH mechanism"},
		{"AUTH", "535 5.7.8 bad credentials", refused, account, "authentication failed with code: 535"},
		{"AUTH", "334 more", refused, account, "authentication failed with code: 334"},
		{"AUTH", "454 4.7.0 temporary failure", refused, provider, "authentication failed with code: 454"},
		{"AUTH", "421 closing", refused, provider, "authentication failed with code: 421"},
		{"AUTH", closeConnection, refused, provider, "AUTH failed"},
		{"MAIL FROM", "553 5.7.1 not your address", refused, account, "MAIL FROM rejected with code 553: 5.7.1 not your address"},
		{"MAIL FROM", "451 later", refused, provider, "MAIL FROM rejected with code 451: later"},
		{"MAIL FROM", "421 too many messages", refused, provider, "MAIL FROM rejected with code 421"},
		{"MAIL FROM", "450 4.7.1 too much mail from 192.0.2.1", refused, rate, "MAIL FROM rejected with code 450"},
		{"MAIL FROM", "454 Throttling failure: Daily message quota exceeded.", refused, quota, "MAIL FROM rejected with code 454"},
		{"MAIL FROM", closeConnection, refused, provider, "MAIL FROM failed"},
		{"RCPT TO", "550 5.1.1 user unknown", refused, recipient, "RCPT TO rejected for to@example.com with code 550: 5.1.1 user unknown"},
		{"RCPT TO", "550 5.1.8 bad sender", refused, account, "RCPT TO rejected for to@example.com with code 550"},
		{"RCPT TO", "550 5.1.7 bad sender syntax", refused, account, "RCPT TO rejected for to@example.com with code 550"},
		{"RCPT TO", "450 4.7.1 greylisted, try again", refused, local, "RCPT TO rejected for to@example.com with code 450"},
		{"RCPT TO", "450 <daily@ratelimit.example.com> greylisted", refused, local, "RCPT TO rejected for to@example.com with code 450"},
		{"RCPT TO", "452 4.2.2 mailbox over quota", refused, local, "RCPT TO rejected for to@example.com with code 452"},
		{"RCPT TO", "452 user is over quota", refused, local, "RCPT TO rejected for to@example.com with code 452"},
		{"RCPT TO", "450 4.2.1 receiving mail at a rate that prevents additional messages, rate limit", refused, local, "RCPT TO rejected for to@example.com with code 450"},
		{"RCPT TO", "451 rate limit exceeded", refused, rate, "RCPT TO rejected for to@example.com with code 451"},
		{"RCPT TO", "451 hourly sending quota exceeded", refused, quota, "RCPT TO rejected for to@example.com with code 451"},
		{"RCPT TO", "421 closing", refused, provider, "RCPT TO rejected for to@example.com with code 421"},
		{"RCPT TO", closeConnection, refused, provider, "RCPT TO failed for to@example.com"},
		{"DATA", "554 no valid recipients", refused, content, "DATA rejected with code 554"},
		{"DATA", "451 later", refused, provider, "DATA rejected with code 451"},
		{"DATA", closeConnection, refused, provider, "DATA command failed"},
		{"message", closeConnection, noAnswer, "", "failed to read DATA response"},
		{"message", "2", noAnswer, "", "failed to read DATA response"},
		{"message", "452 later", refused, provider, "message rejected with code 452: later"},
		{"message", "421 closing", refused, provider, "message rejected with code 421"},
		{"message", "454 Throttling failure: Maximum sending rate exceeded.", refused, rate, "message rejected with code 454"},
		{"message", "550 5.7.1 looks like spam", refused, content, "message rejected with code 550: 5.7.1 looks like spam"},
		{"message", "550 5.7.26 this mail is unauthenticated", refused, account, "message rejected with code 550: 5.7.26 this mail is unauthenticated"},
		{"message", "550 5.7.20 no passing DKIM signature", refused, account, "message rejected with code 550"},
		{"message", "550 5.7.27 sender address has null MX", refused, account, "message rejected with code 550"},
		{"message", "550 5.1.8 bad sender", refused, account, "message rejected with code 550"},
		{"message", "550 5.1.7 bad sender syntax", refused, account, "message rejected with code 550"},
		{"message", "550 5.7.28 too much mail", refused, content, "message rejected with code 550"},
		{"message", "550 5.7.2 not allowed", refused, content, "message rejected with code 550"},
		{"message", "451 5.7.26 later", refused, provider, "message rejected with code 451"},
		{"message", "554 Message rejected: Email address is not verified. The following identities failed the check in region EU-WEST-1: From <FROM@Example.com>", refused, account,
			"message rejected with code 554: Message rejected: Email address is not verified."},
		{"message", "554 Message rejected: Email address is not verified. The following identities failed the check in region EU-WEST-1: to@example.com", refused, content,
			"message rejected with code 554: Message rejected: Email address is not verified."},
		{"message", "554 Message rejected: Email address is not verified. The following identities failed the check in region EU-WEST-1: not-from@example.com", refused, content,
			"message rejected with code 554"},
		{"message", "354 what", unknown, "", "message rejected with code 354"},
	}
	run := func(t *testing.T, step, reply string) *domain.SendAttemptError {
		t.Helper()
		server := newScriptedSMTPServer(t, map[string]string{step: reply})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(ctx, scriptedRequest(server))
		require.Error(t, err)
		return domain.ClassifySendError(err)
	}
	for _, tc := range cases {
		t.Run(tc.step+" "+tc.reply, func(t *testing.T) {
			reply := tc.reply
			if reply != closeConnection {
				reply += "\r\n"
			}
			if tc.reply == "2" { // the connection ends in the middle of the reply
				reply = "2"
			}
			got := run(t, tc.step, reply)
			assert.Equal(t, tc.phase, got.Phase)
			assert.Equal(t, tc.target, got.Target)
			assert.Contains(t, got.Error(), tc.text)
			assert.Equal(t, tc.target == recipient, got.AddressUnknown)
			if tc.target == recipient {
				assert.Equal(t, "to@example.com", got.Recipient)
				assert.Equal(t, "5.1.1", got.EnhancedCode)
			}

			// The same reply on two lines says the same thing.
			if len(tc.reply) > 4 && tc.reply != closeConnection {
				code, text := tc.reply[:3], tc.reply[4:]
				again := run(t, tc.step, fmt.Sprintf("%s-%s\r\n%s end\r\n", code, text, code))
				assert.Equal(t, tc.phase, again.Phase)
				assert.Equal(t, tc.target, again.Target)
			}
		})
	}
}

func TestSMTPRefusalOfAnUnknownAddress(t *testing.T) {
	for reply, unknown := range map[string]bool{
		"550 5.1.1 user unknown": true,
		"550 5.4.1 Recipient address rejected: Access denied. AS(201806281)": true,
		"550 5.4.1 no answer from host":                                      false,
		"550 5.7.1 Recipient address rejected: blocked by policy":            false,
		"550 user unknown":                     false,
		"450 5.1.1 later":                      false,
		"550 5.1.8 to@example.com: bad sender": false,
	} {
		server := newScriptedSMTPServer(t, map[string]string{"RCPT TO": reply + "\r\n"})
		err := NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(context.Background(), scriptedRequest(server))
		got := domain.ClassifySendError(err)
		assert.Equal(t, unknown, got.AddressUnknown, reply)
		assert.Equal(t, "to@example.com", got.Recipient, reply)
	}
	// The same words about the message say nothing of the address.
	for _, step := range []string{"MAIL FROM", "DATA", "message"} {
		server := newScriptedSMTPServer(t, map[string]string{step: "550 5.1.1 user unknown\r\n"})
		err := NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(context.Background(), scriptedRequest(server))
		require.Error(t, err)
		assert.False(t, domain.ClassifySendError(err).AddressUnknown, step)
	}
}

func TestSMTPRefusalNamingASenderWhoseDomainWasConverted(t *testing.T) {
	server := newScriptedSMTPServer(t, map[string]string{
		"message": "554 Message rejected: Email address is not verified. The following identities failed the check in region EU-WEST-1: From@XN--BCHER-KVA.example\r\n",
	})
	request := scriptedRequest(server)
	request.FromAddress = "from@b\u00fccher.example"
	got := domain.ClassifySendError(NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(context.Background(), request))
	assert.Equal(t, domain.AttemptPhaseRefused, got.Phase)
	assert.Equal(t, domain.RefusalTargetAccount, got.Target)
	assert.Equal(t, 554, got.Code)
}

func TestSMTPAttemptAcceptsWhateverFollowsTheFinalReply(t *testing.T) {
	for _, quit := range []string{closeConnection, "500 what\r\n"} {
		server := newScriptedSMTPServer(t, map[string]string{"QUIT": quit})
		require.NoError(t, NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(context.Background(), scriptedRequest(server)))
	}
}

// Requirements: SEND-177.
func TestSMTPRepliesOnSeveralLinesDoNotShiftTheNextOnes(t *testing.T) {
	server := newScriptedSMTPServer(t, map[string]string{
		"MAIL FROM": "250-sender\r\n250 ok\r\n",
		"RCPT TO":   "250-recipient\r\n250-still\r\n250 ok\r\n",
		"DATA":      "354-go\r\n354 ahead\r\n",
		"message":   "250-queued\r\n250 ok\r\n",
	})
	require.NoError(t, NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(context.Background(), scriptedRequest(server)))
	assert.Contains(t, server.received(), "Hello")
}

func TestSMTPReplyCanBeACodeAlone(t *testing.T) {
	server := newScriptedSMTPServer(t, map[string]string{"MAIL FROM": "250\r\n", "RCPT TO": "250\r\n", "message": "250\r\n"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(ctx, scriptedRequest(server)))
}

func TestSMTPAttemptEndedByItsContext(t *testing.T) {
	// The server stays silent: the exchange ends with the deadline, before or after the message.
	silent := func(t *testing.T, step string) *domain.SendAttemptError {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			reader := bufio.NewReader(conn)
			_, _ = conn.Write([]byte("220 ready\r\n"))
			inMessage := false
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				switch {
				case inMessage:
				case step != "" && strings.HasPrefix(line, step):
				case strings.HasPrefix(line, "EHLO"):
					_, _ = conn.Write([]byte("250 AUTH PLAIN\r\n"))
				case strings.HasPrefix(line, "AUTH"):
					_, _ = conn.Write([]byte("235 ok\r\n"))
				case strings.HasPrefix(line, "DATA"):
					inMessage = true
					_, _ = conn.Write([]byte("354 go\r\n"))
				default:
					_, _ = conn.Write([]byte("250 ok\r\n"))
				}
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		request := scriptedRequest(&scriptedSMTPServer{port: listener.Addr().(*net.TCPAddr).Port})
		sendErr := NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(ctx, request)
		require.ErrorIs(t, sendErr, context.DeadlineExceeded)
		return domain.ClassifySendError(sendErr)
	}
	before := silent(t, "RCPT TO")
	assert.Equal(t, domain.AttemptPhaseRefused, before.Phase)
	assert.Equal(t, domain.RefusalTargetProvider, before.Target)
	assert.Equal(t, domain.AttemptPhaseNoAnswer, silent(t, "").Phase)
}

func TestSMTPAttemptRefusedBeforeTheConnection(t *testing.T) {
	server := newScriptedSMTPServer(t, nil)
	for name, edit := range map[string]func(*domain.SendEmailProviderRequest){
		"recipient": func(r *domain.SendEmailProviderRequest) { r.To = "not an address" },
		"copy":      func(r *domain.SendEmailProviderRequest) { r.EmailOptions.CC = []string{"not an address"} },
		"attachment": func(r *domain.SendEmailProviderRequest) {
			r.EmailOptions.Attachments = []domain.Attachment{{Filename: "a", Content: "%%%"}}
		},
		"settings":  func(r *domain.SendEmailProviderRequest) { r.Provider = &domain.EmailProvider{} },
		"signature": func(r *domain.SendEmailProviderRequest) { r.DKIM = &domain.DKIMSigningKey{Domain: "other.example.com"} },
	} {
		t.Run(name, func(t *testing.T) {
			request := scriptedRequest(server)
			edit(&request)
			got := domain.ClassifySendError(NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(context.Background(), request))
			assert.Equal(t, domain.AttemptPhaseRefused, got.Phase)
			assert.Equal(t, domain.RefusalTargetContent, got.Target)
		})
	}
	request := scriptedRequest(server)
	request.Provider.SMTP.Port = 1
	got := domain.ClassifySendError(NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(context.Background(), request))
	assert.Equal(t, domain.AttemptPhaseRefused, got.Phase)
	assert.Equal(t, domain.RefusalTargetProvider, got.Target)
	assert.Empty(t, server.recipients())
}

func TestSMTPAttemptOAuth2TokenTarget(t *testing.T) {
	for status, want := range map[int]domain.RefusalTarget{
		http.StatusBadRequest:         domain.RefusalTargetAccount,
		http.StatusUnauthorized:       domain.RefusalTargetAccount,
		http.StatusForbidden:          domain.RefusalTargetAccount,
		http.StatusTooManyRequests:    domain.RefusalTargetProvider,
		http.StatusServiceUnavailable: domain.RefusalTargetProvider,
	} {
		identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		tokens := NewOAuth2TokenService(logger.NewLoggerWithLevel("disabled"))
		tokens.googleTokenURL = identity.URL
		request := scriptedRequest(newScriptedSMTPServer(t, nil))
		request.Provider.SMTP.AuthType = "oauth2"
		request.Provider.SMTP.OAuth2Provider = "google"
		got := domain.ClassifySendError(NewSMTPServiceWithOAuth2(logger.NewLoggerWithLevel("disabled"), tokens).SendEmail(context.Background(), request))
		identity.Close()
		assert.Equal(t, want, got.Target, status)
		assert.Equal(t, domain.AttemptPhaseRefused, got.Phase, status)
		assert.Contains(t, got.Error(), fmt.Sprintf("OAuth2 token request failed with status %d", status))
	}
}

// Requirements: SEND-172.
func TestSMTPMessageID(t *testing.T) {
	for given, want := range map[string]string{"": "Message-ID: <", "abc@example.com": "Message-ID: <abc@example.com>", "<abc@example.com>": "Message-ID: <abc@example.com>"} {
		server := newScriptedSMTPServer(t, nil)
		request := scriptedRequest(server)
		request.SMTPMessageID = given
		require.NoError(t, NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(context.Background(), request))
		received := strings.ReplaceAll(server.received(), "\r\n ", " ") // a long name of the machine folds the header
		received = strings.ReplaceAll(received, ":  ", ": ")
		assert.Contains(t, received, want)
		assert.Equal(t, 1, strings.Count(received, "Message-ID: <")-strings.Count(received, "X-Message-ID: <"))
	}
}

func TestSMTPDeliversToTheEnvelopeOnly(t *testing.T) {
	cases := []struct {
		name     string
		cc, bcc  []string
		wantTo   string
		wantCc   string
		envelope []string
	}{
		{"a visible copy is left", []string{"cc@example.com"}, nil, "", "Cc: <cc@example.com>", []string{"cc@example.com"}},
		{"only a hidden copy is left", nil, []string{"bcc@example.com"}, "To: undisclosed-recipients:;", "", []string{"bcc@example.com"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newScriptedSMTPServer(t, nil)
			request := scriptedRequest(server)
			request.To = ""
			request.EmailOptions.CC, request.EmailOptions.BCC = tc.cc, tc.bcc
			request.EnvelopeRecipients = tc.envelope
			require.NoError(t, NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(context.Background(), request))
			assert.Equal(t, tc.envelope, server.recipients())
			headers, _, _ := strings.Cut(server.received(), "\r\n\r\n")
			assert.NotContains(t, headers, "bcc@example.com")
			if tc.wantTo == "" {
				assert.NotContains(t, headers, "\r\nTo:")
			} else {
				assert.Contains(t, headers, tc.wantTo)
			}
			assert.Contains(t, headers, tc.wantCc)
		})
	}
	t.Run("without them an empty recipient is refused", func(t *testing.T) {
		request := scriptedRequest(newScriptedSMTPServer(t, nil))
		request.To = ""
		require.ErrorContains(t, NewSMTPService(logger.NewLoggerWithLevel("disabled")).SendEmail(context.Background(), request), "to address is required")
	})
}
