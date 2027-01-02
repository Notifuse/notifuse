package decision

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// readiness returns every combination of ready integrations for a chain of a length.
func readiness(length int) [][]bool {
	var all [][]bool
	for bits := 0; bits < 1<<length; bits++ {
		ready := make([]bool, length)
		for i := range ready {
			ready[i] = bits&(1<<i) != 0
		}
		all = append(all, ready)
	}
	return all
}

func TestEveryPlaceLeadsToTheFirstReadyIntegration(t *testing.T) {
	for length := 1; length <= 1+MaxFallbacks; length++ {
		for _, ready := range readiness(length) {
			leadsTo := map[int][]int{}
			for target := range ready {
				if ready[target] {
					for _, start := range PlacesLeadingTo(target, ready) {
						leadsTo[start] = append(leadsTo[start], target)
					}
				}
			}
			for start := range ready {
				var want []int
				for step := range ready {
					if place := (start + step) % length; ready[place] {
						want = []int{place}
						break
					}
				}
				assert.Equal(t, want, leadsTo[start], "from %d with %v", start, ready)
			}
		}
	}
}

func TestStoppedIntegrationIsReachedByTheEmailsThatCannotStopBefore(t *testing.T) {
	assert.Equal(t, []int{0}, PlacesLeadingTo(0, []bool{false, true}), "a new email tests the primary integration")
	assert.Equal(t, []int{0, 2}, PlacesLeadingTo(0, []bool{false, true, false}))
	assert.Equal(t, []int{0, 1}, PlacesLeadingTo(1, []bool{false, false}))
	assert.Empty(t, PlacesLeadingTo(2, []bool{true, true}))
	assert.Empty(t, PlacesLeadingTo(-1, []bool{true}))
}

func TestNextPlaceNeverSkipsAReadyIntegration(t *testing.T) {
	for length := 1; length <= 1+MaxFallbacks; length++ {
		for _, ready := range readiness(length) {
			for place := range ready {
				next, now := NextPlace(place, ready)
				wantNext, wantNow := (place+1)%length, false
				for further := place + 1; further < length; further++ {
					if ready[further] {
						wantNext, wantNow = further, true
						break
					}
				}
				assert.Equal(t, wantNext, next, "after %d with %v", place, ready)
				assert.Equal(t, wantNow, now, "after %d with %v", place, ready)
			}
		}
	}
	for _, place := range []int{-1, 2} {
		next, now := NextPlace(place, []bool{true, true})
		assert.Equal(t, 0, next)
		assert.False(t, now)
	}
}

func TestChainDown(t *testing.T) {
	assert.False(t, ChainDown(nil))
	assert.True(t, ChainDown([]bool{false, false}))
	assert.False(t, ChainDown([]bool{false, true}))
}
