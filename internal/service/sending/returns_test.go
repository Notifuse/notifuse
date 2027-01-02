package sending

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

func foldAddress(stored, reported string) bool { return strings.EqualFold(stored, reported) }

func bounceOf(messageID, address string) domain.SendReturn {
	return domain.SendReturn{Kind: domain.SendReturnKindHardBounce, EventID: uuid.NewString(), IntegrationID: "tx", MessageID: messageID, Address: address}
}

func deliveryOf(events ...domain.SendReturn) domain.SendDelivery {
	return domain.SendDelivery{WorkspaceID: testWorkspace, IntegrationID: "tx", Provider: domain.EmailProviderKindSendGrid, Events: events}
}

func adaEmails(ids ...string) map[string]domain.SendReturnedEmail {
	emails := map[string]domain.SendReturnedEmail{}
	for _, id := range ids {
		emails[id] = domain.SendReturnedEmail{Address: "ada@example.test"}
	}
	return emails
}

// recordingLogger keeps every line with its fields.
type recordingLogger struct {
	logger.Logger
	lines  *[]string
	fields string
}

func (l recordingLogger) WithField(key string, value interface{}) logger.Logger {
	l.fields += fmt.Sprintf(" %s=%v", key, value)
	return l
}
func (l recordingLogger) WithFields(fields map[string]interface{}) logger.Logger {
	l.fields += fmt.Sprint(" ", fields)
	return l
}
func (l recordingLogger) Error(line string) { *l.lines = append(*l.lines, line+l.fields) }

// Requirements: SEND-028, SEND-124, SEND-183.
func TestFailedEventKeepsTheOthersOfItsDelivery(t *testing.T) {
	lost := fmt.Errorf("%w: connection reset", domain.ErrSendReturnRetry)
	refused := fmt.Errorf("failed to write ada@example.test: %w", &domain.SendReturnError{Code: "23514", Name: "check_violation"})
	unknown := errors.New("ada@example.test is not valid")
	tests := []struct {
		name    string
		failure error
		want    error
		logged  string
	}{
		{"one that can pass", lost, domain.ErrSendReturnRetry, ""},
		{"one that never will", refused, nil, "code=23514 check_violation"},
		{"one without a code", unknown, nil, "code=unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, failing, last := bounceOf("m1", "ada@example.test"), bounceOf("m2", "ada@example.test"), bounceOf("m3", "ada@example.test")
			store := newReturnStore(t)
			store.EXPECT().ReturnedEmails(gomock.Any(), testWorkspace, []string{"m1", "m2", "m3"}).Return(adaEmails("m1", "m2", "m3"), nil)
			store.EXPECT().KnownReturns(gomock.Any(), testWorkspace, []string{first.EventID, failing.EventID, last.EventID}).Return(nil, nil)
			gomock.InOrder(
				store.EXPECT().ApplyReturn(gomock.Any(), testWorkspace, first).Return(domain.SendReturnApplied, nil),
				store.EXPECT().ApplyReturn(gomock.Any(), testWorkspace, failing).Return(domain.SendReturnOutcome(""), tt.failure),
				store.EXPECT().ApplyReturn(gomock.Any(), testWorkspace, last).Return(domain.SendReturnApplied, nil),
			)
			startCounting(t)
			var lines []string
			returns := NewReturns(store, foldAddress, 3, recordingLogger{lines: &lines})
			err := returns.Receive(context.Background(), deliveryOf(first, failing, last))
			assert.Equal(t, tt.want, err)
			if tt.logged == "" {
				assert.Empty(t, counted(t, "sending/events_discarded"))
				assert.Empty(t, lines)
				assert.Zero(t, returns.Discarded())
				return
			}
			require.Len(t, lines, 1)
			assert.Contains(t, lines[0], tt.logged)
			assert.Equal(t, map[string]float64{"reason=" + strings.TrimPrefix(tt.logged, "code=") + " workspace=ws1": 1}, counted(t, "sending/events_discarded"))
			assert.Contains(t, lines[0], "provider=sendgrid kind=hard_bounce")
			assert.NotContains(t, lines[0], "ada", "the log holds no address, even one in the error")
			assert.EqualValues(t, 1, returns.Discarded())
		})
	}
}

