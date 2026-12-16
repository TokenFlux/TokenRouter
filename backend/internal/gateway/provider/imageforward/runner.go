package imageforward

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
	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewaymedia "github.com/TokenFlux/TokenRouter/internal/gateway/media"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// runner.go drives multi-provider image execution and same-turn failover across
// OpenAI, Gemini, and Grok accounts using gateway/media.RunImages.
// Creative Studio reuses the public gateway's failover loop and single-attempt
// exchange, retaining its own provider-slot admission and worker feedback.
//
// Each candidate provider's resolved upstream model and media capabilities are
// checked against group policy and requested operation/format before forwarding.
// Attempt diagnostics are scrubbed of prompt echoes, credentials, and raw
// bodies before asynchronous submission to ops.ErrorLogQueue.

// runSession implements gatewaymedia.GenerationPorts for one Execute invocation.
type runSession struct {
	runner           *Dependencies        // owning failover runner and shared dependencies
	group            *routing.Group       // cloned target group snapshot for this run
	allowUpstream    func(string) bool    // group upstream allowlist predicate
	groupMappedModel string               // model ID after group-level mapping
	headerHashKey    []byte               // HMAC key for session affinity hashing
	run              creative.CreativeRun // persisted creative task metadata
	prompt           string               // original prompt for diagnostic redaction
	request          *ir.Request          // immutable semantic input shared by provider attempts
	// ctx, initial, and sawSaturatedCandidate coordinate early
	// lease cancellation, one-time consumption of the pre-admitted attempt-zero
	// provider slot, and concurrency requeue signaling when all candidates are busy.
	ctx                   context.Context                  // execution lease context checked for early cancellation
	initial               *gatewayprovider.SelectionResult // optional pre-admitted initial provider selection
	sawSaturatedCandidate bool                             // true when at least one eligible provider lacked a free slot

	// currentSel, currentModel, currentRel, currentDiag, lastDiag, and
	// hasLastDiag track per-attempt selection and failure observations across
	// RunImages callbacks.
	currentRoute creative.OperationRoute          // authorized client entry and forced platform
	currentSel   *gatewayprovider.SelectionResult // active attempt scheduler selection
	currentModel string                           // validated upstream model for currentSel
	currentRel   func()                           // idempotent slot release for currentSel
	currentDiag  AttemptDiagnostics               // diagnostics from the active exchange
	lastDiag     AttemptDiagnostics               // most recent failed attempt diagnostics
	hasLastDiag  bool                             // true after at least one failed attempt

	oauth429          failover.OAuth429State       // cumulative OAuth 429 counter across switches
	upstreamErrors    []*ops.OpsUpstreamErrorEvent // sanitized per-attempt Ops timeline events
	routingLatencyMs  int64                        // cumulative provider selection latency in ms
	upstreamLatencyMs int64                        // cumulative outbound HTTP exchange latency in ms
	skipOps           bool                         // true when error rule suppresses Ops logging
	excludeSLA        bool                         // true when error rule excludes failure from SLA

	completedResult *creative.CreativeExecuteResult // populated on first successful exchange
	terminalErr     error                           // populated when failure declines further failover
}

// WrapIdempotentRelease wraps fn in a sync.Once guard so worker slot leases and
// in-turn RunImages attempt releases can safely share initial slot cleanup.
func WrapIdempotentRelease(fn func()) func() {
	if fn == nil {
		return nil
	}
	var once sync.Once
	return func() {
		once.Do(fn)
	}
}

