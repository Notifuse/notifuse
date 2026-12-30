//go:build !integration

package repository

import "context"

// SendingHooks does nothing outside integration builds: see sending_hook_integration.go.
type SendingHooks struct{}

func sendingAfterContact(context.Context, string) {}

func sendingBeforeAdmissionCommit(context.Context, string) {}

func sendingBeforeRelaunchInsert(context.Context, string) {}

func sendingBeforeEffectLock(context.Context, string) {}

func sendingBeforeTokens(context.Context, string) {}

func sendingBeforeClaimCommit(context.Context, string) {}

func sendingBeforeOptionalAnswer(context.Context, string) {}

func sendingBeforeReturnLocks(context.Context, string) {}

func sendingBeforeReturnCommit(context.Context, string) {}
