package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/emailerror"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// emailAPI is one of the providers reached over HTTP, and what it answers to an email it takes.
type emailAPI struct {
	kind     domain.EmailProviderKind
	provider *domain.EmailProvider
	service  func(domain.HTTPClient) domain.EmailProviderService
	status   int
	body     string
	// callText starts the text of a call without an answer.
	callText string
	// refusedText is the text of an answer with a status of failure.
	refusedText func(status int, body string) string
}

func plainRefusedText(status int, _ string) string {
	return fmt.Sprintf("API returned non-OK status code %d", status)
}

func silentLogger() logger.Logger { return logger.NewLoggerWithLevel("disabled") }

const (
	sparkPostAccepted = `{"results":{"total_rejected_recipients":0,"total_accepted_recipients":1,"id":"11668787484950529"}}`
	mailjetAccepted   = `{"Messages":[{"Status":"success","To":[{"Email":"to@example.net","MessageID":"1"}]}]}`
)

var (
	sparkPostAPI = emailAPI{
		kind:     domain.EmailProviderKindSparkPost,
		provider: &domain.EmailProvider{Kind: domain.EmailProviderKindSparkPost, SparkPost: &domain.SparkPostSettings{APIKey: "secret-key"}},
		service: func(c domain.HTTPClient) domain.EmailProviderService {
			return NewSparkPostService(c, nil, silentLogger())
		},
		status: http.StatusOK, body: sparkPostAccepted, callText: "failed to execute request: ", refusedText: plainRefusedText,
	}
	postmarkAPI = emailAPI{
		kind:     domain.EmailProviderKindPostmark,
		provider: &domain.EmailProvider{Kind: domain.EmailProviderKindPostmark, Postmark: &domain.PostmarkSettings{ServerToken: "secret-key"}},
		service: func(c domain.HTTPClient) domain.EmailProviderService {
			return NewPostmarkService(c, nil, silentLogger())
		},
		status: http.StatusOK, body: `{"To":"to@example.net","ErrorCode":0,"Message":"OK"}`, callText: "failed to send request to Postmark API: ",
		refusedText: func(status int, body string) string { return fmt.Sprintf("postmark API error (%d): %s", status, body) },
	}
	mailgunAPI = emailAPI{
		kind:     domain.EmailProviderKindMailgun,
		provider: &domain.EmailProvider{Kind: domain.EmailProviderKindMailgun, Mailgun: &domain.MailgunSettings{APIKey: "secret-key", Domain: "mg.example.com"}},
		service: func(c domain.HTTPClient) domain.EmailProviderService {
			return NewMailgunService(c, nil, silentLogger(), "")
		},
		status: http.StatusOK, body: `{"id":"<1@mg.example.com>","message":"Queued. Thank you."}`, callText: "failed to execute request: ", refusedText: plainRefusedText,
	}
	mailjetAPI = emailAPI{
		kind:     domain.EmailProviderKindMailjet,
		provider: &domain.EmailProvider{Kind: domain.EmailProviderKindMailjet, Mailjet: &domain.MailjetSettings{APIKey: "public", SecretKey: "secret-key"}},
		service: func(c domain.HTTPClient) domain.EmailProviderService {
			return NewMailjetService(c, nil, silentLogger())
		},
		status: http.StatusOK, body: mailjetAccepted, callText: "failed to execute request: ", refusedText: plainRefusedText,
	}
	sendGridAPI = emailAPI{
		kind:     domain.EmailProviderKindSendGrid,
		provider: &domain.EmailProvider{Kind: domain.EmailProviderKindSendGrid, SendGrid: &domain.SendGridSettings{APIKey: "secret-key"}},
		service: func(c domain.HTTPClient) domain.EmailProviderService {
			return NewSendGridService(c, nil, silentLogger())
		},
		status: http.StatusAccepted, callText: "failed to execute request: ", refusedText: plainRefusedText,
	}
	emailAPIs = []emailAPI{sparkPostAPI, postmarkAPI, mailgunAPI, mailjetAPI, sendGridAPI}
)

