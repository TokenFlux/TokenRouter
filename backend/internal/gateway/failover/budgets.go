package failover

// A second first-output failure cannot trigger another replay.
const FirstOutputTimeoutMaxSwitches = 1

// FirstOutputExhausted consumes one eligible first-output switch and reports
// exhaustion on the next eligible call. Ineligible failures and nil counters
// return false unchanged; the caller owns request-local counter serialization.
func FirstOutputExhausted(eligible bool, switches *int) bool {
	if !eligible || switches == nil {
		return false
	}
	if *switches >= FirstOutputTimeoutMaxSwitches {
		return true
	}
	*switches++
	return false
}
