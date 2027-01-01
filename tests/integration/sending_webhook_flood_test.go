//go:build integration

package integration

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/tests/testutil"
)

// Requirements: SEND-185.
func TestWebhookFloodDoesNotLockTheProviderOut(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	url := a.ServerManager.GetURL() + "/webhooks/email?provider=smtp&integration_id=" + a.integration.ID + "&workspace_id=" + a.workspaceID
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}, Timeout: raceTimeout}
	deliver := func() int {
		response, err := client.Post(url, "application/json", strings.NewReader(`[]`))
		if err != nil {
			return 0
		}
		_ = response.Body.Close()
		if response.StatusCode == http.StatusTooManyRequests {
			assert.NotEmpty(t, response.Header.Get("Retry-After"))
		}
		return response.StatusCode
	}
	accepted := deliver()
	require.NotEqual(t, http.StatusTooManyRequests, accepted)

	ctx, cancel := context.WithTimeout(context.Background(), raceTimeout)
	defer cancel()
	var refused atomic.Bool
	var senders sync.WaitGroup
	for range 64 {
		senders.Add(1)
		go func() {
			defer senders.Done()
			for ctx.Err() == nil && !refused.Load() {
				if deliver() == http.StatusTooManyRequests {
					refused.Store(true)
				}
			}
		}()
	}
	senders.Wait()
	require.True(t, refused.Load(), "a flood is refused")
	a.eventually("the provider is heard again", func() bool { return deliver() == accepted })
}