func (api emailAPI) request(exact bool) domain.SendEmailProviderRequest {
	return domain.SendEmailProviderRequest{
		WorkspaceID: "ws", IntegrationID: "int", MessageID: "msg", FromAddress: "from@example.com", FromName: "From", To: "to@example.net",
		Subject: "Hello", Content: "<p>Hello</p>", TextContent: "Hello", Provider: api.provider, ExactOutcome: exact,
	}
}

// toServer sends every request to a local server, whatever its address.
type toServer struct {
	base   http.RoundTripper
	server *url.URL
}

func (t toServer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = t.server.Scheme, t.server.Host
	return t.base.RoundTrip(req)
}

func clientTo(t *testing.T, address string, base *http.Transport) *http.Client {
	t.Helper()
	server, err := url.Parse(address)
	require.NoError(t, err)
	if base == nil {
		base = &http.Transport{}
	}
	t.Cleanup(base.CloseIdleConnections)
	return &http.Client{Transport: toServer{base: base, server: server}, Timeout: 10 * time.Second}
}

func serveEmailAPI(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return clientTo(t, server.URL, nil)
}

// assertClassifiedAs checks that the previous engine, which reads the text of the errors, comes
// to the same verdict as with the error it got before, whose text is given.
func assertClassifiedAs(t *testing.T, before, err error, kind domain.EmailProviderKind) {
	t.Helper()
	classifier := emailerror.NewClassifier()
	want, got := classifier.Classify(before, kind), classifier.Classify(err, kind)
	want.Original, got.Original = nil, nil
	assert.Equal(t, want, got)
}

// answerCase is an answer of a provider and how it is read.
type answerCase struct {
	name      string
	status    int
	body      string
	header    map[string]string
	copies    []string
	phase     domain.AttemptPhase
	target    domain.RefusalTarget
	code      int // the status when it is 0
	recipient string
	delay     time.Duration
	// text is the text of the error under a status of success, where the previous engine sees
	// an acceptance.
	text string
}

func (api emailAPI) testAnswers(t *testing.T, cases []answerCase) {
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := serveEmailAPI(t, func(w http.ResponseWriter, _ *http.Request) {
				for name, value := range tc.header {
					w.Header().Set(name, value)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			send := func(exact bool) error {
				request := api.request(exact)
				request.EmailOptions.CC = tc.copies
				return api.service(client).SendEmail(context.Background(), request)
			}

			previous := send(false)
			if tc.status < 300 {
				require.NoError(t, previous)
			} else {
				text := api.refusedText(tc.status, tc.body)
				require.EqualError(t, previous, text)
				assertClassifiedAs(t, errors.New(text), previous, api.kind)
			}

			err := send(true)
			if tc.phase == domain.AttemptPhaseAccepted {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			var got *domain.SendAttemptError
			require.ErrorAs(t, err, &got)
			assert.Equal(t, tc.phase, got.Phase)
			assert.Equal(t, tc.target, got.Target)
			assert.Equal(t, tc.recipient, got.Recipient)
			if tc.code == 0 {
				tc.code = tc.status
			}
			assert.Equal(t, tc.code, got.Code)
			if tc.delay == 0 {
				assert.Zero(t, got.RetryAfter)
			} else {
				assert.InDelta(t, tc.delay.Seconds(), got.RetryAfter.Seconds(), 5)
			}
			if tc.text == "" {
				tc.text = api.refusedText(tc.status, tc.body)
			}
			assert.EqualError(t, err, tc.text)
			assert.NotContains(t, err.Error(), "secret-key")
		})
	}
}

func inSeconds(d time.Duration) string { return strconv.FormatInt(time.Now().Add(d).Unix(), 10) }
func inMillis(d time.Duration) string  { return strconv.FormatInt(time.Now().Add(d).UnixMilli(), 10) }

func forEachEmailAPI(t *testing.T, run func(t *testing.T, api emailAPI)) {
	for _, api := range emailAPIs {
		t.Run(string(api.kind), func(t *testing.T) { run(t, api) })
	}
}

func TestHTTPAttemptAccepted(t *testing.T) {
	forEachEmailAPI(t, func(t *testing.T, api emailAPI) {
		var calls atomic.Int32
		client := serveEmailAPI(t, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(api.status)
			_, _ = io.WriteString(w, api.body)
		})
		for _, exact := range []bool{false, true} {
			require.NoError(t, api.service(client).SendEmail(context.Background(), api.request(exact)))
		}
		assert.EqualValues(t, 2, calls.Load())
	})
}

