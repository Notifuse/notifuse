package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/smtp_bridge"
)

// recordsSends makes a direct sender that records what it is given and answers with err.
func recordsSends(ctrl *gomock.Controller, err error) (*mocks.MockDirectSender, *[]domain.DirectSend) {
	var sent []domain.DirectSend
	sender := mocks.NewMockDirectSender(ctrl)
	sender.EXPECT().Send(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, send domain.DirectSend) (domain.DirectSendResult, error) {
		sent = append(sent, send)
		return domain.DirectSendResult{MessageID: "msg-1"}, err
	}).AnyTimes()
	return sender, &sent
}

func TestNotificationGivesTheEngineWhatTheCallerAsked(t *testing.T) {
	key := "order-1"
	params := domain.TransactionalNotificationSendParams{
		ID: "welcome", ExternalID: &key, Contact: &domain.Contact{Email: "ann@example.com"}, Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail},
		Data: domain.MapOfAny{"a": 1}, Metadata: domain.MapOfAny{"b": 2}, EmailOptions: domain.EmailOptions{ReplyTo: "reply@example.com"},
	}
	want := domain.DirectSend{
		WorkspaceID: "ws", Source: domain.SendSourceTransactional, ExternalID: &key, Contact: params.Contact, NotificationID: "welcome",
		Channels: params.Channels, Data: params.Data, Metadata: params.Metadata, EmailOptions: params.EmailOptions,
	}
	for _, canWrite := range []bool{true, false} {
		t.Run(fmt.Sprintf("contacts:write %v", canWrite), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			// The other collaborators are strict mocks: the notification, the contact and the
			// message history are left to the engine.
			service, m := newSendOnlyTestService(t, ctrl)
			m.authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").Return(context.Background(), &domain.User{ID: "key"},
				&domain.UserWorkspace{Role: "member", Permissions: domain.UserPermissions{
					domain.PermissionResourceTransactional: {Write: true}, domain.PermissionResourceContacts: {Write: canWrite},
				}}, nil)
			sender, sent := recordsSends(ctrl, nil)
			service.SetDirectSender(sender)

			id, err := service.SendNotification(context.Background(), "ws", params)
			require.NoError(t, err)
			assert.Equal(t, "msg-1", id)
			want.CanWriteContacts = canWrite
			assert.Equal(t, []domain.DirectSend{want}, *sent)
		})
	}
}

func TestNotificationReturnsWhatTheEngineAnswers(t *testing.T) {
	system := context.WithValue(context.Background(), domain.SystemCallKey, true)
	params := domain.TransactionalNotificationSendParams{ID: "welcome", Contact: &domain.Contact{Email: "ann@example.com"}}

	t.Run("a known key", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		service, _ := newSendOnlyTestService(t, ctrl)
		sender := mocks.NewMockDirectSender(ctrl)
		sender.EXPECT().Send(gomock.Any(), gomock.Any()).Return(domain.DirectSendResult{MessageID: "first", AlreadyKnown: true}, nil)
		service.SetDirectSender(sender)
		result, err := service.SendNotificationWithResult(system, "ws", params)
		require.NoError(t, err)
		assert.Equal(t, domain.TransactionalSendResult{MessageID: "first", Deduplicated: true}, result)
	})
	t.Run("an earlier email that may have arrived", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		service, _ := newSendOnlyTestService(t, ctrl)
		sender := mocks.NewMockDirectSender(ctrl)
		sender.EXPECT().Send(gomock.Any(), gomock.Any()).Return(domain.DirectSendResult{MessageID: "second", PossibleDuplicate: true}, nil)
		service.SetDirectSender(sender)
		result, err := service.SendNotificationWithResult(system, "ws", params)
		require.NoError(t, err)
		assert.Equal(t, domain.TransactionalSendResult{MessageID: "second", PossibleDuplicate: true}, result)
	})
	t.Run("an error keeps its type", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		service, _ := newSendOnlyTestService(t, ctrl)
		sender, _ := recordsSends(ctrl, domain.ErrSendingDemo)
		service.SetDirectSender(sender)
		result, err := service.SendNotificationWithResult(system, "ws", params)
		require.ErrorIs(t, err, domain.ErrSendingDemo)
		assert.Empty(t, result)
	})
}

