package service

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	domainmocks "github.com/Notifuse/notifuse/internal/domain/mocks"
	broadcastmocks "github.com/Notifuse/notifuse/internal/service/broadcast/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	notifusemjml "github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/safe-mjml/mjml"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// helper to build a minimal valid broadcast
func testBroadcast(workspaceID, id string) *domain.Broadcast {
	now := time.Now().UTC()
	return &domain.Broadcast{
		ID:          id,
		WorkspaceID: workspaceID,
		Name:        "Test Broadcast",
		ChannelType: "email",
		Status:      domain.BroadcastStatusDraft,
		Audience: domain.AudienceSettings{
			List:     "list1",
			Segments: []string{"seg1"},
		},
		Schedule: domain.ScheduleSettings{
			IsScheduled: false,
		},
		TestSettings: domain.BroadcastTestSettings{
			Enabled:    false,
			Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// helper to create a minimal MJML root block
func createMJMLRootBlock() notifusemjml.EmailBlock {
	base := notifusemjml.NewBaseBlock("root", notifusemjml.MJMLComponentMjml)
	base.Attributes["version"] = "4.0.0"
	return &notifusemjml.MJMLBlock{BaseBlock: base}
}

type broadcastSvcDeps struct {
	ctrl               *gomock.Controller
	repo               *domainmocks.MockBroadcastRepository
	workspaceRepo      *domainmocks.MockWorkspaceRepository
	contactRepo        *domainmocks.MockContactRepository
	emailSvc           *domainmocks.MockEmailServiceInterface
	templateSvc        *domainmocks.MockTemplateService
	taskService        *domainmocks.MockTaskService
	taskRepo           *domainmocks.MockTaskRepository
	authService        *domainmocks.MockAuthService
	eventBus           *domainmocks.MockEventBus
	messageHistoryRepo *domainmocks.MockMessageHistoryRepository
	emailQueueRepo     *domainmocks.MockEmailQueueRepository
	listService        *domainmocks.MockListService
	dataFeedFetcher    *broadcastmocks.MockDataFeedFetcher
	svc                *BroadcastService
}

// runsInTx lets the repository's transaction wrapper run its function, with no real
// transaction: the Tx methods are mocked.
func runsInTx(d *broadcastSvcDeps, workspaceID string) {
	d.repo.EXPECT().WithTransaction(gomock.Any(), workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)
}

func setupBroadcastSvc(t *testing.T) *broadcastSvcDeps {
	t.Helper()
	ctrl := gomock.NewController(t)

	repo := domainmocks.NewMockBroadcastRepository(ctrl)
	workspaceRepo := domainmocks.NewMockWorkspaceRepository(ctrl)
	contactRepo := domainmocks.NewMockContactRepository(ctrl)
	emailSvc := domainmocks.NewMockEmailServiceInterface(ctrl)
	templateSvc := domainmocks.NewMockTemplateService(ctrl)
	taskService := domainmocks.NewMockTaskService(ctrl)
	taskRepo := domainmocks.NewMockTaskRepository(ctrl)
	authService := domainmocks.NewMockAuthService(ctrl)
	eventBus := domainmocks.NewMockEventBus(ctrl)
	messageHistoryRepo := domainmocks.NewMockMessageHistoryRepository(ctrl)
	emailQueueRepo := domainmocks.NewMockEmailQueueRepository(ctrl)
	listService := domainmocks.NewMockListService(ctrl)
	dataFeedFetcher := broadcastmocks.NewMockDataFeedFetcher(ctrl)

	// use real no-op logger
	log := logger.NewLoggerWithLevel("disabled")

	svc := NewBroadcastService(
		log,
		repo,
		workspaceRepo,
		emailSvc,
		contactRepo,
		templateSvc,
		taskService,
		taskRepo,
		authService,
		eventBus,
		messageHistoryRepo,
		emailQueueRepo,
		listService,
		dataFeedFetcher,
		"https://api.example.test", nil)

	return &broadcastSvcDeps{
		ctrl:               ctrl,
		repo:               repo,
		workspaceRepo:      workspaceRepo,
		contactRepo:        contactRepo,
		emailSvc:           emailSvc,
		templateSvc:        templateSvc,
		taskService:        taskService,
		taskRepo:           taskRepo,
		authService:        authService,
		eventBus:           eventBus,
		messageHistoryRepo: messageHistoryRepo,
		emailQueueRepo:     emailQueueRepo,
		listService:        listService,
		dataFeedFetcher:    dataFeedFetcher,
		svc:                svc,
	}
}

func authOK(auth *domainmocks.MockAuthService, ctx context.Context, workspaceID string) {
	userWorkspace := &domain.UserWorkspace{
		UserID:      "user1",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceBroadcasts: {Read: true, Write: true},
		},
	}
	auth.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{ID: "user1"}, userWorkspace, nil)
}

// authAs authenticates a member of the workspace with the given role and permissions.
func authAs(auth *domainmocks.MockAuthService, ctx context.Context, workspaceID, role string, perms domain.UserPermissions) {
	userWorkspace := &domain.UserWorkspace{
		UserID:      "user1",
		WorkspaceID: workspaceID,
		Role:        role,
		Permissions: perms,
	}
	auth.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{ID: "user1"}, userWorkspace, nil)
}

// broadcastsAndTemplatesRead is what listing broadcasts with their templates takes.
var broadcastsAndTemplatesRead = domain.UserPermissions{
	domain.PermissionResourceBroadcasts: {Read: true, Write: true},
	domain.PermissionResourceTemplates:  {Read: true},
}

// broadcastsWriteContactsRead is what pointing a per-recipient feed at a URL takes.
var broadcastsWriteContactsRead = domain.UserPermissions{
	domain.PermissionResourceBroadcasts: {Read: true, Write: true},
	domain.PermissionResourceContacts:   {Read: true},
}

func TestBroadcastService_CreateBroadcast_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CreateBroadcastRequest{
		WorkspaceID: "w1",
		Name:        "My Campaign",
		Audience:    domain.AudienceSettings{List: "list1", Segments: []string{"seg1"}},
	}

	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().CreateBroadcast(gomock.Any(), gomock.Any()).Return(nil)

	b, err := d.svc.CreateBroadcast(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, b)
	assert.Equal(t, domain.BroadcastStatusDraft, b.Status)
	assert.Equal(t, req.WorkspaceID, b.WorkspaceID)
	assert.NotEmpty(t, b.ID)
}

func TestBroadcastService_ScheduleBroadcast_SendNow_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)

	// workspace with marketing email provider configured
	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{domain.NewEmailSender("from@example.com", "From")}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// Transaction flow
	committed := false
	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			err := fn(nil)
			committed = err == nil
			return err
		},
	)

	// Inside tx: get -> update -> the broadcast's task; after the commit, that task runs
	draft := testBroadcast(req.WorkspaceID, req.ID)
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(draft, nil)
	d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
	d.taskService.EXPECT().ScheduleBroadcastTask(gomock.Any(), "w1", "b1", true, (*time.Time)(nil)).DoAndReturn(
		func(context.Context, string, string, bool, *time.Time) (string, error) {
			assert.False(t, committed, "the task is written before the broadcast commits")
			return "task-1", nil
		})
	d.taskService.EXPECT().RunTaskNow("w1", "task-1").Do(func(string, string) {
		assert.True(t, committed, "this broadcast's task runs once the broadcast has committed")
	})

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_PauseBroadcast_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.PauseBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)

	sending := testBroadcast(req.WorkspaceID, req.ID)
	sending.Status = domain.BroadcastStatusProcessing
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(sending, nil)
	d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
	d.emailQueueRepo.EXPECT().PauseBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).Return(int64(0), nil)
	d.eventBus.EXPECT().PublishWithAck(gomock.Any(), gomock.Any(), gomock.Any()).Do(func(_ context.Context, _ domain.EventPayload, ack domain.EventAckCallback) { ack(nil) })

	err := d.svc.PauseBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_ResumeBroadcast_ToScheduled_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ResumeBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)
	noTaskStateYet(d)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)

	paused := testBroadcast(req.WorkspaceID, req.ID)
	paused.Status = domain.BroadcastStatusPaused
	// schedule in the future
	future := time.Now().UTC().Add(2 * time.Hour)
	_ = paused.Schedule.SetScheduledDateTime(future, "UTC")
	paused.Schedule.IsScheduled = true

	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(paused, nil)
	d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
	d.emailQueueRepo.EXPECT().ResumeBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).Return(int64(0), nil)
	d.eventBus.EXPECT().PublishWithAck(gomock.Any(), gomock.Any(), gomock.Any()).Do(func(_ context.Context, _ domain.EventPayload, ack domain.EventAckCallback) { ack(nil) })

	err := d.svc.ResumeBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_SendToIndividual_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "to@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	// workspace with marketing provider and default sender
	sender := domain.NewEmailSender("from@example.com", "From")
	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt", SecretKey: "sk_test"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// broadcast with a single variation
	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	// contact may be found or not; return nil to test non-fatal path
	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(nil, errors.New("not found")).AnyTimes()

	// template fetch and compile
	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID:         sender.ID,
			Subject:          "Hello",
			CompiledPreview:  "<p>preview</p>",
			VisualEditorTree: createMJMLRootBlock(),
		},
		Category:  string(domain.TemplateCategoryMarketing),
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	compiledHTML := "<html>ok</html>"
	d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, payload domain.CompileTemplateRequest) (*domain.CompileTemplateResponse, error) {
		return &domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil
	})

	d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).Return(nil)

	d.messageHistoryRepo.EXPECT().Create(gomock.Any(), req.WorkspaceID, gomock.Any(), gomock.Any()).Do(
		func(_ context.Context, _ string, _ string, msg *domain.MessageHistory) {
			// Verify list_id is populated from broadcast audience
			assert.NotNil(t, msg.ListID)
			assert.Equal(t, b.Audience.List, *msg.ListID)
		},
	).Return(nil)

	err := d.svc.SendToIndividual(ctx, req)
	require.NoError(t, err)
}

// TestBroadcastService_SendToIndividual_NeverMintsIdentityToken pins the
// decision recorded at the TrackingSettings construction in SendToIndividual:
// this path identifies nobody, whatever the workspace has configured. The
// recipient address is typed by an operator into the send-to-individual box, so
// a token here would hand a contact's week-long identity to whichever inbox
// that address happens to be. Both branches of the contact lookup are covered
// because a mint added later would most plausibly be gated on the contact
// having been found — that variant has to fail here too.
func TestBroadcastService_SendToIndividual_NeverMintsIdentityToken(t *testing.T) {
	const secretKey = "sk_test_identity"
	const recipient = "to@example.com"

	// Everything the real send paths gate the mint on is satisfied here — feature
	// on, a non-empty allowlist, a workspace secret key — and the probe proves a
	// token is actually mintable from them. Without it an empty token below could
	// equally mean a mint that failed, which pins nothing.
	webAnalytics := &domain.WebAnalyticsSettings{
		Enabled:        true,
		AllowedDomains: []string{"example.com", "*.example.com"},
	}
	probe, err := domain.BuildWebIdentifyToken(recipient, "", secretKey, domain.WebIdentifyTokenTTL, time.Now().UTC())
	require.NoError(t, err, "these settings must be able to mint, or this test pins nothing")
	require.NotEmpty(t, probe)

	testCases := []struct {
		name       string
		contact    *domain.Contact
		contactErr error
	}{
		{name: "address belongs to a known contact", contact: &domain.Contact{Email: recipient}},
		{name: "address matches no contact", contactErr: errors.New("contact not found")},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			d := setupBroadcastSvc(t)
			defer d.ctrl.Finish()

			ctx := context.Background()
			req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: recipient}
			authOK(d.authService, ctx, req.WorkspaceID)

			sender := domain.NewEmailSender("from@example.com", "From")
			workspace := &domain.Workspace{
				ID: "w1",
				Settings: domain.WorkspaceSettings{
					MarketingEmailProviderID: "mkt",
					SecretKey:                secretKey,
					EmailTrackingEnabled:     true,
					WebAnalytics:             webAnalytics,
				},
				Integrations: domain.Integrations{
					{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
				},
			}
			d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

			b := testBroadcast(req.WorkspaceID, req.BroadcastID)
			b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
			d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

			d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(tc.contact, tc.contactErr)

			template := &domain.Template{
				ID:      "tplA",
				Name:    "Template A",
				Channel: "email",
				Email: &domain.EmailTemplate{
					SenderID:         sender.ID,
					Subject:          "Hello",
					CompiledPreview:  "<p>preview</p>",
					VisualEditorTree: createMJMLRootBlock(),
				},
				Category:  string(domain.TemplateCategoryMarketing),
				CreatedAt: time.Now(),
				UpdatedAt: time.Now(),
			}
			d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

			// The compiler is the only consumer of the identity: TrackLinks reads
			// these settings to decide what rides on each rewritten link, so an
			// empty token here is an email whose links identify nobody.
			compiledHTML := "<html>ok</html>"
			d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, payload domain.CompileTemplateRequest) (*domain.CompileTemplateResponse, error) {
				assert.Empty(t, payload.TrackingSettings.IdentifyToken, "send-to-individual must not mint an identity for an operator-typed address")
				assert.Empty(t, payload.TrackingSettings.IdentifyAllowedHosts, "no identity means no hosts to hand it to either")
				return &domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil
			})

			d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).Return(nil)
			d.messageHistoryRepo.EXPECT().Create(gomock.Any(), req.WorkspaceID, gomock.Any(), gomock.Any()).Return(nil)

			require.NoError(t, d.svc.SendToIndividual(ctx, req))
		})
	}
}

// TestBroadcastService_SendToIndividual_SetsTrackingSigningKey pins that a
// send-to-individual compiles with the workspace's tracking key, so its tracked links
// are signed like those of the broadcast itself.
func TestBroadcastService_SendToIndividual_SetsTrackingSigningKey(t *testing.T) {
	const secretKey = "sk_test_signing_key"
	want := domain.TrackingSigningKey(secretKey)
	require.NotEmpty(t, want)

	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "to@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	sender := domain.NewEmailSender("from@example.com", "From")
	workspace := &domain.Workspace{
		ID: "w1",
		Settings: domain.WorkspaceSettings{
			MarketingEmailProviderID: "mkt",
			SecretKey:                secretKey,
			EmailTrackingEnabled:     true,
		},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(nil, errors.New("not found")).AnyTimes()

	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID:         sender.ID,
			Subject:          "Hello",
			VisualEditorTree: createMJMLRootBlock(),
		},
		Category: string(domain.TemplateCategoryMarketing),
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	var captured *domain.CompileTemplateRequest
	compiledHTML := "<html>ok</html>"
	d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, payload domain.CompileTemplateRequest) (*domain.CompileTemplateResponse, error) {
		captured = &payload
		return &domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil
	})

	d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).Return(nil)
	d.messageHistoryRepo.EXPECT().Create(gomock.Any(), req.WorkspaceID, gomock.Any(), gomock.Any()).Return(nil)

	require.NoError(t, d.svc.SendToIndividual(ctx, req))

	require.NotNil(t, captured)
	assert.Equal(t, want, captured.TrackingSettings.SigningKey)
}

func TestBroadcastService_GetTestResults_ComputesRecommendation(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	authOK(d.authService, ctx, workspaceID)

	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusTesting
	b.TestSettings.Enabled = true
	b.TestSettings.AutoSendWinner = false
	b.TestSettings.Variations = []domain.BroadcastVariation{
		{VariationName: "A", TemplateID: "tplA"},
		{VariationName: "B", TemplateID: "tplB"},
	}
	d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(b, nil)

	// stats for A and B
	d.messageHistoryRepo.EXPECT().GetBroadcastVariationStats(ctx, workspaceID, broadcastID, "tplA").Return(&domain.MessageHistoryStatusSum{TotalSent: 100, TotalDelivered: 100, TotalOpensTracked: 100, TotalClicksTracked: 100, TotalOpened: 30, TotalClicked: 5}, nil)
	d.messageHistoryRepo.EXPECT().GetBroadcastVariationStats(ctx, workspaceID, broadcastID, "tplB").Return(&domain.MessageHistoryStatusSum{TotalSent: 100, TotalDelivered: 100, TotalOpensTracked: 100, TotalClicksTracked: 100, TotalOpened: 25, TotalClicked: 10}, nil)

	res, err := d.svc.GetTestResults(ctx, workspaceID, broadcastID)
	require.NoError(t, err)
	require.NotNil(t, res)
	// Variation B should win: higher clicks weighted 0.7
	assert.Equal(t, "tplB", res.RecommendedWinner)
	assert.Equal(t, b.Status, domain.BroadcastStatus(res.Status))
}

