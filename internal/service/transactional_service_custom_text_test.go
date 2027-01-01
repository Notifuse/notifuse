package service

import (
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

func TestTransactionalNotificationService_TestTemplate_CustomText(t *testing.T) {
	for _, tc := range customTextCases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestTemplateFixture(t)
			withCustomTexts(f.template)
			f.workspace.Settings.DefaultLanguage, f.language = "en", tc.language
			f.response = customTextResponse("<p>Hello</p>", tc.text, tc.textError)
			if tc.textError != "" {
				log := pkgmocks.NewMockLogger(gomock.NewController(t))
				log.EXPECT().WithFields(gomock.Any()).Return(log)
				log.EXPECT().Warn(gomock.Any())
				f.svc.logger = log
			}
			f.expectSend("tester@example.com", true)
			require.NoError(t, f.call("tester@example.com", "", false, domain.EmailOptions{}))
			assert.Equal(t, tc.source, f.compiled.Text)
			assert.Equal(t, tc.want, f.sent.TextContent)
		})
	}
}
