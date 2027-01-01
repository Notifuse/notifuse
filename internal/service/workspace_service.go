package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/crypto"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/mailer"
	"github.com/Notifuse/notifuse/pkg/trackingtoken"
	"github.com/asaskevich/govalidator"
	"github.com/google/uuid"
)

type WorkspaceService struct {
	repo                   domain.WorkspaceRepository
	userRepo               domain.UserRepository
	taskRepo               domain.TaskRepository
	logger                 logger.Logger
	userService            domain.UserServiceInterface
	authService            domain.AuthService
	mailer                 mailer.Mailer
	config                 *config.Config
	contactService         domain.ContactService
	listService            domain.ListService
	contactListService     domain.ContactListService
	templateService        domain.TemplateService
	webhookRegService      domain.WebhookRegistrationService
	supabaseService        *SupabaseService
	secretKey              string
	dnsVerificationService CustomDomainVerifier
	blogService            blogCacheClearer
	entitlements           domain.EntitlementProvider
	invitationAuth         WorkspaceInvitationAuth
	// dkimKeys drops the cached DKIM keys of a deleted workspace, so that a workspace
	// created again under the same ID never signs with them.
	dkimKeys interface{ Invalidate(workspaceID string) }
	// turnstileSecrets asks Cloudflare whether it knows a Turnstile secret key before the
	// key protects sign-ups. Nil means no check.
	turnstileSecrets turnstileSecretChecker
	sendingWorkHints sendingWorkHints
}

// blogCacheClearer empties the cache of rendered blog pages. *BlogService is the production one.
type blogCacheClearer interface {
	ClearCache()
}

// turnstileSecretChecker reports domain.ErrBotProtectionMisconfigured for a Turnstile secret
// key Cloudflare does not know. *TurnstileService is the production one.
type turnstileSecretChecker interface {
	CheckSecret(ctx context.Context, secret string) error
}

// SetDKIMKeyStore gives the service the key store EmailService signs with.
func (s *WorkspaceService) SetDKIMKeyStore(store interface{ Invalidate(workspaceID string) }) {
	s.dkimKeys = store
}

// SetTurnstileSecretChecker gives the service the check it runs on a Turnstile secret key
// before the key protects sign-ups.
func (s *WorkspaceService) SetTurnstileSecretChecker(checker turnstileSecretChecker) {
	s.turnstileSecrets = checker
}

// clearBlogCache drops the cached blog pages, which carry the sign-up protection's site key.
// The guard covers callers that pass an untyped nil for the blog service.
func (s *WorkspaceService) clearBlogCache() {
	if s.blogService != nil {
		s.blogService.ClearCache()
	}
}

// CustomDomainVerifier checks that a custom endpoint's domain points to this instance.
// *DNSVerificationService is the production one.
//
//go:generate mockgen -destination=./mocks/mock_custom_domain_verifier.go -package=mocks github.com/Notifuse/notifuse/internal/service CustomDomainVerifier
type CustomDomainVerifier interface {
	VerifyDomainOwnership(ctx context.Context, url string) error
}

// NewWorkspaceService builds the service. The entitlement provider is a REQUIRED positional
// parameter, not a trailing variadic. The variadic saved editing some fifty construction
// sites and cost the feature: app.go kept calling this with the old argument count, the
// provider was nil in production, and G1 and G3 below were dead while every test was green.
// Omitting the argument must be a compile error.
//
// An unlicensed deployment does NOT pass nil here — it passes a provider that answers
// CommunityEntitlements, and the gates refuse.
func NewWorkspaceService(
	repo domain.WorkspaceRepository,
	userRepo domain.UserRepository,
	taskRepo domain.TaskRepository,
	logger logger.Logger,
	userService domain.UserServiceInterface,
	authService domain.AuthService,
	mailerInstance mailer.Mailer,
	config *config.Config,
	contactService domain.ContactService,
	listService domain.ListService,
	contactListService domain.ContactListService,
	templateService domain.TemplateService,
	webhookRegService domain.WebhookRegistrationService,
	secretKey string,
	supabaseService *SupabaseService,
	dnsVerificationService CustomDomainVerifier,
	blogService blogCacheClearer,
	entitlements domain.EntitlementProvider,
	invitationAuth WorkspaceInvitationAuth,
) *WorkspaceService {
	return &WorkspaceService{
		repo:                   repo,
		userRepo:               userRepo,
		taskRepo:               taskRepo,
		logger:                 logger,
		userService:            userService,
		authService:            authService,
		mailer:                 mailerInstance,
		config:                 config,
		contactService:         contactService,
		listService:            listService,
		contactListService:     contactListService,
		templateService:        templateService,
		webhookRegService:      webhookRegService,
		secretKey:              secretKey,
		supabaseService:        supabaseService,
		dnsVerificationService: dnsVerificationService,
		blogService:            blogService,
		entitlements:           entitlements,
		invitationAuth:         invitationAuth,
	}
}

// WorkspaceInvitationAuth is what accepting an invitation needs to open a session in one
// transaction, under the invitee's lock, and to hold it for the second factor when the
// invitee has two-factor authentication.
type WorkspaceInvitationAuth struct {
	Tx           domain.SystemTxRunner
	AuthTx       domain.AuthTxRepository
	TwoFactor    domain.TwoFactorRepository
	InvitationTx domain.InvitationTxRepository
	// SessionExpiry is how long the session lasts; zero means 30 days.
	SessionExpiry time.Duration
}

// isLicensedFor reports whether this deployment may use a licensed capability.
//
// It reads the signed key and nothing else. In particular it sits ABOVE every owner
// short-circuit: a configured ROOT_EMAIL is synthesised as an owner with FullPermissions on
// every workspace, so a gate that consulted the caller's role would be invisible to exactly
// the person being sold to.
//
// A nil provider leaves the gate inert. That is the state of a WorkspaceService built without
// licensing — the many test constructions that predate it — and it is NOT the unlicensed
// state: an unlicensed deployment has a provider, that provider answers
// CommunityEntitlements, and the gates below refuse. Production wiring always passes one.
func (s *WorkspaceService) isLicensedFor(feature domain.Feature) bool {
	if s.entitlements == nil {
		return true
	}
	return s.entitlements.Entitlements().Has(feature)
}

// licensedWorkspaceQuota returns the ceiling the licence puts on workspace creation.
// domain.UnlimitedWorkspaces means no ceiling, which is also what an unwired provider returns.
func (s *WorkspaceService) licensedWorkspaceQuota() int {
	if s.entitlements == nil {
		return domain.UnlimitedWorkspaces
	}
	return s.entitlements.Entitlements().MaxWorkspaces
}

// UserOwnsAWorkspace reports whether the user holds the owner role in at least one workspace.
// It reads memberships only: the root user owns every workspace without a membership row, so
// callers check the root email first.
func (s *WorkspaceService) UserOwnsAWorkspace(ctx context.Context, userID string) (bool, error) {
	userWorkspaces, err := s.repo.GetUserWorkspaces(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("failed to read the user's workspaces: %w", err)
	}
	for _, uw := range userWorkspaces {
		if uw != nil && uw.Role == "owner" {
			return true, nil
		}
	}
	return false, nil
}

// ListWorkspaces returns all workspaces for a user
func (s *WorkspaceService) ListWorkspaces(ctx context.Context) ([]*domain.Workspace, error) {
	user, err := s.authService.AuthenticateUserFromContext(ctx)
	if err != nil {
		return nil, err
	}

	// Platform admins (ROOT_EMAIL) have owner access to every workspace, so they see them all,
	// from a session that passed the second factor when they have two-factor authentication.
	if s.config.IsRootEmail(user.Email) {
		if err := s.authService.RequireCompliantRootSession(ctx); err != nil {
			return nil, err
		}
		return s.repo.List(ctx)
	}

	userWorkspaces, err := s.repo.GetUserWorkspaces(ctx, user.ID)
	if err != nil {
		s.logger.WithField("user_id", user.ID).WithField("error", err.Error()).Error("Failed to get user workspaces")
		return nil, err
	}

	// Return empty array if user has no workspaces
	if len(userWorkspaces) == 0 {
		return []*domain.Workspace{}, nil
	}

	workspaces := make([]*domain.Workspace, 0, len(userWorkspaces))
	for _, uw := range userWorkspaces {
		workspace, err := s.repo.GetByID(ctx, uw.WorkspaceID)
		if err != nil {
			s.logger.WithField("workspace_id", uw.WorkspaceID).WithField("user_id", user.ID).WithField("error", err.Error()).Error("Failed to get workspace by ID")
			return nil, err
		}
		workspaces = append(workspaces, workspace)
	}

	return workspaces, nil
}

// GetWorkspace returns a workspace by ID if the user has access
func (s *WorkspaceService) GetWorkspace(ctx context.Context, id string) (*domain.Workspace, error) {
	// Check if this is a system call that should bypass authentication
	if ctx.Value(domain.SystemCallKey) == nil {
		// Validate user has access to the workspace. Platform admins (ROOT_EMAIL) get
		// owner access to every workspace via the AuthService override.
		var userWorkspace *domain.UserWorkspace
		var err error
		ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("failed to authenticate user: %w", err)
		}

		// Read or write: the console derives access from read || write, so a member holding
		// only workspace:write reaches Settings and must be able to load the workspace it edits.
		if !userWorkspace.HasPermission(domain.PermissionResourceWorkspace, domain.PermissionTypeRead) &&
			!userWorkspace.HasPermission(domain.PermissionResourceWorkspace, domain.PermissionTypeWrite) {
			return nil, domain.NewPermissionError(
				domain.PermissionResourceWorkspace,
				domain.PermissionTypeRead,
				"Insufficient permissions: read access to workspace required",
			)
		}
	}

	workspace, err := s.repo.GetByID(ctx, id)
	if err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to get workspace by ID")
		return nil, err
	}

	return workspace, nil
}

// workspaceSetupTimeout bounds what follows the creation of a workspace, detached from
// the request: the owner membership, contact, list and tasks.
const workspaceSetupTimeout = 5 * time.Minute

// ensureCustomDomainIsFree refuses a custom endpoint URL whose host is another
// workspace's custom domain, comparing hosts without case, port or trailing dot.
func (s *WorkspaceService) ensureCustomDomainIsFree(ctx context.Context, workspaceID, endpoint string) error {
	host := trackingtoken.HostOf(endpoint)
	if host == "" {
		return nil
	}
	endpoints, err := s.repo.ListCustomEndpoints(ctx)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to read the custom domains in use")
		return fmt.Errorf("failed to check the custom domain: %w", err)
	}
	for id, other := range endpoints {
		if id != workspaceID && trackingtoken.SameHostname(host, trackingtoken.HostOf(other)) {
			return domain.ValidationError{Message: fmt.Sprintf("the custom domain %s is already used by another workspace", host)}
		}
	}
	return nil
}

// CreateWorkspace creates a new workspace and adds the creator as owner
func (s *WorkspaceService) CreateWorkspace(ctx context.Context, id string, name string, websiteURL string, logoURL string, coverURL string, timezone string, fileManager domain.FileManagerSettings, defaultLanguage string, languages []string) (*domain.Workspace, error) {
	user, err := s.authService.AuthenticateUserFromContext(ctx)
	if err != nil {
		return nil, err
	}

	// Only allow root user to create workspaces
	if !s.config.IsRootEmail(user.Email) {
		s.logger.WithField("user_email", user.Email).WithField("root_email", s.config.RootEmail).Error("Non-root user attempted to create workspace")
		return nil, &domain.ErrUnauthorized{Message: "only root user can create workspaces"}
	}
	// A root user with two-factor authentication creates workspaces only from a session
	// that passed it, even where the instance does not require it.
	if err := s.authService.RequireCompliantRootSession(ctx); err != nil {
		return nil, err
	}

	if err := domain.ValidateNewWorkspaceID(id); err != nil {
		return nil, fmt.Errorf("invalid workspace: %w", err)
	}
	if err := validateChangedFileManagerEndpoint(fileManager, domain.FileManagerSettings{}); err != nil {
		return nil, err
	}
	if err := fileManager.CheckSentCiphertext(domain.FileManagerSettings{}); err != nil {
		return nil, err
	}

	// Two independent ceilings, and the tighter one wins.
	//
	// s.config.MaxWorkspaces is the operator's own limit, pushed by the Notifuse Cloud control
	// plane (0 = unlimited, for backward compatibility with self-hosted). The licence quota is
	// what a self-hosted deployment bought (domain.UnlimitedWorkspaces = -1 = no ceiling,
	// domain.CommunityMaxWorkspaces when there is no valid key).
	//
	// They report different errors on purpose. The plan limit is a 403 with nothing for sale,
	// so a Cloud deployment configured below its licence quota keeps the refusal it has today,
	// unchanged. The licence quota is a 402 the console turns into a purchase prompt.
	//
	// Enforced at creation and only at creation: a deployment already holding more workspaces
	// than its quota keeps every one of them. Nothing is deleted, disabled, hidden or made
	// read-only.
	//
	// A negative quota of any magnitude means "no ceiling": only -1 is ever minted, but
	// comparing a count against -5 is not a behaviour anybody designed.
	licenseQuota := s.licensedWorkspaceQuota()
	licenseCapped := licenseQuota >= 0
	if s.config.MaxWorkspaces > 0 || licenseCapped {
		count, err := s.repo.CountWorkspaces(ctx)
		if err != nil {
			s.logger.WithField("error", err.Error()).Error("Failed to count workspaces")
			return nil, err
		}
		if s.config.MaxWorkspaces > 0 && count >= s.config.MaxWorkspaces {
			return nil, &domain.ErrWorkspaceLimitReached{
				Limit:   s.config.MaxWorkspaces,
				Current: count,
			}
		}
		if licenseCapped && count >= licenseQuota {
			return nil, &domain.ErrWorkspaceQuotaReached{
				Limit:   licenseQuota,
				Current: count,
			}
		}
	}

	randomSecretKey, err := GenerateSecureKey(32) // 32 bytes = 256 bits
	if err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to generate secure key")
		return nil, err
	}

	// For development environments, use a fixed secret key
	if s.config.IsDevelopment() {
		randomSecretKey = "secret_key_for_dev_env"
	}

	webAnalyticsDefaults := domain.DefaultWebFilters()
	workspace := &domain.Workspace{
		ID:   id,
		Name: name,
		Settings: domain.WorkspaceSettings{
			WebsiteURL:           websiteURL,
			LogoURL:              logoURL,
			CoverURL:             coverURL,
			Timezone:             timezone,
			FileManager:          fileManager,
			SecretKey:            randomSecretKey,
			EmailTrackingEnabled: true,
			EmailTracking:        domain.DefaultEmailTrackingSettings(),
			DefaultLanguage:      defaultLanguage,
			Languages:            languages,
			WebAnalytics: &domain.WebAnalyticsSettings{
				Enabled:                false,
				BounceThresholdSeconds: domain.WebAnalyticsDefaultBounceThresholdSeconds,
				Filters:                webAnalyticsDefaults,
				FiltersVersion:         domain.ComputeWebFiltersVersion(webAnalyticsDefaults),
				GeoEnabled:             true,
				GeoStoreCity:           true,
				GeoStoreRegion:         true,
				GeoCoordsPrecision:     2,
			},
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}

	if err := workspace.Validate(s.secretKey); err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to validate workspace")
		return nil, err
	}

	// check if workspace already exists
	if existingWorkspace, _ := s.repo.GetByID(ctx, id); existingWorkspace != nil {
		s.logger.WithField("workspace_id", id).Error("Workspace already exists")
		return nil, domain.ErrWorkspaceAlreadyExists
	}

	// From here on, detached from the request: a client disconnecting mid-way must not
	// leave a registered workspace without its owner membership, contact or list.
	// Values (the audit entry among them) are kept. The repository bounds the creation
	// itself; what follows gets its own bound once the workspace exists.
	detached := context.WithoutCancel(ctx)
	if err := s.repo.Create(detached, workspace); err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to create workspace")
		return nil, err
	}
	ctx, cancel := context.WithTimeout(detached, workspaceSetupTimeout)
	defer cancel()

	// Create the permanent tasks of the workspace (segment queue and recompute) as soon as
	// its row exists, before any step below can return early, and under the lock every
	// restore takes, so a restore running at the same time creates no second one.
	if _, err := s.taskRepo.RestorePermanentTasks(ctx, id); err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to create the permanent tasks of the workspace")
		// Don't fail workspace creation: the next periodic restore creates them
		// (TaskService.restorePermanentTasksIfDue).
	}

	// Add the creator as owner
	userWorkspace := &domain.UserWorkspace{
		UserID:      user.ID,
		WorkspaceID: id,
		Role:        "owner",
		Permissions: domain.FullPermissions,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}

	if err := userWorkspace.Validate(); err != nil {
		s.logger.WithField("workspace_id", id).WithField("user_id", user.ID).WithField("error", err.Error()).Error("Failed to validate user workspace")
		return nil, err
	}

	if err := s.repo.AddUserToWorkspace(ctx, userWorkspace); err != nil {
		s.logger.WithField("workspace_id", id).WithField("user_id", user.ID).WithField("error", err.Error()).Error("Failed to add user to workspace")
		return nil, err
	}

	// Get user details to create contact
	userDetails, err := s.userService.GetUserByID(ctx, user.ID)
	if err != nil {
		s.logger.WithField("user_id", user.ID).WithField("error", err.Error()).Error("Failed to get user details for contact creation")
		return nil, err
	}

	// Create contact for the owner
	contact := &domain.Contact{
		Email:     userDetails.Email,
		FirstName: &domain.NullableString{String: userDetails.Name, IsNull: false},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}

	if err := contact.Validate(); err != nil {
		s.logger.WithField("workspace_id", id).WithField("user_id", user.ID).WithField("error", err.Error()).Error("Failed to validate contact")
		return nil, err
	}

	operation := s.contactService.UpsertContact(ctx, id, contact)
	if operation.Action == domain.UpsertContactOperationError {
		s.logger.WithField("workspace_id", id).WithField("user_id", user.ID).WithField("error", operation.Error).Error("Failed to create contact for owner")
		return nil, fmt.Errorf("%s", operation.Error)
	}

	// create a default list for the workspace
	list := &domain.List{
		ID:            "test",
		Name:          "Test List",
		IsDoubleOptin: false,
		IsPublic:      false,
		Description:   "This is a test list",
		CreatedAt:     time.Now().UTC(),
		UpdatedAt:     time.Now().UTC(),
	}

	err = s.listService.CreateList(ctx, id, list)
	if err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to create default list for workspace")
		return nil, err
	}

	err = s.listService.SubscribeToLists(ctx, &domain.SubscribeToListsRequest{
		WorkspaceID: id,
		Contact: domain.Contact{
			Email: userDetails.Email,
		},
		ListIDs: []string{list.ID},
	}, true)
	if err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to create default contact list for workspace")
		return nil, err
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetWorkspace(id)
		audit.SetTarget(domain.AuditTargetWorkspace, id, name)
	}

	return workspace, nil
}