func TestDeliveryStopsAtItsBudget(t *testing.T) {
	first, second := bounceOf("m1", "ada@example.test"), bounceOf("m1", "ada@example.test")
	store := newReturnStore(t)
	store.EXPECT().ReturnedEmails(gomock.Any(), testWorkspace, []string{"m1"}).Return(adaEmails("m1"), nil)
	store.EXPECT().KnownReturns(gomock.Any(), testWorkspace, gomock.Any()).Return(nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	store.EXPECT().ApplyReturn(gomock.Any(), testWorkspace, first).DoAndReturn(func(context.Context, string, domain.SendReturn) (domain.SendReturnOutcome, error) {
		cancel()
		return domain.SendReturnApplied, nil
	})
	require.ErrorIs(t, NewReturns(store, foldAddress, 3, testLogger()).Receive(ctx, deliveryOf(first, second)), domain.ErrSendReturnRetry)
}

func TestDeliveryAlreadyAppliedWritesNothing(t *testing.T) {
	first, second := bounceOf("m1", "ada@example.test"), bounceOf("m1", "ada@example.test")
	store := newReturnStore(t)
	store.EXPECT().ReturnedEmails(gomock.Any(), testWorkspace, []string{"m1"}).Return(adaEmails("m1"), nil)
	store.EXPECT().KnownReturns(gomock.Any(), testWorkspace, gomock.Any()).Return(map[string]bool{first.EventID: true, second.EventID: true}, nil)
	require.NoError(t, NewReturns(store, foldAddress, 3, testLogger()).Receive(context.Background(), deliveryOf(first, second)))
}

func TestKnownEventStillUsesItsToken(t *testing.T) {
	first, second := bounceOf("m1", "ada@example.test"), bounceOf("m1", "ada@example.test")
	first.TokenID, second.TokenID = uuid.NewString(), uuid.NewString()
	store := newReturnStore(t)
	store.EXPECT().ReturnedEmails(gomock.Any(), testWorkspace, []string{"m1"}).Return(adaEmails("m1"), nil)
	store.EXPECT().KnownReturns(gomock.Any(), testWorkspace, gomock.Any()).Return(map[string]bool{first.EventID: true, second.EventID: true}, nil)
	store.EXPECT().ApplyReturn(gomock.Any(), testWorkspace, first).Return(domain.SendReturnKnown, nil)
	store.EXPECT().ApplyReturn(gomock.Any(), testWorkspace, second).Return(domain.SendReturnOutcome(""), domain.ErrSendReturnTokenReused)
	err := NewReturns(store, foldAddress, 3, testLogger()).Receive(context.Background(), deliveryOf(first, second))
	require.ErrorIs(t, err, domain.ErrSendReturnTokenReused)
}

func TestDeliveryIsSentAgainWhenNothingCanBeRead(t *testing.T) {
	first, second := bounceOf("m1", "ada@example.test"), bounceOf("m1", "ada@example.test")
	failure := errors.New("no connection for ada@example.test")
	store := newReturnStore(t)
	store.EXPECT().ReturnedEmails(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, failure)
	store.EXPECT().ReturnedEmails(gomock.Any(), gomock.Any(), gomock.Any()).Return(adaEmails("m1"), nil)
	store.EXPECT().KnownReturns(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, failure)
	returns := NewReturns(store, foldAddress, 3, testLogger())
	for range 2 {
		err := returns.Receive(context.Background(), deliveryOf(first, second))
		require.ErrorIs(t, err, domain.ErrSendReturnRetry)
		assert.NotContains(t, err.Error(), "ada")
	}
}

func TestEventsAreAttachedToTheAddressesOfTheirEmail(t *testing.T) {
	email := domain.SendReturnedEmail{Address: "ada@example.test", Copies: []string{"bob@example.test"}, ListID: "news"}
	tests := []struct {
		name     string
		provider domain.EmailProviderKind
		event    domain.SendReturn
		address  string
		copied   bool
	}{
		{"the recipient, in another case", domain.EmailProviderKindSES, bounceOf("m1", "ADA@example.test"), "ada@example.test", false},
		{"a copy", domain.EmailProviderKindSES, bounceOf("m1", "BOB@example.test"), "bob@example.test", true},
		{"someone else", domain.EmailProviderKindSES, bounceOf("m1", "eve@example.test"), "", false},
		{"an email of nobody", domain.EmailProviderKindSES, bounceOf("m2", "ada@example.test"), "", false},
		{"no address", domain.EmailProviderKindSES, bounceOf("m1", ""), "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newReturnStore(t)
			store.EXPECT().ReturnedEmails(gomock.Any(), testWorkspace, gomock.Any()).Return(map[string]domain.SendReturnedEmail{"m1": email}, nil).AnyTimes()
			if tt.address != "" {
				want := tt.event
				want.Address, want.Copy = tt.address, tt.copied
				store.EXPECT().ApplyReturn(gomock.Any(), testWorkspace, want).Return(domain.SendReturnApplied, nil)
			}
			delivery := deliveryOf(tt.event)
			delivery.Provider = tt.provider
			require.NoError(t, NewReturns(store, foldAddress, 3, testLogger()).Receive(context.Background(), delivery))
		})
	}

	t.Run("SMTP events of the recipient and of its copy are two events", func(t *testing.T) {
		recipient := bounceOf("m1", "ada@example.test")
		copied := recipient
		copied.Address = "bob@example.test"
		store := newReturnStore(t)
		store.EXPECT().ReturnedEmails(gomock.Any(), testWorkspace, []string{"m1"}).Return(map[string]domain.SendReturnedEmail{"m1": email}, nil).Times(2)
		store.EXPECT().KnownReturns(gomock.Any(), testWorkspace, gomock.Any()).Return(nil, nil).Times(2)
		var ids []string
		store.EXPECT().ApplyReturn(gomock.Any(), testWorkspace, gomock.Any()).DoAndReturn(func(_ context.Context, _ string, event domain.SendReturn) (domain.SendReturnOutcome, error) {
			ids = append(ids, event.EventID)
			return domain.SendReturnApplied, nil
		}).Times(4)
		delivery := deliveryOf(recipient, copied)
		delivery.Provider = domain.EmailProviderKindSMTP
		returns := NewReturns(store, foldAddress, 3, testLogger())
		require.NoError(t, returns.Receive(context.Background(), delivery))
		require.NoError(t, returns.Receive(context.Background(), delivery))
		assert.NotEqual(t, ids[0], ids[1])
		assert.Equal(t, ids[:2], ids[2:], "a delivery that comes again has the same identifiers")
	})
}

