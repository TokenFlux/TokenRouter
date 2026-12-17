package routing

import (
	"context"
	"fmt"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// group_admin_rules.go validates group fallbacks and normalizes stored
// reasoning policies and legacy protocol flags for administration.

// ValidateUnavailableFallbackGroup requires an existing active
// unavailable-fallback target and rejects the source group itself. Pass zero
// for a group being created; platform is retained in the signature but does not
// constrain the target.
func (s *GroupAdmin) ValidateUnavailableFallbackGroup(ctx context.Context, currentGroupID int64, platform string, fallbackGroupID int64) error {
	if currentGroupID > 0 && currentGroupID == fallbackGroupID {
		return fmt.Errorf("cannot set self as unavailable fallback group")
	}
	fallbackGroup, err := s.groupRepo.GetByIDLite(ctx, fallbackGroupID)
	if err != nil {
		return fmt.Errorf("unavailable fallback group not found: %w", err)
	}
	if !fallbackGroup.IsActive() {
		return fmt.Errorf("unavailable fallback group must be active")
	}
	return nil
}

// SanitizeGroupReasoningEffortPolicy normalizes stored effort caps and mappings
// in place using the OpenAI effort vocabulary. Nil groups are ignored; invalid
// caps are cleared, invalid mapping collections become empty, and unsupported
// over-limit actions select downgrade.
func SanitizeGroupReasoningEffortPolicy(group *Group) {
	if group == nil {
		return
	}
	maxEffort, maxErr := NormalizeMaxReasoningEffortForPlatform(PlatformOpenAI, group.MaxReasoningEffort)
	mappings, mappingsErr := NormalizeReasoningEffortMappings(PlatformOpenAI, group.ReasoningEffortMappings)
	// Invalid saved caps and mapping collections are cleared independently so one
	// unusable control does not erase another valid reasoning setting on the
	// group.
	if maxErr != nil {
		maxEffort = ""
	}
	if mappingsErr != nil {
		mappings = []ReasoningEffortMapping{}
	}
	overLimit := NormalizeMaxReasoningEffortOverLimit(group.MaxReasoningEffortOverLimit)
	// Unrecognized saved actions use downgrade, matching the administrative
	// default that caps excessive effort instead of introducing a rejection
	// policy.
	if overLimit == "" {
		overLimit = ReasoningEffortOverLimitDowngrade
	}
	group.MaxReasoningEffort = maxEffort
	group.MaxReasoningEffortOverLimit = overLimit
	group.ReasoningEffortMappings = mappings
}

// SanitizeGroupMessagesDispatchFields updates the legacy Messages flag from
// authoritative protocol admission. Nil groups are ignored, and
// DefaultMappedModel remains stored separately so this compatibility mirror
// cannot change a configured model mapping.
func SanitizeGroupMessagesDispatchFields(g *Group) {
	if g == nil {
		return
	}

	// Synchronize the compatibility mirror before GroupAdmin returns a group;
	// request admission consults AllowedProtocols, so this field follows that
	// authoritative selection.
	g.AllowMessagesDispatch = g.AllowsClientProtocol(protocol.ProtocolAnthropicMessages)
}
