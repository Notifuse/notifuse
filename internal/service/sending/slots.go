package sending

import (
	"slices"
	"sync"
)

// slots counts the attempts under way on this server, and says how many more may start. When
// the server is full, the workspaces that wait are served in the order they came.
type slots struct {
	perWorkspace int
	perServer    int

	mu            sync.Mutex
	total         int
	byWorkspace   map[string]int
	byIntegration map[slotKey]int
	waiting       []waiter
}

// waiter is a workspace that waits for the server to have room. It is woken once for each time it
// was refused: woken twice for one slot, it would look again for nothing, wait again, and the
// workspaces that have nothing to send would wake each other forever.
type waiter struct {
	workspaceID string
	refused     bool
}

// slotKey is an integration of a workspace.
type slotKey struct{ workspaceID, integrationID string }

func newSlots(perWorkspace, perServer int) *slots {
	return &slots{perWorkspace: perWorkspace, perServer: perServer, byWorkspace: map[string]int{}, byIntegration: map[slotKey]int{}}
}

// take reserves up to perIntegration slots on an integration, and returns how many it got. full
// is set when it got none because the server is full: the workspace then waits for its turn, which
// it keeps until it leaves the queue.
func (s *slots) take(key slotKey, perIntegration int) (got int, full bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wanted := min(perIntegration-s.byIntegration[key], s.perWorkspace-s.byWorkspace[key.workspaceID])
	if wanted <= 0 {
		return 0, false
	}
	position := s.positionLocked(key.workspaceID)
	ahead, behind := position, len(s.waiting)-position-1
	if position < 0 {
		ahead, behind = len(s.waiting), 0
	}
	got = min(wanted, s.perServer-s.total-ahead)
	if got > 0 {
		// Each workspace behind keeps a slot, when there is more than one.
		got = min(got, max(1, s.perServer-s.total-ahead-behind))
	}
	if got <= 0 {
		if position < 0 {
			s.waiting, position = append(s.waiting, waiter{workspaceID: key.workspaceID}), len(s.waiting)
		}
		s.waiting[position].refused = true
		return 0, true
	}
	s.total += got
	s.byWorkspace[key.workspaceID] += got
	s.byIntegration[key] += got
	return got, false
}

// release gives slots back, and returns the workspace to wake for them, or "".
func (s *slots) release(key slotKey, count int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total -= count
	if s.byWorkspace[key.workspaceID] -= count; s.byWorkspace[key.workspaceID] == 0 {
		delete(s.byWorkspace, key.workspaceID)
	}
	if s.byIntegration[key] -= count; s.byIntegration[key] == 0 {
		delete(s.byIntegration, key)
	}
	return s.nextLocked()
}

// nextLocked returns the workspace that has waited the longest when there is a slot for it, unless
// it was woken since it was refused: it looks, then takes the slot or leaves the queue.
func (s *slots) nextLocked() string {
	if len(s.waiting) == 0 || s.total >= s.perServer || !s.waiting[0].refused {
		return ""
	}
	s.waiting[0].refused = false
	return s.waiting[0].workspaceID
}

func (s *slots) positionLocked(workspaceID string) int {
	return slices.IndexFunc(s.waiting, func(w waiter) bool { return w.workspaceID == workspaceID })
}

// isWaiting reports whether a workspace waits for the server to have room.
func (s *slots) isWaiting(workspaceID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.positionLocked(workspaceID) >= 0
}

// leave takes a workspace out of the queue: it was served, or it no longer waits for a slot. It
// returns the workspace to wake now, or "".
func (s *slots) leave(workspaceID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.positionLocked(workspaceID); i >= 0 {
		s.waiting = slices.Delete(s.waiting, i, i+1)
	}
	return s.nextLocked()
}

// transactionalPerMarketing is how many transactional emails leave for one marketing email,
// when both wait for the same integration.
const transactionalPerMarketing = 2

// shareSlots splits count slots between the two roles. run is how many transactional emails
// left since the last marketing one.
func shareSlots(count, run int) (transactional, marketing int) {
	for ; count > 0; count-- {
		if run < transactionalPerMarketing {
			transactional, run = transactional+1, run+1
		} else {
			marketing, run = marketing+1, 0
		}
	}
	return transactional, marketing
}

// runAfter returns the next value of run, once these emails were claimed.
func runAfter(run, transactional, marketing int) int {
	switch {
	case transactional == 0 && marketing == 0:
		return run
	case marketing == 0:
		return min(run+transactional, transactionalPerMarketing)
	case transactional == 0:
		return 0
	}
	for left := transactional + marketing; left > 0; left-- {
		if run < transactionalPerMarketing {
			run++
		} else {
			run = 0
		}
	}
	return run
}
