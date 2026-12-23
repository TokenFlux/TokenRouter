package selection

import (
	"context"
	"errors"
	"slices"
	"sync"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// candidate_policy.go evaluates compatible provider candidates against request
// policy, final-route output capabilities, and platform quota constraints.
// Compatible candidates need both their protocol route and the request's
// admitted group to remain eligible. The candidate context records a sticky
// provider so Anthropic window-cost and RPM checks can apply their sticky
// allowances consistently during fresh and database rechecks. Image requests
// resolve provider mapping and protocol before checking output. Responses tool
// identities travel with the request and are checked for each candidate in both
// compatible and generic scheduling.
//
// Group model-routing preferences temporarily narrow the candidate pool within
// the same group. Generic quota, scheduling thresholds, and Gemini local quota
// checks then contribute platform-specific rejection reasons. A separate
// captured selection request lets hydration validate the group and model
// against the later full record, keeping lightweight candidate state from
// deciding execution eligibility by itself.

// Chat-tool observation stages follow increasingly authoritative provider
// reads, from the ranking snapshot through the final database recheck.
const (
	chatToolRanked chatToolCheckStage = iota
	chatToolFresh
	chatToolRechecked
)

// capabilitySelectionState retains capability outcomes across candidate attempts.
// Its mutex protects diagnostics across candidate checks. A supported route
// leaves transient selection errors authoritative. Chat tracks the current
// outcome for each provider so a replaced record cannot establish support.
type capabilitySelectionState struct {
	// mu protects supported, err and chatTools across candidate checks. For
	// attribute checks, a supported route leaves availability errors in place.
	// Otherwise err retains the most informative local capability failure.
	mu        sync.Mutex // candidate observation lock
	supported bool       // observed capability-qualified route
	err       error      // retained local capability failure
	// chatTools keeps one outcome per provider. A fresh or database check can
	// supersede a snapshot observation without affecting other candidates.
	chatTools map[int64]chatToolObservation
}

// chatToolCheckStage orders observations from ranking through final revalidation.
type chatToolCheckStage uint8

// chatToolObservation records whether one candidate passed ordinary eligibility
// and the error, if any, from applying its Chat function-tool policy.
type chatToolObservation struct {
	// stage orders records for one provider. qualified controls whether its
	// err participates in diagnosis. For a qualified route, nil err records
	// a compatible candidate even if capacity later prevents selection.
	stage     chatToolCheckStage // record freshness stage
	qualified bool               // passed ordinary eligibility
	err       error              // native function-tool rejection
}

// capabilitySelectionKey identifies observations shared by one scheduler call.
type capabilitySelectionKey struct{}

type (
	// candidatePolicyKey separates compatible eligibility state from other request
	// context values.
	candidatePolicyKey struct{}
	// preferredProvidersKey stores the group model-routing provider subset for one
	// selection pass.
	preferredProvidersKey struct{}
	// candidatePolicy holds the admitted group and existing session provider for
	// eligibility rechecks.
	candidatePolicy struct {
		// groupID and stickyID describe the same request: the group limits membership,
		// while the sticky provider alone can receive reserved window-cost and RPM capacity.
		// groupID borrows the supplied admitted identifier. Callers keep its value
		// stable while the captured policy is reused for candidate eligibility checks.
		groupID  *int64 // admitted selection group
		stickyID int64  // bound provider identifier
	}
)

type (
	// selectionRequestKey identifies hydration inputs captured by slot-free and
	// load-aware entry points.
	selectionRequestKey struct{}
	// selectionRequest retains group and model inputs for validating a hydrated
	// provider record.
	selectionRequest struct {
		// groupID and model retain the selection inputs until full provider hydration.
		// The later record is checked against their group membership and model eligibility together.
		// groupID borrows the caller's identifier pointer, which stays stable for
		// every hydration check using this captured selection request.
		groupID *int64 // captured request group
		model   string // captured request model
	}
)

// observe records one candidate's capability outcome for the current selection.
// A successful declaration records that the pool contains a capability-qualified
// route, allowing the scheduler to report capacity or later eligibility failure.
// Other candidates can continue recording errors without clearing that evidence.
//
// Configuration-read failures outrank unknown declarations, which outrank known
// rejection. The mutex preserves that priority when candidate checks complete
// concurrently, and the state belongs to one selection.
func (s *capabilitySelectionState) observe(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.supported = true
	} else if s.err == nil || apperror.Reason(err) == "MODEL_ATTRIBUTES_UNAVAILABLE" || apperror.Reason(s.err) == "MODEL_CAPABILITY_UNSUPPORTED" {
		s.err = err
	}
}