func TestUnsubscribeReportedByAProviderFollowsTheListOfTheEmail(t *testing.T) {
	unsubscribe := bounceOf("m1", "ada@example.test")
	unsubscribe.Kind, unsubscribe.At = domain.SendReturnKindUnsubscribe, time.Now()
	ofCopy := unsubscribe
	ofCopy.Address = "bob@example.test"
	tests := map[string]struct {
		event  domain.SendReturn
		listID string
		want   bool
	}{
		"for a list":    {unsubscribe, "news", true},
		"for no list":   {unsubscribe, "", false},
		"from a copy":   {ofCopy, "news", false},
		"from a friend": {bounceOf("m1", "eve@example.test"), "news", false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			store := newReturnStore(t)
			store.EXPECT().ReturnedEmails(gomock.Any(), testWorkspace, []string{"m1"}).Return(map[string]domain.SendReturnedEmail{
				"m1": {Address: "ada@example.test", Copies: []string{"bob@example.test"}, ListID: tt.listID},
			}, nil)
			if tt.want {
				store.EXPECT().Unsubscribe(gomock.Any(), testWorkspace, domain.SendUnsubscribe{
					Address: "ada@example.test", ListIDs: []string{"news"}, MessageID: "m1", EventID: tt.event.EventID, At: tt.event.At,
				}).Return(domain.SendUnsubscribed{}, nil)
			}
			require.NoError(t, NewReturns(store, foldAddress, 3, testLogger()).Receive(context.Background(), deliveryOf(tt.event)))
		})
	}
}

