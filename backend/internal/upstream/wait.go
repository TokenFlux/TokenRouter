package upstream

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// wait.go reads the retry deadline a provider supplies in Retry-After.

// RetryAfterResetTime interprets Retry-After as positive finite seconds or a
// future HTTP date relative to now. Invalid, nonpositive, and duration-sized
// overflow values return nil; numeric fractions convert to nanoseconds with
// fractional nanoseconds truncated.
func RetryAfterResetTime(headers http.Header, now time.Time) *time.Time {
	raw := strings.TrimSpace(headers.Get("Retry-After"))
	if seconds, err := strconv.ParseFloat(raw, 64); err == nil {
		if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 || seconds >= float64(math.MaxInt64)/float64(time.Second) {
			return nil
		}
		// Convert the finite seconds delay to nanoseconds after the
		// range check; fractional nanoseconds truncate when forming the
		// duration used by cooldown consumers.
		reset := now.Add(time.Duration(seconds * float64(time.Second)))
		return &reset
	}
	if reset, err := http.ParseTime(raw); err == nil && reset.After(now) {
		return &reset
	}
	return nil
}