// failure returns a local error when no inspected route satisfies the capabilities.
// A supported route leaves capacity, authentication, and protocol diagnostics
// to the scheduler even if other candidates lacked model attributes.
func (s *capabilitySelectionState) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.supported {
		return nil
	}
	return s.err
}

// observeChatTools replaces a candidate's record with evidence from an equally
// or more authoritative check. A current eligibility failure clears earlier
// tool evidence so an unusable route cannot decide the client-facing error.
func (s *capabilitySelectionState) observeChatTools(id int64, observation chatToolObservation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous, ok := s.chatTools[id]; ok && previous.stage > observation.stage {
		return
	}
	if s.chatTools == nil {
		s.chatTools = make(map[int64]chatToolObservation)
	}
	s.chatTools[id] = observation
}

// chatToolFailure reports incompatibility only when a qualified route was
// rejected for function tools and no current qualified route accepted them.
// Availability diagnostics still own failures involving a compatible route.
func (s *capabilitySelectionState) chatToolFailure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var failure error
	for _, candidate := range s.chatTools {
		if !candidate.qualified {
			continue
		}
		if candidate.err == nil {
			return nil
		}
		failure = candidate.err
	}
	return failure
}

// resolveExhaustionError maps pool exhaustion to the most specific recorded
// local capability rejection. Storage or configuration failures remain
// authoritative when no provider was available during native Responses or Chat
// function-tool selection.
func (s *capabilitySelectionState) resolveExhaustionError(ctx context.Context, err error) error {
	if s == nil {
		return err
	}
	if requeststate.ChatFunctionToolsRequired(ctx) && (err == nil || errors.Is(err, schedulercore.ErrNoAvailableProviders)) {
		if failure := s.chatToolFailure(); failure != nil {
			return failure
		}
	}
	if err != nil && (!requeststate.ResponsesFeatures(ctx).Native() || errors.Is(err, schedulercore.ErrNoAvailableProviders)) {
		if local := s.failure(); local != nil {
			return local
		}
	}
	return err
}

// resetChatToolObservation discards older tool evidence before a provider
// recheck. The explicit ineligible outcome remains if that recheck stops at
// a non-tool gate, including a failed provider read.
func resetChatToolObservation(ctx context.Context, id int64, stage chatToolCheckStage) {
	if state, ok := ctx.Value(capabilitySelectionKey{}).(*capabilitySelectionState); ok && requeststate.ChatFunctionToolsRequired(ctx) {
		state.observeChatTools(id, chatToolObservation{stage: stage})
	}
}

// withCandidatePolicy captures group membership and the existing sticky
// provider for eligibility rechecks. The sticky reader's returned ID supplies
// window-cost and RPM reserve eligibility even when the read also reports an
// error; zero selects the ordinary candidate allowance.
func (s *Compatible) withCandidatePolicy(ctx context.Context, groupID *int64, session string) context.Context {
	state := candidatePolicy{groupID: groupID}
	if session != "" && s.cache != nil {
		// Affinity is optional input for candidate eligibility. Retain the sticky
		// reader's identifier and discard its error so reserve checks use the
		// binding value that the reader returned.
		state.stickyID, _ = s.getStickySessionProviderID(ctx, groupID, session)
	}
	return context.WithValue(ctx, candidatePolicyKey{}, state)
}

