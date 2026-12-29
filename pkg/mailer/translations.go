package mailer

import (
	"reflect"
	"strings"
)

// DefaultEmailLanguage is the locale used for system emails when no language is
// configured or when the configured language is not supported.
const DefaultEmailLanguage = "en"

// Translations holds every localized string used by the system emails
// (magic code, workspace invitation, circuit-breaker alert and the security notices of
// two-factor authentication).
type Translations struct {
	// Lang is the canonical locale code for this set (e.g. "en", "pt-BR"),
	// used for the HTML lang attribute.
	Lang           string
	Common         CommonStrings
	MagicCode      MagicCodeStrings
	Invitation     InvitationStrings
	CircuitBreaker CircuitBreakerStrings
	// TwoFactor is filled from twoFactorTranslations at init.
	TwoFactor        TwoFactorStrings
	RetentionPending RetentionPendingStrings
	// ChainDown is filled from chainDownTranslations at init.
	ChainDown ChainDownStrings
}

// CommonStrings holds strings shared across every system email.
type CommonStrings struct {
	Greeting string // greeting line, e.g. "Hello,"
	TeamName string // signature team name, e.g. "The {brand} Team"
}

// MagicCodeStrings holds the strings for the authentication code email.
type MagicCodeStrings struct {
	Subject      string // email subject
	Heading      string // HTML heading
	Intro        string // sentence introducing the code
	Expiry       string // code expiry notice
	IgnoreNotice string // notice shown when the code was not requested
	SignOff      string // closing line, e.g. "Thanks,"
}

// InvitationStrings holds the strings for the workspace invitation email.
// Subject takes one argument (workspace name). Body takes two indexed
// arguments (%[1]s inviter, %[2]s workspace) so translations may reorder them.
// PlainLink takes one argument (the invitation URL).
type InvitationStrings struct {
	Subject     string
	Heading     string
	Body        string
	ClickPrompt string
	LinkText    string
	FallbackURL string
	PlainLink   string
	Expiry      string
	SignOff     string
}

// CircuitBreakerStrings holds the strings for the broadcast-paused alert email.
// Subject takes one argument (broadcast name). Body takes two indexed arguments
// (%[1]s broadcast, %[2]s workspace) so translations may reorder them.
type CircuitBreakerStrings struct {
	Subject     string
	Heading     string
	Body        string
	ReasonLabel string
	SignOff     string
}

// RetentionPendingStrings holds the strings for the email that tells a workspace's owners a
// data retention change that deletes more is scheduled. Subject takes one argument
// (workspace name). Body takes two indexed arguments (%[1]s workspace, %[2]s date).
type RetentionPendingStrings struct {
	Subject    string
	Heading    string
	Body       string
	CancelNote string
	LinkText   string
	SignOff    string
}

// systemEmailTranslations maps lowercased locale codes to their translation set.
// Keys are stored lowercased so that lookups are case-insensitive ("pt-BR" == "pt-br");
// each set's canonical-cased code lives in its Lang field. This registry is
// deliberately narrower than domain.SupportedLanguages: it lists only the locales
// for which a baked-in system-email translation actually exists.
var systemEmailTranslations = map[string]Translations{
	"en":    englishTranslations,
	"fr":    frenchTranslations,
	"es":    spanishTranslations,
	"de":    germanTranslations,
	"ca":    catalanTranslations,
	"pt-br": portugueseBRTranslations,
	"ja":    japaneseTranslations,
	"it":    italianTranslations,
}

// normalizeLocale lower-cases and trims a locale code for case-insensitive lookup.
func normalizeLocale(lang string) string {
	return strings.ToLower(strings.TrimSpace(lang))
}

// GetTranslations returns the translation set for the given locale, falling back
// to English when the locale is empty or unsupported. Lookup is case-insensitive.
func GetTranslations(lang string) Translations {
	if t, ok := systemEmailTranslations[normalizeLocale(lang)]; ok {
		return t
	}
	return systemEmailTranslations[DefaultEmailLanguage]
}