func TestHTTPAttemptStatusesWithoutAnExplanation(t *testing.T) {
	forEachEmailAPI(t, func(t *testing.T, api emailAPI) {
		refused, lost := domain.AttemptPhaseRefused, domain.AttemptPhaseNoAnswer
		var cases []answerCase
		for status, want := range map[int]struct {
			phase  domain.AttemptPhase
			target domain.RefusalTarget
		}{
			400: {refused, domain.RefusalTargetContent}, 413: {refused, domain.RefusalTargetContent},
			415: {refused, domain.RefusalTargetContent}, 422: {refused, domain.RefusalTargetContent},
			401: {refused, domain.RefusalTargetAccount}, 403: {refused, domain.RefusalTargetAccount},
			402: {refused, domain.RefusalTargetUnknown}, 404: {refused, domain.RefusalTargetUnknown}, 409: {refused, domain.RefusalTargetUnknown},
			429: {refused, domain.RefusalTargetRate},
			408: {lost, ""}, 500: {lost, ""}, 502: {lost, ""}, 503: {lost, ""}, 504: {lost, ""},
		} {
			for name, body := range map[string]string{"empty": "", "a page": "<html>no</html>", "an object": "{}"} {
				cases = append(cases, answerCase{
					name: fmt.Sprintf("%d with %s", status, name), status: status, body: body, phase: want.phase, target: want.target,
					header: map[string]string{"Retry-After": "90"}, delay: 90 * time.Second,
				})
			}
		}
		api.testAnswers(t, cases)
	})
}

func TestHTTPAttemptWithAnUnexpectedStatus(t *testing.T) {
	forEachEmailAPI(t, func(t *testing.T, api emailAPI) {
		client := serveEmailAPI(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		err := api.service(client).SendEmail(context.Background(), api.request(true))
		require.Error(t, err)
		assert.Equal(t, domain.AttemptPhaseUnknown, domain.ClassifySendError(err).Phase)
	})
}

// hangUp closes the connection of a request, after having written text.
func hangUp(t *testing.T, w http.ResponseWriter, text string) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if !assert.NoError(t, err) {
		return
	}
	_, _ = io.WriteString(conn, text)
	_ = conn.Close()
}

func TestHTTPAttemptCutBeforeTheAnswer(t *testing.T) {
	forEachEmailAPI(t, func(t *testing.T, api emailAPI) {
		client := serveEmailAPI(t, func(w http.ResponseWriter, _ *http.Request) { hangUp(t, w, "") })
		for _, exact := range []bool{false, true} {
			err := api.service(client).SendEmail(context.Background(), api.request(exact))
			got := domain.ClassifySendError(err)
			require.Error(t, err)
			assert.Equal(t, domain.AttemptPhaseNoAnswer, got.Phase)
			assert.Zero(t, got.Code)
			assert.True(t, strings.HasPrefix(err.Error(), api.callText), err.Error())
			assertClassifiedAs(t, got.Err, err, api.kind)
		}
	})
}

func TestHTTPAttemptCutInTheMiddleOfAnAcceptance(t *testing.T) {
	forEachEmailAPI(t, func(t *testing.T, api emailAPI) {
		half := api.body[:len(api.body)/2]
		client := serveEmailAPI(t, func(w http.ResponseWriter, _ *http.Request) {
			hangUp(t, w, fmt.Sprintf("HTTP/1.1 %d OK\r\nContent-Length: %d\r\n\r\n%s", api.status, len(api.body)+1, half))
		})
		previous := api.service(client).SendEmail(context.Background(), api.request(false))
		if api.kind == domain.EmailProviderKindPostmark {
			require.EqualError(t, previous, "failed to read Postmark API response: unexpected EOF")
		} else {
			require.NoError(t, previous)
		}
		err := api.service(client).SendEmail(context.Background(), api.request(true))
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.Equal(t, domain.AttemptPhaseNoAnswer, domain.ClassifySendError(err).Phase)
	})
}

