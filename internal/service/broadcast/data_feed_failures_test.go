package broadcast

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fieldRecorder is a mock logger that keeps every field set it is given.
type fieldRecorder struct {
	mu     sync.Mutex
	fields []map[string]interface{}
}

func newFieldRecorder(ctrl *gomock.Controller) (*pkgmocks.MockLogger, *fieldRecorder) {
	rec := &fieldRecorder{}
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithFields(gomock.Any()).DoAndReturn(func(fields map[string]interface{}) *pkgmocks.MockLogger {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.fields = append(rec.fields, fields)
		return log
	}).AnyTimes()
	log.EXPECT().Debug(gomock.Any()).AnyTimes()
	log.EXPECT().Info(gomock.Any()).AnyTimes()
	log.EXPECT().Warn(gomock.Any()).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()
	return log, rec
}

// loggedBodies returns the "body" fields logged so far.
func (r *fieldRecorder) loggedBodies() []interface{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	var bodies []interface{}
	for _, f := range r.fields {
		if body, ok := f["body"]; ok {
			bodies = append(bodies, body)
		}
	}
	return bodies
}

// blockingServer holds every request until the client gives up, and signals
// each arrival on started.
func blockingServer(t *testing.T) (*httptest.Server, <-chan struct{}, *atomic.Int32) {
	t.Helper()
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	hits := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		// The server only notices a client hang-up once the body is read.
		_, _ = io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(server.Close)
	// Cleanups run last-in first-out: the handler is released before Close waits on it.
	t.Cleanup(func() { close(release) })
	return server, started, hits
}

// countingServer answers every request with status and body.
func countingServer(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	hits := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server, hits
}

func recipientPayload() *domain.RecipientFeedRequestPayload {
	return &domain.RecipientFeedRequestPayload{
		Contact:   domain.RecipientFeedContact{Email: "test@example.com"},
		Broadcast: domain.RecipientFeedBroadcast{ID: "broadcast-123", Name: "Test Broadcast"},
		List:      domain.RecipientFeedList{ID: "list-456", Name: "Test List"},
		Workspace: domain.RecipientFeedWorkspace{ID: "ws-789", Name: "Test Workspace"},
	}
}

// A broadcast stopped while a recipient feed call is in flight gives up at once:
// the cancellation is not retried.
//
// Requirements: SEND-176.
func TestDataFeedFetcher_FetchRecipient_CancelledInFlight_NotRetried(t *testing.T) {
	ctrl := gomock.NewController(t)
	log, _ := newFieldRecorder(ctrl)
	server, started, hits := blockingServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()

	settings := &domain.RecipientFeedSettings{Enabled: true, URL: server.URL}
	start := time.Now()
	fetcher := NewUnsafeDataFeedFetcher(log).(*dataFeedFetcher)
	result, err := fetcher.FetchRecipient(ctx, settings, recipientPayload())
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "request cancelled")
	assert.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, result)
	assert.Equal(t, int32(1), hits.Load())
	// A retry on the cancelled context never reaches the server, so the hit count
	// alone cannot see it; the delay before each retry can.
	assert.Less(t, elapsed, fetcher.recipientRetryDelay, "a cancelled request is not retried")
}

