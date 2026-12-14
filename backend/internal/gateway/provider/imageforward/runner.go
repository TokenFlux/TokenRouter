package imageforward

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewaymedia "github.com/TokenFlux/TokenRouter/internal/gateway/media"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// runner.go drives multi-provider image execution and same-turn failover across
// OpenAI, Gemini, and Grok accounts using gateway/media.RunImages.
// Asynchronous Creative Studio runs and synchronous gateway media flows share
// this Gin-free orchestrator so transient 429 or 5xx responses exclude the
// failing provider immediately within the same turn, including across
// mixed-platform groups that combine OpenAI-compatible relays with native
// Gemini or Grok accounts.
//
// Each candidate provider's resolved upstream model and media capabilities are
// checked against group policy and requested operation/format before forwarding.
// Attempt diagnostics are scrubbed of prompt echoes, credentials, and raw
// bodies before asynchronous submission to ops.ErrorLogQueue.

// Runner orchestrates multi-provider image generation with in-turn failover,
// scheduler EWMA feedback, and zero-prompt-retention Ops logging.
type Runner struct {
	Deps Dependencies // shared Gin-free execution, selection, health, and Ops dependencies
}

// runSession implements gatewaymedia.GenerationPorts for one Execute invocation.
type runSession struct {
	runner           *Runner                     // owning failover runner and shared dependencies
	group            *routing.Group              // cloned target group snapshot for this run
	allowUpstream    func(string) bool           // group upstream allowlist predicate
	groupMappedModel string                      // model ID after group-level mapping
	headerHashKey    []byte                      // HMAC key for session affinity hashing
	run              creative.CreativeRun        // persisted creative task metadata
	payload          creative.CreativeRunPayload // transient prompt and input media payload
	// ctx, initial, initialConsumed, and sawSaturatedCandidate coordinate early
	// lease cancellation, one-time consumption of the pre-admitted attempt-zero
	// provider slot, and concurrency requeue signaling when all candidates are busy.
	ctx                   context.Context   // execution lease context checked for early cancellation
	initial               *InitialSelection // optional pre-admitted initial provider selection
	initialConsumed       bool              // true once attempt zero consumes initial
	sawSaturatedCandidate bool              // true when at least one eligible provider lacked a free slot

	// currentSel, currentModel, currentRel, currentDiag, lastDiag, and
	// hasLastDiag track per-attempt selection and failure observations across
	// RunImages callbacks.
	currentSel   *gatewayprovider.SelectionResult // active attempt scheduler selection
	currentModel string                           // validated upstream model for currentSel
	currentRel   func()                           // idempotent slot release for currentSel
	currentDiag  attemptDiagnostics               // diagnostics from the active exchange
	lastDiag     attemptDiagnostics               // most recent failed attempt diagnostics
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

// NewRunner constructs a Gin-free image failover runner with shared dependencies.
func NewRunner(deps Dependencies) *Runner {
	if deps.MaxSwitches <= 0 {
		deps.MaxSwitches = 3
	}
	return &Runner{Deps: deps}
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
func (r *Runner) Execute(
	ctx context.Context,
	group *routing.Group,
	allowUpstream func(string) bool,
	groupMappedModel string,
	headerHashKey []byte,
	initial *InitialSelection,
	run creative.CreativeRun,
	payload creative.CreativeRunPayload,
) (*creative.CreativeExecuteResult, error) {
	if r == nil {
		return nil, errors.New("imageforward runner is not configured")
	}
	maxSwitches := r.Deps.MaxSwitches
	if maxSwitches <= 0 {
		maxSwitches = 3
	}
	session := &runSession{
		ctx:              ctx,
		runner:           r,
		group:            group,
		allowUpstream:    allowUpstream,
		groupMappedModel: groupMappedModel,
		headerHashKey:    headerHashKey,
		run:              run,
		payload:          payload,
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

	if !s.initialConsumed && s.initial != nil && s.initial.Selection != nil && s.initial.Selection.Provider != nil {
		s.initialConsumed = true
		prov := s.initial.Selection.Provider
		if _, isExcluded := excluded[prov.Record.ID]; !isExcluded {
			if s.supportsCandidateRoute(ctx, prov, s.initial.UpstreamModel) {
				s.currentSel = s.initial.Selection
				s.currentModel = s.initial.UpstreamModel
				s.currentRel = WrapIdempotentRelease(s.initial.Release)
				return gatewaymedia.GenerationSelection{
					Provider:   gatewayprovider.ExecutionSnapshot(prov),
					RetryLimit: prov.View().GetPoolModeRetryCount(),
				}, true, nil
			}
			// Release the initial slot immediately when route validation rejects it
			// before trying sibling providers in the group.
			if s.initial.Release != nil {
				s.initial.Release()
			}
			excluded[prov.Record.ID] = struct{}{}
		}
	}

	platforms := s.candidatePlatforms()
	localExcluded := make(map[int64]struct{}, len(excluded)+4)
	for id := range excluded {
		localExcluded[id] = struct{}{}
	}

	var lastSelectErr error
	for _, platform := range platforms {
		for {
			sel, selectErr := s.selectForPlatform(ctx, platform, localExcluded)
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
			rel := WrapIdempotentRelease(sel.ReleaseFunc)
			upstreamModel := s.resolveProviderUpstreamModel(ctx, platform, sel.Provider)
			if upstreamModel == "" || !s.supportsCandidateRoute(ctx, sel.Provider, upstreamModel) {
				if rel != nil {
					rel()
				}
				localExcluded[providerID] = struct{}{}
				excluded[providerID] = struct{}{}
				continue
			}
			s.currentSel = sel
			s.currentModel = upstreamModel
			s.currentRel = rel
			return gatewaymedia.GenerationSelection{
				Provider:   gatewayprovider.ExecutionSnapshot(sel.Provider),
				RetryLimit: sel.Provider.View().GetPoolModeRetryCount(),
			}, true, nil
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
	return gatewayprovider.CheckGrokMediaEligibility(ctx, s.currentSel.Provider, s.runner.Deps.GrokProber)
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
	execCtx := s.prepareAttemptContext(ctx, prov.Record.Platform)
	started := time.Now()
	diag := s.runner.Deps.executeProviderAttempt(execCtx, prov, s.run, s.payload, s.currentModel)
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
		ImageCount:    len(diag.Outputs),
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
		if s.runner.Deps.SelectCompatible != nil {
			s.runner.Deps.SelectCompatible.ReportOpenAIProviderScheduleResultForSelection(
				s.currentSel,
				prov.Record.ID,
				s.currentModel,
				success,
				nil,
			)
		}
	case capability.PlatformGemini:
		if s.runner.Deps.SelectGeneric != nil {
			s.runner.Deps.SelectGeneric.ReportAdvancedProviderScheduleResult(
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
	upstreamModel := s.currentModel
	if strings.TrimSpace(s.currentDiag.ModelVersion) != "" && upstreamModel == "" {
		upstreamModel = strings.TrimSpace(s.currentDiag.ModelVersion)
	}
	var referenceModel string
	if prov != nil && prov.Capabilities != nil {
		referenceModel = prov.Capabilities.ReferenceModel
		if referenceModel == "" {
			referenceModel = prov.Capabilities.Target.AttributeModel
		}
	}
	s.completedResult = &creative.CreativeExecuteResult{
		ServedImageQuality: s.currentDiag.ServedImageQuality, Outputs: s.currentDiag.Outputs,
		ProviderID:     prov.Record.ID,
		Platform:       prov.Record.Platform,
		UpstreamModel:  upstreamModel,
		ReferenceModel: referenceModel,
		ServiceTier:    s.currentDiag.ServiceTier,
		Usage:          s.currentDiag.Usage,
	}
}

// SwitchGeneration satisfies GenerationPorts when RunImages transitions providers.
func (s *runSession) SwitchGeneration(_ gatewaymedia.GenerationSelection) {}

// StopGeneration429 applies configured OAuth 429 switch limits when bound.
func (s *runSession) StopGeneration429(_ gatewaymedia.GenerationSelection, statusCode int, switches int) bool {
	if s.runner.Deps.StopOAuth429 == nil || s.currentSel == nil || s.currentSel.Provider == nil {
		return false
	}
	return s.runner.Deps.StopOAuth429(s.currentSel.Provider, statusCode, switches, &s.oauth429)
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
			s.payload.Prompt,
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
		s.payload.Prompt,
		true,
	)
}

// candidatePlatforms returns group-allowed platforms eligible for the requested
// operation and output format, ordering any saved run.Platform hint first.
func (s *runSession) candidatePlatforms() []string {
	outputFormat := ResolveRequestedOutputFormat(s.run, s.payload)
	modelHint := s.groupMappedModel
	if modelHint == "" {
		modelHint = s.run.Model
	}
	var referenceHint, authorHint string
	if s.runner != nil && s.runner.Deps.Attributes != nil && s.group != nil {
		session := routing.ModelAttributesFromContext(s.ctx)
		if session == nil {
			session = s.runner.Deps.Attributes.NewSession()
		}
		if resolved, resolveErr := session.Resolve(s.ctx, s.group.ID, modelrules.Target{
			Platform: capability.PlatformOpenAI,
			Model:    modelHint,
		}); resolveErr == nil {
			referenceHint = resolved.ReferenceModel
			authorHint = resolved.CanonicalAuthor
		}
	}
	base := creative.PreferredPlatformsForModel(modelHint, s.payload.ThinkingLevel, referenceHint, authorHint)
	if s.run.Operation == creative.CreativeOperationInpaint || outputFormat == "gif" || s.run.FrameCount > 0 {
		// Masked inpainting and animated GIF generation are supported only on
		// OpenAI-protocol image routes.
		base = []string{capability.PlatformOpenAI}
	}
	if s.run.Platform != "" && slices.Contains(base, s.run.Platform) {
		ordered := make([]string, 0, len(base))
		ordered = append(ordered, s.run.Platform)
		for _, p := range base {
			if p != s.run.Platform {
				ordered = append(ordered, p)
			}
		}
		base = ordered
	}
	out := make([]string, 0, len(base))
	for _, platform := range base {
		if s.group != nil {
			if !s.group.IsActive() || s.group.ClaudeCodeOnly || !s.group.AllowsClientProtocol(creative.OperationProtocol(platform, s.run.Operation)) {
				continue
			}
		}
		out = append(out, platform)
	}
	return out
}

// selectForPlatform queries the platform's load-aware scheduler excluding IDs
// already attempted or rejected during this run.
func (s *runSession) selectForPlatform(
	ctx context.Context,
	platform string,
	excluded map[int64]struct{},
) (*gatewayprovider.SelectionResult, error) {
	selCtx := s.prepareAttemptContext(ctx, platform)
	groupID := s.run.GroupID
	switch platform {
	case capability.PlatformOpenAI:
		if s.runner.Deps.SelectCompatible == nil {
			return nil, nil
		}
		selCtx = gatewaymedia.WithImageGIFRequirement(selCtx, ResolveRequestedOutputFormat(s.run, s.payload) == "gif" || s.run.FrameCount > 0)
		sel, _, err := s.runner.Deps.SelectCompatible.SelectProviderWithSchedulerForImages(
			selCtx,
			&groupID,
			"",
			s.run.Model,
			excluded,
			providercore.OpenAIImagesCapabilityNative,
		)
		return sel, err
	case capability.PlatformGrok:
		if s.runner.Deps.SelectCompatible == nil {
			return nil, nil
		}
		sel, _, err := s.runner.Deps.SelectCompatible.SelectProviderWithSchedulerForCapability(
			selCtx,
			&groupID,
			"",
			"",
			s.run.Model,
			excluded,
			egress.OpenAIUpstreamTransportHTTPSSE,
			providercore.OpenAIEndpointCapabilityGrokMediaGeneration,
			false,
			false,
			capability.PlatformGrok,
		)
		return sel, err
	case capability.PlatformGemini:
		if s.runner.Deps.SelectGeneric == nil {
			return nil, nil
		}
		return s.runner.Deps.SelectGeneric.SelectProviderWithLoadAwareness(
			selCtx,
			&groupID,
			"",
			s.run.Model,
			excluded,
		)
	default:
		return nil, nil
	}
}

// resolveProviderUpstreamModel maps groupMappedModel through target's execution
// model policy and checks group upstream allowlist restrictions.
func (s *runSession) resolveProviderUpstreamModel(
	ctx context.Context,
	platform string,
	target *gatewayprovider.ExecutionProvider,
) string {
	if target == nil || target.Record.Platform != platform {
		return ""
	}
	evalCtx := s.prepareAttemptContext(ctx, platform)
	policy := gatewayprovider.ExecutionModelPolicy(target)
	if !policy.Supports(evalCtx, s.groupMappedModel) {
		return ""
	}
	upstreamModel := strings.TrimSpace(policy.UpstreamModel(evalCtx, s.groupMappedModel))
	if upstreamModel == "" {
		return ""
	}
	if s.allowUpstream != nil && !s.allowUpstream(upstreamModel) {
		return ""
	}
	return upstreamModel
}

// supportsCandidateRoute verifies that target and upstreamModel support image
// generation plus any operation, GIF, or compression requirements of the run.
func (s *runSession) supportsCandidateRoute(
	ctx context.Context,
	target *gatewayprovider.ExecutionProvider,
	upstreamModel string,
) bool {
	if target == nil || strings.TrimSpace(upstreamModel) == "" {
		return false
	}
	if s.run.Operation == creative.CreativeOperationInpaint && target.Record.Platform != capability.PlatformOpenAI {
		return false
	}
	outputFormat := ResolveRequestedOutputFormat(s.run, s.payload)
	if (outputFormat == "gif" || s.run.FrameCount > 0) && target.Record.Platform != capability.PlatformOpenAI {
		return false
	}
	if s.payload.OutputCompression != nil && target.Record.Platform != capability.PlatformOpenAI {
		return false
	}
	if explicitFormat := strings.ToLower(strings.TrimSpace(s.payload.OutputFormat)); explicitFormat != "" && explicitFormat != "png" && target.Record.Platform != capability.PlatformOpenAI {
		return false
	}
	if s.payload.InputFidelity != "" && target.Record.Platform != capability.PlatformOpenAI {
		return false
	}
	if s.payload.Complexity != "" && target.Record.Platform != capability.PlatformOpenAI {
		return false
	}
	if s.payload.Style != "" && target.Record.Platform != capability.PlatformOpenAI {
		return false
	}
	if bg := strings.TrimSpace(s.payload.Background); bg != "" && !strings.EqualFold(bg, "auto") &&
		target.Record.Platform != capability.PlatformOpenAI && target.Record.Platform != capability.PlatformGemini {
		return false
	}
	if s.runner.Deps.Attributes == nil {
		return true
	}
	evalCtx := routing.WithModelAttributes(s.prepareAttemptContext(ctx, target.Record.Platform), s.runner.Deps.Attributes)
	resolved, err := gatewayprovider.ResolveModelAttributes(evalCtx, target, upstreamModel, s.runner.Deps.Attributes)
	if err != nil {
		return false
	}
	if resolved.Attributes.OutputModalities == nil || !slices.Contains(*resolved.Attributes.OutputModalities, "image") {
		return false
	}
	target.Capabilities = &resolved
	if outputFormat == "gif" || s.run.FrameCount > 0 {
		opProto := creative.OperationProtocol(target.Record.Platform, s.run.Operation)
		if gatewayprovider.RequireImageGIF(target, opProto, resolved.Attributes) != nil {
			return false
		}
	}
	if media := resolved.Attributes.Media; media != nil {
		if len(media.ImageOperations) > 0 && !slices.Contains(media.ImageOperations, s.run.Operation) {
			return false
		}
		if media.MaxReferenceImages != nil && len(s.payload.Sources) > *media.MaxReferenceImages {
			return false
		}
		if s.run.Platform == target.Record.Platform {
			imageSize := s.payload.ImageSize
			if imageSize == "" {
				imageSize = s.run.ImageSize
			}
			if !creative.ExecutionRouteSupportsImageSize(media, imageSize) {
				return false
			}
			if s.payload.AspectRatio != "" && media.AspectRatios != nil && !slices.Contains(media.AspectRatios, s.payload.AspectRatio) {
				return false
			}
		}
		if explicitFormat := strings.ToLower(strings.TrimSpace(s.payload.OutputFormat)); explicitFormat != "" && explicitFormat != "png" {
			if media.OutputFormats != nil && !slices.Contains(media.OutputFormats, explicitFormat) {
				return false
			}
		}
		if s.payload.OutputCompression != nil && media.OutputCompression != nil && !*media.OutputCompression {
			return false
		}
		if s.payload.InputFidelity != "" {
			if (media.InputFidelity != nil && !*media.InputFidelity) || (media.InputFidelities != nil && !slices.Contains(media.InputFidelities, s.payload.InputFidelity)) {
				return false
			}
		}
		if s.payload.Complexity != "" && media.Complexities != nil && !slices.Contains(media.Complexities, s.payload.Complexity) {
			return false
		}
		if s.payload.Style != "" && media.Styles != nil && !slices.Contains(media.Styles, s.payload.Style) {
			return false
		}
		if bg := strings.TrimSpace(s.payload.Background); bg != "" && !strings.EqualFold(bg, "auto") {
			if media.BackgroundOptions != nil && !slices.Contains(media.BackgroundOptions, bg) {
				return false
			}
			if target.Record.Platform != capability.PlatformOpenAI && len(media.BackgroundOptions) == 0 {
				return false
			}
		}
		if q := strings.TrimSpace(s.payload.Quality); q != "" && !strings.EqualFold(q, "auto") {
			if media.Qualities != nil && !slices.Contains(media.Qualities, q) {
				return false
			}
			if target.Record.Platform != capability.PlatformOpenAI && len(media.Qualities) == 0 {
				return false
			}
		}
	} else if bg := strings.TrimSpace(s.payload.Background); bg != "" && !strings.EqualFold(bg, "auto") && target.Record.Platform != capability.PlatformOpenAI {
		return false
	}
	if s.payload.ThinkingLevel != "" {
		if supported := resolved.Attributes.EffortSupport(s.payload.ThinkingLevel); supported != nil && !*supported {
			return false
		}
	}
	return true
}

// prepareAttemptContext attaches group, forced platform, client protocol, task
// access snapshot, and client model metadata to ctx for one attempt.
func (s *runSession) prepareAttemptContext(ctx context.Context, platform string) context.Context {
	out := routing.WithModelAttributes(ctx, s.runner.Deps.Attributes)
	out = apikey.WithForcePlatform(out, platform)
	if s.group != nil {
		out = requeststate.WithGroup(out, s.group)
	}
	out = requeststate.WithClientProtocol(out, creative.OperationProtocol(platform, s.run.Operation))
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
func (d attemptDiagnostics) upstreamStatus() int {
	if d.ObservedStatus > 0 {
		return d.ObservedStatus
	}
	return d.StatusCode
}

// appendOpsAttemptEvent appends a zero-prompt-retention upstream error event for
// Ops error timeline tracking.
func (s *runSession) appendOpsAttemptEvent(
	prov *gatewayprovider.ExecutionProvider,
	diag attemptDiagnostics,
	kind string,
) {
	if prov == nil || diag.SkipOps {
		return
	}
	safeMsg := creative.SanitizeCreativeDiagnosticMessage(diag.RawMessage, s.payload.Prompt)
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
	deps := s.runner.Deps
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
		errMsg = creative.SanitizeCreativeDiagnosticMessage(s.terminalErr.Error(), s.payload.Prompt)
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
	if safeUpstream := creative.SanitizeCreativeDiagnosticMessage(s.lastDiag.RawMessage, s.payload.Prompt); safeUpstream != "" {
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