func TestHTTPAttemptWithAnUnreadableAcceptance(t *testing.T) {
	for _, api := range []emailAPI{sparkPostAPI, postmarkAPI, mailgunAPI, mailjetAPI} {
		for _, body := range []string{"", "<html>welcome</html>", "null", "[]", api.body[:len(api.body)/2]} {
			t.Run(string(api.kind)+" "+body, func(t *testing.T) {
				api.testAnswers(t, []answerCase{{
					name: "answer", status: http.StatusOK, body: body, phase: domain.AttemptPhaseNoAnswer,
					text: "API returned an unreadable response with status code 200",
				}})
			})
		}
	}
}

func TestHTTPAttemptRefusedByAnAnswerCutShort(t *testing.T) {
	forEachEmailAPI(t, func(t *testing.T, api emailAPI) {
		for status, target := range map[int]domain.RefusalTarget{400: domain.RefusalTargetUnknown, 401: domain.RefusalTargetAccount} {
			client := serveEmailAPI(t, func(w http.ResponseWriter, _ *http.Request) {
				hangUp(t, w, fmt.Sprintf("HTTP/1.1 %d No\r\nContent-Length: 100\r\n\r\n{\"err", status))
			})
			err := api.service(client).SendEmail(context.Background(), api.request(true))
			got := domain.ClassifySendError(err)
			require.Error(t, err)
			assert.Equal(t, domain.AttemptPhaseRefused, got.Phase)
			assert.Equal(t, target, got.Target)
		}
	})
}

func TestHTTPAttemptWaitsForASlowAnswer(t *testing.T) {
	forEachEmailAPI(t, func(t *testing.T, api emailAPI) {
		client := serveEmailAPI(t, func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(300 * time.Millisecond)
			w.WriteHeader(api.status)
			_, _ = io.WriteString(w, api.body)
		})
		client.Timeout = 50 * time.Millisecond

		previous := api.service(client).SendEmail(context.Background(), api.request(false))
		require.ErrorIs(t, previous, context.DeadlineExceeded)
		assert.Equal(t, emailerror.ErrorTypeProvider, emailerror.NewClassifier().Classify(previous, api.kind).Type)

		require.NoError(t, api.service(client).SendEmail(context.Background(), api.request(true)))
		assert.Equal(t, 50*time.Millisecond, client.Timeout, "the shared client keeps its limit")

		// The context still bounds the call.
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err := api.service(client).SendEmail(ctx, api.request(true))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, domain.AttemptPhaseNoAnswer, domain.ClassifySendError(err).Phase)
	})
}

func TestHTTPAttemptThatNeverLeft(t *testing.T) {
	forEachEmailAPI(t, func(t *testing.T, api emailAPI) {
		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()
		for _, exact := range []bool{false, true} {
			err := api.service(clientTo(t, closed.URL, nil)).SendEmail(context.Background(), api.request(exact))
			got := domain.ClassifySendError(err)
			require.Error(t, err)
			assert.Equal(t, domain.AttemptPhaseRefused, got.Phase)
			assert.Equal(t, domain.RefusalTargetProvider, got.Target)
			assert.True(t, strings.HasPrefix(err.Error(), api.callText), err.Error())
			assertClassifiedAs(t, got.Err, err, api.kind)
		}

		// A connection that never opens lasts until the deadline: the provider is at fault.
		waits := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err := api.service(clientTo(t, closed.URL, waits)).SendEmail(ctx, api.request(true))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, domain.RefusalTargetProvider, domain.ClassifySendError(err).Target)

		// A call we give up is not.
		ctx, giveUp := context.WithCancel(context.Background())
		giveUp()
		err = api.service(clientTo(t, closed.URL, waits)).SendEmail(ctx, api.request(true))
		require.ErrorIs(t, err, context.Canceled)
		got := domain.ClassifySendError(err)
		assert.Equal(t, domain.AttemptPhaseRefused, got.Phase)
		assert.Equal(t, domain.RefusalTargetLocal, got.Target)
	})
}

