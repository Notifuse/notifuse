package service

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/mailer"
)

// DataRetentionDefaultsSettingKey is the system setting holding the deployment defaults (D6).
const DataRetentionDefaultsSettingKey = "data_retention_defaults"

// DataRetentionLastRunSettingKey is the system setting holding when the last daily run ended,
// so a server that was down at 05:00 UTC catches up when it starts.
const DataRetentionLastRunSettingKey = "data_retention_last_run"

// Run budgets: a first run on a large workspace spreads over several days rather than
// flooding webhook subscribers with contact.deleted deliveries or holding the database.
const (
	retentionContactBatch  = 200
	retentionContactBudget = 5000
	retentionDrainBatch    = 200
	// Each contact a run purges takes one pass in that run and another in a later one. The
	// oldest requests go first, so there is room for both: a purge that uses its whole
	// budget every day still erases the history of its contacts the same day.
	retentionDrainBudget     = 2 * retentionContactBudget
	retentionCategoryBatch   = 5000
	retentionCategoryBudget  = 500000
	retentionRunsShown       = 20
	retentionEventNamesShown = 200
)

// contactHistoryEraser erases what a contact deleted by the purge left behind (ContactService).
type contactHistoryEraser interface {
	// EraseDeletedContacts returns the errors of the requests that failed, by request.
	EraseDeletedContacts(ctx context.Context, workspaceID string, requests []domain.ErasureRequest) map[string]error
}

// backfillTasks finds and updates the workspace's engagement backfill task (TaskRepository).
type backfillTasks interface {
	List(ctx context.Context, workspace string, filter domain.TaskFilter) ([]*domain.Task, int, error)
	Update(ctx context.Context, workspace string, task *domain.Task) error
}

// auditRecorder writes one audit row (AuditLogService).
type auditRecorder interface {
	Record(ctx context.Context, log *domain.AuditLog)
}

// DataRetentionService configures and runs the data retention policies. Only SetPolicy and
// SetDefaults ask the licence (G7); the run never does and must never be made to: a policy
// saved under a key keeps running after it lapses, and licensing never blocks a deletion (D3).
type DataRetentionService struct {
	workspaces domain.WorkspaceRepository
	settings   domain.SettingRepository
	repo       domain.DataRetentionRepository
	eraser     contactHistoryEraser
	auth       domain.AuthService
	mailer     mailer.Mailer
	audit      auditRecorder
	// entitlements answers whether this deployment may configure a policy (G7).
	entitlements domain.EntitlementProvider
	tasks        backfillTasks
	logger       logger.Logger
	now          func() time.Time
}

// NewDataRetentionService creates the service.
func NewDataRetentionService(workspaces domain.WorkspaceRepository, settings domain.SettingRepository, repo domain.DataRetentionRepository,
	eraser contactHistoryEraser, auth domain.AuthService, m mailer.Mailer, audit auditRecorder,
	entitlements domain.EntitlementProvider, log logger.Logger) *DataRetentionService {
	return &DataRetentionService{
		workspaces: workspaces, settings: settings, repo: repo, eraser: eraser, auth: auth,
		mailer: m, audit: audit, entitlements: entitlements, logger: log, now: time.Now,
	}
}

// licensed answers whether the deployment may configure a policy (G7). A nil provider leaves
// the gate inert, the convention of the other gates; production always passes one, and
// app_license_wiring_test.go checks it.
func (s *DataRetentionService) licensed() bool {
	return s.entitlements == nil || s.entitlements.Entitlements().Has(domain.FeatureDataRetention)
}

// SetTaskRepository supplies the task repository, for RetryBackfill.
func (s *DataRetentionService) SetTaskRepository(tasks backfillTasks) {
	s.tasks = tasks
}

// RetryBackfill puts a failed or paused engagement backfill task back in the queue (owners
// only). tasks.reset cannot: it only restarts recurring tasks, and the backfill runs once.
func (s *DataRetentionService) RetryBackfill(ctx context.Context, workspaceID string) error {
	ctx, _, err := s.authenticate(ctx, workspaceID, true)
	if err != nil {
		return err
	}
	if s.tasks == nil {
		return fmt.Errorf("the task repository is not set")
	}
	tasks, _, err := s.tasks.List(ctx, workspaceID, domain.TaskFilter{
		Type:   []string{domain.DataRetentionBackfillTaskType},
		Status: []domain.TaskStatus{domain.TaskStatusFailed, domain.TaskStatusPaused},
		Limit:  1,
	})
	if err != nil {
		return err
	}
	if len(tasks) == 0 {
		return domain.NewValidationError("there is no failed engagement backfill to run again")
	}
	task := tasks[0]
	now := s.now()
	task.Status = domain.TaskStatusPending
	task.RetryCount = 0
	task.ErrorMessage = nil
	task.NextRunAfter = &now
	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetWorkspace, workspaceID, "")
	}
	return s.tasks.Update(ctx, workspaceID, task)
}

