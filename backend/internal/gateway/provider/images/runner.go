package images

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewaygeneration "github.com/TokenFlux/TokenRouter/internal/gateway/generation"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	codecimages "github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// runner.go drives multi-provider image execution and same-turn failover across
// OpenAI, Gemini, and Grok accounts using gateway/generation.Run.
// Creative Studio reuses the public gateway's failover loop and single-attempt
// exchange, retaining its own provider-slot admission and worker feedback.
//
// Each candidate provider's resolved upstream model and media capabilities are
// checked against group policy and requested operation/format before forwarding.
// Attempt diagnostics are scrubbed of prompt echoes, credentials, and raw
// bodies before asynchronous submission to ops.ErrorLogQueue.

// executeOptions configures optional pre-admitted state and hooks for Execute.
type executeOptions struct {
	onBeforeAttempt gatewayimage.BeforeAttemptFunc
	initialAdmitted bool
	initialRoute    gatewayimage.OperationRoute
	routes          []gatewayimage.OperationRoute
}

// ExecuteOption customizes a single Dependencies.Execute invocation.
type ExecuteOption func(*executeOptions)

// runSession implements gatewaygeneration.GenerationPorts for one Execute invocation.
type runSession struct {
	runner           *Dependencies     // owning failover runner and shared dependencies
	group            *routing.Group    // cloned target group snapshot for this run
	allowUpstream    func(string) bool // group upstream allowlist predicate
	groupMappedModel string            // model ID after group-level mapping
	headerHashKey    []byte            // HMAC key for session affinity hashing
	run              gatewayimage.Task // persisted creative task metadata
	prompt           string            // original prompt for diagnostic redaction
	request          *ir.Request       // immutable semantic input shared by provider attempts
	// ctx, initial, and sawSaturatedCandidate coordinate early
	// lease cancellation, one-time consumption of the pre-admitted attempt-zero
	// provider slot, and concurrency requeue signaling when all candidates are busy.
	ctx                      context.Context                  // execution lease context checked for early cancellation
	initial                  *gatewayprovider.SelectionResult // optional pre-admitted initial provider selection
	initialAdmitted          bool                             // true when initial already passed target resolution and option checks
	initialRoute             gatewayimage.OperationRoute      // admitted route for initial when initialAdmitted is true
	routes                   []gatewayimage.OperationRoute    // precomputed candidate routes for this execution
	onBeforeAttempt          gatewayimage.BeforeAttemptFunc   // optional hook called right before each upstream attempt
	sawSaturatedCandidate    bool                             // true when at least one eligible provider lacked a free slot
	sawIncompatibleCandidate bool                             // true when at least one eligible provider failed SupportsCreativeOptions

	// currentSel, currentModel, currentRel, currentDiag, lastDiag, and
	// hasLastDiag track per-attempt selection and failure observations across
	// generation.Run callbacks.
	currentRoute gatewayimage.OperationRoute      // authorized client entry and forced platform
	currentSel   *gatewayprovider.SelectionResult // active attempt scheduler selection
	currentModel string                           // validated upstream model for currentSel
	currentRel   func()                           // idempotent slot release for currentSel
	currentDiag  AttemptDiagnostics               // diagnostics from the active exchange
	lastDiag     AttemptDiagnostics               // most recent failed attempt diagnostics
	hasLastDiag  bool                             // true after at least one failed attempt

	upstreamErrors    []*ops.OpsUpstreamErrorEvent // sanitized per-attempt Ops timeline events
	routingLatencyMs  int64                        // cumulative provider selection latency in ms
	upstreamLatencyMs int64                        // cumulative outbound HTTP exchange latency in ms
	skipOps           bool                         // true when error rule suppresses Ops logging
	excludeSLA        bool                         // true when error rule excludes failure from SLA

	completedResult *gatewayimage.ExecuteResult // populated on first successful exchange
	terminalErr     error                       // populated when failure declines further failover
}

// WithOnBeforeAttempt registers fn to run synchronously before each upstream
// provider attempt (including after in-turn failover).
func WithOnBeforeAttempt(fn gatewayimage.BeforeAttemptFunc) ExecuteOption {
	return func(o *executeOptions) {
		o.onBeforeAttempt = fn
	}
}

// WithInitialAdmitted marks the initial selection as already resolved and
// option-checked for route during admission so Execute consumes it directly
// without repeating ResolveCreativeTarget or SupportsCreativeOptions.
func WithInitialAdmitted(route gatewayimage.OperationRoute) ExecuteOption {
	return func(o *executeOptions) {
		o.initialAdmitted = true
		o.initialRoute = route
	}
}