// validateChangedFileManagerEndpoint refuses an endpoint the file storage service could not
// use (domain.ValidateStorageEndpoint). Only a new or changed endpoint is checked: one
// stored before the rule must not block saving unrelated settings, which resubmit it.
func validateChangedFileManagerEndpoint(updated, stored domain.FileManagerSettings) error {
	if updated.Endpoint == "" || updated.Endpoint == stored.Endpoint {
		return nil
	}
	return domain.ValidateStorageEndpoint(updated.Endpoint)
}

// preserveFileManagerSecret keeps the stored S3 credential when the caller's file
// manager block carries none.
//
// The sibling of preserveEmailProviderSecrets, and for the same reason: reads never
// carry the secret (redactWorkspace), so a client echoing the settings object back
// has nothing to put in the field, and FileManagerSettings.Validate is happy without
// one — the wipe saved clean and was unrecoverable.
//
// The stored secret is kept for the same access key and host only. Settings that
// point elsewhere need the secret typed again: the server would otherwise sign
// requests for another host with it (domain.SameStorageAccount).
//
// An empty block is left alone: that is a file manager being switched off, and its
// credential goes with it.
func preserveFileManagerSecret(updated *domain.FileManagerSettings, stored domain.FileManagerSettings) error {
	if err := updated.CheckSentCiphertext(stored); err != nil {
		return err
	}
	if updated.SecretKey != "" {
		return nil // the caller is rotating it deliberately
	}
	// Only the stored ciphertext passes the check above: sending it back is leaving the
	// secret out, and gives no right to use it elsewhere.
	updated.EncryptedSecretKey = ""
	if updated.Endpoint == "" && updated.Bucket == "" && updated.AccessKey == "" {
		return nil
	}
	if stored.EncryptedSecretKey == "" {
		return nil
	}
	if !domain.SameStorageAccount(*updated, stored) {
		return domain.NewValidationError("enter the file storage secret key again: the endpoint or the access key changed")
	}
	updated.EncryptedSecretKey = stored.EncryptedSecretKey
	return nil
}

// sameURL compares two optional URLs.
func sameURL(a, b *string) bool {
	return a == b || a != nil && b != nil && *a == *b
}

// checkCustomDomain refuses a new custom endpoint whose domain is taken, or does not point here.
func (s *WorkspaceService) checkCustomDomain(ctx context.Context, id string, current, requested *string) error {
	if requested == nil || *requested == "" || sameURL(current, requested) {
		return nil
	}
	// A domain belongs to one workspace: another workspace that saved it could show
	// its own pages and emails under this one's brand. Workspaces that shared one
	// before the rule may still edit its URL, as long as the host stays the same.
	// A host that cannot be read would pass the uniqueness check unseen.
	newHost := trackingtoken.HostOf(*requested)
	if newHost == "" {
		return domain.ValidationError{Message: "the custom endpoint URL has no valid domain"}
	}
	previousHost := ""
	if current != nil {
		previousHost = trackingtoken.HostOf(*current)
	}
	if !trackingtoken.SameHostname(previousHost, newHost) {
		if err := s.ensureCustomDomainIsFree(ctx, id, *requested); err != nil {
			return err
		}
	}

	// Verify DNS ownership
	if err := s.dnsVerificationService.VerifyDomainOwnership(ctx, *requested); err != nil {
		s.logger.
			WithField("workspace_id", id).
			WithField("domain", *requested).
			WithField("error", err.Error()).
			Warn("DNS verification failed")

		// In production, fail the request; in non-production, just log and continue
		if s.config.IsProduction() {
			// Return the validation error as-is without wrapping
			return err
		}

		s.logger.
			WithField("workspace_id", id).
			WithField("domain", *requested).
			Info("DNS verification failed but continuing in non-production environment")
	} else {
		s.logger.
			WithField("workspace_id", id).
			WithField("domain", *requested).
			Info("DNS verification successful")
	}
	return nil
}

// UpdateWorkspace updates a workspace if the user is an owner
func (s *WorkspaceService) UpdateWorkspace(ctx context.Context, id string, name string, settings domain.WorkspaceSettings) (*domain.Workspace, error) {
	// Check if user can access this workspace and is an owner. Platform admins (ROOT_EMAIL)
	// are synthesized as owners of every workspace by the AuthService override.
	var user *domain.User
	var userWorkspace *domain.UserWorkspace
	var err error
	ctx, user, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	if userWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", id).WithField("user_id", user.ID).WithField("role", userWorkspace.Role).Error("User is not an owner of the workspace")
		return nil, &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	stored, err := s.repo.GetByID(ctx, id)
	if err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to get existing workspace")
		return nil, err
	}
	// The domain is checked before the workspace is locked, because the check queries the DNS.
	requested := settings
	requested.PreserveOmitted(stored.Settings)
	if err := s.checkCustomDomain(ctx, id, stored.Settings.CustomEndpointURL, requested.CustomEndpointURL); err != nil {
		return nil, err
	}

	var auditBeforeName string
	var auditBeforeSettings domain.WorkspaceSettings
	existingWorkspace, err := s.changeSending(ctx, id, func(existingWorkspace *domain.Workspace) error {
		// Every field the assignment list below copies has a meaningful zero, so an
		// absent key and a deliberate blank arrive identical unless the decode said
		// which was which. Restore the stored value for each setting the body never
		// named, before anything reads settings.
		// Snapshot for the audit row before anything is overwritten. The struct copy
		// keeps the old values because the assignments below replace fields rather
		// than mutating them in place.
		auditBeforeName = existingWorkspace.Name
		auditBeforeSettings = existingWorkspace.Settings

		settings.PreserveOmitted(existingWorkspace.Settings)
		if !sameURL(settings.CustomEndpointURL, existingWorkspace.Settings.CustomEndpointURL) &&
			!sameURL(stored.Settings.CustomEndpointURL, existingWorkspace.Settings.CustomEndpointURL) {
			return &domain.InvalidStateError{Entity: "workspace", ID: id, Action: "update", Status: "changed meanwhile",
				Reason: "The custom endpoint URL was changed at the same time, reload the settings and try again"}
		}
		if err := validateChangedFileManagerEndpoint(settings.FileManager, existingWorkspace.Settings.FileManager); err != nil {
			return err
		}
		if err := preserveFileManagerSecret(&settings.FileManager, existingWorkspace.Settings.FileManager); err != nil {
			return err
		}

		// This assignment list is an allowlist, and the omissions are deliberate. Blog
		// and web analytics settings are absent because each has its own endpoint gated
		// on that feature's write permission — see SetBlogSettings. Adding them back
		// here would let an owner saving general settings silently overwrite config a
		// delegated manager owns, since these forms resubmit the whole settings object.
		// Any new feature-scoped settings block belongs in its own setter, not here.
		// The MCP switch is absent too: it is written only by SetMCPSettings, so a
		// workspaces.update carrying "mcp" leaves the stored switch as it was.
		existingWorkspace.Name = name
		existingWorkspace.Settings.WebsiteURL = settings.WebsiteURL
		existingWorkspace.Settings.LogoURL = settings.LogoURL
		existingWorkspace.Settings.CoverURL = settings.CoverURL
		existingWorkspace.Settings.Timezone = settings.Timezone
		existingWorkspace.Settings.FileManager = settings.FileManager
		existingWorkspace.Settings.TransactionalEmailProviderID = settings.TransactionalEmailProviderID
		existingWorkspace.Settings.MarketingEmailProviderID = settings.MarketingEmailProviderID
		// The chains are checked by changeSending.
		existingWorkspace.Settings.TransactionalFallbackIDs = settings.TransactionalFallbackIDs
		existingWorkspace.Settings.MarketingFallbackIDs = settings.MarketingFallbackIDs
		existingWorkspace.Settings.EmailTrackingEnabled = settings.EmailTrackingEnabled
		existingWorkspace.Settings.EmailTracking = settings.EmailTracking

		existingWorkspace.Settings.CustomEndpointURL = settings.CustomEndpointURL
		// Note: Custom field labels and blog settings are intentionally NOT updated here.
		// They are each managed exclusively via dedicated, permission-checked endpoints
		// (/api/workspaces.setCustomFieldLabels for labels, /api/workspaces.setBlogSettings
		// for the blog enable flag + config), which enforce granular permissions
		// (workspace:write and blog:write respectively) instead of requiring owner role.
		// This also prevents an owner's (possibly stale) settings save from clobbering
		// values set by a member. Existing labels and blog settings on existingWorkspace
		// are preserved as-is.
		existingWorkspace.Settings.DefaultLanguage = settings.DefaultLanguage
		existingWorkspace.Settings.Languages = settings.Languages

		// Handle template blocks - preserve existing blocks if not provided in update
		// Note: Template blocks should be managed via dedicated /api/templateBlocks.* endpoints
		// which support granular template permissions instead of requiring owner role.
		// This code is kept for backward compatibility.
		if settings.TemplateBlocks != nil {
			// Only update template blocks if explicitly provided in the request
			// Ensure they have proper timestamps and IDs
			for i := range settings.TemplateBlocks {
				block := &settings.TemplateBlocks[i]

				// If this is a new block (no ID), generate one and set created time
				if block.ID == "" {
					block.ID = uuid.New().String()
					block.Created = time.Now().UTC()
				}

				// Always update the Updated timestamp
				block.Updated = time.Now().UTC()
			}
			existingWorkspace.Settings.TemplateBlocks = settings.TemplateBlocks
		}
		// If settings.TemplateBlocks is nil, preserve existing template blocks (don't overwrite)

		if err := existingWorkspace.Validate(s.secretKey); err != nil {
			s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to validate workspace")
			return err
		}
		return nil
	})
	if err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to update workspace")
		return nil, err
	}

	// Blog themes are now created by the frontend when enabling the blog
	// No automatic theme creation in the backend

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetWorkspace, id, name)
		changes := domain.AuditDiff(auditBeforeSettings, existingWorkspace.Settings)
		if auditBeforeName != name {
			if changes == nil {
				changes = map[string]domain.AuditChange{}
			}
			changes["name"] = domain.AuditChange{Old: auditBeforeName, New: name}
		}
		audit.SetChanges(changes)
	}

	return existingWorkspace, nil
}

// DeleteWorkspace deletes a workspace if the user is an owner
func (s *WorkspaceService) DeleteWorkspace(ctx context.Context, id string) error {
	// Check if user can access this workspace and is the owner. Platform admins (ROOT_EMAIL)
	// are synthesized as owners of every workspace by the AuthService override.
	var user *domain.User
	var userWorkspace *domain.UserWorkspace
	var err error
	ctx, user, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, id)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	if userWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", id).WithField("user_id", user.ID).WithField("role", userWorkspace.Role).Error("User is not an owner of the workspace")
		return &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	// Get the workspace to retrieve all integrations
	workspace, err := s.repo.GetByID(ctx, id)
	if err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to get workspace")
		return err
	}

	// Delete all integrations before deleting the workspace
	for _, integration := range workspace.Integrations {
		err = s.deleteIntegration(ctx, id, integration.ID, true)
		if err != nil {
			s.logger.WithField("workspace_id", id).WithField("integration_id", integration.ID).WithField("error", err.Error()).Warn("Failed to delete integration during workspace deletion")
			// Continue with other integrations even if one fails
		}
	}

	// Delete all tasks for this workspace (including the queue processing task)
	if err := s.taskRepo.DeleteAll(ctx, id); err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Warn("Failed to delete tasks during workspace deletion")
		// Continue with workspace deletion even if task deletion fails
	}

	// After the integrations loop: DeleteIntegration names its own target, and
	// the row for workspaces.delete must name the workspace.
	domain.AuditFromContext(ctx).SetTarget(domain.AuditTargetWorkspace, id, workspace.Name)

	if err := s.repo.Delete(ctx, id); err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to delete workspace")
		return err
	}
	if s.dkimKeys != nil {
		s.dkimKeys.Invalidate(id)
	}

	return nil
}

// AddUserToWorkspace adds a user to a workspace if the requester is an owner
func (s *WorkspaceService) AddUserToWorkspace(ctx context.Context, workspaceID string, userID string, role string, permissions domain.UserPermissions) error {
	var user *domain.User
	var requesterWorkspace *domain.UserWorkspace
	var err error
	ctx, user, requesterWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check if requester is an owner (platform admins are synthesized as owners)
	if requesterWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", userID).WithField("requester_id", user.ID).WithField("role", requesterWorkspace.Role).Error("Requester is not an owner of the workspace")
		return &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	if err := permissions.Validate(); err != nil {
		return err
	}

	// Granular permissions are licensed; seating somebody with full ones is not. Defence in
	// depth: no HTTP route reaches this method today — it is on the service interface and
	// exercised by tests only — so the gate exists for the route somebody adds later, not for
	// a path a caller can take now.
	if !grantsFullPermissions(permissions) && !s.isLicensedFor(domain.FeatureRBAC) {
		return domain.NewFeatureNotLicensedError(domain.FeatureRBAC)
	}

	if err := s.ensureSeat(ctx, workspaceID, ""); err != nil {
		return err
	}

	// Use the permissions passed as parameter

	userWorkspace := &domain.UserWorkspace{
		UserID:      userID,
		WorkspaceID: workspaceID,
		Role:        role,
		Permissions: permissions,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}

	if err := userWorkspace.Validate(); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", userID).WithField("error", err.Error()).Error("Failed to validate user workspace")
		return err
	}

	if err := s.repo.AddUserToWorkspace(ctx, userWorkspace); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", userID).WithField("error", err.Error()).Error("Failed to add user to workspace")
		return err
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetUser, userID, "")
		audit.AddMetadata("role", role)
		audit.AddMetadata("scope", auditPermissionScope(permissions))
		audit.AddMetadata("resources", auditGrantedResources(permissions))
	}

	return nil
}

// RemoveUserFromWorkspace removes a user from a workspace if the requester is an owner
func (s *WorkspaceService) RemoveUserFromWorkspace(ctx context.Context, workspaceID string, userID string) error {
	// Check if requester is an owner (platform admins are synthesized as owners)
	var owner *domain.User
	var requesterWorkspace *domain.UserWorkspace
	var err error
	ctx, owner, requesterWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	if requesterWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", userID).WithField("requester_id", owner.ID).WithField("role", requesterWorkspace.Role).Error("Requester is not an owner of the workspace")
		return &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	// Prevent users from removing themselves
	if userID == owner.ID {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", userID).Error("Cannot remove self from workspace")
		return fmt.Errorf("cannot remove yourself from the workspace")
	}

	if err := s.repo.RemoveUserFromWorkspace(ctx, userID, workspaceID); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", userID).WithField("error", err.Error()).Error("Failed to remove user from workspace")
		return err
	}

	domain.AuditFromContext(ctx).SetTarget(domain.AuditTargetUser, userID, "")

	return nil
}