// SetClock replaces the service's clock: the integration tests move it past a change's date.
func (s *DataRetentionService) SetClock(now func() time.Time) {
	s.now = now
}

// DataRetentionView is what dataRetention.get returns.
type DataRetentionView struct {
	// Policy is the workspace's own policy in force (nil: the deployment defaults).
	Policy *domain.DataRetentionPolicy `json:"policy,omitempty"`
	// Pending is the change that waits, if any.
	Pending *domain.PendingRetentionChange `json:"pending,omitempty"`
	// InForce is every category's period applied today; PendingDays what applies once
	// every waiting change (the workspace's and the defaults') is due, at PendingAt.
	InForce     map[domain.RetentionCategory]int `json:"in_force"`
	PendingDays map[domain.RetentionCategory]int `json:"pending_days,omitempty"`
	PendingAt   *time.Time                       `json:"pending_at,omitempty"`
	Defaults    map[domain.RetentionCategory]int `json:"defaults"`
	Categories  []domain.RetentionCategorySpec   `json:"categories"`
	// BackfillReady: the engagement of the contacts collected before 45 has been read back.
	// Until then the inactive-contact category deletes nobody.
	BackfillReady bool                   `json:"backfill_ready"`
	Runs          []*domain.RetentionRun `json:"runs"`
	// EventNames are the custom event names the workspace has received, for the picker of
	// the events that count as engagement.
	EventNames []string `json:"event_names"`
}

// DataRetentionPreview is what a policy would remove if it applied now.
type DataRetentionPreview struct {
	Categories map[domain.RetentionCategory]domain.RetentionCategoryResult `json:"categories"`
	// Pending says whether saving this policy waits RetentionPendingDelay, and until when.
	Pending   bool       `json:"pending"`
	PendingAt *time.Time `json:"pending_at,omitempty"`
}

func (s *DataRetentionService) authenticate(ctx context.Context, workspaceID string, owner bool) (context.Context, *domain.User, error) {
	ctx, user, userWorkspace, err := s.auth.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return ctx, nil, fmt.Errorf("failed to authenticate user: %w", err)
	}
	if owner && userWorkspace.Role != "owner" {
		return ctx, nil, &domain.ErrUnauthorized{Message: "Only workspace owners can change the data retention policy"}
	}
	return ctx, user, nil
}

// Defaults reads the deployment defaults; nil when root never set any. Any other failure is
// an error: falling back to the built-in periods could delete what root chose to keep.
func (s *DataRetentionService) Defaults(ctx context.Context) (*domain.RetentionDefaults, error) {
	setting, err := s.settings.Get(ctx, DataRetentionDefaultsSettingKey)
	var notFound *domain.ErrSettingNotFound
	if errors.As(err, &notFound) || (err == nil && (setting == nil || setting.Value == "")) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read the data retention defaults: %w", err)
	}
	var defaults domain.RetentionDefaults
	if err := json.Unmarshal([]byte(setting.Value), &defaults); err != nil {
		return nil, fmt.Errorf("unreadable data retention defaults: %w", err)
	}
	return &defaults, nil
}

// EffectiveDays returns a category's period in force for a workspace, for the hourly sweeps
// of webhook deliveries and failed emails. 0 when the defaults cannot be read: the sweep then
// keeps everything until they can, rather than deleting with periods root may have changed.
func (s *DataRetentionService) EffectiveDays(ctx context.Context, workspace *domain.Workspace, category domain.RetentionCategory) int {
	defaults, err := s.Defaults(ctx)
	if err != nil {
		s.logger.WithField("error", err.Error()).Error("Data retention defaults unreadable; the sweep keeps everything this time")
		return 0
	}
	inForce, _, _ := domain.RetentionInForce(workspace.Settings.DataRetention, defaults, s.now())
	return inForce.Days[category]
}

// planSave is what saving a policy does, shared by the save and its preview: a policy that
// deletes no more than the one in force replaces it at once and clears what waited; one that
// deletes more waits RetentionPendingDelay, unless the very same policy already waits, which
// keeps its date. newlyPending says the owners must be told.
func planSave(stored *domain.DataRetentionSettings, policy *domain.DataRetentionPolicy, defaults *domain.RetentionDefaults, now time.Time) (next *domain.DataRetentionSettings, newlyPending bool) {
	next = &domain.DataRetentionSettings{}
	if stored != nil {
		copied := *stored
		next = &copied
	}
	next.Due(now)
	current := domain.Resolve(next.Policy, defaults.ResolvedDefaults(now))
	requested := domain.Resolve(policy, defaults.ResolvedDefaults(now))
	switch {
	case !requested.DeletesMore(current):
		next.Policy, next.Pending = policy, nil
	case next.Pending == nil || !reflect.DeepEqual(next.Pending.Policy, policy):
		next.Pending = &domain.PendingRetentionChange{Policy: policy, EffectiveAt: now.Add(domain.RetentionPendingDelay), RequestedAt: now}
		newlyPending = true
	}
	return next, newlyPending
}

