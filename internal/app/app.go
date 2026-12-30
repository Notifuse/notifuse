package app

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	notifuse "github.com/Notifuse/notifuse"
	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/database"
	"github.com/Notifuse/notifuse/internal/domain"
	httpHandler "github.com/Notifuse/notifuse/internal/http"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	mcpserver "github.com/Notifuse/notifuse/internal/mcp"
	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/internal/service/broadcast"
	"github.com/Notifuse/notifuse/internal/service/queue"
	"github.com/Notifuse/notifuse/pkg/branding"
	"github.com/Notifuse/notifuse/pkg/cache"
	pkgCrypto "github.com/Notifuse/notifuse/pkg/crypto"
	pkgDatabase "github.com/Notifuse/notifuse/pkg/database"
	"github.com/Notifuse/notifuse/pkg/dkim"
	"github.com/Notifuse/notifuse/pkg/emailerror"
	"github.com/Notifuse/notifuse/pkg/geoip"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/mailer"
	"github.com/Notifuse/notifuse/pkg/ratelimiter"
	"github.com/Notifuse/notifuse/pkg/safehttpclient"
	"github.com/Notifuse/notifuse/pkg/smtp_bridge"
	"github.com/Notifuse/notifuse/pkg/tracing"

	"contrib.go.opencensus.io/integrations/ocsql"
)

// AppInterface defines the interface for the App
type AppInterface interface {
	Initialize() error
	Start() error
	Shutdown(ctx context.Context) error

	// Getters for app components accessed in tests
	GetConfig() *config.Config
	GetLogger() logger.Logger
	GetMux() *http.ServeMux
	GetDB() *sql.DB
	GetMailer() mailer.Mailer

	// Repository getters for testing
	GetUserRepository() domain.UserRepository
	GetWorkspaceRepository() domain.WorkspaceRepository
	GetContactRepository() domain.ContactRepository
	GetListRepository() domain.ListRepository
	GetTemplateRepository() domain.TemplateRepository
	GetBroadcastRepository() domain.BroadcastRepository
	GetMessageHistoryRepository() domain.MessageHistoryRepository
	GetContactListRepository() domain.ContactListRepository
	GetTransactionalNotificationRepository() domain.TransactionalNotificationRepository
	GetTelemetryRepository() domain.TelemetryRepository
	GetEmailQueueRepository() domain.EmailQueueRepository
	GetTaskRepository() domain.TaskRepository

	// Service getters for testing
	GetAuthService() interface{} // Returns *service.AuthService but defined as interface{} to avoid import cycle
	GetTransactionalNotificationService() domain.TransactionalNotificationService
	GetEmailQueueWorker() *queue.EmailQueueWorker
	GetEmailService() domain.EmailServiceInterface
	GetAutomationScheduler() *service.AutomationScheduler
	GetTaskScheduler() *service.TaskScheduler
	GetWebAnalyticsBuffer() *service.WebAnalyticsBuffer
	GetDataRetentionService() *service.DataRetentionService
	GetOAuthService() *service.OAuthService
	GetWebAnalyticsRepository() domain.WebAnalyticsRepository
	GetCustomEventRepository() domain.CustomEventRepository

	// Server status methods
	IsServerCreated() bool
	WaitForServerStart(ctx context.Context) bool

	// Methods for initialization steps
	InitDB() error
	InitMailer() error
	InitTracing() error
	InitRepositories() error
	InitServices() error
	InitHandlers() error

	// Graceful shutdown methods
	SetShutdownTimeout(timeout time.Duration)
	GetActiveRequestCount() int64
	GetShutdownContext() context.Context
	// GetHandler is the mux wrapped in the audit middleware; what Start serves.
	GetHandler() http.Handler
	// GetAuditLogService exposes the audit recorder for tests.
	GetAuditLogService() *service.AuditLogService
}

// App encapsulates the application dependencies and configuration
type App struct {
	config      *config.Config
	logger      logger.Logger
	db          *sql.DB
	mailer      mailer.Mailer
	eventBus    domain.EventBus
	isInstalled bool // Indicates if setup wizard has been completed

	// Repositories
	userRepo      domain.UserRepository
	fedRepo       domain.FederatedIdentityRepository
	workspaceRepo domain.WorkspaceRepository
	authRepo      domain.AuthRepository
	// Two-factor authentication: the system transaction runner and the repositories its
	// transactions use.
	systemTx                      domain.SystemTxRunner
	twoFactorRepo                 domain.TwoFactorRepository
	authTxRepo                    domain.AuthTxRepository
	invitationTxRepo              domain.InvitationTxRepository
	settingRepo                   domain.SettingRepository
	contactRepo                   domain.ContactRepository
	listRepo                      domain.ListRepository
	contactListRepo               domain.ContactListRepository
	templateRepo                  domain.TemplateRepository
	broadcastRepo                 domain.BroadcastRepository
	taskRepo                      domain.TaskRepository
	transactionalNotificationRepo domain.TransactionalNotificationRepository
	messageHistoryRepo            domain.MessageHistoryRepository
	inboundWebhookEventRepo       domain.InboundWebhookEventRepository
	telemetryRepo                 domain.TelemetryRepository
	analyticsRepo                 domain.AnalyticsRepository
	contactTimelineRepo           domain.ContactTimelineRepository
	segmentRepo                   domain.SegmentRepository
	contactSegmentQueueRepo       domain.ContactSegmentQueueRepository
	blogCategoryRepo              domain.BlogCategoryRepository
	blogPostRepo                  domain.BlogPostRepository
	blogThemeRepo                 domain.BlogThemeRepository
	customEventRepo               domain.CustomEventRepository
	webhookSubscriptionRepo       domain.WebhookSubscriptionRepository
	webhookDeliveryRepo           domain.WebhookDeliveryRepository
	contactErasureRepo            domain.ContactErasureRepository
	contactEngagementRepo         domain.ContactEngagementRepository
	engagementRecorder            *service.EngagementRecorder
	automationRepo                domain.AutomationRepository
	emailQueueRepo                domain.EmailQueueRepository
	webAnalyticsRepo              domain.WebAnalyticsRepository
	annotationRepo                domain.AnnotationRepository
	auditLogRepo                  domain.AuditLogRepository
	oauthRepo                     domain.OAuthRepository

	// Services
	authService                      *service.AuthService
	userService                      *service.UserService
	twoFactorService                 *service.TwoFactorService
	oidcService                      *service.OIDCService
	workspaceService                 *service.WorkspaceService
	contactService                   *service.ContactService
	companyService                   *service.CompanyService
	listService                      *service.ListService
	contactListService               *service.ContactListService
	templateService                  *service.TemplateService
	templateBlockService             *service.TemplateBlockService
	emailService                     *service.EmailService
	broadcastService                 *service.BroadcastService
	taskService                      *service.TaskService
	transactionalNotificationService *service.TransactionalNotificationService
	systemNotificationService        *service.SystemNotificationService
	inboundWebhookEventService       *service.InboundWebhookEventService
	webhookRegistrationService       *service.WebhookRegistrationService
	messageHistoryService            *service.MessageHistoryService
	notificationCenterService        *service.NotificationCenterService
	demoService                      *service.DemoService
	telemetryService                 *service.TelemetryService
	analyticsService                 *service.AnalyticsService
	contactTimelineService           domain.ContactTimelineService
	segmentService                   *service.SegmentService
	blogService                      *service.BlogService
	settingService                   *service.SettingService
	brandingService                  *service.BrandingService
	setupService                     *service.SetupService
	supabaseService                  *service.SupabaseService
	taskScheduler                    *service.TaskScheduler
	dnsVerificationService           *service.DNSVerificationService
	customEventService               *service.CustomEventService
	annotationService                *service.AnnotationService
	webhookSubscriptionService       *service.WebhookSubscriptionService
	webhookDeliveryWorker            *service.WebhookDeliveryWorker
	automationService                *service.AutomationService
	automationScheduler              *service.AutomationScheduler
	llmService                       *service.LLMService
	emailQueueWorker                 *queue.EmailQueueWorker
	dataFeedFetcher                  broadcast.DataFeedFetcher
	webAnalyticsService              *service.WebAnalyticsService
	webAnalyticsBuffer               *service.WebAnalyticsBuffer
	webAnalyticsMaintenanceWorker    *service.WebAnalyticsMaintenanceWorker
	usageService                     *service.UsageService
	licenseService                   *service.LicenseService
	auditLogService                  *service.AuditLogService
	auditLogPurgeWorker              *service.AuditLogPurgeWorker
	oauthService                     *service.OAuthService
	oauthWorker                      *service.OAuthWorker
	dataRetentionWorker              *service.DataRetentionWorker
	dataRetentionService             *service.DataRetentionService
	dkimKeyStore                     *service.DKIMKeyStore
	dkimService                      *service.DKIMService
	dkimVerificationWorker           *service.DKIMVerificationWorker
	// dkimResolver looks up DKIM records; nil means the system resolver.
	dkimResolver dkim.TXTResolver
	// turnstileVerifyURL is where Turnstile tokens are checked; empty means Cloudflare's.
	turnstileVerifyURL string
	// companyBackgroundAttemptTimeout and segmentQueueClaimDelay shorten the segment queue's
	// durations in tests; zero means the defaults.
	companyBackgroundAttemptTimeout time.Duration
	segmentQueueClaimDelay          time.Duration
	// turnstileService checks the Turnstile tokens of public sign-ups and the secret keys
	// that protect them.
	turnstileService *service.TurnstileService
	// handler is the mux wrapped in the audit middleware; see GetHandler.
	handler http.Handler
	// providers
	postmarkService     *service.PostmarkService
	mailgunService      *service.MailgunService
	mailjetService      *service.MailjetService
	sparkPostService    *service.SparkPostService
	sesService          *service.SESService
	sesDiscoveryService *service.SESDiscoveryService
	sendGridService     *service.SendGridService

	// Cache
	blogCache         cache.Cache // Dedicated cache for blog rendering
	oidcExchangeCache cache.Cache // One-time OIDC exchange codes (single-instance)

	// HTTP handlers
	//
	// settingsHandler is the only handler kept on the App. It owns /api/licence.set, the sole
	// way a licence is installed, so "is it holding a licence service" is a question worth
	// being able to ask after the fact — see app_license_wiring_test.go. Every other handler
	// is a local in InitHandlers.
	settingsHandler *httpHandler.SettingsHandler
	mux             *http.ServeMux
	server          *http.Server

	// Rate limiter (global, namespace-based)
	rateLimiter *ratelimiter.RateLimiter

	// SMTP bridge server
	smtpBridgeHandlerService *service.SMTPBridgeHandlerService
	smtpBridgeServer         interface {
		Start() error
		Shutdown(context.Context) error
	}

	// Server synchronization
	serverMu      sync.RWMutex
	serverStarted chan struct{}

	// Graceful shutdown management
	shutdownCtx     context.Context
	shutdownCancel  context.CancelFunc
	activeRequests  int64          // atomic counter for active HTTP requests
	requestWg       sync.WaitGroup // wait group for active requests
	shutdownTimeout time.Duration  // configurable shutdown timeout
	backgroundWg    sync.WaitGroup // background work started by startBackground

	// The shutdown runs once: a later call (a signal during a reload, a second reload) waits for
	// it and returns its result. shutdownDone is closed when it has ended; it is made on first use,
	// so that an App built as a literal has one too.
	shutdownOnce     sync.Once
	shutdownErr      error
	shutdownDone     chan struct{}
	shutdownDoneMake sync.Once
}

// AppOption defines a functional option for configuring the App
type AppOption func(*App)

// WithMockDB configures the app to use a mock database
func WithMockDB(db *sql.DB) AppOption {
	return func(a *App) {
		a.db = db
	}
}

// WithMockMailer configures the app to use a mock mailer
// Note: If Initialize() or InitMailer() is called after setting a mock,
// the mock will be replaced with a real mailer. To keep the mock, either:
// 1. Don't call Initialize()/InitMailer(), OR
// 2. Set the mock again after calling Initialize()
func WithMockMailer(m mailer.Mailer) AppOption {
	return func(a *App) {
		a.mailer = m
	}
}

// WithDKIMTXTResolver makes DKIM record checks ask resolver instead of the system
// resolver, so tests can publish records.
func WithDKIMTXTResolver(resolver dkim.TXTResolver) AppOption {
	return func(a *App) {
		a.dkimResolver = resolver
	}
}

// WithTurnstileVerifyURL makes Turnstile checks ask url instead of Cloudflare, so tests can
// answer them.
func WithTurnstileVerifyURL(url string) AppOption {
	return func(a *App) {
		a.turnstileVerifyURL = url
	}
}

// WithCompanyBackgroundAttemptTimeout sets how long one background attempt on companies may run
// (service.DefaultCompanyBackgroundAttemptTimeout when not given), so tests can shorten it.
func WithCompanyBackgroundAttemptTimeout(d time.Duration) AppOption {
	return func(a *App) {
		a.companyBackgroundAttemptTimeout = d
	}
}

// WithSegmentQueueClaimDelay sets how long a segment queue request waits before it is claimed
// (service.DefaultSegmentQueueClaimDelay when not given), so tests can shorten it.
func WithSegmentQueueClaimDelay(d time.Duration) AppOption {
	return func(a *App) {
		a.segmentQueueClaimDelay = d
	}
}

// WithLogger sets a custom logger
func WithLogger(logger logger.Logger) AppOption {
	return func(a *App) {
		a.logger = logger
	}
}

// newSegmentQueueWorkers builds the segment queue's processor and the background worker on
// companies, with the durations the app was given.
func (a *App) newSegmentQueueWorkers() (*service.ContactSegmentQueueProcessor, *service.CompanyBackgroundWorker) {
	queueProcessor := service.NewContactSegmentQueueProcessor(
		a.contactSegmentQueueRepo,
		a.segmentRepo,
		a.contactRepo,
		a.workspaceRepo,
		a.logger,
		service.WithClaimDelay(a.segmentQueueClaimDelay),
	)
	worker := service.NewCompanyBackgroundWorker(
		repository.NewCompanyBackgroundRepository(a.workspaceRepo),
		a.logger,
		a.companyBackgroundAttemptTimeout,
	)
	return queueProcessor, worker
}

// NewApp creates a new application instance
func NewApp(cfg *config.Config, opts ...AppOption) AppInterface {
	// Create shutdown context
	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())

	app := &App{
		config:          cfg,
		logger:          logger.NewLoggerWithLevel(cfg.LogLevel), // Use configured log level
		mux:             http.NewServeMux(),
		serverStarted:   make(chan struct{}),
		shutdownCtx:     shutdownCtx,
		shutdownCancel:  shutdownCancel,
		shutdownTimeout: 60 * time.Second, // Default 60 seconds shutdown timeout (5 seconds buffer for 55-second tasks)
	}

	// Apply options
	for _, opt := range opts {
		opt(app)
	}

	return app
}

// InitTracing initializes OpenCensus tracing
func (a *App) InitTracing() error {
	tracingConfig := &a.config.Tracing

	if err := tracing.InitTracing(tracingConfig); err != nil {
		return fmt.Errorf("failed to initialize tracing: %w", err)
	}

	if tracingConfig.Enabled {
		exporter := tracingConfig.TraceExporter
		if exporter == "" {
			exporter = "jaeger" // Default
		}

		metricsExporter := tracingConfig.MetricsExporter
		if metricsExporter == "" {
			metricsExporter = "prometheus" // Default
		}

		a.logger.WithField("trace_exporter", exporter).
			WithField("metrics_exporter", metricsExporter).
			WithField("sampling_rate", tracingConfig.SamplingProbability).
			Info("Tracing initialized successfully")
	}

	return nil
}

