//go:build !integration

package service

import "context"

// SetSegmentQueueAfterEvaluateHook does nothing outside integration builds: see
// segment_queue_hook_integration.go.
func SetSegmentQueueAfterEvaluateHook(func(ctx context.Context, workspaceID, contactID string)) {}

func segmentQueueAfterEvaluate(context.Context, string, string) {}