func normalizedPolicy(policy *domain.DataRetentionPolicy) (*domain.DataRetentionPolicy, error) {
	if policy == nil {
		policy = &domain.DataRetentionPolicy{}
	}
	if err := policy.Validate(); err != nil {
		return nil, domain.NewValidationError(err.Error())
	}
	policy = policy.Clone()
	policy.Normalize()
	return policy, nil
}

// Get returns the workspace's retention settings, what is in force and the last runs.
func (s *DataRetentionService) Get(ctx context.Context, workspaceID string) (*DataRetentionView, error) {
	ctx, _, err := s.authenticate(ctx, workspaceID, false)
	if err != nil {
		return nil, err
	}
	workspace, err := s.workspaces.GetByID(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	defaults, err := s.Defaults(ctx)
	if err != nil {
		return nil, err
	}
	inForce, pending, at := domain.RetentionInForce(workspace.Settings.DataRetention, defaults, now)
	view := &DataRetentionView{
		InForce:    inForce.Days,
		PendingAt:  at,
		Defaults:   defaults.ResolvedDefaults(now),
		Categories: domain.RetentionCategorySpecs,
	}
	if pending != nil {
		view.PendingDays = pending.Days
	}
	if settings := workspace.Settings.DataRetention; settings != nil {
		view.Policy = settings.Policy
		view.Pending = settings.Pending
		if view.Pending != nil && !now.Before(view.Pending.EffectiveAt) {
			view.Policy, view.Pending = view.Pending.Policy, nil
		}
	}
	if view.BackfillReady, err = s.repo.BackfillCompleted(ctx, workspaceID); err != nil {
		return nil, err
	}
	if view.Runs, err = s.repo.ListRuns(ctx, workspaceID, retentionRunsShown); err != nil {
		return nil, err
	}
	if view.Runs == nil {
		view.Runs = []*domain.RetentionRun{}
	}
	// The names only feed a picker: a failure to read them leaves it empty, never the page.
	if view.EventNames, err = s.repo.CustomEventNames(ctx, workspaceID, retentionEventNamesShown); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Warn("Failed to list custom event names")
		view.EventNames = []string{}
	}
	return view, nil
}