// InitDB initializes the database connection
func (a *App) InitDB() error {

	password := a.config.Database.Password
	maskedPassword := ""
	if len(password) > 0 {
		maskedPassword = fmt.Sprintf("%c...%c", password[0], password[len(password)-1])
	}
	a.logger.Info(fmt.Sprintf("Connecting to database %s:%d, user %s, sslmode %s, password: %s, dbname: %s", a.config.Database.Host, a.config.Database.Port, a.config.Database.User, a.config.Database.SSLMode, maskedPassword, a.config.Database.DBName))

	// Ensure system database exists
	if err := database.EnsureSystemDatabaseExists(database.GetPostgresDSN(&a.config.Database), a.config.Database.DBName, a.config.Database.ExpectExisting); err != nil {
		a.logger.Error(err.Error())
		return fmt.Errorf("failed to ensure system database exists: %w", err)
	}

	a.logger.Info("System database check completed")

	// If tracing is enabled, wrap the postgres driver
	driverName := "postgres"
	if a.config.Tracing.Enabled {
		var err error
		driverName, err = ocsql.Register(driverName, ocsql.WithAllTraceOptions())
		if err != nil {
			return fmt.Errorf("failed to register opencensus sql driver: %w", err)
		}
		a.logger.Info("Database driver wrapped with OpenCensus tracing")
	}

	// Everything below opens, pings, migrates and pools a live PostgreSQL
	// server, so it only runs in integration tests with a real database.
	// The unreachable-database failure above stays covered by unit tests.
	// codecov:ignore:start
	// Connect to system database
	db, err := sql.Open(driverName, database.GetSystemDSN(&a.config.Database))
	if err != nil {
		return fmt.Errorf("failed to connect to system database: %w", err)
	}

	// Test database connection
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return fmt.Errorf("failed to ping system database: %w", err)
	}

	// Refuse a server too old for the compiled conditions, before the schema and the migrations
	// (EnsureSystemDatabaseExists, above, may already have created the database).
	if err := database.RequireServerVersion(db, database.MinServerVersionNum); err != nil {
		_ = db.Close()
		return err
	}

	// Under DB_EXPECT_EXISTING, before the schema and the root users are written to it.
	if a.config.Database.ExpectExisting {
		if err := database.RequireExistingInstallation(db, a.config.Database.DBName); err != nil {
			_ = db.Close()
			return err
		}
	}

	// Initialize database schema if needed
	if err := database.InitializeDatabase(db, a.config.RootEmails()); err != nil {
		_ = db.Close()
		return fmt.Errorf("failed to initialize database schema: %w", err)
	}

	// Run migrations separately
	migrationManager := migrations.NewManager(a.logger)
	ctx := context.Background()
	if err := migrationManager.RunMigrations(ctx, a.config, db); err != nil {
		// Check if this is a restart-required signal
		if errors.Is(err, migrations.ErrRestartRequired) {
			a.logger.WithField("reason", err.Error()).Info("Server restart required to reload configuration")
			a.logger.Info("Closing database connection and exiting for restart...")

			// Close database connection before exit
			if closeErr := db.Close(); closeErr != nil {
				a.logger.WithField("error", closeErr).Warn("Error closing database during restart")
			}

			// Give logs time to flush
			time.Sleep(200 * time.Millisecond)

			// Exit to trigger process manager restart (Air, systemd, Docker, etc.)
			a.logger.Info("Exiting now - process manager should restart the server")
			os.Exit(0)
		}
		_ = db.Close()
		return fmt.Errorf("failed to run migrations: %w", err)
	}

	a.db = db

	// Initialize connection manager singleton
	// This will configure the system DB pool settings appropriately
	if err := pkgDatabase.InitializeConnectionManager(a.config, db); err != nil {
		_ = db.Close()
		return fmt.Errorf("failed to initialize connection manager: %w", err)
	}

	a.logger.WithField("max_connections", a.config.Database.MaxConnections).
		WithField("max_connections_per_db", a.config.Database.MaxConnectionsPerDB).
		Info("Connection manager initialized")

	// Last: only once the migrations are applied and nothing below can fail and close db.
	a.startEmptyWorkspaceRepair(migrationManager.InitializeEmptyWorkspaces, db)

	return nil
	// codecov:ignore:end
}

// storedDataOpens reports whether key opens the data stored under the instance key: the
// key of at least one workspace or, when none is stored, at least one encrypted setting or,
// when none is stored either, at least one active authenticator secret.
// Nothing stored opens with any key. refusal says what the key does not open, for an
// error that starts with the variable.
func (a *App) storedDataOpens(ctx context.Context, key string) (opens bool, refusal string, err error) {
	opens, examined, err := repository.SecretKeyOpensAWorkspace(ctx, a.db, key)
	if err != nil || examined > 1 {
		return opens, fmt.Sprintf("opens none of the %d workspaces stored in the database", examined), err
	}
	if examined == 1 {
		return opens, "does not open the workspace stored in the database", nil
	}
	opens, tried, err := repository.SecretKeyOpensASetting(ctx, a.db, key)
	if err != nil || len(tried) > 0 {
		return opens, fmt.Sprintf("opens none of the system settings stored in the database (%s), and no "+
			"workspace is stored", strings.Join(tried, ", ")), err
	}
	// No workspace and no encrypted setting: the authenticator secrets of two-factor
	// authentication are then the data under the key.
	opens, examined, err = repository.SecretKeyOpensAUserTOTP(ctx, a.db, key)
	if examined == 1 {
		return opens, "does not open the authenticator secret stored in the database, and no workspace or " +
			"encrypted system setting is stored", err
	}
	return opens, fmt.Sprintf("opens none of the %d authenticator secrets stored in the database, and no "+
		"workspace or encrypted system setting is stored", examined), err
}

// checkSingleSecretKey refuses a single key that opens none of the stored workspace
// keys, as every workspace load would fail on it, or, with no workspace, none of the
// encrypted settings, which would be dropped, or, with neither, none of the authenticator
// secrets, which would lock out every enrolled person. A single key is used as written, so this
// is also where quotes or a newline kept around the key show.
func (a *App) checkSingleSecretKey(key, variable string) error {
	ctx := context.Background()
	opens, refusal, err := a.storedDataOpens(ctx, key)
	if err != nil {
		return fmt.Errorf("failed to check %s against the stored data: %w", variable, err)
	}
	if opens {
		return nil
	}
	hint, err := a.keyHint(ctx, key, variable)
	if err != nil {
		return err
	}
	if hint != "" {
		return fmt.Errorf("%s %s, but %s", variable, refusal, hint)
	}
	return fmt.Errorf("%s %s, so Notifuse cannot read its data. %s", variable, refusal,
		config.StoredDataRemedy(variable))
}

// keyHint tries the other forms config.KeyHint names for key against the stored data,
// stopping at the first database failure, which it returns as one.
func (a *App) keyHint(ctx context.Context, key, variable string) (string, error) {
	var probeErr error
	hint := config.KeyHint(key, variable, func(candidate string) bool {
		if probeErr != nil {
			return false
		}
		opens, _, err := a.storedDataOpens(ctx, candidate)
		probeErr = err
		return err == nil && opens
	})
	if probeErr != nil {
		return "", fmt.Errorf("failed to check %s against the stored data: %w", variable, probeErr)
	}
	return hint, nil
}

// warnUnopenedSettings names the system settings no key of variable opens: loading the
// settings skips them, so Notifuse starts without them.
func (a *App) warnUnopenedSettings(settings []string, variable string) {
	if len(settings) == 0 {
		return
	}
	a.logger.WithField("settings", settings).Warn(fmt.Sprintf("These system settings were left as they are: "+
		"no key in %s opens them, so Notifuse starts without them. To keep them, set %s to the key they are "+
		"encrypted with, or list that key after the first one", variable, variable))
}

// warnUnopenedAuthenticatorSecrets names the people whose authenticator secret no key of
// variable opens, and counts the setups dropped for the same reason.
func (a *App) warnUnopenedAuthenticatorSecrets(result repository.SecretKeyRotationResult, variable string) {
	if len(result.UnopenedTOTPUsers) > 0 {
		a.logger.WithField("user_ids", result.UnopenedTOTPUsers).Warn(fmt.Sprintf("No key in %s opens the "+
			"authenticator secret of these users, so they cannot pass their second factor: list the key it is "+
			"encrypted with after the first one, or have the root user reset their two-factor authentication", variable))
	}
	if result.DroppedTOTPSetups > 0 {
		a.logger.WithField("setups", result.DroppedTOTPSetups).Warn(fmt.Sprintf("Two-factor setups in progress "+
			"were dropped: no key in %s opens their secret. Those people start the setup again", variable))
	}
}

// InitSecretKey brings the stored data under the first key of a SECRET_KEY that is a
// list: what the other keys open is re-encrypted with it. A single key is only checked
// against the stored data. It runs after the migrations, before the services start, so
// keys that cannot open the data stop the start rather than every later workspace load.
func (a *App) InitSecretKey() error {
	security := a.config.Security
	variable := security.KeyVariable
	if variable == "" {
		variable = "SECRET_KEY"
	}
	if !security.SecretKeyIsList {
		if err := a.checkSingleSecretKey(security.SecretKey, variable); err != nil {
			return err
		}
		a.warnUnopenedSettings(a.config.UnopenedSettings, variable)
		return nil
	}

	// One instance re-encrypts at a time, and rows other sessions hold are waited for:
	// said first, so a start that waits shows what for.
	a.logger.Info(fmt.Sprintf("Bringing the stored data under the first key of %s; this waits for any other "+
		"instance doing the same and for open transactions on workspaces, settings and authenticator secrets", variable))
	result, err := repository.RotateSecretKey(context.Background(), a.db, security.SecretKey, security.PreviousSecretKeys)
	if err != nil && !errors.Is(err, pkgCrypto.ErrUndecryptable) {
		return fmt.Errorf("failed to bring the stored data under the first key of %s: %w", variable, err)
	}
	if err != nil && len(security.PreviousSecretKeys) == 0 {
		// A list of one is a key whose commas were doubled, which docker --env-file may
		// have kept in quotes before 42.0, as for a single key.
		hint, probeErr := a.keyHint(context.Background(), security.SecretKey, variable)
		if probeErr != nil {
			return probeErr
		}
		if hint != "" {
			return fmt.Errorf("%s opens no value stored in the database (%w). Nothing was changed. But %s",
				variable, err, hint)
		}
	}
	if err != nil {
		return fmt.Errorf("no key listed in %s opens a value stored in the database (%w). Nothing was "+
			"changed. List the key the data is encrypted with after the new one, and write each comma inside a "+
			"key twice", variable, err)
	}

	a.warnUnopenedSettings(result.UnopenedSettings, variable)
	a.warnUnopenedAuthenticatorSecrets(result, variable)
	if len(security.PreviousSecretKeys) == 0 {
		a.logger.Info("The stored data opens with " + variable)
		return nil
	}
	// A later start with the same list, or an instance that waited for the one that
	// re-encrypted, finds nothing left to do.
	message := "Stored data re-encrypted with the first key of %[1]s; once every instance runs with this %[1]s, " +
		"set the first key alone"
	if result.Workspaces == 0 && result.Settings == 0 && result.UserTOTPs == 0 {
		message = "Nothing left to re-encrypt: the stored data already opens with the first key of %[1]s; once " +
			"every instance runs with this %[1]s, set the first key alone"
	}
	// An authenticator secret no key opens stays as it is: that person needs a reset by the root
	// user (warnUnopenedAuthenticatorSecrets named them), and the key it may be under must not
	// be dropped before. Settings no key opens are leftovers nothing reads (warnUnopenedSettings).
	if len(result.UnopenedTOTPUsers) > 0 {
		message = "Stored data brought under the first key of %[1]s, except the authenticator secrets named " +
			"above; reset their two-factor authentication, or find the key they are under, before you set the " +
			"first key alone"
	}
	a.logger.WithFields(map[string]interface{}{
		"workspaces":            result.Workspaces,
		"settings":              result.Settings,
		"authenticator_secrets": result.UserTOTPs,
	}).Info(fmt.Sprintf(message, variable))
	return nil
}

// InitMailer initializes the mailer service
// This method can be called multiple times to reinitialize the mailer with updated configuration
func (a *App) InitMailer() error {
	// Always initialize/reinitialize the mailer
	// This allows config changes (e.g., after setup wizard) to take effect

	if a.config.IsDevelopment() {
		// Use console mailer in development
		a.mailer = mailer.NewConsoleMailerWithBrand(a.brandName)
		a.logger.Info("Using console mailer for development")
	} else {
		// Use SMTP mailer in production
		mailerConfig := &mailer.Config{
			SMTPHost:     a.config.SMTP.Host,
			SMTPPort:     a.config.SMTP.Port,
			SMTPUsername: a.config.SMTP.Username,
			SMTPPassword: a.config.SMTP.Password,
			FromEmail:    a.config.SMTP.FromEmail,
			FromName:     a.config.SMTP.FromName,
			APIEndpoint:  a.config.APIEndpoint,
			UseTLS:       a.config.SMTP.UseTLS,
			EHLOHostname: a.config.SMTP.EHLOHostname,
			BrandName:    a.brandName,
		}

		a.mailer = mailer.NewSMTPMailer(mailerConfig)
		a.logger.Info("Using SMTP mailer for production")
	}

	return nil
}

// brandName is the name system emails print where they would print Notifuse. The mailer is
// built before the services, so it reads the branding service at each send rather than
// receiving it; until the service exists, the answer is the Notifuse name.
func (a *App) brandName() string {
	return a.brandingService.Name()
}

// brandIdentity is the identity the instance shows now, read at each call like brandName.
func (a *App) brandIdentity() branding.Resolved {
	return a.brandingService.Effective()
}

