//go:build integration

package service

import (
	"context"
	"sync"
)

// The integration tests stop the segment queue between a contact's evaluation and the write of
// its memberships, to commit a change the evaluation did not see.
var (
	segmentQueueHookMu            sync.RWMutex
	segmentQueueAfterEvaluateHook func(ctx context.Context, workspaceID, contactID string)
)

// SetSegmentQueueAfterEvaluateHook installs the function the segment queue calls once it has
// evaluated a contact's segments and before it writes its memberships (nil removes it).
func SetSegmentQueueAfterEvaluateHook(hook func(ctx context.Context, workspaceID, contactID string)) {
	segmentQueueHookMu.Lock()
	defer segmentQueueHookMu.Unlock()
	segmentQueueAfterEvaluateHook = hook
}

func segmentQueueAfterEvaluate(ctx context.Context, workspaceID, contactID string) {
	segmentQueueHookMu.RLock()
	hook := segmentQueueAfterEvaluateHook
	segmentQueueHookMu.RUnlock()
	if hook != nil {
		hook(ctx, workspaceID, contactID)
	}
}
