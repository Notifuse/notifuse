package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

var _ domain.SendInteractions = (*SendingRepository)(nil)

// interaction is an open, or a click.
type interaction struct {
	kind      domain.SendReturnKind
	messageID string
	// link is the destination of a click, when it is kept.
	link     string
	verified bool
}

// interactionState is what the history of an email says before an interaction is written.
type interactionState struct {
	// opens and clicks tell whether they may be recorded, and preparedOpens and preparedClicks
	// whether the email was prepared to report them.
	opens, clicks, preparedOpens, preparedClicks bool
	opened, clicked                              bool
	// linkTold tells that a verified click on this link was already told.
	linkTold bool
}

// RecordOpen records that the pixel of an email was read. Only the first time says something: the
// others open no transaction.
func (r *SendingRepository) RecordOpen(ctx context.Context, workspaceID, messageID string) error {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}
	var wanted bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM message_history WHERE id = $1 AND (opened_at IS NULL OR status <> 'sent') AND `+opensRecordableCondition+`)`, messageID).Scan(&wanted)
	if err != nil {
		return fmt.Errorf("failed to read the history of the email: %w", err)
	}
	if !wanted {
		return nil
	}
	return r.recordInteraction(ctx, workspaceID, interaction{kind: domain.SendReturnKindOpen, messageID: messageID})
}

// RecordClick records a click on a link of an email. A first click tells that the email was opened.
func (r *SendingRepository) RecordClick(ctx context.Context, workspaceID, messageID, link string, verified bool) error {
	return r.recordInteraction(ctx, workspaceID, interaction{kind: domain.SendReturnKindClick, messageID: messageID, link: link, verified: verified})
}

func (r *SendingRepository) recordInteraction(ctx context.Context, workspaceID string, did interaction) error {
	return r.inReturnTx(ctx, workspaceID, func(tx *sql.Tx) error {
		contacts, err := findReturnContacts(ctx, tx, did.messageID, "")
		if err != nil {
			return err
		}
		sendingBeforeReturnLocks(ctx, did.messageID)
		if err := contacts.lock(ctx, tx, ""); err != nil {
			return err
		}
		email, err := lockReturnedEmail(ctx, tx, did.messageID, contacts.recipient)
		if err != nil {
			return err
		}
		if !email.reachable() || contacts.erased(email) {
			return nil
		}
		state, err := readInteractions(ctx, tx, did)
		if err != nil {
			return err
		}
		clue := decision.AcceptanceClue{Kind: did.kind, Signed: did.verified, Tracked: state.preparedOpens}
		recordable := state.opens
		if did.kind == domain.SendReturnKindClick {
			clue.Tracked, recordable = state.preparedClicks, state.clicks
		}
		// The pixel or the link of someone who refused to be tracked records nothing, but a link
		// that the workspace signed was in an email that left.
		if !recordable && !clue.Signed {
			return nil
		}
		if decision.ProvesAcceptance(clue) {
			if err := proveAcceptance(ctx, tx, email, domain.SendReturn{Kind: did.kind, MessageID: did.messageID}, email.now); err != nil {
				return err
			}
		} else if email.status.Valid && domain.MessageStatus(email.status.String) != domain.MessageStatusSent {
			return nil // nobody can have read an email that did not leave
		}
		if did.kind == domain.SendReturnKindClick && state.clicks {
			if err := writeClick(ctx, tx, email, did, state); err != nil {
				return err
			}
		}
		if state.opens && !state.opened {
			if err := writeOpen(ctx, tx, email); err != nil {
				return err
			}
		}
		// A link back to the instance is not kept: whoever unsubscribes shows no interest.
		if did.kind == domain.SendReturnKindClick && did.verified && did.link != "" && email.contactID != "" {
			if _, err := tx.ExecContext(ctx, touchEngagementForMessageSQL, did.messageID, email.now); err != nil {
				return fmt.Errorf("failed to record engagement: %w", err)
			}
		}
		sendingBeforeReturnCommit(ctx, did.messageID)
		return nil
	})
}

// readInteractions reads what is known of the opens and the clicks of an email that is locked.
func readInteractions(ctx context.Context, tx *sql.Tx, did interaction) (interactionState, error) {
	var state interactionState
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(`+opensRecordableCondition+`, false), COALESCE(`+clicksRecordableCondition+`, false),
			opens_tracked IS TRUE, clicks_tracked IS TRUE, opened_at IS NOT NULL, clicked_at IS NOT NULL,
			COALESCE((CASE WHEN jsonb_typeof(clicked_links) = 'object' THEN clicked_links END) -> $2::text ->> 'verified' = 'true', false)
		FROM message_history WHERE id = $1`, did.messageID, did.link).
		Scan(&state.opens, &state.clicks, &state.preparedOpens, &state.preparedClicks, &state.opened, &state.clicked, &state.linkTold)
	if err != nil {
		return state, fmt.Errorf("failed to read the opens and the clicks of the email: %w", err)
	}
	return state, nil
}

func writeOpen(ctx context.Context, tx *sql.Tx, email returnedEmail) error {
	if _, err := tx.ExecContext(ctx, `UPDATE message_history SET opened_at = $2, updated_at = clock_timestamp() WHERE id = $1`, email.messageID, email.now); err != nil {
		return fmt.Errorf("failed to write an open: %w", err)
	}
	return tellNews(ctx, tx, sendNews{messageID: email.messageID, contactID: email.contactID, event: "opened", timeline: email.contactID != "", webhooks: true})
}

// writeClick counts a click, and tells the first one of the email, then the first verified one of
// each link.
func writeClick(ctx context.Context, tx *sql.Tx, email returnedEmail, did interaction, state interactionState) error {
	linkKept := false
	switch {
	case did.link != "":
		err := tx.QueryRowContext(ctx, `UPDATE message_history SET clicked_at = COALESCE(clicked_at, $1), updated_at = clock_timestamp(), clicked_links = `+clickedLinksSQL+`
			WHERE id = $2 RETURNING COALESCE(clicked_links -> $3::text ->> 'verified' = 'true', false)`, email.now, email.messageID, did.link, did.verified).Scan(&linkKept)
		if err != nil {
			return fmt.Errorf("failed to write a click: %w", err)
		}
	case !state.clicked:
		if _, err := tx.ExecContext(ctx, `UPDATE message_history SET clicked_at = $2, updated_at = clock_timestamp() WHERE id = $1`, email.messageID, email.now); err != nil {
			return fmt.Errorf("failed to write a click: %w", err)
		}
	}
	if !state.clicked {
		if err := tellNews(ctx, tx, sendNews{messageID: email.messageID, contactID: email.contactID, event: "clicked", timeline: email.contactID != "", webhooks: true}); err != nil {
			return err
		}
	}
	if !linkKept || state.linkTold || email.contactID == "" {
		return nil
	}
	// The link itself stays in the history of the email, where erasing the contact finds it.
	sum := sha256.Sum256([]byte(did.link))
	name := hex.EncodeToString(sum[:])
	return tellNews(ctx, tx, sendNews{messageID: email.messageID, contactID: email.contactID, event: "link_clicked", round: ":" + name, data: map[string]string{"link": name}, timeline: true})
}