// InitRepositories initializes all repositories
func (a *App) InitRepositories() error {
	if a.db == nil {
		return fmt.Errorf("database must be initialized before repositories")
	}

	// Get connection manager
	connManager, err := pkgDatabase.GetConnectionManager()
	if err != nil {
		return fmt.Errorf("failed to get connection manager: %w", err)
	}

	a.userRepo = repository.NewUserRepository(a.db)
	a.fedRepo = repository.NewFederatedIdentityRepository(a.db)
	a.taskRepo = repository.NewTaskRepository(a.db)
	a.authRepo = repository.NewSQLAuthRepository(a.db)
	a.systemTx = repository.NewSystemTxRunner(a.db)
	a.twoFactorRepo = repository.NewTwoFactorRepository()
	a.authTxRepo = repository.NewAuthTxRepository()
	a.invitationTxRepo = repository.NewInvitationTxRepository()
	a.settingRepo = repository.NewSQLSettingRepository(a.db)
	a.auditLogRepo = repository.NewAuditLogRepository(a.db)
	a.oauthRepo = repository.NewOAuthRepository(a.db)
	a.workspaceRepo = repository.NewWorkspaceRepository(a.db, &a.config.Database, a.config.Security.SecretKey, connManager)
	a.contactRepo = repository.NewContactRepository(a.workspaceRepo)
	a.listRepo = repository.NewListRepository(a.workspaceRepo)
	a.contactListRepo = repository.NewContactListRepository(a.workspaceRepo)
	a.templateRepo = repository.NewTemplateRepository(a.workspaceRepo)
	a.broadcastRepo = repository.NewBroadcastRepository(a.workspaceRepo)
	a.transactionalNotificationRepo = repository.NewTransactionalNotificationRepository(a.workspaceRepo)
	a.messageHistoryRepo = repository.NewMessageHistoryRepository(a.workspaceRepo)
	a.inboundWebhookEventRepo = repository.NewInboundWebhookEventRepository(a.workspaceRepo)
	a.telemetryRepo = repository.NewTelemetryRepository(a.workspaceRepo, a.logger)
	a.analyticsRepo = repository.NewAnalyticsRepository(a.workspaceRepo, a.logger, a.config.AnalyticsWorkMem)
	a.webAnalyticsRepo = repository.NewWebAnalyticsRepository(a.workspaceRepo, a.logger)
	a.contactTimelineRepo = repository.NewContactTimelineRepository(a.workspaceRepo)
	a.segmentRepo = repository.NewSegmentRepository(a.workspaceRepo)
	a.contactSegmentQueueRepo = repository.NewContactSegmentQueueRepository(a.workspaceRepo)
	a.blogCategoryRepo = repository.NewBlogCategoryRepository(a.workspaceRepo)
	a.blogPostRepo = repository.NewBlogPostRepository(a.workspaceRepo)
	a.blogThemeRepo = repository.NewBlogThemeRepository(a.workspaceRepo)
	a.customEventRepo = repository.NewCustomEventRepository(a.workspaceRepo)
	a.annotationRepo = repository.NewAnnotationRepository(a.workspaceRepo)
	a.webhookSubscriptionRepo = repository.NewWebhookSubscriptionRepository(a.workspaceRepo)
	a.webhookDeliveryRepo = repository.NewWebhookDeliveryRepository(a.workspaceRepo, a.logger)
	a.contactErasureRepo = repository.NewContactErasureRepository(a.workspaceRepo)
	a.contactEngagementRepo = repository.NewContactEngagementRepository(a.workspaceRepo)
	a.engagementRecorder = service.NewEngagementRecorder(a.contactEngagementRepo, a.logger)

	// Create trigger generator for automation repository
	queryBuilder := service.NewQueryBuilder()
	triggerGenerator := service.NewAutomationTriggerGenerator(queryBuilder)
	a.automationRepo = repository.NewAutomationRepository(a.workspaceRepo, triggerGenerator)

	// Initialize email queue repository
	a.emailQueueRepo = repository.NewEmailQueueRepository(a.workspaceRepo)

	// The setting service is built in InitServices, once the licence service exists: it gates
	// instance branding writes.

	return nil
}

// instanceBrandingLoadTimeout bounds the read of the stored brand at startup.
const instanceBrandingLoadTimeout = 5 * time.Second

// loadInstanceBranding reads the stored brand once, for the life of the process: a save of the
// settings restarts the process, so the snapshot never goes stale. A database error stops the
// start. A stored value that is not valid is logged and replaced by the Notifuse identity for
// every public surface, while settings.get and settings.update keep reporting it as an error,
// so a save can never overwrite it without anyone noticing.
func (a *App) loadInstanceBranding() error {
	ctx, cancel := context.WithTimeout(context.Background(), instanceBrandingLoadTimeout)
	defer cancel()

	stored, err := a.settingService.GetInstanceBranding(ctx)
	switch {
	case errors.Is(err, branding.ErrInvalidStored):
		a.logger.WithField("error", err.Error()).Error("The stored instance branding is invalid and is not shown: the console shows the Notifuse identity until the instance_branding setting is repaired")
		stored = branding.Branding{}
	case err != nil:
		return fmt.Errorf("failed to load the instance branding: %w", err)
	}
	a.brandingService = service.NewBrandingService(stored, a.licenseService)
	return nil
}