func TestBroadcastService_SelectWinner_SetsWinnerAndResumesTask(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	winner := "tplA"
	authOK(d.authService, ctx, workspaceID)

	// transaction wrapper; committed turns true once it has returned
	committed := false
	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			err := fn(nil)
			committed = err == nil
			return err
		},
	)

	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusTesting
	b.TestSettings.Enabled = true
	b.TestSettings.AutoSendWinner = false
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: winner}, {VariationName: "B", TemplateID: "tplB"}}

	d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
	d.repo.EXPECT().UpdateBroadcastTx(ctx, gomock.Any(), gomock.Any()).Return(nil)

	// Task repo: wake the task if present, once the winner is committed, so the
	// broadcast row is not held during calls to the system database. Never
	// Update: writing back the task it read would hand a running task to a
	// second execution.
	task := &domain.Task{ID: "task1", WorkspaceID: workspaceID, Status: domain.TaskStatusPaused}
	d.taskRepo.EXPECT().GetTaskByBroadcastID(ctx, workspaceID, broadcastID).DoAndReturn(
		func(context.Context, string, string) (*domain.Task, error) {
			assert.True(t, committed, "the task is looked up after the winner is committed")
			return task, nil
		})
	d.taskRepo.EXPECT().WakeTask(ctx, workspaceID, task.ID, gomock.Any()).DoAndReturn(
		func(context.Context, string, string, time.Time) (bool, error) {
			assert.True(t, committed, "the task is woken after the winner is committed")
			return true, nil
		})

	// A woken task is run straight away: this broadcast's task, by its ID.
	d.taskService.EXPECT().RunTaskNow(workspaceID, task.ID).Do(func(string, string) {
		assert.True(t, committed, "the task runs after the winner is committed")
	})

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, winner)
	require.NoError(t, err)
}

// TestBroadcastService_SelectWinner_LeavesAHeldTaskToItsRun covers a pick made
// while the broadcast's run holds its task: the run switches to the winner on
// its next refresh, so the pick must neither wake the task nor start a second
// execution.
func TestBroadcastService_SelectWinner_LeavesAHeldTaskToItsRun(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	winner := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)

	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusTesting
	b.TestSettings.Enabled = true
	b.TestSettings.AutoSendWinner = false
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: winner}, {VariationName: "B", TemplateID: "tplB"}}

	d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
	d.repo.EXPECT().UpdateBroadcastTx(ctx, gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _ *sql.Tx, saved *domain.Broadcast) error {
			require.NotNil(t, saved.WinningTemplate)
			assert.Equal(t, winner, *saved.WinningTemplate)
			assert.Equal(t, domain.BroadcastStatusWinnerSelected, saved.Status)
			return nil
		})

	task := &domain.Task{ID: "task1", WorkspaceID: workspaceID, Status: domain.TaskStatusRunning}
	d.taskRepo.EXPECT().GetTaskByBroadcastID(ctx, workspaceID, broadcastID).Return(task, nil)
	d.taskRepo.EXPECT().WakeTask(ctx, workspaceID, task.ID, gomock.Any()).Return(false, nil)

	d.taskService.EXPECT().RunTaskNow(gomock.Any(), gomock.Any()).Times(0)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, winner)
	require.NoError(t, err)
}

// TestBroadcastService_SelectWinner_TaskGoneBeforeWake keeps the "no task"
// answer when the task disappears between the lookup and the wake.
func TestBroadcastService_SelectWinner_TaskGoneBeforeWake(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			b := testBroadcast(workspaceID, broadcastID)
			b.Status = domain.BroadcastStatusTestCompleted
			b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: templateID}}
			d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
			d.repo.EXPECT().UpdateBroadcastTx(ctx, gomock.Any(), gomock.Any()).Return(nil)

			task := &domain.Task{ID: "task1", WorkspaceID: workspaceID, Status: domain.TaskStatusPending}
			d.taskRepo.EXPECT().GetTaskByBroadcastID(ctx, workspaceID, broadcastID).Return(task, nil)
			d.taskRepo.EXPECT().WakeTask(ctx, workspaceID, task.ID, gomock.Any()).Return(false, domain.ErrTaskNotFound)
			return fn(nil)
		},
	)
	d.taskService.EXPECT().ExecutePendingTasks(gomock.Any(), gomock.Any()).Times(0)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.NoError(t, err)
}

// A wake that fails after the winner is saved returns its error and leaves the
// winner saved (the next test covers the owner repeating that pick).
func TestBroadcastService_SelectWinner_WakeErrorKeepsTheSavedWinner(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)
	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusTestCompleted
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: templateID}}
	d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
	d.repo.EXPECT().UpdateBroadcastTx(ctx, gomock.Any(), gomock.Any()).Return(nil)

	task := &domain.Task{ID: "task1", WorkspaceID: workspaceID, Status: domain.TaskStatusPaused}
	d.taskRepo.EXPECT().GetTaskByBroadcastID(ctx, workspaceID, broadcastID).Return(task, nil)
	d.taskRepo.EXPECT().WakeTask(ctx, workspaceID, task.ID, gomock.Any()).Return(false, errors.New("system db down"))
	d.taskService.EXPECT().ExecutePendingTasks(gomock.Any(), gomock.Any()).Times(0)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "system db down")
}

// Repeating the pick recorded on a broadcast in winner_selected saves nothing
// again and wakes the task.
func TestBroadcastService_SelectWinner_RepeatingTheRecordedPickWakesTheTask(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)
	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusWinnerSelected
	recorded := templateID
	b.WinningTemplate = &recorded
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: templateID}, {VariationName: "B", TemplateID: "tplB"}}
	d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
	d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	task := &domain.Task{ID: "task1", WorkspaceID: workspaceID, Status: domain.TaskStatusPaused}
	d.taskRepo.EXPECT().GetTaskByBroadcastID(ctx, workspaceID, broadcastID).Return(task, nil)
	d.taskRepo.EXPECT().WakeTask(ctx, workspaceID, task.ID, gomock.Any()).Return(true, nil)
	d.taskService.EXPECT().RunTaskNow(workspaceID, task.ID)

	require.NoError(t, d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID))
}

// Once the owner's pick is recorded and the broadcast waits for its run
// (winner_selected), another pick is refused and wakes nothing.
func TestBroadcastService_SelectWinner_RefusesADifferentPickOnceChosen(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)
	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusWinnerSelected
	recorded := "tplA"
	b.WinningTemplate = &recorded
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}, {VariationName: "B", TemplateID: "tplB"}}
	d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
	d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	d.taskRepo.EXPECT().GetTaskByBroadcastID(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	d.taskRepo.EXPECT().WakeTask(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, "tplB")
	require.Error(t, err)
	requireInvalidState(t, err, "broadcast", "b1", "select_winner", string(domain.BroadcastStatusWinnerSelected))
}

func TestBroadcastService_SetTaskService_SetsField(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	// Create a new mock task service and set it
	newTaskSvc := domainmocks.NewMockTaskService(d.ctrl)
	d.svc.SetTaskService(newTaskSvc)

	// Since tests are in the same package, we can assert internal field
	assert.Equal(t, newTaskSvc, d.svc.taskService)
}

func TestBroadcastService_GetBroadcast_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	authOK(d.authService, ctx, workspaceID)

	expected := testBroadcast(workspaceID, broadcastID)
	d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(expected, nil)

	b, err := d.svc.GetBroadcast(ctx, workspaceID, broadcastID, domain.GetBroadcastOptions{})
	require.NoError(t, err)
	assert.Equal(t, expected, b)
}

// broadcasts.get with with_templates: the service sets the variations' templates, as
// ListBroadcasts does, and a template it cannot read leaves its variation without it.
func TestBroadcastService_GetBroadcast_WithTemplates(t *testing.T) {
	ctx := context.Background()
	workspaceID, broadcastID := "w1", "b1"
	withVariations := func() *domain.Broadcast {
		b := testBroadcast(workspaceID, broadcastID)
		b.TestSettings.Variations = []domain.BroadcastVariation{
			{VariationName: "A", TemplateID: "tplA"},
			{VariationName: "B", TemplateID: "tplB"},
		}
		return b
	}

	t.Run("sets each template, and warns once for one it cannot read", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()
		log := pkgmocks.NewMockLogger(d.ctrl)
		d.svc.logger = log
		authAs(d.authService, ctx, workspaceID, "member", broadcastsAndTemplatesRead)
		// The unreadable template is not the last: the variation after it still gets its own.
		broadcast := withVariations()
		broadcast.TestSettings.Variations = append(broadcast.TestSettings.Variations, domain.BroadcastVariation{VariationName: "C", TemplateID: "tplC"})
		d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(broadcast, nil)
		d.templateSvc.EXPECT().GetTemplateByID(ctx, workspaceID, "tplA", int64(0)).Return(&domain.Template{ID: "tplA"}, nil)
		d.templateSvc.EXPECT().GetTemplateByID(ctx, workspaceID, "tplB", int64(0)).Return(nil, errors.New("template error"))
		d.templateSvc.EXPECT().GetTemplateByID(ctx, workspaceID, "tplC", int64(0)).Return(&domain.Template{ID: "tplC"}, nil)
		log.EXPECT().WithFields(map[string]interface{}{
			"error": "template error", "broadcast_id": broadcastID, "template_id": "tplB",
		}).Return(log)
		log.EXPECT().Warn("Failed to fetch template for broadcast variation")

		b, err := d.svc.GetBroadcast(ctx, workspaceID, broadcastID, domain.GetBroadcastOptions{WithTemplates: true})

		require.NoError(t, err)
		require.NotNil(t, b.TestSettings.Variations[0].Template)
		assert.Equal(t, "tplA", b.TestSettings.Variations[0].Template.ID)
		assert.Nil(t, b.TestSettings.Variations[1].Template)
		require.NotNil(t, b.TestSettings.Variations[2].Template)
		assert.Equal(t, "tplC", b.TestSettings.Variations[2].Template.ID)
	})

	// The strict mocks refuse any template lookup and any log.
	t.Run("a member without Templates read gets the variations without their templates", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()
		d.svc.logger = pkgmocks.NewMockLogger(d.ctrl)
		authAs(d.authService, ctx, workspaceID, "member", domain.UserPermissions{
			domain.PermissionResourceBroadcasts: {Read: true},
		})
		d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(withVariations(), nil)

		b, err := d.svc.GetBroadcast(ctx, workspaceID, broadcastID, domain.GetBroadcastOptions{WithTemplates: true})

		require.NoError(t, err)
		assert.Equal(t, "tplA", b.TestSettings.Variations[0].TemplateID)
		assert.Nil(t, b.TestSettings.Variations[0].Template)
		assert.Nil(t, b.TestSettings.Variations[1].Template)
	})

	t.Run("without the option the templates are not read", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()
		authAs(d.authService, ctx, workspaceID, "member", broadcastsAndTemplatesRead)
		d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(withVariations(), nil)

		b, err := d.svc.GetBroadcast(ctx, workspaceID, broadcastID, domain.GetBroadcastOptions{})

		require.NoError(t, err)
		assert.Nil(t, b.TestSettings.Variations[0].Template)
	})
}

func TestBroadcastService_UpdateBroadcast_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.UpdateBroadcastRequest{
		WorkspaceID: "w1",
		ID:          "b1",
		Name:        "Updated Name",
		Audience:    domain.AudienceSettings{List: "list1", Segments: []string{"seg1"}},
		Schedule:    domain.ScheduleSettings{IsScheduled: false},
		TestSettings: domain.BroadcastTestSettings{
			Enabled:    false,
			Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}},
		},
	}
	authOK(d.authService, ctx, req.WorkspaceID)

	existing := testBroadcast(req.WorkspaceID, req.ID)
	existing.Status = domain.BroadcastStatusDraft

	runsInTx(d, req.WorkspaceID)

	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(existing, nil)
	d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

	updated, err := d.svc.UpdateBroadcast(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, updated)
	assert.Equal(t, req.Name, updated.Name)
}

func TestBroadcastService_ListBroadcasts_WithTemplates(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	params := domain.ListBroadcastsParams{WorkspaceID: "w1", WithTemplates: true}
	authAs(d.authService, ctx, params.WorkspaceID, "member", broadcastsAndTemplatesRead)

	b := testBroadcast(params.WorkspaceID, "b1")
	// Ensure there is a variation to load template for
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	resp := &domain.BroadcastListResponse{Broadcasts: []*domain.Broadcast{b}, TotalCount: 1}

	d.repo.EXPECT().ListBroadcasts(ctx, gomock.Any()).Return(resp, nil)

	// Template returned
	tmpl := &domain.Template{ID: "tplA", Email: &domain.EmailTemplate{Subject: "S", SenderID: "sender"}}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, params.WorkspaceID, "tplA", int64(0)).Return(tmpl, nil)

	out, err := d.svc.ListBroadcasts(ctx, params)
	require.NoError(t, err)
	require.NotNil(t, out)
	require.Len(t, out.Broadcasts, 1)
	v := out.Broadcasts[0].TestSettings.Variations[0]
	require.NotNil(t, v.Template)
	assert.Equal(t, "tplA", v.Template.ID)
}

func TestBroadcastService_CancelBroadcast_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CancelBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)

	// Transaction wrapper
	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)

	scheduled := testBroadcast(req.WorkspaceID, req.ID)
	scheduled.Status = domain.BroadcastStatusScheduled

	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(scheduled, nil)
	d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
	d.emailQueueRepo.EXPECT().DeleteBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).Return(int64(0), nil)

	// Publish event and ack
	d.eventBus.EXPECT().PublishWithAck(gomock.Any(), gomock.Any(), gomock.Any()).Do(
		func(_ context.Context, _ domain.EventPayload, ack domain.EventAckCallback) { ack(nil) },
	)

	err := d.svc.CancelBroadcast(ctx, req)
	require.NoError(t, err)
}

// Error scenario tests

func TestBroadcastService_CreateBroadcast_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CreateBroadcastRequest{WorkspaceID: "w1", Name: "Test"}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").Return(ctx, nil, nil, errors.New("auth failed"))

	_, err := d.svc.CreateBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_CreateBroadcast_PermissionDenied(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CreateBroadcastRequest{WorkspaceID: "w1", Name: "Test"}

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user1",
		WorkspaceID: "w1",
		Role:        "viewer",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceBroadcasts: {Read: true, Write: false},
		},
	}
	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").Return(ctx, &domain.User{ID: "user1"}, userWorkspace, nil)

	_, err := d.svc.CreateBroadcast(ctx, req)
	require.Error(t, err)
	assert.IsType(t, &domain.PermissionError{}, err)
}

func TestBroadcastService_CreateBroadcast_ValidationFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CreateBroadcastRequest{WorkspaceID: "w1", Name: ""} // empty name should fail validation
	authOK(d.authService, ctx, req.WorkspaceID)

	_, err := d.svc.CreateBroadcast(ctx, req)
	require.Error(t, err)
}

func TestBroadcastService_CreateBroadcast_RepositoryFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CreateBroadcastRequest{
		WorkspaceID: "w1",
		Name:        "Test",
		Audience:    domain.AudienceSettings{List: "list1", Segments: []string{"seg1"}},
	}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().CreateBroadcast(gomock.Any(), gomock.Any()).Return(errors.New("db error"))

	_, err := d.svc.CreateBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "db error")
}

func TestBroadcastService_GetBroadcast_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, errors.New("auth failed"))

	_, err := d.svc.GetBroadcast(ctx, workspaceID, broadcastID, domain.GetBroadcastOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_GetBroadcast_PermissionDenied(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user1",
		WorkspaceID: workspaceID,
		Role:        "none",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceBroadcasts: {Read: false, Write: false},
		},
	}
	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{ID: "user1"}, userWorkspace, nil)

	_, err := d.svc.GetBroadcast(ctx, workspaceID, broadcastID, domain.GetBroadcastOptions{})
	require.Error(t, err)
	assert.IsType(t, &domain.PermissionError{}, err)
}

