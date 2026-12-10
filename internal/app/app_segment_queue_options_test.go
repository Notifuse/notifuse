package app

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/service"
)

// The segment queue's claim delay and the background attempt's timeout keep their defaults
// unless the app is given other ones, and reach the processor and the worker it builds.
func TestSegmentQueueDurationOptions(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		a, ok := NewApp(createTestConfig()).(*App)
		require.True(t, ok)
		queueProcessor, worker := a.newSegmentQueueWorkers()
		assert.Equal(t, service.DefaultSegmentQueueClaimDelay, queueProcessor.ClaimDelay())
		assert.Equal(t, service.DefaultCompanyBackgroundAttemptTimeout, worker.AttemptTimeout())
	})
	t.Run("given", func(t *testing.T) {
		a, ok := NewApp(createTestConfig(),
			WithSegmentQueueClaimDelay(300*time.Millisecond),
			WithCompanyBackgroundAttemptTimeout(400*time.Millisecond)).(*App)
		require.True(t, ok)
		queueProcessor, worker := a.newSegmentQueueWorkers()
		assert.Equal(t, 300*time.Millisecond, queueProcessor.ClaimDelay())
		assert.Equal(t, 400*time.Millisecond, worker.AttemptTimeout())
	})
}
