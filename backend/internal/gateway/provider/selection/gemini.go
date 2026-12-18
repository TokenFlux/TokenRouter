package selection

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// gemini.go checks Google quota and selects credentials for AI Studio metadata.

func (s *Gemini) passesQuotaPrecheck(ctx context.Context, provider *gatewayprovider.ExecutionProvider, requestedModel string) bool {
	if s.quotaPrecheck == nil || requestedModel == "" {
		return true
	}

	ok, err := s.quotaPrecheck.PreCheckUsage(ctx, gatewayprovider.ExecutionRecord(provider), requestedModel)
	if err != nil {
		logging.LegacyPrintf("gateway.gemini", "[Gemini PreCheck] Provider %d precheck error: %v", provider.Record.ID, err)
	}
	return ok
}

// groupUsesAdvancedScheduler resolves the final group's mode from valid
// context, a full snapshot-bound read, or a lightweight reader. Missing
// selectors, invalid IDs, or unavailable reads return false; forcing a platform
// does not change the group's mode.
func (s *Gemini) groupUsesAdvancedScheduler(ctx context.Context, groupID *int64) bool {
	if s == nil || groupID == nil || *groupID <= 0 {
		return false
	}
	if group, ok := requeststate.GroupFromContext(ctx); ok && routing.IsGroupContextValid(group) && group.ID == *groupID {
		return group.UsesAdvancedScheduler()
	}
	if s.schedulerSnapshot != nil {
		// A snapshot-bound full group read can fail independently of admission.
		// Continue to the lightweight reader before deciding that advanced mode is unavailable.
		if group, err := s.readSchedulingGroup(ctx, *groupID); err == nil && group != nil {
			return group.UsesAdvancedScheduler()
		}
	}
	if s.groupRepo == nil {
		return false
	}
	// A failed lightweight read cannot establish the group's advanced mode. The
	// false result leaves this request on the auxiliary entry's basic ordering.
	group, err := s.groupRepo.GetByIDLite(ctx, *groupID)
	return err == nil && group != nil && group.UsesAdvancedScheduler()
}

// advancedSchedulerStats returns the bound feedback store or creates one when
// absent. Nil selectors return nil; callers using lazy initialization arrange
// the first call before concurrent access because this store assignment is
// unsynchronized.
func (s *Gemini) advancedSchedulerStats() *schedulercore.RuntimeStats {
	if s == nil {
		return nil
	}
	if s.advancedProviderStats == nil {
		s.advancedProviderStats = schedulercore.NewRuntimeStats(time.Now)
	}
	return s.advancedProviderStats
}

// advancedSchedulerEffectiveSettingsForRequest delegates global settings and
// final-group overrides to Parameters. Nil context uses Background, and
// unavailable or basic groups contribute empty overrides so inherited process
// and runtime settings remain effective.
func (s *Gemini) advancedSchedulerEffectiveSettingsForRequest(ctx context.Context, id *int64) policy.EffectiveSettings {
	if ctx == nil {
		ctx = context.Background()
	}
	group := schedulerRequestGroup(ctx, id, s.schedulerSnapshot != nil, s.readSchedulingGroup)
	return s.schedulerParameters.Effective(ctx, schedulerGroupOverrides(group))
}

// selectAdvancedGeminiProvider returns the first weighted Top-K target among
// the supplied eligible providers. Empty eligible input or an empty selection
// order returns nil, leaving the caller's basic or no-provider handling
// available.
//
// The score input combines the group's Top-K and sticky-weight option with an
// optional session binding and shared performance observations. A separate
// pointer map associates each scored record with its source target. This path
// supplies no load map and acquires no slot; hard eligibility is the caller's
// responsibility before scoring.
func (s *Gemini) selectAdvancedGeminiProvider(
	ctx context.Context,
	groupID *int64,

	eligible []*gatewayprovider.ExecutionProvider,
	settings policy.EffectiveSettings,
) *gatewayprovider.ExecutionProvider {
	if len(eligible) == 0 {
		return nil
	}
	requestedModel := ""
	if reqInput, ok := ctx.Value(selectionRequestKey{}).(selectionRequest); ok {
		requestedModel = reqInput.model
	}
	input := schedulercore.ScoreInput{
		GroupID: groupID,

		RequestedModel: requestedModel,

		StickyWeighted: settings.StickyWeightedEnabled,
		TopK:           settings.TopK,
		PriorityMode:   settings.PriorityMode,
		BaseWeightSum:  settings.Weights.BaseWeightSum(),
	}
	// Scored metadata needs its associated execution target after ordering. Use
	// each created score object's pointer as the lookup key for this selection.
	values := make([]*schedulercore.ScoreProvider, len(eligible))
	source := make(map[*schedulercore.ScoreProvider]*gatewayprovider.ExecutionProvider, len(eligible))
	for i, value := range eligible {
		if value == nil {
			continue
		}
		values[i] = &schedulercore.ScoreProvider{
			ID:               value.Record.ID,
			Platform:         value.Record.Platform,
			Priority:         value.Record.Priority,
			MaxConcurrency:   value.Record.Concurrency,
			FeedbackModel:    gatewayprovider.ExecutionModelPolicy(value).WithContext(ctx).CanonicalSchedulingModel(requestedModel),
			SessionWindowEnd: value.Record.SessionWindowEnd,
		}
		source[values[i]] = value
	}
	candidates, _ := schedulercore.ScoreCandidates(values, nil, s.advancedSchedulerStats(), settings.Weights, input, time.Now())
	selectionOrder := schedulercore.BuildSelectionOrder(candidates, input)
	if len(selectionOrder) == 0 {
		return nil
	}
	return source[selectionOrder[0].Provider]
}