func TestBroadcastService_UpdateBroadcast_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.UpdateBroadcastRequest{WorkspaceID: "w1", ID: "b1"}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").Return(ctx, nil, nil, errors.New("auth failed"))

	_, err := d.svc.UpdateBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_UpdateBroadcast_GetBroadcastFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.UpdateBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)

	runsInTx(d, req.WorkspaceID)

	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(nil, errors.New("not found"))

	_, err := d.svc.UpdateBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestBroadcastService_UpdateBroadcast_ValidationFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.UpdateBroadcastRequest{
		WorkspaceID: "w1",
		ID:          "b1",
		Name:        "", // empty name should fail validation
	}
	authOK(d.authService, ctx, req.WorkspaceID)

	existing := testBroadcast(req.WorkspaceID, req.ID)
	runsInTx(d, req.WorkspaceID)
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(existing, nil)

	_, err := d.svc.UpdateBroadcast(ctx, req)
	require.Error(t, err)
}

func TestBroadcastService_UpdateBroadcast_RepositoryFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.UpdateBroadcastRequest{
		WorkspaceID: "w1",
		ID:          "b1",
		Name:        "Updated Name",
		Audience:    domain.AudienceSettings{List: "list1", Segments: []string{"seg1"}},
		Schedule:    domain.ScheduleSettings{IsScheduled: false},
		TestSettings: domain.BroadcastTestSettings{
			Enabled:    false,
			Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}},
		},
	}
	authOK(d.authService, ctx, req.WorkspaceID)

	existing := testBroadcast(req.WorkspaceID, req.ID)
	runsInTx(d, req.WorkspaceID)
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(existing, nil)
	d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("db error"))

	_, err := d.svc.UpdateBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "db error")
}

func TestBroadcastService_ListBroadcasts_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	params := domain.ListBroadcastsParams{WorkspaceID: "w1"}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").Return(ctx, nil, nil, errors.New("auth failed"))

	_, err := d.svc.ListBroadcasts(ctx, params)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_ListBroadcasts_RepositoryFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	params := domain.ListBroadcastsParams{WorkspaceID: "w1"}
	authOK(d.authService, ctx, params.WorkspaceID)

	d.repo.EXPECT().ListBroadcasts(ctx, gomock.Any()).Return(nil, errors.New("db error"))

	_, err := d.svc.ListBroadcasts(ctx, params)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "db error")
}

func TestBroadcastService_ListBroadcasts_DefaultPagination(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	params := domain.ListBroadcastsParams{WorkspaceID: "w1", Limit: 0, Offset: -1} // test defaults
	authOK(d.authService, ctx, params.WorkspaceID)

	expectedParams := params
	expectedParams.Limit = 50 // default
	expectedParams.Offset = 0 // corrected negative

	resp := &domain.BroadcastListResponse{Broadcasts: []*domain.Broadcast{}, TotalCount: 0}
	d.repo.EXPECT().ListBroadcasts(ctx, expectedParams).Return(resp, nil)

	out, err := d.svc.ListBroadcasts(ctx, params)
	require.NoError(t, err)
	require.NotNil(t, out)
}

func TestBroadcastService_ListBroadcasts_MaxLimit(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	params := domain.ListBroadcastsParams{WorkspaceID: "w1", Limit: 200} // over max
	authOK(d.authService, ctx, params.WorkspaceID)

	expectedParams := params
	expectedParams.Limit = 100 // capped at max

	resp := &domain.BroadcastListResponse{Broadcasts: []*domain.Broadcast{}, TotalCount: 0}
	d.repo.EXPECT().ListBroadcasts(ctx, expectedParams).Return(resp, nil)

	out, err := d.svc.ListBroadcasts(ctx, params)
	require.NoError(t, err)
	require.NotNil(t, out)
}

func TestBroadcastService_ListBroadcasts_WithTemplates_TemplateError(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	params := domain.ListBroadcastsParams{WorkspaceID: "w1", WithTemplates: true}
	authAs(d.authService, ctx, params.WorkspaceID, "member", broadcastsAndTemplatesRead)

	b := testBroadcast(params.WorkspaceID, "b1")
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	resp := &domain.BroadcastListResponse{Broadcasts: []*domain.Broadcast{b}, TotalCount: 1}

	d.repo.EXPECT().ListBroadcasts(ctx, gomock.Any()).Return(resp, nil)

	// Template fetch fails - should continue without failing whole request
	d.templateSvc.EXPECT().GetTemplateByID(ctx, params.WorkspaceID, "tplA", int64(0)).Return(nil, errors.New("template error"))

	out, err := d.svc.ListBroadcasts(ctx, params)
	require.NoError(t, err)
	require.NotNil(t, out)
	require.Len(t, out.Broadcasts, 1)
	// Template should be nil since fetch failed
	assert.Nil(t, out.Broadcasts[0].TestSettings.Variations[0].Template)
}

func TestBroadcastService_ScheduleBroadcast_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1"}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").Return(ctx, nil, nil, errors.New("auth failed"))

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_ScheduleBroadcast_ValidationFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "", ID: "b1"} // empty workspace should fail

	// Mock auth with empty workspace ID
	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "").Return(ctx, nil, nil, errors.New("invalid workspace"))

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.Error(t, err)
}

func TestBroadcastService_ScheduleBroadcast_WorkspaceNotFound(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(nil, errors.New("workspace not found"))

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get workspace")
}

func TestBroadcastService_ScheduleBroadcast_NoEmailProvider(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)

	// workspace without marketing email provider
	workspace := &domain.Workspace{
		ID:           "w1",
		Settings:     domain.WorkspaceSettings{},
		Integrations: domain.Integrations{},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no marketing email provider configured")
}

func TestBroadcastService_ScheduleBroadcast_TransactionFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)

	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).Return(errors.New("transaction error"))

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "transaction error")
}

func TestBroadcastService_ScheduleBroadcast_InvalidStatus(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)

	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			// broadcast with invalid status for scheduling
			broadcast := testBroadcast(req.WorkspaceID, req.ID)
			broadcast.Status = domain.BroadcastStatusProcessing // not draft
			d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(broadcast, nil)
			return fn(nil)
		},
	)

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.Error(t, err)
	requireInvalidState(t, err, "broadcast", req.ID, "schedule", string(domain.BroadcastStatusProcessing))
}

func TestBroadcastService_ScheduleBroadcast_TaskSchedulingFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)
	taskWriteErr := errors.New("system database unavailable")

	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			draft := testBroadcast(req.WorkspaceID, req.ID)
			d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(draft, nil)
			d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

			// The task cannot be written: the transaction returns the error, so the
			// broadcast rolls back, and nothing runs.
			d.taskService.EXPECT().ScheduleBroadcastTask(gomock.Any(), "w1", "b1", true, gomock.Any()).
				Return("", taskWriteErr)
			err := fn(nil)
			assert.ErrorIs(t, err, taskWriteErr, "the transaction rolls back on the task's error")
			return err
		},
	)
	d.taskService.EXPECT().RunTaskNow(gomock.Any(), gomock.Any()).Times(0)

	err := d.svc.ScheduleBroadcast(ctx, req)
	assert.ErrorIs(t, err, taskWriteErr)
}

// Global Feed Integration Tests

func TestBroadcastService_ScheduleWithGlobalFeed_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)

	// workspace with marketing email provider configured
	workspace := &domain.Workspace{
		ID:       "w1",
		Name:     "Test Workspace",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{domain.NewEmailSender("from@example.com", "From")}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// Transaction flow
	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			return fn(nil)
		},
	)

	// Inside tx: get broadcast with GlobalFeed enabled
	draft := testBroadcast(req.WorkspaceID, req.ID)
	draft.DataFeed = &domain.DataFeedSettings{
		GlobalFeed: &domain.GlobalFeedSettings{
			Enabled: true,
			URL:     "https://api.example.com/feed",
		},
	}
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(draft, nil)

	// List service returns list details
	list := &domain.List{ID: "list1", Name: "Test List"}
	d.listService.EXPECT().GetListByID(ctx, req.WorkspaceID, "list1").Return(list, nil)

	// DataFeedFetcher returns feed data
	feedData := map[string]interface{}{
		"products": []interface{}{
			map[string]interface{}{"id": "1", "name": "Product 1"},
			map[string]interface{}{"id": "2", "name": "Product 2"},
		},
		"_success":    true,
		"_fetched_at": "2024-01-15T10:00:00Z",
	}
	d.dataFeedFetcher.EXPECT().FetchGlobal(gomock.Any(), draft.DataFeed.GlobalFeed, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ *domain.GlobalFeedSettings, payload *domain.GlobalFeedRequestPayload) (map[string]interface{}, error) {
			// Verify payload contains expected data
			assert.Equal(t, draft.ID, payload.Broadcast.ID)
			assert.Equal(t, draft.Name, payload.Broadcast.Name)
			assert.Equal(t, "list1", payload.List.ID)
			assert.Equal(t, "Test List", payload.List.Name)
			assert.Equal(t, "w1", payload.Workspace.ID)
			assert.Equal(t, "Test Workspace", payload.Workspace.Name)
			return feedData, nil
		},
	)

	// Update broadcast with feed data
	d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _ *sql.Tx, b *domain.Broadcast) error {
			// Verify feed data was set
			assert.NotNil(t, b.DataFeed.GlobalFeedData)
			assert.NotNil(t, b.DataFeed.GlobalFeedFetchedAt)
			assert.Equal(t, feedData, map[string]interface{}(b.DataFeed.GlobalFeedData))
			return nil
		},
	)

	d.taskService.EXPECT().ScheduleBroadcastTask(gomock.Any(), req.WorkspaceID, req.ID, req.SendNow, gomock.Any()).Return("task-1", nil)
	d.taskService.EXPECT().RunTaskNow(req.WorkspaceID, "task-1").AnyTimes()

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_ScheduleWithGlobalFeed_FetchError(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)

	// workspace with marketing email provider configured
	workspace := &domain.Workspace{
		ID:       "w1",
		Name:     "Test Workspace",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			// broadcast with GlobalFeed enabled
			draft := testBroadcast(req.WorkspaceID, req.ID)
			draft.DataFeed = &domain.DataFeedSettings{
				GlobalFeed: &domain.GlobalFeedSettings{
					Enabled: true,
					URL:     "https://api.example.com/feed",
				},
			}
			d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(draft, nil)

			// List service returns list details
			d.listService.EXPECT().GetListByID(ctx, req.WorkspaceID, "list1").Return(&domain.List{ID: "list1", Name: "Test List"}, nil)

			// DataFeedFetcher returns error
			d.dataFeedFetcher.EXPECT().FetchGlobal(gomock.Any(), draft.DataFeed.GlobalFeed, gomock.Any()).Return(nil, errors.New("connection timeout"))

			return fn(nil)
		},
	)

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to fetch global feed")
	assert.Contains(t, err.Error(), "connection timeout")
}

func TestBroadcastService_ScheduleWithoutGlobalFeed(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)

	// workspace with marketing email provider configured
	workspace := &domain.Workspace{
		ID:       "w1",
		Name:     "Test Workspace",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{domain.NewEmailSender("from@example.com", "From")}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// Transaction flow
	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			return fn(nil)
		},
	)

	// Inside tx: get broadcast WITHOUT GlobalFeed
	draft := testBroadcast(req.WorkspaceID, req.ID)
	// DataFeed is already nil from testBroadcast(), meaning no global feed configured
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(draft, nil)

	// FetchGlobal should NOT be called
	// (no expectation set means it will fail if called)

	d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

	d.taskService.EXPECT().ScheduleBroadcastTask(gomock.Any(), req.WorkspaceID, req.ID, req.SendNow, gomock.Any()).Return("task-1", nil)
	d.taskService.EXPECT().RunTaskNow(req.WorkspaceID, "task-1").AnyTimes()

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_ScheduleWithGlobalFeed_Disabled(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)

	// workspace with marketing email provider configured
	workspace := &domain.Workspace{
		ID:       "w1",
		Name:     "Test Workspace",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{domain.NewEmailSender("from@example.com", "From")}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// Transaction flow
	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			return fn(nil)
		},
	)

	// Inside tx: get broadcast with GlobalFeed disabled
	draft := testBroadcast(req.WorkspaceID, req.ID)
	draft.DataFeed = &domain.DataFeedSettings{
		GlobalFeed: &domain.GlobalFeedSettings{
			Enabled: false, // Disabled
			URL:     "https://api.example.com/feed",
		},
	}
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(draft, nil)

	// FetchGlobal should NOT be called when disabled
	// (no expectation set means it will fail if called)

	d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

	d.taskService.EXPECT().ScheduleBroadcastTask(gomock.Any(), req.WorkspaceID, req.ID, req.SendNow, gomock.Any()).Return("task-1", nil)
	d.taskService.EXPECT().RunTaskNow(req.WorkspaceID, "task-1").AnyTimes()

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_ScheduleWithGlobalFeed_ListNotFound(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", SendNow: true}
	authOK(d.authService, ctx, req.WorkspaceID)

	// workspace with marketing email provider configured
	workspace := &domain.Workspace{
		ID:       "w1",
		Name:     "Test Workspace",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{domain.NewEmailSender("from@example.com", "From")}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// Transaction flow
	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			return fn(nil)
		},
	)

	// Inside tx: get broadcast with GlobalFeed enabled
	draft := testBroadcast(req.WorkspaceID, req.ID)
	draft.DataFeed = &domain.DataFeedSettings{
		GlobalFeed: &domain.GlobalFeedSettings{
			Enabled: true,
			URL:     "https://api.example.com/feed",
		},
	}
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(draft, nil)

	// List service returns error (list not found) - should continue with empty list name
	d.listService.EXPECT().GetListByID(ctx, req.WorkspaceID, "list1").Return(nil, errors.New("list not found"))

	// DataFeedFetcher should still be called but with empty list name
	feedData := map[string]interface{}{"_success": true}
	d.dataFeedFetcher.EXPECT().FetchGlobal(gomock.Any(), draft.DataFeed.GlobalFeed, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ *domain.GlobalFeedSettings, payload *domain.GlobalFeedRequestPayload) (map[string]interface{}, error) {
			// List name should be empty since list fetch failed
			assert.Equal(t, "", payload.List.Name)
			return feedData, nil
		},
	)

	d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

	d.taskService.EXPECT().ScheduleBroadcastTask(gomock.Any(), req.WorkspaceID, req.ID, req.SendNow, gomock.Any()).Return("task-1", nil)
	d.taskService.EXPECT().RunTaskNow(req.WorkspaceID, "task-1").AnyTimes()

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_PauseBroadcast_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.PauseBroadcastRequest{WorkspaceID: "w1", ID: "b1"}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").Return(ctx, nil, nil, errors.New("auth failed"))

	err := d.svc.PauseBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_PauseBroadcast_InvalidStatus(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.PauseBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			// broadcast with invalid status for pausing
			broadcast := testBroadcast(req.WorkspaceID, req.ID)
			broadcast.Status = domain.BroadcastStatusDraft // not sending
			d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(broadcast, nil)
			return fn(nil)
		},
	)

	err := d.svc.PauseBroadcast(ctx, req)
	require.Error(t, err)
	requireInvalidState(t, err, "broadcast", req.ID, "pause", string(domain.BroadcastStatusDraft))
}

func TestBroadcastService_ResumeBroadcast_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ResumeBroadcastRequest{WorkspaceID: "w1", ID: "b1"}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").Return(ctx, nil, nil, errors.New("auth failed"))

	err := d.svc.ResumeBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

// The paused check reads the broadcast with its lock: the status write that follows has no
// condition, so two resumes reading it unlocked would both pass the check. A second resume waits
// for the first to commit and then reads a broadcast that is no longer paused.
func TestBroadcastService_ResumeBroadcast_InvalidStatus(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ResumeBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			// What the first resume left: a broadcast sending again.
			broadcast := testBroadcast(req.WorkspaceID, req.ID)
			broadcast.Status = domain.BroadcastStatusProcessing
			d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(broadcast, nil)
			d.repo.EXPECT().GetBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			return fn(nil)
		},
	)

	err := d.svc.ResumeBroadcast(ctx, req)
	require.Error(t, err)
	requireInvalidState(t, err, "broadcast", req.ID, "resume", string(domain.BroadcastStatusProcessing))
}

