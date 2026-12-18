package realtime

import (
	"time"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// audio_usage.go meters sessions with confirmed audio activity.

// RealtimeAudioUsage returns realtime audio units in elapsed minutes when
// audio was observed and elapsed is positive. Otherwise it returns nil so
// completion can omit audio usage with no measured billable interval.
func RealtimeAudioUsage(elapsed time.Duration, audioObserved bool) *protocol.AudioUsage {
	if !audioObserved || elapsed <= 0 {
		return nil
	}
	// Convert the measured elapsed duration to minute-based audio units.
	return &protocol.AudioUsage{Mode: "realtime", DurationOrUnits: elapsed.Minutes()}
}
