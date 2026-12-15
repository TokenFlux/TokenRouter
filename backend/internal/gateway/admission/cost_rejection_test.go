package admission

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// cost_rejection_test.go checks compact English amount comparisons and precision.

// TestCostAmounts protects small remainders and avoids rounding both sides
// of a client-facing threshold comparison to the same cent.
func TestCostAmounts(t *testing.T) {
	for _, tc := range []struct {
		estimate, quota float64 // charge and limit in the same units
		cost, available string  // expected unlabelled decimals
	}{
		{12.5, 10, "12.50", "10.00"},
		{10, 0.035, "10.00", "0.035"},
		{1.001, 1.0001, "1.001", "1.0001"},
		{0.00000000001, 0, "0.00000000001", "0.00"},
		{0.50, 0.034999999999999, "0.50", "0.035"},
	} {
		cost, available := costAmounts(tc.estimate, tc.quota, "  Points  ")
		require.Equal(t, tc.cost+" Points", cost)
		require.Equal(t, tc.available+" Points", available)
	}
}

// TestChatCostCloseReason protects the end of the message from the gateway's
// 120-byte WebSocket close reason limit.
func TestChatCostCloseReason(t *testing.T) {
	for _, code := range []string{"request_cost_limit_exceeded", "concurrent_quota_exceeded", "insufficient_estimated_quota", "insufficient_subscription_quota"} {
		denial := ChatCostRejection{Code: code, Message: strings.Repeat("积分", 100)}
		require.LessOrEqual(t, len(denial.CloseReason()), 120)
		require.Equal(t, code+". No charges were incurred.", denial.CloseReason())
	}
}
