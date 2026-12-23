package app

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	gatewaycatalogue "github.com/TokenFlux/TokenRouter/internal/gateway/provider/catalogue"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	identitypostgres "github.com/TokenFlux/TokenRouter/internal/identity/postgres"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	routinghttp "github.com/TokenFlux/TokenRouter/internal/routing/httpapi"
	routingdto "github.com/TokenFlux/TokenRouter/internal/routing/httpapi/dto"
	routingpostgres "github.com/TokenFlux/TokenRouter/internal/routing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/settings"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// routing_marketplace.go assembles marketplace model display with shared
// routing, capacity, pricing, and public statistics. Model presentation also
// receives current attributes and availability probes. Its statistics adapter
// exposes dashboard token/user totals, while price and modality calls delegate
// to shared billing components so public presentation uses the assembled
// pricing readers. Personal browsing reads explicit grants and public-group
// denials from current user storage without passing identity records into
// routing or changing public visibility.

// marketplacePrices adapts billing quotes and model modalities for marketplace
// presentation.
type marketplacePrices struct {
	resolver   *billing.PriceResolver // group model quotes
	calculator *billing.Calculator    // catalog model modalities
}

// marketplaceStats narrows public dashboard counts for the marketplace
// homepage.
type marketplaceStats struct {
	source *usage.DashboardService // public dashboard totals
}

// marketplaceRuntimeMetrics adapts cached usage group-model performance reads
// for on-demand marketplace metric endpoints.
type marketplaceRuntimeMetrics struct {
	source *usage.DashboardService // cached usage metrics reader
}

// marketplaceGroupAccess narrows current user storage to marketplace group
// visibility lists.
type marketplaceGroupAccess struct {
	users identity.UserRepository // current identity storage reader
}

// GroupAccess reads explicit exclusive grants and public-group denials without
// administrator bypass. Missing or inactive accounts fail closed. Returned IDs
// are copied so callers cannot mutate the identity repository's loaded
// permission slices.
func (a marketplaceGroupAccess) GroupAccess(ctx context.Context, userID int64) (routing.MarketplaceAccess, error) {
	user, err := a.users.GetByID(ctx, userID)
	if err != nil {
		return routing.MarketplaceAccess{}, err
	}
	if user == nil || !user.IsActive() {
		return routing.MarketplaceAccess{}, apperror.Unauthorized("UNAUTHORIZED", "User not active")
	}
	return routing.MarketplaceAccess{
		AllowedGroups:        slices.Clone(user.AllowedGroups),
		DisabledPublicGroups: slices.Clone(user.DisabledPublicGroups),
	}, nil
}

// provideMarketplace binds groups, settings, requestable models, and
// price/capacity/runtime-metric presentation. cfg, catalogue, and attributes
// are required by construction; the marketplace retains the supplied timezone,
// runtime-metrics reader, and current model-attribute resolver for later queries.
func provideMarketplace(groups *routingpostgres.GroupStore, store *settings.Store, catalogue *routing.RequestableCatalogue, prices *billing.PriceResolver, calculator *billing.Calculator, capacity *routing.CapacityService, availability routing.GroupAvailabilityProbeRepository, cfg *config.Config, attributes *routing.ModelAttributeService, dashboard *usage.DashboardService) *routing.Marketplace {
	options := routing.MarketplaceOptions{Attributes: attributes.ResolveMarketplaceGroups, Timezone: cfg.Timezone, Now: time.Now, Warn: slog.Warn, RuntimeMetrics: marketplaceRuntimeMetrics{source: dashboard}}
	return routing.NewMarketplace(groups, store, catalogue, catalogue.Resolver, marketplacePrices{resolver: prices, calculator: calculator}, capacity, availability, options)
}

// GetGroupModelMetrics loads shared-cached runtime metrics for one group and
// candidate model set and maps them into routing snapshot values.
func (m marketplaceRuntimeMetrics) GetGroupModelMetrics(ctx context.Context, query routing.MarketplaceRuntimeMetricsQuery) (*routing.MarketplaceRuntimeMetricsSnapshot, error) {
	if m.source == nil {
		return nil, nil
	}
	res, _, err := m.source.GetGroupModelMetricsCached(ctx, usage.GroupModelMetricsQuery{
		GroupID:     query.GroupID,
		Models:      query.Models,
		StartTime:   query.StartTime,
		EndTime:     query.EndTime,
		Granularity: query.Granularity,
		Timezone:    query.Timezone,
	})
	if err != nil || res == nil {
		return nil, err
	}
	points := make([]routing.MarketplaceRuntimeMetricsPoint, 0, len(res.Points))
	for _, point := range res.Points {
		points = append(points, routing.MarketplaceRuntimeMetricsPoint{
			Bucket:                           point.Bucket,
			MarketplaceRuntimeMetricsSummary: marketplaceMetricsSummary(point.GroupModelMetricsSummary),
		})
	}
	return &routing.MarketplaceRuntimeMetricsSnapshot{
		Summary: marketplaceMetricsSummary(res.Summary),
		Points:  points,
	}, nil
}