func TestBroadcastService_ResumeBroadcast_ToSending_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ResumeBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)
	noTaskStateYet(d)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)

	paused := testBroadcast(req.WorkspaceID, req.ID)
	paused.Status = domain.BroadcastStatusPaused
	// no schedule, should resume to sending
	paused.Schedule.IsScheduled = false

	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(paused, nil)
	d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
	d.emailQueueRepo.EXPECT().ResumeBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).Return(int64(0), nil)
	d.eventBus.EXPECT().PublishWithAck(gomock.Any(), gomock.Any(), gomock.Any()).Do(func(_ context.Context, _ domain.EventPayload, ack domain.EventAckCallback) { ack(nil) })

	err := d.svc.ResumeBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_CancelBroadcast_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CancelBroadcastRequest{WorkspaceID: "w1", ID: "b1"}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").Return(ctx, nil, nil, errors.New("auth failed"))

	err := d.svc.CancelBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_CancelBroadcast_InvalidStatus(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CancelBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			// broadcast with invalid status for cancelling (draft is rejected;
			// processing/processed are now allowed)
			broadcast := testBroadcast(req.WorkspaceID, req.ID)
			broadcast.Status = domain.BroadcastStatusDraft
			d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(broadcast, nil)
			return fn(nil)
		},
	)

	err := d.svc.CancelBroadcast(ctx, req)
	require.Error(t, err)
	requireInvalidState(t, err, "broadcast", req.ID, "cancel", string(domain.BroadcastStatusDraft))
}

// Phase-2 scenarios: pause/resume/cancel work once orchestrator has enqueued
// all recipients (status=Processed) and queue workers are draining.

func TestBroadcastService_PauseBroadcast_FromProcessed_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.PauseBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)

	processed := testBroadcast(req.WorkspaceID, req.ID)
	processed.Status = domain.BroadcastStatusProcessed
	now := time.Now().UTC()
	processed.CompletedAt = &now
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(processed, nil)
	d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
	d.emailQueueRepo.EXPECT().PauseBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).Return(int64(12), nil)
	d.eventBus.EXPECT().PublishWithAck(gomock.Any(), gomock.Any(), gomock.Any()).Do(func(_ context.Context, _ domain.EventPayload, ack domain.EventAckCallback) { ack(nil) })

	err := d.svc.PauseBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_ResumeBroadcast_FromPhase2_RestoresProcessed(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ResumeBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)

	// Paused broadcast that was in Phase 2 (CompletedAt set)
	paused := testBroadcast(req.WorkspaceID, req.ID)
	paused.Status = domain.BroadcastStatusPaused
	completed := time.Now().UTC().Add(-1 * time.Hour)
	paused.CompletedAt = &completed
	nowPtr := time.Now().UTC().Add(-2 * time.Hour)
	paused.StartedAt = &nowPtr

	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(paused, nil)
	// Capture the updated broadcast to assert final status and start_now flag.
	d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _ *sql.Tx, b *domain.Broadcast) error {
			assert.Equal(t, domain.BroadcastStatusProcessed, b.Status, "Phase-2 resume must restore to processed")
			assert.Nil(t, b.PausedAt)
			return nil
		},
	)
	d.emailQueueRepo.EXPECT().ResumeBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).Return(int64(8), nil)
	d.eventBus.EXPECT().PublishWithAck(gomock.Any(), gomock.Any(), gomock.Any()).Do(
		func(_ context.Context, event domain.EventPayload, ack domain.EventAckCallback) {
			// Phase-2 resume must NOT set start_now, otherwise ExecutePendingTasks
			// would immediately pick up the (already completed) task.
			startNow, _ := event.Data["start_now"].(bool)
			assert.False(t, startNow, "Phase-2 resume must not set start_now=true")
			ack(nil)
		},
	)

	err := d.svc.ResumeBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_CancelBroadcast_FromProcessing_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CancelBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)

	processing := testBroadcast(req.WorkspaceID, req.ID)
	processing.Status = domain.BroadcastStatusProcessing
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(processing, nil)
	d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
	d.emailQueueRepo.EXPECT().DeleteBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).Return(int64(42), nil)
	d.eventBus.EXPECT().PublishWithAck(gomock.Any(), gomock.Any(), gomock.Any()).Do(func(_ context.Context, _ domain.EventPayload, ack domain.EventAckCallback) { ack(nil) })

	err := d.svc.CancelBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_CancelBroadcast_FromProcessed_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CancelBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
	)

	processed := testBroadcast(req.WorkspaceID, req.ID)
	processed.Status = domain.BroadcastStatusProcessed
	completedAt := time.Now().UTC().Add(-5 * time.Minute)
	processed.CompletedAt = &completedAt
	d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(processed, nil)
	d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _ *sql.Tx, b *domain.Broadcast) error {
			assert.Equal(t, domain.BroadcastStatusCancelled, b.Status)
			assert.NotNil(t, b.CancelledAt)
			// CompletedAt is preserved for audit; don't null it.
			assert.NotNil(t, b.CompletedAt)
			return nil
		},
	)
	d.emailQueueRepo.EXPECT().DeleteBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).Return(int64(17), nil)
	d.eventBus.EXPECT().PublishWithAck(gomock.Any(), gomock.Any(), gomock.Any()).Do(func(_ context.Context, _ domain.EventPayload, ack domain.EventAckCallback) { ack(nil) })

	err := d.svc.CancelBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_DeleteBroadcast_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: "b1"}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").Return(ctx, nil, nil, errors.New("auth failed"))

	err := d.svc.DeleteBroadcast(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_DeleteBroadcast_ValidationFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.DeleteBroadcastRequest{WorkspaceID: "", ID: "b1"} // empty workspace

	// Mock auth with empty workspace ID
	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "").Return(ctx, nil, nil, errors.New("invalid workspace"))

	err := d.svc.DeleteBroadcast(ctx, req)
	require.Error(t, err)
}

// expectDeleteTx runs the delete's transaction on a tx the test can recognize, so an
// expectation on it proves a call ran inside that transaction.
func expectDeleteTx(d *broadcastSvcDeps, ctx context.Context, workspaceID string) *sql.Tx {
	tx := &sql.Tx{}
	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(tx) },
	)
	return tx
}

// expectRetryTx runs the retry's transaction on a tx the test can recognize.
func expectRetryTx(d *broadcastSvcDeps, workspaceID string) *sql.Tx {
	tx := &sql.Tx{}
	d.repo.EXPECT().WithTransaction(gomock.Any(), workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(tx) },
	)
	return tx
}

func TestBroadcastService_DeleteBroadcast_DeletesUnderTheLockWhenTheQueueIsEmpty(t *testing.T) {
	for _, status := range []domain.BroadcastStatus{
		domain.BroadcastStatusDraft, domain.BroadcastStatusProcessed,
		domain.BroadcastStatusFailed, domain.BroadcastStatusCancelled,
	} {
		t.Run(string(status), func(t *testing.T) {
			d := setupBroadcastSvc(t)
			defer d.ctrl.Finish()

			ctx := context.Background()
			req := &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
			authOK(d.authService, ctx, req.WorkspaceID)
			tx := expectDeleteTx(d, ctx, req.WorkspaceID)

			b := testBroadcast(req.WorkspaceID, req.ID)
			b.Status = status
			// The row is read locked, on the delete's own transaction; the unlocked
			// GetBroadcast would let a cancel or a resume slip between check and delete.
			gomock.InOrder(
				d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, tx, req.WorkspaceID, req.ID).Return(b, nil),
				// Rows given up on send nothing: they do not hold the delete back.
				d.emailQueueRepo.EXPECT().GetSourceCountsTx(ctx, tx, domain.EmailQueueSourceBroadcast, req.ID).
					Return(&domain.EmailQueueSourceCounts{FailedTerminal: 2}, nil),
				// Those rows go with the broadcast, so none stays in the queue without one.
				d.emailQueueRepo.EXPECT().DeleteTerminallyFailedBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, req.ID).
					Return(int64(2), nil),
				d.repo.EXPECT().DeleteBroadcastTx(ctx, tx, req.WorkspaceID, req.ID).Return(nil),
			)

			require.NoError(t, d.svc.DeleteBroadcast(ctx, req))
		})
	}
}

func TestBroadcastService_DeleteBroadcast_RefusesAStatusThatCanStillSend(t *testing.T) {
	for _, status := range []domain.BroadcastStatus{
		domain.BroadcastStatusProcessing, domain.BroadcastStatusPaused, domain.BroadcastStatusTesting,
		domain.BroadcastStatusTestCompleted, domain.BroadcastStatusWinnerSelected,
	} {
		t.Run(string(status), func(t *testing.T) {
			d := setupBroadcastSvc(t)
			defer d.ctrl.Finish()

			ctx := context.Background()
			req := &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
			authOK(d.authService, ctx, req.WorkspaceID)
			tx := expectDeleteTx(d, ctx, req.WorkspaceID)

			b := testBroadcast(req.WorkspaceID, req.ID)
			b.Status = status
			d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, tx, req.WorkspaceID, req.ID).Return(b, nil)
			// No queue read and no delete: the mocks fail on any other call.

			err := d.svc.DeleteBroadcast(ctx, req)
			var stateErr *domain.InvalidStateError
			require.ErrorAs(t, err, &stateErr)
			assert.Equal(t, domain.InvalidStateError{
				Entity: "broadcast", ID: "b1", Action: "delete", Status: string(status),
				Reason: "Cancel it first: cancelling empties its email queue.",
			}, *stateErr)
		})
	}
}

func TestBroadcastService_DeleteBroadcast_RefusesAScheduledBroadcast(t *testing.T) {
	// Its send task would outlive it: unscheduling removes the task first.
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)
	tx := expectDeleteTx(d, ctx, req.WorkspaceID)

	b := testBroadcast(req.WorkspaceID, req.ID)
	b.Status = domain.BroadcastStatusScheduled
	d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, tx, req.WorkspaceID, req.ID).Return(b, nil)
	// No queue read and no delete: the mocks fail on any other call.

	err := d.svc.DeleteBroadcast(ctx, req)
	var stateErr *domain.InvalidStateError
	require.ErrorAs(t, err, &stateErr)
	assert.Equal(t, domain.InvalidStateError{
		Entity: "broadcast", ID: "b1", Action: "delete", Status: "scheduled",
		Reason: "Unschedule it first: unscheduling removes its send task.",
	}, *stateErr)
}

func TestBroadcastService_DeleteBroadcast_RefusesWhileTheQueueHoldsEmails(t *testing.T) {
	cases := []struct {
		name   string
		status domain.BroadcastStatus
		counts domain.EmailQueueSourceCounts
		reason string
	}{
		{"pending", domain.BroadcastStatusProcessed, domain.EmailQueueSourceCounts{Pending: 3, FailedTerminal: 9},
			"Its email queue still holds 3 emails to send: cancel it first, which empties the queue."},
		{"processing", domain.BroadcastStatusCancelled, domain.EmailQueueSourceCounts{Processing: 2},
			"Its email queue still holds 2 emails to send: wait for the queue to empty."},
		{"paused", domain.BroadcastStatusProcessed, domain.EmailQueueSourceCounts{Paused: 4},
			"Its email queue still holds 4 emails to send: cancel it first, which empties the queue."},
		// Cancelling leaves the rows being sent, so it would not empty this queue.
		{"processing only, cancellable", domain.BroadcastStatusProcessed, domain.EmailQueueSourceCounts{Processing: 2, FailedTerminal: 1},
			"Its email queue still holds 2 emails to send: wait for the queue to empty."},
		{"processing and pending, cancellable", domain.BroadcastStatusProcessed, domain.EmailQueueSourceCounts{Processing: 1, Pending: 1},
			"Its email queue still holds 2 emails to send: cancel it first, which empties the queue."},
		{"retrying", domain.BroadcastStatusFailed, domain.EmailQueueSourceCounts{FailedRetrying: 1},
			"Its email queue still holds 1 email to send: wait for the queue to empty."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := setupBroadcastSvc(t)
			defer d.ctrl.Finish()

			ctx := context.Background()
			req := &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
			authOK(d.authService, ctx, req.WorkspaceID)
			tx := expectDeleteTx(d, ctx, req.WorkspaceID)

			b := testBroadcast(req.WorkspaceID, req.ID)
			b.Status = c.status
			counts := c.counts
			d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, tx, req.WorkspaceID, req.ID).Return(b, nil)
			d.emailQueueRepo.EXPECT().GetSourceCountsTx(ctx, tx, domain.EmailQueueSourceBroadcast, req.ID).Return(&counts, nil)
			// No DeleteBroadcastTx: the mock fails on it.

			err := d.svc.DeleteBroadcast(ctx, req)
			var stateErr *domain.InvalidStateError
			require.ErrorAs(t, err, &stateErr)
			assert.Equal(t, domain.InvalidStateError{
				Entity: "broadcast", ID: "b1", Action: "delete", Status: string(c.status), Reason: c.reason,
			}, *stateErr)
		})
	}
}

func TestBroadcastService_DeleteBroadcast_PassesErrorsThrough(t *testing.T) {
	t.Run("reading the broadcast", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		authOK(d.authService, ctx, req.WorkspaceID)
		tx := expectDeleteTx(d, ctx, req.WorkspaceID)
		d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, tx, req.WorkspaceID, req.ID).Return(nil, &domain.ErrBroadcastNotFound{ID: "b1"})

		var notFound *domain.ErrBroadcastNotFound
		require.ErrorAs(t, d.svc.DeleteBroadcast(ctx, req), &notFound)
	})

	t.Run("counting the queue", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		authOK(d.authService, ctx, req.WorkspaceID)
		tx := expectDeleteTx(d, ctx, req.WorkspaceID)
		d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, tx, req.WorkspaceID, req.ID).Return(testBroadcast(req.WorkspaceID, req.ID), nil)
		d.emailQueueRepo.EXPECT().GetSourceCountsTx(ctx, tx, domain.EmailQueueSourceBroadcast, req.ID).Return(nil, errors.New("queue error"))

		assert.ErrorContains(t, d.svc.DeleteBroadcast(ctx, req), "queue error")
	})

	t.Run("deleting", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		authOK(d.authService, ctx, req.WorkspaceID)
		tx := expectDeleteTx(d, ctx, req.WorkspaceID)
		d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, tx, req.WorkspaceID, req.ID).Return(testBroadcast(req.WorkspaceID, req.ID), nil)
		d.emailQueueRepo.EXPECT().GetSourceCountsTx(ctx, tx, domain.EmailQueueSourceBroadcast, req.ID).Return(&domain.EmailQueueSourceCounts{}, nil)
		d.emailQueueRepo.EXPECT().DeleteTerminallyFailedBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, req.ID).Return(int64(0), nil)
		d.repo.EXPECT().DeleteBroadcastTx(ctx, tx, req.WorkspaceID, req.ID).Return(errors.New("db error"))

		assert.ErrorContains(t, d.svc.DeleteBroadcast(ctx, req), "db error")
	})

	t.Run("deleting the abandoned queue rows", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		authOK(d.authService, ctx, req.WorkspaceID)
		tx := expectDeleteTx(d, ctx, req.WorkspaceID)
		d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, tx, req.WorkspaceID, req.ID).Return(testBroadcast(req.WorkspaceID, req.ID), nil)
		d.emailQueueRepo.EXPECT().GetSourceCountsTx(ctx, tx, domain.EmailQueueSourceBroadcast, req.ID).Return(&domain.EmailQueueSourceCounts{FailedTerminal: 1}, nil)
		d.emailQueueRepo.EXPECT().DeleteTerminallyFailedBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, req.ID).Return(int64(0), errors.New("queue delete error"))
		// No DeleteBroadcastTx: the mock fails on it.

		assert.ErrorContains(t, d.svc.DeleteBroadcast(ctx, req), "queue delete error")
	})
}

func TestBroadcastService_SendToIndividual_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").Return(ctx, nil, nil, errors.New("auth failed"))

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_SendToIndividual_ValidationFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "", BroadcastID: "b1", RecipientEmail: "test@example.com"}

	// Mock auth with empty workspace ID
	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "").Return(ctx, nil, nil, errors.New("invalid workspace"))

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
}

func TestBroadcastService_SendToIndividual_WorkspaceNotFound(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(nil, errors.New("workspace not found"))

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "workspace not found")
}

