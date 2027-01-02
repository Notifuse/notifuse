//go:build !integration

package sending

import "context"

func attemptBeforeAuthorize(context.Context, string) {}

func attemptBeforeTransmit(context.Context, string) {}

func attemptAfterTransmit(context.Context, string) {}
