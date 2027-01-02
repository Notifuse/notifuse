package domain

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClassifySendError(t *testing.T) {
	refused := &SendAttemptError{Phase: AttemptPhaseRefused, Target: RefusalTargetRecipient, Code: 550, Err: errors.New("no such user")}

	assert.Equal(t, AttemptPhaseAccepted, ClassifySendError(nil).Phase)
	assert.Same(t, refused, ClassifySendError(refused))
	assert.Same(t, refused, ClassifySendError(fmt.Errorf("failed to send email: %w", refused)))
	assert.Same(t, refused, ClassifySendError(fmt.Errorf("%w (%w)", refused, context.Canceled)))

	untyped := errors.New("something else")
	unknown := ClassifySendError(untyped)
	assert.Equal(t, AttemptPhaseUnknown, unknown.Phase)
	assert.Empty(t, unknown.Target)
	assert.ErrorIs(t, unknown, untyped)
}

func TestSendAttemptErrorKeepsTheTextAndTheCause(t *testing.T) {
	err := &SendAttemptError{Phase: AttemptPhaseNoAnswer, Err: context.DeadlineExceeded}
	assert.EqualError(t, err, context.DeadlineExceeded.Error())
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.EqualError(t, &SendAttemptError{Phase: AttemptPhaseNoAnswer}, "no_answer")
}