// WithRoutes supplies precomputed candidate routes so Execute does not
// recompute ExecutionRoutes across admission and failover.
func WithRoutes(routes []gatewayimage.OperationRoute) ExecuteOption {
	return func(o *executeOptions) {
		o.routes = routes
	}
}

// WrapIdempotentRelease wraps fn in a sync.Once guard so worker slot leases and
// in-turn generation.Run attempt releases can safely share initial slot cleanup.
func WrapIdempotentRelease(fn func()) func() {
	if fn == nil {
		return nil
	}
	var once sync.Once
	return func() {
		once.Do(fn)
	}
}

// Execute runs run and payload through gatewaygeneration.Run starting from an
// optional pre-admitted initial provider and failing over across remaining
// eligible group providers on recoverable upstream errors.
func (d *Dependencies) Execute(
	ctx context.Context,
	group *routing.Group,
	allowUpstream func(string) bool,
	groupMappedModel string,
	headerHashKey []byte,
	initial *gatewayprovider.SelectionResult,
	run gatewayimage.Task,
	payload gatewayimage.TaskPayload,
	opts ...ExecuteOption,
) (*gatewayimage.ExecuteResult, error) {
	if d == nil {
		return nil, errors.New("images runner is not configured")
	}
	maxSwitches := d.MaxSwitches
	if maxSwitches <= 0 {
		maxSwitches = failover.DefaultMaxSwitches
	}
	options := executeOptions{
		onBeforeAttempt: gatewayimage.BeforeAttemptFromContext(ctx),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	// Reuse the admission attribute session when present; otherwise bind a fresh
	// snapshot shared across all failover attempts of this execution.
	if routing.ModelAttributesFromContext(ctx) == nil {
		ctx = routing.WithModelAttributes(ctx, d.Attributes)
	}
	session := &runSession{
		ctx:              ctx,
		runner:           d,
		group:            group,
		allowUpstream:    allowUpstream,
		groupMappedModel: requeststate.FirstNonEmpty(groupMappedModel, run.Model),
		headerHashKey:    headerHashKey,
		run:              run,
		prompt:           payload.Prompt,
		request:          gatewayimage.ConstructIR(run, payload),
		initial:          initial,
		initialAdmitted:  options.initialAdmitted,
		initialRoute:     options.initialRoute,
		routes:           options.routes,
		onBeforeAttempt:  options.onBeforeAttempt,
	}
	if len(session.routes) == 0 {
		session.routes = session.candidateRoutes()
	}
	op := capability.GenerateImage
	if session.request.ImageIntent().Edit {
		op = capability.EditImage
	}
	gatewaygeneration.Run(ctx, gatewaygeneration.GenerationRequest{
		Operation:        op,
		CheckEligibility: true,
		MaxSwitches:      maxSwitches,
		RoutingStarted:   time.Now(),
	}, session)

	if session.completedResult != nil {
		// Record recovered failover attempts in Ops when at least one earlier
		// provider failed before a sibling provider succeeded.
		if len(session.upstreamErrors) > 0 && !session.skipOps {
			session.enqueueOpsErrorLog(true)
		}
		return session.completedResult, nil
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, ctx.Err()
	}
	if ctxErr := ctx.Err(); ctxErr != nil && !session.hasLastDiag {
		return nil, gatewayimage.ClassifyUpstreamFailure(
			http.StatusGatewayTimeout,
			upstream.ImageUpstreamUnavailable,
			"",
			"",
			payload.Prompt,
			true,
		)
	}
	if !session.hasLastDiag && session.sawSaturatedCandidate {
		return nil, gatewayimage.ErrExecutionPending
	}
	if !session.hasLastDiag && !session.sawSaturatedCandidate && session.sawIncompatibleCandidate && session.terminalErr == nil {
		return nil, gatewayimage.NonRetryableError("no compatible image provider supports the requested options")
	}
	if session.terminalErr == nil {
		session.terminalErr = gatewayimage.ClassifyUpstreamFailure(
			http.StatusBadGateway,
			upstream.ImageUpstreamUnavailable,
			"",
			"",
			payload.Prompt,
			true,
		)
	}
	if !session.skipOps && (session.hasLastDiag || len(session.upstreamErrors) > 0) {
		session.enqueueOpsErrorLog(false)
	}
	return nil, session.terminalErr
}

// SelectGeneration returns the pre-admitted initial provider on attempt zero and
// queries schedulers across eligible group platforms on subsequent failover hops.
func (s *runSession) SelectGeneration(ctx context.Context, excluded map[int64]struct{}) (gatewaygeneration.GenerationSelection, bool, error) {
	s.currentSel = nil
	s.currentModel = ""
	s.currentRel = nil
	routes := s.routes
	if routes == nil {
		routes = s.candidateRoutes()
		s.routes = routes
	}

	if initial := s.initial; initial != nil && initial.Provider != nil {
		s.initial = nil
		id := initial.Provider.Record.ID
		if _, skipped := excluded[id]; !skipped {
			if s.initialAdmitted && initial.Provider.Capabilities != nil &&
				initial.Provider.Record.Platform == s.initialRoute.Platform &&
				slices.Contains(routes, s.initialRoute) &&
				(s.allowUpstream == nil || s.allowUpstream(initial.Provider.Capabilities.Target.Model)) {
				s.currentRoute = s.initialRoute
				return s.acceptSelection(initial, initial.Provider), true, nil
			}
			for _, route := range routes {
				if selected, ok := s.admit(ctx, route, initial); ok {
					return selected, true, nil
				}
			}
			excluded[id] = struct{}{}
		}
		if initial.ReleaseFunc != nil {
			initial.ReleaseFunc()
		}
	}

	var lastSelectErr error
	for _, route := range routes {
		// A rejection before dispatch may be specific to this entry's model
		// profile. Only attempted providers stay excluded across all entries.
		localExcluded := make(map[int64]struct{}, len(excluded)+4)
		maps.Copy(localExcluded, excluded)
		s.currentRoute = route
		for {
			sel, selectErr := s.runner.SelectCreative(s.prepareAttemptContext(ctx), route.Platform, s.run, localExcluded)
			if selectErr != nil {
				lastSelectErr = selectErr
				break
			}
			if sel == nil || sel.Provider == nil {
				break
			}
			providerID := sel.Provider.Record.ID
			if !sel.Acquired {
				// Skip temporarily saturated providers during failover so an idle
				// sibling provider or alternate platform in the group can serve now.
				s.sawSaturatedCandidate = true
				localExcluded[providerID] = struct{}{}
				continue
			}
			if selected, ok := s.admit(ctx, route, sel); ok {
				return selected, true, nil
			}
			if sel.ReleaseFunc != nil {
				sel.ReleaseFunc()
			}
			localExcluded[providerID] = struct{}{}
		}
	}
	return gatewaygeneration.GenerationSelection{}, false, lastSelectErr
}

// ActivateGeneration satisfies GenerationPorts; current target state is already
// installed by SelectGeneration.
func (s *runSession) ActivateGeneration(_ gatewaygeneration.GenerationSelection) {}

// GenerationEligible checks Grok media eligibility before dispatch and releases
// the pre-acquired provider slot when the candidate is rejected, avoiding a
// downstream 503 failover penalty that would pollute scheduler EWMA.
func (s *runSession) GenerationEligible(ctx context.Context, _ gatewaygeneration.GenerationSelection) (bool, string, error) {
	if s.currentSel == nil || s.currentSel.Provider == nil {
		return false, "missing_provider", nil
	}
	if !s.currentSel.Provider.View().IsGrok() {
		return true, "", nil
	}
	eligible, reason, err := gatewayprovider.CheckGrokMediaEligibility(ctx, s.currentSel.Provider, s.runner.GrokProber)
	if !eligible && s.runner.GrokProber == nil && reason == "billing_probe_unavailable" {
		return true, "", nil
	}
	if !eligible && s.currentRel != nil {
		s.currentRel()
		s.currentRel = nil
	}
	return eligible, reason, err
}

// AcquireGeneration hands the already-acquired provider slot release callback to
// gatewaygeneration.Run so the slot is released as soon as ForwardGeneration returns.
func (s *runSession) AcquireGeneration(_ context.Context, _ gatewaygeneration.GenerationSelection) (func(), bool) {
	if s.currentSel == nil || s.currentSel.Provider == nil {
		return nil, false
	}
	rel := s.currentRel
	s.currentRel = nil
	if rel == nil {
		rel = func() {}
	}
	return rel, true
}

// StartGenerationKeepalive returns nil because buffered task execution writes no
// HTTP padding bytes.
func (s *runSession) StartGenerationKeepalive() func() { return nil }

// ForwardGeneration executes one attempt against the selected provider and maps
// outputs, usage, and retry/terminal classifications into GenerationOutcome.
func (s *runSession) ForwardGeneration(ctx context.Context, _ gatewaygeneration.GenerationSelection, _ []byte) gatewaygeneration.GenerationOutcome {
	if s.currentSel == nil || s.currentSel.Provider == nil {
		err := gatewayimage.NonRetryableError("selected image provider is unavailable")
		s.terminalErr = err
		return gatewaygeneration.GenerationOutcome{Err: err, ImageError: true, ImageErrorRetryable: false}
	}
	prov := s.currentSel.Provider
	execCtx := s.prepareAttemptContext(ctx)
	if s.onBeforeAttempt != nil {
		if err := s.onBeforeAttempt(execCtx, prov.Record.ID, prov.Record.Platform); err != nil {
			s.terminalErr = err
			return gatewaygeneration.GenerationOutcome{Err: err, ImageError: true, ImageErrorRetryable: true}
		}
	}
	started := time.Now()
	diag := *s.runner.executeIR(execCtx, prov, s.request, &taskExchange{})
	elapsedMs := time.Since(started).Milliseconds()
	s.upstreamLatencyMs += elapsedMs
	s.currentDiag = diag
	s.lastDiag = diag
	s.hasLastDiag = true
	if diag.SkipOps {
		s.skipOps = true
	}
	if diag.ExcludeSLA {
		s.excludeSLA = true
	}

	if diag.FailoverErr != nil {
		s.appendOpsAttemptEvent(prov, diag, "failover")
		outcome := gatewaygeneration.GenerationOutcome{
			Err:           diag.FailoverErr,
			OutputChanged: false,
		}
		if failoverErr, ok := errors.AsType[*failover.UpstreamFailoverError](diag.FailoverErr); ok {
			outcome.Failure = failoverErr.RetryFailure()
			outcome.ReportFailure = failoverErr.ShouldReportProviderScheduleFailure()
		}
		return outcome
	}

	if diag.TerminalErr != nil {
		s.appendOpsAttemptEvent(prov, diag, "http_error")
		s.terminalErr = diag.TerminalErr
		return gatewaygeneration.GenerationOutcome{
			Err:                 diag.TerminalErr,
			ImageError:          true,
			ImageErrorRetryable: !diag.UserError && gatewayimage.IsRetryableError(diag.TerminalErr),
			ImageErrorStatus:    diag.StatusCode,
			ImageErrorType:      diag.ErrorType,
			ImageErrorCode:      diag.ErrorCode,
		}
	}

	genResult := &gatewayexecution.Observation{
		RequestID:     diag.RequestID,
		ModelIdentity: gatewayexecution.ModelIdentity{Model: s.run.Model, UpstreamModel: s.currentModel},
		ImageResult:   gatewayexecution.ImageResult{ImageCount: diag.ObservedImages},
	}
	return gatewaygeneration.GenerationOutcome{Result: genResult}
}

// ReportGeneration updates scheduler EWMA and load-awareness metrics for the
// completed or failed attempt, skipping negative penalties on cancellations and
// user-input rejections.
func (s *runSession) ReportGeneration(ctx context.Context, _ gatewaygeneration.GenerationSelection, _ *gatewayexecution.Observation, success bool, err error) {
	if s.currentSel == nil || s.currentSel.Provider == nil {
		return
	}
	if !success && (errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil)) {
		return
	}
	prov := s.currentSel.Provider
	switch prov.Record.Platform {
	case capability.PlatformOpenAI, capability.PlatformGrok:
		if s.runner.SelectCompatible != nil {
			s.runner.SelectCompatible.ReportOpenAIProviderScheduleResultForSelection(
				s.currentSel,
				prov.Record.ID,
				s.currentModel,
				success,
				nil,
			)
		}
	case capability.PlatformGemini:
		if s.runner.SelectGeneric != nil {
			s.runner.SelectGeneric.ReportAdvancedProviderScheduleResult(
				s.currentSel,
				prov.Record.ID,
				success,
				nil,
			)
		}
	}
}