func TestDeliveriesWaitForAPlaceThenAreRefused(t *testing.T) {
	event := bounceOf("m1", "ada@example.test")
	store := newReturnStore(t)
	started, release := make(chan struct{}, 10), make(chan struct{})
	store.EXPECT().ReturnedEmails(gomock.Any(), gomock.Any(), gomock.Any()).Return(adaEmails("m1"), nil).AnyTimes()
	store.EXPECT().ApplyReturn(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, string, domain.SendReturn) (domain.SendReturnOutcome, error) {
		started <- struct{}{}
		<-release
		return domain.SendReturnApplied, nil
	}).AnyTimes()
	returns := NewReturns(store, foldAddress, 6, testLogger())
	require.Equal(t, 2, returns.gates.places)
	returns.gates.waiting = 1

	results := make(chan error, 3)
	for range 2 {
		go func() { results <- returns.Receive(context.Background(), deliveryOf(event)) }()
		<-started
	}
	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, returns.Receive(short, deliveryOf(event)), domain.ErrSendReturnRetry, "no place came free in its budget")

	go func() { results <- returns.Receive(context.Background(), deliveryOf(event)) }()
	require.Eventually(t, func() bool {
		returns.gates.mu.Lock()
		defer returns.gates.mu.Unlock()
		return returns.gates.open[testWorkspace].users == 3
	}, 5*time.Second, time.Millisecond)
	require.ErrorIs(t, returns.Receive(context.Background(), deliveryOf(event)), domain.ErrSendReturnRetry, "the queue is full: it does not wait")

	other := deliveryOf(event)
	other.WorkspaceID = "another"
	otherDone := make(chan error, 1)
	go func() { otherDone <- returns.Receive(context.Background(), other) }()
	<-started

	close(release)
	require.NoError(t, <-otherDone, "each workspace has its own places")
	for range 3 {
		require.NoError(t, <-results)
	}
	returns.gates.mu.Lock()
	defer returns.gates.mu.Unlock()
	assert.Empty(t, returns.gates.open, "an idle workspace keeps nothing")
}

func TestUnsubscribeKeptBesideItsListIsLogged(t *testing.T) {
	unsubscribe := bounceOf("m1", "ada@example.test")
	unsubscribe.Kind = domain.SendReturnKindUnsubscribe
	store := newReturnStore(t)
	store.EXPECT().ReturnedEmails(gomock.Any(), gomock.Any(), gomock.Any()).Return(map[string]domain.SendReturnedEmail{"m1": {Address: "ada@example.test", ListID: "news"}}, nil)
	store.EXPECT().Unsubscribe(gomock.Any(), gomock.Any(), gomock.Any()).Return(domain.SendUnsubscribed{KeptAside: errors.New("42703 undefined_column")}, nil)
	var lines []string
	returns := NewReturns(store, foldAddress, 3, recordingLogger{lines: &lines})
	require.NoError(t, returns.Receive(context.Background(), deliveryOf(unsubscribe)))
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "42703")
	assert.Contains(t, lines[0], "message_id=m1")
	assert.Zero(t, returns.Discarded(), "nothing is lost")
}

// newReturnStore returns a store where connections are free.
func newReturnStore(t *testing.T) *MockReturnStore {
	store := NewMockReturnStore(gomock.NewController(t))
	(&heldConnections{}).of(store)
	return store
}

// heldConnections counts the connections held, and tells the delivery which one it uses.
type heldConnections struct {
	taken, released atomic.Int64
}

type connectionUsed struct{}

func (c *heldConnections) of(store *MockReturnStore) {
	store.EXPECT().HoldConnection(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, string) (func(context.Context) context.Context, func(), error) {
		id := c.taken.Add(1)
		return func(ctx context.Context) context.Context { return context.WithValue(ctx, connectionUsed{}, id) }, func() { c.released.Add(1) }, nil
	}).AnyTimes()
}

