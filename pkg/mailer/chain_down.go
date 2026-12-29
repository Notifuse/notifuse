package mailer

import (
	"fmt"
	"html"
	"log"

	"github.com/wneessen/go-mail"
)

// ChainDownStrings holds the strings for the email that tells a workspace's owners that no
// integration can send. The subjects and the bodies take one argument (workspace name).
type ChainDownStrings struct {
	TransactionalSubject string
	TransactionalBody    string
	MarketingSubject     string
	MarketingBody        string
	Waiting              string
	WhatToDo             string
	SignOff              string
}

var chainDownTranslations = map[string]ChainDownStrings{
	"en": {
		TransactionalSubject: "🚨 Transactional emails are not leaving - %s",
		TransactionalBody:    "No integration can send the transactional emails of workspace %s right now.",
		MarketingSubject:     "🚨 Marketing emails are not leaving - %s",
		MarketingBody:        "No integration can send the marketing emails of workspace %s right now.",
		Waiting:              "They wait, and leave once an integration works again. Those that wait too long are not sent.",
		WhatToDo:             "Check the integrations in the workspace settings.",
		SignOff:              "Best regards,",
	},
	"fr": {
		TransactionalSubject: "🚨 Les emails transactionnels ne partent plus - %s",
		TransactionalBody:    "Aucune intégration ne peut envoyer les emails transactionnels de l'espace de travail %s en ce moment.",
		MarketingSubject:     "🚨 Les emails marketing ne partent plus - %s",
		MarketingBody:        "Aucune intégration ne peut envoyer les emails marketing de l'espace de travail %s en ce moment.",
		Waiting:              "Ils attendent et partiront dès qu'une intégration fonctionnera de nouveau. Ceux qui attendent trop longtemps ne sont pas envoyés.",
		WhatToDo:             "Vérifiez les intégrations dans les paramètres de l'espace de travail.",
		SignOff:              "Cordialement,",
	},
	"es": {
		TransactionalSubject: "🚨 Los correos transaccionales no salen - %s",
		TransactionalBody:    "Ninguna integración puede enviar ahora los correos transaccionales del espacio de trabajo %s.",
		MarketingSubject:     "🚨 Los correos de marketing no salen - %s",
		MarketingBody:        "Ninguna integración puede enviar ahora los correos de marketing del espacio de trabajo %s.",
		Waiting:              "Quedan en espera y saldrán cuando una integración vuelva a funcionar. Los que esperan demasiado no se envían.",
		WhatToDo:             "Revisa las integraciones en los ajustes del espacio de trabajo.",
		SignOff:              "Un saludo,",
	},
	"de": {
		TransactionalSubject: "🚨 Transaktions-E-Mails werden nicht versendet - %s",
		TransactionalBody:    "Zurzeit kann keine Integration die Transaktions-E-Mails des Workspace %s versenden.",
		MarketingSubject:     "🚨 Marketing-E-Mails werden nicht versendet - %s",
		MarketingBody:        "Zurzeit kann keine Integration die Marketing-E-Mails des Workspace %s versenden.",
		Waiting:              "Sie warten und werden versendet, sobald eine Integration wieder funktioniert. E-Mails, die zu lange warten, werden nicht versendet.",
		WhatToDo:             "Prüfen Sie die Integrationen in den Einstellungen des Workspace.",
		SignOff:              "Mit freundlichen Grüßen,",
	},
	"ca": {
		TransactionalSubject: "🚨 Els correus transaccionals no surten - %s",
		TransactionalBody:    "Cap integració pot enviar ara els correus transaccionals de l'espai de treball %s.",
		MarketingSubject:     "🚨 Els correus de màrqueting no surten - %s",
		MarketingBody:        "Cap integració pot enviar ara els correus de màrqueting de l'espai de treball %s.",
		Waiting:              "Queden en espera i sortiran quan una integració torni a funcionar. Els que esperen massa no s'envien.",
		WhatToDo:             "Revisa les integracions a la configuració de l'espai de treball.",
		SignOff:              "Salutacions cordials,",
	},
	"pt-br": {
		TransactionalSubject: "🚨 Os emails transacionais não estão saindo - %s",
		TransactionalBody:    "Nenhuma integração consegue enviar os emails transacionais do espaço de trabalho %s no momento.",
		MarketingSubject:     "🚨 Os emails de marketing não estão saindo - %s",
		MarketingBody:        "Nenhuma integração consegue enviar os emails de marketing do espaço de trabalho %s no momento.",
		Waiting:              "Eles aguardam e sairão quando uma integração voltar a funcionar. Os que aguardam tempo demais não são enviados.",
		WhatToDo:             "Verifique as integrações nas configurações do espaço de trabalho.",
		SignOff:              "Atenciosamente,",
	},
	"ja": {
		TransactionalSubject: "🚨 トランザクションメールが送信されていません - %s",
		TransactionalBody:    "現在、ワークスペース %s のトランザクションメールを送信できる連携がありません。",
		MarketingSubject:     "🚨 マーケティングメールが送信されていません - %s",
		MarketingBody:        "現在、ワークスペース %s のマーケティングメールを送信できる連携がありません。",
		Waiting:              "メールは待機し、連携が復旧すると送信されます。待機が長すぎるメールは送信されません。",
		WhatToDo:             "ワークスペース設定で連携を確認してください。",
		SignOff:              "よろしくお願いいたします、",
	},
	"it": {
		TransactionalSubject: "🚨 Le email transazionali non partono - %s",
		TransactionalBody:    "Al momento nessuna integrazione può inviare le email transazionali dello spazio di lavoro %s.",
		MarketingSubject:     "🚨 Le email di marketing non partono - %s",
		MarketingBody:        "Al momento nessuna integrazione può inviare le email di marketing dello spazio di lavoro %s.",
		Waiting:              "Restano in attesa e partiranno quando un'integrazione tornerà a funzionare. Quelle che attendono troppo a lungo non vengono inviate.",
		WhatToDo:             "Controlla le integrazioni nelle impostazioni dello spazio di lavoro.",
		SignOff:              "Cordiali saluti,",
	},
}