// The caller of FetchRecipientOnce waits as long as it says, and decides what a failure is worth.
func TestDataFeedFetcher_FetchRecipientOnce(t *testing.T) {
	t.Run("a failure is not retried", func(t *testing.T) {
		log, _ := newFieldRecorder(gomock.NewController(t))
		server, hits := countingServer(t, http.StatusInternalServerError, "away")
		result, err := NewUnsafeDataFeedFetcher(log).FetchRecipientOnce(context.Background(), &domain.RecipientFeedSettings{Enabled: true, URL: server.URL}, recipientPayload(), time.Second)
		require.Error(t, err)
		assert.Nil(t, result)
		assert.Equal(t, int32(1), hits.Load())
	})
	t.Run("a slow answer is given up on time", func(t *testing.T) {
		log, _ := newFieldRecorder(gomock.NewController(t))
		server, _, hits := blockingServer(t)
		start := time.Now()
		_, err := NewUnsafeDataFeedFetcher(log).FetchRecipientOnce(context.Background(), &domain.RecipientFeedSettings{Enabled: true, URL: server.URL}, recipientPayload(), 100*time.Millisecond)
		require.Error(t, err)
		assert.Less(t, time.Since(start), 2*time.Second)
		assert.Equal(t, int32(1), hits.Load())
	})
	t.Run("an answer", func(t *testing.T) {
		log, _ := newFieldRecorder(gomock.NewController(t))
		server, hits := countingServer(t, http.StatusOK, `{"points": 12}`)
		result, err := NewUnsafeDataFeedFetcher(log).FetchRecipientOnce(context.Background(), &domain.RecipientFeedSettings{Enabled: true, URL: server.URL}, recipientPayload(), time.Second)
		require.NoError(t, err)
		assert.EqualValues(t, 12, result["points"])
		assert.Equal(t, int32(1), hits.Load())
	})
	t.Run("a feed that is off", func(t *testing.T) {
		log, _ := newFieldRecorder(gomock.NewController(t))
		server, hits := countingServer(t, http.StatusOK, `{}`)
		for _, settings := range []*domain.RecipientFeedSettings{nil, {URL: server.URL}} {
			result, err := NewUnsafeDataFeedFetcher(log).FetchRecipientOnce(context.Background(), settings, recipientPayload(), time.Second)
			require.NoError(t, err)
			assert.Nil(t, result)
		}
		assert.Zero(t, hits.Load())
	})
}

// A 200 that is not JSON is the feed's bug, not a transient fault: no retry.
func TestDataFeedFetcher_FetchRecipient_InvalidJSON_NotRetried(t *testing.T) {
	ctrl := gomock.NewController(t)
	log, _ := newFieldRecorder(ctrl)
	server, hits := countingServer(t, http.StatusOK, "<html>not json</html>")

	result, err := NewUnsafeDataFeedFetcher(log).FetchRecipient(context.Background(),
		&domain.RecipientFeedSettings{Enabled: true, URL: server.URL}, recipientPayload())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid JSON response")
	assert.Nil(t, result)
	assert.Equal(t, int32(1), hits.Load())
}

// The error names the status; the log keeps the body, "(empty)" when there is none.
func TestDataFeedFetcher_FetchRecipient_HTTPErrorWithEmptyBody(t *testing.T) {
	ctrl := gomock.NewController(t)
	log, rec := newFieldRecorder(ctrl)
	server, hits := countingServer(t, http.StatusBadRequest, "")

	result, err := NewUnsafeDataFeedFetcher(log).FetchRecipient(context.Background(),
		&domain.RecipientFeedSettings{Enabled: true, URL: server.URL}, recipientPayload())

	require.Error(t, err)
	assert.Equal(t, "HTTP error 400: Bad Request", err.Error())
	assert.Nil(t, result)
	assert.Equal(t, int32(1), hits.Load(), "a 4xx is not retried")
	assert.Equal(t, []interface{}{"(empty)"}, rec.loggedBodies())
}

// A nil payload is sent as an empty JSON object, and a JSON null answer is an
// empty result rather than nil.
func TestDataFeedFetcher_FetchRecipient_NilPayloadAndNullAnswer(t *testing.T) {
	ctrl := gomock.NewController(t)
	log, _ := newFieldRecorder(ctrl)
	var received atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		received.Store(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("null"))
	}))
	t.Cleanup(server.Close)

	result, err := NewUnsafeDataFeedFetcher(log).FetchRecipient(context.Background(),
		&domain.RecipientFeedSettings{Enabled: true, URL: server.URL}, nil)

	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, true, result["_success"])
	assert.Equal(t, map[string]interface{}{}, received.Load())
}

func TestDataFeedFetcher_FetchGlobal_CancelledInFlight(t *testing.T) {
	ctrl := gomock.NewController(t)
	log, _ := newFieldRecorder(ctrl)
	server, started, _ := blockingServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()

	result, err := NewUnsafeDataFeedFetcher(log).FetchGlobal(ctx,
		&domain.GlobalFeedSettings{Enabled: true, URL: server.URL}, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "request cancelled")
	assert.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, result)
}