// IsSupportedLanguage reports whether a translation set exists for the locale.
func IsSupportedLanguage(lang string) bool {
	_, ok := systemEmailTranslations[normalizeLocale(lang)]
	return ok
}

// englishTranslations is the canonical reference; every other locale is
// translated from it. Strings are kept free of HTML markup — the mailer
// decorates the placeholder arguments (e.g. wrapping names in <strong>).
var englishTranslations = Translations{
	Lang: "en",
	Common: CommonStrings{
		Greeting: "Hello,",
		TeamName: "The {brand} Team",
	},
	MagicCode: MagicCodeStrings{
		Subject:      "Your {brand} authentication code",
		Heading:      "Your authentication code",
		Intro:        "Your authentication code for {brand} is:",
		Expiry:       "The code will expire in 10 minutes.",
		IgnoreNotice: "If you did not request this code, please ignore this email.",
		SignOff:      "Thanks,",
	},
	Invitation: InvitationStrings{
		Subject:     "You've been invited to join %s on {brand}",
		Heading:     "You've been invited to join {brand}!",
		Body:        "%[1]s has invited you to join the %[2]s workspace on {brand}.",
		ClickPrompt: "Click the link below to join:",
		LinkText:    "Accept invitation",
		FallbackURL: "If the link doesn't work, copy and paste this URL into your browser:",
		PlainLink:   "Use the following link to join: %s",
		Expiry:      "This invitation will expire in 7 days.",
		SignOff:     "Thanks,",
	},
	CircuitBreaker: CircuitBreakerStrings{
		Subject:     "🚨 Broadcast Paused - %s",
		Heading:     "🚨 Broadcast Automatically Paused",
		Body:        "Your broadcast %[1]s in workspace %[2]s has been automatically paused.",
		ReasonLabel: "Reason:",
		SignOff:     "Best regards,",
	},
	RetentionPending: RetentionPendingStrings{
		Subject:    "A data retention change is scheduled for %s",
		Heading:    "A data retention change is scheduled",
		Body:       "A change to the data retention policy of the %[1]s workspace deletes more data than the policy in force. It applies on %[2]s.",
		CancelNote: "Until then, you can review the change and cancel it in the workspace settings.",
		LinkText:   "Review the change",
		SignOff:    "Thanks,",
	},
}

// frenchTranslations holds the French (fr) system email strings.
var frenchTranslations = Translations{
	Lang: "fr",
	Common: CommonStrings{
		Greeting: "Bonjour,",
		TeamName: "L'équipe {brand}",
	},
	MagicCode: MagicCodeStrings{
		Subject:      "Votre code d'authentification {brand}",
		Heading:      "Votre code d'authentification",
		Intro:        "Votre code d'authentification pour {brand} est :",
		Expiry:       "Ce code expirera dans 10 minutes.",
		IgnoreNotice: "Si vous n'avez pas demandé ce code, veuillez ignorer cet e-mail.",
		SignOff:      "Merci,",
	},
	Invitation: InvitationStrings{
		Subject:     "Vous avez été invité à rejoindre %s sur {brand}",
		Heading:     "Vous avez été invité à rejoindre {brand} !",
		Body:        "%[1]s vous a invité à rejoindre l'espace de travail %[2]s sur {brand}.",
		ClickPrompt: "Cliquez sur le lien ci-dessous pour rejoindre :",
		LinkText:    "Accepter l'invitation",
		FallbackURL: "Si le lien ne fonctionne pas, copiez et collez cette URL dans votre navigateur :",
		PlainLink:   "Utilisez le lien suivant pour rejoindre : %s",
		Expiry:      "Cette invitation expirera dans 7 jours.",
		SignOff:     "Merci,",
	},
	CircuitBreaker: CircuitBreakerStrings{
		Subject:     "🚨 Diffusion en pause - %s",
		Heading:     "🚨 Diffusion automatiquement mise en pause",
		Body:        "Votre diffusion %[1]s dans l'espace de travail %[2]s a été automatiquement mise en pause.",
		ReasonLabel: "Raison :",
		SignOff:     "Cordialement,",
	},
	RetentionPending: RetentionPendingStrings{
		Subject:    "Un changement de conservation des données est prévu pour %s",
		Heading:    "Un changement de conservation des données est prévu",
		Body:       "Un changement de la politique de conservation des données de l'espace de travail %[1]s supprime plus de données que la politique en vigueur. Il s'applique le %[2]s.",
		CancelNote: "D'ici là, vous pouvez relire ce changement et l'annuler dans les paramètres de l'espace de travail.",
		LinkText:   "Relire le changement",
		SignOff:    "Merci,",
	},
}

