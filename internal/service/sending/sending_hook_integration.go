//go:build integration

package sending

import (
	"context"
	"sync/atomic"
)

// AttemptHooks are the functions an attempt calls between two of its steps, so that an
// integration test can write from another connection there. A nil one is not called.
type AttemptHooks struct {
	// BeforeAuthorize runs once the email is built.
	BeforeAuthorize func(ctx context.Context, messageID string)
	// BeforeTransmit runs once the email may leave, before the provider is called.
	BeforeTransmit func(ctx context.Context, messageID string)
	// AfterTransmit runs once the provider answered, before anything is written.
	AfterTransmit func(ctx context.Context, messageID string)
}

var attemptHooks atomic.Pointer[AttemptHooks]

// SetAttemptHooks installs the hooks (nil removes them).
func SetAttemptHooks(hooks *AttemptHooks) { attemptHooks.Store(hooks) }

func runAttemptHook(ctx context.Context, messageID string, pick func(*AttemptHooks) func(context.Context, string)) {
	if hooks := attemptHooks.Load(); hooks != nil {
		if hook := pick(hooks); hook != nil {
			hook(ctx, messageID)
		}
	}
}

func attemptBeforeAuthorize(ctx context.Context, messageID string) {
	runAttemptHook(ctx, messageID, func(h *AttemptHooks) func(context.Context, string) { return h.BeforeAuthorize })
}

func attemptBeforeTransmit(ctx context.Context, messageID string) {
	runAttemptHook(ctx, messageID, func(h *AttemptHooks) func(context.Context, string) { return h.BeforeTransmit })
}

func attemptAfterTransmit(ctx context.Context, messageID string) {
	runAttemptHook(ctx, messageID, func(h *AttemptHooks) func(context.Context, string) { return h.AfterTransmit })
}