// candidateEligibilityReason returns the first compatible candidate rejection,
// or an empty string when its checks pass. Protocol and model eligibility run
// first, followed by preferred-provider membership, admitted group membership,
// and final-route output capabilities. CompatibleEligibilityReason already checks account requirements.
//
// The captured sticky provider controls Anthropic window-cost and RPM reserve
// eligibility. Generic quota and scheduling thresholds apply before Gemini's
// local precheck when those selector dependencies exist. Each reason names the
// gate that rejected this candidate so fresh and database checks can reuse the
// same decision inputs.
func (s *Compatible) candidateEligibilityReason(ctx context.Context, value *gatewayadapter.ExecutionProvider, platform, model string, compact bool, required provider.OpenAIEndpointCapability) string {
	if reason := CompatibleEligibilityReason(ctx, value, platform, model, compact, required); reason != "" {
		return reason
	}
	if preferred, configured := ctx.Value(preferredProvidersKey{}).(map[int64]struct{}); configured {
		if _, found := preferred[value.Record.ID]; !found {
			return "model_routing_deferred"
		}
	}
	state, _ := ctx.Value(candidatePolicyKey{}).(candidatePolicy)
	if state.groupID != nil && !openAIStickyProviderMatchesGroup(value, state.groupID) {
		return "group_mismatch"
	}
	if reason := candidateOutputEligibility(ctx, value, model); reason != "" {
		return reason
	}
	if s.generic != nil {
		if !s.generic.isProviderSchedulableForQuota(value) {
			return "quota_exceeded"
		}
		if reason := windowCostAndRPMRejection(ctx, s.generic, value, value.Record.ID == state.stickyID); reason != "" {
			return reason
		}
		if s.generic.isProviderBlockedBySchedulingThreshold(ctx, value) {
			return "scheduling_threshold"
		}
	}
	if s.geminiQuota != nil && value.Record.Platform == capability.PlatformGemini && model != "" {
		ok, err := s.geminiQuota.PreCheckUsage(ctx, gatewayadapter.ExecutionRecord(value), model)
		if err != nil {
			logging.LegacyPrintf("gateway.gemini", "[Gemini PreCheck] Provider %d precheck error: %v", value.Record.ID, err)
		}
		if !ok {
			return "gemini_quota_exhausted"
		}
	}
	return ""
}

// basicCandidateEligibilityReason retains the basic scheduler's ordinary
// checks. A Chat tool observation also needs the group and runtime
// gates that the basic scheduler normally evaluates after this callback.
func (s *Compatible) basicCandidateEligibilityReason(ctx context.Context, value *gatewayadapter.ExecutionProvider, platform, model string, compact bool, required provider.OpenAIEndpointCapability) string {
	reason := s.candidateEligibilityReason(ctx, value, platform, model, compact, required)
	if reason != "" || !requeststate.ChatFunctionToolsRequired(ctx) {
		return reason
	}
	state, _ := ctx.Value(candidatePolicyKey{}).(candidatePolicy)
	if !s.openAIProviderPassesPrivacyRequirement(ctx, state.groupID, value) {
		return "privacy_not_set"
	}
	if s.isOpenAIProviderRequestRuntimeBlocked(ctx, value, model) {
		return "runtime_blocked"
	}
	if s.isOpenAIProxyStreamQuarantined(ctx, value) {
		return "proxy_stream_quarantined"
	}
	return s.chatToolEligibilityReason(ctx, value, state.groupID, model, compact, chatToolRanked)
}