// spanishTranslations holds the Spanish (es) system email strings.
var spanishTranslations = Translations{
	Lang: "es",
	Common: CommonStrings{
		Greeting: "Hola,",
		TeamName: "El equipo de {brand}",
	},
	MagicCode: MagicCodeStrings{
		Subject:      "Tu código de autenticación de {brand}",
		Heading:      "Tu código de autenticación",
		Intro:        "Tu código de autenticación para {brand} es:",
		Expiry:       "El código caducará en 10 minutos.",
		IgnoreNotice: "Si no solicitaste este código, ignora este correo electrónico.",
		SignOff:      "Gracias,",
	},
	Invitation: InvitationStrings{
		Subject:     "Te han invitado a unirte a %s en {brand}",
		Heading:     "¡Te han invitado a unirte a {brand}!",
		Body:        "%[1]s te ha invitado a unirte al espacio de trabajo %[2]s en {brand}.",
		ClickPrompt: "Haz clic en el siguiente enlace para unirte:",
		LinkText:    "Aceptar invitación",
		FallbackURL: "Si el enlace no funciona, copia y pega esta URL en tu navegador:",
		PlainLink:   "Usa el siguiente enlace para unirte: %s",
		Expiry:      "Esta invitación caducará en 7 días.",
		SignOff:     "Gracias,",
	},
	CircuitBreaker: CircuitBreakerStrings{
		Subject:     "🚨 Difusión en pausa - %s",
		Heading:     "🚨 Difusión pausada automáticamente",
		Body:        "Tu difusión %[1]s en el espacio de trabajo %[2]s se ha pausado automáticamente.",
		ReasonLabel: "Motivo:",
		SignOff:     "Un saludo,",
	},
	RetentionPending: RetentionPendingStrings{
		Subject:    "Hay un cambio de retención de datos previsto para %s",
		Heading:    "Hay un cambio de retención de datos previsto",
		Body:       "Un cambio en la política de retención de datos del espacio de trabajo %[1]s elimina más datos que la política vigente. Se aplica el %[2]s.",
		CancelNote: "Hasta entonces, puedes revisar el cambio y cancelarlo en los ajustes del espacio de trabajo.",
		LinkText:   "Revisar el cambio",
		SignOff:    "Gracias,",
	},
}