func TestDataFeedFetcher_FetchGlobal_HTTPErrorWithEmptyBody(t *testing.T) {
	ctrl := gomock.NewController(t)
	log, rec := newFieldRecorder(ctrl)
	server, _ := countingServer(t, http.StatusServiceUnavailable, "")

	result, err := NewUnsafeDataFeedFetcher(log).FetchGlobal(context.Background(),
		&domain.GlobalFeedSettings{Enabled: true, URL: server.URL}, nil)

	require.Error(t, err)
	assert.Equal(t, "HTTP error 503: Service Unavailable", err.Error())
	assert.Nil(t, result)
	assert.Equal(t, []interface{}{"(empty)"}, rec.loggedBodies())
}

func TestDataFeedFetcher_FetchGlobal_NullAnswer(t *testing.T) {
	ctrl := gomock.NewController(t)
	log, _ := newFieldRecorder(ctrl)
	server, _ := countingServer(t, http.StatusOK, "null")

	result, err := NewUnsafeDataFeedFetcher(log).FetchGlobal(context.Background(),
		&domain.GlobalFeedSettings{Enabled: true, URL: server.URL}, nil)

	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, true, result["_success"])
}

// Statuses without a curated description fall back to the standard text, then
// to a generic one.
func TestGetHTTPStatusDescription_Fallbacks(t *testing.T) {
	assert.Equal(t, "Not Found", getHTTPStatusDescription(http.StatusNotFound))
	assert.Equal(t, http.StatusText(http.StatusTeapot), getHTTPStatusDescription(http.StatusTeapot))
	assert.Equal(t, "Unknown Error", getHTTPStatusDescription(599))
}

// countingTransport counts the attempts that reach the network, refused or not.
type countingTransport struct {
	n    atomic.Int32
	next http.RoundTripper
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.next.RoundTrip(r)
}

// A recipient feed that times out, or refuses the connection, is tried again after the retry
// delay, and fails once every attempt has failed. The delay and the per-attempt timeout are
// shortened through the fetcher's own fields.
func TestDataFeedFetcher_FetchRecipient_RetriesThenFails(t *testing.T) {
	newFetcher := func(t *testing.T) (*dataFeedFetcher, *countingTransport) {
		ctrl := gomock.NewController(t)
		log, _ := newFieldRecorder(ctrl)
		transport := &countingTransport{next: http.DefaultTransport}
		f := newDataFeedFetcher(&http.Client{Transport: transport}, log)
		f.recipientTimeout = 50 * time.Millisecond
		f.recipientRetryDelay = 5 * time.Millisecond
		return f, transport
	}

	t.Run("a timeout", func(t *testing.T) {
		f, transport := newFetcher(t)
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(server.Close)
		t.Cleanup(func() { close(release) })

		start := time.Now()
		result, err := f.FetchRecipient(context.Background(), &domain.RecipientFeedSettings{Enabled: true, URL: server.URL}, recipientPayload())
		require.Error(t, err)
		assert.Nil(t, result)
		assert.Equal(t, int32(f.recipientRetries+1), transport.n.Load(), "every attempt is made")
		// The shortened timeout and delay are the ones used: the fixed ones take seconds.
		assert.Less(t, time.Since(start), 2*time.Second)
	})

	t.Run("a refused connection", func(t *testing.T) {
		f, transport := newFetcher(t)
		server := httptest.NewServer(http.NotFoundHandler())
		url := server.URL
		server.Close() // nothing listens on its address any more

		start := time.Now()
		result, err := f.FetchRecipient(context.Background(), &domain.RecipientFeedSettings{Enabled: true, URL: url}, recipientPayload())
		require.Error(t, err)
		assert.Nil(t, result)
		assert.Equal(t, int32(f.recipientRetries+1), transport.n.Load(), "every attempt is made")
		assert.Less(t, time.Since(start), 2*time.Second, "the shortened delay is the one used")
	})

	t.Run("the defaults are the feed's fixed settings", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		log, _ := newFieldRecorder(ctrl)
		f := newDataFeedFetcher(&http.Client{}, log)
		var settings domain.RecipientFeedSettings
		assert.Equal(t, time.Duration(settings.GetTimeout())*time.Second, f.recipientTimeout)
		assert.Equal(t, settings.GetMaxRetries(), f.recipientRetries)
		assert.Equal(t, time.Duration(settings.GetRetryDelay())*time.Millisecond, f.recipientRetryDelay)
	})
}