// brokenOnceIdle is a connection that takes one request and fails the next one without having
// written anything of it, as one the server closed while it was kept open.
type brokenOnceIdle struct {
	net.Conn
	idle   *atomic.Bool
	broken *atomic.Int32
}

func (c brokenOnceIdle) Write(p []byte) (int, error) {
	if c.idle.Load() {
		c.broken.Add(1)
		return 0, errors.New("broken pipe")
	}
	return c.Conn.Write(p)
}

func TestHTTPAttemptOnAConnectionClosedWhileIdle(t *testing.T) {
	forEachEmailAPI(t, func(t *testing.T, api emailAPI) {
		for _, reachable := range []bool{true, false} {
			t.Run(fmt.Sprintf("server reachable %t", reachable), func(t *testing.T) {
				var idle atomic.Bool
				var broken, dials, calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					calls.Add(1)
					w.WriteHeader(api.status)
					_, _ = io.WriteString(w, api.body)
				}))
				t.Cleanup(server.Close)
				base := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
					if dials.Add(1) > 1 {
						if !reachable {
							return nil, errors.New("no route to host")
						}
						return (&net.Dialer{}).DialContext(ctx, network, address)
					}
					conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
					return brokenOnceIdle{Conn: conn, idle: &idle, broken: &broken}, err
				}}
				client := clientTo(t, server.URL, base)
				require.NoError(t, api.service(client).SendEmail(context.Background(), api.request(true)))
				idle.Store(true)

				err := api.service(client).SendEmail(context.Background(), api.request(true))
				require.Positive(t, broken.Load(), "the idle connection was used")
				require.EqualValues(t, 2, dials.Load(), "the transport tried another connection")
				if reachable {
					require.NoError(t, err)
					assert.EqualValues(t, 2, calls.Load())
					return
				}
				got := domain.ClassifySendError(err)
				assert.Equal(t, domain.AttemptPhaseRefused, got.Phase)
				assert.Equal(t, domain.RefusalTargetProvider, got.Target)
			})
		}
	})
}

func TestHTTPAttemptRedirectedToAServerThatIsDown(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		http.Redirect(w, r, closed.URL, http.StatusFound)
	}))
	t.Cleanup(server.Close)
	req, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader("email"))
	require.NoError(t, err)
	_, sent, err := callEmailAPI(server.Client(), req, true)
	require.Error(t, err)
	assert.Equal(t, domain.AttemptPhaseNoAnswer, domain.ClassifySendError(sent.failure(err)).Phase)
}

func TestHTTPAttemptRefusedBeforeTheCall(t *testing.T) {
	apis := append([]emailAPI{{
		kind:     domain.EmailProviderKindSES,
		provider: &domain.EmailProvider{Kind: domain.EmailProviderKindSES, SES: &domain.AmazonSESSettings{Region: "eu-west-1", AccessKey: "a", SecretKey: "s", ConfigurationSetName: "set"}},
		service:  func(domain.HTTPClient) domain.EmailProviderService { return NewSESService(nil, silentLogger()) },
	}}, emailAPIs...)
	for _, api := range apis {
		t.Run(string(api.kind), func(t *testing.T) {
			client := serveEmailAPI(t, func(http.ResponseWriter, *http.Request) { t.Error("the provider was called") })
			for _, exact := range []bool{false, true} {
				request := api.request(exact)
				request.EmailOptions.Attachments = []domain.Attachment{{Filename: "a.txt", Content: "%%%"}}
				err := api.service(client).SendEmail(context.Background(), request)
				require.ErrorContains(t, err, "attachment 0: failed to decode content: ")
				got := domain.ClassifySendError(err)
				assert.Equal(t, domain.AttemptPhaseRefused, got.Phase)
				assert.Equal(t, domain.RefusalTargetContent, got.Target)
				assert.Zero(t, got.Code)
				assertClassifiedAs(t, got.Err, err, api.kind)

				request = api.request(exact)
				request.Subject = ""
				err = api.service(client).SendEmail(context.Background(), request)
				require.EqualError(t, err, "invalid request: subject is required")
				assert.Equal(t, domain.RefusalTargetContent, domain.ClassifySendError(err).Target)

				request = api.request(exact)
				request.Provider = &domain.EmailProvider{Kind: api.kind}
				err = api.service(client).SendEmail(context.Background(), request)
				require.ErrorContains(t, err, "provider is not configured")
				assert.Equal(t, domain.RefusalTargetAccount, domain.ClassifySendError(err).Target)
			}
		})
	}
}