// CompleteGeneration records the winning provider's outputs, platform, upstream
// model, service tier, and token usage for the caller.
func (s *runSession) CompleteGeneration(ctx context.Context, _ gatewaygeneration.GenerationSelection, result *gatewayexecution.Observation) {
	s.ReportGeneration(ctx, gatewaygeneration.GenerationSelection{}, result, true, nil)
	if s.currentSel == nil || s.currentSel.Provider == nil {
		return
	}
	prov := s.currentSel.Provider
	var referenceModel string
	if prov.Capabilities != nil {
		referenceModel = prov.Capabilities.ReferenceModel
		if referenceModel == "" {
			referenceModel = prov.Capabilities.Target.AttributeModel
		}
	}
	s.completedResult = &gatewayimage.ExecuteResult{
		ServedImageQuality: s.currentDiag.ServedImageQuality,
		ProviderID:         prov.Record.ID,
		Platform:           prov.Record.Platform,
		UpstreamModel:      s.currentModel,
		ReferenceModel:     referenceModel,
		ServiceTier:        s.currentDiag.ServiceTier,
		Usage:              s.currentDiag.creativeUsage(),
	}
	if s.currentDiag.deliveryLost {
		lost := &gatewayimage.LostImage{FrameCount: s.currentDiag.ImageFrameCount}
		if len(s.currentDiag.ImageOutputSizes) > 0 {
			lost.Size = s.currentDiag.ImageOutputSizes[0]
		}
		s.completedResult.Lost = lost
		return
	}
	image := s.currentDiag.Response.Parts[0].Media
	s.completedResult.Outputs = []codecimages.Output{{Bytes: image.Bytes, Mime: image.MIME}}
}

