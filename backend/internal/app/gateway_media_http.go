package app

import (
	"context"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	audiohttp "github.com/TokenFlux/TokenRouter/internal/gateway/audio/httpapi"
	deepseekhttp "github.com/TokenFlux/TokenRouter/internal/gateway/deepseektools/httpapi"
	generationhttp "github.com/TokenFlux/TokenRouter/internal/gateway/generation/httpapi"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	inferencehttp "github.com/TokenFlux/TokenRouter/internal/gateway/inference/httpapi"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	realtimehttp "github.com/TokenFlux/TokenRouter/internal/gateway/realtime/httpapi"
	searchhttp "github.com/TokenFlux/TokenRouter/internal/gateway/searchtools/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	systemonehttp "github.com/TokenFlux/TokenRouter/internal/gateway/systemone/httpapi"
	gatewayvideo "github.com/TokenFlux/TokenRouter/internal/gateway/video"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	upstreamgrok "github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// gateway_media_http.go assembles each standalone operation with its own
// exchange and the shared request activity, funding and slot controls.

func provideOperationAdmission(
	common attemptsupport.Bindings, source *gatewayhttp.OpenAIResponsesExecutor,
	keys *apikey.APIKeyService, funding *admission.FundingAdmission,
	resources *gatewayhttp.OpenAIHTTPResources, planner *gatewayadapter.RoutePlanner,
	cfg *config.Config, activity *gatewayRequestActivity,
) attemptsupport.Operation {
	op := attemptsupport.Operation{
		Common: common, Quota: keys, MaxSwitches: 3, PlanRoute: planner.PlanKey,
		AcquireUser: resources.AcquireUser, CheckFunding: funding.CheckKey,
		Dependencies: gatewayhttp.OpenAIDependencies{
			Handler: true, Gateway: source != nil, Keys: keys != nil, Funding: funding != nil,
			Concurrency: resources != nil && resources.Concurrency != nil && resources.Concurrency.Service() != nil,
		},
	}
	if cfg != nil && cfg.Gateway.Failover.MaxProviderSwitches > 0 {
		op.MaxSwitches = cfg.Gateway.Failover.MaxProviderSwitches
	}
	if activity != nil {
		op.BindRequestActivity(activity.Enter)
	}
	return op
}

func provideGenerationHTTP(
	op attemptsupport.Operation, guard *admission.APICostGuard, prices *billing.PriceResolver,
	resources *gatewayhttp.OpenAIHTTPResources, prober *provider.GrokQuotaService,
	cfg *config.Config, grok *gatewayhttp.GrokExecutor, video *gatewayvideo.VideoTasks,
	images *gatewayhttp.OpenAIImagesExecutor, cache session.GatewayCache,
) *generationhttp.Handler {
	h := &generationhttp.Handler{
		Operation: op, CostGuard: guard, Prices: prices, VideoTasks: video, EligibilityProber: prober,
		AcquireImage: resources.AcquireImage, Isolate: messageSessionIsolation(cache),
		SelectImages: op.Common.Selection.SelectImages, ForwardImages: images.ForwardImages,
		ForwardGrokMedia: grok.ForwardGrokMedia, VideoContent: grok.ForwardVideoContent,
	}
	if cfg != nil && cfg.Gateway.Images.NonstreamKeepaliveIntervalSeconds > 0 {
		h.ImageKeepalive = time.Duration(cfg.Gateway.Images.NonstreamKeepaliveIntervalSeconds) * time.Second
	}
	return h
}

func provideOperationHTTP(
	op attemptsupport.Operation, generation *generationhttp.Handler,
	systemOne *gatewayhttp.SystemOneExecutor, deepSeekTools *gatewayhttp.DeepSeekToolsExecutor,
	auxiliary *gatewayhttp.OpenAIAuxiliary, grok *gatewayhttp.GrokExecutor,
	credentials *gatewayhttp.RequestCredentialExecutor, search *searchhttp.Handler,
) gatewayhttp.OperationRoutes {
	inference := &inferencehttp.Handler{Operation: op, ForwardEmbeddings: auxiliary.ForwardEmbeddings, ForwardAlphaSearch: auxiliary.ForwardAlphaSearch}
	decisions := &systemonehttp.Handler{Operation: op, ForwardSystemOne: systemOne.Forward}
	tools := &deepseekhttp.Handler{Operation: op, DeepSeekTools: deepSeekTools.Forward}
	voice := &audiohttp.Handler{Operation: op, Voice: grok.ForwardGrokVoice}
	realtime := &realtimehttp.Handler{
		Operation: op, Credential: credentials.Resolve,
		OpenRealtime: func(ctx context.Context, a *gatewayadapter.ExecutionProvider, token, model string) (upstream.FrameConn, error) {
			return grok.OpenGrokRealtime(ctx, a, token, model)
		},
		RealtimeError: grok.HandleGrokRealtimeUpstreamError, RelayRealtime: grok.RelayGrokRealtimeFrames,
	}
	return gatewayhttp.OperationRoutes{
		Images: generation.Images, GrokVideoGeneration: generation.GrokVideoGeneration, GrokVideoStatus: generation.GrokVideoStatus,
		GrokVideoContent: generation.GrokVideoContent, GrokVideoEdit: generation.GrokVideoEdit, GrokVideoExtension: generation.GrokVideoExtension,
		Embeddings: inference.Embeddings, AlphaSearch: inference.AlphaSearch, SystemOne: decisions.SystemOne,
		DeepSeekSearch: tools.DeepSeekSearch, DeepSeekFetch: tools.DeepSeekFetch, DeepSeekASR: tools.DeepSeekASR, DeepSeekTTS: tools.DeepSeekTTS, DeepSeekOCR: tools.DeepSeekOCR,
		GrokVoice: voice.GrokVoice, GrokRealtime: realtime.GrokRealtime, WebSearch: search.WebSearch, XSearch: search.XSearch,
	}
}

// provideGrokVideoTasks binds video state with the cache's optional billing
// capability. Configured sticky seconds are passed as a duration to VideoTasks;
// absent cfg leaves the options for the media constructor to normalize.
func provideGrokVideoTasks(cache session.GatewayCache, cfg *config.Config) *gatewayvideo.VideoTasks {
	billing, _ := cache.(session.GrokVideoBillingCache)
	options := gatewayvideo.VideoOptions{DefaultModel: upstreamgrok.DefaultImagineVideoModel}
	if cfg != nil {
		// Video affinity receives the WebSocket sticky lifetime in configured seconds.
		options.StickyTTL = time.Duration(cfg.Scheduling.SessionAffinity.TTLSeconds) * time.Second
	}
	return gatewayvideo.NewVideoTasks(cache, billing, options)
}