// TransferOwnership transfers the ownership of a workspace from the current owner to a member
func (s *WorkspaceService) TransferOwnership(ctx context.Context, workspaceID string, newOwnerID string, currentOwnerID string) error {
	// Authenticate the user
	var err error
	ctx, _, _, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check if current owner is actually an owner
	currentOwnerWorkspace, err := s.repo.GetUserWorkspace(ctx, currentOwnerID, workspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("current_owner_id", currentOwnerID).WithField("new_owner_id", newOwnerID).WithField("error", err.Error()).Error("Failed to get current owner workspace")
		return err
	}

	if currentOwnerWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", workspaceID).WithField("current_owner_id", currentOwnerID).WithField("role", currentOwnerWorkspace.Role).Error("Current owner is not an owner of the workspace")
		return &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	// Check if new owner exists and is a member
	newOwnerWorkspace, err := s.repo.GetUserWorkspace(ctx, newOwnerID, workspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("new_owner_id", newOwnerID).WithField("error", err.Error()).Error("Failed to get new owner workspace")
		return err
	}

	if newOwnerWorkspace.Role != "member" {
		s.logger.WithField("workspace_id", workspaceID).WithField("new_owner_id", newOwnerID).WithField("role", newOwnerWorkspace.Role).Error("New owner must be a current member of the workspace")
		return fmt.Errorf("new owner must be a current member of the workspace")
	}

	// Update new owner's role to owner
	newOwnerWorkspace.Role = "owner"
	newOwnerWorkspace.Permissions = domain.FullPermissions
	newOwnerWorkspace.UpdatedAt = time.Now().UTC()

	if err := s.repo.AddUserToWorkspace(ctx, newOwnerWorkspace); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("new_owner_id", newOwnerID).WithField("error", err.Error()).Error("Failed to update new owner's role")
		return err
	}

	// Update current owner's role to member
	currentOwnerWorkspace.Role = "member"
	currentOwnerWorkspace.UpdatedAt = time.Now().UTC()
	if err := s.repo.AddUserToWorkspace(ctx, currentOwnerWorkspace); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("current_owner_id", currentOwnerID).WithField("error", err.Error()).Error("Failed to update current owner's role")
		return err
	}

	return nil
}

// InviteMember creates an invitation for a user to join a workspace
func (s *WorkspaceService) InviteMember(ctx context.Context, workspaceID, email string, permissions domain.UserPermissions) (*domain.WorkspaceInvitation, string, error) {
	var inviter *domain.User
	var inviterWorkspace *domain.UserWorkspace
	var err error
	ctx, inviter, inviterWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, "", fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Owner-only (platform admins are synthesized as owners). An invitation carries an
	// arbitrary permission map, and for an email that already exists it seats the member
	// directly — so a scoped member, or a scoped API key, could otherwise mint an identity
	// with more access than its own.
	if inviterWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", workspaceID).WithField("requester_id", inviter.ID).WithField("role", inviterWorkspace.Role).Error("Requester is not an owner of the workspace")
		return nil, "", &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	// Validate email format
	if !govalidator.IsEmail(email) {
		return nil, "", fmt.Errorf("invalid email format")
	}

	if err := permissions.Validate(); err != nil {
		return nil, "", err
	}

	// Granular permissions are licensed. Inviting somebody with FULL permissions stays
	// available to every deployment, licensed or not — what is sold is the ability to hand out
	// a narrower grant, not the ability to grow a team.
	//
	// Only the creation of the invitation is gated. AcceptInvitation is deliberately not: an
	// invitation issued while licensed and accepted after the key lapsed must still let the
	// colleague in.
	if !grantsFullPermissions(permissions) && !s.isLicensedFor(domain.FeatureRBAC) {
		return nil, "", domain.NewFeatureNotLicensedError(domain.FeatureRBAC)
	}

	// Defense-in-depth: a configured platform admin (ROOT_EMAIL) already has owner access to
	// every workspace via the override, so inviting one is redundant. Rejecting it also closes a
	// theoretical path where inviting a not-yet-provisioned root address could create that root
	// identity through invitation acceptance.
	if s.config.IsRootEmail(email) {
		return nil, "", fmt.Errorf("cannot invite a platform admin email")
	}

	// Check if workspace exists
	workspace, err := s.repo.GetByID(ctx, workspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to get workspace for invitation")
		return nil, "", err
	}
	if workspace == nil {
		return nil, "", fmt.Errorf("workspace not found")
	}

	// The inviter's access was already verified by AuthenticateUserForWorkspace and the
	// owner check above, so no extra membership check is needed.

	// Check team member limit. This address's own pending invitation is left out of the
	// count: a resend refreshes the seat it already holds, and seating an existing account
	// below clears it, so neither may be refused for the seat it is about to reuse.
	if err := s.ensureSeat(ctx, workspaceID, email); err != nil {
		return nil, "", err
	}

	// Get inviter user details for the email
	inviterDetails, err := s.userService.GetUserByID(ctx, inviter.ID)
	if err != nil {
		s.logger.WithField("inviter_id", inviter.ID).WithField("error", err.Error()).Error("Failed to get inviter details")
		return nil, "", err
	}
	inviterName := inviterDetails.Name
	if inviterName == "" {
		inviterName = inviterDetails.Email
	}

	// The address's invitation, whatever case it was typed in. The upsert below keys on the
	// exact spelling, so a re-invite reuses this one's: otherwise "Jane@x.com" next to a
	// pending "jane@x.com" is a second row, holding a second seat.
	pending, err := s.repo.GetInvitationByEmail(ctx, workspaceID, email)
	switch {
	case err == nil:
		email = pending.Email
	case errors.Is(err, domain.ErrInvitationNotFound):
		pending = nil
	default:
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to look up the pending invitation")
		return nil, "", err
	}
	invitationPending := pending != nil && pending.ExpiresAt.After(time.Now().UTC())

	// Check if user already exists with this email. Case-insensitive: single sign-on creates
	// accounts under the provider's lower-cased address, and invitations keep the owner's typing.
	existingUser, err := s.userRepo.GetUserByEmailInsensitive(ctx, email)
	var userNotFound *domain.ErrUserNotFound
	if err != nil && !errors.As(err, &userNotFound) {
		// Not knowing the account is not knowing it is no API key's.
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to look up the invitee's account")
		return nil, "", fmt.Errorf("failed to look up user: %w", err)
	}
	if err == nil && existingUser != nil && existingUser.Type == domain.UserTypeAPIKey {
		// An API key account has an address of its own, under the API domain. Seating it
		// here would hand another workspace's key access to this one.
		return nil, "", &domain.ErrUnauthorized{Message: "this address belongs to an API key and cannot be invited"}
	}
	if err == nil && existingUser != nil {
		// User exists, check if they're already a member
		isMember, err := s.repo.IsUserWorkspaceMember(ctx, existingUser.ID, workspaceID)
		if err != nil {
			s.logger.WithField("workspace_id", workspaceID).WithField("user_id", existingUser.ID).WithField("error", err.Error()).Error("Failed to check if user is already a member")
			return nil, "", err
		}
		if isMember {
			return nil, "", fmt.Errorf("user is already a member of the workspace")
		}
	}
	// An account with no invitation waiting is seated directly. One that has an invitation it
	// has not accepted yet — typically an invitee who signed in with SSO first — is sent it
	// again instead: this is the console's Resend, and joining stays the invitee's choice.
	if err == nil && existingUser != nil && !invitationPending {
		// User exists but is not a member, add them as a member
		userWorkspace := &domain.UserWorkspace{
			UserID:      existingUser.ID,
			WorkspaceID: workspaceID,
			Role:        "member", // Always set invited users as members
			Permissions: permissions,
			CreatedAt:   time.Now().UTC(),
			UpdatedAt:   time.Now().UTC(),
		}
		err = s.repo.AddUserToWorkspace(ctx, userWorkspace)
		if err != nil {
			s.logger.WithField("workspace_id", workspaceID).WithField("user_id", existingUser.ID).WithField("error", err.Error()).Error("Failed to add user to workspace")
			return nil, "", err
		}

		// An expired invitation for the address is dead weight once the account is seated.
		// The membership stands either way.
		if pending != nil {
			if err := s.repo.DeleteInvitationByEmail(ctx, workspaceID, email); err != nil {
				s.logger.WithField("workspace_id", workspaceID).WithField("email", email).WithField("error", err.Error()).Warn("Failed to delete expired invitation after adding existing user")
			}
		}

		// Return nil invitation since user was directly added
		return nil, "", nil
	}

	// No account, or an account with its invitation still pending: create or refresh the
	// invitation.
	// Create an invitation. CreateInvitation may replace this id with the one of an existing
	// invitation for the address, so read it back from invitation.ID afterwards.
	expiresAt := time.Now().UTC().Add(15 * 24 * time.Hour) // 15 days

	invitation := &domain.WorkspaceInvitation{
		ID:          uuid.New().String(),
		WorkspaceID: workspaceID,
		InviterID:   inviter.ID,
		Email:       email,
		Permissions: permissions,
		ExpiresAt:   expiresAt,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}

	err = s.repo.CreateInvitation(ctx, invitation)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("email", email).WithField("error", err.Error()).Error("Failed to create workspace invitation")
		return nil, "", err
	}

	// Generate a JWT token with the invitation details
	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetInvitation, invitation.ID, email)
		audit.AddMetadata("scope", auditPermissionScope(permissions))
		audit.AddMetadata("resources", auditGrantedResources(permissions))
	}

	token := s.authService.GenerateInvitationToken(invitation)

	// Send invitation email in production mode.
	// This path only runs for invitees who do not yet have an account, so they
	// have no language preference of their own — the email is localized in the
	// inviter's language.
	if !s.config.IsDevelopment() {
		err = s.mailer.SendWorkspaceInvitation(email, workspace.Name, inviterName, token, inviterDetails.Language)
		if err != nil {
			s.logger.WithField("workspace_id", workspaceID).WithField("email", email).WithField("error", err.Error()).Error("Failed to send invitation email")
			// Continue even if email sending fails
		}

		// Only return the token in development mode
		return invitation, "", nil
	}

	// In development mode, return the token
	return invitation, token, nil
}

// SetUserPermissions sets the permissions for a user in a workspace
func (s *WorkspaceService) SetUserPermissions(ctx context.Context, workspaceID, userID string, permissions domain.UserPermissions) error {
	var userWorkspace *domain.UserWorkspace
	var err error
	ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check if the current user is the owner of the workspace (platform admins are synthesized as owners)
	if userWorkspace.Role != "owner" {
		return &domain.ErrUnauthorized{Message: "only workspace owners can manage user permissions"}
	}

	if err := permissions.Validate(); err != nil {
		return err
	}

	// Granular permissions are licensed; full access is not. The same rule as InviteMember and
	// CreateAPIKey: without the licence an owner may still put a member or an API key on full
	// access — including one holding a restricted set from when a key covered rbac — and only a
	// narrower set is refused. Rows already carrying restricted permissions keep them and keep
	// having them enforced: this gates the editor, never HasPermission.
	//
	// After the owner check and Validate on purpose, so a caller who may not edit permissions,
	// or who sent a malformed map, never learns the licence state through a 402. An empty map
	// is not full here — stored, it denies every verb — unlike CreateAPIKey's nil.
	if !grantsFullPermissions(permissions) && !s.isLicensedFor(domain.FeatureRBAC) {
		return domain.NewFeatureNotLicensedError(domain.FeatureRBAC)
	}

	// Check if the target user exists in the workspace
	targetUserWorkspace, err := s.repo.GetUserWorkspace(ctx, userID, workspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("target_user_id", userID).WithField("error", err.Error()).Error("Failed to get target user workspace")
		return fmt.Errorf("user is not a member of the workspace")
	}

	// Prevent owners from modifying their own permissions or other owners' permissions
	if targetUserWorkspace.Role == "owner" {
		return fmt.Errorf("cannot modify permissions for workspace owners")
	}

	// Update the user's permissions. SetPermissions is a bare assignment, so store a copy:
	// a membership row must never share a map with the caller.
	auditPrevious := maps.Clone(targetUserWorkspace.Permissions)
	targetUserWorkspace.SetPermissions(maps.Clone(permissions))
	targetUserWorkspace.UpdatedAt = time.Now().UTC()

	err = s.repo.UpdateUserWorkspacePermissions(ctx, targetUserWorkspace)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("target_user_id", userID).WithField("error", err.Error()).Error("Failed to update user permissions")
		return fmt.Errorf("failed to update user permissions: %w", err)
	}

	// Invalidate all sessions for the user whose permissions were changed
	// This ensures they can't continue using old sessions with outdated permissions
	sessions, err := s.userRepo.GetSessionsByUserID(ctx, userID)
	if err != nil {
		s.logger.WithField("target_user_id", userID).WithField("error", err.Error()).Warn("Failed to get user sessions for invalidation")
		// Don't fail the entire operation if we can't get sessions
	} else {
		for _, session := range sessions {
			err = s.userRepo.DeleteSession(ctx, session.ID)
			if err != nil {
				s.logger.WithField("target_user_id", userID).WithField("session_id", session.ID).WithField("error", err.Error()).Warn("Failed to delete user session")
				// Continue with other sessions even if one fails
			}
		}

		if len(sessions) > 0 {
			s.logger.WithField("target_user_id", userID).WithField("sessions_invalidated", len(sessions)).Info("Invalidated user sessions after permission change")
		}
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetUser, userID, "")
		audit.SetChanges(map[string]domain.AuditChange{
			"permissions": {Old: auditPrevious, New: permissions},
		})
		audit.AddMetadata("scope", auditPermissionScope(permissions))
	}

	return nil
}

// SetCustomFieldLabels updates the custom field display labels for a workspace.
// Unlike most workspace settings (which are owner-only via UpdateWorkspace), this
// is the dedicated, granular-permission path: it requires write access to the
// workspace resource, so workspace owners and members with workspace:write (e.g.
// "full access") can manage custom field labels.
func (s *WorkspaceService) SetCustomFieldLabels(ctx context.Context, workspaceID string, labels map[string]string) error {
	var userWorkspace *domain.UserWorkspace
	var err error
	ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing workspace settings
	if !userWorkspace.HasPermission(domain.PermissionResourceWorkspace, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceWorkspace,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to workspace required",
		)
	}

	// Update only the custom field labels of the stored workspace,
	// preserving all other settings.
	var auditPrevious map[string]string
	existingWorkspace, err := s.repo.Change(ctx, workspaceID, func(workspace *domain.Workspace) error {
		auditPrevious = workspace.Settings.CustomFieldLabels
		workspace.Settings.CustomFieldLabels = labels
		// Canonical validation (covers non-console API consumers too)
		return workspace.Settings.ValidateCustomFieldLabels()
	})
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to update custom field labels")
		return err
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetWorkspace, workspaceID, existingWorkspace.Name)
		audit.SetChanges(domain.AuditDiff(
			map[string]any{"custom_field_labels": auditPrevious},
			map[string]any{"custom_field_labels": labels},
		))
	}

	return nil
}

// SetCompanyCustomFieldLabels sets the labels of the companies' custom fields. Like
// SetCustomFieldLabels it needs workspace:write; unlike it, the repository writes the labels
// alone, so no other setting is read or rewritten.
func (s *WorkspaceService) SetCompanyCustomFieldLabels(ctx context.Context, workspaceID string, labels map[string]string) error {
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}
	if !userWorkspace.HasPermission(domain.PermissionResourceWorkspace, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceWorkspace,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to workspace required",
		)
	}
	if err := domain.ValidateCustomFieldLabelMap(labels); err != nil {
		return domain.ValidationError{Message: err.Error()}
	}
	existing, err := s.repo.GetByID(ctx, workspaceID)
	if err != nil {
		return err
	}
	if err := s.repo.SetCompanyCustomFieldLabels(ctx, workspaceID, labels); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to update company custom field labels")
		return err
	}
	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetWorkspace, workspaceID, existing.Name)
		audit.SetChanges(domain.AuditDiff(
			map[string]any{"company_custom_field_labels": existing.Settings.CompanyCustomFieldLabels},
			map[string]any{"company_custom_field_labels": labels},
		))
	}
	return nil
}

// SetBlogSettings updates the workspace-level blog configuration (the enable flag
// plus title/SEO/pagination/feed settings). Unlike UpdateWorkspace (owner-only),
// this is gated on the granular blog:write permission so a delegated blog manager
// can manage blog config. It loads the workspace and mutates only the blog fields,
// preserving all other settings.
//
// It lives on WorkspaceService rather than BlogService because blog settings are
// fields of the WorkspaceSettings entity, and workspace-entity writes all go
// through this service's repository. Moving it to BlogService for feature cohesion
// would split those writes across two services; the permission gate is orthogonal
// and works from either home.
func (s *WorkspaceService) SetBlogSettings(ctx context.Context, workspaceID string, enabled *bool, settings *domain.BlogSettings, settingsSpecified bool) error {
	var userWorkspace *domain.UserWorkspace
	var err error
	ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Blog settings follow the blog feature's own permission, not workspace:write.
	if !userWorkspace.HasPermission(domain.PermissionResourceBlog, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceBlog,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to blog required",
		)
	}

	// Update only the blog fields of the stored workspace, preserving all other settings.
	var auditBefore map[string]any
	existingWorkspace, err := s.repo.Change(ctx, workspaceID, func(existingWorkspace *domain.Workspace) error {
		// A nil flag is a body that named no blog_enabled. Both of its values are
		// meaningful, so writing the zero one here would read "say nothing" as "turn the
		// blog off" — which is what the console's fallback exists to work around.
		auditBefore = map[string]any{
			"blog_enabled":  existingWorkspace.Settings.BlogEnabled,
			"blog_settings": existingWorkspace.Settings.BlogSettings,
		}

		if enabled != nil {
			existingWorkspace.Settings.BlogEnabled = *enabled
		}

		// The same reasoning one field down, with one twist: absence cannot be read off the
		// pointer here, because nil is already the deliberate "clear it". So a body that named no
		// blog_settings says so separately, and the stored title, SEO block, pagination and feed
		// configuration stand — which is what the console's disable button sends whenever the
		// settings fields are not on screen.
		if settingsSpecified {
			existingWorkspace.Settings.BlogSettings = settings
		}

		// Canonical validation (covers non-console API consumers too). Validate has a
		// nil-receiver guard, so a nil settings (disable/clear) is fine.
		return existingWorkspace.Settings.BlogSettings.Validate()
	})
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to update blog settings")
		return err
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetWorkspace, workspaceID, existingWorkspace.Name)
		audit.SetChanges(domain.AuditDiff(auditBefore, map[string]any{
			"blog_enabled":  existingWorkspace.Settings.BlogEnabled,
			"blog_settings": existingWorkspace.Settings.BlogSettings,
		}))
	}

	return nil
}

