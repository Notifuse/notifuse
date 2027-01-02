package domain

import (
	"errors"
	"time"
)

// SendAttemptError is a failed attempt to give an email to a provider: how far the exchange
// went, and what a refusal is about. Its text is the one of the error it holds.
type SendAttemptError struct {
	Phase  AttemptPhase
	Target RefusalTarget
	// Code is the reply code of the provider, 0 when it did not answer.
	Code int
	// EnhancedCode is the SMTP enhanced status code of the reply (5.1.1), when it has one.
	EnhancedCode string
	// Recipient is the address the refusal names, when it is about one.
	Recipient string
	// AddressUnknown tells that the server said that Recipient does not exist.
	AddressUnknown bool
	// RetryAfter is the delay the provider asked for, 0 when it asked for none.
	RetryAfter time.Duration
	Err        error
}

func (e *SendAttemptError) Error() string {
	if e.Err == nil {
		return string(e.Phase)
	}
	return e.Err.Error()
}

func (e *SendAttemptError) Unwrap() error { return e.Err }

// ClassifySendError reads the error of a provider call. No error is an accepted email. An
// error without a type says nothing of the exchange: the email may have been taken.
func ClassifySendError(err error) *SendAttemptError {
	if err == nil {
		return &SendAttemptError{Phase: AttemptPhaseAccepted}
	}
	var attempt *SendAttemptError
	if errors.As(err, &attempt) {
		return attempt
	}
	return &SendAttemptError{Phase: AttemptPhaseUnknown, Err: err}
}