// hydrateSelectedProvider obtains a full target after snapshot selection,
// preferring the repository when available. Nil providers or an absent snapshot
// return the input; read errors propagate and missing targets return
// ErrNoAvailableProviders.
//
// Captured selection inputs constrain the later record's group membership,
// model scheduling, and model support. A final group already present in context
// takes precedence over the initially captured group pointer for that check.
// The supplied model is retained for provider policy, preventing changed
// full-record eligibility from being hidden by the lightweight candidate.
func (s *Gemini) hydrateSelectedProvider(ctx context.Context, provider *gatewayprovider.ExecutionProvider) (*gatewayprovider.ExecutionProvider, error) {
	if provider == nil || s.schedulerSnapshot == nil {
		return provider, nil
	}
	var hydrated *gatewayprovider.ExecutionProvider
	var err error
	if s.providerRepo != nil {
		hydrated, err = s.providerRepo.GetByID(ctx, provider.Record.ID)
	} else {
		hydrated, err = readSnapshotProvider(ctx, s.schedulerSnapshot, provider.Record.ID)
	}
	if err != nil {
		return nil, err
	}
	if hydrated == nil {
		return nil, schedulercore.ErrNoAvailableProviders
	}
	if input, ok := ctx.Value(selectionRequestKey{}).(selectionRequest); ok {
		groupID := input.groupID
		if group, ok := requeststate.GroupFromContext(ctx); ok && group != nil {
			groupID = &group.ID
		}
		model := input.model
		policy := gatewayprovider.ExecutionModelPolicy(hydrated)
		if !openAIStickyProviderMatchesGroup(hydrated, groupID) || !policy.Schedulable(ctx, model) || !policy.Supports(ctx, model) {
			return nil, schedulercore.ErrNoAvailableProviders
		}
	}
	return hydrated, nil
}

// listSchedulableProvidersOnce reads the positive group's candidates through
// snapshots or the configured repository. Empty platform queries the known
// platform set, while absent or nonpositive group IDs return nil without
// querying providers.
func (s *Gemini) listSchedulableProvidersOnce(ctx context.Context, groupID *int64, platform string, hasForcePlatform bool) ([]gatewayprovider.ExecutionProvider, error) {
	if groupID == nil || *groupID <= 0 {
		return nil, nil
	}
	if s.schedulerSnapshot != nil {
		providers, _, err := readSnapshotProviders(ctx, s.schedulerSnapshot, groupID, platform, hasForcePlatform)
		return providers, err
	}
	if platform == "" {
		return s.providerRepo.ListSchedulableByGroupIDAndPlatforms(ctx, *groupID, capability.ProviderPlatforms())
	}
	return s.providerRepo.ListSchedulableByGroupIDAndPlatform(ctx, *groupID, platform)
}

// HasAntigravityProviders reports whether the group has any schedulable
// Antigravity candidates in its configured source. Candidate read failures
// propagate, while absent groups or empty platform pools return false.
func (s *Gemini) HasAntigravityProviders(ctx context.Context, groupID *int64) (bool, error) {
	providers, err := s.listSchedulableProvidersOnce(ctx, groupID, capability.PlatformAntigravity, false)
	if err != nil {
		return false, err
	}
	return len(providers) > 0, nil
}

