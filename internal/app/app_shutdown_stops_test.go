package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/pkg/logger"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opencensus.io/metric/metricproducer"
)

// runAll runs its functions side by side: each of these two waits for the other to start.
func TestRunAll_RunsSideBySide(t *testing.T) {
	aStarted, bStarted := make(chan struct{}), make(chan struct{})
	done := runAll(
		func() { close(aStarted); <-bStarted },
		func() { close(bStarted); <-aStarted },
	)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the functions did not run side by side")
	}
	select {
	case <-runAll():
	case <-time.After(time.Second):
		t.Fatal("with nothing to run, the channel is closed at once")
	}
}

// Shutdown stops the sending engine and waits for the task runs started outside the
// scheduler before the databases close.
func TestAppShutdown_StopsTheSendingEngineAndWaitsForImmediateRuns(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockDB, dbMock, err := sqlmock.New()
	require.NoError(t, err)
	expectCloses(dbMock)
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().Info("Stopping the sending engine...")
	log.EXPECT().Info(gomock.Any()).AnyTimes()
	log.EXPECT().Debug(gomock.Any()).AnyTimes()
	log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().WithFields(gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Warn(gomock.Any()).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()

	a := NewApp(&config.Config{}, WithLogger(log), WithMockDB(mockDB)).(*App)

	workspaces := mocks.NewMockWorkspaceRepository(ctrl)
	workspaces.EXPECT().List(gomock.Any()).Return(nil, nil).AnyTimes()
	a.workspaceRepo, a.sendingRepo = workspaces, repository.NewSendingRepository(workspaces)
	a.emailService = &service.EmailService{}
	a.sendingEngine = a.newSendingEngine()
	require.NoError(t, a.sendingEngine.start(a.shutdownCtx))

	a.taskService = service.NewTaskService(mocks.NewMockTaskRepository(ctrl), mocks.NewMockSettingRepository(ctrl), log, nil, "")
	a.taskService.SetShutdownContext(a.shutdownCtx)
	runCtx, runDone, ok := a.taskService.BeginRun(context.Background())
	require.True(t, ok)
	ended := make(chan time.Time, 1)
	go func() {
		<-runCtx.Done() // the shutdown cancels the run
		time.Sleep(50 * time.Millisecond)
		ended <- time.Now()
		runDone()
	}()

	require.NoError(t, a.Shutdown(context.Background()))
	returned := time.Now()

	select {
	case at := <-ended:
		assert.False(t, returned.Before(at), "Shutdown returned before the run ended")
	default:
		t.Fatal("Shutdown returned before the run ended")
	}
}

// A server told to stop while it is still starting reaches the stop of the engine first: the start that
// follows must leave nothing running, and nothing published.
//
// Requirements: SEND-049.
func TestStopDuringStartStartsNoSendingEngine(t *testing.T) {
	ctrl := gomock.NewController(t)
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	a := NewApp(&config.Config{}, WithLogger(logger.NewLogger()), WithMockDB(db)).(*App)
	a.workspaceRepo = mocks.NewMockWorkspaceRepository(ctrl)
	a.sendingRepo, a.emailService = repository.NewSendingRepository(a.workspaceRepo), &service.EmailService{}
	published := func(e *sendingEngine) bool {
		return slices.Contains(metricproducer.GlobalManager().GetAll(), metricproducer.Producer(e.metrics))
	}

	stoppedFirst := a.newSendingEngine()
	stoppedFirst.stop()
	require.NoError(t, stoppedFirst.start(a.shutdownCtx))
	assert.False(t, published(stoppedFirst), "the start came after the stop")

	for range 50 {
		engine := a.newSendingEngine()
		started := make(chan error, 1)
		go func() { started <- engine.start(a.shutdownCtx) }()
		engine.stop()
		require.NoError(t, <-started)
		assert.False(t, published(engine), "whichever came first, nothing is left after the stop")
	}
}

// startedTestApp starts an app whose requests go to handle, once prepare set its parts, and returns its address.
func startedTestApp(t *testing.T, timeout time.Duration, prepare func(*App), handle http.HandlerFunc) (*App, string) {
	t.Helper()
	db, dbMock, err := sqlmock.New()
	require.NoError(t, err)
	dbMock.ExpectClose()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	cfg := &config.Config{}
	cfg.Server.Host, cfg.Server.Port = "127.0.0.1", listener.Addr().(*net.TCPAddr).Port
	a := NewApp(cfg, WithLogger(logger.NewLogger()), WithMockDB(db)).(*App)
	a.SetShutdownTimeout(timeout)
	prepare(a)
	mux := http.NewServeMux()
	mux.HandleFunc("/", handle)
	a.SetHandler(mux)
	go func() { _ = a.Start() }()
	require.Eventually(t, func() bool {
		conn, err := net.Dial("tcp", address)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	}, 5*time.Second, 5*time.Millisecond)
	return a, address
}

// A request still running at its deadline is cancelled, the page view it adds while it ends is
// flushed, and the databases close last.
//
// Requirements: SEND-106.
func TestAppShutdown_FlushesWhatTheLastRequestsAdd(t *testing.T) {
	const timeout = 1100 * time.Millisecond
	var a *App
	repo := mocks.NewMockWebAnalyticsRepository(gomock.NewController(t))
	buffer := service.NewWebAnalyticsBuffer(repo, logger.NewLogger(), service.WebAnalyticsBufferConfig{})
	began := make(chan struct{})
	var cancelled time.Time
	a, address := startedTestApp(t, timeout, func(a *App) { a.webAnalyticsBuffer = buffer }, func(_ http.ResponseWriter, r *http.Request) {
		close(began)
		<-r.Context().Done()
		cancelled = time.Now()
		time.Sleep(20 * time.Millisecond)
		buffer.Add("ws", 1, &domain.WebSession{ID: "last"}, nil, nil)
	})
	flushed := 0
	repo.EXPECT().FlushBatch(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(context.Context, string, []*domain.WebSession, []*domain.WebPage, []*domain.WebGoal) error {
			assert.NoError(t, a.db.PingContext(context.Background()), "the database is still open")
			flushed++
			return nil
		})
	repo.EXPECT().ProjectContactNavigation(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	go func() {
		if response, err := http.Get("http://" + address); err == nil {
			_ = response.Body.Close()
		}
	}()
	<-began
	start := time.Now()
	require.ErrorIs(t, a.Shutdown(context.Background()), context.DeadlineExceeded)
	assert.Equal(t, 1, flushed)
	assert.InDelta(t, 8*timeout.Seconds()/11, cancelled.Sub(start).Seconds(), 0.15)
	assert.Less(t, time.Since(start), timeout)
}

// A request that finishes in time is not cancelled, and the shutdown ends right after it.
func TestAppShutdown_WaitsForARequestAndNoLonger(t *testing.T) {
	began, leave := make(chan struct{}), make(chan struct{})
	a, address := startedTestApp(t, 30*time.Second, func(*App) {}, func(w http.ResponseWriter, _ *http.Request) {
		close(began)
		<-leave
		_, _ = w.Write([]byte("done"))
	})
	answer := make(chan string, 1)
	go func() {
		response, err := http.Get("http://" + address)
		if err != nil {
			answer <- err.Error()
			return
		}
		defer func() { _ = response.Body.Close() }()
		body, _ := io.ReadAll(response.Body)
		answer <- string(body)
	}()
	<-began
	ended := make(chan error, 1)
	go func() { ended <- a.Shutdown(context.Background()) }()
	select {
	case <-ended:
		t.Fatal("the shutdown did not wait for the request")
	case <-time.After(50 * time.Millisecond):
	}
	assert.False(t, a.startRequest(), "nothing new starts meanwhile")
	close(leave)
	assert.Equal(t, "done", <-answer)
	select {
	case err := <-ended:
		assert.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the shutdown went on after the last request")
	}
}

// Requirements: SEND-049, SEND-140.
func TestShutdownTimes(t *testing.T) {
	a := &App{shutdownTimeout: defaultShutdownTimeout}
	check := func(ctx context.Context, want ...time.Duration) {
		t.Helper()
		start := time.Now()
		times, cancel := a.shutdownTimes(ctx)
		defer cancel()
		for i, step := range []context.Context{times.requests, times.handlers, times.lastFlush, times.end} {
			deadline, ok := step.Deadline()
			require.True(t, ok)
			assert.InDelta(t, want[i].Seconds(), deadline.Sub(start).Seconds(), 0.2)
		}
	}
	check(context.Background(), 40*time.Second, 45*time.Second, 50*time.Second, 55*time.Second)
	longer, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	check(longer, 40*time.Second, 45*time.Second, 50*time.Second, 55*time.Second)
	shorter, cancel := context.WithTimeout(context.Background(), 11*time.Second)
	defer cancel()
	check(shorter, 8*time.Second, 9*time.Second, 10*time.Second, 11*time.Second)

	// A second signal cancels the context: every wait ends.
	stopped, cancel := context.WithCancel(context.Background())
	times, cancelTimes := a.shutdownTimes(stopped)
	defer cancelTimes()
	cancel()
	for _, step := range []context.Context{times.requests, times.handlers, times.lastFlush, times.end} {
		assert.Error(t, step.Err())
	}
}

// stuckSMTPBridge never ends its last session.
type stuckSMTPBridge struct{}

func (stuckSMTPBridge) Start() error { return nil }

func (stuckSMTPBridge) Shutdown(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

// Everything that can wait does, and nothing listens to its cancellation: the waits are side by side,
// and the shutdown ends within its time. The timeout is the app's, then the caller's.
//
// Requirements: SEND-049.
func TestAppShutdown_StaysWithinItsTimeWhenEverythingIsStuck(t *testing.T) {
	const limit = 1100 * time.Millisecond
	for name, tt := range map[string]struct{ byTheCaller, lastFlush bool }{
		"the timeout of the app": {}, "the deadline of the caller": {byTheCaller: true}, "the last flush itself is stuck": {lastFlush: true},
	} {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			repo := mocks.NewMockWebAnalyticsRepository(gomock.NewController(t))
			flushing := make(chan struct{})
			repo.EXPECT().FlushBatch(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
				func(context.Context, string, []*domain.WebSession, []*domain.WebPage, []*domain.WebGoal) error {
					close(flushing)
					<-release
					return nil
				})
			repo.EXPECT().ProjectContactNavigation(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			buffer := service.NewWebAnalyticsBuffer(repo, logger.NewLogger(), service.WebAnalyticsBufferConfig{})
			buffer.Add("ws", 1, &domain.WebSession{ID: "stuck"}, nil, nil)

			timeout := limit
			if tt.byTheCaller {
				timeout = time.Hour
			}
			began := make(chan struct{})
			a, address := startedTestApp(t, timeout, func(a *App) {
				a.webAnalyticsBuffer = buffer
				a.smtpBridgeServer = stuckSMTPBridge{}
				ctrl := gomock.NewController(t)
				a.taskService = service.NewTaskService(mocks.NewMockTaskRepository(ctrl), mocks.NewMockSettingRepository(ctrl), logger.NewLogger(), nil, "")
				a.taskService.SetShutdownContext(a.shutdownCtx)
				_, _, ok := a.taskService.BeginRun(context.Background())
				require.True(t, ok)
			}, func(http.ResponseWriter, *http.Request) {
				close(began)
				<-release
			})
			a.startBackground("stuck", func(context.Context) { <-release })
			if !tt.lastFlush {
				go buffer.FlushAll(context.Background())
				<-flushing
			}
			go func() {
				if response, err := http.Get("http://" + address); err == nil {
					_ = response.Body.Close()
				}
			}()
			<-began

			ctx := context.Background()
			if tt.byTheCaller {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, limit)
				defer cancel()
			}
			start := time.Now()
			assert.Error(t, a.Shutdown(ctx))
			assert.GreaterOrEqual(t, time.Since(start), limit-20*time.Millisecond)
			assert.Less(t, time.Since(start), limit+closeGrace+500*time.Millisecond)
		})
	}
}
