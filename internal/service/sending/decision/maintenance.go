package decision

import "github.com/Notifuse/notifuse/internal/domain"

// CopyPurge is what the purge does next of the copy of an audience.
type CopyPurge string

const (
	// CopyPurgeNone leaves the copy as it is.
	CopyPurgeNone CopyPurge = "none"
	// CopyPurgeForget forgets the copy of a broadcast that wrote to nobody: it can be edited and started
	// again.
	CopyPurgeForget CopyPurge = "forget"
	// CopyPurgeMark ends what is left of the broadcast: nothing can be sent from the copy any more.
	CopyPurgeMark CopyPurge = "mark"
	// CopyPurgeDelete deletes the next rows of a copy that is marked.
	CopyPurgeDelete CopyPurge = "delete"
)

// CopyStanding is what decides whether the copy of an audience goes.
type CopyStanding struct {
	Status  domain.BroadcastStatus
	Copy    domain.BroadcastCopyState
	Deleted bool
	// Old tells that the broadcast ended, or was deleted, longer ago than a copy is kept.
	Old bool
	// Running tells that a run holds the broadcast, and Leaving that an attempt holds one of its emails.
	Running bool
	Leaving bool
	// HasEmails tells that at least one of its emails was created.
	HasEmails bool
}

// NextCopyPurge returns what the purge does next of a copy.
func NextCopyPurge(at CopyStanding) CopyPurge {
	switch at.Copy {
	case domain.BroadcastCopyStatePurging:
		return CopyPurgeDelete
	case domain.BroadcastCopyStateReady:
	default:
		return CopyPurgeNone
	}
	over := at.Deleted
	switch at.Status {
	case domain.BroadcastStatusCompleted, domain.BroadcastStatusCancelled, domain.BroadcastStatusFailed:
		over = true
	}
	switch {
	case !over, !at.Old, at.Running, at.Leaving:
		return CopyPurgeNone
	case at.Status == domain.BroadcastStatusFailed && !at.Deleted && !at.HasEmails:
		return CopyPurgeForget
	}
	return CopyPurgeMark
}
