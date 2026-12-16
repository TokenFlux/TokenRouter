package app

import (
	"context"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	creativeprovider "github.com/TokenFlux/TokenRouter/internal/creative/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/googleforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/imageforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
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
// imageforward.Dependencies, which drives gateway/media.RunImages across all eligible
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
	targets *imageforward.Dependencies,
	generic *selection.Generic,
	choices *selection.Compatible,
	attributes *routing.ModelAttributeService,
) *creative.Executor {
	timeout := 5 * time.Minute
	var headerHashKey []byte
	if cfg != nil {
		if cfg.Creative.ExecuteTimeoutSeconds > 0 {
			timeout = time.Duration(cfg.Creative.ExecuteTimeoutSeconds) * time.Second
		}
		headerHashKey = apikey.DeriveHeaderIdentityHashKey(cfg.Auth.JWT.Secret)
	}
	var runner *imageforward.Dependencies
	if targets != nil {
		deps := *targets
		deps.Attributes = attributes
		if choices != nil {
			deps.SelectCompatible = choices
		}
		if generic != nil {
			deps.SelectGeneric = generic
		}
		runner = &deps
	}

	out := &creative.Executor{
		MaxOutputBytes: imageLimits(cfg).OutputBytes,
		Timeout:        timeout,
		Attributes:     attributes,
	}
	if groups != nil {
		out.Group = func(ctx context.Context, id int64) (*creative.ExecutionGroup, error) {
			group, err := groups.GetByIDLite(ctx, id)
			if group == nil {
				return nil, err
			}
			value := &creative.ExecutionGroup{
				RoutingPolicy: group.RoutingPolicy.Clone(),
				AllowsProtocol: func(source capability.ProtocolID) bool {
					return group.IsActive() && !group.ClaudeCodeOnly && group.AllowsClientProtocol(source)
				},
			}
			value.ConfigureContext = func(ctx context.Context, route creative.OperationRoute, run creative.CreativeRun, mapped string, intent protocol.ImageIntent) context.Context {
				return imageforward.CreativeRouteContext(ctx, group, route, run, mapped, intent)
			}
			return value, err
		}
	}

	project := func(result *gatewayprovider.SelectionResult, err error) (*creative.Selection, error) {
		if result == nil || result.Provider == nil {
			return nil, err
		}
		value := result.Provider
		initial := *result
		initial.ReleaseFunc = imageforward.WrapIdempotentRelease(result.ReleaseFunc)
		sel := &creative.Selection{
			ProviderID: value.Record.ID,
			Platform:   value.Record.Platform,
			Acquired:   result.Acquired,
			Waiting:    result.WaitPlan != nil,
			Release:    initial.ReleaseFunc,
		}
		sel.Resolve = func(ctx context.Context, groupModel string) (modelrules.Resolution, error) {
			target, err := runner.ResolveCreativeTarget(ctx, value, groupModel)
			if err != nil {
				return modelrules.Resolution{}, err
			}
			return *target.Capabilities, nil
		}
		sel.ExecuteAttempt = func(ctx context.Context, run creative.CreativeRun, payload creative.CreativeRunPayload) (*creative.CreativeExecuteResult, error) {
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
				&initial,
				run,
				payload,
			)
		}
		return sel, err
	}

	out.Select = func(ctx context.Context, platform string, run creative.CreativeRun) (*creative.Selection, error) {
		return project(runner.SelectCreative(ctx, platform, run, nil))
	}
	return out
}

// provideImageDependencies binds the gateway and Creative Studio to shared request
// transport, credentials, provider health observers, error passthrough rules,
// and the Ops batch error queue. Nil executors leave their optional callbacks
// unset, and MaxSwitches defaults to three when unconfigured.
func provideImageDependencies(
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
) *imageforward.Dependencies {
	maxSwitches := 3
	if cfg != nil && cfg.Gateway.Failover.MaxProviderSwitches > 0 {
		maxSwitches = cfg.Gateway.Failover.MaxProviderSwitches
	}
	out := &imageforward.Dependencies{
		ImageLimits:  imageLimits(cfg),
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
			out.StreamIdleTimeout = images.Output.ImageStreamInterval()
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

// provideImageConversion binds the client-facing codec and heartbeat settings.
func provideImageConversion(cfg *config.Config, targets *imageforward.Dependencies, attributes *routing.ModelAttributeService) *gatewayhttp.ImageConversion {
	deps := *targets
	deps.Attributes = attributes
	out := &gatewayhttp.ImageConversion{Dependencies: deps}
	if cfg != nil {
		out.Keepalive = time.Duration(cfg.Gateway.Images.StreamKeepaliveIntervalSeconds) * time.Second
	}
	return out
}