// SetWebAnalyticsSettings replaces the workspace's web analytics settings.
// Like blog settings, it is gated by the feature's own permission rather than
// workspace:write, and it preserves every other workspace setting.
func (s *WorkspaceService) SetWebAnalyticsSettings(ctx context.Context, workspaceID string, settings *domain.WebAnalyticsSettings) error {
	var userWorkspace *domain.UserWorkspace
	var err error
	ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	if !userWorkspace.HasPermission(domain.PermissionResourceWebAnalytics, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceWebAnalytics,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to web_analytics required",
		)
	}

	if err := settings.ValidateForSave(); err != nil {
		return err
	}

	// The filters version drives backfill staleness detection; never trust a
	// client-supplied hash.
	if settings != nil {
		settings.FiltersVersion = domain.ComputeWebFiltersVersion(settings.Filters)
	}

	// No contacts:write gate here any more. It used to guard the two settings
	// that switched contact-timeline writing on; both are gone, because calling
	// identify() is now the opt-in and that decision is made in the customer's
	// own code with the workspace secret, not in this panel.

	_, err = s.repo.Change(ctx, workspaceID, func(workspace *domain.Workspace) error {
		if audit := domain.AuditFromContext(ctx); audit != nil {
			audit.SetTarget(domain.AuditTargetWorkspace, workspaceID, workspace.Name)
			audit.SetChanges(domain.AuditDiff(workspace.Settings.WebAnalytics, settings))
		}
		workspace.Settings.WebAnalytics = settings
		return nil
	})
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to update web analytics settings")
		return err
	}

	return nil
}

// auditPermissionScope names a permission set the way the licence does: full
// access or a restricted set.
func auditPermissionScope(permissions domain.UserPermissions) string {
	if grantsFullPermissions(permissions) {
		return "full"
	}
	return "restricted"
}

// auditGrantedResources lists the resources a permission set grants at all,
// sorted, for the audit row's metadata.
func auditGrantedResources(permissions domain.UserPermissions) []string {
	granted := make([]string, 0, len(permissions))
	for resource, access := range permissions {
		if access.Read || access.Write {
			granted = append(granted, string(resource))
		}
	}
	sort.Strings(granted)
	return granted
}

// SetAuditLogSettings replaces the workspace's audit log retention. Owners
// only — it is the one workspace setting that decides how long the record of
// the owners' own actions is kept — and it preserves every other setting.
// Never consults the licence: retention is a storage promise, and the page
// works in every licence state.
func (s *WorkspaceService) SetAuditLogSettings(ctx context.Context, workspaceID string, settings *domain.AuditLogSettings) error {
	var userWorkspace *domain.UserWorkspace
	var err error
	ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}
	if userWorkspace.Role != "owner" {
		return &domain.ErrUnauthorized{Message: "Only workspace owners can change the audit log retention"}
	}
	if err := settings.ValidateForSave(); err != nil {
		return err
	}

	_, err = s.repo.Change(ctx, workspaceID, func(workspace *domain.Workspace) error {
		if audit := domain.AuditFromContext(ctx); audit != nil {
			audit.SetTarget(domain.AuditTargetWorkspace, workspaceID, workspace.Name)
			audit.SetChanges(domain.AuditDiff(workspace.Settings.AuditLogs, settings))
		}
		workspace.Settings.AuditLogs = settings
		return nil
	})
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to update audit log settings")
		return err
	}
	return nil
}

// SetMCPSettings switches MCP access to the workspace on or off and returns the
// stored settings. Owners only, root included: the switch decides whether any
// MCP credential reaches the workspace. Switching off revokes nothing, and API
// keys keep working on /api/*. Every other setting is preserved.
func (s *WorkspaceService) SetMCPSettings(ctx context.Context, workspaceID string, settings *domain.MCPSettings) (*domain.MCPSettings, error) {
	var userWorkspace *domain.UserWorkspace
	var err error
	ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}
	if userWorkspace.Role != "owner" {
		return nil, &domain.ErrUnauthorized{Message: "Only workspace owners can change MCP access"}
	}
	if settings == nil {
		return nil, domain.ValidationError{Message: "mcp settings are required"}
	}

	existingWorkspace, err := s.repo.GetByID(ctx, workspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to get existing workspace")
		return nil, err
	}

	stored := &domain.MCPSettings{Disabled: settings.Disabled}
	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetWorkspace, workspaceID, existingWorkspace.Name)
		// No stored settings means enabled, so compare against that rather than
		// against nil: switching on a workspace that never had the field changes nothing.
		previous := existingWorkspace.Settings.MCP
		if previous == nil {
			previous = &domain.MCPSettings{}
		}
		audit.SetChanges(domain.AuditDiff(previous, stored))
	}

	// A targeted write: a full save would rewrite every other setting from this read.
	if err := s.repo.SetMCPSettings(ctx, workspaceID, stored); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to update MCP settings")
		return nil, err
	}
	return stored, nil
}

// SetBotProtection selects the Turnstile integration that protects the workspace's public
// sign-ups, or switches the protection off with an empty id (owners only). A selected
// integration's secret key is checked with Cloudflare first, then the setting is written
// alone and the cached blog pages, which carry the site key, are dropped.
func (s *WorkspaceService) SetBotProtection(ctx context.Context, workspaceID, integrationID string) error {
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}
	if userWorkspace.Role != "owner" {
		return &domain.ErrUnauthorized{Message: "Only workspace owners can change the captcha"}
	}

	workspace, err := s.repo.GetByID(ctx, workspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to get existing workspace")
		return err
	}

	notTurnstile := domain.ValidationError{Message: "integration_id is not a Cloudflare Turnstile integration of this workspace"}
	if integrationID != "" {
		integration := workspace.GetIntegrationByID(integrationID)
		if integration == nil || integration.Type != domain.IntegrationTypeTurnstile || integration.TurnstileSettings == nil {
			return notTurnstile
		}
		if err := s.checkTurnstileSecret(ctx, integration.TurnstileSettings); err != nil {
			return err
		}
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetWorkspace, workspaceID, workspace.Name)
		audit.SetChanges(domain.AuditDiff(
			map[string]any{"bot_protection_integration_id": workspace.Settings.BotProtectionIntegrationID},
			map[string]any{"bot_protection_integration_id": integrationID},
		))
	}

	// A targeted write: a full save would rewrite every other setting from this read.
	written, err := s.repo.SetBotProtection(ctx, workspaceID, integrationID)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to update sign-up protection")
		return err
	}
	if !written {
		// The integration was deleted between the read and the write.
		return notTurnstile
	}

	s.clearBlogCache()
	return nil
}

// checkTurnstileSecret asks Cloudflare about the secret key of Turnstile settings, in clear or
// encrypted. Only a key Cloudflare names wrong is refused; any other outcome, an outage
// included, lets the key through.
func (s *WorkspaceService) checkTurnstileSecret(ctx context.Context, settings *domain.TurnstileSettings) error {
	if s.turnstileSecrets == nil {
		return nil
	}
	secret := settings.SecretKey
	if secret == "" && settings.EncryptedSecretKey != "" {
		decrypted, err := crypto.DecryptFromHexString(settings.EncryptedSecretKey, s.secretKey)
		if err != nil {
			return domain.ValidationError{Message: "the Turnstile secret key cannot be read"}
		}
		secret = decrypted
	}
	if secret == "" {
		return domain.ValidationError{Message: "the Turnstile integration has no secret key"}
	}
	err := s.turnstileSecrets.CheckSecret(ctx, secret)
	if errors.Is(err, domain.ErrBotProtectionMisconfigured) {
		return domain.ValidationError{Message: "Cloudflare rejected the secret key"}
	}
	if err != nil {
		s.logger.WithField("error", err.Error()).Warn("Could not check a Turnstile secret key, accepting it")
	}
	return nil
}

// GetWorkspaceMembersWithEmail returns all users with emails for a workspace, verifying the requester has access
func (s *WorkspaceService) GetWorkspaceMembersWithEmail(ctx context.Context, id string) ([]*domain.UserWorkspaceWithEmail, error) {
	// Check if user has access to the workspace (platform admins get owner access via the override)
	var requester *domain.User
	var requesterWorkspace *domain.UserWorkspace
	var err error
	ctx, requester, requesterWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// This endpoint is the console's only source of the signed-in user's own permission map:
	// every navigation entry is derived from it and any error is caught into an all-false
	// set, so denying it outright empties the console instead of narrowing it. A requester
	// without workspace:read is degraded to its own row below rather than rejected.
	// The nil check must DENY: a nil-guard that skipped the check would hand the whole
	// roster to a caller with no membership row at all.
	fullRoster := requesterWorkspace != nil &&
		requesterWorkspace.HasPermission(domain.PermissionResourceWorkspace, domain.PermissionTypeRead)

	// Get all workspace users with emails
	members, err := s.repo.GetWorkspaceUsersWithEmail(ctx, id)
	if err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to get workspace users with email")
		return nil, err
	}

	// Degraded response: the requester's own row only. No owner rows, no pending invitations
	// and no platform admins — a zero-scope key has no business enumerating the team.
	if !fullRoster {
		own := make([]*domain.UserWorkspaceWithEmail, 0, 1)
		for _, member := range members {
			if requester != nil && member.UserID == requester.ID {
				own = append(own, member)
			}
		}
		return own, nil
	}

	// force all permissions to owners
	for _, member := range members {
		if member.Role == "owner" {
			member.Permissions = domain.FullPermissions
		}
	}

	// Get all workspace invitations
	invitations, err := s.repo.GetWorkspaceInvitations(ctx, id)
	if err != nil {
		s.logger.WithField("workspace_id", id).WithField("error", err.Error()).Error("Failed to get workspace invitations")
		return nil, err
	}

	// Convert invitations to UserWorkspaceWithEmail format
	now := time.Now().UTC()
	for _, invitation := range invitations {
		// Skip expired invitations
		if invitation.ExpiresAt.Before(now) {
			continue
		}

		// Create a UserWorkspaceWithEmail entry for the invitation
		invitationMember := &domain.UserWorkspaceWithEmail{
			UserWorkspace: domain.UserWorkspace{
				UserID:      "", // Empty for invitations as user doesn't exist yet
				WorkspaceID: invitation.WorkspaceID,
				Role:        "member",               // Invitations are typically for members
				Permissions: invitation.Permissions, // Include permissions from invitation
				CreatedAt:   invitation.CreatedAt,
				UpdatedAt:   invitation.UpdatedAt,
			},
			Email:               invitation.Email,
			Type:                domain.UserTypeUser, // Assume invited users are regular users
			InvitationExpiresAt: &invitation.ExpiresAt,
			InvitationID:        invitation.ID,
		}
		members = append(members, invitationMember)
	}

	// Surface platform admins (ROOT_EMAIL) as virtual owner entries for visibility — but only
	// to a workspace owner (platform admins themselves are synthesized as owners), so operator
	// identities are not exposed to ordinary members. They have owner access to every workspace
	// via the AuthService override but may not hold a membership row.
	if requesterWorkspace != nil && requesterWorkspace.Role == "owner" {
		existingEmails := make(map[string]struct{}, len(members))
		for _, m := range members {
			existingEmails[m.Email] = struct{}{}
		}
		for _, rootEmail := range s.config.RootEmails() {
			if _, ok := existingEmails[rootEmail]; ok {
				continue
			}
			rootUser, err := s.userService.GetUserByEmail(ctx, rootEmail)
			if err != nil || rootUser == nil {
				// Root account not provisioned yet (e.g. never signed in) — skip.
				continue
			}
			members = append(members, &domain.UserWorkspaceWithEmail{
				UserWorkspace: domain.UserWorkspace{
					UserID:      rootUser.ID,
					WorkspaceID: id,
					Role:        "owner",
					Permissions: domain.FullPermissions,
					CreatedAt:   now,
					UpdatedAt:   now,
				},
				Email: rootEmail,
				Name:  rootUser.Name,
				Type:  domain.UserTypeUser,
			})
			existingEmails[rootEmail] = struct{}{}
		}
	}

	return members, nil
}

// apiKeyScope says who chose the permissions an API key is minted with, which is what
// decides whether the RBAC licence gate applies.
//
// The licence sells the CUSTOMER the ability to write a permission set of their own. A scope
// the product fixes for one of its integrations — Zapier's five resources, which the
// customer neither sees nor edits — is not that, and gating it produced the one place in
// the codebase where the absence of a licence granted MORE: rather than refuse the Zapier
// connection, ConnectZapier used to widen the key to full access, handing an integration
// platform an admin credential on exactly the deployments that had paid nothing.
type apiKeyScope int

const (
	// scopeChosenByCustomer: the permissions came from a human through the console or the
	// API. A restricted set needs the RBAC licence.
	scopeChosenByCustomer apiKeyScope = iota
	// scopeFixedByProduct: the permissions are a constant of the product for an integration
	// it provisions itself. Never widened, never gated, not reachable from the API.
	scopeFixedByProduct
)

// apiKeyEmailDomain is the domain of the address an API key is minted with: the host of the API
// endpoint, without its scheme, path or port. "key@localhost:4000" is no email address, and a
// self-hosted endpoint often carries a port ("http://203.0.113.7:8080").
func apiKeyEmailDomain(apiEndpoint string) string {
	host := apiEndpoint
	if strings.HasPrefix(host, "http://") {
		host = strings.TrimPrefix(host, "http://")
	} else if strings.HasPrefix(host, "https://") {
		host = strings.TrimPrefix(host, "https://")
	}
	if idx := strings.Index(host, "/"); idx != -1 {
		host = host[:idx]
	}
	if hostname, _, err := net.SplitHostPort(host); err == nil {
		return strings.Trim(hostname, "[]")
	}
	// No port: an IPv6 host still comes bracketed ("[::1]").
	return strings.Trim(host, "[]")
}

// CreateAPIKey creates an API key for a workspace. A nil permissions map grants the key
// full access, which is the pre-scoping contract for callers that omit the field.
//
// This is the customer-facing entry, and the only one the API reaches.
func (s *WorkspaceService) CreateAPIKey(ctx context.Context, workspaceID string, emailPrefix string, permissions domain.UserPermissions) (string, string, error) {
	return s.createAPIKey(ctx, workspaceID, emailPrefix, permissions, scopeChosenByCustomer)
}

// createAPIKey is CreateAPIKey with the origin of the scope made explicit. Authentication
// and the owner check run for both origins and BEFORE the licence gate, so a non-member is
// answered with 401/403 and never learns the deployment's licence state from a 402.
func (s *WorkspaceService) createAPIKey(ctx context.Context, workspaceID string, emailPrefix string, permissions domain.UserPermissions, scope apiKeyScope) (string, string, error) {
	ctx, apiUser, membership, err := s.prepareAPIKey(ctx, workspaceID, emailPrefix, permissions, scope)
	if err != nil {
		return "", "", err
	}
	if err := s.storeAPIKey(ctx, workspaceID, apiUser, membership); err != nil {
		return "", "", err
	}

	// Generate the token using the auth service
	token := s.authService.GenerateAPIAuthToken(apiUser)
	recordAPIKeyCreation(ctx, apiUser, permissions, scope)
	return token, apiUser.Email, nil
}

// CreateAPIKeyWith creates an API key under the rules of CreateAPIKey (a member who owns the
// workspace, root counting as owner; a restricted permission set only with the RBAC licence)
// and hands its two rows to store, which writes them together with whatever must commit with
// them: the OAuth authorization server creates a key, its grant and its code in one
// transaction. No token is minted; the key's account is returned.
func (s *WorkspaceService) CreateAPIKeyWith(ctx context.Context, workspaceID string, emailPrefix string, permissions domain.UserPermissions, store func(ctx context.Context, key *domain.User, membership *domain.UserWorkspace) error) (*domain.User, error) {
	ctx, apiUser, membership, err := s.prepareAPIKey(ctx, workspaceID, emailPrefix, permissions, scopeChosenByCustomer)
	if err != nil {
		return nil, err
	}
	if err := store(ctx, apiUser, membership); err != nil {
		var userExistsErr *domain.ErrUserExists
		if errors.As(err, &userExistsErr) {
			return nil, fmt.Errorf("api key email already in use: %w", userExistsErr)
		}
		return nil, err
	}
	recordAPIKeyCreation(ctx, apiUser, permissions, scopeChosenByCustomer)
	return apiUser, nil
}