// SwitchGeneration satisfies GenerationPorts when generation.Run transitions providers.
func (s *runSession) SwitchGeneration(_ gatewaygeneration.GenerationSelection) {}

// GenerationClientGone reports whether the worker lease context has cancelled.
func (s *runSession) GenerationClientGone() bool {
	return s.ctx != nil && s.ctx.Err() != nil
}

// ObserveGeneration captures routing elapsed latency across generation.Run phases.
func (s *runSession) ObserveGeneration(event gatewaygeneration.GenerationEvent) {
	if event.Kind == "routing" {
		s.routingLatencyMs = event.Elapsed.Milliseconds()
	}
}

// EndGeneration converts terminal exhaustion or empty-selection states into a
// sanitized CreativeUpstreamError carrying retry eligibility for queue workers.
func (s *runSession) EndGeneration(failure gatewaygeneration.GenerationFailure) {
	if s.terminalErr != nil {
		return
	}
	if s.hasLastDiag {
		d := s.lastDiag
		retryable := d.Retryable || d.FailoverErr != nil
		s.terminalErr = gatewayimage.ClassifyUpstreamFailure(
			d.StatusCode,
			d.ErrorCode,
			d.ErrorType,
			d.RawMessage,
			s.prompt,
			retryable,
		)
		return
	}
	if s.sawIncompatibleCandidate && !s.sawSaturatedCandidate {
		s.terminalErr = gatewayimage.NonRetryableError("no compatible image provider supports the requested options")
		return
	}
	// Omit raw internal scheduler or database errors when no upstream exchange
	// ran so persisted public task diagnostics never expose infrastructure details.
	s.terminalErr = gatewayimage.ClassifyUpstreamFailure(
		http.StatusServiceUnavailable,
		upstream.ImageUpstreamUnavailable,
		"",
		"",
		s.prompt,
		true,
	)
}

