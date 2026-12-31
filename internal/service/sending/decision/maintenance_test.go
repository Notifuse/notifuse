package decision

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
)

// The flags are: deleted, old, running, leaving, has emails.
func TestNextCopyPurge(t *testing.T) {
	kept := []flagRow[CopyPurge]{{"-----", CopyPurgeNone}}
	marked := []flagRow[CopyPurge]{{"-n---", CopyPurgeNone}, {"-yy--", CopyPurgeNone}, {"-yny-", CopyPurgeNone}, {"-ynn-", CopyPurgeMark}}
	failed := []flagRow[CopyPurge]{{"-n---", CopyPurgeNone}, {"-yy--", CopyPurgeNone}, {"-yny-", CopyPurgeNone},
		{"yynn-", CopyPurgeMark}, {"nynny", CopyPurgeMark}, {"nynnn", CopyPurgeForget}}
	onlyDeleted := []flagRow[CopyPurge]{{"n----", CopyPurgeNone}, {"yn---", CopyPurgeNone}, {"yyy--", CopyPurgeNone}, {"yyny-", CopyPurgeNone}, {"yynn-", CopyPurgeMark}}

	for _, state := range []domain.BroadcastCopyState{
		domain.BroadcastCopyStateNone, domain.BroadcastCopyStateReady, domain.BroadcastCopyStatePurging, domain.BroadcastCopyStatePurged, "", "unknown",
	} {
		for _, status := range allBroadcastStatuses {
			rows := onlyDeleted
			switch status {
			case domain.BroadcastStatusProcessed, domain.BroadcastStatusCancelled:
				rows = marked
			case domain.BroadcastStatusFailed:
				rows = failed
			}
			switch state {
			case domain.BroadcastCopyStateReady:
			case domain.BroadcastCopyStatePurging:
				rows = []flagRow[CopyPurge]{{"-----", CopyPurgeDelete}}
			default:
				rows = kept
			}
			t.Run(string(state)+" "+string(status), func(t *testing.T) {
				forEachFlags(t, rows, func(t *testing.T, flags []bool, want CopyPurge) {
					assert.Equal(t, want, NextCopyPurge(CopyStanding{
						Status: status, Copy: state, Deleted: flags[0], Old: flags[1], Running: flags[2], Leaving: flags[3], HasEmails: flags[4],
					}))
				})
			})
		}
	}
}