// InitServices initializes all application services
func (a *App) InitServices() error {
	// Initialize event bus first
	a.eventBus = domain.NewInMemoryEventBus()

	// Licence entitlements, built before every other service so that any of them can be
	// handed the provider. It reads its key from the settings repository (built in
	// InitRepositories) or from NOTIFUSE_LICENSE_KEY, and every failure — no key, a key
	// that does not verify, a database that is down — leaves the deployment on the free
	// tier rather than failing this call.
	//
	// OIDCEnabled is the RESOLVED flag, which config/oidc.go decides env-wins-else-database.
	// A deployment that switched SSO on from the console has no environment variable to read.
	// Nothing gates on it — the SSO gate lives in OIDCService.IsEnabled — but the startup
	// line has to be able to say "SSO is on and the licence does not cover it", which is the
	// one licence state that is otherwise invisible.
	a.licenseService = service.NewLicenseService(service.LicenseServiceConfig{
		SettingRepo: a.settingRepo,
		EnvKey:      a.config.LicenseKey,
		OIDCEnabled: a.config.OIDC.Enabled,
		Logger:      a.logger,
	})

	if a.settingRepo == nil {
		return fmt.Errorf("repositories must be initialized before services: the setting repository is missing")
	}
	a.settingService = service.NewSettingService(a.settingRepo, a.licenseService)
	if err := a.loadInstanceBranding(); err != nil {
		return err
	}

	// Initialize auth service with JWT secret provider callback
	// Secret is loaded on-demand, so this never fails
	a.authService = service.NewAuthService(service.AuthServiceConfig{
		Repository:          a.authRepo,
		WorkspaceRepository: a.workspaceRepo,
		GetSecret: func() (secret []byte, err error) {
			// Return current JWT secret from config
			// This will be nil before setup, or loaded from env/database after setup
			if len(a.config.Security.JWTSecret) == 0 {
				return nil, fmt.Errorf("system setup not completed or SECRET_KEY not configured")
			}
			return a.config.Security.JWTSecret, nil
		},
		Logger:           a.logger,
		IsRootEmail:      a.config.IsRootEmail,
		RequireTwoFactor: a.config.RequireTwoFactor,
	})

	// The audit recorder, built right after the licence and the auth service:
	// the middleware records through it, the purge worker deletes through it,
	// and the licence provider is the one thing that decides whether a row is
	// written (G6 in the ledger on internal/domain/license.go).
	a.auditLogService = service.NewAuditLogService(service.AuditLogServiceConfig{
		Repo:          a.auditLogRepo,
		AuthService:   a.authService,
		UserRepo:      a.userRepo,
		WorkspaceRepo: a.workspaceRepo,
		SettingRepo:   a.settingRepo,
		Entitlements:  a.licenseService,
		IsRootEmail:   a.config.IsRootEmail,
		Logger:        a.logger,
	})
	a.auditLogService.Init(context.Background())
	a.auditLogPurgeWorker = service.NewAuditLogPurgeWorker(a.auditLogService, a.logger)
	a.dataRetentionWorker = service.NewDataRetentionWorker(a.workspaceRepo, a.contactErasureRepo, a.logger)

	var err error

	// Initialize global rate limiter with namespace support
	a.rateLimiter = ratelimiter.NewRateLimiter()

	// Configure policies for different use cases
	a.rateLimiter.SetPolicy("signin", 5, 5*time.Minute)              // Strict auth
	a.rateLimiter.SetPolicy("verify", 5, 5*time.Minute)              // Strict auth
	a.rateLimiter.SetPolicy("smtp", 5, 1*time.Minute)                // SMTP bridge
	a.rateLimiter.SetPolicy("subscribe:email", 10, 1*time.Minute)    // Public subscribe by email
	a.rateLimiter.SetPolicy("subscribe:ip", 50, 1*time.Minute)       // Public subscribe by IP
	a.rateLimiter.SetPolicy("preferences:email", 20, 1*time.Minute)  // Public preferences by email
	a.rateLimiter.SetPolicy("preferences:ip", 100, 1*time.Minute)    // Public preferences by IP
	a.rateLimiter.SetPolicy("wa_identify:email", 120, 1*time.Minute) // Identified beats per contact (heartbeat is 10-30s)
	a.rateLimiter.SetPolicy("wa_identify:ip", 600, 1*time.Minute)    // Identified beats per source IP (offices share one)
	// Contact creation through /track, per workspace. The two limits above bound
	// how often ONE address beats, which a caller minting a fresh address per
	// request never trips, so this is the only bound on contact-list growth from a
	// leaked workspace secret. Generous because exceeding it only drops the
	// identity for that beat: the SDK beats again in 10-30s, so a legitimate burst
	// drains over the following minutes instead of being lost.
	a.rateLimiter.SetPolicy("wa_identify:create", 300, 1*time.Minute)
	a.rateLimiter.SetPolicy("inbound:ip", 240, 1*time.Minute)        // Public inbound replies by source IP (generous; providers share IPs)
	a.rateLimiter.SetPolicy("inbound:workspace", 120, 1*time.Minute) // Public inbound replies by workspace
	// The events of the email providers, once the sending engine receives them.
	a.rateLimiter.SetPolicy(httpHandler.WebhookIPRateLimitNamespace, 500, time.Second)
	a.rateLimiter.SetPolicy(httpHandler.WebhookWorkspaceRateLimitNamespace, 500, time.Second)
	// Web version of emails (/v/): by address, generous because readers behind one proxy
	// share it, and per message once the token verifies, the bound a client cannot vary.
	a.rateLimiter.SetPolicy(httpHandler.WebVersionIPPolicy, 300, 1*time.Minute)
	a.rateLimiter.SetPolicy(httpHandler.WebVersionMessagePolicy, 30, 1*time.Minute)
	// OIDC policies are registered UNCONDITIONALLY (even when OIDC is disabled):
	// RateLimiter.Allow fails closed on an unknown namespace, so enabling OIDC at
	// runtime (settings drawer → graceful restart) must not 429 every request.
	a.rateLimiter.SetPolicy("oidc:start", 10, 1*time.Minute)    // start an SSO redirect, by IP
	a.rateLimiter.SetPolicy("oidc:callback", 10, 1*time.Minute) // IdP callbacks, by IP
	a.rateLimiter.SetPolicy("oidc:exchange", 10, 1*time.Minute) // one-time-code exchange, by IP
	// Second-factor codes, by IP. Only damps noise: the address can be forged, and the
	// failure counters stored on the account are the protection.
	a.rateLimiter.SetPolicy(httpHandler.TwoFactorVerifyPolicy, 20, 1*time.Minute)
	// MCP, registered whether MCP_ENABLED is on or not, for the same reason. The
	// first two are per API key: every call (tools/list included), then the calls
	// that send or change what sends emit. The third is per IP, for requests whose
	// credential fails, and bounds the lookups an invalid key can cause.
	a.rateLimiter.SetPolicy(mcpserver.RateLimitNamespace, 120, 1*time.Minute)
	a.rateLimiter.SetPolicy(mcpserver.SendRateLimitNamespace, 30, 1*time.Minute)
	a.rateLimiter.SetPolicy(httpHandler.MCPAuthFailRateLimitNamespace, 60, 1*time.Minute)
	// The OAuth authorization server of /mcp, per IP but the last. Hosted clients
	// share their egress addresses, so the per-IP limits are generous; the token
	// endpoint is also limited per presented code or refresh token.
	a.rateLimiter.SetPolicy(httpHandler.OAuthAuthorizeRateLimitNamespace, 30, 1*time.Minute)
	a.rateLimiter.SetPolicy(httpHandler.OAuthApproveRateLimitNamespace, 20, 1*time.Minute)
	a.rateLimiter.SetPolicy(httpHandler.OAuthTokenIPRateLimitNamespace, 600, 1*time.Minute)
	a.rateLimiter.SetPolicy(httpHandler.OAuthTokenCredentialRateLimitNamespace, 10, 1*time.Minute)

	// Initialize user service
	userServiceConfig := service.UserServiceConfig{
		Repository:    a.userRepo,
		AuthService:   a.authService,
		EmailSender:   a.mailer,
		SessionExpiry: 30 * 24 * time.Hour, // 30 days
		IsProduction:  a.config.IsProduction(),
		Logger:        a.logger,
		Tracer:        tracing.GetTracer(),
		RateLimiter:   a.rateLimiter, // Pass global rate limiter
		SecretKey:     a.config.Security.SecretKey,
		RootEmail:     a.config.RootEmail,
		Tx:            a.systemTx,
		AuthTx:        a.authTxRepo,
		TwoFactorRepo: a.twoFactorRepo,
	}

	a.userService, err = service.NewUserService(userServiceConfig)
	if err != nil {
		return fmt.Errorf("failed to initialize user service: %w", err)
	}

	a.twoFactorService = service.NewTwoFactorService(service.TwoFactorServiceConfig{
		Tx:               a.systemTx,
		Repo:             a.twoFactorRepo,
		AuthTx:           a.authTxRepo,
		InvitationTx:     a.invitationTxRepo,
		Users:            a.userRepo,
		AuthService:      a.authService,
		Mailer:           a.mailer,
		Logger:           a.logger,
		SecretKey:        a.config.Security.SecretKey,
		PreviousKeys:     a.config.Security.PreviousSecretKeys,
		RequireTwoFactor: a.config.RequireTwoFactor,
		IsRootEmail:      a.config.IsRootEmail,
		MaxUsers:         a.config.MaxUsers,
		// The brand name for new enrolments; read at each enrolment, like the mailer's.
		Issuer: a.brandName,
	})

	// Initialize setup service with environment config from config loader
	// Config tracks which values came from actual env vars (not database, not generated)
	rootEmail, apiEndpoint, smtpHost, smtpUsername, smtpPassword, smtpFromEmail, smtpFromName, smtpPort, smtpUseTLS, smtpBridgeEnabled, smtpBridgeDomain, smtpBridgeTLSCertBase64, smtpBridgeTLSKeyBase64, smtpBridgePort := a.config.GetEnvValues()
	envConfig := &service.EnvironmentConfig{
		RootEmail:               rootEmail,
		APIEndpoint:             apiEndpoint,
		SMTPHost:                smtpHost,
		SMTPPort:                smtpPort,
		SMTPUsername:            smtpUsername,
		SMTPPassword:            smtpPassword,
		SMTPFromEmail:           smtpFromEmail,
		SMTPFromName:            smtpFromName,
		SMTPUseTLS:              smtpUseTLS,
		SMTPEHLOHostname:        a.config.EnvValues.SMTPEHLOHostname,
		SMTPBridgeEnabled:       smtpBridgeEnabled,
		SMTPBridgeDomain:        smtpBridgeDomain,
		SMTPBridgePort:          smtpBridgePort,
		SMTPBridgeTLSCertBase64: smtpBridgeTLSCertBase64,
		SMTPBridgeTLSKeyBase64:  smtpBridgeTLSKeyBase64,

		OIDCEnabled:         a.config.EnvValues.OIDCEnabled,
		OIDCIssuerURL:       a.config.EnvValues.OIDCIssuerURL,
		OIDCClientID:        a.config.EnvValues.OIDCClientID,
		OIDCClientSecret:    a.config.EnvValues.OIDCClientSecret,
		OIDCRedirectURI:     a.config.EnvValues.OIDCRedirectURI,
		OIDCScopes:          a.config.EnvValues.OIDCScopes,
		OIDCButtonLabel:     a.config.EnvValues.OIDCButtonLabel,
		OIDCAutoCreateUsers: a.config.EnvValues.OIDCAutoCreateUsers,
		OIDCAllowedDomains:  a.config.EnvValues.OIDCAllowedDomains,

		Telemetry:       a.config.EnvValues.Telemetry,
		CheckForUpdates: a.config.EnvValues.CheckForUpdates,
	}

	a.setupService = service.NewSetupService(
		a.settingService,
		a.userService,
		a.userRepo,
		a.logger,
		a.config.Security.SecretKey,
		nil, // No callback needed - server restarts after setup
		envConfig,
	)

	// OIDC service (second session-minter alongside magic-code). Always constructed;
	// IsEnabled() gates everything, and provider init is lazy + self-healing, so this
	// is cheap even when OIDC is disabled. The exchange-code store is process-local:
	// a code minted on one replica cannot be redeemed on another, so multi-replica
	// deployments need sticky sessions until a DB-backed store replaces it.
	// The argument is the background CLEANUP interval, not the code lifetime — each
	// entry carries its own TTL from oidcExchangeTTL at Set time.
	a.oidcExchangeCache = cache.NewInMemoryCache(30 * time.Second)
	a.oidcService = service.NewOIDCService(service.OIDCServiceConfig{
		UserRepo:              a.userRepo,
		FederatedIdentityRepo: a.fedRepo,
		AuthService:           a.authService,
		OIDCConfig:            a.config.OIDC,
		SessionExpiry:         30 * 24 * time.Hour, // match UserService session lifetime
		RateLimiter:           a.rateLimiter,
		ExchangeCache:         a.oidcExchangeCache,
		SecretKey:             a.config.Security.SecretKey,
		// Case-INSENSITIVE root matcher: the IdP-asserted email casing may differ from
		// the configured ROOT_EMAIL, and a case-sensitive miss would silently disable
		// the root-account privilege-escalation guard in resolveOrProvisionUser.
		IsRootEmail:  a.config.IsRootEmailInsensitive,
		IsProduction: a.config.IsProduction(),
		// The SSO gate. IsEnabled() answers "switched on AND licensed for", which is what
		// makes the sign-in button appear and disappear with the licence rather than with
		// a restart. Leaving this field out compiles and passes every unit test while SSO
		// runs unlicensed — app_license_wiring_test.go is what notices.
		Entitlements: a.licenseService,
		// Lets a pending workspace invitation provision an SSO account, and lets SSO refuse a
		// provider that is not authoritative for an invited address. Leaving it out WIDENS
		// access (see OIDCServiceConfig.Invitations); TestAppWiresPendingInvitationsIntoSSO
		// is what notices.
		Invitations: a.workspaceRepo,
		Logger:      a.logger,
	})

	// Initialize template service
	a.templateService = service.NewTemplateService(
		a.templateRepo,
		a.workspaceRepo,
		a.authService,
		a.logger,
		a.config.APIEndpoint,
		// G5, the template-translations gate. Required and positional; omitting it does not
		// compile, and app_license_wiring_test.go catches a nil passed to satisfy it.
		a.licenseService,
	)

	// Initialize template block service
	a.templateBlockService = service.NewTemplateBlockService(
		a.workspaceRepo,
		a.authService,
		a.logger,
	)

	// Initialize contact service
	a.contactService = service.NewContactService(
		a.contactRepo,
		a.workspaceRepo,
		a.authService,
		a.messageHistoryRepo,
		a.inboundWebhookEventRepo,
		a.contactListRepo,
		a.contactTimelineRepo,
		a.webAnalyticsRepo,
		a.emailQueueRepo,
		a.customEventRepo,
		a.segmentRepo,
		a.contactSegmentQueueRepo,
		a.logger,
	)
	a.contactService.SetErasureRepository(a.contactErasureRepo)
	companyRepo := repository.NewCompanyRepository(a.workspaceRepo)
	contactCompanyRepo := repository.NewContactCompanyRepository(a.workspaceRepo)
	// Reads the companies templates show (contact.company, contact.companies) on every send path
	templateCompanyReader := repository.NewTemplateCompanyRepository(a.workspaceRepo)
	a.contactService.SetCompanyRepositories(companyRepo, contactCompanyRepo)
	a.companyService = service.NewCompanyService(companyRepo, contactCompanyRepo, a.authService, a.logger)

	// Data retention: the policies, their daily run (from the Lot 0 worker) and the
	// erasure of the history of the contacts it deletes. Only the saves ask the licence (G7).
	a.dataRetentionService = service.NewDataRetentionService(
		a.workspaceRepo,
		a.settingRepo,
		repository.NewDataRetentionRepository(a.workspaceRepo),
		a.contactService,
		a.authService,
		a.mailer,
		a.auditLogService,
		a.licenseService,
		a.logger,
	)
	a.dataRetentionWorker.SetRunner(a.dataRetentionService)
	a.dataRetentionService.SetTaskRepository(a.taskRepo)

	// Initialize contact list service
	a.contactListService = service.NewContactListService(
		a.contactListRepo,
		a.workspaceRepo,
		a.authService,
		a.contactRepo,
		a.listRepo,
		a.contactListRepo,
		a.logger,
	)

	// Initialize custom event service
	a.customEventService = service.NewCustomEventService(
		a.customEventRepo,
		a.contactRepo,
		a.authService,
		a.logger,
	)

	// Initialize annotation service
	a.annotationService = service.NewAnnotationService(
		a.annotationRepo,
		a.workspaceRepo,
		a.authService,
		a.logger,
	)
	// Subscribe here rather than later: without this the broadcast orchestrator
	// publishes its sending-started event into the void and no broadcast is ever
	// annotated, with nothing else in the system noticing.
	a.annotationService.RegisterWithEventBus(a.eventBus)

	// Initialize http client
	httpClient := &http.Client{
		Timeout: 10 * time.Second,
	}

	// Wrap HTTP client with tracing if enabled
	if a.config.Tracing.Enabled {
		httpClient = tracing.WrapHTTPClient(httpClient)
		a.logger.Info("HTTP client wrapped with OpenCensus tracing")
	}

	// Initialize email provider services
	a.postmarkService = service.NewPostmarkService(httpClient, a.authService, a.logger)
	a.mailgunService = service.NewMailgunService(httpClient, a.authService, a.logger, a.config.WebhookEndpoint)
	a.mailjetService = service.NewMailjetService(httpClient, a.authService, a.logger)
	a.sparkPostService = service.NewSparkPostService(httpClient, a.authService, a.logger)
	a.sesService = service.NewSESService(a.authService, a.logger)
	a.sesDiscoveryService = service.NewSESDiscoveryService(a.workspaceRepo, a.authService, a.sesService, a.logger, a.licenseService)
	a.sendGridService = service.NewSendGridService(httpClient, a.authService, a.logger)

	// Initialize email service
	a.emailService = service.NewEmailService(
		a.logger,
		a.authService,
		a.config.Security.SecretKey,
		a.config.IsDemo(),
		a.workspaceRepo,
		a.templateRepo,
		a.templateService,
		a.messageHistoryRepo,
		httpClient,
		a.config.WebhookEndpoint,
		a.config.APIEndpoint,
		templateCompanyReader,
	)
	a.emailService.SetEngagementRecorder(a.engagementRecorder)
	// The provider test email names the instance brand, read at each send.
	a.emailService.SetBrandName(a.brandName)

	// DKIM: one key store, shared by the sends that sign and the service and worker
	// that change the keys, so a change is seen by the next send on this instance.
	a.dkimKeyStore = service.NewDKIMKeyStore(a.workspaceRepo, a.config.Security.SecretKey)
	a.emailService.SetDKIMKeyStore(a.dkimKeyStore)
	a.dkimService = service.NewDKIMService(a.workspaceRepo, a.authService, a.dkimKeyStore, a.dkimResolver, a.config.Security.SecretKey, a.logger)
	a.dkimVerificationWorker = service.NewDKIMVerificationWorker(a.workspaceRepo, a.db, a.dkimResolver, a.dkimKeyStore, a.logger)

	// Initialize webhook registration service
	a.webhookRegistrationService = service.NewWebhookRegistrationService(
		a.workspaceRepo,
		a.authService,
		a.postmarkService,
		a.mailgunService,
		a.mailjetService,
		a.sparkPostService,
		a.sesService,
		a.sendGridService,
		a.logger,
		a.config.WebhookEndpoint,
	)

	// Initialize list service after webhook registration service
	a.listService = service.NewListService(
		a.listRepo,
		a.workspaceRepo,
		a.contactListRepo,
		a.contactRepo,
		a.messageHistoryRepo,
		a.authService,
		a.emailService,
		a.logger,
		a.config.APIEndpoint,
		a.blogCache,
	)
	a.listService.SetEngagementRecorder(a.engagementRecorder)
	a.turnstileService = service.NewTurnstileService(nil, a.turnstileVerifyURL, a.logger)
	a.listService.SetBotProtectionVerifier(a.turnstileService)

	// Initialize DNS verification service (before workspace service)
	a.dnsVerificationService = service.NewDNSVerificationService(
		a.logger,
		a.config.APIEndpoint, // Expected CNAME target
	)

	// Initialize task service
	a.taskService = service.NewTaskService(a.taskRepo, a.settingRepo, a.logger, a.authService, a.config.APIEndpoint)

	// Configure autoExecuteImmediate based on TaskScheduler.Enabled
	// If task scheduler is disabled (e.g., in tests), also disable background task execution
	a.taskService.SetAutoExecuteImmediate(a.config.TaskScheduler.Enabled)
	a.taskService.SetSendNowDelay(a.config.TaskScheduler.SendNowDelay)
	a.taskService.SetRestorePermanentTasks(!a.config.TaskScheduler.SkipPermanentTaskRestore)

	// Execution mode is coupled to the internal scheduler: when this instance runs its own
	// scheduler it executes due tasks in-process, instead of dispatching over HTTP to its own
	// public ingress (which fails in single-pod-per-tenant topologies). When the scheduler is
	// disabled (scale-out + external cron), HTTP dispatch is kept for fan-out across replicas.
	a.taskService.SetDirectExecution(a.config.TaskScheduler.Enabled)

	// The dispatcher signs its calls to /api/tasks.execute, which the handler
	// verifies with the same key — the endpoint has no session to authenticate.
	a.taskService.SetSecretKey(a.config.Security.SecretKey)

	// Runs started outside the task scheduler ("send now", a winner selection, a resume,
	// /api/cron, tasks.execute) stop with the app, and Shutdown waits for them.
	a.taskService.SetShutdownContext(a.shutdownCtx)

	// Initialize transactional notification service
	a.transactionalNotificationService = service.NewTransactionalNotificationService(
		a.transactionalNotificationRepo,
		a.messageHistoryRepo,
		a.templateService,
		a.contactService,
		a.emailService,
		a.authService,
		a.logger,
		a.workspaceRepo,
		a.listRepo,
		a.config.APIEndpoint,
	)
	a.transactionalNotificationService.SetTemplateCompanyReader(templateCompanyReader)

	a.inboundWebhookEventService = service.NewInboundWebhookEventService(
		a.inboundWebhookEventRepo,
		a.authService,
		a.logger,
		a.workspaceRepo,
		a.messageHistoryRepo,
		a.contactRepo,
		a.automationRepo,
		a.listService,
	)
	a.inboundWebhookEventService.SetEngagementRecorder(a.engagementRecorder)

	// Initialize Supabase service (before workspace service)
	a.supabaseService = service.NewSupabaseService(
		a.workspaceRepo,
		a.emailService,
		a.contactService,
		a.listRepo,
		a.contactListRepo,
		a.templateRepo,
		a.templateService,
		a.transactionalNotificationRepo,
		a.transactionalNotificationService,
		a.inboundWebhookEventRepo,
		a.logger,
	)
	// The starter templates drop Notifuse's marks while the instance shows its own brand.
	a.supabaseService.SetBranding(a.brandIdentity)

	// Initialize data feed fetcher for external data in broadcasts.
	// Uses an SSRF-protected HTTP client by default; private/loopback targets are
	// only permitted when explicitly opted in via BROADCAST_DATA_FEED_ALLOW_PRIVATE_HOSTS.
	if a.config.Broadcast.AllowPrivateDataFeedHosts {
		a.dataFeedFetcher = broadcast.NewUnsafeDataFeedFetcher(a.logger)
	} else {
		a.dataFeedFetcher = broadcast.NewDataFeedFetcher(a.logger)
	}

	// Initialize broadcast service
	a.broadcastService = service.NewBroadcastService(
		a.logger,
		a.broadcastRepo,
		a.workspaceRepo,
		a.emailService,
		a.contactRepo,
		a.templateService,
		nil,        // No taskService yet
		a.taskRepo, // Task repository
		a.authService,
		a.eventBus,           // Pass the event bus
		a.messageHistoryRepo, // Message history repository
		a.emailQueueRepo,     // Email queue for mid-flight pause/resume/cancel
		a.listService,        // List service for web publication validation
		a.dataFeedFetcher,    // Data feed fetcher for global/recipient data
		a.config.APIEndpoint, // API endpoint for tracking URLs
		templateCompanyReader,
	)

	// Create broadcast factory with refactored components
	broadcastConfig := broadcast.DefaultConfig()
	// Override default rate limit if set in config
	if a.config.Broadcast.DefaultRateLimit > 0 {
		broadcastConfig.DefaultRateLimit = a.config.Broadcast.DefaultRateLimit
	}
	broadcastFactory := broadcast.NewFactory(
		a.broadcastRepo,
		a.messageHistoryRepo,
		a.templateRepo,
		a.emailService,
		a.contactRepo,
		a.taskRepo,
		a.workspaceRepo,
		a.emailQueueRepo,
		a.dataFeedFetcher,
		a.logger,
		broadcastConfig,
		a.config.APIEndpoint,
		a.eventBus,
		true, // useQueueSender - use queue-based message sender for broadcasts
		broadcast.WithTemplateCompanyReader(templateCompanyReader),
	)

	// Register the broadcast factory with the task service
	broadcastFactory.RegisterWithTaskService(a.taskService)

	// Register task service to listen for broadcast events
	a.taskService.SubscribeToBroadcastEvents(a.eventBus)

	// Set the task service on the broadcast service
	a.broadcastService.SetTaskService(a.taskService)

	// Initialize message history service
	a.messageHistoryService = service.NewMessageHistoryService(a.messageHistoryRepo, a.workspaceRepo, a.logger, a.authService, a.emailQueueRepo)

	// Initialize notification center service
	a.notificationCenterService = service.NewNotificationCenterService(
		a.contactRepo,
		a.workspaceRepo,
		a.listRepo,
		a.messageHistoryRepo,
		a.contactListRepo,
		a.logger,
	)

	// Initialize system notification service
	a.systemNotificationService = service.NewSystemNotificationService(
		a.workspaceRepo,
		a.broadcastRepo,
		a.mailer,
		a.logger,
	)

	// Register system notification service with event bus
	a.systemNotificationService.RegisterWithEventBus(a.eventBus)

	// Initialize segment service (before demo service since it depends on it)
	a.segmentService = service.NewSegmentService(
		a.segmentRepo,
		a.workspaceRepo,
		a.taskService,
		a.authService,
		a.logger,
	)

	// Initialize blog service (before workspace service)
	a.blogService = service.NewBlogService(
		a.logger,
		a.blogCategoryRepo,
		a.blogPostRepo,
		a.blogThemeRepo,
		a.workspaceRepo,
		a.listRepo,
		a.templateRepo,
		a.authService,
		a.blogCache,
	)

	// Initialize workspace service (after all its dependencies)
	a.workspaceService = service.NewWorkspaceService(
		a.workspaceRepo,
		a.userRepo,
		a.taskRepo,
		a.logger,
		a.userService,
		a.authService,
		a.mailer,
		a.config,
		a.contactService,
		a.listService,
		a.contactListService,
		a.templateService,
		a.webhookRegistrationService,
		a.config.Security.SecretKey,
		a.supabaseService,
		a.dnsVerificationService,
		a.blogService,
		a.licenseService,
		service.WorkspaceInvitationAuth{
			Tx:            a.systemTx,
			AuthTx:        a.authTxRepo,
			TwoFactor:     a.twoFactorRepo,
			InvitationTx:  a.invitationTxRepo,
			SessionExpiry: 30 * 24 * time.Hour,
		},
	)
	a.workspaceService.SetDKIMKeyStore(a.dkimKeyStore)
	a.workspaceService.SetTurnstileSecretChecker(a.turnstileService)

	// The OAuth authorization server of /mcp: an API key behind an OAuth page.
	// It creates keys through the workspace service's rules, so it comes after it.
	a.oauthService = service.NewOAuthService(service.OAuthServiceConfig{
		Repo:        a.oauthRepo,
		Auth:        a.authService,
		Keys:        a.workspaceService,
		Workspaces:  a.workspaceRepo,
		Fetcher:     service.NewHTTPOAuthClientFetcher(),
		Recorder:    a.auditLogService,
		APIEndpoint: func() string { return a.config.APIEndpoint },
		IsRootEmail: a.config.IsRootEmail,
		Logger:      a.logger,
	})
	a.oauthWorker = service.NewOAuthWorker(a.oauthService, a.logger)

	// Initialize and register segment build processor
	segmentBuildProcessor := service.NewSegmentBuildProcessor(
		a.segmentRepo,
		a.contactRepo,
		a.taskRepo,
		a.workspaceRepo,
		a.logger,
	)
	a.taskService.RegisterProcessor(segmentBuildProcessor)

	// Initialize and register segment recompute task processor
	segmentRecomputeProcessor := service.NewSegmentRecomputeTaskProcessor(
		a.segmentRepo,
		a.taskRepo,
		a.taskService,
		a.logger,
	)
	a.taskService.RegisterProcessor(segmentRecomputeProcessor)

	// Initialize and register contact segment queue task processor. The background work on
	// companies (deletions and segment fan-out, in batches) runs in the same task.
	contactSegmentQueueProcessor, companyBackgroundWorker := a.newSegmentQueueWorkers()
	contactSegmentQueueTaskProcessor := service.NewContactSegmentQueueTaskProcessor(
		contactSegmentQueueProcessor,
		a.taskRepo,
		a.logger,
		service.WithCompanyBackgroundWorker(companyBackgroundWorker),
	)
	a.taskService.RegisterProcessor(contactSegmentQueueTaskProcessor)

	// Initialize integration sync processor for recurring integration sync tasks
	integrationSyncProcessor := service.NewIntegrationSyncProcessor(a.logger)
	// No handlers are registered yet, so this processor is dormant: the recurring
	// machinery (backoff, consecutive-error accounting, reset/trigger) is built and
	// tested, but nothing first-party drives it and only the task API can create a
	// recurring task. Register handlers here as pull-based integrations are added
	// — integrationSyncProcessor.RegisterHandler("<type>", handler).
	a.taskService.RegisterProcessor(integrationSyncProcessor)

	// Data retention: reads the engagement of existing contacts back from their history,
	// once per workspace upgraded to 45.
	a.taskService.RegisterProcessor(service.NewDataRetentionBackfillProcessor(
		a.contactEngagementRepo,
		a.taskRepo,
		a.logger,
	))

	// Attribution backfill for web analytics (rewrites historical rows after
	// rule changes).
	a.taskService.RegisterProcessor(service.NewWebAnalyticsBackfillProcessor(
		a.workspaceRepo,
		a.webAnalyticsRepo,
		a.taskRepo,
		a.logger,
	))

	// Initialize webhook subscription service (before demo service so it can create subscriptions)
	a.webhookSubscriptionService = service.NewWebhookSubscriptionService(
		a.webhookSubscriptionRepo,
		a.webhookDeliveryRepo,
		a.authService,
		a.logger,
		a.config.Webhook.AllowPrivateDeliveryHosts,
	)

	// Initialize automation service. It is built here, ahead of the demo service, because the demo
	// seeder creates its showcase automations through it — the same validated path a user's own
	// automations take.
	a.automationService = service.NewAutomationService(
		a.automationRepo,
		a.contactRepo,
		a.authService,
		a.logger,
		a.config.Webhook.AllowPrivateDeliveryHosts,
	)

	// Initialize demo service
	a.demoService = service.NewDemoService(
		a.logger,
		a.config,
		a.workspaceService,
		a.userService,
		a.contactService,
		a.listService,
		a.contactListService,
		a.templateService,
		a.emailService,
		a.broadcastService,
		a.taskService,
		a.transactionalNotificationService,
		a.inboundWebhookEventService,
		a.webhookRegistrationService,
		a.messageHistoryService,
		a.notificationCenterService,
		a.segmentService,
		a.companyService,
		a.workspaceRepo,
		a.taskRepo,
		a.messageHistoryRepo,
		a.inboundWebhookEventRepo,
		a.broadcastRepo,
		a.customEventRepo,
		a.webAnalyticsRepo,
		a.annotationRepo,
		a.webhookSubscriptionService,
		a.automationService,
		a.authService,
		a.settingRepo,
	)

	// Initialize telemetry service
	// OIDCEnabled is the RESOLVED a.config.OIDC.Enabled, which config/oidc.go decides
	// env-wins-else-database, and never a.config.EnvValues.OIDCEnabled: an installation that
	// switched SSO on from the settings drawer has no environment variable to read, and it is
	// exactly the installation this number is about.
	telemetryConfig := service.TelemetryServiceConfig{
		Enabled:       a.config.Telemetry,
		APIEndpoint:   a.config.APIEndpoint,
		WorkspaceRepo: a.workspaceRepo,
		TelemetryRepo: a.telemetryRepo,
		Logger:        a.logger,
		HTTPClient:    httpClient, // Reuse the HTTP client created above
		OIDCEnabled:   a.config.OIDC.Enabled,
		Entitlements:  a.licenseService,
	}
	a.telemetryService = service.NewTelemetryService(telemetryConfig)

	// Initialize analytics service
	a.analyticsService = service.NewAnalyticsService(
		a.analyticsRepo,
		a.authService,
		a.logger,
	)

	// Initialize contact timeline service
	a.contactTimelineService = service.NewContactTimelineService(a.contactTimelineRepo, a.contactRepo, a.authService, a.workspaceRepo, a.logger)

	// Initialize task scheduler
	a.taskScheduler = service.NewTaskScheduler(
		a.taskService,
		a.logger,
		a.config.TaskScheduler.Interval,
		a.config.TaskScheduler.MaxTasks,
	)

	// Initialize web analytics ingestion (buffer + service). The GeoIP
	// database is optional: a missing or unreadable file degrades to empty
	// geo dimensions rather than blocking startup. With no GEOIP_DB_PATH set,
	// the database shipped with Notifuse is picked up automatically.
	geoPath := geoip.ResolvePath(a.config.GeoIPDBPath)
	geoResolver, geoErr := geoip.New(geoPath)
	if geoErr != nil {
		a.logger.WithField("error", geoErr.Error()).WithField("path", geoPath).
			Error("Failed to open GeoIP database; web analytics will run without geo enrichment")
		geoResolver, _ = geoip.New("")
	} else if geoResolver.Enabled() {
		a.logger.WithField("path", geoPath).Info("GeoIP database loaded")
	}
	a.webAnalyticsBuffer = service.NewWebAnalyticsBuffer(a.webAnalyticsRepo, a.logger, service.DefaultWebAnalyticsBufferConfig())
	a.webAnalyticsBuffer.SetEngagementRecorder(a.engagementRecorder)

	// The bridge hangs off the BUFFER, never off the repository: the demo data
	// generator calls FlushBatch directly, and hooking there would bridge its
	// whole synthetic history in one shot, on a path with no say in it. The demo
	// does record its own conversions on the timeline, but explicitly and on its
	// own terms — it shares the payload builder rather than the trigger, so it
	// chooses what to write and the bridge's staleness guard keeps protecting the
	// public ingest path (see seedDemoWebGoalEvents).
	a.webAnalyticsBuffer.SetContactBridge(service.NewWebAnalyticsContactBridge(
		a.contactRepo,
		a.customEventRepo,
		a.logger,
	))
	a.webAnalyticsService = service.NewWebAnalyticsService(
		a.workspaceRepo,
		a.contactRepo,
		a.webAnalyticsBuffer,
		geoResolver,
		a.authService,
		a.taskRepo,
		a.rateLimiter,
		a.logger,
	)

	// Partition maintenance for the web analytics tables (daily). The same pass
	// refreshes each workspace's monthly usage snapshot.
	a.webAnalyticsMaintenanceWorker = service.NewWebAnalyticsMaintenanceWorker(
		a.workspaceRepo,
		a.webAnalyticsRepo,
		a.logger,
	)

	// Sums those snapshots across workspaces for the signed usage read. Reads
	// only — the recount belongs to the worker above.
	a.usageService = service.NewUsageService(
		a.workspaceRepo,
		a.webAnalyticsRepo,
		a.logger,
	)

	// Initialize webhook delivery worker.
	//
	// It gets its own SSRF-protected client rather than the shared one above: a
	// subscription's URL is supplied by whoever holds webhook_subscriptions:write.
	// See newOutgoingWebhookClient, which automation webhook nodes share.
	//
	// Its 10s timeout matches the shared client's, so the claim lease the worker
	// derives from it in normaliseTimings is unchanged.
	if a.config.Webhook.AllowPrivateDeliveryHosts {
		a.logger.Warn("WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS is enabled: outgoing webhooks (subscriptions and automation webhook nodes) may reach private and internal addresses")
	}
	a.webhookDeliveryWorker = service.NewWebhookDeliveryWorker(
		a.webhookSubscriptionRepo,
		a.webhookDeliveryRepo,
		a.workspaceRepo,
		a.logger,
		newOutgoingWebhookClient(a.config.Webhook.AllowPrivateDeliveryHosts, a.config.Tracing.Enabled, 10*time.Second),
		service.WithWebhookBrandName(a.brandName),
	)

	// Initialize email queue worker for processing marketing emails (broadcasts & automations)
	// Worker creates message_history entries via UPSERT after each send attempt
	a.emailQueueWorker = queue.NewEmailQueueWorker(
		a.emailQueueRepo,
		a.workspaceRepo,
		a.emailService,
		a.messageHistoryRepo,
		newEmailQueueWorkerConfig(a.config),
		a.logger,
	)
	// Enable the stop-on-reply just-in-time guard for automation sends.
	a.emailQueueWorker.SetAutomationRepo(a.automationRepo)

	// The two technical logs keep each workspace's data retention period (7 days unless
	// the workspace or root changed it).
	a.webhookDeliveryWorker.SetRetentionPeriod(func(ctx context.Context, workspace *domain.Workspace) int {
		return a.dataRetentionService.EffectiveDays(ctx, workspace, domain.RetentionWebhookDeliveries)
	})
	a.emailQueueWorker.SetRetentionPeriod(func(ctx context.Context, workspace *domain.Workspace) int {
		return a.dataRetentionService.EffectiveDays(ctx, workspace, domain.RetentionFailedEmails)
	})

	// An open circuit means the provider is refusing everything, so stop the
	// campaigns riding on it and tell their owners. Without this the breaker only
	// throttles: it resets after each cooldown and lets five more real attempts
	// through, quietly spending a campaign's retries until its recipients are lost.
	a.emailQueueWorker.SetCircuitOpenCallback(func(workspaceID, integrationID string, lastErr *emailerror.ClassifiedError) {
		reason := "provider errors"
		if lastErr != nil && lastErr.Original != nil {
			reason = lastErr.Original.Error()
		}
		if err := a.broadcastService.PauseForCircuitBreaker(context.Background(), workspaceID, integrationID, reason); err != nil {
			a.logger.WithFields(map[string]interface{}{
				"workspace_id":   workspaceID,
				"integration_id": integrationID,
				"error":          err.Error(),
			}).Error("Failed to pause broadcasts after the provider circuit opened")
		}
	})

	// Initialize Firecrawl service
	firecrawlService := service.NewFirecrawlService(a.logger)

	// Initialize server-side tool registry
	toolRegistry := service.NewServerSideToolRegistry(firecrawlService, a.logger)

	// Initialize LLM service with tool registry
	a.llmService = service.NewLLMService(service.LLMServiceConfig{
		AuthService:   a.authService,
		WorkspaceRepo: a.workspaceRepo,
		Logger:        a.logger,
		ToolRegistry:  toolRegistry,
	})

	// Initialize automation executor and scheduler
	automationExecutor := service.NewAutomationExecutor(
		a.automationRepo,
		a.contactRepo,
		a.workspaceRepo,
		a.contactListRepo,
		a.listRepo,
		a.templateRepo,
		a.emailQueueRepo,
		a.contactTimelineRepo,
		a.logger,
		a.config.APIEndpoint,
		// Webhook nodes post to a URL whoever holds automations:write typed, so they
		// take the same guard and opt-out as subscriptions. The node also bounds the
		// call itself; a normal stop's drain is longer, so the call is not cut.
		newOutgoingWebhookClient(a.config.Webhook.AllowPrivateDeliveryHosts, a.config.Tracing.Enabled, service.WebhookNodeTimeout),
		templateCompanyReader,
	)
	a.automationScheduler = service.NewAutomationScheduler(
		automationExecutor,
		a.logger,
		a.config.AutomationScheduler.Interval,
		a.config.AutomationScheduler.BatchSize,
	)

	// Initialize SMTP bridge handler service
	a.smtpBridgeHandlerService = service.NewSMTPBridgeHandlerService(
		a.authService,
		a.transactionalNotificationService,
		a.workspaceRepo,
		a.logger,
		a.config.Security.JWTSecret,
		a.rateLimiter, // Use global rate limiter
	)

	// Initialize SMTP bridge server if enabled
	if a.config.SMTPBridge.Enabled {
		// TLS is required for starttls and implicit modes; skipped for off.
		var tlsConfig *tls.Config
		if a.config.SMTPBridge.TLSMode != smtp_bridge.ModeOff {
			cfg, err := smtp_bridge.SetupTLS(smtp_bridge.TLSConfig{
				CertBase64: a.config.SMTPBridge.TLSCertBase64,
				KeyBase64:  a.config.SMTPBridge.TLSKeyBase64,
				Logger:     a.logger,
			})
			if err != nil {
				a.logger.WithField("error", err.Error()).Error("Failed to setup TLS for SMTP bridge")
				return fmt.Errorf("failed to setup TLS for SMTP bridge: %w", err)
			}
			tlsConfig = cfg
		}

		// Create SMTP backend with authentication and message handlers
		backend := smtp_bridge.NewBackend(
			a.smtpBridgeHandlerService.Authenticate,
			a.smtpBridgeHandlerService.HandleMessage,
			a.logger,
		)

		// Create SMTP server configuration
		smtpConfig := smtp_bridge.ServerConfig{
			Host:      a.config.SMTPBridge.Host,
			Port:      a.config.SMTPBridge.Port,
			Domain:    a.config.SMTPBridge.Domain,
			Mode:      a.config.SMTPBridge.TLSMode,
			TLSConfig: tlsConfig,
			Logger:    a.logger,
		}

		// Create the SMTP server
		smtpBridgeServer, err := smtp_bridge.NewServer(smtpConfig, backend)
		if err != nil {
			a.logger.WithField("error", err.Error()).Error("Failed to create SMTP bridge server")
			return fmt.Errorf("failed to create SMTP bridge server: %w", err)
		}

		a.smtpBridgeServer = smtpBridgeServer
		a.logger.WithFields(map[string]interface{}{
			"port":   a.config.SMTPBridge.Port,
			"domain": a.config.SMTPBridge.Domain,
			"mode":   a.config.SMTPBridge.TLSMode,
		}).Info("SMTP bridge server initialized successfully")
	}

	return nil
}