func init() {
	for locale, set := range systemEmailTranslations {
		set.ChainDown = chainDownTranslations[locale]
		systemEmailTranslations[locale] = set
	}
}

// of returns the subject and the body for a kind of emails.
func (s ChainDownStrings) of(marketing bool) (string, string) {
	if marketing {
		return s.MarketingSubject, s.MarketingBody
	}
	return s.TransactionalSubject, s.TransactionalBody
}

// chainDownMessage builds the email that tells an owner that no integration can send.
func (m *SMTPMailer) chainDownMessage(email, workspaceName string, marketing bool, language string) (*mail.Msg, error) {
	t, h := m.texts(language), m.htmlTexts(language)
	subject, body := t.ChainDown.of(marketing)
	_, htmlContent := h.ChainDown.of(marketing)
	htmlBody := fmt.Sprintf(`
	<html lang="%s">
		<body>
			<p>%s</p>
			<p>%s</p>
			<p>%s</p>
			<p>%s</p>
			<p>%s<br>%s</p>
		</body>
	</html>`,
		h.Lang, h.Common.Greeting, fmt.Sprintf(htmlContent, "<strong>"+html.EscapeString(workspaceName)+"</strong>"),
		h.ChainDown.Waiting, h.ChainDown.WhatToDo, h.ChainDown.SignOff, h.Common.TeamName)
	plain := fmt.Sprintf("%s\n\n%s\n\n%s\n\n%s\n\n%s\n%s",
		t.Common.Greeting, fmt.Sprintf(body, workspaceName), t.ChainDown.Waiting, t.ChainDown.WhatToDo, t.ChainDown.SignOff, t.Common.TeamName)
	return m.newSystemMessage(email, fmt.Sprintf(subject, workspaceName), plain, htmlBody)
}

// SendChainDown implements Mailer.
func (m *SMTPMailer) SendChainDown(email, workspaceName string, marketing bool, language string) error {
	msg, err := m.chainDownMessage(email, workspaceName, marketing, language)
	if err != nil {
		return err
	}
	client, err := m.createSMTPClient()
	if err != nil {
		return err
	}
	if client == nil {
		log.Printf("Sending the alert that no integration can send to: %s (workspace %s, marketing: %t)", email, workspaceName, marketing)
		return nil
	}
	if err := client.DialAndSend(msg); err != nil {
		return fmt.Errorf("failed to send the alert that no integration can send: %w", err)
	}
	return nil
}

// SendChainDown prints the alert to the console.
func (m *ConsoleMailer) SendChainDown(email, workspaceName string, marketing bool, language string) error {
	t := m.texts(language)
	subject, body := t.ChainDown.of(marketing)
	fmt.Println("==============================================================")
	fmt.Println("                  NO INTEGRATION CAN SEND                     ")
	fmt.Println("==============================================================")
	fmt.Printf("To: %s\n", email)
	fmt.Printf("Subject: %s\n\n", fmt.Sprintf(subject, workspaceName))
	fmt.Printf("%s\n\n%s\n\n", t.Common.Greeting, fmt.Sprintf(body, workspaceName))
	fmt.Printf("%s\n\n%s\n\n", t.ChainDown.Waiting, t.ChainDown.WhatToDo)
	fmt.Printf("%s\n%s\n", t.ChainDown.SignOff, t.Common.TeamName)
	fmt.Println("==============================================================")
	return nil
}
