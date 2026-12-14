package app

import (
	"context"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	creativeprovider "github.com/TokenFlux/TokenRouter/internal/creative/provider"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/media"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/googleforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/imageforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// creative_executor.go wires Creative Studio task execution to the shared
// Gin-free imageforward failover runner, provider health observers, error
// passthrough rules, and zero-prompt-retention Ops logging.
// Creative tasks validate current group policy and admit an initial provider
// slot during Prepare so temporary capacity shortages stay queued without
// burning retry attempts. Once running, Execute hands that initial admission to
// imageforward.Runner, which drives gateway/media.RunImages across all eligible
// providers in the group (including mixed-platform groups) while updating
// provider health and recording sanitized Ops error timelines.

// provideCreativeExecutor binds group policy, initial provider admission, and
// shared in-turn failover execution for Creative Studio workers. Missing or
// nonpositive timeout and switch settings default to five minutes and three
// provider transitions, while nil target or selector dependencies disable their
// corresponding platform routes.
func provideCreativeExecutor(
	cfg *config.Config,
	groups creativeprovider.ExecutionGroups,
	targets *gatewayprovider.CreativeTargets,
	generic *selection.Generic,
	choices *selection.Compatible,
	attributes *routing.ModelAttributeService,
) *creative.Executor {
	timeout := 5 * time.Minute
	maxSwitches := 3
	var headerHashKey []byte
	if cfg != nil {
		if cfg.Creative.ExecuteTimeoutSeconds > 0 {
			timeout = time.Duration(cfg.Creative.ExecuteTimeoutSeconds) * time.Second
		}
		if cfg.Gateway.Failover.MaxProviderSwitches > 0 {
			maxSwitches = cfg.Gateway.Failover.MaxProviderSwitches
		}
		headerHashKey = apikey.DeriveHeaderIdentityHashKey(cfg.Auth.JWT.Secret)
	}
	var runner *imageforward.Runner
	if targets != nil {
		deps := imageforward.Dependencies{
			ImageLimits:      imageLimits(cfg),
			ImageResponses:   targets.ImageResponses,
			Requests:         targets.Requests,
			Credentials:      targets.Credentials,
			Identity:         targets.Identity,
			Transport:        targets.Transport,
			Routes:           targets.Routes,
			GeminiTokens:     targets.GeminiTokens,
			Attributes:       attributes,
			OpenAIHealth:     targets.OpenAIHealth,
			ImageCooldown:    targets.ImageCooldown,
			GrokHealth:       targets.GrokHealth,
			GrokProber:       targets.GrokProber,
			GeminiHealth:     targets.GeminiHealth,
			ErrorRules:       targets.ErrorRules,
			OpsService:       targets.OpsService,
			OpsQueue:         targets.OpsQueue,
			SelectCompatible: choices,
			SelectGeneric:    generic,
			StopOAuth429:     targets.StopOAuth429,
			Enter:            targets.Enter,
			MaxSwitches:      maxSwitches,
		}
		if targets.MaxSwitches > 0 {
			deps.MaxSwitches = targets.MaxSwitches
		}
		runner = imageforward.NewRunner(deps)
	}

	out := &creative.Executor{
		MaxOutputBytes:      imageLimits(cfg).OutputBytes,
		Timeout:             timeout,
		Attributes:          attributes,
		AllowMixedPlatforms: true,
	}
	if groups != nil {
		out.Group = func(ctx context.Context, id int64) (*creative.ExecutionGroup, error) {
			group, err := groups.GetByIDLite(ctx, id)
			if group == nil {
				return nil, err
			}
			value := &creative.ExecutionGroup{
				RoutingPolicy: group.RoutingPolicy.Clone(),
				AllowsOperation: func(platform, operation string) bool {
					if operation == creative.CreativeOperationInpaint && platform != capability.PlatformOpenAI {
						return false
					}
					return group.IsActive() && !group.ClaudeCodeOnly && group.AllowsClientProtocol(creative.OperationProtocol(platform, operation))
				},
			}
			value.ConfigureContext = func(ctx context.Context, platform, operation string) context.Context {
				return requeststate.WithClientProtocol(requeststate.WithGroup(apikey.WithForcePlatform(ctx, platform), group), creative.OperationProtocol(platform, operation))
			}
			return value, err
		}
	}

	project := func(result *gatewayprovider.SelectionResult, err error) (*creative.Selection, error) {
		if result == nil || result.Provider == nil {
			return nil, err
		}
		value := result.Provider
		idempotentRelease := imageforward.WrapIdempotentRelease(result.ReleaseFunc)
		sel := &creative.Selection{
			ProviderID: value.Record.ID,
			Platform:   value.Record.Platform,
			Acquired:   result.Acquired,
			Waiting:    result.WaitPlan != nil,
			Release:    idempotentRelease,
		}
		sel.ResolveAttributes = func(ctx context.Context, model string) (modelrules.Resolution, error) {
			return gatewayprovider.ResolveModelAttributes(ctx, value, model, attributes)
		}
		sel.ResolveModel = func(ctx context.Context, model string) string {
			policy := gatewayprovider.ExecutionModelPolicy(value)
			if !policy.Supports(ctx, model) {
				return ""
			}
			return policy.UpstreamModel(ctx, model)
		}
		sel.ExecuteAttempt = func(ctx context.Context, run creative.CreativeRun, payload creative.CreativeRunPayload, initialUpstreamModel string) (*creative.CreativeExecuteResult, error) {
			if runner == nil {
				return nil, creative.CreativeNonRetryableError("creative image runner is not configured")
			}
			if groups == nil {
				return nil, creative.CreativeNonRetryableError("creative group reader is not configured")
			}
			rawGroup, groupErr := groups.GetByIDLite(ctx, run.GroupID)
			if groupErr != nil {
				return nil, groupErr
			}
			if rawGroup == nil {
				return nil, creative.CreativeNonRetryableError("creative group %d is unavailable", run.GroupID)
			}
			currentGroup := routing.CloneGroup(rawGroup)
			if !currentGroup.IsActive() || currentGroup.ClaudeCodeOnly || !currentGroup.AllowImageGeneration {
				return nil, creative.CreativeNonRetryableError("creative group %d does not permit image generation", run.GroupID)
			}
			groupMappedModel, allowed, allowUpstream := creative.ResolveCreativeGroupModelPolicy(currentGroup.RoutingPolicy, run.Model)
			if !allowed {
				return nil, creative.CreativeNonRetryableError("creative model %s is restricted by group %d", run.Model, run.GroupID)
			}
			if groupMappedModel == "" {
				groupMappedModel = strings.TrimSpace(run.Model)
			}
			execCtx := ctx
			if run.RunID != "" && telemetry.RequestIDValue(execCtx) == "" {
				execCtx = context.WithValue(execCtx, telemetry.RequestID, run.RunID)
			}
			return runner.Execute(
				execCtx,
				currentGroup,
				allowUpstream,
				groupMappedModel,
				headerHashKey,
				&imageforward.InitialSelection{
					Selection:     result,
					UpstreamModel: initialUpstreamModel,
					Release:       idempotentRelease,
				},
				run,
				payload,
			)
		}
		return sel, err
	}

	if targets != nil && choices != nil {
		out.OpenAI = func(ctx context.Context, run creative.CreativeRun) (*creative.Selection, error) {
			id := run.GroupID
			ctx = media.WithImageGIFRequirement(ctx, run.FrameCount > 0 || creative.OutputFormatFromMIME(run.ResponseMIMEType) == "gif")
			value, _, err := choices.SelectProviderWithSchedulerForImages(ctx, &id, "", run.Model, nil, provider.OpenAIImagesCapabilityNative)
			return project(value, err)
		}
		out.Grok = func(ctx context.Context, run creative.CreativeRun) (*creative.Selection, error) {
			if run.Operation == creative.CreativeOperationInpaint || run.FrameCount > 0 || creative.OutputFormatFromMIME(run.ResponseMIMEType) == "gif" {
				return nil, nil
			}
			id := run.GroupID
			value, _, err := choices.SelectProviderWithSchedulerForCapability(
				ctx,
				&id,
				"",
				"",
				run.Model,
				nil,
				egress.OpenAIUpstreamTransportHTTPSSE,
				provider.OpenAIEndpointCapabilityGrokMediaGeneration,
				false,
				false,
				capability.PlatformGrok,
			)
			return project(value, err)
		}
	}
	if generic != nil {
		out.Gemini = func(ctx context.Context, run creative.CreativeRun) (*creative.Selection, error) {
			if run.Operation == creative.CreativeOperationInpaint || run.FrameCount > 0 || creative.OutputFormatFromMIME(run.ResponseMIMEType) == "gif" {
				return nil, nil
			}
			id := run.GroupID
			value, err := generic.SelectProviderWithLoadAwareness(ctx, &id, "", run.Model, nil)
			return project(value, err)
		}
	}
	return out
}

// provideCreativeTargets connects Creative Studio execution to shared request
// transport, credentials, provider health observers, error passthrough rules,
// and the Ops batch error queue. Nil executors leave their optional callbacks
// unset, and MaxSwitches defaults to three when unconfigured.
func provideCreativeTargets(
	cfg *config.Config,
	auxiliary *gatewayhttp.OpenAIAuxiliary,
	images *gatewayhttp.OpenAIImagesExecutor,
	grokExec *gatewayhttp.GrokExecutor,
	grokProber *provider.GrokQuotaService,
	geminiForward *googleforward.Gemini,
	tokens *provider.GeminiTokenSource,
	_ *provideradapter.UpstreamHealth,
	errorRules *errorpolicy.ErrorPassthroughService,
	opsService *ops.OpsService,
	opsQueue *ops.ErrorLogQueue,
	activity *gatewayRequestActivity,
) *gatewayprovider.CreativeTargets {
	maxSwitches := 3
	if cfg != nil && cfg.Gateway.Failover.MaxProviderSwitches > 0 {
		maxSwitches = cfg.Gateway.Failover.MaxProviderSwitches
	}
	out := &gatewayprovider.CreativeTargets{
		Routes:       provideGrokRoutes(cfg, nil),
		GeminiTokens: tokens,
		GrokProber:   grokProber,
		ErrorRules:   errorRules,
		OpsService:   opsService,
		OpsQueue:     opsQueue,
		StopOAuth429: stopOpenAI429,
		MaxSwitches:  maxSwitches,
	}
	if activity != nil {
		out.Enter = activity.Enter
	}
	if auxiliary != nil && auxiliary.Requests != nil {
		requests := auxiliary.Requests
		out.Requests = requests
		out.ImageResponses = requests.BuildImageResponses
		out.Credentials = requests.Credentials
		out.Identity = requests.Identity
		out.Transport = requests.Transport
	}
	if images != nil {
		out.ImageCooldown = images.Cooldown
		if images.Output != nil {
			out.OpenAIHealth = images.Output.Health
		}
	}
	if grokExec != nil {
		out.GrokHealth = grokExec.Health
		out.Routes = grokExec.Routes
	}
	if geminiForward != nil {
		out.GeminiHealth = geminiForward.Errors
	}
	return out
}