// chatToolEligibilityReason checks the final protocol and provider-mapped model
// after ordinary admission. The upstream whitelist runs on the same record as
// the tool check, including when that record replaces a cached candidate.
// Successful and failed tool checks are recorded only for admitted routes. A
// rejected route is skipped without changing the group's protocol fallback.
// The observation stage identifies the read used by the caller, allowing
// final rechecks to retain precedence over later visits to older snapshots.
func (s *Compatible) chatToolEligibilityReason(ctx context.Context, value *gatewayadapter.ExecutionProvider, groupID *int64, model string, compact bool, stage chatToolCheckStage) string {
	if !requeststate.ChatFunctionToolsRequired(ctx) {
		return ""
	}
	if groupID != nil && s.NeedsUpstreamGroupRestriction(ctx, groupID) && s.UpstreamRoutingModelRestricted(ctx, *groupID, value, model, compact) {
		return "group_upstream_restricted"
	}
	target, err := gatewayadapter.ProviderForProtocolAttempt(ctx, value)
	if err != nil {
		return "protocol_unavailable"
	}
	finalModel := gatewayadapter.ExecutionModelPolicy(target).UpstreamModel(ctx, model)
	err = modelinput.CheckNativeChatFunctionTools(ctx, target, finalModel)
	if state, ok := ctx.Value(capabilitySelectionKey{}).(*capabilitySelectionState); ok {
		state.observeChatTools(value.Record.ID, chatToolObservation{stage: stage, qualified: true, err: err})
	}
	return apperror.Reason(err)
}

// withSelectionRequest captures group and model inputs for later credential
// hydration checks. The group pointer stays attached to this request value;
// callers provide a nonnil context and retain stable input identities.
func withSelectionRequest(ctx context.Context, groupID *int64, model string) context.Context {
	return context.WithValue(ctx, selectionRequestKey{}, selectionRequest{groupID: groupID, model: model})
}

// withCapabilitySelection retains capability diagnostics for one scheduler call.
// Nested preference and protocol retries share the same observations. Independent
// calls start a fresh state so an earlier selection cannot hide later failures.
func withCapabilitySelection(ctx context.Context) (context.Context, *capabilitySelectionState) {
	if state, ok := ctx.Value(capabilitySelectionKey{}).(*capabilitySelectionState); ok {
		return ctx, state
	}
	state := &capabilitySelectionState{}
	return context.WithValue(ctx, capabilitySelectionKey{}, state), state
}