// prepareAPIKey runs every check of an API key creation and builds its users row and its
// membership, writing nothing.
func (s *WorkspaceService) prepareAPIKey(ctx context.Context, workspaceID string, emailPrefix string, permissions domain.UserPermissions, scope apiKeyScope) (context.Context, *domain.User, *domain.UserWorkspace, error) {
	// Validate user is a member of the workspace and has owner role
	var user *domain.User
	var userWorkspace *domain.UserWorkspace
	var err error
	ctx, user, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		// A non-member is an authorization failure, not a server error: the sentinel is a
		// plain error, so translate it into the typed error handlers map to 403.
		if errors.Is(err, domain.ErrUserNotInWorkspace) {
			return ctx, nil, nil, &domain.ErrUnauthorized{Message: "user is not a member of the workspace"}
		}
		return ctx, nil, nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check if user is an owner (platform admins are synthesized as owners)
	if userWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", user.ID).WithField("role", userWorkspace.Role).Error("User is not an owner of the workspace")
		return ctx, nil, nil, &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	if err := permissions.Validate(); err != nil {
		return ctx, nil, nil, err
	}

	// A scoped key is a granular grant, so it is licensed; a full-access key is not.
	//
	// The nil case is spelled out here because it is this method's contract and nowhere else's:
	// nil means full access and is materialised into a full map below, so a caller that omits
	// the field keeps working on an unlicensed deployment. On the seating paths the same nil
	// would store a row that denies everything, which is why the shared predicate refuses it.
	//
	// A key that already holds a restricted scope keeps it — nothing here rewrites an existing
	// membership row, and removing the member (the only way to revoke a key) stays available
	// in every licence state.
	//
	// Only a scope the customer chose is gated. See apiKeyScope.
	if scope == scopeChosenByCustomer && permissions != nil && !grantsFullPermissions(permissions) && !s.isLicensedFor(domain.FeatureRBAC) {
		return ctx, nil, nil, domain.NewFeatureNotLicensedError(domain.FeatureRBAC)
	}

	// Generate an API email using the prefix
	apiEmail := emailPrefix + "@" + apiKeyEmailDomain(s.config.APIEndpoint)

	// Defense-in-depth, mirroring InviteMember: a configured platform admin (ROOT_EMAIL) has
	// owner access to every workspace, so a prefix that lands on a root address would mint a
	// platform-admin key rather than a workspace-scoped one.
	if s.config.IsRootEmail(apiEmail) {
		return ctx, nil, nil, &domain.ErrUnauthorized{Message: "cannot create an API key for a platform admin email"}
	}

	// Create a user object for the API key
	apiUser := &domain.User{
		ID:        uuid.New().String(),
		Email:     apiEmail,
		Type:      domain.UserTypeAPIKey,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}

	// Store a copy: domain.FullPermissions is a package-level map, and a membership row
	// holding a reference to it — or to the caller's map — would let a later mutation
	// rewrite the permissions of every key that shares it.
	keyPermissions := domain.NewFullPermissions()
	if permissions != nil {
		keyPermissions = maps.Clone(permissions)
	}

	newUserWorkspace := &domain.UserWorkspace{
		UserID:      apiUser.ID,
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: keyPermissions,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	return ctx, apiUser, newUserWorkspace, nil
}

// storeAPIKey writes the users row and the membership of a new API key.
func (s *WorkspaceService) storeAPIKey(ctx context.Context, workspaceID string, apiUser *domain.User, newUserWorkspace *domain.UserWorkspace) error {
	err := s.userRepo.CreateUser(ctx, apiUser)
	if err != nil {
		// Check if this is a duplicate user error
		var userExistsErr *domain.ErrUserExists
		if errors.As(err, &userExistsErr) {
			s.logger.WithField("workspace_id", workspaceID).WithField("user_email", apiUser.Email).Error("API user already exists")
			return fmt.Errorf("api key email already in use: %w", userExistsErr)
		}
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", apiUser.ID).WithField("error", err.Error()).Error("Failed to create API user")
		return err
	}

	err = s.repo.AddUserToWorkspace(ctx, newUserWorkspace)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", apiUser.ID).WithField("error", err.Error()).Error("Failed to add API user to workspace")

		// The users row is already written and users.email is unique across the whole
		// deployment, so leaving it behind burns the address for every workspace on this
		// installation and for good: with no membership row the key never appears on
		// Settings → Team, whose roster joins user_workspaces, and RemoveMember can never
		// reach it. Detached from ctx, which may be the very thing that just failed.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()

		if deleteErr := s.userRepo.Delete(cleanupCtx, apiUser.ID); deleteErr != nil {
			s.logger.WithField("workspace_id", workspaceID).
				WithField("user_id", apiUser.ID).
				WithField("user_email", apiUser.Email).
				Error(fmt.Sprintf("failed to delete the API user after it could not be added to the workspace, its address is now unusable installation-wide: %v", deleteErr))
		}

		return err
	}
	return nil
}

// recordAPIKeyCreation names the new key on the request's audit record. The token is never
// written to the log; the key's address and scope are.
func recordAPIKeyCreation(ctx context.Context, apiUser *domain.User, permissions domain.UserPermissions, scope apiKeyScope) {
	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetAPIKey, apiUser.ID, apiUser.Email)
		audit.AddMetadata("scope", auditPermissionScope(permissions))
		audit.AddMetadata("resources", auditGrantedResources(permissions))
		source := "customer"
		if scope != scopeChosenByCustomer {
			source = "zapier"
		}
		audit.AddMetadata("source", source)
	}
}

// GetInvitationByID retrieves a workspace invitation by its ID
func (s *WorkspaceService) GetInvitationByID(ctx context.Context, invitationID string) (*domain.WorkspaceInvitation, error) {
	return s.repo.GetInvitationByID(ctx, invitationID)
}

// AcceptInvitation processes an invitation acceptance by creating a user if needed and adding them to the workspace
func (s *WorkspaceService) AcceptInvitation(ctx context.Context, invitationID, workspaceID, email string) (*domain.AuthResponse, error) {
	// Until the invitation is loaded, the signed token says where the attempt belongs,
	// not the workspace the request body claims.
	audit := domain.AuditFromContext(ctx)
	if audit != nil {
		audit.SetWorkspace(workspaceID)
		audit.SetTarget(domain.AuditTargetInvitation, invitationID, email)
	}

	// Get the invitation to retrieve permissions
	invitation, err := s.repo.GetInvitationByID(ctx, invitationID)
	if err != nil {
		if errors.Is(err, domain.ErrInvitationNotFound) {
			// Accepted already, or cancelled: the link has nothing left to open.
			audit.Fail("invitation_not_found")
			return nil, domain.ErrInvitationUnavailable
		}
		s.logger.WithField("invitation_id", invitationID).WithField("error", err.Error()).Error("Failed to get invitation")
		return nil, fmt.Errorf("failed to get invitation: %w", err)
	}

	// Named before any check, as JoinInvitation does: a refused attempt belongs in the
	// invitation's workspace audit log too.
	if audit != nil {
		audit.SetWorkspace(invitation.WorkspaceID)
		audit.SetTarget(domain.AuditTargetInvitation, invitation.ID, invitation.Email)
	}

	// The token only points at the invitation; the stored row says which workspace and
	// which address it admits, and until when. Every token Notifuse issues copies those
	// values exactly, so any difference means the token was not issued for this row.
	if invitation.WorkspaceID != workspaceID || invitation.Email != email {
		s.logger.WithField("invitation_id", invitationID).WithField("workspace_id", workspaceID).Warn("Invitation token does not match its invitation")
		audit.Fail("invitation_mismatch")
		return nil, domain.ErrInvitationUnavailable
	}
	if !time.Now().Before(invitation.ExpiresAt) {
		audit.Fail("invitation_expired")
		return nil, domain.ErrInvitationUnavailable
	}

	// Check if user already exists. Case-insensitive: an invitee who signed in with SSO first
	// has an account under the provider's lower-cased address, and this link carries the
	// owner's typing — an exact match would give them a second account.
	existingUser, err := s.userRepo.GetUserByEmailInsensitive(ctx, invitation.Email)
	var user *domain.User

	var userNotFound *domain.ErrUserNotFound
	if err != nil && !errors.As(err, &userNotFound) {
		s.logger.WithField("email", invitation.Email).WithField("error", err.Error()).Error("Failed to look up the invitee's account")
		return nil, fmt.Errorf("failed to look up user: %w", err)
	}
	if err == nil && existingUser.Type != domain.UserTypeUser {
		// API key accounts carry an email of their own but are not people: an
		// invitation must not open a session for one.
		s.logger.WithField("invitation_id", invitationID).WithField("user_id", existingUser.ID).Warn("Invitation addressed to an account that is not a user")
		audit.Fail("api_key_identity")
		return nil, domain.ErrInvitationUnavailable
	}
	if err != nil {
		// No account yet: created in the transaction below, and kept only if it commits.
		now := time.Now().UTC()
		user = &domain.User{
			ID:        uuid.New().String(),
			Email:     invitation.Email,
			Type:      domain.UserTypeUser,
			CreatedAt: now,
			UpdatedAt: now,
		}
	} else {
		user = existingUser
	}

	return s.acceptInvitationTx(ctx, invitation, user, existingUser == nil)
}

// acceptInvitationTx opens the invitee's session in one transaction that takes the user's
// row, user_totp, then the session, the invitation and the membership, in that order.
//
// An invitee with two-factor authentication gets no token: the session waits for the
// second factor and carries the invitation, which user.twoFactor.verify accepts once the
// code is right (TwoFactorService.acceptPendingInvitation). Anyone else joins now, as
// before: a member already in the workspace is refused, the invitation is deleted.
func (s *WorkspaceService) acceptInvitationTx(ctx context.Context, invitation *domain.WorkspaceInvitation, user *domain.User, create bool) (*domain.AuthResponse, error) {
	audit := domain.AuditFromContext(ctx)
	deps := s.invitationAuth
	expiry := deps.SessionExpiry
	if expiry <= 0 {
		expiry = 30 * 24 * time.Hour
	}

	var session *domain.Session
	var challenge *domain.TwoFactorChallenge
	err := deps.Tx.WithSystemTx(ctx, func(tx domain.DBExecutor) error {
		if create {
			created, err := deps.AuthTx.CreateUserIfAbsent(ctx, tx, user)
			if err != nil {
				return fmt.Errorf("failed to create user: %w", err)
			}
			if !created {
				// Created a moment ago: by the same link accepted twice at once, or by a
				// single sign-on in another tab. Go on with that account; the membership check
				// below tells the two apart.
				existing, err := s.userRepo.GetUserByEmailInsensitive(ctx, user.Email)
				if err != nil || existing.Type != domain.UserTypeUser {
					audit.Fail("already_member")
					return domain.ErrInvitationUnavailable
				}
				*user = *existing
			}
		}
		if err := deps.AuthTx.LockUser(ctx, tx, user.ID); err != nil {
			return err
		}
		totpRow, err := deps.TwoFactor.GetTOTPForUpdate(ctx, tx, user.ID)
		if err != nil {
			return err
		}
		now, err := deps.TwoFactor.ClockTimestamp(ctx, tx)
		if err != nil {
			return err
		}
		session = &domain.Session{
			ID:        uuid.New().String(),
			UserID:    user.ID,
			ExpiresAt: now.Add(expiry),
			CreatedAt: now,
		}

		if totpRow.Enabled() {
			// One challenge per invitation and person: a link clicked again replaces the
			// earlier one, and expired ones go, so the link cannot fill the sessions table.
			if err := deps.AuthTx.PurgeExpiredPendingSessions(ctx, tx, user.ID); err != nil {
				return err
			}
			if err := deps.AuthTx.DeleteInvitationChallenges(ctx, tx, user.ID, invitation.ID); err != nil {
				return err
			}
			// The invitation must still open something before a challenge is issued for it.
			_, expired, err := deps.InvitationTx.LockInvitation(ctx, tx, invitation.ID)
			if errors.Is(err, domain.ErrInvitationNotFound) || (err == nil && expired) {
				audit.Fail("invitation_not_found")
				return domain.ErrInvitationUnavailable
			}
			if err != nil {
				return err
			}
			if err := deps.AuthTx.CreateSession(ctx, tx, session); err != nil {
				return fmt.Errorf("failed to create session: %w", err)
			}
			token, hash, err := NewChallenge()
			if err != nil {
				return err
			}
			expiresAt := now.Add(domain.ChallengeTTL)
			invitationID := invitation.ID
			if err := deps.AuthTx.SetSessionChallenge(ctx, tx, session.ID, domain.AuthMethodInvitation, hash, expiresAt, &invitationID); err != nil {
				return err
			}
			challenge = &domain.TwoFactorChallenge{Token: token, ExpiresAt: expiresAt}
			return nil
		}

		locked, expired, err := deps.InvitationTx.LockInvitation(ctx, tx, invitation.ID)
		if errors.Is(err, domain.ErrInvitationNotFound) || (err == nil && expired) {
			audit.Fail("invitation_not_found")
			return domain.ErrInvitationUnavailable
		}
		if err != nil {
			return err
		}
		member, err := deps.InvitationTx.IsUserWorkspaceMember(ctx, tx, user.ID, locked.WorkspaceID)
		if err != nil {
			return fmt.Errorf("failed to check workspace membership: %w", err)
		}
		if member {
			// Typically the same link accepted twice at once: it has nothing left to open.
			// The deleted invitation is committed; no session is opened.
			if err := deps.InvitationTx.DeleteInvitationsByEmail(ctx, tx, locked.WorkspaceID, locked.Email); err != nil {
				return err
			}
			audit.Fail("already_member")
			return domain.CommitAndFail(domain.ErrInvitationUnavailable)
		}
		// Accepting turns an invitation into a member: its own seat is left out of the count.
		if s.config.MaxUsers > 0 {
			count, err := deps.InvitationTx.CountWorkspaceMembersAndInvitations(ctx, tx, locked.WorkspaceID, locked.Email)
			if err != nil {
				return err
			}
			if count >= s.config.MaxUsers {
				return &domain.ErrTeamMemberLimitReached{Limit: s.config.MaxUsers, Current: count}
			}
		}
		// A new session row is no lock anyone waits for: inserted here, after the
		// invitation's checks, it is never left behind by a refusal that commits.
		session.AuthMethod, session.AuthenticatedAt = domain.AuthMethodInvitation, &now
		if err := deps.AuthTx.CreateSession(ctx, tx, session); err != nil {
			return fmt.Errorf("failed to create session: %w", err)
		}
		// Every spelling of the address, so a case-variant twin does not keep holding a seat.
		// Before the membership: workspace_invitations comes before user_workspaces in the
		// lock order.
		if err := deps.InvitationTx.DeleteInvitationsByEmail(ctx, tx, locked.WorkspaceID, locked.Email); err != nil {
			return err
		}
		if _, err := deps.InvitationTx.AddUserToWorkspaceIfAbsent(ctx, tx, &domain.UserWorkspace{
			UserID:      user.ID,
			WorkspaceID: locked.WorkspaceID,
			Role:        "member", // Always set invited users as members
			Permissions: locked.Permissions,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			return fmt.Errorf("failed to add user to workspace: %w", err)
		}
		return nil
	})
	if err != nil {
		s.logger.WithField("invitation_id", invitation.ID).WithField("error", err.Error()).Warn("Invitation acceptance failed")
		return nil, err
	}

	// The invitee is the actor: this request carries no session yet.
	audit.SetActor(user, nil, false)
	if challenge != nil {
		if audit != nil {
			audit.AddMetadata("stage", "second_factor_required")
		}
		s.logger.WithField("user_id", user.ID).WithField("invitation_id", invitation.ID).Info("Invitation waits for the invitee's second factor")
		return &domain.AuthResponse{User: *user, Challenge: challenge}, nil
	}

	s.logger.WithField("user_id", user.ID).WithField("workspace_id", invitation.WorkspaceID).WithField("invitation_id", invitation.ID).Info("Successfully accepted invitation and created session")
	token := s.authService.GenerateUserAuthToken(user, session.ID, session.ExpiresAt)
	return &domain.AuthResponse{
		Token:     token,
		User:      *user,
		ExpiresAt: session.ExpiresAt,
	}, nil
}

// ensureSeat enforces MAX_USERS: it refuses when the workspace's human members and live
// invitations already fill it. The invitations addressed to email are left out of that
// count — a resend, an acceptance and a join all reuse the seat such an invitation holds —
// and "" leaves out none.
func (s *WorkspaceService) ensureSeat(ctx context.Context, workspaceID, email string) error {
	if s.config.MaxUsers <= 0 {
		return nil
	}
	count, err := s.repo.CountWorkspaceMembersAndInvitations(ctx, workspaceID, email)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to count workspace members")
		return err
	}
	if count >= s.config.MaxUsers {
		return &domain.ErrTeamMemberLimitReached{
			Limit:   s.config.MaxUsers,
			Current: count,
		}
	}
	return nil
}

// isSessionUser reports whether the request is a person's console session rather than an
// API key. It reads the token's type claim, which the auth middleware puts in the context
// and AuthenticateUserFromContext holds to the account's own type.
func isSessionUser(ctx context.Context) bool {
	userType, _ := ctx.Value(domain.UserTypeKey).(string)
	return userType == string(domain.UserTypeUser)
}