// Execute runs run and payload through gatewaymedia.RunImages starting from an
// optional pre-admitted initial provider and failing over across remaining
// eligible group providers on recoverable upstream errors.
func (d *Dependencies) Execute(
	ctx context.Context,
	group *routing.Group,
	allowUpstream func(string) bool,
	groupMappedModel string,
	headerHashKey []byte,
	initial *gatewayprovider.SelectionResult,
	run creative.CreativeRun,
	payload creative.CreativeRunPayload,
) (*creative.CreativeExecuteResult, error) {
	if d == nil {
		return nil, errors.New("imageforward runner is not configured")
	}
	maxSwitches := d.MaxSwitches
	if maxSwitches <= 0 {
		maxSwitches = 3
	}
	// Bind one fresh attribute snapshot to the worker's current group policy.
	// Selection and forwarding share it across retries of this execution.
	ctx = routing.WithModelAttributes(ctx, d.Attributes)
	session := &runSession{
		ctx:              ctx,
		runner:           d,
		group:            group,
		allowUpstream:    allowUpstream,
		groupMappedModel: requeststate.FirstNonEmpty(groupMappedModel, run.Model),
		headerHashKey:    headerHashKey,
		run:              run,
		prompt:           payload.Prompt,
		request:          ConstructIR(run, payload),
		initial:          initial,
	}
	gatewaymedia.RunImages(ctx, gatewaymedia.GenerationRequest{
		MaxSwitches:    maxSwitches,
		RoutingStarted: time.Now(),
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
		return nil, creative.ClassifyCreativeUpstreamFailure(
			http.StatusGatewayTimeout,
			creative.CreativeErrorCodeUpstreamUnavailable,
			"",
			"",
			payload.Prompt,
			true,
		)
	}
	if !session.hasLastDiag && session.sawSaturatedCandidate {
		return nil, creative.ErrCreativeExecutionPending
	}
	if session.terminalErr == nil {
		session.terminalErr = creative.ClassifyCreativeUpstreamFailure(
			http.StatusBadGateway,
			creative.CreativeErrorCodeUpstreamUnavailable,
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
func (s *runSession) SelectGeneration(ctx context.Context, excluded map[int64]struct{}) (gatewaymedia.GenerationSelection, bool, error) {
	s.currentSel = nil
	s.currentModel = ""
	s.currentRel = nil
	routes := s.candidateRoutes()

	if initial := s.initial; initial != nil && initial.Provider != nil {
		s.initial = nil
		id := initial.Provider.Record.ID
		if _, skipped := excluded[id]; !skipped {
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
	return gatewaymedia.GenerationSelection{}, false, lastSelectErr
}

// ActivateGeneration satisfies GenerationPorts; current target state is already
// installed by SelectGeneration.
func (s *runSession) ActivateGeneration(_ gatewaymedia.GenerationSelection) {}

// GenerationEligible checks Grok quota eligibility when invoked by Grok loops.
func (s *runSession) GenerationEligible(ctx context.Context, _ gatewaymedia.GenerationSelection) (bool, string, error) {
	if s.currentSel == nil || s.currentSel.Provider == nil {
		return false, "missing_provider", nil
	}
	return gatewayprovider.CheckGrokMediaEligibility(ctx, s.currentSel.Provider, s.runner.GrokProber)
}

// AcquireGeneration hands the already-acquired provider slot release callback to
// gatewaymedia.RunImages so the slot is released as soon as ForwardGeneration returns.
func (s *runSession) AcquireGeneration(_ context.Context, _ gatewaymedia.GenerationSelection) (func(), bool) {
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
func (s *runSession) ForwardGeneration(ctx context.Context, _ gatewaymedia.GenerationSelection, _ []byte) gatewaymedia.GenerationOutcome {
	if s.currentSel == nil || s.currentSel.Provider == nil {
		err := creative.CreativeNonRetryableError("selected image provider is unavailable")
		s.terminalErr = err
		return gatewaymedia.GenerationOutcome{Err: err, ImageError: true, ImageErrorRetryable: false}
	}
	prov := s.currentSel.Provider
	execCtx := s.prepareAttemptContext(ctx)
	started := time.Now()
	diag := *s.runner.ExecuteIR(execCtx, prov, s.request)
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
		outcome := gatewaymedia.GenerationOutcome{
			Err:           diag.FailoverErr,
			OutputChanged: false,
		}
		if failoverErr, ok := errors.AsType[*forwardcore.UpstreamFailoverError](diag.FailoverErr); ok {
			outcome.Failure = failoverErr.RetryFailure()
			outcome.ReportFailure = failoverErr.ShouldReportProviderScheduleFailure()
		}
		return outcome
	}

	if diag.TerminalErr != nil {
		s.appendOpsAttemptEvent(prov, diag, "http_error")
		s.terminalErr = diag.TerminalErr
		return gatewaymedia.GenerationOutcome{
			Err:                 diag.TerminalErr,
			ImageError:          true,
			ImageErrorRetryable: !diag.UserError && creative.IsRetryableCreativeError(diag.TerminalErr),
			ImageErrorStatus:    diag.StatusCode,
			ImageErrorType:      diag.ErrorType,
			ImageErrorCode:      diag.ErrorCode,
		}
	}

	genResult := &forwardcore.OpenAIResult{
		RequestID:     diag.RequestID,
		Model:         s.run.Model,
		UpstreamModel: s.currentModel,
		ImageCount:    diag.ObservedImages,
	}
	return gatewaymedia.GenerationOutcome{Result: genResult}
}

// ReportGeneration updates scheduler EWMA and load-awareness metrics for the
// completed or failed attempt, skipping negative penalties on cancellations and
// user-input rejections.
func (s *runSession) ReportGeneration(ctx context.Context, _ gatewaymedia.GenerationSelection, _ *forwardcore.OpenAIResult, success bool, err error) {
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
func (s *runSession) CompleteGeneration(ctx context.Context, _ gatewaymedia.GenerationSelection, result *forwardcore.OpenAIResult) {
	s.ReportGeneration(ctx, gatewaymedia.GenerationSelection{}, result, true, nil)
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
	image := s.currentDiag.Response.Parts[0].Media
	s.completedResult = &creative.CreativeExecuteResult{
		ServedImageQuality: s.currentDiag.ServedImageQuality,
		Outputs:            []creative.CreativeOutput{{Bytes: image.Bytes, Mime: image.MIME}},
		ProviderID:         prov.Record.ID,
		Platform:           prov.Record.Platform,
		UpstreamModel:      s.currentModel,
		ReferenceModel:     referenceModel,
		ServiceTier:        s.currentDiag.ServiceTier,
		Usage:              s.currentDiag.creativeUsage(),
	}
}

// SwitchGeneration satisfies GenerationPorts when RunImages transitions providers.
func (s *runSession) SwitchGeneration(_ gatewaymedia.GenerationSelection) {}

// StopGeneration429 applies configured OAuth 429 switch limits when bound.
func (s *runSession) StopGeneration429(_ gatewaymedia.GenerationSelection, statusCode int, switches int) bool {
	if s.runner.StopOAuth429 == nil || s.currentSel == nil || s.currentSel.Provider == nil {
		return false
	}
	return s.runner.StopOAuth429(s.currentSel.Provider, statusCode, switches, &s.oauth429)
}

// GenerationClientGone reports whether the worker lease context has cancelled.
func (s *runSession) GenerationClientGone() bool {
	return s.ctx != nil && s.ctx.Err() != nil
}

// ObserveGeneration captures routing elapsed latency across RunImages phases.
func (s *runSession) ObserveGeneration(event gatewaymedia.GenerationEvent) {
	if event.Kind == "routing" {
		s.routingLatencyMs = event.Elapsed.Milliseconds()
	}
}

// EndGeneration converts terminal exhaustion or empty-selection states into a
// sanitized CreativeUpstreamError carrying retry eligibility for queue workers.
func (s *runSession) EndGeneration(failure gatewaymedia.GenerationFailure) {
	if s.terminalErr != nil {
		return
	}
	if s.hasLastDiag {
		d := s.lastDiag
		retryable := d.Retryable || d.FailoverErr != nil
		s.terminalErr = creative.ClassifyCreativeUpstreamFailure(
			d.StatusCode,
			d.ErrorCode,
			d.ErrorType,
			d.RawMessage,
			s.prompt,
			retryable,
		)
		return
	}
	// Omit raw internal scheduler or database errors when no upstream exchange
	// ran so persisted public task diagnostics never expose infrastructure details.
	s.terminalErr = creative.ClassifyCreativeUpstreamFailure(
		http.StatusServiceUnavailable,
		creative.CreativeErrorCodeUpstreamUnavailable,
		"",
		"",
		s.prompt,
		true,
	)
}

// candidateRoutes returns authorized entry points for the requested
// operation and output format, ordering any saved run.Platform hint first.
func (s *runSession) candidateRoutes() []creative.OperationRoute {
	var allows func(protocol.ProtocolID) bool
	if s.group != nil {
		if !s.group.IsActive() || s.group.ClaudeCodeOnly {
			return nil
		}
		allows = s.group.AllowsClientProtocol
	}
	return creative.ExecutionRoutes(s.ctx, s.run, s.groupMappedModel, s.request.Image.ThinkingLevel, allows)
}

// SelectCreative applies the same scheduler and animation gate during
// admission and replacement. The caller supplies the current group route.
func (d *Dependencies) SelectCreative(ctx context.Context, platform string, run creative.CreativeRun, excluded map[int64]struct{}) (*gatewayprovider.SelectionResult, error) {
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
		return nil, creative.CreativeNonRetryableError("creative provider has no eligible image route")
	}
	if _, err = gatewayprovider.ResolveImageCapabilities(ctx, target, d.Attributes); err != nil {
		return nil, err
	}
	return target, nil
}

// admit checks both a pre-acquired slot and a newly selected provider against
// the current group mapping. A slot acquired during Prepare carries no authority
// to use a model that is no longer allowed when execution starts.
func (s *runSession) admit(ctx context.Context, route creative.OperationRoute, sel *gatewayprovider.SelectionResult) (gatewaymedia.GenerationSelection, bool) {
	if sel.Provider.Record.Platform != route.Platform {
		return gatewaymedia.GenerationSelection{}, false
	}
	s.currentRoute = route
	ctx = s.prepareAttemptContext(ctx)
	target, err := s.runner.ResolveCreativeTarget(ctx, sel.Provider, s.groupMappedModel)
	if err != nil {
		return gatewaymedia.GenerationSelection{}, false
	}
	model := target.Capabilities.Target.Model
	if s.allowUpstream != nil && !s.allowUpstream(model) {
		return gatewaymedia.GenerationSelection{}, false
	}
	if !s.supportsCreativeOptions(target) {
		return gatewaymedia.GenerationSelection{}, false
	}
	selected := *sel
	selected.Provider = target
	s.currentSel = &selected
	s.currentModel = model
	s.currentRel = WrapIdempotentRelease(sel.ReleaseFunc)
	return gatewaymedia.GenerationSelection{
		Provider:   gatewayprovider.ExecutionSnapshot(target),
		RetryLimit: target.View().GetPoolModeRetryCount(),
	}, true
}

// supportsCreativeOptions keeps explicit studio controls strict when trying a
// different provider. Public protocol conversions may approximate optional
// controls and report losses, while these choices were validated at submission.
func (s *runSession) supportsCreativeOptions(target *gatewayprovider.ExecutionProvider) bool {
	o := s.request.Image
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
	if s.run.Platform == platform && (!creative.ExecutionRouteSupportsImageSize(media, o.Size) ||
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
func CreativeRouteContext(ctx context.Context, group *routing.Group, route creative.OperationRoute, run creative.CreativeRun, mapped string, intent protocol.ImageIntent) context.Context {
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
	safeMsg := creative.SanitizeCreativeDiagnosticMessage(diag.RawMessage, s.prompt)
	if safeMsg == "" {
		safeMsg = creative.DefaultCreativeErrorMessage(diag.ErrorCode, diag.StatusCode)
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
	} else if upErr, ok := errors.AsType[*creative.CreativeUpstreamError](s.terminalErr); ok {
		errMsg = upErr.Message
		if upErr.Code != "" {
			errType = strings.ToLower(upErr.Code)
		}
		if isUserInputErrorCode(upErr.Code) {
			isBusinessLimited = true
		}
	} else if s.terminalErr != nil {
		errMsg = creative.SanitizeCreativeDiagnosticMessage(s.terminalErr.Error(), s.prompt)
	}
	if errMsg == "" {
		errMsg = creative.DefaultCreativeErrorMessage(s.lastDiag.ErrorCode, statusCode)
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
	if safeUpstream := creative.SanitizeCreativeDiagnosticMessage(s.lastDiag.RawMessage, s.prompt); safeUpstream != "" {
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