func TestNotificationRightsAreCheckedBeforeTheEngine(t *testing.T) {
	contact := &domain.Contact{Email: "ann@example.com"}
	for name, tt := range map[string]struct {
		permissions domain.UserPermissions
		options     domain.EmailOptions
	}{
		"no right to send": {permissions: domain.UserPermissions{domain.PermissionResourceContacts: {Read: true, Write: true}}},
		"a copy without the right to read contacts": {
			permissions: domain.UserPermissions{domain.PermissionResourceTransactional: {Write: true}}, options: domain.EmailOptions{BCC: []string{"x@example.com"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			service, m := newSendOnlyTestService(t, ctrl)
			m.authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").
				Return(context.Background(), &domain.User{ID: "key"}, &domain.UserWorkspace{Role: "member", Permissions: tt.permissions}, nil)
			service.SetDirectSender(mocks.NewMockDirectSender(ctrl))
			_, err := service.SendNotification(context.Background(), "ws",
				domain.TransactionalNotificationSendParams{ID: "welcome", Contact: contact, EmailOptions: tt.options})
			var refused *domain.PermissionError
			require.ErrorAs(t, err, &refused)
		})
	}
}

func TestSourceOfANotificationIsNotReadFromARequest(t *testing.T) {
	var params domain.TransactionalNotificationSendParams
	require.NoError(t, json.Unmarshal([]byte(`{"id":"welcome","source":"auth_hook","Source":"auth_hook"}`), &params))
	assert.Empty(t, params.Source)
}

func TestAddressChangeSendsTheSecondEmailWhenTheFirstFails(t *testing.T) {
	ctrl := gomock.NewController(t)
	notifications := mocks.NewMockTransactionalNotificationRepository(ctrl)
	transactional := mocks.NewMockTransactionalNotificationService(ctrl)
	integrationID := "supabase-1"
	notifications.EXPECT().List(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
		Return([]*domain.TransactionalNotification{{ID: "supabase_email_change_1", IntegrationID: &integrationID}}, 1, nil).AnyTimes()
	var recipients []string
	transactional.EXPECT().SendNotification(gomock.Any(), "ws", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, params domain.TransactionalNotificationSendParams) (string, error) {
			assert.Equal(t, domain.SendSourceAuthHook, params.Source)
			recipients = append(recipients, params.Contact.Email)
			if len(recipients) == 1 {
				return "", errors.New("refused")
			}
			return "msg", nil
		}).Times(2)
	service := NewSupabaseService(nil, nil, nil, nil, nil, nil, nil, notifications, transactional, nil, setupMockLogger(ctrl))

	err := service.handleEmailChange(context.Background(), "ws", integrationID, &domain.SupabaseAuthEmailWebhook{
		User:      domain.SupabaseUser{Email: "old@example.com", EmailNew: "new@example.com"},
		EmailData: domain.SupabaseEmailData{Token: "a", TokenHash: "b", TokenNew: "c", TokenHashNew: "d"},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"old@example.com", "new@example.com"}, recipients)
}

// The answers are read by a real SMTP client: the server refuses for good any error it does
// not know.
func TestRelayAnswersWhetherTheMessageIsWorthSendingAgain(t *testing.T) {
	for name, tt := range map[string]struct {
		err  error
		code int
	}{
		"taken":              {nil, 0},
		"too many waiting":   {fmt.Errorf("too many: %w", domain.ErrSendingBusy), 451},
		"workspace upgraded": {domain.ErrSendingDraining, 451},
		"demo":               {domain.ErrSendingDemo, 554},
		"broken template":    {errors.New("no such variable"), 554},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			transactional := mocks.NewMockTransactionalNotificationService(ctrl)
			transactional.EXPECT().SendNotification(gomock.Any(), "ws", gomock.Any()).
				DoAndReturn(func(_ context.Context, _ string, params domain.TransactionalNotificationSendParams) (string, error) {
					assert.Equal(t, domain.SendSourceSMTPRelay, params.Source)
					return "msg", tt.err
				})
			workspaces := mocks.NewMockWorkspaceRepository(ctrl)
			workspaces.EXPECT().GetUserWorkspace(gomock.Any(), "key", "ws").Return(&domain.UserWorkspace{UserID: "key", WorkspaceID: "ws"}, nil)
			bridge := NewSMTPBridgeHandlerService(nil, transactional, workspaces, logger.NewLogger(), []byte(bridgeTestSecret), newBridgeLimiter(t, 5))

			probe, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			port := probe.Addr().(*net.TCPAddr).Port
			require.NoError(t, probe.Close())
			server, err := smtp_bridge.NewServer(smtp_bridge.ServerConfig{Host: "127.0.0.1", Port: port, Domain: "localhost", Mode: smtp_bridge.ModeOff, Logger: logger.NewLogger()},
				smtp_bridge.NewBackend(func(string, string) (string, error) { return "key", nil }, bridge.HandleMessage, logger.NewLogger()))
			require.NoError(t, err)
			go func() { _ = server.Start() }()
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = server.Shutdown(ctx)
			})
			address := fmt.Sprintf("127.0.0.1:%d", port)
			require.Eventually(t, func() bool {
				conn, err := net.Dial("tcp", address)
				if err == nil {
					_ = conn.Close()
				}
				return err == nil
			}, 5*time.Second, 10*time.Millisecond)

			message := "Subject: x\r\nContent-Type: text/plain\r\n\r\n" +
				`{"workspace_id":"ws","notification":{"id":"welcome","contact":{"email":"ann@example.com"}}}` + "\r\n"
			err = smtp.SendMail(address, smtp.PlainAuth("", "key@example.com", "secret", "127.0.0.1"), "app@example.com", []string{"ann@example.com"}, []byte(message))
			if tt.code == 0 {
				require.NoError(t, err)
				return
			}
			var answer *textproto.Error
			require.ErrorAs(t, err, &answer)
			assert.Equal(t, tt.code, answer.Code)
		})
	}
}

