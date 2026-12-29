package decision

import "slices"

// PlacesLeadingTo returns the places of a chain from which a request ends up at target: a
// request looks for the first ready integration from its own place on, and goes on from the
// first one after the last. target itself does not have to be ready: a circuit breaker that can
// be probed is not, and still takes one request.
func PlacesLeadingTo(target int, ready []bool) []int {
	if target < 0 || target >= len(ready) {
		return nil
	}
	places := []int{target}
	for back := 1; back < len(ready); back++ {
		place := (target - back + len(ready)) % len(ready)
		if ready[place] {
			break
		}
		places = append(places, place)
	}
	slices.Sort(places)
	return places
}

// NextPlace returns where in the chain an email goes after the integration at place refused it,
// and whether it can go now: only when an integration further down is ready. After the last
// one, the email waits before it starts again from the first.
func NextPlace(place int, ready []bool) (next int, now bool) {
	if place < 0 || place >= len(ready) {
		return 0, false
	}
	for next := place + 1; next < len(ready); next++ {
		if ready[next] {
			return next, true
		}
	}
	return (place + 1) % len(ready), false
}

// ChainDown reports whether no integration of a chain is ready. An empty chain is not down:
// its role has nothing to send with.
func ChainDown(ready []bool) bool {
	return len(ready) > 0 && !slices.Contains(ready, true)
}