func TestBroadcastService_SendToIndividual_NoEmailProvider(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	workspace := &domain.Workspace{
		ID:           "w1",
		Settings:     domain.WorkspaceSettings{},
		Integrations: domain.Integrations{},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no marketing email provider configured")
}

func TestBroadcastService_SendToIndividual_BroadcastNotFound(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(nil, errors.New("broadcast not found"))

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broadcast not found")
}

func TestBroadcastService_SendToIndividual_NoVariations(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{} // no variations
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broadcast has no variations")
}

func TestBroadcastService_SendToIndividual_VariationNotFound(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{
		WorkspaceID:    "w1",
		BroadcastID:    "b1",
		RecipientEmail: "test@example.com",
		TemplateID:     "nonexistent", // variation that doesn't exist
	}
	authOK(d.authService, ctx, req.WorkspaceID)

	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	requireNotFound(t, err, "broadcast_variation", "nonexistent")
}

func TestBroadcastService_SendToIndividual_TemplateNotFound(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(nil, errors.New("not found")).AnyTimes()

	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(nil, errors.New("template not found"))

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "template not found")
}

func TestBroadcastService_SendToIndividual_NoSender(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{}}}, // no senders
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(nil, errors.New("not found")).AnyTimes()

	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID: "nonexistent", // sender that doesn't exist
			Subject:  "Hello",
		},
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get sender")
}

func TestBroadcastService_SendToIndividual_TemplateCompilationFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	sender := domain.NewEmailSender("from@example.com", "From")
	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt", SecretKey: "sk_test"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(nil, errors.New("not found")).AnyTimes()

	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID: sender.ID,
			Subject:  "Hello",
		},
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).Return(nil, errors.New("compilation failed"))

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "compilation failed")
}

func TestBroadcastService_SendToIndividual_TemplateCompilationNotSuccessful(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	sender := domain.NewEmailSender("from@example.com", "From")
	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt", SecretKey: "sk_test"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(nil, errors.New("not found")).AnyTimes()

	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID: sender.ID,
			Subject:  "Hello",
		},
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	// Template compilation fails
	errMsg := "Template syntax error"
	compiledTemplate := &domain.CompileTemplateResponse{
		Success: false,
		Error:   &mjml.Error{Message: errMsg},
	}
	d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).Return(compiledTemplate, nil)

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "template compilation failed")
	assert.Contains(t, err.Error(), errMsg)
	var renderErr *domain.TemplateRenderError
	assert.True(t, errors.As(err, &renderErr), "a compilation failure is a TemplateRenderError: %v", err)
}

func TestBroadcastService_SendToIndividual_EmailSendFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	sender := domain.NewEmailSender("from@example.com", "From")
	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt", SecretKey: "sk_test"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(nil, errors.New("not found")).AnyTimes()

	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID: sender.ID,
			Subject:  "Hello",
		},
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	compiledHTML := "<html>ok</html>"
	d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).Return(&domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil)

	d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).Return(errors.New("email send failed"))

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "email send failed")
}

func TestBroadcastService_SendToIndividual_MessageHistoryFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	sender := domain.NewEmailSender("from@example.com", "From")
	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt", SecretKey: "sk_test"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(nil, errors.New("not found")).AnyTimes()

	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID: sender.ID,
			Subject:  "Hello",
		},
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	compiledHTML := "<html>ok</html>"
	d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).Return(&domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil)

	d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).Return(nil)

	d.messageHistoryRepo.EXPECT().Create(gomock.Any(), req.WorkspaceID, gomock.Any(), gomock.Any()).Return(errors.New("message history failed"))

	err := d.svc.SendToIndividual(ctx, req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "message history failed")
}

func TestBroadcastService_GetTestResults_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, errors.New("auth failed"))

	_, err := d.svc.GetTestResults(ctx, workspaceID, broadcastID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "auth failed")
}

func TestBroadcastService_GetTestResults_BroadcastNotFound(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(nil, errors.New("broadcast not found"))

	_, err := d.svc.GetTestResults(ctx, workspaceID, broadcastID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broadcast not found")
}

func TestBroadcastService_GetTestResults_InvalidStatus(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	authOK(d.authService, ctx, workspaceID)

	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusDraft // invalid status for test results
	d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(b, nil)

	_, err := d.svc.GetTestResults(ctx, workspaceID, broadcastID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broadcast test results not available for status")
}

func TestBroadcastService_GetTestResults_StatsFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	authOK(d.authService, ctx, workspaceID)

	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusTesting
	b.TestSettings.Enabled = true
	b.TestSettings.Variations = []domain.BroadcastVariation{
		{VariationName: "A", TemplateID: "tplA"},
	}
	d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(b, nil)

	// Stats fetch fails - should continue without that variation
	d.messageHistoryRepo.EXPECT().GetBroadcastVariationStats(ctx, workspaceID, broadcastID, "tplA").Return(nil, errors.New("stats failed"))

	res, err := d.svc.GetTestResults(ctx, workspaceID, broadcastID)
	require.NoError(t, err)
	require.NotNil(t, res)
	// Should have empty results since stats failed
	assert.Empty(t, res.VariationResults)
}

func TestBroadcastService_SelectWinner_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, errors.New("auth failed"))

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "auth failed")
}

func TestBroadcastService_SelectWinner_TransactionFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).Return(errors.New("transaction failed"))

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "transaction failed")
}

func TestBroadcastService_SelectWinner_InvalidStatus(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			b := testBroadcast(workspaceID, broadcastID)
			b.Status = domain.BroadcastStatusDraft // invalid status
			d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
			return fn(nil)
		},
	)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.Error(t, err)
	requireInvalidState(t, err, "broadcast", broadcastID, "select_winner", string(domain.BroadcastStatusDraft))
}

func TestBroadcastService_SelectWinner_InvalidTemplate(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "invalid"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			b := testBroadcast(workspaceID, broadcastID)
			b.Status = domain.BroadcastStatusTestCompleted
			b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
			d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
			return fn(nil)
		},
	)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.Error(t, err)
	requireNotFound(t, err, "broadcast_variation", templateID)
}

func TestBroadcastService_SelectWinner_UpdateFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			b := testBroadcast(workspaceID, broadcastID)
			b.Status = domain.BroadcastStatusTestCompleted
			b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: templateID}}
			d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
			d.repo.EXPECT().UpdateBroadcastTx(ctx, gomock.Any(), gomock.Any()).Return(errors.New("update failed"))
			return fn(nil)
		},
	)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "update failed")
}

func TestBroadcastService_SelectWinner_TaskUpdateFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			b := testBroadcast(workspaceID, broadcastID)
			b.Status = domain.BroadcastStatusTestCompleted
			b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: templateID}}
			d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
			d.repo.EXPECT().UpdateBroadcastTx(ctx, gomock.Any(), gomock.Any()).Return(nil)

			task := &domain.Task{ID: "task1", WorkspaceID: workspaceID, Status: domain.TaskStatusPaused}
			d.taskRepo.EXPECT().GetTaskByBroadcastID(ctx, workspaceID, broadcastID).Return(task, nil)
			d.taskRepo.EXPECT().WakeTask(ctx, workspaceID, task.ID, gomock.Any()).Return(false, errors.New("task update failed"))
			return fn(nil)
		},
	)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "task update failed")
}

func TestBroadcastService_SelectWinner_NoTask(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			b := testBroadcast(workspaceID, broadcastID)
			b.Status = domain.BroadcastStatusTestCompleted
			b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: templateID}}
			d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
			d.repo.EXPECT().UpdateBroadcastTx(ctx, gomock.Any(), gomock.Any()).Return(nil)

			// No task found - should not be an error
			d.taskRepo.EXPECT().GetTaskByBroadcastID(ctx, workspaceID, broadcastID).Return(nil, errors.New("task not found"))
			return fn(nil)
		},
	)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.NoError(t, err)
}

// Context cancellation tests

// Additional edge case tests

func TestBroadcastService_CreateBroadcast_AlwaysCreatesInDraftStatus(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	// Note: Schedule is no longer part of CreateBroadcastRequest
	// Broadcasts must be scheduled via the broadcasts.schedule endpoint
	req := &domain.CreateBroadcastRequest{
		WorkspaceID: "w1",
		Name:        "New Campaign",
		Audience:    domain.AudienceSettings{List: "list1", Segments: []string{"seg1"}},
	}

	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().CreateBroadcast(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, b *domain.Broadcast) error {
			// Verify status is always set to draft on creation
			assert.Equal(t, domain.BroadcastStatusDraft, b.Status)
			// Verify schedule is empty (scheduling must be done separately)
			assert.False(t, b.Schedule.IsScheduled)
			return nil
		},
	)

	b, err := d.svc.CreateBroadcast(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, b)
	assert.Equal(t, domain.BroadcastStatusDraft, b.Status)
}

func TestBroadcastService_SendToIndividual_WithContact(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	sender := domain.NewEmailSender("from@example.com", "From")
	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt", SecretKey: "sk_test"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	// Contact found this time
	firstName := &domain.NullableString{String: "John", IsNull: false}
	lastName := &domain.NullableString{String: "Doe", IsNull: false}
	contact := &domain.Contact{
		Email:     req.RecipientEmail,
		FirstName: firstName,
		LastName:  lastName,
	}
	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(contact, nil).AnyTimes()

	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID:        sender.ID,
			Subject:         "Hello {{contact.first_name}}",
			CompiledPreview: "<p>Hello {{contact.first_name}}</p>",
		},
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	compiledHTML := "<html>Hello John</html>"
	d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).DoAndReturn(
		func(_ context.Context, compileReq domain.CompileTemplateRequest) (*domain.CompileTemplateResponse, error) {
			// Verify contact data is included in template data
			contactData, ok := compileReq.TemplateData["contact"]
			assert.True(t, ok)
			assert.NotNil(t, contactData)
			return &domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil
		},
	)

	d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).Return(nil)

	d.messageHistoryRepo.EXPECT().Create(gomock.Any(), req.WorkspaceID, gomock.Any(), gomock.Any()).Do(
		func(_ context.Context, _ string, _ string, msg *domain.MessageHistory) {
			// Verify list_id is populated from broadcast audience
			assert.NotNil(t, msg.ListID)
			assert.Equal(t, b.Audience.List, *msg.ListID)
		},
	).Return(nil)

	err := d.svc.SendToIndividual(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_SendToIndividual_WithCustomEndpoint(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	sender := domain.NewEmailSender("from@example.com", "From")
	customEndpoint := "https://custom.api.example.com"
	workspace := &domain.Workspace{
		ID: "w1",
		Settings: domain.WorkspaceSettings{
			MarketingEmailProviderID: "mkt",
			SecretKey:                "sk_test",
			CustomEndpointURL:        &customEndpoint,
		},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	// Add UTM parameters to test that branch
	b.UTMParameters = &domain.UTMParameters{
		Source:   "newsletter",
		Medium:   "email",
		Campaign: "holiday_sale",
		Content:  "variation_a",
		Term:     "discount",
	}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(nil, errors.New("not found")).AnyTimes()

	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID: sender.ID,
			Subject:  "Hello",
		},
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	compiledHTML := "<html>ok</html>"
	d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).DoAndReturn(
		func(_ context.Context, compileReq domain.CompileTemplateRequest) (*domain.CompileTemplateResponse, error) {
			// Verify custom endpoint is used in tracking settings
			assert.Equal(t, customEndpoint, compileReq.TrackingSettings.Endpoint)
			// Verify UTM parameters are set
			assert.Equal(t, "newsletter", compileReq.TrackingSettings.UTMSource)
			assert.Equal(t, "email", compileReq.TrackingSettings.UTMMedium)
			assert.Equal(t, "holiday_sale", compileReq.TrackingSettings.UTMCampaign)
			assert.Equal(t, "variation_a", compileReq.TrackingSettings.UTMContent)
			assert.Equal(t, "discount", compileReq.TrackingSettings.UTMTerm)
			return &domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil
		},
	)

	d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).Return(nil)

	d.messageHistoryRepo.EXPECT().Create(gomock.Any(), req.WorkspaceID, gomock.Any(), gomock.Any()).Do(
		func(_ context.Context, _ string, _ string, msg *domain.MessageHistory) {
			// Verify list_id is populated from broadcast audience
			assert.NotNil(t, msg.ListID)
			assert.Equal(t, b.Audience.List, *msg.ListID)
		},
	).Return(nil)

	err := d.svc.SendToIndividual(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_GetTestResults_WithAutoSendWinner(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	authOK(d.authService, ctx, workspaceID)

	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusTesting
	b.TestSettings.Enabled = true
	b.TestSettings.AutoSendWinner = true // auto-send enabled
	b.TestSettings.Variations = []domain.BroadcastVariation{
		{VariationName: "A", TemplateID: "tplA"},
		{VariationName: "B", TemplateID: "tplB"},
	}
	d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(b, nil)

	// stats for A and B
	d.messageHistoryRepo.EXPECT().GetBroadcastVariationStats(ctx, workspaceID, broadcastID, "tplA").Return(&domain.MessageHistoryStatusSum{TotalSent: 100, TotalDelivered: 100, TotalOpensTracked: 100, TotalClicksTracked: 100, TotalOpened: 30, TotalClicked: 5}, nil)
	d.messageHistoryRepo.EXPECT().GetBroadcastVariationStats(ctx, workspaceID, broadcastID, "tplB").Return(&domain.MessageHistoryStatusSum{TotalSent: 100, TotalDelivered: 100, TotalOpensTracked: 100, TotalClicksTracked: 100, TotalOpened: 25, TotalClicked: 10}, nil)

	res, err := d.svc.GetTestResults(ctx, workspaceID, broadcastID)
	require.NoError(t, err)
	require.NotNil(t, res)
	// Should not recommend winner when auto-send is enabled
	assert.Empty(t, res.RecommendedWinner)
	assert.True(t, res.IsAutoSendWinner)
}

func TestBroadcastService_GetTestResults_WithWinnerAlreadySelected(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	authOK(d.authService, ctx, workspaceID)

	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusWinnerSelected
	b.TestSettings.Enabled = true
	b.TestSettings.AutoSendWinner = false
	tplB := "tplB"
	b.WinningTemplate = &tplB // winner already selected
	b.TestSettings.Variations = []domain.BroadcastVariation{
		{VariationName: "A", TemplateID: "tplA"},
		{VariationName: "B", TemplateID: "tplB"},
	}
	d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(b, nil)

	// stats for A and B
	d.messageHistoryRepo.EXPECT().GetBroadcastVariationStats(ctx, workspaceID, broadcastID, "tplA").Return(&domain.MessageHistoryStatusSum{TotalSent: 100, TotalDelivered: 100, TotalOpensTracked: 100, TotalClicksTracked: 100, TotalOpened: 30, TotalClicked: 5}, nil)
	d.messageHistoryRepo.EXPECT().GetBroadcastVariationStats(ctx, workspaceID, broadcastID, "tplB").Return(&domain.MessageHistoryStatusSum{TotalSent: 100, TotalDelivered: 100, TotalOpensTracked: 100, TotalClicksTracked: 100, TotalOpened: 25, TotalClicked: 10}, nil)

	res, err := d.svc.GetTestResults(ctx, workspaceID, broadcastID)
	require.NoError(t, err)
	require.NotNil(t, res)
	// Should not recommend winner when winner already selected
	assert.Empty(t, res.RecommendedWinner)
	assert.Equal(t, "tplB", res.WinningTemplate)
}

func TestBroadcastService_GetTestResults_ZeroSentMessages(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	authOK(d.authService, ctx, workspaceID)

	b := testBroadcast(workspaceID, broadcastID)
	b.Status = domain.BroadcastStatusTesting
	b.TestSettings.Enabled = true
	b.TestSettings.AutoSendWinner = false
	b.TestSettings.Variations = []domain.BroadcastVariation{
		{VariationName: "A", TemplateID: "tplA"},
	}
	d.repo.EXPECT().GetBroadcast(ctx, workspaceID, broadcastID).Return(b, nil)

	// Zero sent messages - should handle division by zero
	d.messageHistoryRepo.EXPECT().GetBroadcastVariationStats(ctx, workspaceID, broadcastID, "tplA").Return(&domain.MessageHistoryStatusSum{TotalSent: 0, TotalDelivered: 0, TotalOpened: 0, TotalClicked: 0}, nil)

	res, err := d.svc.GetTestResults(ctx, workspaceID, broadcastID)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Len(t, res.VariationResults, 1)

	result := res.VariationResults["tplA"]
	assert.Equal(t, 0.0, result.OpenRate)
	assert.Equal(t, 0.0, result.ClickRate)
}

func TestBroadcastService_SelectWinner_DuringTestingPhase(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			b := testBroadcast(workspaceID, broadcastID)
			b.Status = domain.BroadcastStatusTesting // testing phase
			b.TestSettings.Enabled = true
			b.TestSettings.AutoSendWinner = false // manual selection allowed
			b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: templateID}}
			d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
			d.repo.EXPECT().UpdateBroadcastTx(ctx, gomock.Any(), gomock.Any()).Return(nil)

			// No task found - should not be an error
			d.taskRepo.EXPECT().GetTaskByBroadcastID(ctx, workspaceID, broadcastID).Return(nil, errors.New("task not found"))
			return fn(nil)
		},
	)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.NoError(t, err)
}