// immediateRunsStopTimeout bounds Shutdown's wait for the task runs started outside the
// scheduler; it covers the wait an interrupted run gives its processor before handing the
// task back.
const immediateRunsStopTimeout = 5 * time.Second

// startLongStops stops the automation scheduler and the email queue worker side by side, and
// returns a channel closed once both stopped. Each claims nothing new from the start of the
// shutdown (the shutdown context is cancelled first), and lets what is in flight finish.
func (a *App) startLongStops() <-chan struct{} {
	var stops []func()
	if a.automationScheduler != nil {
		stops = append(stops, func() {
			a.logger.Info("Stopping automation scheduler...")
			a.automationScheduler.Stop()
		})
	}
	if a.emailQueueWorker != nil {
		stops = append(stops, func() {
			a.logger.Info("Stopping email queue worker...")
			a.emailQueueWorker.Stop()
		})
	}
	return runAll(stops...)
}

// runAll runs each function in its own goroutine and returns a channel closed once all ended.
func runAll(fns ...func()) <-chan struct{} {
	done := make(chan struct{})
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}
	go func() {
		wg.Wait()
		close(done)
	}()
	return done
}

// newEmailQueueWorkerConfig is the email queue worker's default configuration with the
// deployment's sending concurrency.
func newEmailQueueWorkerConfig(cfg *config.Config) *queue.EmailQueueWorkerConfig {
	workerConfig := queue.DefaultWorkerConfig()
	workerConfig.SendConcurrency = cfg.EmailQueue.Concurrency
	workerConfig.SMTPSendConcurrency = cfg.EmailQueue.SMTPConcurrency
	return workerConfig
}

