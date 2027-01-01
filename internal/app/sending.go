package app

import (
	"context"
	"sync"
	"time"

	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// webhookBudget bounds the work of one delivery of an email provider.
const webhookBudget = 10 * time.Second

// sendingEngine takes every email of the workspaces, and sends them.
type sendingEngine struct {
	admission *sending.Admission
	control   *sending.BroadcastControl
	returns   *sending.Returns
	worker    *sending.Worker
	metrics   *sending.Metrics

	// mu orders start and stop: the server can be told to stop while it is still starting.
	mu      sync.Mutex
	stopped bool
}

// newSendingEngine builds the engine, not started. The worker tells the other servers about the work that
// this one takes, so everything that takes some announces it there.
func (a *App) newSendingEngine() *sendingEngine {
	repo, secrets := a.sendingRepo, a.config.Security
	index := repository.NewWorkspaceWorkRepository(a.db)
	builder := service.NewSendingEmailBuilder(a.emailService, a.templateRepo, a.listRepo, a.broadcastRepo, repo, a.dataFeedFetcher)
	attempts := sending.NewAttempts(repo, builder, builder, a.workspaceRepo, a.logger, append([]string{secrets.SecretKey}, secrets.PreviousSecretKeys...)...)
	worker := sending.NewWorker(repo, index, attempts,
		sending.NewBroadcasts(repo, a.workspaceRepo, a.logger, sending.BroadcastConfig{}),
		sending.NewSweep(repo),
		sending.NewEffects(repo, a.systemNotificationService, a.logger),
		sending.NewChainAlerts(repo, a.workspaceRepo),
		sending.NewMaintenance(repo, a.logger, sending.MaintenanceConfig{}),
		a.workspaceRepo, a.logger,
		sending.WorkerConfig{PerIntegration: a.config.EmailQueue.Concurrency, PerSMTP: a.config.EmailQueue.SMTPConcurrency})
	repo.OnNews(worker.Touch)

	return &sendingEngine{
		admission: sending.NewAdmission(repo, builder, a.workspaceRepo, a.transactionalNotificationRepo, worker, a.logger, sending.AdmissionConfig{
			SecretKey: secrets.SecretKey, PreviousSecretKeys: secrets.PreviousSecretKeys, DemoMode: a.config.IsDemo(),
		}),
		control: sending.NewBroadcastControl(repo, a.workspaceRepo, a.templateRepo, a.dataFeedFetcher, worker, a.logger),
		returns: sending.NewReturns(repo, service.SameAddress, a.config.Database.MaxConnectionsPerDB, a.logger),
		worker:  worker,
		metrics: sending.NewMetrics(repo, index, a.workspaceRepo, a.logger, sending.MetricsConfig{}),
	}
}

// start sends the emails until stop, and does nothing after it. A demo sends none.
func (e *sendingEngine) start(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopped {
		return nil
	}
	if err := e.worker.Start(ctx); err != nil {
		return err
	}
	return e.metrics.Start(ctx)
}

// stop claims no more emails, and waits for those that are leaving.
func (e *sendingEngine) stop() {
	e.mu.Lock()
	e.stopped = true
	e.mu.Unlock()
	e.worker.Stop()
	e.metrics.Stop()
}