// SelectProviderForAIStudioEndpoints chooses a group-bound Gemini target for
// auxiliary AI Studio endpoints. Admission is validated before reading
// candidates, and an empty pool returns an error rather than a target.
//
// Credential rank prefers a populated API key, projectless OAuth, AI Studio
// OAuth, then other OAuth. Equal ranks compare provider priority and last-use
// time, with never-used OAuth resolving a remaining type tie. Advanced mode
// scores only the best rank below the sentinel rank; when scoring has no
// result, the basic choice remains for hydration. Sentinel-rank records can
// still be the basic choice when the entire pool has that rank.
func (s *Gemini) SelectProviderForAIStudioEndpoints(ctx context.Context, groupID *int64) (*gatewayprovider.ExecutionProvider, error) {
	var read func(context.Context, int64) (*routing.Group, error)
	if s.groupRepo != nil {
		read = s.groupRepo.GetByIDLite
	}
	current, groupErr := currentSelectionGroup(ctx, groupID, read)
	if groupErr != nil {
		return nil, groupErr
	}
	if current != nil {
		ctx = requeststate.WithGroup(ctx, current)
	}
	if group, ok := s.resolveAdvancedSchedulerGroup(ctx, groupID); ok {
		ctx = requeststate.WithGroup(ctx, group)
	}
	providers, err := s.listSchedulableProvidersOnce(ctx, groupID, capability.PlatformGemini, true)
	if err != nil {
		return nil, fmt.Errorf("query providers failed: %w", err)
	}
	if len(providers) == 0 {
		return nil, errors.New("no available Gemini providers")
	}

	// Rank 999 excludes this class from advanced refinement, while basic ordering
	// can still return it when all candidates have that credential rank.
	rank := func(a *gatewayprovider.ExecutionProvider) int {
		if a == nil {
			return 999
		}
		switch a.Record.Type {
		case capability.ProviderTypeAPIKey:
			if strings.TrimSpace(a.View().GetCredential("api_key")) != "" {
				return 0
			}
			return 9
		case capability.ProviderTypeOAuth:
			if strings.TrimSpace(a.View().GetCredential("project_id")) == "" {
				return 1
			}
			if strings.TrimSpace(a.View().GetCredential("oauth_type")) == "ai_studio" {
				return 2
			}

			return 3
		case capability.ProviderTypeServiceAccount:

			return 999
		default:
			return 10
		}
	}

	var selected *gatewayprovider.ExecutionProvider
	for i := range providers {
		acc := &providers[i]
		if selected == nil {
			selected = acc
			continue
		}

		// AI Studio endpoint compatibility ranks credentials ahead of use history.
		// Compare priority and recency only within the same credential rank for this pool.
		r1, r2 := rank(acc), rank(selected)
		if r1 < r2 {
			selected = acc
			continue
		}
		if r1 > r2 {
			continue
		}

		if acc.Record.Priority < selected.Record.Priority {
			selected = acc
		} else if acc.Record.Priority == selected.Record.Priority {
			switch {
			case acc.Record.LastUsedAt == nil && selected.Record.LastUsedAt != nil:
				selected = acc
			case acc.Record.LastUsedAt != nil && selected.Record.LastUsedAt == nil:

			case acc.Record.LastUsedAt == nil && selected.Record.LastUsedAt == nil:
				if acc.Record.Type == capability.ProviderTypeOAuth && selected.Record.Type != capability.ProviderTypeOAuth {
					selected = acc
				}
			default:
				if acc.Record.LastUsedAt.Before(*selected.Record.LastUsedAt) {
					selected = acc
				}
			}
		}
	}

	if selected == nil {
		return nil, errors.New("no available Gemini providers")
	}

	// Advanced scores refine candidates in the best credential rank. Keep the
	// basic choice if scoring cannot supply a target, so hydration still has its candidate.
	if s.groupUsesAdvancedScheduler(ctx, groupID) {
		bestRank := rank(selected)
		if bestRank < 999 {
			eligible := make([]*gatewayprovider.ExecutionProvider, 0, len(providers))
			for i := range providers {
				provider := &providers[i]
				if rank(provider) == bestRank {
					eligible = append(eligible, provider)
				}
			}
			if advanced := s.selectAdvancedGeminiProvider(
				ctx,
				groupID,

				eligible,
				s.advancedSchedulerEffectiveSettingsForRequest(ctx, groupID),
			); advanced != nil {
				selected = advanced
			}
		}
	}
	return s.hydrateSelectedProvider(ctx, selected)
}

// resolveAdvancedSchedulerGroup obtains the final group for Gemini auxiliary
// entry points. Valid matching context wins, then full snapshot-bound reads and
// lightweight repository reads are tried; unavailable or failed lookups return
// false.
func (s *Gemini) resolveAdvancedSchedulerGroup(ctx context.Context, groupID *int64) (*routing.Group, bool) {
	if s == nil || groupID == nil || *groupID <= 0 {
		return nil, false
	}
	if group, ok := requeststate.GroupFromContext(ctx); ok && routing.IsGroupContextValid(group) && group.ID == *groupID {
		return group, true
	}
	if s.schedulerSnapshot != nil {
		// A snapshot-bound full group read can fail independently of admission.
		// Continue to the lightweight reader before deciding that advanced mode is unavailable.
		if group, err := s.readSchedulingGroup(ctx, *groupID); err == nil && group != nil {
			return group, true
		}
	}
	if s.groupRepo == nil {
		return nil, false
	}
	// Auxiliary preparation accepts group data only after a successful read. A
	// false result keeps the caller from installing this returned record as its request group.
	group, err := s.groupRepo.GetByIDLite(ctx, *groupID)
	return group, err == nil && group != nil
}

// readSchedulingGroup reads the full group settings used by Gemini advanced
// mode. An absent group repository returns nil without error so optional
// group-setting resolution can use its missing-group behavior.
func (s *Gemini) readSchedulingGroup(ctx context.Context, id int64) (*routing.Group, error) {
	if s.groupRepo == nil {
		return nil, nil
	}
	return s.groupRepo.GetByID(ctx, id)
}