func TestBroadcastService_SelectWinner_DuringSendingPhase(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	workspaceID := "w1"
	broadcastID := "b1"
	templateID := "tplA"
	authOK(d.authService, ctx, workspaceID)

	d.repo.EXPECT().WithTransaction(ctx, workspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			b := testBroadcast(workspaceID, broadcastID)
			b.Status = domain.BroadcastStatusProcessing // sending phase
			b.TestSettings.Enabled = true
			b.TestSettings.AutoSendWinner = false // manual selection allowed
			b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: templateID}}
			d.repo.EXPECT().GetBroadcastForUpdateTx(ctx, gomock.Any(), workspaceID, broadcastID).Return(b, nil)
			d.repo.EXPECT().UpdateBroadcastTx(ctx, gomock.Any(), gomock.Any()).Return(nil)

			// No task found - should not be an error
			d.taskRepo.EXPECT().GetTaskByBroadcastID(ctx, workspaceID, broadcastID).Return(nil, errors.New("task not found"))
			return fn(nil)
		},
	)

	err := d.svc.SelectWinner(ctx, workspaceID, broadcastID, templateID)
	require.NoError(t, err)
}

// Additional tests to improve coverage on the lower-coverage methods

func TestBroadcastService_CreateBroadcast_IDGeneration(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.CreateBroadcastRequest{
		WorkspaceID: "w1",
		Name:        "Test Campaign",
		Audience:    domain.AudienceSettings{List: "list1", Segments: []string{"seg1"}},
	}

	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().CreateBroadcast(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, b *domain.Broadcast) error {
			// Verify ID was generated
			assert.NotEmpty(t, b.ID)
			assert.Len(t, b.ID, 32) // Should be 32 chars from hex encoding
			return nil
		},
	)

	b, err := d.svc.CreateBroadcast(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, b)
	assert.NotEmpty(t, b.ID)
}

func TestBroadcastService_ScheduleBroadcast_ScheduledTimeInPayload(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ScheduleBroadcastRequest{
		WorkspaceID:   "w1",
		ID:            "b1",
		SendNow:       false,
		ScheduledDate: "2024-12-25",
		ScheduledTime: "10:00",
		Timezone:      "UTC",
	}
	authOK(d.authService, ctx, req.WorkspaceID)

	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			draft := testBroadcast(req.WorkspaceID, req.ID)
			d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(draft, nil)
			d.repo.EXPECT().UpdateBroadcastTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

			// The task is due at the broadcast's scheduled time
			d.taskService.EXPECT().ScheduleBroadcastTask(gomock.Any(), "w1", "b1", false, gomock.Any()).DoAndReturn(
				func(_ context.Context, _, _ string, _ bool, scheduledAt *time.Time) (string, error) {
					require.NotNil(t, scheduledAt)
					assert.True(t, scheduledAt.Equal(time.Date(2024, 12, 25, 10, 0, 0, 0, time.UTC)), "got %v", scheduledAt)
					return "task-1", nil
				})
			return fn(nil)
		},
	)
	// A later schedule runs nothing now.
	d.taskService.EXPECT().RunTaskNow(gomock.Any(), gomock.Any()).Times(0)

	err := d.svc.ScheduleBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_ResumeBroadcast_ScheduleParseError(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.ResumeBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
	authOK(d.authService, ctx, req.WorkspaceID)
	noTaskStateYet(d)

	d.repo.EXPECT().WithTransaction(ctx, req.WorkspaceID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, fn func(*sql.Tx) error) error {
			paused := testBroadcast(req.WorkspaceID, req.ID)
			paused.Status = domain.BroadcastStatusPaused
			paused.Schedule.IsScheduled = true
			// Set invalid schedule data to trigger parse error
			paused.Schedule.ScheduledDate = "invalid-date"
			paused.Schedule.ScheduledTime = "invalid-time"

			d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(paused, nil)
			d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
			d.emailQueueRepo.EXPECT().ResumeBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).Return(int64(0), nil)
			d.eventBus.EXPECT().PublishWithAck(gomock.Any(), gomock.Any(), gomock.Any()).Do(func(_ context.Context, _ domain.EventPayload, ack domain.EventAckCallback) { ack(nil) })

			return fn(nil)
		},
	)

	err := d.svc.ResumeBroadcast(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_SendToIndividual_ContactToMapError(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	sender := domain.NewEmailSender("from@example.com", "From")
	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt", SecretKey: "sk_test"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	// Contact found but with invalid data that causes ToMapOfAny to fail
	contact := &domain.Contact{
		Email: req.RecipientEmail,
		// This will cause ToMapOfAny to fail gracefully and continue without contact data
	}
	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(contact, nil).AnyTimes()

	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID: sender.ID,
			Subject:  "Hello",
		},
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	compiledHTML := "<html>ok</html>"
	d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).DoAndReturn(
		func(_ context.Context, compileReq domain.CompileTemplateRequest) (*domain.CompileTemplateResponse, error) {
			// Verify that even if contact.ToMapOfAny fails, the template compilation continues
			// The contact data might or might not be present depending on the error handling
			return &domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil
		},
	)

	d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).Return(nil)
	d.messageHistoryRepo.EXPECT().Create(gomock.Any(), req.WorkspaceID, gomock.Any(), gomock.Any()).Do(
		func(_ context.Context, _ string, _ string, msg *domain.MessageHistory) {
			// Verify list_id is populated from broadcast audience
			assert.NotNil(t, msg.ListID)
			assert.Equal(t, b.Audience.List, *msg.ListID)
		},
	).Return(nil)

	err := d.svc.SendToIndividual(ctx, req)
	require.NoError(t, err)
}

func TestBroadcastService_SendToIndividual_LanguageResolution(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "test@example.com"}
	authOK(d.authService, ctx, req.WorkspaceID)

	sender := domain.NewEmailSender("from@example.com", "From")
	frSender := domain.NewEmailSender("fr@example.com", "From FR")
	workspace := &domain.Workspace{
		ID: "w1",
		Settings: domain.WorkspaceSettings{
			MarketingEmailProviderID: "mkt",
			SecretKey:                "sk_test",
			DefaultLanguage:          "en",
			Languages:                []string{"en", "fr"},
		},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{
				Kind:    domain.EmailProviderKindSMTP,
				Senders: []domain.EmailSender{sender, frSender},
			}},
		},
	}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	// Contact with French language preference
	contact := &domain.Contact{
		Email:    req.RecipientEmail,
		Language: &domain.NullableString{String: "fr", IsNull: false},
	}
	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).Return(contact, nil).AnyTimes()

	// Template with French translation
	frReplyTo := "reply-fr@example.com"
	template := &domain.Template{
		ID:      "tplA",
		Name:    "Template A",
		Channel: "email",
		Email: &domain.EmailTemplate{
			SenderID:         sender.ID,
			Subject:          "Hello English",
			CompiledPreview:  "<p>preview</p>",
			VisualEditorTree: createMJMLRootBlock(),
			ReplyTo:          "reply-en@example.com",
		},
		Translations: map[string]domain.TemplateTranslation{
			"fr": {
				Email: &domain.EmailTemplate{
					SenderID:         frSender.ID,
					Subject:          "Bonjour French",
					CompiledPreview:  "<p>aperçu</p>",
					VisualEditorTree: createMJMLRootBlock(),
					ReplyTo:          frReplyTo,
				},
			},
		},
	}
	d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

	compiledHTML := "<html>Bonjour</html>"
	d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).Return(&domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil)

	// Verify the email uses the French subject and reply-to
	d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).DoAndReturn(
		func(_ context.Context, emailReq domain.SendEmailProviderRequest, _ bool) error {
			assert.Equal(t, "Bonjour French", emailReq.Subject, "should use French translation subject")
			assert.Equal(t, "reply-fr@example.com", emailReq.EmailOptions.ReplyTo, "should use French translation reply-to")
			assert.Equal(t, "fr@example.com", emailReq.FromAddress, "should use French sender")
			return nil
		},
	)

	d.messageHistoryRepo.EXPECT().Create(gomock.Any(), req.WorkspaceID, gomock.Any(), gomock.Any()).Return(nil)

	err := d.svc.SendToIndividual(ctx, req)
	require.NoError(t, err)
}

func TestValidateSlug(t *testing.T) {
	// Test ValidateSlug - this was at 0% coverage
	t.Run("Success - Valid slugs", func(t *testing.T) {
		validSlugs := []string{
			"hello-world",
			"test123",
			"my-blog-post",
			"a",
			"123",
			"a-b-c-123",
			strings.Repeat("a", 100), // Max length
		}

		for _, slug := range validSlugs {
			err := ValidateSlug(slug)
			assert.NoError(t, err, "slug '%s' should be valid", slug)
		}
	})

	t.Run("Error - Empty slug", func(t *testing.T) {
		err := ValidateSlug("")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "slug cannot be empty")
	})

	t.Run("Error - Too long", func(t *testing.T) {
		longSlug := strings.Repeat("a", 101) // 101 characters
		err := ValidateSlug(longSlug)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "slug too long")
	})

	t.Run("Error - Invalid characters", func(t *testing.T) {
		invalidSlugs := []string{
			"Hello-World",  // Uppercase
			"hello world",  // Space
			"hello_world",  // Underscore
			"hello.world",  // Dot
			"hello@world",  // At sign
			"hello#world",  // Hash
			"hello world!", // Space and exclamation
		}

		for _, slug := range invalidSlugs {
			err := ValidateSlug(slug)
			assert.Error(t, err, "slug '%s' should be invalid", slug)
			assert.Contains(t, err.Error(), "lowercase letters, numbers, and hyphens")
		}
	})
}

func TestBroadcastService_RefreshGlobalFeed_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.RefreshGlobalFeedRequest{WorkspaceID: "w1", BroadcastID: "b1", URL: "https://example.com/feed", Headers: []domain.DataFeedHeader{}}
	authOK(d.authService, ctx, req.WorkspaceID)

	// Broadcast (no feed settings needed - URL comes from request)
	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	// Workspace for payload
	workspace := &domain.Workspace{ID: "w1", Name: "Test Workspace"}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// List for payload
	list := &domain.List{ID: "list1", Name: "Test List"}
	d.listService.EXPECT().GetListByID(ctx, req.WorkspaceID, b.Audience.List).Return(list, nil)

	// Feed fetcher returns data
	feedData := map[string]interface{}{
		"products":    []interface{}{map[string]interface{}{"id": "1", "name": "Product"}},
		"_success":    true,
		"_fetched_at": time.Now().UTC().Format(time.RFC3339),
	}
	d.dataFeedFetcher.EXPECT().FetchGlobal(ctx, gomock.Any(), gomock.Any()).Return(feedData, nil)

	resp, err := d.svc.RefreshGlobalFeed(ctx, req)
	require.NoError(t, err)
	assert.True(t, resp.Success)
	assert.NotNil(t, resp.Data)
	assert.NotNil(t, resp.FetchedAt)
}

func TestBroadcastService_RefreshGlobalFeed_FetchError(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.RefreshGlobalFeedRequest{WorkspaceID: "w1", BroadcastID: "b1", URL: "https://example.com/feed", Headers: []domain.DataFeedHeader{}}
	authOK(d.authService, ctx, req.WorkspaceID)

	// Broadcast (no feed settings needed - URL comes from request)
	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	// Workspace for payload
	workspace := &domain.Workspace{ID: "w1", Name: "Test Workspace"}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// List for payload (not found)
	d.listService.EXPECT().GetListByID(ctx, req.WorkspaceID, b.Audience.List).Return(nil, errors.New("not found"))

	// Feed fetcher returns error
	d.dataFeedFetcher.EXPECT().FetchGlobal(ctx, gomock.Any(), gomock.Any()).Return(nil, errors.New("connection timeout"))

	// Should return response with error, not a hard error
	resp, err := d.svc.RefreshGlobalFeed(ctx, req)
	require.NoError(t, err) // Not a hard error
	assert.NotNil(t, resp)
	assert.False(t, resp.Success)
	assert.Contains(t, resp.Error, "connection timeout")
}

func TestBroadcastService_RefreshGlobalFeed_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.RefreshGlobalFeedRequest{WorkspaceID: "w1", BroadcastID: "b1", URL: "https://example.com/feed", Headers: []domain.DataFeedHeader{}}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, req.WorkspaceID).Return(ctx, nil, nil, errors.New("auth failed"))

	resp, err := d.svc.RefreshGlobalFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_RefreshGlobalFeed_BroadcastNotFound(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.RefreshGlobalFeedRequest{WorkspaceID: "w1", BroadcastID: "nonexistent", URL: "https://example.com/feed", Headers: []domain.DataFeedHeader{}}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(nil, &domain.ErrBroadcastNotFound{ID: req.BroadcastID})

	resp, err := d.svc.RefreshGlobalFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
	assert.IsType(t, &domain.ErrBroadcastNotFound{}, err)
}

func TestBroadcastService_RefreshGlobalFeed_ValidationFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()

	// Test with missing workspace_id
	req := &domain.RefreshGlobalFeedRequest{BroadcastID: "b1", URL: "https://example.com/feed"}
	resp, err := d.svc.RefreshGlobalFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "workspace_id is required")

	// Test with missing broadcast_id
	req = &domain.RefreshGlobalFeedRequest{WorkspaceID: "w1", URL: "https://example.com/feed"}
	resp, err = d.svc.RefreshGlobalFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "broadcast_id is required")

	// Test with missing URL
	req = &domain.RefreshGlobalFeedRequest{WorkspaceID: "w1", BroadcastID: "b1"}
	resp, err = d.svc.RefreshGlobalFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "url is required")
}

func TestBroadcastService_TestRecipientFeed_Success(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.TestRecipientFeedRequest{WorkspaceID: "w1", BroadcastID: "b1", URL: "https://example.com/recipient-feed", Headers: []domain.DataFeedHeader{}}
	authOK(d.authService, ctx, req.WorkspaceID)

	// Broadcast (no feed settings needed - URL comes from request)
	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	// Workspace for payload
	workspace := &domain.Workspace{ID: "w1", Name: "Test Workspace"}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// List for payload
	list := &domain.List{ID: "list1", Name: "Test List"}
	d.listService.EXPECT().GetListByID(ctx, req.WorkspaceID, b.Audience.List).Return(list, nil)

	// Feed fetcher returns data
	feedData := map[string]interface{}{
		"recommendations": []interface{}{map[string]interface{}{"id": "1", "title": "Product"}},
		"_success":        true,
		"_fetched_at":     time.Now().UTC().Format(time.RFC3339),
	}
	d.dataFeedFetcher.EXPECT().FetchRecipient(ctx, gomock.Any(), gomock.Any()).Return(feedData, nil)

	resp, err := d.svc.TestRecipientFeed(ctx, req)
	require.NoError(t, err)
	assert.True(t, resp.Success)
	assert.NotNil(t, resp.Data)
	assert.NotNil(t, resp.FetchedAt)
	assert.Equal(t, "sample@example.com", resp.ContactEmail) // Uses sample contact
}

func TestBroadcastService_TestRecipientFeed_WithSpecificContact(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.TestRecipientFeedRequest{
		WorkspaceID:  "w1",
		BroadcastID:  "b1",
		ContactEmail: "john@example.com",
		URL:          "https://example.com/recipient-feed",
		Headers:      []domain.DataFeedHeader{},
	}
	authAs(d.authService, ctx, req.WorkspaceID, "member", broadcastsWriteContactsRead)

	// Broadcast (no feed settings needed - URL comes from request)
	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	// Contact lookup
	contact := &domain.Contact{
		Email:     "john@example.com",
		FirstName: &domain.NullableString{String: "John", IsNull: false},
		LastName:  &domain.NullableString{String: "Doe", IsNull: false},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.ContactEmail).Return(contact, nil)

	// Workspace for payload
	workspace := &domain.Workspace{ID: "w1", Name: "Test Workspace"}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// List for payload
	list := &domain.List{ID: "list1", Name: "Test List"}
	d.listService.EXPECT().GetListByID(ctx, req.WorkspaceID, b.Audience.List).Return(list, nil)

	// Feed fetcher returns data
	feedData := map[string]interface{}{
		"user_preferences": map[string]interface{}{"theme": "dark"},
	}
	d.dataFeedFetcher.EXPECT().FetchRecipient(ctx, gomock.Any(), gomock.Any()).Return(feedData, nil)

	resp, err := d.svc.TestRecipientFeed(ctx, req)
	require.NoError(t, err)
	assert.True(t, resp.Success)
	assert.NotNil(t, resp.Data)
	assert.Equal(t, "john@example.com", resp.ContactEmail)
}

