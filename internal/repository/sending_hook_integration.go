//go:build integration

package repository

import (
	"context"
	"sync/atomic"
)

// SendingHooks are the functions the sending repository calls between two of its queries, so
// that an integration test can write from another connection there. A nil one is not called.
type SendingHooks struct {
	// AfterContact runs in an admission, once the contact is written and locked.
	AfterContact func(ctx context.Context, messageID string)
	// BeforeAdmissionCommit runs once an admission wrote everything.
	BeforeAdmissionCommit func(ctx context.Context, messageID string)
	// BeforeRelaunchInsert runs once a relaunch is accepted, before its request is written.
	BeforeRelaunchInsert func(ctx context.Context, messageID string)
	// BeforeEffectLock runs before an effect is applied, once its transaction is open.
	BeforeEffectLock func(ctx context.Context, effectID string)
	// BeforeTokens runs in a claim, once its requests are chosen, and BeforeClaimCommit once
	// everything is written. Both get the id of the integration.
	BeforeTokens      func(ctx context.Context, integrationID string)
	BeforeClaimCommit func(ctx context.Context, integrationID string)
	// BeforeOptionalAnswer runs once the outcome of an email that may have been taken is
	// written, before the state of its integration.
	BeforeOptionalAnswer func(ctx context.Context, integrationID string)
	// BeforeReturnLocks runs in the transaction of a return, once its contacts are found and before
	// they are locked, and BeforeReturnCommit once everything is written.
	BeforeReturnLocks  func(ctx context.Context, messageID string)
	BeforeReturnCommit func(ctx context.Context, messageID string)
}

var sendingHooks atomic.Pointer[SendingHooks]

// SetSendingHooks installs the hooks (nil removes them).
func SetSendingHooks(hooks *SendingHooks) { sendingHooks.Store(hooks) }

func runSendingHook(ctx context.Context, messageID string, pick func(*SendingHooks) func(context.Context, string)) {
	if hooks := sendingHooks.Load(); hooks != nil {
		if hook := pick(hooks); hook != nil {
			hook(ctx, messageID)
		}
	}
}

func sendingAfterContact(ctx context.Context, messageID string) {
	runSendingHook(ctx, messageID, func(h *SendingHooks) func(context.Context, string) { return h.AfterContact })
}

func sendingBeforeAdmissionCommit(ctx context.Context, messageID string) {
	runSendingHook(ctx, messageID, func(h *SendingHooks) func(context.Context, string) { return h.BeforeAdmissionCommit })
}

func sendingBeforeRelaunchInsert(ctx context.Context, messageID string) {
	runSendingHook(ctx, messageID, func(h *SendingHooks) func(context.Context, string) { return h.BeforeRelaunchInsert })
}

func sendingBeforeEffectLock(ctx context.Context, effectID string) {
	runSendingHook(ctx, effectID, func(h *SendingHooks) func(context.Context, string) { return h.BeforeEffectLock })
}

func sendingBeforeTokens(ctx context.Context, integrationID string) {
	runSendingHook(ctx, integrationID, func(h *SendingHooks) func(context.Context, string) { return h.BeforeTokens })
}

func sendingBeforeClaimCommit(ctx context.Context, integrationID string) {
	runSendingHook(ctx, integrationID, func(h *SendingHooks) func(context.Context, string) { return h.BeforeClaimCommit })
}

func sendingBeforeOptionalAnswer(ctx context.Context, integrationID string) {
	runSendingHook(ctx, integrationID, func(h *SendingHooks) func(context.Context, string) { return h.BeforeOptionalAnswer })
}

func sendingBeforeReturnLocks(ctx context.Context, messageID string) {
	runSendingHook(ctx, messageID, func(h *SendingHooks) func(context.Context, string) { return h.BeforeReturnLocks })
}

func sendingBeforeReturnCommit(ctx context.Context, messageID string) {
	runSendingHook(ctx, messageID, func(h *SendingHooks) func(context.Context, string) { return h.BeforeReturnCommit })
}
