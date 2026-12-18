package upstream

import "testing"

// Ordinary retries share a repair budget even if the provider is reselected.
func TestRepairBudget(t *testing.T) {
	var b RepairBudget
	for _, id := range []int64{11, 12} {
		for _, kind := range []RepairKind{RepairCredentials, RepairSignature, RepairToolHistory, RepairThinkingBudget, RepairEndpoint, RepairCredits} {
			if !TakeRepair(b.Bind(t.Context(), id), kind) || TakeRepair(b.Bind(t.Context(), id), kind) {
				t.Fatalf("repair limit for provider %d kind %d", id, kind)
			}
		}
	}
}