func TestConfirmationEmailsGoThroughTheEngine(t *testing.T) {
	contact := &domain.Contact{Email: doiResendEmail}
	confirmation := func(listID, templateID string) domain.DirectSend {
		return domain.DirectSend{WorkspaceID: doiResendWorkspaceID, Source: domain.SendSourceDoubleOptin, Contact: contact, TemplateID: templateID, ListID: listID}
	}

	t.Run("two lists sharing a template get their own links", func(t *testing.T) {
		f := newDoiResendFixture(t)
		sender, sent := recordsSends(gomock.NewController(t), nil)
		f.service.SetDirectSender(sender)
		f.newContact()
		f.lists([]*domain.List{doiList("a", "tpl"), doiList("b", "tpl")}, nil)
		f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil).Times(2)
		_, err := f.service.SubscribeToListsWithResults(context.Background(), anonymousSubscribe("a", "b"), false)
		require.NoError(t, err)
		assert.Equal(t, []domain.DirectSend{confirmation("a", "tpl"), confirmation("b", "tpl")}, *sent)
	})

	t.Run("a recent confirmation is not sent again", func(t *testing.T) {
		f := newDoiResendFixture(t)
		sender, sent := recordsSends(gomock.NewController(t), nil)
		f.service.SetDirectSender(sender)
		f.existingContact()
		f.lists([]*domain.List{doiList("a", "tpl")}, map[string]*domain.ContactList{"a": pendingRow("a")})
		f.historyRepo.EXPECT().HasRecentForTemplate(gomock.Any(), doiResendWorkspaceID, doiResendEmail, "tpl", gomock.Any()).Return(true, nil)
		_, err := f.service.SubscribeToListsWithResults(context.Background(), anonymousSubscribe("a"), false)
		require.NoError(t, err)
		assert.Empty(t, *sent)
	})

	for name, tt := range map[string]struct {
		err    error
		failed bool
	}{
		"demo":                {domain.ErrSendingDemo, false},
		"no integration":      {fmt.Errorf("%w for transactional notifications", domain.ErrSendingNoProvider), false},
		"too many waiting":    {domain.ErrSendingBusy, true},
		"template not usable": {errors.New("no such variable"), true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDoiResendFixture(t)
			sender, sent := recordsSends(gomock.NewController(t), tt.err)
			f.service.SetDirectSender(sender)
			f.logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(f.logger).AnyTimes()
			f.logger.EXPECT().Error(gomock.Any()).AnyTimes()
			f.newContact()
			f.lists([]*domain.List{doiList("a", "tpl")}, nil)
			f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil)
			results, err := f.service.SubscribeToListsWithResults(context.Background(), anonymousSubscribe("a"), false)
			assert.Len(t, *sent, 1)
			if tt.failed {
				require.ErrorIs(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			require.Len(t, results, 1)
			assert.Equal(t, domain.ContactListStatusPending, results[0].Status)
		})
	}

	t.Run("no confirmation without a template or for a subscription already active", func(t *testing.T) {
		f := newDoiResendFixture(t)
		sender, sent := recordsSends(gomock.NewController(t), nil)
		f.service.SetDirectSender(sender)
		f.newContact()
		single := doiList("b", "tpl")
		single.IsDoubleOptin = false
		f.lists([]*domain.List{doiList("a", ""), single}, nil)
		f.contactListRepo.EXPECT().AddContactToList(gomock.Any(), doiResendWorkspaceID, gomock.Any()).Return(nil).Times(2)
		_, err := f.service.SubscribeToListsWithResults(context.Background(), anonymousSubscribe("a", "b"), false)
		require.NoError(t, err)
		assert.Empty(t, *sent)
	})
}
