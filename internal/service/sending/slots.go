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
	waiting       []string
}

// slotKey is an integration of a workspace.
type slotKey struct{ workspaceID, integrationID string }

func newSlots(perWorkspace, perServer int) *slots {
	return &slots{perWorkspace: perWorkspace, perServer: perServer, byWorkspace: map[string]int{}, byIntegration: map[slotKey]int{}}
}

// take reserves up to perIntegration slots on an integration, and returns how many it got.
func (s *slots) take(key slotKey, perIntegration int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	wanted := min(perIntegration-s.byIntegration[key], s.perWorkspace-s.byWorkspace[key.workspaceID])
	if wanted <= 0 {
		return 0
	}
	position := slices.Index(s.waiting, key.workspaceID)
	ahead, behind := position, len(s.waiting)-position-1
	if position < 0 {
		ahead, behind = len(s.waiting), 0
	}
	got := min(wanted, s.perServer-s.total-ahead)
	if got > 0 {
		// Each workspace behind keeps a slot, when there is more than one.
		got = min(got, max(1, s.perServer-s.total-ahead-behind))
	}
	if got <= 0 {
		if position < 0 {
			s.waiting = append(s.waiting, key.workspaceID)
		}
		return 0
	}
	s.leaveLocked(key.workspaceID)
	s.total += got
	s.byWorkspace[key.workspaceID] += got
	s.byIntegration[key] += got
	return got
}

// release gives slots back, and returns the workspace that has waited the longest, or "".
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
	if len(s.waiting) == 0 {
		return ""
	}
	return s.waiting[0]
}

// isWaiting reports whether a workspace waits for the server to have room.
func (s *slots) isWaiting(workspaceID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.waiting, workspaceID)
}

// leave takes a workspace out of the queue.
func (s *slots) leave(workspaceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leaveLocked(workspaceID)
}

func (s *slots) leaveLocked(workspaceID string) {
	if i := slices.Index(s.waiting, workspaceID); i >= 0 {
		s.waiting = slices.Delete(s.waiting, i, i+1)
	}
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