// candidateRoutes returns authorized entry points for the requested
// operation and output format, ordering any saved run.Platform hint first.
func (s *runSession) candidateRoutes() []gatewayimage.OperationRoute {
	var allows func(protocol.ProtocolID) bool
	if s.group != nil {
		if !s.group.IsActive() || s.group.ClaudeCodeOnly {
			return nil
		}
		allows = s.group.AllowsClientProtocol
	}
	return gatewayimage.ExecutionRoutes(s.ctx, s.run, s.groupMappedModel, s.request.Image.ThinkingLevel, allows)
}

// SelectCreative applies the same scheduler and animation gate during
// admission and replacement. The caller supplies the current group route.
func (d *Dependencies) SelectCreative(ctx context.Context, platform string, run gatewayimage.Task, excluded map[int64]struct{}) (*gatewayprovider.SelectionResult, error) {
	if d == nil {
		return nil, nil
	}
	id := run.GroupID
	switch platform {
	case capability.PlatformOpenAI, capability.PlatformGrok:
		if d.SelectCompatible == nil {
			return nil, nil
		}
		value, _, err := d.SelectCompatible.SelectProviderWithSchedulerForImages(ctx, &id, "", run.Model, excluded)
		return value, err
	case capability.PlatformGemini:
		if d.SelectGeneric != nil {
			return d.SelectGeneric.SelectProviderWithLoadAwareness(ctx, &id, "", run.Model, excluded)
		}
	}
	return nil, nil
}