func TestWithoutTimeoutKeepsTheRestOfTheClient(t *testing.T) {
	transport := &http.Transport{}
	shared := &http.Client{Transport: transport, Timeout: time.Second}
	unlimited, ok := withoutTimeout(shared).(*http.Client)
	require.True(t, ok)
	assert.Zero(t, unlimited.Timeout)
	assert.Same(t, transport, unlimited.Transport)
	assert.Equal(t, time.Second, shared.Timeout)

	other := toServerClient{}
	assert.Equal(t, other, withoutTimeout(other))
}

// toServerClient is a client that is not the one of net/http.
type toServerClient struct{}

func (toServerClient) Do(*http.Request) (*http.Response, error) { return nil, errors.New("no") }

func TestRequestedDelays(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	header := func(name, value string) http.Header {
		h := http.Header{}
		h.Set(name, value)
		return h
	}
	for value, want := range map[string]time.Duration{
		"": 0, "0": 0, "-5": 0, "soon": 0, "120": 2 * time.Minute, " 7 ": 7 * time.Second,
		"9223372036854775807":           longestDelay,
		"Mon, 28 Dec 2026 10:01:30 GMT": 90 * time.Second,
		"Mon, 28 Dec 2026 09:59:00 GMT": 0,
		"Mon, 28 Dec 9999 09:59:00 GMT": longestDelay,
	} {
		assert.Equal(t, want, retryAfterDelay(header("Retry-After", value), now), value)
	}
	for _, unit := range []time.Duration{time.Second, time.Millisecond} {
		at := func(d time.Duration) string { return strconv.FormatInt(now.Add(d).UnixNano()/int64(unit), 10) }
		for value, want := range map[string]time.Duration{
			"": 0, "0": 0, "-1": 0, "soon": 0, at(time.Minute): time.Minute, at(-time.Minute): 0, "9223372036854775807": longestDelay,
		} {
			assert.Equal(t, want, rateResetDelay(header("X-RateLimit-Reset", value), unit, now), "%s in %s", value, unit)
		}
	}
	for text, want := range map[string]time.Duration{
		"limit exceeded, try again after 120 seconds":                   2 * time.Minute,
		"limit exceeded, try again after 1 second":                      time.Second,
		"limit exceeded, try again after Mon, 28 Dec 2026 10:00:21 UTC": 21 * time.Second,
		"limit exceeded, try again after Mon, 20 Dec 2021 20:33:21 UTC": 0,
		"limit exceeded, try again after a while":                       0,
	} {
		assert.Equal(t, want, mailgunDelay(http.Header{}, text, now), text)
	}
	assert.Equal(t, 5*time.Second, mailgunDelay(header("Retry-After", "5"), "try again after 120 seconds", now))
}

func TestNamedRecipient(t *testing.T) {
	request := domain.SendEmailProviderRequest{To: "to@example.net", EmailOptions: domain.EmailOptions{CC: []string{"o'brien@example.net"}, BCC: []string{"", "x@b\u00fccher.example"}}}
	for text, want := range map[string]string{
		"":                                  "",
		"no address":                        "",
		"inactive: TO@Example.net.":         "to@example.net",
		"<to@example.net>, other":           "to@example.net",
		"'o'brien@example.net' is bad":      "o'brien@example.net",
		"x@xn--bcher-kva.example":           "x@b\u00fccher.example",
		"not-to@example.net":                "",
		"to@example.net.org":                "",
		"to@example.network":                "",
		"not-to@example.net to@example.net": "to@example.net",
	} {
		assert.Equal(t, want, namedRecipient(request, text), text)
	}
}