// marketplaceMetricsSummary passes the weights for both buckets and the window
// to routing, where visibility and sample settings are applied together.
func marketplaceMetricsSummary(v usage.GroupModelMetricsSummary) routing.MarketplaceRuntimeMetricsSummary {
	return routing.MarketplaceRuntimeMetricsSummary{
		SampleCount:         v.SampleCount,
		TTFTSampleCount:     v.TTFTSampleCount,
		TPSSampleCount:      v.TPSSampleCount,
		DurationSampleCount: v.DurationSampleCount,
		TotalInputTokens:    v.TotalInputTokens,
		AvgTTFTMs:           v.AvgTTFTMs,
		AvgTPS:              v.AvgTPS,
		AvgCacheHitRate:     v.AvgCacheHitRate,
		AvgDurationMs:       v.AvgDurationMs,
	}
}

// PublicStats returns dashboard token and user counts for public marketplace
// display.
func (s marketplaceStats) PublicStats(ctx context.Context) (routingdto.ModelMarketplaceStats, error) {
	value, err := s.source.GetPublicDashboardStats(ctx)
	if err != nil {
		return routingdto.ModelMarketplaceStats{}, err
	}
	return routingdto.ModelMarketplaceStats{TodayTokens: value.TodayTokens, TotalTokens: value.TotalTokens, TotalUsers: value.TotalUsers}, nil
}

// ServiceTierPolicy returns the route tier evaluator for marketplace listings.
func (p marketplacePrices) ServiceTierPolicy(_ context.Context) routing.MarketplaceTierPolicy {
	return gatewaycatalogue.MarketplaceTierPolicy()
}

// Quote delegates the requested group/model, display multiplier, and optional
// route service-tier filter to billing public pricing.
func (p marketplacePrices) Quote(ctx context.Context, request routing.MarketplaceQuoteRequest) pricing.ModelDisplayPricing {
	return p.resolver.PublicQuote(ctx, billing.PublicQuoteInput{PricingInput: billing.PricingInput{
		Model: request.Model, GroupID: &request.GroupID,
	}, RateMultiplier: request.RateMultiplier, ServiceTiers: request.ServiceTiers})
}

// GroupQuoter captures one group's effective billing settings and returns a
// model-quoting closure. Versioned snapshots reuse settings across unchanged
// revisions and refresh atomically when a new pricing snapshot publishes.
func (p marketplacePrices) GroupQuoter(ctx context.Context, groupID int64) func(context.Context, routing.MarketplaceQuoteRequest) pricing.ModelDisplayPricing {
	quoteModel, _ := p.GroupQuoteSession(ctx, groupID)
	return quoteModel
}

// GroupQuoteSession captures one group's effective billing settings once and
// returns model and standalone DeepSeek tool quoting closures. Both closures
// read from the same atomic pricing snapshot so listings never split revisions.
func (p marketplacePrices) GroupQuoteSession(
	ctx context.Context,
	groupID int64,
) (
	func(context.Context, routing.MarketplaceQuoteRequest) pricing.ModelDisplayPricing,
	func(context.Context, string, float64) pricing.ModelDisplayPricing,
) {
	session := p.resolver.NewGroupPublicQuoteSession(ctx, groupID)
	quoteModel := func(callCtx context.Context, request routing.MarketplaceQuoteRequest) pricing.ModelDisplayPricing {
		return session.QuoteModel(callCtx, billing.PublicQuoteInput{
			PricingInput: billing.PricingInput{
				Model:   request.Model,
				GroupID: &request.GroupID,
			},
			RateMultiplier: request.RateMultiplier,
			ServiceTiers:   request.ServiceTiers,
		})
	}
	return quoteModel, session.QuoteDeepSeekTool
}

// GetModelModalities delegates input and output modality reads to the shared
// calculator.
func (p marketplacePrices) GetModelModalities(model string) ([]string, []string) {
	return p.calculator.GetModelModalities(model)
}

// QuoteDeepSeekTool delegates standalone DeepSeek tool operation quoting to the
// shared billing price resolver.
func (p marketplacePrices) QuoteDeepSeekTool(ctx context.Context, groupID int64, tool string, rateMultiplier float64) pricing.ModelDisplayPricing {
	return p.resolver.PublicDeepSeekToolQuote(ctx, groupID, tool, rateMultiplier)
}

// provideMarketplaceHTTP combines the marketplace with public statistics and
// account group permissions. The identity store supplies fresh personal
// permissions independently of the homepage reader; the same handler serves
// separately registered visibility scopes.
func provideMarketplaceHTTP(core *routing.Marketplace, dashboard *usage.DashboardService, users *identitypostgres.UserStore) *routinghttp.MarketplaceHandler {
	return routinghttp.NewMarketplaceHandler(core, marketplaceStats{source: dashboard}, marketplaceGroupAccess{users: users})
}