// Preview counts what a policy would remove if it applied now, category by category, and
// says whether saving it would wait. Never gated by the licence.
func (s *DataRetentionService) Preview(ctx context.Context, workspaceID string, policy *domain.DataRetentionPolicy) (*DataRetentionPreview, error) {
	ctx, _, err := s.authenticate(ctx, workspaceID, false)
	if err != nil {
		return nil, err
	}
	policy, err = normalizedPolicy(policy)
	if err != nil {
		return nil, err
	}
	workspace, err := s.workspaces.GetByID(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	defaults, err := s.Defaults(ctx)
	if err != nil {
		return nil, err
	}
	requested := domain.Resolve(policy, defaults.ResolvedDefaults(now))

	// Whether saving it waits, and until when, exactly as SetPolicy decides.
	preview := &DataRetentionPreview{Categories: map[domain.RetentionCategory]domain.RetentionCategoryResult{}}
	if next, _ := planSave(workspace.Settings.DataRetention, policy, defaults, now); next.Pending != nil {
		at := next.Pending.EffectiveAt
		preview.Pending, preview.PendingAt = true, &at
	}
	for _, spec := range domain.RetentionCategorySpecs {
		days := requested.Days[spec.Category]
		result := domain.RetentionCategoryResult{Days: days}
		if days == 0 {
			result.Skipped = "off"
			preview.Categories[spec.Category] = result
			continue
		}
		before := now.AddDate(0, 0, -days)
		switch spec.Category {
		case domain.RetentionInactiveContacts:
			ready, err := s.repo.BackfillCompleted(ctx, workspaceID)
			if err != nil {
				return nil, err
			}
			if !ready {
				result.Skipped = "backfill_pending"
				break
			}
			result.Affected, result.OptOutsKept, err = s.repo.CountExpiredContacts(ctx, workspaceID, domain.ExpiredContactsQuery{
				EngagedBefore: before, ExemptListIDs: requested.ExemptListIDs, ExemptSegmentIDs: requested.ExemptSegmentIDs,
				EngagementEventNames: requested.EngagementEventNames,
			})
			if err != nil {
				return nil, err
			}
		case domain.RetentionWebAnalytics:
			months, err := s.repo.WebAnalyticsMonthsBefore(ctx, workspaceID, before)
			if err != nil {
				return nil, err
			}
			result.Affected = int64(len(months))
		default:
			if result.Affected, err = s.repo.CountCategory(ctx, workspaceID, spec.Category, before); err != nil {
				return nil, err
			}
		}
		preview.Categories[spec.Category] = result
	}
	return preview, nil
}

// errRetentionConflict: the settings moved between the read and the write.
var errRetentionConflict = errors.New("the data retention settings changed meanwhile; read them again")

// SetPolicy saves a workspace's policy (owners only). The parts that delete less apply at
// once; if it deletes more than the policy in force, it waits RetentionPendingDelay, and the
// owners are told by email (D7). Saving the same waiting policy again keeps its date.
func (s *DataRetentionService) SetPolicy(ctx context.Context, workspaceID string, policy *domain.DataRetentionPolicy) (*domain.DataRetentionSettings, error) {
	ctx, user, err := s.authenticate(ctx, workspaceID, true)
	if err != nil {
		return nil, err
	}
	policy, err = normalizedPolicy(policy)
	if err != nil {
		return nil, err
	}
	// A segment that uses the expiring-soon condition cannot be exempt: its members would be
	// exempt, leave it, match again, and join again at every rebuild.
	if looping, err := s.repo.SegmentsUsingRetentionCondition(ctx, workspaceID, policy.ExemptSegmentIDs); err != nil {
		return nil, err
	} else if len(looping) > 0 {
		return nil, domain.NewValidationError(fmt.Sprintf("a segment that uses the data retention condition cannot be exempt: %s", strings.Join(looping, ", ")))
	}
	workspace, err := s.workspaces.GetByID(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	defaults, err := s.Defaults(ctx)
	if err != nil {
		return nil, err
	}
	stored := workspace.Settings.DataRetention
	// G7: without a licence, a save may only switch categories off, remove exemptions, or
	// keep what the workspace has in force or waiting.
	if !s.licensed() && domain.RetentionPolicyNeedsLicence(stored, policy, defaults.ResolvedDefaults(now)) {
		return nil, domain.NewFeatureNotLicensedError(domain.FeatureDataRetention)
	}
	revision := 0
	if stored != nil {
		revision = stored.Revision
	}
	next, newlyPending := planSave(stored, policy, defaults, now)
	if newlyPending && user != nil {
		next.Pending.RequestedBy = user.Email
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetWorkspace, workspaceID, workspace.Name)
		audit.SetChanges(domain.AuditDiff(stored, next))
	}
	written, err := s.workspaces.SetDataRetentionSettings(ctx, workspaceID, revision, next)
	if err != nil {
		return nil, err
	}
	if !written {
		return nil, &domain.ErrRetentionConflict{Message: errRetentionConflict.Error()}
	}
	s.syncMirror(ctx, workspaceID, next, defaults, now)
	if newlyPending {
		s.notifyOwners(ctx, workspace, next.Pending.EffectiveAt)
	}
	return next, nil
}

// syncMirror writes the contact policy the segment condition reads (D13). A failure is logged:
// the next run writes it again, so it lasts a day at most.
func (s *DataRetentionService) syncMirror(ctx context.Context, workspaceID string, settings *domain.DataRetentionSettings, defaults *domain.RetentionDefaults, now time.Time) {
	if err := s.repo.WriteContactPolicyMirror(ctx, workspaceID, domain.ContactPolicyMirrorAt(settings, defaults, now)); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Warn("Failed to write the data retention mirror; the next run writes it")
	}
}

// CancelPending drops the change that waits (owners only).
func (s *DataRetentionService) CancelPending(ctx context.Context, workspaceID string) (*domain.DataRetentionSettings, error) {
	ctx, _, err := s.authenticate(ctx, workspaceID, true)
	if err != nil {
		return nil, err
	}
	workspace, err := s.workspaces.GetByID(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	stored := workspace.Settings.DataRetention
	if stored == nil || stored.Pending == nil {
		return stored, nil
	}
	next := *stored
	if next.Due(s.now()) {
		// Too late: it applied. The owner saves the policy they want instead.
		return nil, domain.NewValidationError("the change has already taken effect")
	}
	next.Pending = nil
	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetWorkspace, workspaceID, workspace.Name)
		audit.SetChanges(domain.AuditDiff(stored, &next))
	}
	written, err := s.workspaces.SetDataRetentionSettings(ctx, workspaceID, stored.Revision, &next)
	if err != nil {
		return nil, err
	}
	if !written {
		return nil, &domain.ErrRetentionConflict{Message: errRetentionConflict.Error()}
	}
	if defaults, err := s.Defaults(ctx); err == nil {
		s.syncMirror(ctx, workspaceID, &next, defaults, s.now())
	}
	return &next, nil
}

