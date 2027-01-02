package decision

import (
	"math"
	"time"
)

// NoCap is what is left of a cap that does not exist.
const NoCap = math.MaxInt64

// capUsageKept is how long what an integration sent is kept before it is read again.
const capUsageKept = 30 * time.Second

// MonthStart returns when the month of now began in a time zone, at the start of its hour in
// UTC: sends are counted by hours of UTC. In a zone half an hour off, the first count holds
// half an hour of the previous month.
func MonthStart(now time.Time, zone *time.Location) time.Time {
	local := now.In(zone)
	return time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, zone).UTC().Truncate(time.Hour)
}

// CapRemaining returns how many emails may still leave before a cap, never less than 0, or
// NoCap.
func CapRemaining(usage CapUsage) int64 {
	remaining := int64(NoCap)
	if usage.Cap24h > 0 {
		remaining = min(remaining, usage.Cap24h-usage.Sent24h)
	}
	if usage.CapMonth > 0 {
		remaining = min(remaining, usage.CapMonth-usage.SentMonth)
	}
	return max(remaining, 0)
}

// CapUsageStale reports whether what an integration sent has to be read again: it is old, or
// what is left could be sent before it is.
func CapUsageStale(age time.Duration, remaining, rateMilliPerSec int64) bool {
	return age >= capUsageKept || age < 0 || float64(remaining) <= float64(rateMilliPerSec)/1000*capUsageKept.Seconds()
}
