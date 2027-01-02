package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// departure tells whether the request that carries an email started to leave. The transport
// calls its hooks from goroutines of its own.
type departure struct {
	written  atomic.Bool
	answered atomic.Bool
}

// traceDeparture returns a context that follows the requests made with it.
func traceDeparture(ctx context.Context) (context.Context, *departure) {
	d := &departure{}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		// The transport takes another connection by itself only when the server handled nothing
		// of the request, for example when a connection kept open turns out to be closed. After
		// an answer it is a redirect or a new try, and the first request did leave.
		GetConn: func(string) {
			if !d.answered.Load() {
				d.written.Store(false)
			}
		},
		WroteHeaders:         func() { d.written.Store(true) },
		GotFirstResponseByte: func() { d.answered.Store(true) },
	}), d
}

// failure types the error of a call that brought no answer.
func (d *departure) failure(err error) error {
	switch {
	case d.written.Load():
		return unansweredAttempt(err)
	case errors.Is(err, context.Canceled):
		// We gave up before the email left: the provider has no part in it.
		return refusedAttempt(domain.RefusalTargetLocal, err)
	}
	return refusedAttempt(domain.RefusalTargetProvider, err)
}

// callEmailAPI makes the call that gives an email to a provider. With exact, only the context
// of the request bounds it: a slow answer is worth waiting for, since the email may be taken.
func callEmailAPI(client domain.HTTPClient, req *http.Request, exact bool) (*http.Response, *departure, error) {
	if exact {
		client = withoutTimeout(client)
	}
	ctx, sent := traceDeparture(req.Context())
	resp, err := client.Do(req.WithContext(ctx))
	return resp, sent, err
}

// withoutTimeout returns the same client without its own time limit. The transport is shared.
func withoutTimeout(client domain.HTTPClient) domain.HTTPClient {
	shared, ok := client.(*http.Client)
	if !ok || shared == nil || shared.Timeout == 0 {
		return client
	}
	unlimited := *shared
	unlimited.Timeout = 0
	return &unlimited
}

// httpAnswer is what a provider answered to an email.
type httpAnswer struct {
	status int
	header http.Header
	body   []byte
	// readErr is set when the body ended early.
	readErr error
}

func readHTTPAnswer(resp *http.Response) httpAnswer {
	body, err := io.ReadAll(resp.Body)
	return httpAnswer{status: resp.StatusCode, header: resp.Header, body: body, readErr: err}
}

// decode reads the JSON object of the body into v. It reports whether there was a whole one.
func (a httpAnswer) decode(v any) bool {
	return a.readErr == nil && bytes.HasPrefix(bytes.TrimSpace(a.body), []byte("{")) && json.Unmarshal(a.body, v) == nil
}

// lost reports a status that does not say whether the email was taken. A server can fail
// after it took the email.
func (a httpAnswer) lost() bool {
	return a.status == http.StatusRequestTimeout || a.status >= 500
}

// byStatus reads an answer that no rule of its provider explains.
func (a httpAnswer) byStatus() domain.SendAttemptError {
	switch {
	case a.lost():
		return domain.SendAttemptError{Phase: domain.AttemptPhaseNoAnswer}
	case a.status < 400:
		return domain.SendAttemptError{Phase: domain.AttemptPhaseUnknown}
	}
	switch a.status {
	case http.StatusTooManyRequests:
		return refusal(domain.RefusalTargetRate)
	case http.StatusUnauthorized, http.StatusForbidden:
		return refusal(domain.RefusalTargetAccount)
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		// These also carry refusals about the account or the pace. When the explanation was cut,
		// the email must not fail for it.
		if a.readErr == nil {
			return refusal(domain.RefusalTargetContent)
		}
	}
	return refusal(domain.RefusalTargetUnknown)
}

// result completes what was read in an answer, err being the text of the failure. An acceptance
// under a status of failure is an error for a caller that did not ask for the exact outcome.
func (a httpAnswer) result(exact bool, attempt domain.SendAttemptError, err error) error {
	if attempt.Phase == domain.AttemptPhaseAccepted {
		if exact {
			return nil
		}
		return err
	}
	if attempt.Code == 0 {
		attempt.Code = a.status
	}
	if attempt.RetryAfter == 0 {
		attempt.RetryAfter = retryAfterDelay(a.header, time.Now())
	}
	attempt.Err = err
	return &attempt
}