func TestBroadcastService_TestRecipientFeed_FetchError(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.TestRecipientFeedRequest{WorkspaceID: "w1", BroadcastID: "b1", URL: "https://example.com/recipient-feed", Headers: []domain.DataFeedHeader{}}
	authOK(d.authService, ctx, req.WorkspaceID)

	// Broadcast (no feed settings needed - URL comes from request)
	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	// Workspace for payload
	workspace := &domain.Workspace{ID: "w1", Name: "Test Workspace"}
	d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

	// List for payload
	list := &domain.List{ID: "list1", Name: "Test List"}
	d.listService.EXPECT().GetListByID(ctx, req.WorkspaceID, b.Audience.List).Return(list, nil)

	// Feed fetcher returns error
	d.dataFeedFetcher.EXPECT().FetchRecipient(ctx, gomock.Any(), gomock.Any()).Return(nil, errors.New("connection timeout"))

	// Response should succeed but contain error info
	resp, err := d.svc.TestRecipientFeed(ctx, req)
	require.NoError(t, err) // No hard error
	assert.False(t, resp.Success)
	assert.Contains(t, resp.Error, "connection timeout")
	assert.Equal(t, "sample@example.com", resp.ContactEmail)
}

func TestBroadcastService_TestRecipientFeed_AuthFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.TestRecipientFeedRequest{WorkspaceID: "w1", BroadcastID: "b1", URL: "https://example.com/recipient-feed", Headers: []domain.DataFeedHeader{}}

	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, req.WorkspaceID).Return(ctx, nil, nil, errors.New("auth failed"))

	resp, err := d.svc.TestRecipientFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to authenticate user")
}

func TestBroadcastService_TestRecipientFeed_BroadcastNotFound(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.TestRecipientFeedRequest{WorkspaceID: "w1", BroadcastID: "b1", URL: "https://example.com/recipient-feed", Headers: []domain.DataFeedHeader{}}
	authOK(d.authService, ctx, req.WorkspaceID)

	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(nil, &domain.ErrBroadcastNotFound{ID: req.BroadcastID})

	resp, err := d.svc.TestRecipientFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
}

func TestBroadcastService_TestRecipientFeed_ContactNotFound(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.TestRecipientFeedRequest{
		WorkspaceID:  "w1",
		BroadcastID:  "b1",
		ContactEmail: "notfound@example.com",
		URL:          "https://example.com/recipient-feed",
		Headers:      []domain.DataFeedHeader{},
	}
	authAs(d.authService, ctx, req.WorkspaceID, "member", broadcastsWriteContactsRead)

	// Broadcast (no feed settings needed - URL comes from request)
	b := testBroadcast(req.WorkspaceID, req.BroadcastID)
	d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

	// Contact not found
	d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.ContactEmail).Return(nil, domain.ErrContactNotFound)

	resp, err := d.svc.TestRecipientFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
	assert.IsType(t, &domain.ErrContactNotFoundForFeed{}, err)
}

func TestBroadcastService_TestRecipientFeed_ValidationFailure(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()

	// Test with missing workspace_id
	req := &domain.TestRecipientFeedRequest{BroadcastID: "b1", URL: "https://example.com/feed"}
	resp, err := d.svc.TestRecipientFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "workspace_id is required")

	// Test with missing broadcast_id
	req = &domain.TestRecipientFeedRequest{WorkspaceID: "w1", URL: "https://example.com/feed"}
	resp, err = d.svc.TestRecipientFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "broadcast_id is required")

	// Test with missing URL
	req = &domain.TestRecipientFeedRequest{WorkspaceID: "w1", BroadcastID: "b1"}
	resp, err = d.svc.TestRecipientFeed(ctx, req)
	assert.Nil(t, resp)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "url is required")
}

func TestBroadcastService_RefreshGlobalFeed_PermissionDenied(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.RefreshGlobalFeedRequest{WorkspaceID: "w1", BroadcastID: "b1", URL: "https://example.com/feed", Headers: []domain.DataFeedHeader{}}

	// Read-only member: a member of the workspace without broadcasts:write.
	userWorkspace := &domain.UserWorkspace{
		UserID:      "user1",
		WorkspaceID: req.WorkspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceBroadcasts: {Read: true, Write: false},
		},
	}
	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, req.WorkspaceID).Return(ctx, &domain.User{ID: "user1"}, userWorkspace, nil)

	// No repo/fetcher expectations are set: gomock fails the test if the feed is
	// fetched, proving the SSRF primitive is unreachable without write access.
	resp, err := d.svc.RefreshGlobalFeed(ctx, req)
	assert.Nil(t, resp)
	require.Error(t, err)
	assert.IsType(t, &domain.PermissionError{}, err)
}

func TestBroadcastService_TestRecipientFeed_PermissionDenied(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	req := &domain.TestRecipientFeedRequest{WorkspaceID: "w1", BroadcastID: "b1", URL: "https://example.com/feed", Headers: []domain.DataFeedHeader{}}

	// Read-only member: a member of the workspace without broadcasts:write.
	userWorkspace := &domain.UserWorkspace{
		UserID:      "user1",
		WorkspaceID: req.WorkspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceBroadcasts: {Read: true, Write: false},
		},
	}
	d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, req.WorkspaceID).Return(ctx, &domain.User{ID: "user1"}, userWorkspace, nil)

	// No repo/fetcher expectations are set: gomock fails the test if the feed is
	// fetched, proving the SSRF primitive is unreachable without write access.
	resp, err := d.svc.TestRecipientFeed(ctx, req)
	assert.Nil(t, resp)
	require.Error(t, err)
	assert.IsType(t, &domain.PermissionError{}, err)
}

// TestBroadcastService_PermissionEnforcement verifies that every broadcast
// operation enforces the correct broadcasts permission. Each method is exercised
// by a workspace member who has been granted the OPPOSITE permission (e.g. a write
// operation is tested with a read-only member), so the test fails both if a check
// is missing AND if a method is gated on the wrong permission type (read/write
// swap). No repo/fetcher expectations are set, so gomock also fails if anything
// beyond the permission gate runs.
func TestBroadcastService_PermissionEnforcement(t *testing.T) {
	// role "member" (not "owner") so HasPermission actually consults the grants.
	member := func(read, write bool) *domain.UserWorkspace {
		return &domain.UserWorkspace{
			UserID:      "user1",
			WorkspaceID: "w1",
			Role:        "member",
			Permissions: domain.UserPermissions{
				domain.PermissionResourceBroadcasts: {Read: read, Write: write},
			},
		}
	}

	cases := []struct {
		name string
		perm domain.PermissionType
		call func(d *broadcastSvcDeps, ctx context.Context) error
	}{
		{"UpdateBroadcast", domain.PermissionTypeWrite, func(d *broadcastSvcDeps, ctx context.Context) error {
			_, err := d.svc.UpdateBroadcast(ctx, &domain.UpdateBroadcastRequest{WorkspaceID: "w1", ID: "b1"})
			return err
		}},
		{"ListBroadcasts", domain.PermissionTypeRead, func(d *broadcastSvcDeps, ctx context.Context) error {
			_, err := d.svc.ListBroadcasts(ctx, domain.ListBroadcastsParams{WorkspaceID: "w1"})
			return err
		}},
		{"ScheduleBroadcast", domain.PermissionTypeWrite, func(d *broadcastSvcDeps, ctx context.Context) error {
			return d.svc.ScheduleBroadcast(ctx, &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1"})
		}},
		{"PauseBroadcast", domain.PermissionTypeWrite, func(d *broadcastSvcDeps, ctx context.Context) error {
			return d.svc.PauseBroadcast(ctx, &domain.PauseBroadcastRequest{WorkspaceID: "w1", ID: "b1"})
		}},
		{"ResumeBroadcast", domain.PermissionTypeWrite, func(d *broadcastSvcDeps, ctx context.Context) error {
			return d.svc.ResumeBroadcast(ctx, &domain.ResumeBroadcastRequest{WorkspaceID: "w1", ID: "b1"})
		}},
		{"CancelBroadcast", domain.PermissionTypeWrite, func(d *broadcastSvcDeps, ctx context.Context) error {
			return d.svc.CancelBroadcast(ctx, &domain.CancelBroadcastRequest{WorkspaceID: "w1", ID: "b1"})
		}},
		{"DeleteBroadcast", domain.PermissionTypeWrite, func(d *broadcastSvcDeps, ctx context.Context) error {
			return d.svc.DeleteBroadcast(ctx, &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: "b1"})
		}},
		{"SendToIndividual", domain.PermissionTypeWrite, func(d *broadcastSvcDeps, ctx context.Context) error {
			return d.svc.SendToIndividual(ctx, &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1"})
		}},
		{"GetTestResults", domain.PermissionTypeRead, func(d *broadcastSvcDeps, ctx context.Context) error {
			_, err := d.svc.GetTestResults(ctx, "w1", "b1")
			return err
		}},
		{"SelectWinner", domain.PermissionTypeWrite, func(d *broadcastSvcDeps, ctx context.Context) error {
			return d.svc.SelectWinner(ctx, "w1", "b1", "t1")
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := setupBroadcastSvc(t)
			defer d.ctrl.Finish()

			// Grant only the OPPOSITE permission so the test proves the exact
			// permission type is required (catches a read/write swap).
			grant := member(true, false) // has read, lacks write
			if tc.perm == domain.PermissionTypeRead {
				grant = member(false, true) // has write, lacks read
			}

			ctx := context.Background()
			d.authService.EXPECT().
				AuthenticateUserForWorkspace(ctx, "w1").
				Return(ctx, &domain.User{ID: "user1"}, grant, nil)

			err := tc.call(d, ctx)
			require.Error(t, err)
			assert.IsType(t, &domain.PermissionError{}, err)
		})
	}
}

// retryWorkspace is a workspace whose marketing provider is configured, which the
// retry path requires for the same reason the send path does: requeueing into a
// workspace with no provider would only reproduce the failure.
func retryWorkspace(id string) *domain.Workspace {
	return &domain.Workspace{
		ID: id,
		Settings: domain.WorkspaceSettings{
			MarketingEmailProviderID: "integration-1",
		},
		Integrations: []domain.Integration{{
			ID:   "integration-1",
			Type: domain.IntegrationTypeEmail,
			EmailProvider: domain.EmailProvider{
				Kind:               domain.EmailProviderKindSMTP,
				RateLimitPerMinute: 60,
				Senders:            []domain.EmailSender{domain.NewEmailSender("a@b.com", "A")},
			},
		}},
	}
}

// TestBroadcastService_RetryFailedRecipients covers the action that exists because a
// campaign used to lose recipients silently: entries that spent their attempts were
// deleted, so nobody could see who had missed the email, let alone send it to them.
func TestBroadcastService_RetryFailedRecipients(t *testing.T) {
	processedBroadcast := func(wsID, id string) *domain.Broadcast {
		b := testBroadcast(wsID, id)
		b.Status = domain.BroadcastStatusProcessed
		return b
	}

	t.Run("requeues the recipients that were given up on", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.RetryFailedBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		authOK(d.authService, ctx, req.WorkspaceID)

		expectRetryTx(d, req.WorkspaceID)
		d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(processedBroadcast("w1", "b1"), nil)
		d.emailQueueRepo.EXPECT().GetSourceCountsTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).
			Return(&domain.EmailQueueSourceCounts{FailedTerminal: 23}, nil)
		d.workspaceRepo.EXPECT().GetByID(gomock.Any(), req.WorkspaceID).Return(retryWorkspace("w1"), nil)
		d.emailQueueRepo.EXPECT().ResetTerminallyFailedBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID, "integration-1").
			Return(int64(23), nil)

		requeued, err := d.svc.RetryFailedRecipients(ctx, req)
		require.NoError(t, err)
		assert.Equal(t, int64(23), requeued)
	})

	t.Run("checks and requeues under the broadcast's row lock", func(t *testing.T) {
		// A delete takes the same lock, so it cannot commit between the checks and the
		// reset and leave requeued emails for a broadcast that no longer exists.
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.RetryFailedBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		authOK(d.authService, ctx, req.WorkspaceID)
		tx := expectRetryTx(d, req.WorkspaceID)

		gomock.InOrder(
			d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), tx, req.WorkspaceID, req.ID).Return(processedBroadcast("w1", "b1"), nil),
			d.emailQueueRepo.EXPECT().GetSourceCountsTx(gomock.Any(), tx, domain.EmailQueueSourceBroadcast, req.ID).
				Return(&domain.EmailQueueSourceCounts{FailedTerminal: 4}, nil),
			d.emailQueueRepo.EXPECT().ResetTerminallyFailedBySourceTx(gomock.Any(), tx, domain.EmailQueueSourceBroadcast, req.ID, "integration-1").
				Return(int64(4), nil),
		)
		d.workspaceRepo.EXPECT().GetByID(gomock.Any(), req.WorkspaceID).Return(retryWorkspace("w1"), nil)

		requeued, err := d.svc.RetryFailedRecipients(ctx, req)
		require.NoError(t, err)
		assert.Equal(t, int64(4), requeued)
	})

	t.Run("refuses while the queue is still working", func(t *testing.T) {
		// Requeueing mid-flight would reset attempt counters underneath the worker
		// and could mail recipients it is about to reach anyway.
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.RetryFailedBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		authOK(d.authService, ctx, req.WorkspaceID)

		expectRetryTx(d, req.WorkspaceID)
		d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(processedBroadcast("w1", "b1"), nil)
		d.emailQueueRepo.EXPECT().GetSourceCountsTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).
			Return(&domain.EmailQueueSourceCounts{Pending: 4, FailedTerminal: 23}, nil)

		_, err := d.svc.RetryFailedRecipients(ctx, req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "still sending")
	})

	t.Run("nothing to retry is not an error", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.RetryFailedBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		authOK(d.authService, ctx, req.WorkspaceID)

		expectRetryTx(d, req.WorkspaceID)
		d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(processedBroadcast("w1", "b1"), nil)
		d.emailQueueRepo.EXPECT().GetSourceCountsTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).
			Return(&domain.EmailQueueSourceCounts{}, nil)

		requeued, err := d.svc.RetryFailedRecipients(ctx, req)
		require.NoError(t, err)
		assert.Equal(t, int64(0), requeued)
	})

	t.Run("a paused broadcast is resumed, not retried", func(t *testing.T) {
		// Resetting entries underneath a pause would start sending again while the
		// operator believes the campaign is stopped.
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.RetryFailedBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		authOK(d.authService, ctx, req.WorkspaceID)

		paused := testBroadcast("w1", "b1")
		paused.Status = domain.BroadcastStatusPaused
		expectRetryTx(d, req.WorkspaceID)
		d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(paused, nil)

		_, err := d.svc.RetryFailedRecipients(ctx, req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "paused")
	})

	t.Run("refuses when the workspace has no marketing provider", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.RetryFailedBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		authOK(d.authService, ctx, req.WorkspaceID)

		expectRetryTx(d, req.WorkspaceID)
		d.repo.EXPECT().GetBroadcastForUpdateTx(gomock.Any(), gomock.Any(), req.WorkspaceID, req.ID).Return(processedBroadcast("w1", "b1"), nil)
		d.emailQueueRepo.EXPECT().GetSourceCountsTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, req.ID).
			Return(&domain.EmailQueueSourceCounts{FailedTerminal: 5}, nil)
		d.workspaceRepo.EXPECT().GetByID(gomock.Any(), req.WorkspaceID).Return(&domain.Workspace{ID: "w1"}, nil)

		_, err := d.svc.RetryFailedRecipients(ctx, req)
		require.Error(t, err)
	})

	t.Run("refuses without write permission", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		req := &domain.RetryFailedBroadcastRequest{WorkspaceID: "w1", ID: "b1"}
		readOnly := &domain.UserWorkspace{
			UserID: "user1", WorkspaceID: "w1", Role: "member",
			Permissions: domain.UserPermissions{
				domain.PermissionResourceBroadcasts: {Read: true, Write: false},
			},
		}
		d.authService.EXPECT().AuthenticateUserForWorkspace(ctx, "w1").
			Return(ctx, &domain.User{ID: "user1"}, readOnly, nil)

		_, err := d.svc.RetryFailedRecipients(ctx, req)
		require.Error(t, err)
		assert.IsType(t, &domain.PermissionError{}, err)
	})
}