// ResolveCreativeTarget binds the selected provider to this task's current
// group policy. Both admission and the pre-dispatch check use the final
// one-hop model and protocol for all capability and permission decisions.
// @project-doc docs/domains/creative_studio.md#creative_model_policy
func (d *Dependencies) ResolveCreativeTarget(ctx context.Context, value *gatewayprovider.ExecutionProvider, groupModel string) (*gatewayprovider.ExecutionProvider, error) {
	target, err := gatewayprovider.ProviderForProtocolAttempt(ctx, value)
	if err != nil {
		return nil, err
	}
	policy := gatewayprovider.ExecutionModelPolicy(target)
	if !policy.AllowsProtocol(ctx, groupModel) || !policy.Supports(ctx, groupModel) {
		return nil, gatewayimage.NonRetryableError("creative provider has no eligible image route")
	}
	if _, err = gatewayprovider.ResolveImageCapabilities(ctx, target, d.Attributes); err != nil {
		return nil, err
	}
	return target, nil
}

// admit checks both a pre-acquired slot and a newly selected provider against
// the current group mapping. A slot acquired during Prepare carries no authority
// to use a model that is no longer allowed when execution starts.
func (s *runSession) admit(ctx context.Context, route gatewayimage.OperationRoute, sel *gatewayprovider.SelectionResult) (gatewaygeneration.GenerationSelection, bool) {
	if sel.Provider.Record.Platform != route.Platform {
		return gatewaygeneration.GenerationSelection{}, false
	}
	s.currentRoute = route
	ctx = s.prepareAttemptContext(ctx)
	target, err := s.runner.ResolveCreativeTarget(ctx, sel.Provider, s.groupMappedModel)
	if err != nil {
		return gatewaygeneration.GenerationSelection{}, false
	}
	model := target.Capabilities.Target.Model
	if s.allowUpstream != nil && !s.allowUpstream(model) {
		return gatewaygeneration.GenerationSelection{}, false
	}
	if !SupportsCreativeOptions(target, s.run.Platform, s.request.Image) {
		s.sawIncompatibleCandidate = true
		return gatewaygeneration.GenerationSelection{}, false
	}
	return s.acceptSelection(sel, target), true
}

func (s *runSession) acceptSelection(sel *gatewayprovider.SelectionResult, target *gatewayprovider.ExecutionProvider) gatewaygeneration.GenerationSelection {
	selected := *sel
	selected.Provider = target
	s.currentSel = &selected
	s.currentModel = target.Capabilities.Target.Model
	s.currentRel = WrapIdempotentRelease(sel.ReleaseFunc)
	return gatewaygeneration.GenerationSelection{
		Provider:   gatewayprovider.ExecutionSnapshot(target),
		RetryLimit: target.View().GetPoolModeRetryCount(),
	}
}

// SupportsCreativeOptions keeps explicit studio controls strict when trying a
// different provider. Public protocol conversions may approximate optional
// controls and report losses, while these choices were validated at submission.
func SupportsCreativeOptions(target *gatewayprovider.ExecutionProvider, pinnedPlatform string, o *ir.ImageOptions) bool {
	if target == nil || target.Capabilities == nil || o == nil {
		return false
	}
	attrs := target.Capabilities.Attributes
	platform := target.Record.Platform
	openAI := platform == capability.PlatformOpenAI
	explicitFormat := o.OutputFormat != "" && o.OutputFormat != "png"
	if !openAI && (explicitFormat || o.OutputCompression != nil || o.InputFidelity != "" || o.Complexity != "" || o.Style != "") {
		return false
	}
	if o.ThinkingLevel != "" {
		if supported := attrs.EffortSupport(o.ThinkingLevel); supported != nil && !*supported {
			return false
		}
	}
	media := attrs.Media
	background := strings.TrimSpace(o.Background)
	if background != "" && !strings.EqualFold(background, "auto") {
		if !openAI && (platform != capability.PlatformGemini || media == nil || media.BackgroundOptions == nil) {
			return false
		}
		if media != nil && media.BackgroundOptions != nil && !slices.Contains(media.BackgroundOptions, background) {
			return false
		}
	}
	if media == nil {
		return true
	}
	// A pinned platform uses its native shape. A cross-platform candidate may
	// project pixel dimensions to a resolution tier or vice versa.
	if pinnedPlatform == platform && (!gatewayimage.ExecutionRouteSupportsImageSize(media, o.Size) ||
		o.AspectRatio != "" && media.AspectRatios != nil && !slices.Contains(media.AspectRatios, o.AspectRatio)) {
		return false
	}
	if explicitFormat && media.OutputFormats != nil && !slices.Contains(media.OutputFormats, o.OutputFormat) {
		return false
	}
	if o.OutputCompression != nil && media.OutputCompression != nil && !*media.OutputCompression {
		return false
	}
	if o.InputFidelity != "" && media.InputFidelity != nil && !*media.InputFidelity {
		return false
	}
	if q := strings.TrimSpace(o.Quality); q != "" && !strings.EqualFold(q, "auto") &&
		(!openAI || media.Qualities != nil) && !slices.Contains(media.Qualities, q) {
		return false
	}
	for _, option := range []struct {
		value   string
		allowed []string
	}{
		{o.InputFidelity, media.InputFidelities},
		{o.Complexity, media.Complexities},
		{o.Style, media.Styles},
	} {
		if option.value != "" && option.allowed != nil && !slices.Contains(option.allowed, option.value) {
			return false
		}
	}
	return true
}