// ListPendingInvitations returns the live invitations addressed to the signed-in user's
// email, for workspaces they have not joined. It is how someone who signed in another way
// than through the emailed link — single sign-on, typically — finds what they were invited
// to. An API key has none.
func (s *WorkspaceService) ListPendingInvitations(ctx context.Context) ([]*domain.PendingInvitation, error) {
	user, err := s.authService.AuthenticateUserFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}
	pending := []*domain.PendingInvitation{}
	if !isSessionUser(ctx) {
		return pending, nil
	}

	invitations, err := s.repo.ListPendingInvitationsForEmail(ctx, user.Email)
	if err != nil {
		s.logger.WithField("user_id", user.ID).WithField("error", err.Error()).Error("Failed to list pending invitations")
		return nil, err
	}
	for _, invitation := range invitations {
		isMember, err := s.repo.IsUserWorkspaceMember(ctx, user.ID, invitation.WorkspaceID)
		if err != nil {
			s.logger.WithField("user_id", user.ID).WithField("workspace_id", invitation.WorkspaceID).WithField("error", err.Error()).Error("Failed to check workspace membership")
			return nil, err
		}
		if !isMember {
			pending = append(pending, invitation)
		}
	}
	return pending, nil
}

// JoinInvitation seats the signed-in user in the workspace of an invitation addressed to
// their email, with the permissions it grants — the console's counterpart to accepting the
// emailed link. It returns the workspace's id.
//
// The account's email is the whole entitlement, and that is not a new trust: InviteMember
// already seats an existing account whose email matches, with no acceptance at all. What
// keeps it sound is that no account is created for an invited address without proof of that
// address — the emailed link, or an identity provider authoritative for it (see
// OIDCService.resolveOrProvisionUser).
func (s *WorkspaceService) JoinInvitation(ctx context.Context, invitationID string) (string, error) {
	user, err := s.authService.AuthenticateUserFromContext(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Not a UUID can name no invitation; asking the database would be a type error, not a miss.
	if _, err := uuid.Parse(invitationID); err != nil {
		return "", domain.ErrInvitationUnavailable
	}
	invitation, err := s.repo.GetInvitationByID(ctx, invitationID)
	if err != nil {
		if errors.Is(err, domain.ErrInvitationNotFound) {
			return "", domain.ErrInvitationUnavailable
		}
		s.logger.WithField("invitation_id", invitationID).WithField("error", err.Error()).Error("Failed to get invitation")
		return "", err
	}

	// Named before any check: the route is not workspace-scoped, and a refused attempt — a
	// member trying a colleague's invitation id — belongs in that workspace's audit log too.
	audit := domain.AuditFromContext(ctx)
	if audit != nil {
		audit.SetWorkspace(invitation.WorkspaceID)
		audit.SetTarget(domain.AuditTargetInvitation, invitation.ID, invitation.Email)
	}

	if !isSessionUser(ctx) {
		return "", domain.ErrInvitationUnavailable
	}
	// Entitled means listed: the same query the dashboard shows, so "addressed to you" is
	// decided by one comparison (LOWER on both sides) and expiry by one clock (the database's).
	// Go's case folding and PostgreSQL's disagree on characters such as U+0130.
	listed, err := s.repo.ListPendingInvitationsForEmail(ctx, user.Email)
	if err != nil {
		s.logger.WithField("user_id", user.ID).WithField("error", err.Error()).Error("Failed to list pending invitations")
		return "", err
	}
	entitled := false
	for _, pending := range listed {
		if pending.ID == invitation.ID {
			entitled = true
			break
		}
	}
	if !entitled {
		return "", domain.ErrInvitationUnavailable
	}

	// Already a member — a double click, a stale list, or a seat granted since: the
	// invitation has nothing left to give. The membership row is left alone rather than
	// written again, because writing it is an upsert that would reset an owner to the
	// invitation's member grant.
	isMember, err := s.repo.IsUserWorkspaceMember(ctx, user.ID, invitation.WorkspaceID)
	if err != nil {
		s.logger.WithField("user_id", user.ID).WithField("workspace_id", invitation.WorkspaceID).WithField("error", err.Error()).Error("Failed to check workspace membership")
		return "", err
	}
	if isMember {
		if audit != nil {
			audit.AddMetadata("already_member", true)
		}
	} else {
		if err := s.ensureSeat(ctx, invitation.WorkspaceID, invitation.Email); err != nil {
			return "", err
		}
		now := time.Now().UTC()
		err = s.repo.AddUserToWorkspace(ctx, &domain.UserWorkspace{
			UserID:      user.ID,
			WorkspaceID: invitation.WorkspaceID,
			Role:        "member", // Always set invited users as members
			Permissions: invitation.Permissions,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
		if err != nil {
			s.logger.WithField("user_id", user.ID).WithField("workspace_id", invitation.WorkspaceID).WithField("error", err.Error()).Error("Failed to add user to workspace")
			return "", fmt.Errorf("failed to add user to workspace: %w", err)
		}
	}

	// Every invitation to this address for the workspace goes, case variants included: the
	// person holds their seat as a member now.
	if err := s.repo.DeleteInvitationByEmail(ctx, invitation.WorkspaceID, invitation.Email); err != nil {
		s.logger.WithField("invitation_id", invitation.ID).WithField("error", err.Error()).Warn("Failed to delete invitation after joining")
	}

	s.logger.WithField("user_id", user.ID).WithField("workspace_id", invitation.WorkspaceID).WithField("invitation_id", invitation.ID).Info("User joined workspace from a pending invitation")
	return invitation.WorkspaceID, nil
}

// DeleteInvitation deletes a workspace invitation by its ID
func (s *WorkspaceService) DeleteInvitation(ctx context.Context, invitationID string) error {
	// Check if user has access to perform this action
	user, err := s.authService.AuthenticateUserFromContext(ctx)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Get the invitation to verify it exists and get the workspace ID
	invitation, err := s.repo.GetInvitationByID(ctx, invitationID)
	if err != nil {
		s.logger.WithField("invitation_id", invitationID).WithField("error", err.Error()).Error("Failed to get invitation")
		return fmt.Errorf("invitation not found: %w", err)
	}

	// Only an owner cancels an invitation, as only an owner sends one. This method authenticates
	// via context (not AuthenticateUserForWorkspace), so the platform-admin override is applied
	// explicitly here: a ROOT_EMAIL user is an owner of every workspace, with a membership row
	// of any role or without one. An API key account never is, whatever its email.
	membership, err := s.repo.GetUserWorkspace(ctx, user.ID, invitation.WorkspaceID)
	if err != nil || membership.Role != "owner" {
		// A failed read of the membership is not taken for the absence of one.
		isRoot := user.Type != domain.UserTypeAPIKey && s.config.IsRootEmail(user.Email)
		if !isRoot || (err != nil && !errors.Is(err, domain.ErrUserNotInWorkspace)) {
			s.logger.WithField("workspace_id", invitation.WorkspaceID).WithField("user_id", user.ID).WithField("error", err).Error("User is not an owner of the workspace")
			if err != nil {
				return &domain.ErrUnauthorized{Message: "You do not have access to this workspace"}
			}
			return &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
		}
		// Owner access to every workspace needs the second factor when root has it.
		if err := s.authService.RequireCompliantRootSession(ctx); err != nil {
			return err
		}
	}

	// Delete the invitation
	if err := s.repo.DeleteInvitation(ctx, invitationID); err != nil {
		s.logger.WithField("invitation_id", invitationID).WithField("error", err.Error()).Error("Failed to delete invitation")
		return fmt.Errorf("failed to delete invitation: %w", err)
	}

	s.logger.WithField("invitation_id", invitationID).WithField("email", invitation.Email).Info("Successfully deleted invitation")
	if audit := domain.AuditFromContext(ctx); audit != nil {
		// Authenticated via context rather than the workspace, so nothing upstream
		// named the workspace.
		audit.SetWorkspace(invitation.WorkspaceID)
		audit.SetTarget(domain.AuditTargetInvitation, invitationID, invitation.Email)
	}

	return nil
}

// RemoveMember removes a member from a workspace and deletes the user if it's an API key
func (s *WorkspaceService) RemoveMember(ctx context.Context, workspaceID string, userIDToRemove string) error {
	// Authenticate the user making the request
	var requester *domain.User
	var requesterWorkspace *domain.UserWorkspace
	var err error
	ctx, requester, requesterWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check if requester is an owner (platform admins are synthesized as owners)
	if requesterWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", userIDToRemove).WithField("requester_id", requester.ID).WithField("role", requesterWorkspace.Role).Error("Requester is not an owner of the workspace")
		return &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	// Prevent owners from removing themselves
	if userIDToRemove == requester.ID {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", userIDToRemove).Error("Cannot remove self from workspace")
		return fmt.Errorf("cannot remove yourself from the workspace")
	}

	// Get the complete user to check its type
	userDetails, err := s.userService.GetUserByID(ctx, userIDToRemove)
	if err != nil {
		s.logger.WithField("user_id", userIDToRemove).WithField("error", err.Error()).Error("Failed to get user details")
		return err
	}

	// Remove user from workspace
	if err := s.repo.RemoveUserFromWorkspace(ctx, userIDToRemove, workspaceID); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", userIDToRemove).WithField("error", err.Error()).Error("Failed to remove user from workspace")
		return err
	}

	// If it's an API key, delete the user completely. Its token lives ten years, carries no
	// jti and has no denylist, so this delete is the only thing that revokes the key —
	// reporting success on a failed delete would report a revocation that never happened.
	if userDetails.Type == domain.UserTypeAPIKey {
		if err := s.userRepo.Delete(ctx, userIDToRemove); err != nil {
			s.logger.WithField("user_id", userIDToRemove).WithField("error", err.Error()).Error("Failed to delete API key user")
			return err
		}
		s.logger.WithField("user_id", userIDToRemove).Info("API key user deleted successfully")
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		targetType := domain.AuditTargetUser
		memberType := "user"
		if userDetails.Type == domain.UserTypeAPIKey {
			targetType = domain.AuditTargetAPIKey
			memberType = "api_key"
		}
		audit.SetTarget(targetType, userIDToRemove, userDetails.Email)
		audit.AddMetadata("member_type", memberType)
	}

	return nil
}

// addIntegration validates an integration and writes it onto the workspace row. It is the tail
// CreateIntegration and ConnectZapier share: the integrations live in the workspace row, so every
// integration write is a change of the whole row rather than an insert.
//
// The caller has already authenticated and built the integration; this does no authorization of
// its own and must not be reached before an owner check.
func (s *WorkspaceService) addIntegration(ctx context.Context, workspaceID string, integration domain.Integration) error {
	if err := integration.Validate(s.secretKey); err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("integration_id", integration.ID).WithField("error", err.Error()).Error("Failed to validate integration")
		return err
	}

	_, err := s.changeSending(ctx, workspaceID, func(workspace *domain.Workspace) error {
		workspace.AddIntegration(integration)
		return nil
	})
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("integration_id", integration.ID).WithField("error", err.Error()).Error("Failed to update workspace with new integration")
		return err
	}

	return nil
}

// CreateIntegration creates a new integration for a workspace
func (s *WorkspaceService) CreateIntegration(ctx context.Context, req domain.CreateIntegrationRequest) (string, error) {
	// Authenticate user and verify they are an owner of the workspace
	// (platform admins are synthesized as owners).
	ctx, user, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, req.WorkspaceID)
	if err != nil {
		return "", fmt.Errorf("failed to authenticate user: %w", err)
	}

	if userWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", req.WorkspaceID).WithField("user_id", user.ID).WithField("role", userWorkspace.Role).Error("User is not an owner of the workspace")
		return "", &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	// Create a unique ID for the integration
	integrationID := uuid.New().String()

	// Create the integration based on type
	integration := domain.Integration{
		ID:        integrationID,
		Name:      req.Name,
		Type:      req.Type,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}

	// No zapier case, deliberately. The settings hold an address only ConnectZapier can mint,
	// so leaving the type unmatched here leaves ZapierSettings nil and Integration.Validate
	// rejects the record below. That second layer is what closes the service-level callers,
	// such as the demo seeder, which never reach CreateIntegrationRequest.Validate at all.
	switch req.Type {
	case domain.IntegrationTypeEmail:
		integration.EmailProvider = req.Provider
		integration.Sending = req.Sending.Apply(nil)
		if err := integration.SetWebhookSecret(req.WebhookSecret); err != nil {
			return "", err
		}
		if err := integration.RequireWebhookSecret(); err != nil {
			return "", err
		}
	case domain.IntegrationTypeSupabase:
		integration.SupabaseSettings = req.SupabaseSettings
	case domain.IntegrationTypeLLM:
		integration.LLMProvider = req.LLMProvider
	case domain.IntegrationTypeFirecrawl:
		integration.FirecrawlSettings = req.FirecrawlSettings
	case domain.IntegrationTypeTurnstile:
		integration.TurnstileSettings = req.TurnstileSettings
	}

	if err := s.addIntegration(ctx, req.WorkspaceID, integration); err != nil {
		return "", err
	}

	// Handle type-specific post-creation tasks
	switch req.Type {
	case domain.IntegrationTypeEmail:
		// Register webhooks for email integrations (except SMTP)
		if s.webhookRegService != nil && req.Provider.Kind != domain.EmailProviderKindSMTP {
			eventTypes := []domain.EmailEventType{
				domain.EmailEventDelivered,
				domain.EmailEventBounce,
				domain.EmailEventComplaint,
			}

			webhookConfig := &domain.WebhookRegistrationConfig{
				IntegrationID: integrationID,
				EventTypes:    eventTypes,
			}

			_, err := s.webhookRegService.RegisterWebhooks(ctx, req.WorkspaceID, webhookConfig)
			if err != nil {
				s.logger.WithField("workspace_id", req.WorkspaceID).
					WithField("integration_id", integrationID).
					WithField("error", err.Error()).
					Warn("Failed to register webhooks for new integration, but integration was created successfully")
			}
		}

	case domain.IntegrationTypeSupabase:
		// Create default templates and transactional notifications for Supabase integration
		// Create templates first
		mappings, err := s.supabaseService.CreateDefaultSupabaseTemplates(ctx, req.WorkspaceID, integrationID)
		if err != nil {
			s.logger.WithField("workspace_id", req.WorkspaceID).
				WithField("integration_id", integrationID).
				WithField("error", err.Error()).
				Error("Failed to create default Supabase templates")
			// Don't fail the integration creation, templates can be created manually
		} else {
			// Create transactional notifications that reference the templates
			err = s.supabaseService.CreateDefaultSupabaseNotifications(ctx, req.WorkspaceID, integrationID, mappings)
			if err != nil {
				s.logger.WithField("workspace_id", req.WorkspaceID).
					WithField("integration_id", integrationID).
					WithField("error", err.Error()).
					Error("Failed to create default Supabase notifications")
				// Don't fail the integration creation
			}
		}
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetIntegration, integrationID, req.Name)
		audit.AddMetadata("type", string(req.Type))
		if req.Provider.Kind != "" {
			audit.AddMetadata("provider", string(req.Provider.Kind))
		}
	}

	return integrationID, nil
}

// zapierConnectAttempts caps how many addresses ConnectZapier tries before it gives up. Each
// attempt draws fresh randomness, so a collision on users.email costs a retry rather than the
// connection; five is far past the point where a collision stops being a coincidence.
const zapierConnectAttempts = 5