// conclude logs an answer that is not an acceptance and returns its error. success tells
// whether the status is the one the provider accepts an email with.
func (a httpAnswer) conclude(log logger.Logger, provider string, success, exact bool, attempt domain.SendAttemptError) error {
	if success {
		err := a.result(exact, attempt, a.successError(attempt))
		if err != nil {
			log.Error(fmt.Sprintf("%s API did not accept an email with status code %d: %s", provider, a.status, string(a.body)))
		}
		return err
	}
	log.Error(fmt.Sprintf("%s API returned non-OK status code %d: %s", provider, a.status, string(a.body)))
	return a.result(exact, attempt, fmt.Errorf("API returned non-OK status code %d", a.status))
}

// successError is the text of an email that was not accepted despite a status of success.
func (a httpAnswer) successError(attempt domain.SendAttemptError) error {
	switch {
	case a.readErr != nil:
		return fmt.Errorf("failed to read the API response: %w", a.readErr)
	case attempt.Phase == domain.AttemptPhaseRefused:
		return fmt.Errorf("API refused the email with status code %d", a.status)
	}
	return fmt.Errorf("API returned an unreadable response with status code %d", a.status)
}

// refusal is an answer that proves the email was not taken.
func refusal(target domain.RefusalTarget) domain.SendAttemptError {
	return domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: target}
}

func recipientRefusal(address string) domain.SendAttemptError {
	return domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetRecipient, Recipient: address}
}

func rateRefusal(delay time.Duration) domain.SendAttemptError {
	return domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetRate, RetryAfter: delay}
}

// longestDelay bounds the delays read in an answer, far beyond the life of an email, so that
// no value can overflow a date.
const longestDelay = 365 * 24 * time.Hour

func delayOf(n int64, unit time.Duration) time.Duration {
	if n <= 0 {
		return 0
	}
	if n > int64(longestDelay/unit) {
		return longestDelay
	}
	return time.Duration(n) * unit
}

// delayUntil is 0 for a date that passed.
func delayUntil(date, now time.Time) time.Duration {
	return min(max(date.Sub(now), 0), longestDelay)
}

// retryAfterDelay reads the standard header, in seconds or as a date.
func retryAfterDelay(header http.Header, now time.Time) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return delayOf(seconds, time.Second)
	}
	if date, err := http.ParseTime(value); err == nil {
		return delayUntil(date, now)
	}
	return 0
}

// rateResetDelay reads the date, counted in unit since 1970, at which a rate limit ends.
func rateResetDelay(header http.Header, unit time.Duration, now time.Time) time.Duration {
	reset, err := strconv.ParseInt(strings.TrimSpace(header.Get("X-RateLimit-Reset")), 10, 64)
	if err != nil || reset <= 0 {
		return 0
	}
	return delayOf(reset-now.UnixNano()/int64(unit), unit)
}

// soleRecipient returns the recipient of an email that has only one.
func soleRecipient(request domain.SendEmailProviderRequest) string {
	if hasAddress(request.EmailOptions.CC) || hasAddress(request.EmailOptions.BCC) {
		return ""
	}
	return request.To
}

// namedRecipient returns the first recipient of an email that a text names.
func namedRecipient(request domain.SendEmailProviderRequest, text string) string {
	for _, addresses := range [][]string{{request.To}, request.EmailOptions.CC, request.EmailOptions.BCC} {
		for _, address := range addresses {
			if namesAddress(text, address) {
				return address
			}
		}
	}
	return ""
}

// namesAddress reports whether a text holds an address, as it is or with its domain in ASCII.
func namesAddress(text, address string) bool {
	return holdsName(text, address) || holdsName(text, asciiEmailDomain(address))
}

// holdsName reports whether a text holds an address or a domain, and not only a longer one
// that contains it.
func holdsName(text, name string) bool {
	if name == "" {
		return false
	}
	text, name = strings.ToLower(text), strings.ToLower(name)
	for from := 0; ; {
		at := strings.Index(text[from:], name)
		if at < 0 {
			return false
		}
		start, end := from+at, from+at+len(name)
		before := start > 0 && (isNameByte(text[start-1]) || strings.IndexByte("@.+_%", text[start-1]) >= 0)
		// A dot can end the sentence.
		after := end < len(text) && (isNameByte(text[end]) || text[end] == '@' ||
			text[end] == '.' && end+1 < len(text) && isNameByte(text[end+1]))
		if !before && !after {
			return true
		}
		from = start + 1
	}
}

func isNameByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b >= 0x80
}

// jsonText is a JSON string or number, read as text.
type jsonText string

func (t *jsonText) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		*t = jsonText(text)
		return nil
	}
	*t = jsonText(data)
	return nil
}
