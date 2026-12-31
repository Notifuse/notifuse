package decision

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// The flags are: demo mode, conflicting identifiers, already known, full.
//
// Requirements: SEND-046.
func TestAdmit(t *testing.T) {
	forEachFlags(t, []flagRow[Admission]{
		{"y---", AdmissionRefuseDemo},
		{"ny--", AdmissionRefuseConflict},
		{"nny-", AdmissionReturnExisting},
		{"nnny", AdmissionRefuseBusy},
		{"nnnn", AdmissionCreate},
	}, func(t *testing.T, flags []bool, want Admission) {
		waiting := 9
		if flags[3] {
			waiting = 10
		}
		assert.Equal(t, want, Admit(AdmissionRequest{
			DemoMode: flags[0], ConflictingIdentifiers: flags[1], AlreadyKnown: flags[2], Waiting: waiting, Limit: 10,
		}))
	})
	assert.Equal(t, AdmissionRefuseBusy, Admit(AdmissionRequest{Waiting: 11, Limit: 10}))
	assert.Equal(t, AdmissionRefuseBusy, Admit(AdmissionRequest{}), "no limit set accepts nothing")
}

// The flags are: the caller can write contacts, an email is given, the identifiers conflict.
//
// Requirements: SEND-047.
func TestResolveContact(t *testing.T) {
	type result struct {
		match  ContactMatch
		writes bool
	}
	forEachFlags(t, []flagRow[result]{
		{"ny-", result{ContactMatchByEmail, false}},
		{"nn-", result{ContactMatchRefused, false}},
		{"y-y", result{ContactMatchRefused, false}},
		{"y-n", result{ContactMatchByAllIdentifiers, true}},
	}, func(t *testing.T, flags []bool, want result) {
		match, writes := ResolveContact(ContactRequest{
			CanWriteContacts: flags[0], HasEmail: flags[1], ConflictingIdentifiers: flags[2],
		})
		assert.Equal(t, want, result{match, writes})
	})
}

// The flags are: accepted, concluded, inputs kept, external ID free, demo mode, full.
//
// Requirements: SEND-048, SEND-117.
func TestCanRelaunch(t *testing.T) {
	forEachFlags(t, []flagRow[RelaunchRefusal]{
		{"y-----", RelaunchAlreadyAccepted},
		{"nn----", RelaunchStillRunning},
		{"nyn---", RelaunchInputsGone},
		{"nyyn--", RelaunchExternalIDReused},
		{"nyyyy-", RelaunchRefusedInDemoMode},
		{"nyyyny", RelaunchRefusedWhenBusy},
		{"nyyynn", RelaunchAllowed},
	}, func(t *testing.T, flags []bool, want RelaunchRefusal) {
		waiting := 9
		if flags[5] {
			waiting = 10
		}
		assert.Equal(t, want, CanRelaunch(RelaunchRequest{
			Accepted: flags[0], Concluded: flags[1], HasInputs: flags[2], ExternalIDFree: flags[3],
			DemoMode: flags[4], Waiting: waiting, Limit: 10,
		}))
	})
}

// Requirements: SEND-018.
func TestValidABTest(t *testing.T) {
	const max = 72 * time.Hour
	tests := []struct {
		name                      string
		samplePercent, variations int
		duration                  time.Duration
		want                      bool
	}{
		{"usual", 20, 2, 4 * time.Hour, true},
		{"smallest", 1, 2, time.Nanosecond, true},
		{"largest", 100, 8, max, true},
		{"no sample", 0, 2, time.Hour, false},
		{"sample above everyone", 101, 2, time.Hour, false},
		{"one variation", 20, 1, time.Hour, false},
		{"no duration", 20, 2, 0, false},
		{"negative duration", 20, 2, -time.Hour, false},
		{"duration too long", 20, 2, max + time.Nanosecond, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ValidABTest(tt.samplePercent, tt.variations, tt.duration))
		})
	}
}