func TestDeliveriesThatFollowEachOtherShareAConnection(t *testing.T) {
	event := bounceOf("m1", "ada@example.test")
	for name, tt := range map[string]struct {
		connections int
		failure     error
		want        []int64
	}{
		"a third of them":              {connections: 3, want: []int64{1, 1, 1}},
		"too few to hold one":          {connections: 2, want: []int64{0, 0, 0}},
		"a failure can have broken it": {connections: 3, failure: domain.ErrSendReturnRetry, want: []int64{1, 2, 3}},
	} {
		t.Run(name, func(t *testing.T) {
			var connections heldConnections
			store := NewMockReturnStore(gomock.NewController(t))
			connections.of(store)
			started, release := make(chan struct{}, 3), make(chan struct{})
			var used []int64
			store.EXPECT().ReturnedEmails(gomock.Any(), gomock.Any(), gomock.Any()).Return(adaEmails("m1"), nil).Times(3)
			store.EXPECT().ApplyReturn(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, _ string, _ domain.SendReturn) (domain.SendReturnOutcome, error) {
				held, _ := ctx.Value(connectionUsed{}).(int64)
				used = append(used, held)
				started <- struct{}{}
				<-release
				return domain.SendReturnApplied, tt.failure
			}).Times(3)
			returns := NewReturns(store, foldAddress, tt.connections, testLogger())
			results := make(chan error, 3)
			for range 3 {
				go func() { results <- returns.Receive(context.Background(), deliveryOf(event)) }()
			}
			<-started
			require.Eventually(t, func() bool {
				returns.gates.mu.Lock()
				defer returns.gates.mu.Unlock()
				return returns.gates.open[testWorkspace].users == 3
			}, 5*time.Second, time.Millisecond, "the others wait")
			close(release)
			for range 3 {
				assert.ErrorIs(t, <-results, tt.failure)
			}
			assert.Equal(t, tt.want, used)
			assert.Equal(t, connections.taken.Load(), connections.released.Load(), "an idle workspace keeps no connection")
		})
	}
}

func TestDeliveryThatGivesUpLeavesNoConnectionBehind(t *testing.T) {
	var connections heldConnections
	store := NewMockReturnStore(gomock.NewController(t))
	connections.of(store)
	gates := &gates{places: 1, waiting: 5, holds: true, open: map[string]*gate{}}
	first, err := gates.enter(context.Background(), testWorkspace)
	require.NoError(t, err)
	_, err = first.connect(context.Background(), store)
	require.NoError(t, err)

	// The first one leaves its connection to one that stops waiting at the same moment.
	entry := gates.open[testWorkspace]
	entry.users++
	first.leave(false)
	assert.Zero(t, connections.released.Load(), "it is kept for the one that waits")
	gates.quit(entry, testWorkspace, nil)
	assert.EqualValues(t, 1, connections.released.Load())
	assert.Empty(t, gates.open)
}

func TestDeliveryWithoutAConnectionIsDeliveredAgain(t *testing.T) {
	store := NewMockReturnStore(gomock.NewController(t))
	store.EXPECT().HoldConnection(gomock.Any(), testWorkspace).Return(nil, nil, context.DeadlineExceeded)
	returns := NewReturns(store, foldAddress, 3, testLogger())
	event := bounceOf("m1", "ada@example.test")
	require.ErrorIs(t, returns.Receive(context.Background(), deliveryOf(event)), domain.ErrSendReturnRetry)
	assert.Empty(t, returns.gates.open)
}

func TestSmallWorkspaceHasOnePlace(t *testing.T) {
	var places []int
	for _, connections := range []int{1, 2, 3, 5, 6, 50} {
		places = append(places, NewReturns(nil, nil, connections, testLogger()).gates.places)
	}
	assert.True(t, slices.Equal([]int{1, 1, 1, 1, 2, 16}, places), "%v", places)
}