// CreativeRouteContext binds the permitted entry and group model before
// scheduling. It deliberately retains no prompt or media.
func CreativeRouteContext(ctx context.Context, group *routing.Group, route gatewayimage.OperationRoute, run gatewayimage.Task, mapped string, intent protocol.ImageIntent) context.Context {
	ctx = apikey.WithForcePlatform(ctx, route.Platform)
	if group != nil {
		ctx = requeststate.WithGroup(ctx, group)
	}
	ctx = requeststate.WithClientProtocol(ctx, route.Source)
	ctx = requeststate.WithImageIntent(ctx, intent)
	plan := gatewayprovider.RoutePlanForMapping(ctx, group, &run.GroupID, run.Model, routing.GroupMappingResult{MappedModel: mapped})
	return requeststate.WithRoutePlan(ctx, plan)
}

// prepareAttemptContext attaches group, forced platform, client protocol, task
// access snapshot, and client model metadata to ctx for one attempt.
func (s *runSession) prepareAttemptContext(ctx context.Context) context.Context {
	out := CreativeRouteContext(ctx, s.group, s.currentRoute, s.run, s.groupMappedModel, s.request.ImageIntent())
	groupID := s.run.GroupID
	out = apikey.WithAccessSnapshot(out, apikey.NewTaskAccessSnapshot(s.run.UserID, s.run.APIKeyID, &groupID, s.headerHashKey))
	requestedModel := s.run.RequestedModel
	if requestedModel == "" {
		requestedModel = s.run.Model
	}
	out = gatewayprovider.WithClientModelIfAbsent(out, requestedModel)
	return out
}

// upstreamStatus keeps local failures distinct from the actual provider status.
func (d AttemptDiagnostics) upstreamStatus() int {
	if d.ObservedStatus > 0 {
		return d.ObservedStatus
	}
	return d.StatusCode
}

// appendOpsAttemptEvent appends a zero-prompt-retention upstream error event for
// Ops error timeline tracking.
func (s *runSession) appendOpsAttemptEvent(
	prov *gatewayprovider.ExecutionProvider,
	diag AttemptDiagnostics,
	kind string,
) {
	if prov == nil || diag.SkipOps {
		return
	}
	safeMsg := gatewayimage.SanitizeDiagnosticMessage(diag.RawMessage, s.prompt)
	if safeMsg == "" {
		safeMsg = gatewayimage.DefaultErrorMessage(diag.ErrorCode, diag.StatusCode)
	}
	s.upstreamErrors = append(s.upstreamErrors, &ops.OpsUpstreamErrorEvent{
		AtUnixMs:           time.Now().UnixMilli(),
		Platform:           prov.Record.Platform,
		ProviderID:         prov.Record.ID,
		ProviderName:       prov.Record.Name,
		UpstreamStatusCode: diag.upstreamStatus(),
		Detail:             diag.Detail,
		UpstreamRequestID:  diag.RequestID,
		UpstreamURL:        diag.UpstreamURL,
		Kind:               kind,
		Message:            safeMsg,
		SkipMonitoring:     diag.SkipOps,
		SkipSLA:            diag.ExcludeSLA || diag.UserError,
	})
}

