//go:build integration

package service

import (
	"context"
	"sync"
)

// The integration tests stop an unsubscribe by link between the opt-out of the holder of the
// address and the read of the contact the email was sent to, to change that contact's
// address in between.
var (
	unsubscribeHookMu                  sync.RWMutex
	unsubscribeBeforeRecipientReadHook func(ctx context.Context, messageID string)
)

// SetUnsubscribeBeforeRecipientReadHook installs the function an unsubscribe by link calls
// once the holder's opt-out is written, before it reads the contact the email was sent to
// (nil removes it).
func SetUnsubscribeBeforeRecipientReadHook(hook func(ctx context.Context, messageID string)) {
	unsubscribeHookMu.Lock()
	defer unsubscribeHookMu.Unlock()
	unsubscribeBeforeRecipientReadHook = hook
}

func unsubscribeBeforeRecipientRead(ctx context.Context, messageID string) {
	unsubscribeHookMu.RLock()
	hook := unsubscribeBeforeRecipientReadHook
	unsubscribeHookMu.RUnlock()
	if hook != nil {
		hook(ctx, messageID)
	}
}
