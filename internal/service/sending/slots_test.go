package sending

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSlotsHoldEveryLimit(t *testing.T) {
	s := newSlots(5, 7)
	a1, a2, b := slotKey{"a", "1"}, slotKey{"a", "2"}, slotKey{"b", "1"}
	assert.Equal(t, 3, s.take(a1, 3), "the limit of the integration")
	assert.Zero(t, s.take(a1, 3))
	assert.Equal(t, 2, s.take(a2, 3), "the limit of the workspace")
	assert.False(t, s.isWaiting("a"), "a workspace at its own limit does not wait for the server")
	assert.Equal(t, 2, s.take(b, 3), "the limit of the server")

	s.release(a1, 3)
	assert.Equal(t, 3, s.take(a1, 3))
}

func TestFullServerServesWorkspacesInTheOrderTheyCame(t *testing.T) {
	s := newSlots(10, 2)
	a, b, c := slotKey{"a", "1"}, slotKey{"b", "1"}, slotKey{"c", "1"}
	assert.Equal(t, 2, s.take(a, 10))
	assert.Zero(t, s.take(b, 10))
	assert.Zero(t, s.take(c, 10))

	assert.Equal(t, "b", s.release(a, 1))
	assert.Zero(t, s.take(a, 10), "the workspace that just freed the slot waits behind the others")
	assert.Zero(t, s.take(c, 10))
	assert.Equal(t, 1, s.take(b, 10))
	assert.Equal(t, "c", s.release(a, 1))
	s.leave("c")
	s.leave("a")
	assert.Equal(t, 1, s.take(a, 10), "a workspace that left no longer holds its place")
}

func TestFreedSlotsAreSharedBetweenTheWorkspacesThatWait(t *testing.T) {
	s := newSlots(10, 6)
	a, b, c := slotKey{"a", "1"}, slotKey{"b", "1"}, slotKey{"c", "1"}
	assert.Equal(t, 6, s.take(a, 10))
	assert.Zero(t, s.take(b, 10))
	assert.Zero(t, s.take(c, 10))
	s.release(a, 4)
	assert.Equal(t, 3, s.take(b, 10), "one slot is left to the next workspace")
	assert.Equal(t, 1, s.take(c, 10))
}

func TestSlotsAreSharedTwoForOne(t *testing.T) {
	tests := []struct{ count, run, transactional, marketing int }{
		{0, 0, 0, 0}, {1, 0, 1, 0}, {1, 1, 1, 0}, {1, 2, 0, 1}, {3, 0, 2, 1}, {10, 0, 7, 3}, {10, 2, 6, 4},
	}
	for _, tt := range tests {
		transactional, marketing := shareSlots(tt.count, tt.run)
		assert.Equal(t, []int{tt.transactional, tt.marketing}, []int{transactional, marketing}, "%+v", tt)
	}
}

func TestOneSlotAlternatesBetweenTheRoles(t *testing.T) {
	var order []string
	for run, i := 0, 0; i < 6; i++ {
		transactional, marketing := shareSlots(1, run)
		run = runAfter(run, transactional, marketing)
		if transactional == 1 {
			order = append(order, "t")
		} else {
			order = append(order, "m")
		}
	}
	assert.Equal(t, []string{"t", "t", "m", "t", "t", "m"}, order)
}

func TestRunAfterRemembersWhoWaits(t *testing.T) {
	assert.Equal(t, 1, runAfter(1, 0, 0), "nothing left")
	assert.Equal(t, 2, runAfter(0, 9, 0), "a marketing email that comes is served next")
	assert.Equal(t, 0, runAfter(2, 0, 4))
	assert.Equal(t, 1, runAfter(0, 7, 3))
}