// newOutgoingWebhookClient builds the client for requests to a URL a workspace
// member supplied: webhook subscription deliveries and automation webhook nodes.
//
// Without a guard either one is a request-forgery primitive aimed at whatever
// the server can reach, and both hand the response back — the subscription test
// endpoint and delivery log, and the node executions an automation stores.
// safehttpclient validates the resolved address at dial time, on the first hop
// and on every redirect, which is what closes the POST-to-GET downgrade a 302
// would otherwise buy. allowPrivateHosts is WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS,
// for deployments that deliberately deliver to their own network.
//
// Tracing wraps the client after the guard is chosen, so it wraps the guard
// rather than replacing it: WrapHTTPClient keeps the base transport, and with it
// the safe DialContext.
func newOutgoingWebhookClient(allowPrivateHosts, tracingEnabled bool, timeout time.Duration) *http.Client {
	client := safehttpclient.New()
	if allowPrivateHosts {
		client = &http.Client{}
	}
	client.Timeout = timeout
	if tracingEnabled {
		client = tracing.WrapHTTPClient(client)
	}
	return client
}

// InitHandlers initializes all HTTP handlers and routes
func (a *App) InitHandlers() error {
	// Create a new ServeMux to avoid route conflicts on restart
	a.mux = http.NewServeMux()

	// Create a callback for getting the JWT secret on-demand
	// This ensures handlers always use the current JWT secret from config
	getJWTSecret := func() ([]byte, error) {
		if len(a.config.Security.JWTSecret) == 0 {
			return nil, fmt.Errorf("JWT secret not configured")
		}
		return a.config.Security.JWTSecret, nil
	}

	// Initialize handlers (pass callback instead of static JWT secret)
	userHandler := httpHandler.NewUserHandler(
		a.userService,
		a.workspaceService,
		a.licenseService,
		a.authService,
		a.twoFactorService,
		a.config,
		getJWTSecret,
		a.logger)
	twoFactorHandler := httpHandler.NewTwoFactorHandler(
		a.twoFactorService,
		a.authService,
		a.rateLimiter,
		getJWTSecret,
		a.config.IsDemo(),
		a.logger)
	oidcHandler := httpHandler.NewOIDCHandler(
		a.oidcService,
		a.config,
		a.rateLimiter,
		a.logger)
	rootHandler := httpHandler.NewRootHandler(
		"console/dist",
		resolveStaticDir(notificationCenterRelPath),
		a.logger,
		a.config.APIEndpoint,
		a.config.Version,
		a.config.RootEmail,
		&a.isInstalled,
		a.config.SMTPBridge.Enabled,
		a.config.SMTPBridge.Domain,
		a.config.SMTPBridge.Port,
		a.config.SMTPBridge.TLSMode,
		a.workspaceRepo,
		a.blogService,
		a.blogCache,
		// The predicate, not the boot flag. OIDCService.IsEnabled answers "switched on AND
		// licensed for", and handing config.js the same function /api/user.oidc.start
		// consults is what keeps the button from outliving the licence that paid for it —
		// or from staying hidden after a key was pasted, which needs no restart.
		a.oidcService.IsEnabled,
		a.config.OIDC.ButtonLabel,
		a.config.Webhook.AllowPrivateDeliveryHosts,
		a.config.MCP.Enabled,
		a.config.IsDemo(),
	)
	rootHandler.SetBranding(a.brandingService.Effective)
	setupHandler := httpHandler.NewSetupHandler(
		a.setupService,
		a.settingService,
		a.logger,
		a, // Pass app for shutdown capability
	)
	setupHandler.SetBrandingRevision(a.brandingService.Revision)
	a.settingsHandler = httpHandler.NewSettingsHandler(
		a.setupService,
		a.settingService,
		a.userService,
		getJWTSecret,
		a.logger,
		a.config.Security.SecretKey,
		a.config.RootEmail,
		a, // AppShutdowner
		a.licenseService,
		a.authService,
		a.twoFactorService,
		a.config.EnvValues.RequireTwoFactor,
	)
	a.settingsHandler.SetBootID(setupHandler.BootID())
	workspaceHandler := httpHandler.NewWorkspaceHandler(
		a.workspaceService,
		a.authService,
		getJWTSecret,
		a.logger,
		a.config.Security.SecretKey,
		a.config.IsDemo(),
	).WithWebAnalyticsCacheInvalidator(a.webAnalyticsService.InvalidateWorkspaceCache)
	contactHandler := httpHandler.NewContactHandler(a.contactService, getJWTSecret, a.logger)
	companyHandler := httpHandler.NewCompanyHandler(a.companyService, getJWTSecret, a.logger)
	listHandler := httpHandler.NewListHandler(a.listService, getJWTSecret, a.logger)
	contactListHandler := httpHandler.NewContactListHandler(a.contactListService, getJWTSecret, a.logger)
	templateHandler := httpHandler.NewTemplateHandler(a.templateService, getJWTSecret, a.logger)
	templateBlockHandler := httpHandler.NewTemplateBlockHandler(a.templateBlockService, getJWTSecret, a.logger)
	systemDB := a.db
	trackingWorkspaces := service.NewTrackingWorkspaceSource(
		func(ctx context.Context, workspaceID string) (string, string, error) {
			row, err := repository.GetTrackingWorkspace(ctx, systemDB, workspaceID)
			return row.EncryptedSecretKey, row.CustomEndpointURL, err
		},
		a.config.Security.SecretKey,
		a.config.Security.PreviousSecretKeys,
	)
	emailHandler := httpHandler.NewEmailHandler(a.emailService, getJWTSecret, a.logger, a.config.Security.SecretKey, trackingWorkspaces, a.config.APIEndpoint)
	webVersionHandler := httpHandler.NewWebVersionHandler(
		service.NewWebVersionService(trackingWorkspaces, a.workspaceRepo, a.messageHistoryRepo, a.templateRepo, a.config.APIEndpoint, a.logger),
		a.rateLimiter,
	)
	broadcastHandler := httpHandler.NewBroadcastHandler(a.broadcastService, getJWTSecret, a.logger, a.config.IsDemo())
	blogHandler := httpHandler.NewBlogHandler(a.blogService, getJWTSecret, a.logger, a.config.IsDemo())
	blogThemeHandler := httpHandler.NewBlogThemeHandler(a.blogService, getJWTSecret, a.logger)
	taskHandler := httpHandler.NewTaskHandler(
		a.taskService,
		a.authService,
		getJWTSecret,
		a.logger,
		a.config.Security.SecretKey,
		// /api/tasks.execute only executes on an instance that dispatches over
		// HTTP, i.e. one whose internal scheduler is off; elsewhere it answers
		// 404. The same flag drives SetDirectExecution above, so the endpoint
		// works exactly when something calls it.
		!a.config.TaskScheduler.Enabled,
	)
	taskHandler.SetCronTaskCeiling(a.config.TaskScheduler.MaxTasks)
	taskHandler.SetRunStarter(a.taskService)
	transactionalHandler := httpHandler.NewTransactionalNotificationHandler(a.transactionalNotificationService, getJWTSecret, a.logger, a.config.IsDemo())
	inboundWebhookEventHandler := httpHandler.NewInboundWebhookEventHandler(a.inboundWebhookEventService, getJWTSecret, a.rateLimiter, a.logger)
	webhookRegistrationHandler := httpHandler.NewWebhookRegistrationHandler(a.webhookRegistrationService, getJWTSecret, a.logger)
	sesHandler := httpHandler.NewSESHandler(a.sesDiscoveryService, getJWTSecret, a.logger)
	supabaseWebhookHandler := httpHandler.NewSupabaseWebhookHandler(a.supabaseService, a.logger)
	messageHistoryHandler := httpHandler.NewMessageHistoryHandler(
		a.messageHistoryService,
		a.authService,
		getJWTSecret,
		a.logger,
	)
	notificationCenterHandler := httpHandler.NewNotificationCenterHandler(
		a.notificationCenterService,
		a.listService,
		a.logger,
		a.rateLimiter, // Pass global rate limiter
	)
	analyticsHandler := httpHandler.NewAnalyticsHandler(
		a.analyticsService,
		getJWTSecret,
		a.logger,
	)
	webAnalyticsHandler := httpHandler.NewWebAnalyticsHandler(
		a.webAnalyticsService,
		getJWTSecret,
		a.logger,
		loadWebAnalyticsSDK(a.logger),
	).WithContactVisits(service.NewWebAnalyticsContactVisitsService(
		repository.NewWebAnalyticsContactVisitsRepository(a.workspaceRepo),
		a.workspaceRepo,
		a.contactRepo,
		a.authService,
	))
	usageHandler := httpHandler.NewUsageHandler(
		a.usageService,
		a.config.Security.SecretKey,
		a.logger,
	)
	contactTimelineHandler := httpHandler.NewContactTimelineHandler(
		a.contactTimelineService,
		a.authService,
		getJWTSecret,
		a.logger,
	)
	segmentHandler := httpHandler.NewSegmentHandler(
		a.segmentService,
		getJWTSecret,
		a.logger,
	)
	customEventHandler := httpHandler.NewCustomEventHandler(
		a.customEventService,
		getJWTSecret,
		a.logger,
	)
	annotationHandler := httpHandler.NewAnnotationHandler(
		a.annotationService,
		getJWTSecret,
		a.logger,
		a.config.IsDemo(),
	)
	webhookSubscriptionHandler := httpHandler.NewWebhookSubscriptionHandler(
		a.webhookSubscriptionService,
		a.webhookDeliveryWorker,
		getJWTSecret,
		a.logger,
	)
	automationHandler := httpHandler.NewAutomationHandler(
		a.automationService,
		getJWTSecret,
		a.logger,
	)
	llmHandler := httpHandler.NewLLMHandler(
		a.llmService,
		getJWTSecret,
		a.logger,
	)
	// demo.seed on every environment, demo.reset (which deletes every workspace) only
	// off production; see DemoHandler.RegisterRoutes.
	demoHandler := httpHandler.NewDemoHandler(a.demoService, a.logger)
	demoHandler.RegisterRoutes(a.mux, !a.config.IsProduction())

	// Register routes
	setupHandler.RegisterRoutes(a.mux) // Setup handler first (should be accessible without auth)
	a.settingsHandler.SetDataRetention(a.dataRetentionService)
	a.settingsHandler.RegisterRoutes(a.mux)
	httpHandler.NewDataRetentionHandler(a.dataRetentionService, getJWTSecret, a.config.IsDemo(), a.logger).RegisterRoutes(a.mux)
	userHandler.RegisterRoutes(a.mux)
	twoFactorHandler.RegisterRoutes(a.mux)
	oidcHandler.RegisterRoutes(a.mux)
	workspaceHandler.RegisterRoutes(a.mux)
	rootHandler.RegisterRoutes(a.mux)
	contactHandler.RegisterRoutes(a.mux)
	companyHandler.RegisterRoutes(a.mux)
	listHandler.RegisterRoutes(a.mux)
	contactListHandler.RegisterRoutes(a.mux)
	templateHandler.RegisterRoutes(a.mux)
	templateBlockHandler.RegisterRoutes(a.mux)
	emailHandler.RegisterRoutes(a.mux)
	webVersionHandler.RegisterRoutes(a.mux)
	broadcastHandler.RegisterRoutes(a.mux)
	blogHandler.RegisterRoutes(a.mux)
	blogThemeHandler.RegisterRoutes(a.mux)
	taskHandler.RegisterRoutes(a.mux)
	transactionalHandler.RegisterRoutes(a.mux)
	inboundWebhookEventHandler.RegisterRoutes(a.mux)
	webhookRegistrationHandler.RegisterRoutes(a.mux)
	sesHandler.RegisterRoutes(a.mux)
	supabaseWebhookHandler.RegisterRoutes(a.mux)
	messageHistoryHandler.RegisterRoutes(a.mux)
	notificationCenterHandler.RegisterRoutes(a.mux)
	analyticsHandler.RegisterRoutes(a.mux)
	webAnalyticsHandler.RegisterRoutes(a.mux)
	// Public: the OpenAPI document of this build, naming this instance as its server.
	// The compiled version, as /api/user.me answers: the document describes the
	// build, whatever the VERSION environment variable says.
	httpHandler.NewOpenAPIHandler(notifuse.OpenAPISpec(), config.VERSION, a.config.APIEndpoint, a.logger).RegisterRoutes(a.mux)
	usageHandler.RegisterRoutes(a.mux)
	contactTimelineHandler.RegisterRoutes(a.mux)
	segmentHandler.RegisterRoutes(a.mux)
	customEventHandler.RegisterRoutes(a.mux)
	annotationHandler.RegisterRoutes(a.mux)
	fileStorageHandler := httpHandler.NewFileStorageHandler(
		service.NewFileStorageService(a.authService, a.workspaceRepo, service.NewS3ObjectStoreFactory(
			// The server calls the endpoint an owner typed: SSRF-protected unless
			// FILE_STORAGE_ALLOW_PRIVATE_HOSTS lets it reach a bucket on the local network.
			newOutgoingWebhookClient(a.config.FileStorage.AllowPrivateHosts, a.config.Tracing.Enabled, 30*time.Second),
		)),
		getJWTSecret,
		a.logger,
		a.config.IsDemo(),
	)
	fileStorageHandler.RegisterRoutes(a.mux)
	httpHandler.NewDKIMHandler(a.dkimService, getJWTSecret, a.logger, a.config.IsDemo()).RegisterRoutes(a.mux)
	auditLogHandler := httpHandler.NewAuditLogHandler(a.auditLogService, getJWTSecret, a.logger)
	auditLogHandler.RegisterRoutes(a.mux)
	webhookSubscriptionHandler.RegisterRoutes(a.mux)
	automationHandler.RegisterRoutes(a.mux)
	llmHandler.RegisterRoutes(a.mux)

	// /mcp sits inside the mux, under the audit middleware, so that the
	// integration harness serves it as production does. It answers 404 while
	// MCP_ENABLED is off and on demo deployments.
	mcpServer := mcpserver.NewServer(mcpserver.Deps{
		Auth:             a.authService,
		Workspaces:       a.workspaceRepo,
		WorkspaceService: a.workspaceService,
		Contacts:         a.contactService,
		ContactRows:      a.contactRepo,
		Companies:        a.companyService,
		Timeline:         a.contactTimelineService,
		Lists:            a.listService,
		Subscriptions:    a.listService,
		ContactLists:     a.contactListService,
		Memberships:      a.contactListRepo,
		CustomEvents:     a.customEventService,
		Segments:         a.segmentService,
		SegmentRows:      a.segmentRepo,
		Templates:        a.templateService,
		Broadcasts:       a.broadcastService,
		BroadcastRows:    a.broadcastRepo,
		Transactional:    a.transactionalNotificationService,
		NotificationRows: a.transactionalNotificationRepo,
		Messages:         a.messageHistoryService,
		Analytics:        a.analyticsService,
		Automations:      a.automationService,
		AutomationRows:   a.automationRepo,
		Blog:             a.blogService,
		BlogCategories:   a.blogCategoryRepo,
		Recorder:         a.auditLogService,
		RateLimiter:      a.rateLimiter,
		Logger:           a.logger,
		Version:          a.config.Version,
	})
	httpHandler.NewMCPHandler(httpHandler.MCPHandlerConfig{
		Enabled:        a.config.MCP.Enabled,
		IsDemo:         a.config.IsDemo(),
		APIEndpoint:    func() string { return a.config.APIEndpoint },
		AllowedOrigins: a.config.MCP.AllowedOrigins,
		Auth:           a.authService,
		OAuth:          a.oauthService,
		Memberships:    a.workspaceRepo,
		RateLimiter:    a.rateLimiter,
		Server:         mcpServer.Handler(),
	}).RegisterRoutes(a.mux)
	// The OAuth authorization server of /mcp and its discovery documents, inside
	// the mux for the same reason. They answer 404 when /mcp does, and while
	// API_ENDPOINT is neither https nor loopback, or has a path.
	httpHandler.NewOAuthHandler(httpHandler.OAuthHandlerConfig{
		Enabled:      a.config.MCP.Enabled,
		IsDemo:       a.config.IsDemo(),
		APIEndpoint:  func() string { return a.config.APIEndpoint },
		Service:      a.oauthService,
		GetJWTSecret: getJWTSecret,
		RateLimiter:  a.rateLimiter,
		Logger:       a.logger,
	}).RegisterRoutes(a.mux)

	// The audit middleware wraps the whole mux. It is applied here, not in the
	// Start() chain, because the integration harness serves GetHandler() and
	// never runs Start(): what the tests record must be what production records.
	// The mux itself stays a plain route table so pattern lookups keep working.
	a.handler = middleware.NewAuditMiddleware(a.auditLogService)(a.mux)

	return nil
}