// candidateOutputEligibility validates capabilities on the resolved protocol.
// The supplied model is already group-mapped; provider mapping uses the resolved
// attempt copy. Shared scheduler observations retain typed local errors until
// the pool has been inspected, allowing another provider to satisfy the request.
//
// Image endpoints require image output from the main model. Responses tools
// validate their own identities unless preparation removes those tools. Chat
// and Messages reject image-only output while mixed output remains eligible.
func candidateOutputEligibility(ctx context.Context, value *gatewayadapter.ExecutionProvider, model string) string {
	intent := requeststate.ImageIntentFromContext(ctx)
	tools := gatewayimage.ResponsesImageSelectionFromContext(ctx)
	source, _ := requeststate.ClientProtocolFromContext(ctx)
	textOnly := source == protocol.ProtocolOpenAIChatCompletions || source == protocol.ProtocolAnthropicMessages
	imageRequired := intent.Explicit || source == protocol.ProtocolImagesGenerations || source == protocol.ProtocolImagesEdits
	if !imageRequired && !intent.Infer && !textOnly && len(tools.Models) == 0 && !requeststate.ResponsesFeatures(ctx).Native() {
		return ""
	}
	if intent.Infer {
		if plan, ok := requeststate.RoutePlanFromContext(ctx); !ok || plan.Models().RequestedModel == "" {
			group, _ := requeststate.GroupFromContext(ctx)
			ctx = requeststate.WithRoutePlan(ctx, gatewayadapter.RoutePlanForMapping(ctx, group, nil, model, routing.GroupMappingResult{MappedModel: model}))
		}
	}
	target, err := gatewayadapter.ProviderForProtocolAttempt(ctx, value)
	if err != nil {
		if imageRequired || intent.Infer {
			if state, ok := ctx.Value(capabilitySelectionKey{}).(*capabilitySelectionState); ok {
				if !routing.IsModelAttributeError(err) {
					err = apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "no image route can preserve the requested operation")
				}
				state.observe(err)
			}
		}
		return "protocol_unavailable"
	}
	imageRequired = imageRequired || target.Route.Operation().IsImage()
	if imageRequired && target.View().IsGrok() && !SupportsRequestCapability(ctx, target, provider.OpenAIEndpointCapabilityGrokMediaGeneration) {
		return "capability_mismatch"
	}
	model = gatewayadapter.ExecutionModelPolicy(target).UpstreamModel(ctx, model)
	resolution, err := gatewayadapter.ResolveModelAttributes(ctx, target, model, nil)
	if err == nil {
		err = modelinput.CheckResolvedResponsesFeatures(ctx, target, resolution)
	}
	if err == nil {
		if imageRequired {
			err = routing.RequireImageOperation(resolution.Attributes, source, intent)
			if err == nil && intent.Preview && target.Route.Protocol() == source && target.View().IsOpenAI() {
				if mode, modeErr := target.Record.ImageStreamMode(source); modeErr != nil || mode == protocol.ImageModeNonStreaming {
					err = apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the image endpoint cannot provide partial images")
				}
			}
		} else if textOnly && resolution.Attributes.OutputOnly("image") {
			err = apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "the selected model route produces only images")
		}
	}
	if err == nil && intent.GIF {
		err = gatewayadapter.RequireImageGIF(target, source, resolution.Attributes)
	}
	if err == nil && len(tools.Models) > 0 {
		group, _ := requeststate.GroupFromContext(ctx)
		explicit := provider.CodexImagePolicyAllow
		if tools.Codex {
			explicit = value.View().CodexImageGenerationExplicitToolPolicy()
		}
		explicit = modelinput.GroupResponsesExplicitToolPolicy(modelinput.ResponsesPolicyGroup(ctx, group), explicit)
		routeProtocol := target.Route.Protocol()
		// Grok and non-Responses converters remove hosted image tools. Provider or
		// group stripping likewise removes the declared operation.
		retained := target.Record.Platform != capability.PlatformGrok && (routeProtocol == "" || routeProtocol == protocol.ProtocolOpenAIResponses || routeProtocol == protocol.ProtocolResponsesWebSocket)
		if retained && explicit != provider.CodexImagePolicyStrip {
			models := tools.Models
			// Managed HTTP conversion moves an image-only main model into the first
			// unspecified tool before applying the hosted default to any remaining tools.
			if source == protocol.ProtocolOpenAIResponses && !target.View().IsOpenAIPassthroughEnabled() && resolution.Attributes.OutputOnly("image") && models[0] == "" {
				models = slices.Clone(models)
				models[0] = model
			}
			err = modelinput.ValidateResponsesImageModels(ctx, target, models, nil)
			if err == nil {
				for _, gifModel := range tools.GIFModels {
					if gifModel == "" {
						if source == protocol.ProtocolOpenAIResponses && !target.View().IsOpenAIPassthroughEnabled() && resolution.Attributes.OutputOnly("image") {
							gifModel = model
						} else {
							gifModel, err = modelinput.DefaultImageToolModel(ctx, target)
							if err != nil {
								break
							}
						}
					}
					gifResolution, resolveErr := gatewayadapter.ResolveModelAttributes(ctx, target, gifModel, nil)
					if resolveErr != nil {
						err = resolveErr
						break
					}
					if err = gatewayadapter.RequireImageGIF(target, source, gifResolution.Attributes); err != nil {
						break
					}
				}
			}
		}
	}
	if state, ok := ctx.Value(capabilitySelectionKey{}).(*capabilitySelectionState); ok {
		state.observe(err)
	}
	if err != nil {
		return apperror.Reason(err)
	}
	return ""
}
