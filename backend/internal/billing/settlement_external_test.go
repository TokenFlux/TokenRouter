package billing_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// settlement_external_test.go checks immutable financial action identities.

// creativeTestReference builds a task funding reference with a stable hold
// request identifier for capture planning and fingerprint unit tests.
func creativeTestReference(id string) billing.TaskReference {
	return billing.TaskReference{
		Scope:            "creative",
		ID:               id,
		ReserveRequestID: "creative_hold:" + id,
	}
}

// TestTaskHoldFingerprintIgnoresMutableAllowanceState fingerprints a
// task before and after setting its allowance flag. Clearing and
// rebuilding the digest must retain the same identity for these unchanged
// funding facts.
func TestTaskHoldFingerprintIgnoresMutableAllowanceState(t *testing.T) {
	command := &billing.TaskFundsCommand{
		UserID:      1,
		ActorUserID: 2,
		APIKeyID:    3,

		HoldAmount:   1,
		ActualAmount: 0.4,
		ReservedAt:   time.Date(2026, 7, 27, 12, 0, 0, 0, time.UTC),
		Task:         creativeTestReference("crun_fingerprint"),
	}
	command.Normalize()
	initialFingerprint := command.RequestFingerprint

	// Change the mutable allowance marker and clear its prior digest together, so
	// the next Normalize actually recomputes identity from the otherwise
	// unchanged funding facts.
	command.AllowanceReserved = true
	command.RequestFingerprint = ""
	command.Normalize()
	require.Equal(t, initialFingerprint, command.RequestFingerprint)
}

// TestTaskIdentityIncludesPolicy verifies that a mutation of a reused
// command cannot accidentally match the previous financial action.
func TestTaskIdentityIncludesPolicy(t *testing.T) {
	c := billing.TaskFundsCommand{UserID: 1, APIKeyID: 2, GroupID: new(int64(4)), Task: creativeTestReference("r"), RequestID: "capture", BaseAmountUSD: 3, ActualBaseAmountUSD: 4}
	c.Normalize()
	initial := c.RequestFingerprint
	c.AllowanceReserved = true
	c.BalanceHoldAmount = 2
	c.Normalize()
	require.Equal(t, initial, c.RequestFingerprint)
	c.GroupID = new(int64(5))
	c.Normalize()
	require.NotEqual(t, initial, c.RequestFingerprint)
}