// SetDefaults saves the deployment defaults (root, checked by the caller). A default that
// deletes more waits RetentionPendingDelay, and the owners of every workspace it reaches
// are told (D6, D7).
func (s *DataRetentionService) SetDefaults(ctx context.Context, categories map[domain.RetentionCategory]int) (*domain.RetentionDefaults, error) {
	for category, days := range categories {
		if err := domain.ValidateRetentionDays(category, days); err != nil {
			return nil, domain.NewValidationError(err.Error())
		}
	}
	now := s.now()
	stored, err := s.Defaults(ctx)
	if err != nil {
		return nil, err
	}
	currentDays := stored.ResolvedDefaults(now)
	// What root asks for, for every category: one it leaves out goes back to its built-in
	// default. Stored whole, so the pending change replaces every category when it applies
	// rather than laying itself over the old values.
	requested := domain.BuiltinRetentionDefaults()
	for k, v := range categories {
		requested[k] = v
	}
	// G7, as for a workspace policy.
	if !s.licensed() && domain.RetentionDefaultsNeedLicence(stored, requested, now) {
		return nil, domain.NewFeatureNotLicensedError(domain.FeatureDataRetention)
	}
	next := &domain.RetentionDefaults{Categories: currentDays}
	deletesMore := domain.Resolve(nil, requested).DeletesMore(domain.Resolve(nil, currentDays))
	if !deletesMore {
		next.Categories = requested
	} else {
		next.Pending = &domain.PendingRetentionDefaults{Categories: requested, EffectiveAt: now.Add(domain.RetentionPendingDelay)}
		if stored != nil && stored.Pending != nil && now.Before(stored.Pending.EffectiveAt) && reflect.DeepEqual(stored.Pending.Categories, requested) {
			next.Pending.EffectiveAt = stored.Pending.EffectiveAt
			deletesMore = false // already announced
		}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	if err := s.settings.Set(ctx, DataRetentionDefaultsSettingKey, string(raw)); err != nil {
		return nil, err
	}
	workspaces, err := s.workspaces.List(ctx)
	if err != nil {
		s.logger.WithField("error", err.Error()).Error("Failed to list workspaces after a change of the data retention defaults")
		return next, nil
	}
	if deletesMore {
		s.notifyInheritingWorkspaces(ctx, workspaces, stored, next, now)
	}
	// Every workspace may inherit from the defaults: their mirrors change too.
	for _, workspace := range workspaces {
		s.syncMirror(ctx, workspace.ID, workspace.Settings.DataRetention, next, now)
	}
	return next, nil
}

// notifyInheritingWorkspaces emails the owners of the workspaces the new defaults reach.
func (s *DataRetentionService) notifyInheritingWorkspaces(ctx context.Context, workspaces []*domain.Workspace, before, after *domain.RetentionDefaults, now time.Time) {
	for _, workspace := range workspaces {
		current, _, _ := domain.RetentionInForce(workspace.Settings.DataRetention, before, now)
		_, pending, at := domain.RetentionInForce(workspace.Settings.DataRetention, after, now)
		if pending != nil && at != nil && pending.DeletesMore(current) {
			s.notifyOwners(ctx, workspace, *at)
		}
	}
}

func (s *DataRetentionService) notifyOwners(ctx context.Context, workspace *domain.Workspace, effectiveAt time.Time) {
	if s.mailer == nil {
		return
	}
	users, err := s.workspaces.GetWorkspaceUsersWithEmail(ctx, workspace.ID)
	if err != nil {
		s.logger.WithField("workspace_id", workspace.ID).WithField("error", err.Error()).Error("Failed to list owners for the data retention notice")
		return
	}
	for _, user := range users {
		if user.Role != "owner" || user.Email == "" {
			continue
		}
		if err := s.mailer.SendDataRetentionPending(user.Email, workspace.ID, workspace.Name, effectiveAt, user.Language); err != nil {
			s.logger.WithField("workspace_id", workspace.ID).WithField("error", err.Error()).Error("Failed to send the data retention notice")
		}
	}
}

// ListRuns returns the last runs.
func (s *DataRetentionService) ListRuns(ctx context.Context, workspaceID string, limit int) ([]*domain.RetentionRun, error) {
	ctx, _, err := s.authenticate(ctx, workspaceID, false)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	runs, err := s.repo.ListRuns(ctx, workspaceID, limit)
	if runs == nil && err == nil {
		runs = []*domain.RetentionRun{}
	}
	return runs, err
}

// ExportRuns writes the runs as CSV: one line per run and category. Counts only.
func (s *DataRetentionService) ExportRuns(ctx context.Context, workspaceID string, w io.Writer) error {
	runs, err := s.ListRuns(ctx, workspaceID, 1000)
	if err != nil {
		return err
	}
	out := csv.NewWriter(w)
	if err := out.Write([]string{"run_id", "started_at", "finished_at", "status", "category", "days", "affected", "opt_outs_kept", "remaining", "skipped", "error"}); err != nil {
		return err
	}
	for _, run := range runs {
		finished := ""
		if run.FinishedAt != nil {
			finished = run.FinishedAt.UTC().Format(time.RFC3339)
		}
		categories := make([]string, 0, len(run.Results))
		for c := range run.Results {
			categories = append(categories, string(c))
		}
		sort.Strings(categories)
		for _, c := range categories {
			r := run.Results[domain.RetentionCategory(c)]
			if err := out.Write([]string{run.ID, run.StartedAt.UTC().Format(time.RFC3339), finished, string(run.Status), c,
				strconv.Itoa(r.Days), strconv.FormatInt(r.Affected, 10), strconv.FormatInt(r.OptOutsKept, 10),
				strconv.FormatBool(r.Remaining), r.Skipped, r.Error}); err != nil {
				return err
			}
		}
	}
	out.Flush()
	return out.Error()
}

// RunAll runs every workspace once, and goes on past a workspace that fails.
func (s *DataRetentionService) RunAll(ctx context.Context) {
	workspaces, err := s.workspaces.List(ctx)
	if err != nil {
		s.logger.WithField("error", err.Error()).Error("Failed to list workspaces for data retention")
		return
	}
	defaults, err := s.Defaults(ctx)
	if err != nil {
		// Running with the built-in periods could delete what root chose to keep.
		s.logger.WithField("error", err.Error()).Error("Data retention defaults unreadable; no run today")
		return
	}
	for _, workspace := range workspaces {
		if ctx.Err() != nil {
			return
		}
		if err := s.RunWorkspace(ctx, workspace, defaults); err != nil {
			s.logger.WithField("workspace_id", workspace.ID).WithField("error", err.Error()).Error("Data retention run failed")
		}
	}
	if err := s.settings.Set(ctx, DataRetentionLastRunSettingKey, s.now().UTC().Format(time.RFC3339)); err != nil {
		s.logger.WithField("error", err.Error()).Warn("Failed to record the data retention run")
	}
}

// LastRunAt returns when the last daily run over every workspace ended; false when none has.
func (s *DataRetentionService) LastRunAt(ctx context.Context) (time.Time, bool) {
	setting, err := s.settings.Get(ctx, DataRetentionLastRunSettingKey)
	if err != nil || setting == nil {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, setting.Value)
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}

// RunWorkspace applies the policy in force to one workspace: categories in a fixed order,
// inactive contacts first so their history goes in the same run, each isolated from the
// others. It records a run report and an audit entry with counts only. It returns nil
// without a report when another server holds the workspace's lock.
func (s *DataRetentionService) RunWorkspace(ctx context.Context, workspace *domain.Workspace, defaults *domain.RetentionDefaults) error {
	release, ok, err := s.repo.TryLock(ctx, workspace.ID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	defer release()

	now := s.now()
	s.applyDueChange(ctx, workspace, now)
	s.syncMirror(ctx, workspace.ID, workspace.Settings.DataRetention, defaults, now)
	inForce, _, _ := domain.RetentionInForce(workspace.Settings.DataRetention, defaults, now)

	run := &domain.RetentionRun{
		ID: uuid.New().String(), StartedAt: now, Status: domain.RetentionRunRunning,
		Policy: inForce.Days, Results: map[domain.RetentionCategory]domain.RetentionCategoryResult{},
	}
	if err := s.repo.InsertRun(ctx, workspace.ID, run); err != nil {
		return err
	}

	failed := false
	for _, spec := range domain.RetentionCategorySpecs {
		days := inForce.Days[spec.Category]
		result := domain.RetentionCategoryResult{Days: days}
		if days > 0 {
			before := now.AddDate(0, 0, -days)
			switch spec.Category {
			case domain.RetentionInactiveContacts:
				result = s.purgeContacts(ctx, workspace.ID, run.ID, inForce, before, result)
			case domain.RetentionWebAnalytics:
				result = s.dropWebAnalytics(ctx, workspace.ID, before, now, result)
			case domain.RetentionMessageHistory:
				result = s.emptyOldMessages(ctx, workspace.ID, before, result)
			default:
				result = s.purgeCategory(ctx, workspace.ID, spec.Category, before, inForce.EngagementEventNames, result)
			}
		} else {
			result.Skipped = "off"
		}
		// Whatever the contact category did, the history of contacts already deleted is
		// finished: a run that stopped half-way left it on the queue.
		if spec.Category == domain.RetentionInactiveContacts {
			failures, remaining, err := s.drainErasureQueue(ctx, workspace.ID)
			if err != nil {
				result.Error = joinErrors(result.Error, err.Error())
			} else if failures > 0 {
				result.Error = joinErrors(result.Error, fmt.Sprintf("the history of %d deleted contacts could not be erased; retried next run", failures))
			}
			result.Remaining = result.Remaining || remaining
		}
		if result.Error != "" {
			failed = true
		}
		run.Results[spec.Category] = result
	}

	finished := s.now()
	run.FinishedAt = &finished
	run.Status = domain.RetentionRunCompleted
	if failed {
		run.Status = domain.RetentionRunPartial
	}
	if err := s.repo.FinishRun(ctx, workspace.ID, run); err != nil {
		s.logger.WithField("workspace_id", workspace.ID).WithField("error", err.Error()).Error("Failed to record the data retention run")
	}
	s.recordAudit(ctx, workspace, run)
	return nil
}

// applyDueChange writes a waiting change whose date has come as the policy in force, so the
// console shows it as such. A conflict is left to the next run: the run applies it anyway.
func (s *DataRetentionService) applyDueChange(ctx context.Context, workspace *domain.Workspace, now time.Time) {
	stored := workspace.Settings.DataRetention
	if stored == nil || stored.Pending == nil || now.Before(stored.Pending.EffectiveAt) {
		return
	}
	next := *stored
	next.Due(now)
	if _, err := s.workspaces.SetDataRetentionSettings(ctx, workspace.ID, stored.Revision, &next); err != nil {
		s.logger.WithField("workspace_id", workspace.ID).WithField("error", err.Error()).Warn("Failed to apply a due data retention change")
	}
}

func joinErrors(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

func (s *DataRetentionService) purgeContacts(ctx context.Context, workspaceID, runID string, policy domain.EffectiveRetention, before time.Time, result domain.RetentionCategoryResult) domain.RetentionCategoryResult {
	ready, err := s.repo.BackfillCompleted(ctx, workspaceID)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	if !ready {
		result.Skipped = "backfill_pending"
		return result
	}
	// An exemption that cannot be trusted (a list or segment gone, a segment being rebuilt)
	// skips the category: purging without it could delete the very contacts it protects.
	missing, err := s.repo.MissingExemptions(ctx, workspaceID, policy.ExemptListIDs, policy.ExemptSegmentIDs)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	if len(missing) > 0 {
		result.Skipped = "exemption_unavailable"
		return result
	}
	q := domain.ExpiredContactsQuery{
		EngagedBefore: before, ExemptListIDs: policy.ExemptListIDs, ExemptSegmentIDs: policy.ExemptSegmentIDs,
		EngagementEventNames: policy.EngagementEventNames, Limit: retentionContactBatch,
	}
	for result.Affected < retentionContactBudget {
		if ctx.Err() != nil {
			result.Remaining = true
			return result
		}
		contactIDs, err := s.repo.ListExpiredContacts(ctx, workspaceID, q)
		if err != nil {
			result.Error = err.Error()
			return result
		}
		if len(contactIDs) == 0 {
			return result
		}
		deleted, optOuts, err := s.repo.DeleteExpiredContacts(ctx, workspaceID, runID, q, contactIDs)
		if errors.Is(err, domain.ErrRetentionExemptionUnavailable) {
			result.Skipped = "exemption_unavailable"
			return result
		}
		if err != nil {
			result.Error = err.Error()
			return result
		}
		result.Affected += int64(len(deleted))
		result.OptOutsKept += optOuts
		q.AfterContactID = contactIDs[len(contactIDs)-1]
		if len(contactIDs) < retentionContactBatch {
			return result
		}
	}
	result.Remaining = true
	return result
}

// drainErasureQueue finishes the erasure requests of the contacts that were deleted, by the
// purge or by a deletion that stopped half way, up to a budget. The repository leaves out the
// requests whose contact still exists: its rows are a live contact's. The eraser keeps a
// request it finishes too soon after the deletion, and the next run finishes it again and
// closes it. One whose erasure fails goes to the back of the queue and the drain goes on; it
// is counted, and the next run tries it again.
//
// Each request is read once in a run: the queue is read along (enqueued_at, id), up to the
// time the drain began. That time is read here, after the contacts of this run were purged,
// so their requests are in it. A failed request can go back exactly at that time: it is
// remembered, and skipped.
func (s *DataRetentionService) drainErasureQueue(ctx context.Context, workspaceID string) (failures int, remaining bool, err error) {
	until, err := s.repo.ErasureQueueBound(ctx, workspaceID)
	if err != nil {
		return 0, false, err
	}
	failed := map[string]struct{}{}
	var after *domain.ErasureRequest
	done := 0
	for done < retentionDrainBudget {
		if ctx.Err() != nil {
			return failures, true, nil
		}
		requests, err := s.repo.ErasureQueue(ctx, workspaceID, until, after, min(retentionDrainBatch, retentionDrainBudget-done))
		if err != nil {
			return failures, false, err
		}
		if len(requests) == 0 {
			return failures, false, nil
		}
		after = &requests[len(requests)-1]
		requests = slices.DeleteFunc(slices.Clone(requests), func(request domain.ErasureRequest) bool {
			_, seen := failed[request.ID]
			return seen
		})
		done += len(requests)
		errs := s.eraser.EraseDeletedContacts(ctx, workspaceID, requests)
		for _, request := range requests {
			if err := errs[request.ID]; err != nil {
				s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Warn("Failed to erase the history of a deleted contact")
				failed[request.ID] = struct{}{}
				failures++
				if err := s.repo.Requeue(ctx, workspaceID, request.ID); err != nil {
					return failures, false, err
				}
			}
		}
	}
	return failures, true, nil
}

func (s *DataRetentionService) purgeCategory(ctx context.Context, workspaceID string, category domain.RetentionCategory, before time.Time, names []string, result domain.RetentionCategoryResult) domain.RetentionCategoryResult {
	for result.Affected < retentionCategoryBudget {
		if ctx.Err() != nil {
			result.Remaining = true
			return result
		}
		n, err := s.repo.PurgeCategory(ctx, workspaceID, category, before, retentionCategoryBatch, names)
		if err != nil {
			result.Error = err.Error()
			return result
		}
		result.Affected += n
		if n < retentionCategoryBatch {
			return result
		}
	}
	result.Remaining = true
	return result
}

// emptyOldMessages empties the messages older than before. Some must wait, because their email can still
// leave: the run goes past them, and the next one comes back to them.
func (s *DataRetentionService) emptyOldMessages(ctx context.Context, workspaceID string, before time.Time, result domain.RetentionCategoryResult) domain.RetentionCategoryResult {
	var at domain.OldMessagesPosition
	for examined := 0; examined < retentionCategoryBudget; examined += retentionCategoryBatch {
		if ctx.Err() != nil {
			result.Remaining = true
			return result
		}
		emptied, next, more, err := s.repo.EmptyOldMessages(ctx, workspaceID, before, at, retentionCategoryBatch)
		if err != nil {
			result.Error = err.Error()
			return result
		}
		result.Affected += emptied
		if !more {
			return result
		}
		at = next
	}
	result.Remaining = true
	return result
}

func (s *DataRetentionService) dropWebAnalytics(ctx context.Context, workspaceID string, before, now time.Time, result domain.RetentionCategoryResult) domain.RetentionCategoryResult {
	months, err := s.repo.WebAnalyticsMonthsBefore(ctx, workspaceID, before)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	for _, month := range months {
		if err := s.repo.DropWebAnalyticsMonth(ctx, workspaceID, month, now); err != nil {
			result.Error = err.Error()
			return result
		}
		result.Affected++
	}
	return result
}

func (s *DataRetentionService) recordAudit(ctx context.Context, workspace *domain.Workspace, run *domain.RetentionRun) {
	if s.audit == nil {
		return
	}
	counts := map[string]any{}
	for category, result := range run.Results {
		if result.Affected > 0 || result.Error != "" || result.Remaining {
			counts[string(category)] = map[string]any{
				"affected": result.Affected, "opt_outs_kept": result.OptOutsKept, "remaining": result.Remaining, "failed": result.Error != "",
			}
		}
	}
	if len(counts) == 0 {
		return // nothing happened: no row
	}
	outcome := domain.AuditOutcomeSuccess
	if run.Status != domain.RetentionRunCompleted {
		outcome = domain.AuditOutcomeFailure
	}
	s.audit.Record(ctx, &domain.AuditLog{
		WorkspaceID: workspace.ID,
		Action:      domain.AuditActionRetentionPurged,
		Category:    domain.AuditCategoryWorkspaces,
		Outcome:     outcome,
		ActorType:   domain.AuditActorSystem,
		TargetType:  domain.AuditTargetWorkspace,
		TargetID:    workspace.ID,
		TargetName:  workspace.Name,
		Metadata:    map[string]any{"run_id": run.ID, "categories": counts},
	})
}