// serverHandler wraps the app's routes in the middleware every request goes
// through: graceful shutdown, tracing when enabled, and CORS.
func (a *App) serverHandler() http.Handler {
	var handler http.Handler = a.GetHandler()

	// Apply graceful shutdown middleware first (innermost)
	handler = a.gracefulShutdownMiddleware(handler)
	a.logger.Info("Graceful shutdown middleware enabled")

	// Apply tracing middleware if enabled
	if a.config.Tracing.Enabled {
		handler = middleware.TracingMiddleware(handler)
		a.logger.Info("OpenCensus tracing middleware enabled")
	}

	// Apply CORS middleware
	handler = middleware.CORSMiddleware(handler)

	// Outermost, so the webhooks reach the server's own writer for their body
	// limits whatever wraps it further in
	return middleware.KeepServerWriter(handler)
}

// newHTTPServer builds the HTTP server with its connection time limits.
func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:    addr,
		Handler: handler,
		// Bounds the TLS handshake and the request headers. net/http lifts it
		// once the headers are read, so it never limits a body or a handler.
		ReadHeaderTimeout: 20 * time.Second,
		// Longer than the idle reuse of the proxies Notifuse runs behind, up to
		// the largest an AWS load balancer accepts (4000 s) and Envoy's default
		// (1 h), so the proxy always closes an idle connection first and never
		// sends a request on one being closed here.
		IdleTimeout: 70 * time.Minute,
		// No ReadTimeout or WriteTimeout: they would cut streamed responses (LLM
		// chat, setup wizard, audit export) and large request bodies on slow
		// links. The public webhooks bound their own bodies.
	}
}

// Start starts the HTTP server
func (a *App) Start() error {
	// Create server with wrapped handler for CORS and tracing
	handler := a.serverHandler()

	addr := fmt.Sprintf("%s:%d", a.config.Server.Host, a.config.Server.Port)
	a.logger.WithField("address", addr).
		WithField("api_endpoint", a.config.APIEndpoint).
		WithField("port", a.config.Server.Port).
		Info(fmt.Sprintf("Server starting on %s with API endpoint: %s", addr, a.config.APIEndpoint))

	// Create a fresh notification channel and update the server
	a.serverMu.Lock()
	// Close the existing channel if it exists
	if a.serverStarted != nil {
		close(a.serverStarted)
	}
	a.serverStarted = make(chan struct{})

	// Create the server
	a.server = newHTTPServer(addr, handler)

	// Get a reference to the channel before unlocking
	serverStarted := a.serverStarted
	a.serverMu.Unlock()

	// Signal that the server has been created and is about to start
	close(serverStarted)

	// Start the web analytics buffer immediately (no warm-up delay): /track
	// accepts beats from the first request, and unflushed beats are the only
	// state that would be lost on a crash.
	if a.webAnalyticsBuffer != nil {
		go a.webAnalyticsBuffer.Start(a.GetShutdownContext())
	}

	// Partition maintenance runs in demo mode too: it only touches the
	// workspace databases (no external side effects) and its own initial
	// delay keeps it away from the boot path.
	if a.webAnalyticsMaintenanceWorker != nil {
		go a.webAnalyticsMaintenanceWorker.Start(a.GetShutdownContext())
	}

	// Audit retention purge: daily, after its own initial delay. It never
	// consults the licence, so it runs in every licence state and in demo mode.
	if a.auditLogPurgeWorker != nil {
		go a.auditLogPurgeWorker.Start(a.GetShutdownContext())
	}

	// OAuth housekeeping: hourly, after its own initial delay. It revokes grants
	// left without a credential and purges expired rows; it fetches nothing.
	if a.oauthWorker != nil {
		go a.oauthWorker.Start(a.GetShutdownContext())
	}

	// Data retention housekeeping: daily, after its own initial delay. It only deletes
	// (the opt-out hashes of deleted contacts after three years), so like the audit purge
	// it never consults the licence and runs in every licence state.
	if a.dataRetentionWorker != nil {
		go a.dataRetentionWorker.Start(a.GetShutdownContext())
	}

	// DKIM record checks: hourly, one instance at a time. Not in demo mode, which
	// sends nothing.
	if a.dkimVerificationWorker != nil && !a.config.IsDemo() {
		go a.dkimVerificationWorker.Start(a.GetShutdownContext())
	}

	// Start internal task scheduler if enabled (with 30 second delay)
	if a.config.TaskScheduler.Enabled && a.taskScheduler != nil {
		go func() {
			// Wait 30 seconds before starting to avoid hitting DB on server start
			a.logger.Info("Task scheduler will start in 30 seconds...")

			ctx := a.GetShutdownContext()

			// Use a timer that respects the shutdown context
			select {
			case <-time.After(30 * time.Second):
				// Check if we're shutting down before starting
				if ctx.Err() != nil {
					a.logger.Info("Server shutting down, task scheduler will not start")
					return
				}
				a.logger.Info("Starting task scheduler now")
				a.taskScheduler.Start(ctx)
			case <-ctx.Done():
				a.logger.Info("Server shutdown initiated during task scheduler delay, scheduler will not start")
				return
			}
		}()
	}

	// Start daily telemetry scheduler
	if a.telemetryService != nil {
		ctx := context.Background()
		a.telemetryService.StartDailyScheduler(ctx)
	}

	// Start SMTP bridge server if enabled
	if a.smtpBridgeServer != nil {
		go func() {
			a.logger.Info("Starting SMTP bridge server...")
			if err := a.smtpBridgeServer.Start(); err != nil {
				a.logger.WithField("error", err.Error()).Error("SMTP bridge server error")
			}
		}()
	}

	// Start webhook delivery worker (with 30 second delay like task scheduler)
	// Disabled in demo mode to prevent sending webhooks to external endpoints
	if a.webhookDeliveryWorker != nil && !a.config.IsDemo() {
		go func() {
			a.logger.Info("Webhook delivery worker will start in 30 seconds...")

			ctx := a.GetShutdownContext()

			// Use a timer that respects the shutdown context
			select {
			case <-time.After(30 * time.Second):
				// Check if we're shutting down before starting
				if ctx.Err() != nil {
					a.logger.Info("Server shutting down, webhook delivery worker will not start")
					return
				}
				a.logger.Info("Starting webhook delivery worker now")
				a.webhookDeliveryWorker.Start(ctx)
			case <-ctx.Done():
				a.logger.Info("Server shutdown initiated during webhook worker delay, worker will not start")
				return
			}
		}()
	}

	// Start email queue worker (with 30 second delay)
	// Disabled in demo mode to prevent sending marketing emails
	if a.emailQueueWorker != nil && !a.config.IsDemo() {
		go func() {
			a.logger.Info("Email queue worker will start in 30 seconds...")

			ctx := a.GetShutdownContext()

			// Use a timer that respects the shutdown context
			select {
			case <-time.After(30 * time.Second):
				// Check if we're shutting down before starting
				if ctx.Err() != nil {
					a.logger.Info("Server shutting down, email queue worker will not start")
					return
				}
				a.logger.Info("Starting email queue worker now")
				if err := a.emailQueueWorker.Start(ctx); err != nil {
					a.logger.WithField("error", err.Error()).Error("Failed to start email queue worker")
				}
			case <-ctx.Done():
				a.logger.Info("Server shutdown initiated during email queue worker delay, worker will not start")
				return
			}
		}()
	}

	// Start automation scheduler (with configurable delay)
	// Disabled in demo mode to prevent executing automations
	if a.automationScheduler != nil && !a.config.IsDemo() {
		go func() {
			ctx := a.GetShutdownContext()
			delay := a.config.AutomationScheduler.Delay

			if delay > 0 {
				a.logger.WithField("delay", delay).Info("Automation scheduler will start after delay...")
				select {
				case <-time.After(delay):
					// continue
				case <-ctx.Done():
					a.logger.Info("Server shutdown during automation scheduler delay")
					return
				}
			}

			if ctx.Err() != nil {
				a.logger.Info("Server shutting down, automation scheduler will not start")
				return
			}
			a.logger.Info("Starting automation scheduler now")
			a.automationScheduler.Start(ctx)
		}()
	}

	// Start the server based on SSL configuration
	if a.config.Server.SSL.Enabled {
		a.logger.WithField("cert_file", a.config.Server.SSL.CertFile).Info("SSL enabled")
		return a.server.ListenAndServeTLS(a.config.Server.SSL.CertFile, a.config.Server.SSL.KeyFile)
	}

	return a.server.ListenAndServe()
}

// Shutdown gracefully shuts down the server
func (a *App) Shutdown(ctx context.Context) error {
	// sync.Once makes a later call wait until the first one has returned
	a.shutdownOnce.Do(func() {
		a.shutdownErr = a.shutdown(ctx)
		close(a.shutdownDoneChan())
	})
	return a.shutdownErr
}

func (a *App) shutdown(ctx context.Context) error {
	a.logger.Info("Starting graceful shutdown...")

	// Signal shutdown to all components
	a.shutdownCancel()

	// Stop blog cache cleanup goroutine
	if a.blogCache != nil {
		a.logger.Info("Stopping blog cache...")
		a.blogCache.Stop()
	}

	if a.oidcExchangeCache != nil {
		a.oidcExchangeCache.Stop()
	}

	// The automation scheduler and the email queue worker wait longest for their work in flight
	// (a step, a send): they stop beside the rest instead of after it, so both waits fit in the
	// shutdown's budget.
	longStopsDone := a.startLongStops()

	// Drain the web analytics buffer before connections start closing; Stop
	// is synchronous and idempotent (Start's own shutdown path also flushes).
	if a.webAnalyticsBuffer != nil {
		a.logger.Info("Flushing web analytics buffer...")
		a.webAnalyticsBuffer.Stop()
	}

	// Stop task scheduler first (before stopping server)
	if a.taskScheduler != nil {
		a.taskScheduler.Stop()
	}

	// The runs started outside the scheduler were cancelled with the shutdown context; their
	// last writes (a broadcast's cursor) land before the databases close.
	if a.taskService != nil && !a.taskService.WaitRuns(immediateRunsStopTimeout) {
		a.logger.Warn("Task runs started outside the scheduler still running after the stop's wait")
	}

	// The automation scheduler and the email queue worker have the longest waits (see
	// startLongStops); they end here at the latest.
	<-longStopsDone

	// Stop global rate limiter
	if a.rateLimiter != nil {
		a.rateLimiter.Stop()
	}

	// Shutdown SMTP bridge server if running
	if a.smtpBridgeServer != nil {
		a.logger.Info("Shutting down SMTP bridge server...")
		smtpShutdownCtx, smtpShutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer smtpShutdownCancel()

		if err := a.smtpBridgeServer.Shutdown(smtpShutdownCtx); err != nil {
			a.logger.WithField("error", err.Error()).Error("Error shutting down SMTP bridge server")
		} else {
			a.logger.Info("SMTP bridge server shut down successfully")
		}
	}

	// Get server reference
	a.serverMu.RLock()
	server := a.server
	a.serverMu.RUnlock()

	if server == nil {
		a.logger.Info("No server to shutdown")
		return a.cleanupResources(ctx)
	}

	// Log current active requests
	activeCount := a.getActiveRequestCount()
	a.logger.WithField("active_requests", activeCount).Info("Active requests at shutdown start")

	// Create a timeout context for shutdown operations
	shutdownTimeout := a.shutdownTimeout
	if deadline, ok := ctx.Deadline(); ok {
		// Use the provided context deadline if it's sooner than our default timeout
		if remaining := time.Until(deadline); remaining < shutdownTimeout {
			shutdownTimeout = remaining - time.Second // Leave 1 second buffer
			if shutdownTimeout < 0 {
				shutdownTimeout = 0
			}
		}
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutdownCancel()

	// Start HTTP server shutdown in a goroutine
	serverShutdownDone := make(chan error, 1)
	go func() {
		a.logger.WithField("timeout", shutdownTimeout).Info("Starting HTTP server shutdown")
		serverShutdownDone <- server.Shutdown(shutdownCtx)
	}()

	// Wait for active requests to complete in another goroutine
	requestsDone := make(chan struct{}, 1)
	go func() {
		defer close(requestsDone)

		// Wait for all active requests to complete
		a.logger.Info("Waiting for active requests to complete...")
		done := make(chan struct{})

		go func() {
			a.requestWg.Wait()
			close(done)
		}()

		// Monitor progress
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-done:
				a.logger.Info("All requests completed")
				return
			case <-ticker.C:
				activeCount := a.getActiveRequestCount()
				a.logger.WithField("active_requests", activeCount).Info("Still waiting for requests to complete...")
			case <-shutdownCtx.Done():
				activeCount := a.getActiveRequestCount()
				a.logger.WithField("active_requests", activeCount).Warn("Shutdown timeout reached, forcing shutdown")
				return
			}
		}
	}()

	// Wait for both server shutdown and requests to complete
	var shutdownErr error

	select {
	case err := <-serverShutdownDone:
		shutdownErr = err
		a.logger.Info("HTTP server shutdown completed")
	case <-shutdownCtx.Done():
		a.logger.Warn("Shutdown timeout reached")
		shutdownErr = fmt.Errorf("shutdown timeout exceeded")
	}

	// Wait a bit more for requests to finish if server shutdown completed quickly
	if shutdownErr == nil {
		select {
		case <-requestsDone:
			// All requests completed
		case <-time.After(2 * time.Second):
			// Give up after 2 more seconds
			activeCount := a.getActiveRequestCount()
			if activeCount > 0 {
				a.logger.WithField("active_requests", activeCount).Warn("Some requests still active, proceeding with shutdown")
			}
		}
	}

	// Cleanup resources
	if cleanupErr := a.cleanupResources(ctx); cleanupErr != nil {
		a.logger.WithField("error", cleanupErr).Error("Error during resource cleanup")
		if shutdownErr == nil {
			shutdownErr = cleanupErr
		}
	}

	if shutdownErr != nil {
		a.logger.WithField("error", shutdownErr).Error("Graceful shutdown completed with errors")
	} else {
		a.logger.Info("Graceful shutdown completed successfully")
	}

	return shutdownErr
}