func TestSampleSize(t *testing.T) {
	tests := []struct {
		name                           string
		computed, variations, audience int
		want                           int
	}{
		{"as computed", 10, 2, 50, 10},
		{"one contact per variation", 3, 3, 50, 3},
		{"raised to one contact per variation", 1, 3, 50, 3},
		{"nothing computed", 0, 2, 50, 2},
		{"fewer contacts than variations", 0, 2, 1, 1},
		{"as many contacts as variations", 1, 2, 2, 2},
		{"nobody", 0, 2, 0, 0},
		{"everybody", 50, 2, 50, 50},
		{"computed above the audience", 60, 2, 50, 50},
		{"negative audience", 0, 2, -1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, SampleSize(tt.computed, tt.variations, tt.audience))
		})
	}
}

func TestVariationForRank(t *testing.T) {
	for rank, want := range []int{1, 2, 3, 1, 2, 3, 1} {
		assert.Equal(t, want, VariationForRank(rank, 3), "rank %d", rank)
	}
	assert.Equal(t, 1, VariationForRank(41, 1))
	assert.Equal(t, 0, VariationForRank(-1, 3))
	assert.Equal(t, 0, VariationForRank(4, 0))
	assert.Equal(t, 0, VariationForRank(4, -2))
}

func TestVariationResultBeats(t *testing.T) {
	tests := []struct {
		name             string
		challenger, best VariationResult
		want             bool
	}{
		{"better rate", VariationResult{1, 2}, VariationResult{1, 4}, true},
		{"worse rate", VariationResult{1, 4}, VariationResult{1, 2}, false},
		{"better rate, fewer hits", VariationResult{2, 10}, VariationResult{10, 100}, true},
		{"same rate", VariationResult{1, 2}, VariationResult{1, 2}, false},
		{"same rate, other sizes", VariationResult{2, 4}, VariationResult{1, 2}, false},
		{"rates a rounding would confuse", VariationResult{333_334, 1_000_000}, VariationResult{333_333, 1_000_000}, true},
		{"counted without a hit, against nothing counted", VariationResult{0, 10}, VariationResult{0, 0}, true},
		{"nothing counted, against counted without a hit", VariationResult{0, 0}, VariationResult{0, 10}, false},
		{"nothing counted on either side", VariationResult{0, 0}, VariationResult{0, 0}, false},
		{"large audiences", VariationResult{10_000_000, 20_000_000}, VariationResult{9_999_999, 20_000_000}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.challenger.Beats(tt.best))
		})
	}
}

// The way a caller picks the winner of several variations: each one against the best so far.
func TestVariationResultBeatsPicksTheFirstBest(t *testing.T) {
	winner := func(results ...VariationResult) int {
		best := 0
		for i := range results {
			if results[i].Beats(results[best]) {
				best = i
			}
		}
		return best + 1
	}
	assert.Equal(t, 3, winner(VariationResult{1, 10}, VariationResult{0, 0}, VariationResult{3, 10}, VariationResult{2, 10}))
	assert.Equal(t, 2, winner(VariationResult{1, 10}, VariationResult{3, 10}, VariationResult{6, 20}, VariationResult{3, 10}))
	assert.Equal(t, 2, winner(VariationResult{0, 0}, VariationResult{0, 10}, VariationResult{0, 0}, VariationResult{0, 5}))
	assert.Equal(t, 1, winner(VariationResult{0, 0}, VariationResult{0, 0}, VariationResult{0, 0}, VariationResult{0, 0}))
}

// Requirements: SEND-075.
func TestEditableWhilePaused(t *testing.T) {
	for field, want := range map[BroadcastField]bool{
		BroadcastFieldName:       true,
		BroadcastFieldTemplate:   true,
		BroadcastFieldSubject:    true,
		BroadcastFieldPreheader:  true,
		BroadcastFieldSender:     true,
		BroadcastFieldReplyTo:    true,
		BroadcastFieldDataFeed:   true,
		BroadcastFieldAudience:   false,
		BroadcastFieldCommercial: false,
		BroadcastFieldTracking:   false,
		BroadcastFieldABTest:     false,
		"":                       false,
		"something_else":         false,
	} {
		assert.Equal(t, want, EditableWhilePaused(field), "%q", field)
	}
}