// enqueueOpsErrorLog submits one zero-prompt-retention OpsInsertErrorLogInput
// describing terminal Creative Studio errors or recovered failover chains.
func (s *runSession) enqueueOpsErrorLog(recovered bool) {
	deps := s.runner
	if deps.OpsService == nil || deps.OpsQueue == nil {
		return
	}
	var userID, apiKeyID, groupID, providerID *int64
	if s.run.UserID > 0 {
		uid := s.run.UserID
		userID = &uid
	}
	if s.run.APIKeyID > 0 {
		kid := s.run.APIKeyID
		apiKeyID = &kid
	}
	if s.run.GroupID > 0 {
		gid := s.run.GroupID
		groupID = &gid
	}
	platform := s.run.Platform
	upstreamModel := s.currentModel
	if len(s.upstreamErrors) > 0 {
		lastEv := s.upstreamErrors[len(s.upstreamErrors)-1]
		if lastEv.ProviderID > 0 {
			pid := lastEv.ProviderID
			providerID = &pid
		}
		if lastEv.Platform != "" {
			platform = lastEv.Platform
		}
	}
	if s.completedResult != nil {
		if s.completedResult.ProviderID > 0 {
			pid := s.completedResult.ProviderID
			providerID = &pid
		}
		if s.completedResult.Platform != "" {
			platform = s.completedResult.Platform
		}
		if s.completedResult.UpstreamModel != "" {
			upstreamModel = s.completedResult.UpstreamModel
		}
	}

	reqType := int16(1)
	statusCode := s.lastDiag.StatusCode
	if recovered {
		statusCode = http.StatusOK
	} else if statusCode <= 0 {
		statusCode = http.StatusBadGateway
	}

	errMsg := ""
	errType := "upstream_error"
	isBusinessLimited := s.excludeSLA || s.lastDiag.UserError
	if recovered {
		errType = "failover_recovered"
		errMsg = "Creative image generation recovered after provider failover."
	} else if upErr, ok := errors.AsType[*gatewayimage.UpstreamError](s.terminalErr); ok {
		errMsg = upErr.Message
		if upErr.Code != "" {
			errType = strings.ToLower(upErr.Code)
		}
		if isUserInputErrorCode(upErr.Code) {
			isBusinessLimited = true
		}
	} else if s.terminalErr != nil {
		errMsg = gatewayimage.SanitizeDiagnosticMessage(s.terminalErr.Error(), s.prompt)
	}
	if errMsg == "" {
		errMsg = gatewayimage.DefaultErrorMessage(s.lastDiag.ErrorCode, statusCode)
	}

	requestedModel := s.run.RequestedModel
	if requestedModel == "" {
		requestedModel = s.run.Model
	}
	var upstreamStatusPtr *int
	if s.lastDiag.upstreamStatus() > 0 {
		st := s.lastDiag.upstreamStatus()
		upstreamStatusPtr = &st
	}
	var upstreamMsgPtr *string
	if safeUpstream := gatewayimage.SanitizeDiagnosticMessage(s.lastDiag.RawMessage, s.prompt); safeUpstream != "" {
		upstreamMsgPtr = &safeUpstream
	}
	routingMs := s.routingLatencyMs
	upstreamMs := s.upstreamLatencyMs

	var detail *string
	if s.lastDiag.Detail != "" {
		detail = &s.lastDiag.Detail
	}
	entry := &ops.OpsInsertErrorLogInput{
		RequestID:            s.run.RunID,
		UserID:               userID,
		APIKeyID:             apiKeyID,
		ProviderID:           providerID,
		GroupID:              groupID,
		Platform:             platform,
		Model:                s.run.Model,
		RequestPath:          "/api/v1/creative/runs",
		InboundEndpoint:      "/v1/creative/runs",
		UpstreamEndpoint:     "creative:" + s.run.Operation,
		RequestedModel:       requestedModel,
		UpstreamModel:        upstreamModel,
		RequestType:          &reqType,
		ErrorPhase:           "upstream",
		ErrorType:            errType,
		Severity:             "error",
		StatusCode:           statusCode,
		IsBusinessLimited:    isBusinessLimited,
		ErrorMessage:         errMsg,
		ErrorBody:            "",
		ErrorSource:          "upstream",
		ErrorOwner:           "provider",
		UpstreamStatusCode:   upstreamStatusPtr,
		UpstreamErrorMessage: upstreamMsgPtr,
		UpstreamErrorDetail:  detail,
		UpstreamErrors:       s.upstreamErrors,
		RoutingLatencyMs:     &routingMs,
		UpstreamLatencyMs:    &upstreamMs,
	}
	if recovered {
		entry.Severity = "warn"
	}
	deps.OpsQueue.Enqueue(deps.OpsService, entry)
}