func (a *App) shutdownDoneChan() chan struct{} {
	a.shutdownDoneMake.Do(func() { a.shutdownDone = make(chan struct{}) })
	return a.shutdownDone
}

// ShutdownDone is closed once the shutdown has ended, whoever started it. When the app closes
// its own server to load a new configuration, Start returns at once, and cmd/api waits for this.
func (a *App) ShutdownDone() <-chan struct{} {
	return a.shutdownDoneChan()
}

// startEmptyWorkspaceRepair runs repair (migrations.Manager.InitializeEmptyWorkspaces),
// which gives the empty workspace databases left by failed creations their schema, in
// the background, off the startup path. InitDB starts it once the migrations are
// applied and nothing after it can fail and close db.
func (a *App) startEmptyWorkspaceRepair(repair func(ctx context.Context, cfg *config.Config, db *sql.DB), db *sql.DB) {
	a.startBackground("empty workspace repair", func(ctx context.Context) {
		repair(ctx, a.config, db)
	})
}

// startBackground runs fn in the background with the app's shutdown context, which
// Shutdown cancels; cleanupResources waits for it before closing the database.
func (a *App) startBackground(name string, fn func(ctx context.Context)) {
	a.backgroundWg.Add(1)
	go func() {
		defer a.backgroundWg.Done()
		fn(a.shutdownCtx)
		a.logger.WithField("task", name).Debug("Background task finished")
	}()
}

// waitForBackground waits for the background work, bounded by ctx, or by
// shutdownTimeout when ctx has no deadline: the shutdown context, cancelled by then,
// tells the work to stop but cannot bound the wait.
func (a *App) waitForBackground(ctx context.Context) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, a.shutdownTimeout)
		defer cancel()
	}
	done := make(chan struct{})
	go func() {
		a.backgroundWg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		a.logger.Warn("Background work still running at shutdown; closing the database anyway")
	}
}

// cleanupResources handles cleanup of database and other resources
func (a *App) cleanupResources(ctx context.Context) error {
	a.logger.Info("Cleaning up resources...")

	a.waitForBackground(ctx)

	// Close connection manager before closing database
	if connManager, err := pkgDatabase.GetConnectionManager(); err == nil {
		a.logger.Info("Closing connection manager")
		if err := closeWithin(ctx, connManager.Close); err != nil {
			a.logger.WithField("error", err).Error("Error closing connection manager")
		} else {
			a.logger.Info("Connection manager closed successfully")
		}
	}

	// Close database connection if it exists
	if a.db != nil {
		// If tracing is enabled, record final stats
		if a.config.Tracing.Enabled {
			if err := ocsql.RecordStats(a.db, 5*time.Second); err != nil {
				a.logger.WithField("error", err).Error("Failed to record final database stats for tracing")
			}
		}

		a.logger.Info("Closing database connection")
		if err := closeWithin(ctx, a.db.Close); err != nil {
			a.logger.WithField("error", err).Error("Error closing database connection")
			return err
		}
	}

	// Stop telemetry service if it exists
	if a.telemetryService != nil {
		a.logger.Info("Stopping telemetry service")
		// The telemetry service should respect context cancellation
	}

	a.logger.Info("Resource cleanup completed")
	return nil
}

// closeGrace is how long closeWithin waits for a close when the shutdown deadline has already
// passed, so a quick close still ends cleanly.
var closeGrace = time.Second

// closeWithin runs closeFn and returns its error, or ctx's error once ctx ends first (once
// closeGrace has passed, when ctx had already ended). A close still running then goes on in its
// goroutine, so a stuck close does not hold the shutdown.
func closeWithin(ctx context.Context, closeFn func() error) error {
	done := make(chan error, 1)
	go func() { done <- closeFn() }()
	waitCtx := ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), closeGrace)
		defer cancel()
	}
	select {
	case err := <-done:
		return err
	case <-waitCtx.Done():
		select {
		case err := <-done:
			return err
		default:
			return fmt.Errorf("close did not end before the shutdown deadline: %w", ctx.Err())
		}
	}
}

// IsServerCreated safely checks if the server has been created
func (a *App) IsServerCreated() bool {
	a.serverMu.RLock()
	defer a.serverMu.RUnlock()
	return a.server != nil
}

// WaitForServerStart waits for the server to be created and initialized
// Returns true if the server started successfully, false if context expired
func (a *App) WaitForServerStart(ctx context.Context) bool {
	// Get the current channel under lock
	a.serverMu.RLock()
	started := a.serverStarted
	a.serverMu.RUnlock()

	// If the channel is nil, that's a logic error - just wait on the context
	if started == nil {
		a.logger.Error("serverStarted channel is nil - server initialization error")
		<-ctx.Done()
		return false
	}

	// Wait for signal or timeout
	select {
	case <-started:
		return a.IsServerCreated() // Double-check server was created
	case <-ctx.Done():
		return false
	}
}

// formatPlanLimit renders a plan limit for the startup log, where 0 = unlimited
func formatPlanLimit(value int) string {
	if value == 0 {
		return "unlimited"
	}
	return fmt.Sprintf("%d", value)
}

// Initialize sets up all components of the application
func (a *App) Initialize() error {
	a.logger.WithField("version", a.config.Version).Info("Starting Notifuse application")

	// Plan limits arrive as environment variables. Logging the resolved values is
	// the only way to confirm that a redeploy actually delivered a quota change.
	a.logger.WithFields(map[string]interface{}{
		"max_active_contacts":   formatPlanLimit(a.config.Plan.MaxActiveContacts),
		"max_stored_contacts":   formatPlanLimit(a.config.Plan.MaxStoredContacts),
		"max_monthly_events":    formatPlanLimit(a.config.Plan.MaxMonthlyEvents),
		"max_monthly_pageviews": formatPlanLimit(a.config.Plan.MaxMonthlyPageviews),
		"data_retention_months": formatPlanLimit(a.config.Plan.DataRetentionMonths),
	}).Info("Plan limits resolved")

	if err := a.InitTracing(); err != nil {
		return err
	}

	if err := a.InitDB(); err != nil {
		return err
	}

	if err := a.InitSecretKey(); err != nil {
		return err
	}

	// Everything below runs only after InitDB has opened a live database
	// (installation check, mailer, repositories, services, handlers), so it
	// is exercised by integration tests, not unit tests. The plan-limit
	// logging, InitTracing and the InitDB failure path above stay covered.
	// codecov:ignore:start
	// Check if setup wizard is required (after migrations have run)
	var installedValue string
	err := a.db.QueryRow("SELECT value FROM settings WHERE key = 'is_installed'").Scan(&installedValue)
	a.isInstalled = err == nil && installedValue == "true"

	if !a.isInstalled {
		a.logger.Info("Setup wizard required - installation not complete")
	} else {
		a.logger.Info("System installation verified")
	}

	// Initialize dedicated blog cache
	a.blogCache = cache.NewInMemoryCache(domain.BlogCacheTTL)
	a.logger.Info("Blog cache initialized")

	if err := a.InitMailer(); err != nil {
		return err
	}

	if err := a.InitRepositories(); err != nil {
		return err
	}

	// Initialize services (with temporary keys if not installed)
	if err := a.InitServices(); err != nil {
		return err
	}

	if err := a.InitHandlers(); err != nil {
		return err
	}

	a.logger.Info("Application successfully initialized")

	// Send startup telemetry metrics. The goroutine keeps its own reference: a restart
	// in the same process sets the field again while it may still run.
	if telemetry := a.telemetryService; telemetry != nil {
		go func() {
			ctx := context.Background()
			if err := telemetry.SendMetricsForAllWorkspaces(ctx); err != nil {
				a.logger.WithField("error", err).Error("Failed to send startup telemetry metrics")
			}
		}()
	}

	return nil
	// codecov:ignore:end
}

// GetConfig returns the app's configuration
func (a *App) GetConfig() *config.Config {
	return a.config
}

// GetLogger returns the app's logger
func (a *App) GetLogger() logger.Logger {
	return a.logger
}

// GetMux returns the app's HTTP multiplexer
func (a *App) GetMux() *http.ServeMux {
	return a.mux
}

// GetHandler returns the mux wrapped in the audit middleware — what Start
// serves and what the integration harness must serve too. Before InitHandlers
// it is the bare mux.
func (a *App) GetHandler() http.Handler {
	if a.handler == nil {
		return a.mux
	}
	return a.handler
}

// GetDB returns the app's database connection
func (a *App) GetDB() *sql.DB {
	return a.db
}

// GetMailer returns the app's mailer
func (a *App) GetMailer() mailer.Mailer {
	return a.mailer
}

// Repository getters for testing
func (a *App) GetUserRepository() domain.UserRepository {
	return a.userRepo
}

func (a *App) GetWorkspaceRepository() domain.WorkspaceRepository {
	return a.workspaceRepo
}

func (a *App) GetContactRepository() domain.ContactRepository {
	return a.contactRepo
}

// GetWebAnalyticsRepository exposes the repository for tests that need to assert
// on the analytics tables directly.
func (a *App) GetWebAnalyticsRepository() domain.WebAnalyticsRepository {
	return a.webAnalyticsRepo
}

func (a *App) GetCustomEventRepository() domain.CustomEventRepository {
	return a.customEventRepo
}

func (a *App) GetListRepository() domain.ListRepository {
	return a.listRepo
}

func (a *App) GetTemplateRepository() domain.TemplateRepository {
	return a.templateRepo
}

func (a *App) GetBroadcastRepository() domain.BroadcastRepository {
	return a.broadcastRepo
}

func (a *App) GetMessageHistoryRepository() domain.MessageHistoryRepository {
	return a.messageHistoryRepo
}

func (a *App) GetContactListRepository() domain.ContactListRepository {
	return a.contactListRepo
}

func (a *App) GetTransactionalNotificationRepository() domain.TransactionalNotificationRepository {
	return a.transactionalNotificationRepo
}

func (a *App) GetTelemetryRepository() domain.TelemetryRepository {
	return a.telemetryRepo
}

func (a *App) GetEmailQueueRepository() domain.EmailQueueRepository {
	return a.emailQueueRepo
}

func (a *App) GetTaskRepository() domain.TaskRepository {
	return a.taskRepo
}

func (a *App) GetEmailQueueWorker() *queue.EmailQueueWorker {
	return a.emailQueueWorker
}

func (a *App) GetEmailService() domain.EmailServiceInterface {
	return a.emailService
}

func (a *App) GetAuthService() interface{} {
	return a.authService
}

func (a *App) GetTransactionalNotificationService() domain.TransactionalNotificationService {
	return a.transactionalNotificationService
}

// GetAutomationScheduler returns the automation scheduler instance
func (a *App) GetAutomationScheduler() *service.AutomationScheduler {
	return a.automationScheduler
}

// GetTaskScheduler returns the task scheduler instance.
// Used by tests that drive the live scheduler directly, bypassing app.Start()'s
// delayed-start goroutine.
func (a *App) GetTaskScheduler() *service.TaskScheduler {
	return a.taskScheduler
}

// GetAuditLogService exposes the audit recorder (integration tests trigger
// the retention purge through it instead of waiting a day).
func (a *App) GetAuditLogService() *service.AuditLogService {
	return a.auditLogService
}

// GetWebAnalyticsBuffer exposes the ingest buffer (integration tests flush it
// deterministically instead of waiting for the ticker).
func (a *App) GetWebAnalyticsBuffer() *service.WebAnalyticsBuffer {
	return a.webAnalyticsBuffer
}

// GetDataRetentionService returns the data retention service (integration tests run it).
func (a *App) GetDataRetentionService() *service.DataRetentionService {
	return a.dataRetentionService
}

// GetOAuthService exposes the OAuth authorization server, whose metadata
// document fetcher the integration suite replaces.
func (a *App) GetOAuthService() *service.OAuthService {
	return a.oauthService
}

// SetHandler allows setting a custom HTTP handler
func (a *App) SetHandler(handler http.Handler) {
	a.mux = handler.(*http.ServeMux)
}

// incrementActiveRequests atomically increments the active request counter
func (a *App) incrementActiveRequests() {
	atomic.AddInt64(&a.activeRequests, 1)
	a.requestWg.Add(1)
}

// decrementActiveRequests atomically decrements the active request counter
func (a *App) decrementActiveRequests() {
	atomic.AddInt64(&a.activeRequests, -1)
	a.requestWg.Done()
}

// getActiveRequestCount returns the current number of active requests
func (a *App) getActiveRequestCount() int64 {
	return atomic.LoadInt64(&a.activeRequests)
}

// GetActiveRequestCount returns the current number of active requests (public interface method)
func (a *App) GetActiveRequestCount() int64 {
	return a.getActiveRequestCount()
}

// SetShutdownTimeout sets the timeout for graceful shutdown
func (a *App) SetShutdownTimeout(timeout time.Duration) {
	a.shutdownTimeout = timeout
	a.logger.WithField("shutdown_timeout", timeout).Info("Shutdown timeout configured")
}

// GetShutdownContext returns the shutdown context for components that need to watch for shutdown
func (a *App) GetShutdownContext() context.Context {
	return a.shutdownCtx
}

// isShuttingDown returns true if the application is in shutdown mode
func (a *App) isShuttingDown() bool {
	select {
	case <-a.shutdownCtx.Done():
		return true
	default:
		return false
	}
}

// gracefulShutdownMiddleware wraps HTTP handlers to track active requests
func (a *App) gracefulShutdownMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check if we're shutting down
		if a.isShuttingDown() {
			// Return 503 Service Unavailable if we're shutting down
			http.Error(w, "Server is shutting down", http.StatusServiceUnavailable)
			return
		}

		// Track this request
		a.incrementActiveRequests()
		defer a.decrementActiveRequests()

		// Call the next handler
		next.ServeHTTP(w, r)
	})
}

// Ensure App implements AppInterface
var _ AppInterface = (*App)(nil)
