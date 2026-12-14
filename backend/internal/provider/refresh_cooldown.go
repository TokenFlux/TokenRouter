package provider

import (
	"time"
)

// refresh_cooldown.go captures credential identity and temporary pause fields
// for conditional refresh cleanup.
// Successful refresh may clear a temporary pause that was observed before the
// exchange. Capturing its deadline and reason alongside authentication identity
// lets storage leave a newer administrator pause in place, even when the
// provider ID still matches.

// RefreshCooldownVersion carries the observed identity and temporary window
// required for conditional recovery.
type RefreshCooldownVersion struct {
	CredentialVersion // observed credential comparison state
	// Until and Reason identify the exact pause observed before cleanup.
	// Storage compares both alongside authentication identity, and a changed
	// window makes post actions suppress publication of their stale record.
	Until  *time.Time // detached observed pause deadline
	Reason string     // observed temporary pause reason
}

// ObserveRefreshCooldown captures identity and the
// current temporary pause for conditional cleanup. Nil input yields a zero
// version; copied pointers and supported credential containers detach the
// observation from later updates.
func ObserveRefreshCooldown(value *Record) RefreshCooldownVersion {
	if value == nil {
		return RefreshCooldownVersion{}
	}
	return RefreshCooldownVersion{
		CredentialVersion: ObserveCredentialVersion(value),
		Until:             clonePointer(value.TempUnschedulableUntil), Reason: value.TempUnschedulableReason,
	}
}