// TestBroadcastService_PauseForCircuitBreaker covers what happens when a provider
// starts refusing everything. Before this the breaker only rescheduled entries and told
// nobody, so a campaign kept spending its retries a few a minute until its recipients
// were gone.
func TestBroadcastService_PauseForCircuitBreaker(t *testing.T) {
	t.Run("pauses the campaign, stops its queue and raises the alert", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		ctx := context.Background()
		sending := testBroadcast("w1", "b1")
		sending.Status = domain.BroadcastStatusProcessing

		d.emailQueueRepo.EXPECT().
			ListActiveSourcesByIntegration(gomock.Any(), "w1", domain.EmailQueueSourceBroadcast, "intg-1").
			Return([]string{"b1"}, nil)
		d.repo.EXPECT().GetBroadcast(gomock.Any(), "w1", "b1").Return(sending, nil)
		d.repo.EXPECT().WithTransaction(gomock.Any(), "w1", gomock.Any()).DoAndReturn(
			func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
		)
		d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ *sql.Tx, b *domain.Broadcast) error {
				assert.Equal(t, domain.BroadcastStatusPaused, b.Status)
				require.NotNil(t, b.PauseReason)
				assert.Contains(t, *b.PauseReason, "Circuit breaker triggered")
				assert.Contains(t, *b.PauseReason, "quota exceeded")
				return nil
			})
		// The queue has to stop too, or the worker keeps spending attempts the pause
		// exists to protect.
		d.emailQueueRepo.EXPECT().
			PauseBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, "b1").
			Return(int64(23), nil)

		var published []domain.EventType
		d.eventBus.EXPECT().Publish(gomock.Any(), gomock.Any()).Times(2).
			Do(func(_ context.Context, p domain.EventPayload) { published = append(published, p.Type) })

		err := d.svc.PauseForCircuitBreaker(ctx, "w1", "intg-1", "message rejected with code 452: quota exceeded")
		require.NoError(t, err)
		assert.Contains(t, published, domain.EventBroadcastCircuitBreaker)
		assert.Contains(t, published, domain.EventBroadcastPaused)
	})

	t.Run("leaves a broadcast that is already paused alone", func(t *testing.T) {
		// The breaker does not latch: it re-opens once per cooldown for as long as the
		// outage lasts, so this runs repeatedly and must not rewrite the pause reason
		// or re-alert the owners each minute.
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		alreadyPaused := testBroadcast("w1", "b1")
		alreadyPaused.Status = domain.BroadcastStatusPaused

		d.emailQueueRepo.EXPECT().
			ListActiveSourcesByIntegration(gomock.Any(), "w1", domain.EmailQueueSourceBroadcast, "intg-1").
			Return([]string{"b1"}, nil)
		d.repo.EXPECT().GetBroadcast(gomock.Any(), "w1", "b1").Return(alreadyPaused, nil)

		err := d.svc.PauseForCircuitBreaker(context.Background(), "w1", "intg-1", "still down")
		require.NoError(t, err)
	})

	t.Run("nothing riding on the integration is not an error", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		d.emailQueueRepo.EXPECT().
			ListActiveSourcesByIntegration(gomock.Any(), "w1", domain.EmailQueueSourceBroadcast, "intg-1").
			Return(nil, nil)

		err := d.svc.PauseForCircuitBreaker(context.Background(), "w1", "intg-1", "down")
		require.NoError(t, err)
	})

	t.Run("one broadcast that cannot be paused does not stop the others", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()

		sending := testBroadcast("w1", "b2")
		sending.Status = domain.BroadcastStatusProcessed

		d.emailQueueRepo.EXPECT().
			ListActiveSourcesByIntegration(gomock.Any(), "w1", domain.EmailQueueSourceBroadcast, "intg-1").
			Return([]string{"b1", "b2"}, nil)
		d.repo.EXPECT().GetBroadcast(gomock.Any(), "w1", "b1").Return(nil, errors.New("gone"))
		d.repo.EXPECT().GetBroadcast(gomock.Any(), "w1", "b2").Return(sending, nil)
		d.repo.EXPECT().WithTransaction(gomock.Any(), "w1", gomock.Any()).DoAndReturn(
			func(_ context.Context, _ string, fn func(*sql.Tx) error) error { return fn(nil) },
		)
		d.repo.EXPECT().UpdateBroadcastStatusTx(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
		d.emailQueueRepo.EXPECT().PauseBySourceTx(gomock.Any(), gomock.Any(), domain.EmailQueueSourceBroadcast, "b2").Return(int64(1), nil)
		d.eventBus.EXPECT().Publish(gomock.Any(), gomock.Any()).Times(2)

		err := d.svc.PauseForCircuitBreaker(context.Background(), "w1", "intg-1", "down")
		require.NoError(t, err)
	})
}

// A test send shows what recipients get (issue #484): a broadcast that keeps the list's
// unsubscribed contacts hands the provider no List-Unsubscribe URL, one that excludes them
// does.
func TestBroadcastService_SendToIndividual_ListUnsubscribeHeader(t *testing.T) {
	for _, tc := range []struct {
		name                string
		excludeUnsubscribed bool
		wantURL             bool
	}{
		{"excludes unsubscribed contacts: URL sent", true, true},
		{"includes unsubscribed contacts: no URL", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setupBroadcastSvc(t)
			defer d.ctrl.Finish()

			ctx := context.Background()
			req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "to@example.com"}
			authOK(d.authService, ctx, req.WorkspaceID)

			sender := domain.NewEmailSender("from@example.com", "From")
			workspace := &domain.Workspace{
				ID:       "w1",
				Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt", SecretKey: "sk_test"},
				Integrations: domain.Integrations{
					{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
				},
			}
			d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)

			b := testBroadcast(req.WorkspaceID, req.BroadcastID)
			b.Audience.ExcludeUnsubscribed = tc.excludeUnsubscribed
			d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)

			// The one-click URL is only built for a known contact.
			d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).
				Return(&domain.Contact{Email: req.RecipientEmail}, nil)

			template := &domain.Template{
				ID:      "tplA",
				Name:    "Template A",
				Channel: "email",
				Email: &domain.EmailTemplate{
					SenderID:         sender.ID,
					Subject:          "Hello",
					VisualEditorTree: createMJMLRootBlock(),
				},
				Category: string(domain.TemplateCategoryMarketing),
			}
			d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(template, nil)

			compiledHTML := "<html>ok</html>"
			d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).
				Return(&domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil)

			var sent domain.SendEmailProviderRequest
			d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).
				DoAndReturn(func(_ context.Context, request domain.SendEmailProviderRequest, _ bool) error {
					sent = request
					return nil
				})
			d.messageHistoryRepo.EXPECT().Create(gomock.Any(), req.WorkspaceID, gomock.Any(), gomock.Any()).Return(nil)

			require.NoError(t, d.svc.SendToIndividual(ctx, req))
			if tc.wantURL {
				assert.Contains(t, sent.EmailOptions.ListUnsubscribeURL, "/unsubscribe-oneclick?")
			} else {
				assert.Empty(t, sent.EmailOptions.ListUnsubscribeURL)
			}
		})
	}
}

// Without Templates read every template lookup is refused: the broadcasts come back without
// their templates, without the refused calls and their error logs. The strict mock fails the
// test on any GetTemplateByID call.
func TestBroadcastService_ListBroadcasts_WithTemplates_WithoutTemplatesRead(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	params := domain.ListBroadcastsParams{WorkspaceID: "w1", WithTemplates: true}
	authAs(d.authService, ctx, params.WorkspaceID, "member", domain.UserPermissions{
		domain.PermissionResourceBroadcasts: {Read: true, Write: true},
	})

	b := testBroadcast(params.WorkspaceID, "b1")
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().ListBroadcasts(ctx, gomock.Any()).Return(
		&domain.BroadcastListResponse{Broadcasts: []*domain.Broadcast{b}, TotalCount: 1}, nil)

	out, err := d.svc.ListBroadcasts(ctx, params)
	require.NoError(t, err)
	require.Len(t, out.Broadcasts, 1)
	v := out.Broadcasts[0].TestSettings.Variations[0]
	assert.Equal(t, "tplA", v.TemplateID)
	assert.Nil(t, v.Template)
}

// An owner holds every permission without listing them.
func TestBroadcastService_ListBroadcasts_WithTemplates_Owner(t *testing.T) {
	d := setupBroadcastSvc(t)
	defer d.ctrl.Finish()

	ctx := context.Background()
	params := domain.ListBroadcastsParams{WorkspaceID: "w1", WithTemplates: true}
	authAs(d.authService, ctx, params.WorkspaceID, "owner", nil)

	b := testBroadcast(params.WorkspaceID, "b1")
	b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
	d.repo.EXPECT().ListBroadcasts(ctx, gomock.Any()).Return(
		&domain.BroadcastListResponse{Broadcasts: []*domain.Broadcast{b}, TotalCount: 1}, nil)
	d.templateSvc.EXPECT().GetTemplateByID(ctx, params.WorkspaceID, "tplA", int64(0)).Return(&domain.Template{ID: "tplA"}, nil)

	out, err := d.svc.ListBroadcasts(ctx, params)
	require.NoError(t, err)
	require.NotNil(t, out.Broadcasts[0].TestSettings.Variations[0].Template)
}

// A send to one recipient designated by its contact id goes to the address the contact
// holds now, and its history names the contact.
func TestBroadcastService_SendToIndividual_ByContactID(t *testing.T) {
	const contactID = "0190d5a4-1c2b-4000-8000-0000000000a1"
	sender := domain.NewEmailSender("from@example.com", "From")
	workspace := &domain.Workspace{
		ID:       "w1",
		Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt", SecretKey: "sk_test"},
		Integrations: domain.Integrations{
			{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
		},
	}
	holder := &domain.Contact{ID: contactID, Email: "holder@example.com"}

	// upToContact sets what the send reads before it reads the contact.
	upToContact := func(d *broadcastSvcDeps, ctx context.Context, req *domain.SendToIndividualRequest) *domain.Broadcast {
		authOK(d.authService, ctx, req.WorkspaceID)
		d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(workspace, nil)
		b := testBroadcast(req.WorkspaceID, req.BroadcastID)
		b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
		d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)
		return b
	}

	for _, given := range []string{"", "holder@example.com", " Holder@Example.com"} {
		t.Run("sent to the address the contact holds, given "+strconv.Quote(given), func(t *testing.T) {
			d := setupBroadcastSvc(t)
			defer d.ctrl.Finish()
			ctx := context.Background()
			req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", ContactID: contactID, RecipientEmail: given}
			upToContact(d, ctx, req)
			d.contactRepo.EXPECT().GetContactByID(ctx, "w1", contactID).Return(holder, nil)

			template := &domain.Template{
				ID: "tplA", Name: "Template A", Channel: "email",
				Email:    &domain.EmailTemplate{SenderID: sender.ID, Subject: "Hello", CompiledPreview: "<p>preview</p>", VisualEditorTree: createMJMLRootBlock()},
				Category: string(domain.TemplateCategoryMarketing),
			}
			d.templateSvc.EXPECT().GetTemplateByID(ctx, "w1", "tplA", int64(0)).Return(template, nil)
			compiledHTML := "<html>ok</html>"
			d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).Return(&domain.CompileTemplateResponse{Success: true, HTML: &compiledHTML}, nil)
			d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).DoAndReturn(
				func(_ context.Context, sent domain.SendEmailProviderRequest, _ bool) error {
					assert.Equal(t, "holder@example.com", sent.To)
					return nil
				})
			d.messageHistoryRepo.EXPECT().Create(gomock.Any(), "w1", gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ context.Context, _ string, _ string, msg *domain.MessageHistory) error {
					assert.Equal(t, "holder@example.com", msg.ContactEmail)
					require.NotNil(t, msg.ContactID)
					assert.Equal(t, contactID, *msg.ContactID)
					return nil
				})

			require.NoError(t, d.svc.SendToIndividual(ctx, req))
		})
	}

	t.Run("an id nobody has sends nothing", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()
		ctx := context.Background()
		req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", ContactID: contactID}
		upToContact(d, ctx, req)
		d.contactRepo.EXPECT().GetContactByID(ctx, "w1", contactID).Return(nil, domain.ErrContactNotFound)

		err := d.svc.SendToIndividual(ctx, req)
		require.ErrorIs(t, err, domain.ErrContactNotFound)
	})

	t.Run("an id and the address of another contact send nothing", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()
		ctx := context.Background()
		req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", ContactID: contactID, RecipientEmail: "other@example.com"}
		upToContact(d, ctx, req)
		d.contactRepo.EXPECT().GetContactByID(ctx, "w1", contactID).Return(holder, nil)

		err := d.svc.SendToIndividual(ctx, req)
		var conflict *domain.ErrContactIdentityConflict
		require.ErrorAs(t, err, &conflict)
	})
}

// The feed test of a contact designated by its id reads that contact, and the payload
// sent to the feed names it.
func TestBroadcastService_TestRecipientFeed_ByContactID(t *testing.T) {
	const contactID = "0190d5a4-1c2b-4000-8000-0000000000a1"
	holder := &domain.Contact{ID: contactID, Email: "holder@example.com"}
	request := func(email string) *domain.TestRecipientFeedRequest {
		return &domain.TestRecipientFeedRequest{WorkspaceID: "w1", BroadcastID: "b1", ContactID: contactID, ContactEmail: email, URL: "https://example.com/recipient-feed", Headers: []domain.DataFeedHeader{}}
	}

	t.Run("the feed receives the contact with its id", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()
		ctx := context.Background()
		req := request("")
		authAs(d.authService, ctx, req.WorkspaceID, "member", broadcastsWriteContactsRead)
		b := testBroadcast(req.WorkspaceID, req.BroadcastID)
		d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)
		d.contactRepo.EXPECT().GetContactByID(ctx, "w1", contactID).Return(holder, nil)
		d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(&domain.Workspace{ID: "w1"}, nil)
		d.listService.EXPECT().GetListByID(ctx, req.WorkspaceID, b.Audience.List).Return(&domain.List{ID: "list1", Name: "Test List"}, nil)
		d.dataFeedFetcher.EXPECT().FetchRecipient(ctx, gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, _ *domain.RecipientFeedSettings, payload *domain.RecipientFeedRequestPayload) (map[string]interface{}, error) {
				assert.Equal(t, contactID, payload.Contact.ID)
				assert.Equal(t, "holder@example.com", payload.Contact.Email)
				return map[string]interface{}{}, nil
			})

		resp, err := d.svc.TestRecipientFeed(ctx, req)
		require.NoError(t, err)
		assert.Equal(t, "holder@example.com", resp.ContactEmail)
	})

	t.Run("an id nobody has is a contact not found", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()
		ctx := context.Background()
		req := request("")
		authAs(d.authService, ctx, req.WorkspaceID, "member", broadcastsWriteContactsRead)
		d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(testBroadcast(req.WorkspaceID, req.BroadcastID), nil)
		d.contactRepo.EXPECT().GetContactByID(ctx, "w1", contactID).Return(nil, domain.ErrContactNotFound)

		_, err := d.svc.TestRecipientFeed(ctx, req)
		require.ErrorIs(t, err, domain.ErrContactNotFound)
	})

	t.Run("an id and the address of another contact are a conflict", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()
		ctx := context.Background()
		req := request("other@example.com")
		authAs(d.authService, ctx, req.WorkspaceID, "member", broadcastsWriteContactsRead)
		d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(testBroadcast(req.WorkspaceID, req.BroadcastID), nil)
		d.contactRepo.EXPECT().GetContactByID(ctx, "w1", contactID).Return(holder, nil)

		_, err := d.svc.TestRecipientFeed(ctx, req)
		var conflict *domain.ErrContactIdentityConflict
		require.ErrorAs(t, err, &conflict)
	})
}