// germanTranslations holds the German (de) system email strings.
var germanTranslations = Translations{
	Lang: "de",
	Common: CommonStrings{
		Greeting: "Hallo,",
		TeamName: "Das {brand}-Team",
	},
	MagicCode: MagicCodeStrings{
		Subject:      "Ihr {brand}-Authentifizierungscode",
		Heading:      "Ihr Authentifizierungscode",
		Intro:        "Ihr Authentifizierungscode für {brand} lautet:",
		Expiry:       "Der Code läuft in 10 Minuten ab.",
		IgnoreNotice: "Wenn Sie diesen Code nicht angefordert haben, ignorieren Sie diese E-Mail bitte.",
		SignOff:      "Danke,",
	},
	Invitation: InvitationStrings{
		Subject:     "Sie wurden eingeladen, %s auf {brand} beizutreten",
		Heading:     "Sie wurden zu {brand} eingeladen!",
		Body:        "%[1]s hat Sie eingeladen, dem Workspace %[2]s auf {brand} beizutreten.",
		ClickPrompt: "Klicken Sie auf den folgenden Link, um beizutreten:",
		LinkText:    "Einladung annehmen",
		FallbackURL: "Wenn der Link nicht funktioniert, kopieren Sie diese URL und fügen Sie sie in Ihren Browser ein:",
		PlainLink:   "Verwenden Sie den folgenden Link, um beizutreten: %s",
		Expiry:      "Diese Einladung läuft in 7 Tagen ab.",
		SignOff:     "Danke,",
	},
	CircuitBreaker: CircuitBreakerStrings{
		Subject:     "🚨 Broadcast pausiert - %s",
		Heading:     "🚨 Broadcast automatisch pausiert",
		Body:        "Ihr Broadcast %[1]s im Workspace %[2]s wurde automatisch pausiert.",
		ReasonLabel: "Grund:",
		SignOff:     "Mit freundlichen Grüßen,",
	},
	RetentionPending: RetentionPendingStrings{
		Subject:    "Geplante Änderung der Datenaufbewahrung für %s",
		Heading:    "Eine Änderung der Datenaufbewahrung ist geplant",
		Body:       "Eine Änderung der Aufbewahrungsrichtlinie des Workspace %[1]s löscht mehr Daten als die geltende Richtlinie. Sie gilt ab dem %[2]s.",
		CancelNote: "Bis dahin können Sie die Änderung in den Workspace-Einstellungen prüfen und zurückziehen.",
		LinkText:   "Änderung prüfen",
		SignOff:    "Danke,",
	},
}

// catalanTranslations holds the Catalan (ca) system email strings.
var catalanTranslations = Translations{
	Lang: "ca",
	Common: CommonStrings{
		Greeting: "Hola,",
		TeamName: "L'equip de {brand}",
	},
	MagicCode: MagicCodeStrings{
		Subject:      "El teu codi d'autenticació de {brand}",
		Heading:      "El teu codi d'autenticació",
		Intro:        "El teu codi d'autenticació per a {brand} és:",
		Expiry:       "El codi caducarà en 10 minuts.",
		IgnoreNotice: "Si no has sol·licitat aquest codi, ignora aquest correu electrònic.",
		SignOff:      "Gràcies,",
	},
	Invitation: InvitationStrings{
		Subject:     "T'han convidat a unir-te a %s a {brand}",
		Heading:     "T'han convidat a unir-te a {brand}!",
		Body:        "%[1]s t'ha convidat a unir-te a l'espai de treball %[2]s a {brand}.",
		ClickPrompt: "Fes clic a l'enllaç següent per unir-t'hi:",
		LinkText:    "Accepta la invitació",
		FallbackURL: "Si l'enllaç no funciona, copia i enganxa aquest URL al teu navegador:",
		PlainLink:   "Utilitza l'enllaç següent per unir-t'hi: %s",
		Expiry:      "Aquesta invitació caducarà en 7 dies.",
		SignOff:     "Gràcies,",
	},
	CircuitBreaker: CircuitBreakerStrings{
		Subject:     "🚨 Difusió en pausa - %s",
		Heading:     "🚨 Difusió pausada automàticament",
		Body:        "La teva difusió %[1]s a l'espai de treball %[2]s s'ha pausat automàticament.",
		ReasonLabel: "Motiu:",
		SignOff:     "Salutacions cordials,",
	},
	RetentionPending: RetentionPendingStrings{
		Subject:    "Hi ha un canvi de conservació de dades previst per a %s",
		Heading:    "Hi ha un canvi de conservació de dades previst",
		Body:       "Un canvi en la política de conservació de dades de l'espai de treball %[1]s elimina més dades que la política vigent. S'aplica el %[2]s.",
		CancelNote: "Fins aleshores, pots revisar el canvi i cancel·lar-lo a la configuració de l'espai de treball.",
		LinkText:   "Revisa el canvi",
		SignOff:    "Gràcies,",
	},
}

