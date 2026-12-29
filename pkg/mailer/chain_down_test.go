package mailer

import (
	"fmt"
	"io"
	"mime"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wneessen/go-mail"
)

func TestSMTPMailer_ChainDownMessage_Content(t *testing.T) {
	m := NewTestSMTPMailer(&Config{FromEmail: "noreply@example.com", APIEndpoint: "https://api.example.com"})
	for locale, set := range systemEmailTranslations {
		for _, marketing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/marketing=%t", locale, marketing), func(t *testing.T) {
				msg, err := m.chainDownMessage("owner@example.com", "Acme <&> Co", marketing, locale)
				require.NoError(t, err)

				subject, err := new(mime.WordDecoder).DecodeHeader(strings.Join(msg.GetGenHeader(mail.HeaderSubject), ""))
				require.NoError(t, err)
				wanted, body := set.ChainDown.TransactionalSubject, set.ChainDown.TransactionalBody
				if marketing {
					wanted, body = set.ChainDown.MarketingSubject, set.ChainDown.MarketingBody
				}
				assert.Equal(t, fmt.Sprintf(wanted, "Acme <&> Co"), subject)

				raw := renderedMessage(t, msg)
				html, text := htmlPart(raw), textPart(raw)
				assert.Contains(t, text, fmt.Sprintf(body, "Acme <&> Co"))
				assert.Contains(t, html, "<strong>Acme &lt;&amp;&gt; Co</strong>")
				assert.NotContains(t, html, "<&>")
				assert.NotContains(t, raw, "%!")
			})
		}
	}
}

func TestSMTPMailer_SendChainDown(t *testing.T) {
	m := NewTestSMTPMailer(&Config{FromEmail: "noreply@example.com"})
	require.NoError(t, m.SendChainDown("owner@example.com", "Acme", true, "en"))
	require.Error(t, m.SendChainDown("not an address", "Acme", true, "en"))
}

func TestConsoleMailer_SendChainDown(t *testing.T) {
	stdout := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w
	err = NewConsoleMailer().SendChainDown("owner@example.com", "Acme", false, "en")
	os.Stdout = stdout
	require.NoError(t, w.Close())
	require.NoError(t, err)
	printed, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Contains(t, string(printed), "To: owner@example.com")
	assert.Contains(t, string(printed), "No integration can send the transactional emails of workspace Acme right now.")
}