// ConnectZapier mints an API key for a Zapier connection and records it on the workspace as a
// zapier integration. The token is returned once and never stored anywhere; the address is the
// only thing the integration persists.
//
// It cannot delegate to CreateIntegration, and both reasons are deliberate rather than
// oversights: that path has no zapier case, so a record made through it arrives settings-less
// and Integration.Validate rejects it, and CreateIntegrationRequest carries no zapier settings
// field because the address is derived here, from randomness the client never sees. Together
// they are what stops a caller from inventing a connection whose address belongs to no key.
// What the two paths do share is addIntegration, the read-modify-write tail.
func (s *WorkspaceService) ConnectZapier(ctx context.Context, workspaceID string, label string) (string, string, string, error) {
	// Owner gate modelled on CreateAPIKey, not on CreateIntegration: that one wraps
	// ErrUserNotInWorkspace in a bare fmt.Errorf and a non-member comes back as a 500. Minting
	// a credential is CreateAPIKey's job, so it maps the same way here.
	var user *domain.User
	var userWorkspace *domain.UserWorkspace
	var err error
	// The enriched context is threaded into CreateAPIKey below on purpose: it carries the
	// authenticated user, and passing the original would make every attempt re-run the queries
	// behind AuthenticateUserForWorkspace instead of hitting its context cache.
	ctx, user, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		if errors.Is(err, domain.ErrUserNotInWorkspace) {
			return "", "", "", &domain.ErrUnauthorized{Message: "user is not a member of the workspace"}
		}
		return "", "", "", fmt.Errorf("failed to authenticate user: %w", err)
	}

	if userWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", user.ID).WithField("role", userWorkspace.Role).Error("User is not an owner of the workspace")
		return "", "", "", &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	// domain.ZapierKeyPermissions() is a RESTRICTED scope fixed by the product: the customer
	// neither sees nor edits it, so it is not the capability the RBAC licence sells, and it
	// is minted through the product-scope path, which the licence gate does not apply to.
	//
	// It used to be otherwise. The gate sat inside CreateAPIKey, so on an unlicensed
	// deployment this call would have been refused — and rather than fail the connection,
	// the scope was WIDENED to full access. That handed Zapier an admin credential on every
	// deployment that had paid nothing, and nothing ever narrowed it back. Connecting Zapier
	// now yields the same five-resource key in every licence state.
	zapierPermissions := domain.ZapierKeyPermissions()

	var token, email string
	for attempt := 1; ; attempt++ {
		randomHex, genErr := GenerateSecureKey(4)
		if genErr != nil {
			return "", "", "", fmt.Errorf("failed to generate zapier api key suffix: %w", genErr)
		}

		prefix, prefixErr := domain.ZapierKeyPrefix(label, randomHex)
		if prefixErr != nil {
			return "", "", "", prefixErr
		}

		var createErr error
		token, email, createErr = s.createAPIKey(ctx, workspaceID, prefix, zapierPermissions, scopeFixedByProduct)
		if createErr == nil {
			break
		}

		// CreateAPIKey wraps ErrUserExists rather than returning it, and ErrUserExists is a
		// struct type, not a sentinel: a retry written as errors.Is against a sentinel would
		// match nothing and never fire, without ever saying so.
		var userExistsErr *domain.ErrUserExists
		if !errors.As(createErr, &userExistsErr) {
			return "", "", "", createErr
		}

		if attempt == zapierConnectAttempts {
			// Still wrapping *ErrUserExists, so the handler maps an exhausted retry the same
			// way it maps the first collision.
			return "", "", "", fmt.Errorf("failed to mint a unique zapier api key address after %d attempts: %w", zapierConnectAttempts, createErr)
		}

		s.logger.WithField("workspace_id", workspaceID).
			WithField("api_key_prefix", prefix).
			Warn("Zapier API key address is already in use, retrying with fresh randomness")
	}

	integrationID := uuid.New().String()
	integration := domain.Integration{
		ID:   integrationID,
		Name: label,
		Type: domain.IntegrationTypeZapier,
		ZapierSettings: &domain.ZapierSettings{
			APIKeyEmail: email,
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}

	if err := s.addIntegration(ctx, workspaceID, integration); err != nil {
		// The key is live and the card that would let anyone find it again was never written.
		// Detached from ctx: a client disconnect is one of the ways the write above fails, and
		// the compensation would then be cancelled by the very thing it exists to compensate.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()

		if revokeErr := s.revokeZapierAPIKey(cleanupCtx, workspaceID, email); revokeErr != nil {
			s.logger.WithField("workspace_id", workspaceID).
				WithField("user_email", email).
				Error(fmt.Sprintf("failed to revoke the Zapier API key after its integration could not be saved, the key is live with nothing in the console pointing at it: %v", revokeErr))
		}

		return "", "", "", err
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetIntegration, integrationID, label)
		audit.AddMetadata("type", "zapier")
		audit.AddMetadata("api_key_email", email)
	}

	return token, email, integrationID, nil
}

// revokeZapierAPIKey deletes the API key a Zapier connection was minted with, found by the
// address the integration stores, which is the only handle on it: the user id is never persisted.
//
// Both halves run, in this order, exactly as RemoveMember does them. The token lives ten years
// and has no denylist, so deleting the user is the whole of the revocation, while a membership
// row left pointing at a deleted user is invisible in the console and permanently unremovable,
// since RemoveMember looks the user up first and errors on precisely those rows.
//
// Neither half being there already is an error, and for the same reason in both directions:
// nothing ties the two writes together, so an attempt that stops between them leaves one row
// behind, and every later attempt starts over from the top. A key that is already gone is the
// familiar case — the address outlives the user row whenever an owner revokes the key from
// Settings → Team. A membership that is already gone is the rarer one, and refusing it would
// wedge the card, and the live key it points at, for good.
func (s *WorkspaceService) revokeZapierAPIKey(ctx context.Context, workspaceID string, apiKeyEmail string) error {
	apiUser, err := s.userRepo.GetUserByEmail(ctx, apiKeyEmail)
	if err != nil {
		var notFoundErr *domain.ErrUserNotFound
		if errors.As(err, &notFoundErr) {
			s.logger.WithField("workspace_id", workspaceID).
				WithField("user_email", apiKeyEmail).
				Info("Zapier API key user no longer exists, nothing to revoke")
			return nil
		}
		return fmt.Errorf("failed to find the Zapier API key user: %w", err)
	}

	if err := s.repo.RemoveUserFromWorkspace(ctx, apiUser.ID, workspaceID); err != nil {
		// The removal reports a row it did not match the same way it reports a database that
		// is down, so ask which one this was rather than tolerate both. Only an absence we
		// can confirm is passed over; anything else still aborts, because the delete below
		// is the revocation the caller was promised.
		stillMember, memberErr := s.repo.IsUserWorkspaceMember(ctx, apiUser.ID, workspaceID)
		if memberErr != nil || stillMember {
			return fmt.Errorf("failed to remove the Zapier API key user from the workspace: %w", err)
		}

		s.logger.WithField("workspace_id", workspaceID).
			WithField("user_email", apiKeyEmail).
			Info("Zapier API key user has no membership left to remove, finishing the revocation")
	}

	if err := s.userRepo.Delete(ctx, apiUser.ID); err != nil {
		return fmt.Errorf("failed to delete the Zapier API key user: %w", err)
	}

	return nil
}

// UpdateIntegration updates an existing integration in a workspace
// preserveDerivedSESFields copies server-owned SES state from the stored integration onto the
// updated one. These fields are written by webhook registration and tenant provisioning, never by
// a client, so a client's value (or absence of one) must not win.
// hydrateEmailProviderCredentials fills blank credentials on a client-supplied
// provider from the stored one.
//
// Sibling of preserveEmailProviderSecrets, and the difference is which form it
// restores. That one runs on the SAVE path and restores the ciphertext, because
// the value is on its way back to the database. This one runs on paths that
// USE the provider immediately — testing an integration — where the provider
// services sign with the plaintext, so the ciphertext would be no help.
//
// The stored provider comes from a workspace the repository loaded, so AfterLoad
// has already decrypted it.
//
// Only a provider block the caller actually sent is touched, so switching kind
// and testing before saving cannot borrow the previous provider's credential, and
// a credential the caller typed always wins — otherwise a wrong new key would
// appear to work.
//
// Credentials are only filled in for the server they were entered for.
func hydrateEmailProviderCredentials(incoming *domain.EmailProvider, stored *domain.EmailProvider) error {
	if incoming == nil || stored == nil {
		return nil
	}
	fill := func(target *string, value string) {
		if *target == "" {
			*target = value
		}
	}

	if incoming.SES != nil && stored.SES != nil {
		fill(&incoming.SES.SecretKey, stored.SES.SecretKey)
	}
	if incoming.SMTP != nil && stored.SMTP != nil && !domain.SameSMTPServer(*incoming.SMTP, *stored.SMTP) {
		if smtpNeedsStoredSecret(incoming.SMTP, stored.SMTP) {
			return errSMTPServerChanged()
		}
		incoming.SMTP.Username = domain.ResolveSMTPUsername(incoming.SMTP.Username, incoming.SMTP.Password)
	} else if incoming.SMTP != nil && stored.SMTP != nil {
		fill(&incoming.SMTP.Password, stored.SMTP.Password)
		incoming.SMTP.Username = domain.ResolveSMTPUsername(incoming.SMTP.Username, incoming.SMTP.Password)
		fill(&incoming.SMTP.Username, stored.SMTP.Username)
		fill(&incoming.SMTP.OAuth2ClientSecret, stored.SMTP.OAuth2ClientSecret)
		fill(&incoming.SMTP.OAuth2RefreshToken, stored.SMTP.OAuth2RefreshToken)
	}
	if incoming.SparkPost != nil && stored.SparkPost != nil {
		if incoming.SparkPost.APIKey == "" && stored.SparkPost.APIKey != "" &&
			!domain.SameSparkPostServer(*incoming.SparkPost, *stored.SparkPost) {
			return errSparkPostEndpointChanged()
		}
		fill(&incoming.SparkPost.APIKey, stored.SparkPost.APIKey)
	}
	if incoming.Postmark != nil && stored.Postmark != nil {
		fill(&incoming.Postmark.ServerToken, stored.Postmark.ServerToken)
	}
	if incoming.Mailgun != nil && stored.Mailgun != nil {
		fill(&incoming.Mailgun.APIKey, stored.Mailgun.APIKey)
	}
	if incoming.Mailjet != nil && stored.Mailjet != nil {
		fill(&incoming.Mailjet.APIKey, stored.Mailjet.APIKey)
		fill(&incoming.Mailjet.SecretKey, stored.Mailjet.SecretKey)
	}
	if incoming.SendGrid != nil && stored.SendGrid != nil {
		fill(&incoming.SendGrid.APIKey, stored.SendGrid.APIKey)
	}
	return nil
}

func errSMTPServerChanged() error {
	return domain.NewValidationError("enter the SMTP password or secrets again: the server changed or TLS was turned off")
}

func errSparkPostEndpointChanged() error {
	return domain.NewValidationError("enter the SparkPost API key again: the endpoint changed")
}

// smtpNeedsStoredSecret reports whether incoming signs in with a secret it leaves out and
// stored has. A server used without a username needs none.
func smtpNeedsStoredSecret(incoming, stored *domain.SMTPSettings) bool {
	missing := func(sent, plain, encrypted string) bool {
		return sent == "" && (plain != "" || encrypted != "")
	}
	if incoming.AuthType == "oauth2" {
		return missing(incoming.OAuth2ClientSecret, stored.OAuth2ClientSecret, stored.EncryptedOAuth2ClientSecret) ||
			(incoming.OAuth2Provider == "google" &&
				missing(incoming.OAuth2RefreshToken, stored.OAuth2RefreshToken, stored.EncryptedOAuth2RefreshToken))
	}
	return incoming.Username != "" && missing(incoming.Password, stored.Password, stored.EncryptedPassword)
}

// preserveEmailProviderSecrets keeps a stored credential when the caller's payload
// carries none for that provider.
//
// Workspaces do not serve decrypted credentials (domain.Workspace.Redact), so a
// client cannot echo an integration's password back on save. Without this, the
// wholesale `updatedIntegration.EmailProvider = req.Provider` below would wipe the
// stored credential on any edit that does not mention it — changing a sender name
// would silently break sending.
//
// Only a provider block the caller actually sent is touched, so switching kinds
// cannot drag the previous provider's secret across. A caller that supplies a new
// plaintext value is rotating deliberately and wins; an encrypted value here is the
// stored one, any other was refused (UpdateIntegrationRequest.CheckSentCiphertexts).
//
// The Supabase and LLM branches of UpdateIntegration do the same.
//
// SMTP and SparkPost settings carry the address the credential is sent to. When it changes,
// the stored credential does not follow: it must be entered again.
func preserveEmailProviderSecrets(updated *domain.Integration, existing *domain.Integration) error {
	if updated == nil || existing == nil {
		return nil
	}
	keep := func(newPlain, newCipher *string, oldCipher string) {
		if *newPlain == "" && *newCipher == "" {
			*newCipher = oldCipher
		}
	}

	u, e := &updated.EmailProvider, &existing.EmailProvider

	if u.SES != nil && e.SES != nil {
		keep(&u.SES.SecretKey, &u.SES.EncryptedSecretKey, e.SES.EncryptedSecretKey)
	}
	if u.SMTP != nil && e.SMTP != nil && !domain.SameSMTPServer(*u.SMTP, *e.SMTP) {
		if smtpNeedsStoredSecret(u.SMTP, e.SMTP) {
			return errSMTPServerChanged()
		}
		u.SMTP.Username = domain.ResolveSMTPUsername(u.SMTP.Username, u.SMTP.Password)
		// The stored values are not reused here, even when they are sent back encrypted.
		u.SMTP.EncryptedUsername = ""
		u.SMTP.EncryptedPassword = ""
		u.SMTP.EncryptedOAuth2ClientSecret = ""
		u.SMTP.EncryptedOAuth2RefreshToken = ""
	} else if u.SMTP != nil && e.SMTP != nil {
		password := u.SMTP.Password
		if password == "" {
			password = e.SMTP.Password
		}
		u.SMTP.Username = domain.ResolveSMTPUsername(u.SMTP.Username, password)
		keep(&u.SMTP.Password, &u.SMTP.EncryptedPassword, e.SMTP.EncryptedPassword)
		keep(&u.SMTP.OAuth2ClientSecret, &u.SMTP.EncryptedOAuth2ClientSecret, e.SMTP.EncryptedOAuth2ClientSecret)
		keep(&u.SMTP.OAuth2RefreshToken, &u.SMTP.EncryptedOAuth2RefreshToken, e.SMTP.EncryptedOAuth2RefreshToken)
	}
	if u.SparkPost != nil && e.SparkPost != nil {
		if u.SparkPost.APIKey == "" && e.SparkPost.EncryptedAPIKey != "" &&
			!domain.SameSparkPostServer(*u.SparkPost, *e.SparkPost) {
			return errSparkPostEndpointChanged()
		}
		keep(&u.SparkPost.APIKey, &u.SparkPost.EncryptedAPIKey, e.SparkPost.EncryptedAPIKey)
	}
	if u.Postmark != nil && e.Postmark != nil {
		keep(&u.Postmark.ServerToken, &u.Postmark.EncryptedServerToken, e.Postmark.EncryptedServerToken)
	}
	if u.Mailgun != nil && e.Mailgun != nil {
		keep(&u.Mailgun.APIKey, &u.Mailgun.EncryptedAPIKey, e.Mailgun.EncryptedAPIKey)
	}
	if u.Mailjet != nil && e.Mailjet != nil {
		keep(&u.Mailjet.APIKey, &u.Mailjet.EncryptedAPIKey, e.Mailjet.EncryptedAPIKey)
		keep(&u.Mailjet.SecretKey, &u.Mailjet.EncryptedSecretKey, e.Mailjet.EncryptedSecretKey)
	}
	if u.SendGrid != nil && e.SendGrid != nil {
		keep(&u.SendGrid.APIKey, &u.SendGrid.EncryptedAPIKey, e.SendGrid.EncryptedAPIKey)
	}
	return nil
}

func preserveDerivedSESFields(updated *domain.Integration, existing *domain.Integration) {
	if existing == nil || existing.EmailProvider.SES == nil {
		return
	}
	if updated.EmailProvider.SES == nil {
		return
	}

	updated.EmailProvider.SES.ManagedConfigurationSet = existing.EmailProvider.SES.ManagedConfigurationSet
	updated.EmailProvider.SES.ManagedTenantName = existing.EmailProvider.SES.ManagedTenantName

	// InboundTopicARN predates this change and had the same exposure.
	if updated.EmailProvider.SES.InboundTopicARN == "" {
		updated.EmailProvider.SES.InboundTopicARN = existing.EmailProvider.SES.InboundTopicARN
	}
}