// portugueseBRTranslations holds the Brazilian Portuguese (pt-BR) system email strings.
var portugueseBRTranslations = Translations{
	Lang: "pt-BR",
	Common: CommonStrings{
		Greeting: "Olá,",
		TeamName: "Equipe {brand}",
	},
	MagicCode: MagicCodeStrings{
		Subject:      "Seu código de autenticação de {brand}",
		Heading:      "Seu código de autenticação",
		Intro:        "Seu código de autenticação para {brand} é:",
		Expiry:       "O código expirará em 10 minutos.",
		IgnoreNotice: "Se você não solicitou este código, ignore este e-mail.",
		SignOff:      "Obrigado,",
	},
	Invitation: InvitationStrings{
		Subject:     "Você foi convidado para participar de %s em {brand}",
		Heading:     "Você foi convidado para participar de {brand}!",
		Body:        "%[1]s convidou você para participar do espaço de trabalho %[2]s em {brand}.",
		ClickPrompt: "Clique no link abaixo para participar:",
		LinkText:    "Aceitar convite",
		FallbackURL: "Se o link não funcionar, copie e cole este URL no seu navegador:",
		PlainLink:   "Use o link a seguir para participar: %s",
		Expiry:      "Este convite expirará em 7 dias.",
		SignOff:     "Obrigado,",
	},
	CircuitBreaker: CircuitBreakerStrings{
		Subject:     "🚨 Transmissão pausada - %s",
		Heading:     "🚨 Transmissão pausada automaticamente",
		Body:        "Sua transmissão %[1]s no espaço de trabalho %[2]s foi pausada automaticamente.",
		ReasonLabel: "Motivo:",
		SignOff:     "Atenciosamente,",
	},
	RetentionPending: RetentionPendingStrings{
		Subject:    "Uma mudança na retenção de dados está prevista para %s",
		Heading:    "Uma mudança na retenção de dados está prevista",
		Body:       "Uma mudança na política de retenção de dados do espaço de trabalho %[1]s exclui mais dados do que a política em vigor. Ela se aplica em %[2]s.",
		CancelNote: "Até lá, você pode revisar a mudança e cancelá-la nas configurações do espaço de trabalho.",
		LinkText:   "Revisar a mudança",
		SignOff:    "Obrigado,",
	},
}

// japaneseTranslations holds the Japanese (ja) system email strings.
var japaneseTranslations = Translations{
	Lang: "ja",
	Common: CommonStrings{
		Greeting: "こんにちは、",
		TeamName: "{brand} チーム",
	},
	MagicCode: MagicCodeStrings{
		Subject:      "{brand} 認証コード",
		Heading:      "認証コード",
		Intro:        "{brand} の認証コードは次のとおりです:",
		Expiry:       "このコードは10分後に有効期限が切れます。",
		IgnoreNotice: "このコードをリクエストしていない場合は、このメールを無視してください。",
		SignOff:      "よろしくお願いいたします、",
	},
	Invitation: InvitationStrings{
		Subject:     "%s に参加するよう招待されました（{brand}）",
		Heading:     "{brand} への参加に招待されました！",
		Body:        "%[1]s さんが、{brand} のワークスペース %[2]s への参加にあなたを招待しました。",
		ClickPrompt: "参加するには、以下のリンクをクリックしてください:",
		LinkText:    "招待を承認する",
		FallbackURL: "リンクが機能しない場合は、この URL をコピーしてブラウザに貼り付けてください:",
		PlainLink:   "参加するには次のリンクを使用してください: %s",
		Expiry:      "この招待は7日後に有効期限が切れます。",
		SignOff:     "よろしくお願いいたします、",
	},
	CircuitBreaker: CircuitBreakerStrings{
		Subject:     "🚨 ブロードキャストが一時停止されました - %s",
		Heading:     "🚨 ブロードキャストが自動的に一時停止されました",
		Body:        "ワークスペース %[2]s のブロードキャスト %[1]s が自動的に一時停止されました。",
		ReasonLabel: "理由:",
		SignOff:     "よろしくお願いいたします、",
	},
	RetentionPending: RetentionPendingStrings{
		Subject:    "%s のデータ保持設定の変更が予定されています",
		Heading:    "データ保持設定の変更が予定されています",
		Body:       "ワークスペース %[1]s のデータ保持ポリシーの変更により、現在のポリシーより多くのデータが削除されます。この変更は %[2]s に適用されます。",
		CancelNote: "それまでは、ワークスペースの設定で変更を確認し、取り消すことができます。",
		LinkText:   "変更を確認する",
		SignOff:    "よろしくお願いいたします、",
	},
}

