package service

import (
	"errors"
	"regexp"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
	"github.com/Notifuse/notifuse/pkg/emailerror"
)

// smtpStage is the step of an SMTP exchange a reply answers.
type smtpStage int

const (
	smtpStageConnect   smtpStage = iota // greeting, EHLO, STARTTLS
	smtpStageAuth                       // AUTH
	smtpStageMailFrom                   // MAIL FROM
	smtpStageRecipient                  // RCPT TO
	smtpStageData                       // DATA, before the message
	smtpStageMessage                    // the final reply, after the message
)

var (
	enhancedCodePattern = regexp.MustCompile(`^[245]\.\d{1,3}\.\d{1,3}\b`)
	smtpAddressPattern  = regexp.MustCompile(`\S+@\S+`)
)

// refusedAttempt types a failure that happened before the message left.
func refusedAttempt(target domain.RefusalTarget, err error) error {
	return &domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: target, Err: err}
}

// unansweredAttempt types a failure that happened once the message started to leave: the
// server may have taken it.
func unansweredAttempt(err error) error {
	return &domain.SendAttemptError{Phase: domain.AttemptPhaseNoAnswer, Err: err}
}

// repliedAttempt types a reply other than the expected one. recipient is the address of a
// RCPT TO.
func repliedAttempt(stage smtpStage, code int, text, recipient string, err error) error {
	enhanced := enhancedCodePattern.FindString(text)
	phase, target := classifySMTPReply(stage, code, enhanced, text)
	return &domain.SendAttemptError{
		Phase: phase, Target: target, Code: code, EnhancedCode: enhanced, Recipient: recipient, Err: err,
		// Office 365 answers 5.4.1 for an address it does not have, with these words.
		AddressUnknown: target == domain.RefusalTargetRecipient &&
			decision.IsSMTPHardBounce(stage == smtpStageRecipient, enhanced, strings.Contains(strings.ToLower(text), "recipient address rejected")),
	}
}

// rejectedMessageAttempt types the final reply when it is not an acceptance. A permanent refusal
// can be about the sender, which another email from the same sender would meet too.
func rejectedMessageAttempt(from string, code int, text string, err error) error {
	replied := repliedAttempt(smtpStageMessage, code, text, "", err)
	var attempt *domain.SendAttemptError
	if errors.As(replied, &attempt) && attempt.Target == domain.RefusalTargetContent && refusesSender(from, attempt.EnhancedCode, text) {
		attempt.Target = domain.RefusalTargetAccount
	}
	return replied
}

// refusesSender reports whether a permanent refusal is about the sender: its address, the
// authentication of its domain, or an identity that Amazon SES has not verified.
func refusesSender(from, enhanced, text string) bool {
	switch enhanced {
	case "5.1.7", "5.1.8",
		"5.7.20", "5.7.21", "5.7.22", "5.7.23", "5.7.24", "5.7.25", "5.7.26", "5.7.27":
		return true
	}
	return strings.Contains(strings.ToLower(text), "email address is not verified") && namesAddress(text, from)
}

func classifySMTPReply(stage smtpStage, code int, enhanced, text string) (domain.AttemptPhase, domain.RefusalTarget) {
	temporary, permanent := code >= 400 && code < 500, code >= 500 && code < 600
	if stage == smtpStageMessage && !temporary && !permanent {
		// Neither an acceptance nor a refusal: the message may have been taken.
		return domain.AttemptPhaseUnknown, ""
	}
	if temporary && (stage != smtpStageRecipient || code == 421) && emailerror.SMTPTooManyConnections(smtpAddressPattern.ReplaceAllString(text, "")) {
		// The server works: it takes fewer emails at a time. To RCPT TO, a reply that keeps the
		// connection open can be about the next server.
		return domain.AttemptPhaseRefused, domain.RefusalTargetRate
	}
	if code == 421 {
		// The server closes the connection, whatever the command.
		return domain.AttemptPhaseRefused, domain.RefusalTargetProvider
	}
	if temporary && stage >= smtpStageMailFrom {
		// The text can repeat an address, whose words say nothing.
		rate, quota := emailerror.SMTPSendingLimit(smtpAddressPattern.ReplaceAllString(text, ""), stage == smtpStageRecipient)
		switch {
		case quota:
			return domain.AttemptPhaseRefused, domain.RefusalTargetDailyQuota
		case rate:
			return domain.AttemptPhaseRefused, domain.RefusalTargetRate
		}
	}

	target := domain.RefusalTargetProvider
	switch stage {
	case smtpStageAuth:
		if !temporary {
			target = domain.RefusalTargetAccount
		}
	case smtpStageMailFrom:
		if permanent {
			target = domain.RefusalTargetAccount
		}
	case smtpStageRecipient:
		switch {
		case permanent && (enhanced == "5.1.7" || enhanced == "5.1.8"):
			// These two are about the sender, even in the reply to a recipient.
			target = domain.RefusalTargetAccount
		case permanent:
			target = domain.RefusalTargetRecipient
		case temporary:
			// Greylisting, a full mailbox: this recipient has to wait, and the relay is fine.
			target = domain.RefusalTargetLocal
		}
	case smtpStageData, smtpStageMessage:
		if permanent {
			target = domain.RefusalTargetContent
		}
	}
	return domain.AttemptPhaseRefused, target
}

// smtpReplyText joins the lines of a reply.
func smtpReplyText(lines []string) string {
	return strings.TrimSpace(strings.Join(lines, " "))
}