func (s *WorkspaceService) UpdateIntegration(ctx context.Context, req domain.UpdateIntegrationRequest) error {
	// Authenticate user and verify they are an owner of the workspace
	// (platform admins are synthesized as owners).
	ctx, user, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, req.WorkspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	if userWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", req.WorkspaceID).WithField("user_id", user.ID).WithField("role", userWorkspace.Role).Error("User is not an owner of the workspace")
		return &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	// A new secret key on the integration that protects sign-ups is checked before it replaces a
	// working one, and before the workspace is locked, because the check calls Turnstile.
	secretChecked := false
	if req.TurnstileSettings != nil {
		stored, err := s.repo.GetByID(ctx, req.WorkspaceID)
		if err != nil {
			s.logger.WithField("workspace_id", req.WorkspaceID).WithField("error", err.Error()).Error("Failed to get workspace")
			return err
		}
		settings := *req.TurnstileSettings
		settings.SecretKey = strings.TrimSpace(settings.SecretKey)
		integration := stored.GetIntegrationByID(req.IntegrationID)
		if integration != nil && integration.Type == domain.IntegrationTypeTurnstile &&
			stored.Settings.BotProtectionIntegrationID == req.IntegrationID &&
			(settings.SecretKey != "" || settings.EncryptedSecretKey != "") {
			if err := req.CheckSentCiphertexts(integration); err != nil {
				return err
			}
			if err := s.checkTurnstileSecret(ctx, &settings); err != nil {
				return err
			}
			secretChecked = true
		}
	}

	var auditBefore, updatedIntegration domain.Integration
	var secretChanged bool
	workspace, err := s.changeSending(ctx, req.WorkspaceID, func(workspace *domain.Workspace) error {
		// Find the existing integration
		existingIntegration := workspace.GetIntegrationByID(req.IntegrationID)
		if existingIntegration == nil {
			s.logger.WithField("workspace_id", req.WorkspaceID).WithField("integration_id", req.IntegrationID).Error("Integration not found")
			return fmt.Errorf("integration not found")
		}
		if err := req.CheckSentCiphertexts(existingIntegration); err != nil {
			return err
		}
		// Snapshot for the audit row: existingIntegration points into the workspace's
		// slice, and the slot is overwritten below.
		auditBefore = *existingIntegration

		// Update the integration
		updatedIntegration = domain.Integration{
			ID:        req.IntegrationID,
			Name:      req.Name,
			Type:      existingIntegration.Type, // Type cannot be changed
			CreatedAt: existingIntegration.CreatedAt,
			UpdatedAt: time.Now().UTC(),
			Sending:   existingIntegration.Sending,

			EncryptedWebhookSecret: existingIntegration.EncryptedWebhookSecret,
			WebhookSecret:          existingIntegration.WebhookSecret,
		}

		if req.Sending != nil {
			if existingIntegration.Type != domain.IntegrationTypeEmail {
				return domain.NewValidationError("only an email integration has sending settings")
			}
			updatedIntegration.Sending = req.Sending.Apply(existingIntegration.Sending)
		}

		// Update type-specific settings
		switch existingIntegration.Type {
		case domain.IntegrationTypeEmail:
			if !req.ProviderSpecified() {
				// The same preserve-on-absence the three branches below get for free from
				// their pointers. Neither helper below can stand in for it: both key off the
				// incoming provider's own blocks, and a body that sent no provider has none.
				// The wholesale assignment therefore used to store an empty provider, which
				// validates clean — an empty Kind reads as "not configured" — and takes the
				// senders, the rate limit and the encrypted credential with it.
				updatedIntegration.EmailProvider = existingIntegration.EmailProvider
				break
			}
			// The emails that wait for this integration would leave through a provider that never
			// knew them, and its reports would come back unread.
			if stored := existingIntegration.EmailProvider.Kind; stored != "" && req.Provider.Kind != stored {
				return &domain.InvalidStateError{Entity: "integration", ID: req.IntegrationID, Action: "update", Status: "set up with " + string(stored),
					Reason: "The provider of an integration cannot change: add another integration, then replace this one"}
			}
			updatedIntegration.EmailProvider = req.Provider
			if err := preserveEmailProviderSecrets(&updatedIntegration, existingIntegration); err != nil {
				return err
			}
			// Derived state belongs to the server, not the client. Without this, any caller whose
			// payload omits these fields — which is every API client that isn't our console —
			// silently wipes them: the SES tenant and configuration set stop being sent, and
			// stop-on-reply breaks because the inbound topic ARN is gone.
			preserveDerivedSESFields(&updatedIntegration, existingIntegration)
		case domain.IntegrationTypeSupabase:
			// Preserve existing encrypted keys if new keys are not provided
			if req.SupabaseSettings != nil {
				// Start with the new settings
				updatedIntegration.SupabaseSettings = req.SupabaseSettings

				// If auth email hook signature key is not provided, preserve the existing one
				if req.SupabaseSettings.AuthEmailHook.SignatureKey == "" &&
					req.SupabaseSettings.AuthEmailHook.EncryptedSignatureKey == "" &&
					existingIntegration.SupabaseSettings != nil {
					updatedIntegration.SupabaseSettings.AuthEmailHook.EncryptedSignatureKey =
						existingIntegration.SupabaseSettings.AuthEmailHook.EncryptedSignatureKey
				}

				// If before user created hook signature key is not provided, preserve the existing one
				if req.SupabaseSettings.BeforeUserCreatedHook.SignatureKey == "" &&
					req.SupabaseSettings.BeforeUserCreatedHook.EncryptedSignatureKey == "" &&
					existingIntegration.SupabaseSettings != nil {
					updatedIntegration.SupabaseSettings.BeforeUserCreatedHook.EncryptedSignatureKey =
						existingIntegration.SupabaseSettings.BeforeUserCreatedHook.EncryptedSignatureKey
				}
			} else {
				// If no settings provided, preserve existing
				updatedIntegration.SupabaseSettings = existingIntegration.SupabaseSettings
			}
		case domain.IntegrationTypeLLM:
			// Preserve existing encrypted API key if new key is not provided
			if req.LLMProvider != nil {
				updatedIntegration.LLMProvider = req.LLMProvider

				// Preserve Anthropic encrypted API key if not provided in update
				if req.LLMProvider.Anthropic != nil &&
					req.LLMProvider.Anthropic.APIKey == "" &&
					req.LLMProvider.Anthropic.EncryptedAPIKey == "" &&
					existingIntegration.LLMProvider != nil &&
					existingIntegration.LLMProvider.Anthropic != nil {
					updatedIntegration.LLMProvider.Anthropic.EncryptedAPIKey =
						existingIntegration.LLMProvider.Anthropic.EncryptedAPIKey
				}

				// The stored OpenAI key only goes to the server it was entered for.
				if req.LLMProvider.OpenAI != nil && req.LLMProvider.OpenAI.APIKey == "" &&
					existingIntegration.LLMProvider != nil && existingIntegration.LLMProvider.OpenAI != nil &&
					existingIntegration.LLMProvider.OpenAI.EncryptedAPIKey != "" &&
					!domain.SameOpenAIServer(*req.LLMProvider.OpenAI, *existingIntegration.LLMProvider.OpenAI) {
					return domain.NewValidationError("enter the API key again: the base URL changed")
				}

				// Preserve OpenAI encrypted API key if not provided in update.
				// NOTE: only the secret (API key) is preserved here. Non-secret fields like
				// model/base_url/reasoning_effort are taken verbatim from req (the whole
				// OpenAI struct above is overwritten), so the frontend must always resend
				// them or they reset to their zero value. Any future SECRET field needs its
				// own preserve-on-blank branch like this one.
				if req.LLMProvider.OpenAI != nil &&
					req.LLMProvider.OpenAI.APIKey == "" &&
					req.LLMProvider.OpenAI.EncryptedAPIKey == "" &&
					existingIntegration.LLMProvider != nil &&
					existingIntegration.LLMProvider.OpenAI != nil {
					updatedIntegration.LLMProvider.OpenAI.EncryptedAPIKey =
						existingIntegration.LLMProvider.OpenAI.EncryptedAPIKey
				}

				// Preserve Gemini encrypted API key if not provided in update
				if req.LLMProvider.Gemini != nil &&
					req.LLMProvider.Gemini.APIKey == "" &&
					req.LLMProvider.Gemini.EncryptedAPIKey == "" &&
					existingIntegration.LLMProvider != nil &&
					existingIntegration.LLMProvider.Gemini != nil {
					updatedIntegration.LLMProvider.Gemini.EncryptedAPIKey =
						existingIntegration.LLMProvider.Gemini.EncryptedAPIKey
				}
			} else {
				// If no settings provided, preserve existing
				updatedIntegration.LLMProvider = existingIntegration.LLMProvider
			}
		case domain.IntegrationTypeFirecrawl:
			// Preserve existing encrypted API key if new key is not provided
			if req.FirecrawlSettings != nil {
				updatedIntegration.FirecrawlSettings = req.FirecrawlSettings

				// The stored key only goes to the server it was entered for.
				if req.FirecrawlSettings.APIKey == "" && existingIntegration.FirecrawlSettings != nil &&
					existingIntegration.FirecrawlSettings.EncryptedAPIKey != "" &&
					!domain.SameFirecrawlServer(*req.FirecrawlSettings, *existingIntegration.FirecrawlSettings) {
					return domain.NewValidationError("enter the Firecrawl API key again: the base URL changed")
				}

				// Preserve encrypted API key if not provided in update
				if req.FirecrawlSettings.APIKey == "" &&
					req.FirecrawlSettings.EncryptedAPIKey == "" &&
					existingIntegration.FirecrawlSettings != nil {
					updatedIntegration.FirecrawlSettings.EncryptedAPIKey =
						existingIntegration.FirecrawlSettings.EncryptedAPIKey
				}
			} else {
				// If no settings provided, preserve existing
				updatedIntegration.FirecrawlSettings = existingIntegration.FirecrawlSettings
			}
		case domain.IntegrationTypeTurnstile:
			if req.TurnstileSettings != nil {
				settings := *req.TurnstileSettings
				settings.SecretKey = strings.TrimSpace(settings.SecretKey)
				// An update that sends no secret key keeps the stored one.
				if settings.SecretKey == "" && settings.EncryptedSecretKey == "" && existingIntegration.TurnstileSettings != nil {
					settings.EncryptedSecretKey = existingIntegration.TurnstileSettings.EncryptedSecretKey
				} else if workspace.Settings.BotProtectionIntegrationID == req.IntegrationID {
					if !secretChecked {
						return &domain.InvalidStateError{Entity: "integration", ID: req.IntegrationID, Action: "update", Status: "changed meanwhile",
							Reason: "The captcha was switched on at the same time, try again"}
					}
				}
				updatedIntegration.TurnstileSettings = &settings
			} else {
				updatedIntegration.TurnstileSettings = existingIntegration.TurnstileSettings
			}
		case domain.IntegrationTypeZapier:
			// Server-owned, the same category as preserveDerivedSESFields above: the address was
			// minted by ConnectZapier and UpdateIntegrationRequest has no field that could carry
			// it, so the stored value is the only source there is. Without this line every rename
			// would leave the record settings-less and Validate would reject it.
			//
			// A rename therefore changes the label alone: the address is immutable, so a card
			// renamed to "Marketing" may keep zapier-support-3f9a1c02@host, which is why the
			// console shows both.
			updatedIntegration.ZapierSettings = existingIntegration.ZapierSettings
		}

		if err := updatedIntegration.SetWebhookSecret(req.WebhookSecret); err != nil {
			return err
		}
		secretChanged = updatedIntegration.WebhookSecret != existingIntegration.WebhookSecret
		if existingIntegration.EmailProvider.Kind == "" { // its provider is set up for the first time
			if err := updatedIntegration.RequireWebhookSecret(); err != nil {
				return err
			}
		}

		// Validate the updated integration
		if err := updatedIntegration.Validate(s.secretKey); err != nil {
			s.logger.WithField("workspace_id", req.WorkspaceID).WithField("integration_id", req.IntegrationID).WithField("error", err.Error()).Error("Failed to validate updated integration")
			return domain.NewValidationError(err.Error())
		}

		// Update the integration in the workspace
		workspace.AddIntegration(updatedIntegration) // This will replace the existing one
		return nil
	})
	if err != nil {
		s.logger.WithField("workspace_id", req.WorkspaceID).WithField("integration_id", req.IntegrationID).WithField("error", err.Error()).Error("Failed to update workspace with updated integration")
		return err
	}

	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetIntegration, req.IntegrationID, req.Name)
		audit.AddMetadata("type", string(auditBefore.Type))
		// Credentials inside the provider block are redacted by AuditDiff; the
		// fact that they changed is kept.
		audit.SetChanges(domain.AuditDiff(auditBefore, updatedIntegration))
		if secretChanged { // never written out, so the changes do not show it
			audit.AddMetadata("webhook_secret_changed", true)
		}
	}

	// The cached blog pages carry the site key of the integration that protects sign-ups.
	if workspace.Settings.BotProtectionIntegrationID == req.IntegrationID {
		s.clearBlogCache()
	}

	return nil
}

// DeleteIntegration deletes an integration from a workspace
func (s *WorkspaceService) DeleteIntegration(ctx context.Context, workspaceID, integrationID string) error {
	return s.deleteIntegration(ctx, workspaceID, integrationID, false)
}

// integrationInUse refuses the deletion of an integration that the workspace relies on.
func integrationInUse(workspace *domain.Workspace, integrationID string, withWorkspace bool) error {
	// Refused rather than clearing the reference, which would switch the protection off
	// without anyone deciding it.
	if workspace.Settings.BotProtectionIntegrationID == integrationID {
		return &domain.InvalidStateError{
			Entity: "integration",
			ID:     integrationID,
			Action: "delete",
			Status: "in use",
			Reason: "Turn the captcha off first",
		}
	}
	// The emails that wait would move to an integration nobody chose.
	if !withWorkspace && workspace.SendChainUses(integrationID) {
		return &domain.InvalidStateError{
			Entity: "integration",
			ID:     integrationID,
			Action: "delete",
			Status: "in use",
			Reason: "Replace it in the sending chain first",
		}
	}
	return nil
}

// providerCleanupTimeout covers the several calls that remove what an integration has at its provider.
const providerCleanupTimeout = 30 * time.Second

// deleteIntegration deletes an integration. withWorkspace tells that the whole workspace goes:
// a chain left broken then matters to nobody.
func (s *WorkspaceService) deleteIntegration(ctx context.Context, workspaceID, integrationID string, withWorkspace bool) error {
	// Authenticate user and verify they are an owner of the workspace
	// (platform admins are synthesized as owners).
	ctx, user, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	if userWorkspace.Role != "owner" {
		s.logger.WithField("workspace_id", workspaceID).WithField("user_id", user.ID).WithField("role", userWorkspace.Role).Error("User is not an owner of the workspace")
		return &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
	}

	// Get the workspace
	workspace, err := s.repo.GetByID(ctx, workspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to get workspace")
		return err
	}

	// Find the integration to get its type before removal
	integration := workspace.GetIntegrationByID(integrationID)
	if integration == nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("integration_id", integrationID).Error("Integration not found")
		return fmt.Errorf("integration not found")
	}

	if err := integrationInUse(workspace, integrationID, withWorkspace); err != nil {
		return err
	}

	// Handle type-specific cleanup before removing the integration
	if audit := domain.AuditFromContext(ctx); audit != nil {
		audit.SetTarget(domain.AuditTargetIntegration, integrationID, integration.Name)
		audit.AddMetadata("type", string(integration.Type))
	}

	switch integration.Type {
	case domain.IntegrationTypeSupabase:
		// Delete all templates and transactional notifications associated with this integration
		err := s.deleteSupabaseIntegrationResources(ctx, workspaceID, integrationID)
		if err != nil {
			s.logger.WithField("workspace_id", workspaceID).
				WithField("integration_id", integrationID).
				WithField("error", err.Error()).
				Warn("Failed to delete Supabase integration resources, continuing with deletion anyway")
		}

	case domain.IntegrationTypeZapier:
		// Revoke the key this card minted, on the same principle as the two cases above:
		// deleting a connector tears down what it owns. Leaving the key alive would strand a
		// live credential whose only remaining trace anywhere is a row on Settings → Team.
		// DeleteWorkspace funnels every integration through here, so deleting a workspace
		// revokes its Zapier keys too.
		//
		// Unlike its neighbours this one aborts the deletion rather than warning past it. The
		// confirmation the user answered says the key is revoked; removing the card anyway
		// would report a revocation that did not happen and leave nothing to retry from.
		if integration.ZapierSettings != nil {
			if err := s.revokeZapierAPIKey(ctx, workspaceID, integration.ZapierSettings.APIKeyEmail); err != nil {
				s.logger.WithField("workspace_id", workspaceID).
					WithField("integration_id", integrationID).
					WithField("error", err.Error()).
					Error("Failed to revoke the Zapier API key, leaving the integration in place")
				return err
			}
		}
	}

	var removed domain.Integration
	_, err = s.repo.Change(ctx, workspaceID, func(workspace *domain.Workspace) error {
		// The settings may have taken it meanwhile.
		if err := integrationInUse(workspace, integrationID, withWorkspace); err != nil {
			return err
		}
		if integration := workspace.GetIntegrationByID(integrationID); integration != nil {
			removed = *integration
		}
		// Attempt to remove the integration
		if !workspace.RemoveIntegration(integrationID) {
			s.logger.WithField("workspace_id", workspaceID).WithField("integration_id", integrationID).Error("Integration not found")
			return fmt.Errorf("integration not found")
		}

		// Check if the integration is referenced in workspace settings
		if workspace.Settings.TransactionalEmailProviderID == integrationID {
			workspace.Settings.TransactionalEmailProviderID = ""
		}
		if workspace.Settings.MarketingEmailProviderID == integrationID {
			workspace.Settings.MarketingEmailProviderID = ""
		}
		return nil
	})
	if err != nil {
		s.logger.WithField("workspace_id", workspaceID).WithField("integration_id", integrationID).WithField("error", err.Error()).Error("Failed to update workspace after integration deletion")
		return err
	}

	// Tear down the provider-side resources this integration owned (except SMTP, which has
	// none), once it is gone: a deletion refused because a role took the integration meanwhile
	// leaves them in place. This is deliberately unconditional: SES resources outlive webhook
	// registration on purpose, so an integration whose webhooks were unregistered still owns a
	// configuration set and, when isolation is enabled, a tenant that AWS bills monthly. Gating
	// on registration would strand both with no way to remove them.
	if removed.Type == domain.IntegrationTypeEmail && s.webhookRegService != nil && removed.EmailProvider.Kind != domain.EmailProviderKindSMTP {
		// Nothing can ask for it again: a caller who leaves does not stop it.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), providerCleanupTimeout)
		defer cancel()
		if err := s.webhookRegService.DeleteIntegrationResources(cleanupCtx, workspaceID, &removed); err != nil {
			s.logger.WithField("workspace_id", workspaceID).
				WithField("integration_id", integrationID).
				WithField("error", err.Error()).
				Warn("Failed to remove the provider resources of a deleted integration")
		}
	}

	return nil
}

// deleteSupabaseIntegrationResources deletes all templates and transactional notifications associated with a Supabase integration
func (s *WorkspaceService) deleteSupabaseIntegrationResources(ctx context.Context, workspaceID, integrationID string) error {
	// Delegate to the Supabase service which has access to all necessary repositories
	return s.supabaseService.DeleteIntegrationResources(ctx, workspaceID, integrationID)
}

// GenerateSecureKey generates a cryptographically secure random key
// with the specified byte length and returns it as a hex-encoded string
func GenerateSecureKey(byteLength int) (string, error) {
	key := make([]byte, byteLength)
	_, err := rand.Read(key)
	if err != nil {
		return "", fmt.Errorf("failed to generate secure key: %w", err)
	}
	return hex.EncodeToString(key), nil
}