// italianTranslations holds the Italian (it) system email strings.
var italianTranslations = Translations{
	Lang: "it",
	Common: CommonStrings{
		Greeting: "Ciao,",
		TeamName: "Il team di {brand}",
	},
	MagicCode: MagicCodeStrings{
		Subject:      "Il tuo codice di autenticazione {brand}",
		Heading:      "Il tuo codice di autenticazione",
		Intro:        "Il tuo codice di autenticazione per {brand} è:",
		Expiry:       "Il codice scadrà tra 10 minuti.",
		IgnoreNotice: "Se non hai richiesto questo codice, ignora questa email.",
		SignOff:      "Grazie,",
	},
	Invitation: InvitationStrings{
		Subject:     "Sei stato invitato a unirti a %s su {brand}",
		Heading:     "Sei stato invitato a unirti a {brand}!",
		Body:        "%[1]s ti ha invitato a unirti allo spazio di lavoro %[2]s su {brand}.",
		ClickPrompt: "Fai clic sul link sottostante per unirti:",
		LinkText:    "Accetta l'invito",
		FallbackURL: "Se il link non funziona, copia e incolla questo URL nel tuo browser:",
		PlainLink:   "Usa il seguente link per unirti: %s",
		Expiry:      "Questo invito scadrà tra 7 giorni.",
		SignOff:     "Grazie,",
	},
	CircuitBreaker: CircuitBreakerStrings{
		Subject:     "🚨 Trasmissione in pausa - %s",
		Heading:     "🚨 Trasmissione messa in pausa automaticamente",
		Body:        "La tua trasmissione %[1]s nello spazio di lavoro %[2]s è stata messa in pausa automaticamente.",
		ReasonLabel: "Motivo:",
		SignOff:     "Cordiali saluti,",
	},
	RetentionPending: RetentionPendingStrings{
		Subject:    "È previsto un cambio di conservazione dei dati per %s",
		Heading:    "È previsto un cambio di conservazione dei dati",
		Body:       "Un cambio della politica di conservazione dei dati dello spazio di lavoro %[1]s elimina più dati della politica in vigore. Si applica il %[2]s.",
		CancelNote: "Fino ad allora puoi rivedere il cambio e annullarlo nelle impostazioni dello spazio di lavoro.",
		LinkText:   "Rivedi il cambio",
		SignOff:    "Grazie,",
	},
}

// brandToken stands for the instance brand in the translated strings. It is a named token
// rather than a positional verb so that every language places the name where its grammar wants
// it, and adding it never shifts the arguments a string already takes.
const brandToken = "{brand}"

// withBrand returns a copy of the set with brandToken replaced by brand in every string,
// nested sets included. Pass the brand HTML-escaped for strings that go into an HTML part.
//
// A string that holds a "%" is a format string the mailer passes to fmt.Sprintf (no
// translation holds a literal "%", which TestTranslations_PercentOnlyInVerbs keeps true), so
// a "%" in the brand is doubled there: "100% Mail" must not read as a verb.
func (t Translations) withBrand(brand string) Translations {
	value := reflect.ValueOf(&t).Elem()
	replaceBrandToken(value, brand)
	return t
}

func replaceBrandToken(v reflect.Value, brand string) {
	switch v.Kind() {
	case reflect.String:
		if v.CanSet() {
			value, name := v.String(), brand
			if strings.Contains(value, "%") {
				name = strings.ReplaceAll(brand, "%", "%%")
			}
			v.SetString(strings.ReplaceAll(value, brandToken, name))
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			replaceBrandToken(v.Field(i), brand)
		}
	}
}
