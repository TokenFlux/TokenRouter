package app

import (
	"context"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keypostgres "github.com/TokenFlux/TokenRouter/internal/apikey/postgres"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingpostgres "github.com/TokenFlux/TokenRouter/internal/billing/postgres"
	billingpricing "github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	creativehttp "github.com/TokenFlux/TokenRouter/internal/creative/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	identitypostgres "github.com/TokenFlux/TokenRouter/internal/identity/postgres"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/pkg/locale"
	"github.com/TokenFlux/TokenRouter/internal/pkg/querycache"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	providerpostgres "github.com/TokenFlux/TokenRouter/internal/provider/postgres"
	"github.com/TokenFlux/TokenRouter/internal/requestlog"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	routingpostgres "github.com/TokenFlux/TokenRouter/internal/routing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// creative_public.go constructs creative submission and result services and
// adapts stored users, providers, groups, and moderation results.
// Creative submissions and result delivery share task funding, transient
// storage, and usage recording. Stored groups are adapted with localized
// display text and cloned routing policies, while price and subscription
// callbacks evaluate the task's group at request time.

// creativeUsers reads stored users for creative submission access checks.
type creativeUsers struct {
	store *identitypostgres.UserStore // stored user reader
}

// creativeProviders converts stored providers into creative catalog provider
// entries.
type creativeProviders struct {
	store *providerpostgres.ProviderStore // stored provider reader
}

// creativeGroups reads localized routing groups for creative catalog access.
type creativeGroups struct {
	store *routingpostgres.GroupStore // stored group reader
}

// creativeModeration converts creative review inputs into content-moderation
// service calls.
type creativeModeration struct {
	service *moderation.ContentModerationService // content review service
}

// creativeCapturingLogWriter captures the final persistence error emitted by
// completion.Recorder.WriteUsage so creative settlement can retry failed writes.
type creativeCapturingLogWriter struct {
	repo completion.LogWriter
	err  error
}

// creativeCapturingBestEffortLogWriter preserves BestEffortLogWriter support
// while capturing the latest write error (cleared when fallback Create succeeds).
type creativeCapturingBestEffortLogWriter struct {
	*creativeCapturingLogWriter
	best completion.BestEffortLogWriter
}

// provideCreativePublic constructs creative submission and result services
// using required application dependencies. Transient results default to thirty
// minutes unless cfg supplies a positive TTL; managed Keys use the configured
// prefix, and usage recording receives a cloned row before delegation.
func provideCreativePublic(requests *requestlog.Service, repo creative.CreativeRunRepository, keys *keypostgres.KeyStore, users *identitypostgres.UserStore, providers *providerpostgres.ProviderStore, groups *routingpostgres.GroupStore, rates billing.UserGroupRateRepository, queue creative.CreativeRunQueue, transient creative.CreativeTransientStore, funds *billing.Funds, subscriptions *billingpostgres.SettlementStore, logs usage.UsageLogRepository, pricing *billing.PriceResolver, calculator *billing.Calculator, modelConfigs *routing.PricingConfigService, moderation *moderation.ContentModerationService, auth apikey.APIKeyAuthCacheInvalidator, settings *creative.RuntimeSettings, cfg *config.Config, outbox creative.CreativeRunOutboxRepository, attributes *routing.ModelAttributeService) *creative.Public {
	ttl := 30 * time.Minute
	if cfg.Creative.TransientTTLSeconds > 0 {
		ttl = time.Duration(cfg.Creative.TransientTTLSeconds) * time.Second
	}
	results := &creative.Results{
		Now:            time.Now,
		Repo:           repo,
		TransientStore: transient,
		Queue:          queue,
		Outbox:         outbox,
		Funding: creative.Funding{
			Store:   funds,
			Observe: creativeObserve,
			ResolveProviderQuota: func(ctx context.Context, run *creative.CreativeRun, actualBaseUSD float64, successCount int) (string, float64) {
				return resolveCreativeProviderQuota(ctx, providers, pricing, run, actualBaseUSD, successCount)
			},
		},
		TransientTTL:   ttl,
		Observe:        creativeObserve,
		InvalidateAuth: auth.InvalidateAuthCacheByUserID,
		ResolveActualBaseCost: func(ctx context.Context, run *creative.CreativeRun, upstreamModel, serviceTier, thinkingLevel string, tokenUsage creative.CreativeTokenUsage, outputCount int) (float64, bool) {
			return resolveCreativeActualTokenBaseCost(ctx, calculator, pricing, run, serviceTier, thinkingLevel, tokenUsage, outputCount)
		},
		ResolveActualImageUnitPrice: func(ctx context.Context, run *creative.CreativeRun, billingSize string) (float64, bool) {
			return resolveCreativeActualImageUnitPrice(ctx, pricing, run, billingSize)
		},
		EnrichUsageLog: func(ctx context.Context, run *creative.CreativeRun, row *usage.UsageLog) {
			enrichCreativeUsageLog(ctx, providers, pricing, calculator, run, row)
		},
	}
	snapshotLogs := completion.SnapshotLogWriter(logs)
	observeUsage := func(component, message string) { logging.LegacyPrintf(component, "%s", message) }
	// Result settlement passes a copied row to the shared recorder wrapped in a
	// per-call error-capturing LogWriter so failed usage writes return an error
	// and keep the creative settlement path retryable.
	results.RecordUsage = func(ctx context.Context, row *usage.UsageLog) error {
		if snapshotLogs == nil {
			return nil
		}
		capture := &creativeCapturingLogWriter{repo: snapshotLogs}
		var writer completion.LogWriter = capture
		if best, ok := snapshotLogs.(completion.BestEffortLogWriter); ok {
			writer = &creativeCapturingBestEffortLogWriter{creativeCapturingLogWriter: capture, best: best}
		}
		recorder := completion.NewRecorder(completion.Dependencies{
			RequestRecords: requests.Observe,
			Logs:           writer,
			Observe:        observeUsage,
		}, completion.RecorderOptions{})
		recorder.WriteUsage(ctx, querycache.Clone(row), "service.creative_settlement")
		return capture.err
	}
	managed := apikey.ManagedKeys{
		Store:      creativeManagedKeys{store: keys},
		Prefix:     cfg.APIKey.Prefix,
		ManagedBy:  creative.CreativeManagedBy,
		NamePrefix: "creative-studio",
	}
	return &creative.Public{
		Attributes:        attributes,
		Now:               time.Now,
		Repo:              repo,
		UserRepo:          creativeUsers{users},
		ProviderRepo:      creativeProviders{providers},
		GroupRepo:         creativeGroups{groups},
		UserGroupRateRepo: rates,
		Queue:             queue,
		TransientStore:    transient,
		Results:           results,
		Settings:          settings,
		UserNotFound:      identity.ErrUserNotFound,
		Observe:           creativeObserve,
		Options: creative.PublicOptions{
			Enabled:            cfg.Creative.Enabled,
			MaxPromptChars:     cfg.Creative.MaxPromptChars,
			MaxAssetBytes:      cfg.Creative.MaxAssetBytes,
			MaxTotalInputBytes: cfg.Creative.MaxTotalInputBytes,
			DefaultImageSize:   cfg.Creative.DefaultImageSize,
		},
		EnsureKey: func(ctx context.Context, u, g int64) (int64, error) {
			key, err := managed.Ensure(ctx, u, g)
			if err != nil {
				return 0, err
			}
			return key.ID, nil
		},
		GroupMapping: modelConfigs.ResolveGroupMapping,
		ModelDisplayName: func(model string) string {
			return resolveCreativeCatalogDisplayName(attributes, model)
		},
		ModelPricing: func(ctx context.Context, g *creative.GroupView, model string, sizes []string) (creative.CreativeModelPricingQuote, bool) {
			return resolveCreativeModelPricing(ctx, pricing, calculator, g, model, sizes)
		},
		EstimateTokenBaseCost: func(ctx context.Context, g *creative.GroupView, billingModel, serviceTier, thinkingLevel string, tokenUsage creative.CreativeTokenUsage, outputCount int) (float64, bool) {
			if g == nil {
				return 0, false
			}
			return resolveCreativeTokenBaseCostAt(ctx, calculator, pricing, g.ID, billingModel, serviceTier, thinkingLevel, tokenUsage, outputCount, time.Now())
		},
		ImageUnitPrice: func(ctx context.Context, g *creative.GroupView, model, size string) (float64, bool) {
			price, err := pricing.ResolveImageUnitPrice(ctx, billing.PricingInput{
				Model:   model,
				GroupID: &g.ID,
			}, size)
			// Price lookup failure becomes an unavailable quote; the creative service
			// uses the boolean to decide whether submission has a usable image price.
			return price, err == nil
		},
		SubscriptionMultiplier: func(ctx context.Context, u int64, g *creative.GroupView, fallback float64) (float64, bool) {
			sub := completion.ResolveSubscription(ctx, nil, subscriptions, u, &g.ID)
			if sub == nil {
				return 0, false
			}
			return completion.ResolveUsageRateMultiplier(ctx, u, &g.ID, &completion.GroupSnapshot{
				ID:             g.ID,
				RateMultiplier: g.RateMultiplier,
			}, fallback, sub, nil), true
		},
		Moderation: creativeModeration{moderation},
		RequestID:  func(ctx context.Context) string { v, _ := ctx.Value(telemetry.RequestID).(string); return v },
	}
}

// resolveCreativeCatalogDisplayName looks up the catalog display title for
// model through the shared attribute service publication. Missing services,
// blank model names, or entries without a display title return empty text.
func resolveCreativeCatalogDisplayName(attributes *routing.ModelAttributeService, model string) string {
	trimmed := strings.TrimSpace(model)
	if attributes == nil || trimmed == "" {
		return ""
	}
	if attributes.Catalog.View != nil {
		res := attributes.Catalog.View().Resolve(modelrules.Target{Model: trimmed}, modelcatalog.Attributes{})
		if res.Attributes.DisplayName != nil {
			return strings.TrimSpace(*res.Attributes.DisplayName)
		}
	}
	if attributes.Catalog.Lookup != nil {
		attrs := attributes.Catalog.Lookup(trimmed)
		if attrs.DisplayName != nil {
			return strings.TrimSpace(*attrs.DisplayName)
		}
	}
	return ""
}

// resolveCreativeModelPricing evaluates configured price cards before catalog
// media and token defaults so Creative Studio matches API gateway billing mode
// precedence. Unpriced models or nil dependencies return zero quotes and false,
// while explicit zero-price entries remain admitted as free tasks.
func resolveCreativeModelPricing(
	ctx context.Context,
	pricing *billing.PriceResolver,
	calculator *billing.Calculator,
	g *creative.GroupView,
	model string,
	sizes []string,
) (creative.CreativeModelPricingQuote, bool) {
	return resolveCreativeModelPricingAt(ctx, pricing, calculator, g, model, sizes, time.Now())
}

func resolveCreativeModelPricingAt(
	ctx context.Context,
	pricing *billing.PriceResolver,
	calculator *billing.Calculator,
	g *creative.GroupView,
	model string,
	sizes []string,
	at time.Time,
) (creative.CreativeModelPricingQuote, bool) {
	trimmedModel := strings.TrimSpace(model)
	if pricing == nil || g == nil || trimmedModel == "" {
		return creative.CreativeModelPricingQuote{}, false
	}
	input := billing.PricingInput{
		Model:   trimmedModel,
		GroupID: &g.ID,
	}
	settings := pricing.BillingSettings(ctx, &g.ID)
	resolved := pricing.ResolveWithBillingSettings(ctx, input, settings)

	buildTokenQuote := func(res *billing.ResolvedPricing) (creative.CreativeModelPricingQuote, bool) {
		if res == nil || res.IsUnpriced() {
			return creative.CreativeModelPricingQuote{}, false
		}
		mp := billingpricing.GetIntervalPricing(res, 1)
		if mp == nil {
			return creative.CreativeModelPricingQuote{}, false
		}
		peak := settings.PeakMultiplierAt(at)
		if peak <= 0 {
			peak = 1
		}
		rates := &creative.CreativeTokenPricingRates{
			InputPerToken:          mp.InputPricePerToken,
			OutputPerToken:         mp.OutputPricePerToken,
			CacheReadPerToken:      mp.CacheReadPricePerToken,
			ImageInputPerToken:     mp.ImageInputPricePerToken,
			ImageInputExplicit:     mp.ImageInputPriceExplicit,
			ImageOutputPerToken:    mp.ImageOutputPricePerToken,
			ImageOutputExplicit:    mp.ImageOutputPriceExplicit,
			ImageCacheReadPerToken: mp.ImageCacheReadPricePerToken,
			ImageCacheReadExplicit: mp.ImageCacheReadPriceExplicit,
			PeakMultiplier:         peak,
		}
		if calculator != nil {
			probeRate := func(tokens billing.UsageTokens, fallback float64) float64 {
				cost, err := calculator.CalculateCostUnified(billing.CostInput{
					Ctx:                     ctx,
					Model:                   trimmedModel,
					GroupID:                 &g.ID,
					Tokens:                  tokens,
					RequestCount:            1,
					RateMultiplier:          1,
					PricingAt:               at,
					DefaultCacheWriteFamily: billingpricing.CacheWriteFamilyOpenAI,
					Resolver:                pricing,
					Resolved:                res,
				})
				if err != nil || cost == nil {
					return fallback
				}
				return cost.TotalCost
			}
			rates.InputPerToken = probeRate(billing.UsageTokens{InputTokens: 1}, rates.InputPerToken)
			rates.OutputPerToken = probeRate(billing.UsageTokens{OutputTokens: 1}, rates.OutputPerToken)
			rates.CacheReadPerToken = probeRate(billing.UsageTokens{CacheReadTokens: 1}, rates.CacheReadPerToken)
			rates.ImageInputPerToken = probeRate(billing.UsageTokens{InputTokens: 1, ImageInputTokens: 1}, rates.ImageInputPerToken)
			rates.ImageOutputPerToken = probeRate(billing.UsageTokens{OutputTokens: 1, ImageOutputTokens: 1}, rates.ImageOutputPerToken)
			rates.ImageCacheReadPerToken = probeRate(billing.UsageTokens{CacheReadTokens: 1, ImageCacheReadTokens: 1}, rates.ImageCacheReadPerToken)
		}
		return creative.CreativeModelPricingQuote{
			Mode:         creative.CreativePricingModeToken,
			BillingModel: trimmedModel,
			TokenRates:   rates,
		}, true
	}

	buildImageOrRequestQuote := func(mode string) (creative.CreativeModelPricingQuote, bool) {
		if mode == creative.CreativePricingModePerRequest {
			firstSize := "1K"
			if len(sizes) > 0 && strings.TrimSpace(sizes[0]) != "" {
				firstSize = sizes[0]
			}
			unit, err := pricing.ResolveImageUnitPrice(ctx, input, firstSize)
			if err != nil {
				return creative.CreativeModelPricingQuote{}, false
			}
			return creative.CreativeModelPricingQuote{
				Mode:         creative.CreativePricingModePerRequest,
				BillingModel: trimmedModel,
				UnitPrice:    unit,
			}, true
		}
		probeSizes := make([]string, 0, len(sizes)+5)
		seen := make(map[string]struct{}, len(sizes)+5)
		for _, sz := range sizes {
			trimmed := strings.TrimSpace(sz)
			if trimmed == "" {
				continue
			}
			if _, exists := seen[trimmed]; !exists {
				seen[trimmed] = struct{}{}
				probeSizes = append(probeSizes, trimmed)
			}
		}
		for _, canonical := range []string{"512", "1K", "2K", "4K", "8K"} {
			if _, exists := seen[canonical]; !exists {
				seen[canonical] = struct{}{}
				probeSizes = append(probeSizes, canonical)
			}
		}
		imagePrices := make(map[string]float64, len(probeSizes))
		var defaultUnit float64
		hasDefault := false
		for _, sz := range probeSizes {
			price, err := pricing.ResolveImageUnitPrice(ctx, input, sz)
			if err != nil {
				continue
			}
			imagePrices[sz] = price
			if !hasDefault || strings.EqualFold(sz, "1K") {
				defaultUnit = price
				hasDefault = true
			}
		}
		if !hasDefault {
			return creative.CreativeModelPricingQuote{}, false
		}
		table, sourcePrice := pricing.ImageRateTable(resolved, trimmedModel)
		return creative.CreativeModelPricingQuote{
			ImagePricesByQuality: table, InputPricePerImage: sourcePrice,
			Mode:         creative.CreativePricingModeImage,
			BillingModel: trimmedModel,
			UnitPrice:    defaultUnit,
			ImagePrices:  imagePrices,
		}, true
	}

	hasExplicitCard := resolved != nil && (resolved.ConfigPricing != nil || resolved.ConfiguredReference)
	if hasExplicitCard {
		switch resolved.Mode {
		case billingpricing.BillingModeToken:
			return buildTokenQuote(resolved)
		case billingpricing.BillingModePerRequest:
			return buildImageOrRequestQuote(creative.CreativePricingModePerRequest)
		case billingpricing.BillingModeImage:
			return buildImageOrRequestQuote(creative.CreativePricingModeImage)
		default:
			return creative.CreativeModelPricingQuote{}, false
		}
	}

	// Without an explicit group card, prefer catalog per-image pricing first and
	// fall back to catalog token pricing for token-only image generation models.
	if quote, ok := buildImageOrRequestQuote(creative.CreativePricingModeImage); ok {
		return quote, true
	}
	return buildTokenQuote(resolved)
}

// creativeUsageTokens converts observed creative six-bucket token counts into
// the shared billing.UsageTokens structure.
func creativeUsageTokens(tokenUsage creative.CreativeTokenUsage) billing.UsageTokens {
	return billing.UsageTokens{
		InputTokens:          tokenUsage.InputTokens,
		OutputTokens:         tokenUsage.OutputTokens,
		CacheReadTokens:      tokenUsage.CacheReadTokens,
		ImageInputTokens:     tokenUsage.ImageInputTokens,
		ImageOutputTokens:    tokenUsage.ImageOutputTokens,
		ImageCacheReadTokens: tokenUsage.ImageCacheReadTokens,
	}
}

// resolveCreativeActualTokenBaseCost computes the unmultiplied base USD cost of
// observed or fallback multimodal token usage at the run's creation instant.
// Missing calculators, blank billing models, or pricing errors return zero and
// false so settlement falls back to the reserved base snapshot.
func resolveCreativeActualTokenBaseCost(
	ctx context.Context,
	calculator *billing.Calculator,
	pricing *billing.PriceResolver,
	run *creative.CreativeRun,
	serviceTier string,
	thinkingLevel string,
	tokenUsage creative.CreativeTokenUsage,
	outputCount int,
) (float64, bool) {
	if run == nil {
		return 0, false
	}
	billingModel := strings.TrimSpace(run.BillingModel)
	if billingModel == "" {
		billingModel = strings.TrimSpace(run.Model)
	}
	return resolveCreativeTokenBaseCostAt(ctx, calculator, pricing, run.GroupID, billingModel, serviceTier, thinkingLevel, tokenUsage, outputCount, run.CreatedAt)
}

func resolveCreativeTokenBaseCostAt(
	ctx context.Context,
	calculator *billing.Calculator,
	pricing *billing.PriceResolver,
	groupID int64,
	billingModel string,
	serviceTier string,
	thinkingLevel string,
	tokenUsage creative.CreativeTokenUsage,
	outputCount int,
	at time.Time,
) (float64, bool) {
	trimmedModel := strings.TrimSpace(billingModel)
	if calculator == nil || trimmedModel == "" {
		return 0, false
	}
	normalizedTier := completion.ResolveBillingServiceTier("", serviceTier).Billing
	cost, err := calculator.CalculateCostUnified(billing.CostInput{
		Ctx:                     ctx,
		Model:                   trimmedModel,
		GroupID:                 &groupID,
		Tokens:                  creativeUsageTokens(tokenUsage),
		RequestCount:            max(1, outputCount),
		RateMultiplier:          1,
		PricingAt:               at,
		ServiceTier:             normalizedTier,
		ReasoningEffort:         thinkingLevel,
		DefaultCacheWriteFamily: billingpricing.CacheWriteFamilyOpenAI,
		Resolver:                pricing,
	})
	if err != nil || cost == nil {
		return 0, false
	}
	return cost.TotalCost, true
}

// resolveCreativeActualImageUnitPrice resolves the unmultiplied per-image USD
// rate for an observed output billing tier on an image-priced creative task.
// Missing resolvers, blank tiers, or unpriced lookups return zero and false.
func resolveCreativeActualImageUnitPrice(
	ctx context.Context,
	pricing *billing.PriceResolver,
	run *creative.CreativeRun,
	billingSize string,
) (float64, bool) {
	if pricing == nil || run == nil || strings.TrimSpace(billingSize) == "" {
		return 0, false
	}
	billingModel := strings.TrimSpace(run.BillingModel)
	if billingModel == "" {
		billingModel = strings.TrimSpace(run.Model)
	}
	if billingModel == "" {
		return 0, false
	}
	groupID := run.GroupID
	unit, err := pricing.ResolveImageUnitPrice(ctx, billing.PricingInput{
		Model:   billingModel,
		GroupID: &groupID,
	}, billingSize)
	if err != nil {
		return 0, false
	}
	return unit, true
}

// resolveCreativeProviderQuota resolves the executing provider's authentication
// type and upstream USD spending increment for task funds capture. Zero
// successful outputs or missing provider records return zero quota cost, while
// GIF runs use verified ActualFrameCount units when positive.
func resolveCreativeProviderQuota(
	ctx context.Context,
	providers *providerpostgres.ProviderStore,
	pricing *billing.PriceResolver,
	run *creative.CreativeRun,
	actualBaseUSD float64,
	successCount int,
) (string, float64) {
	if providers == nil || run == nil || run.ProviderID == nil || *run.ProviderID <= 0 {
		return "", 0
	}
	prov, err := providers.GetByID(ctx, *run.ProviderID)
	if err != nil || prov == nil {
		return "", 0
	}
	if successCount <= 0 {
		return prov.Type, 0
	}
	units := max(1, successCount)
	if run.ActualFrameCount > 0 {
		units = run.ActualFrameCount
	}
	normalizedTier := completion.ResolveBillingServiceTier("", run.ServiceTier).Billing
	base := actualBaseUSD
	if pricing != nil {
		upstreamModel := strings.TrimSpace(run.UpstreamModel)
		if upstreamModel == "" {
			upstreamModel = strings.TrimSpace(run.Model)
		}
		statsCost, _ := pricing.ResolveProviderStatsWithMode(ctx, billing.ProviderStatsCostInput{
			ImageUsage:     run.ImageUsage,
			PricingAt:      run.CreatedAt,
			ProviderID:     *run.ProviderID,
			GroupID:        run.GroupID,
			UpstreamModel:  upstreamModel,
			RequestedModel: run.RequestedModel,
			MappedModel:    run.Model,
			Tokens: creativeUsageTokens(creative.CreativeTokenUsage{
				InputTokens:          run.InputTokens,
				OutputTokens:         run.OutputTokens,
				CacheReadTokens:      run.CacheReadTokens,
				ImageInputTokens:     run.ImageInputTokens,
				ImageOutputTokens:    run.ImageOutputTokens,
				ImageCacheReadTokens: run.ImageCacheReadTokens,
			}),
			RequestCount: units,
			ServiceTier:  normalizedTier,
		})
		if statsCost != nil {
			base = *statsCost
		}
	}
	mult := prov.BillingRateMultiplier()
	if base <= 0 || mult <= 0 {
		return prov.Type, 0
	}
	return prov.Type, base * mult
}

// enrichCreativeUsageLog attaches provider statistical cost metadata and
// unmultiplied multimodal token component costs to a completed creative
// usage_logs row. Nil task or usage pointers return without mutation.
func enrichCreativeUsageLog(
	ctx context.Context,
	providers *providerpostgres.ProviderStore,
	pricing *billing.PriceResolver,
	calculator *billing.Calculator,
	run *creative.CreativeRun,
	row *usage.UsageLog,
) {
	if run == nil || row == nil {
		return
	}
	tokens := creativeUsageTokens(creative.CreativeTokenUsage{
		InputTokens:          run.InputTokens,
		OutputTokens:         run.OutputTokens,
		CacheReadTokens:      run.CacheReadTokens,
		ImageInputTokens:     run.ImageInputTokens,
		ImageOutputTokens:    run.ImageOutputTokens,
		ImageCacheReadTokens: run.ImageCacheReadTokens,
	})
	if providers != nil && run.ProviderID != nil && *run.ProviderID > 0 {
		if prov, err := providers.GetByID(ctx, *run.ProviderID); err == nil && prov != nil {
			mult := prov.BillingRateMultiplier()
			row.ProviderRateMultiplier = &mult
		}
	}
	units := max(1, row.ImageCount)
	if row.ImageFrameCount > 0 {
		units = row.ImageFrameCount
	}
	normalizedTier := completion.ResolveBillingServiceTier("", run.ServiceTier).Billing
	if pricing != nil && run.ProviderID != nil && *run.ProviderID > 0 {
		upstreamModel := strings.TrimSpace(run.UpstreamModel)
		if upstreamModel == "" {
			upstreamModel = strings.TrimSpace(run.Model)
		}
		statsCost, _ := pricing.ResolveProviderStatsWithMode(ctx, billing.ProviderStatsCostInput{
			ImageUsage:     run.ImageUsage,
			PricingAt:      run.CreatedAt,
			ProviderID:     *run.ProviderID,
			GroupID:        run.GroupID,
			UpstreamModel:  upstreamModel,
			RequestedModel: run.RequestedModel,
			MappedModel:    run.Model,
			Tokens:         tokens,
			RequestCount:   units,
			ServiceTier:    normalizedTier,
		})
		if statsCost != nil {
			row.ProviderStatsCost = statsCost
		}
	}
	if calculator != nil && creative.NormalizeCreativePricingMode(run.PricingMode) == creative.CreativePricingModeToken {
		billingModel := strings.TrimSpace(run.BillingModel)
		if billingModel == "" {
			billingModel = strings.TrimSpace(run.Model)
		}
		if billingModel == "" {
			billingModel = row.Model
		}
		groupID := run.GroupID
		cost, err := calculator.CalculateCostUnified(billing.CostInput{
			Ctx:                     ctx,
			Model:                   billingModel,
			GroupID:                 &groupID,
			Tokens:                  tokens,
			RequestCount:            units,
			RateMultiplier:          1,
			PricingAt:               run.CreatedAt,
			ServiceTier:             normalizedTier,
			DefaultCacheWriteFamily: billingpricing.CacheWriteFamilyOpenAI,
			Resolver:                pricing,
		})
		if err == nil && cost != nil {
			row.InputCost = cost.InputCost
			row.ImageInputCost = cost.ImageInputCost
			row.OutputCost = cost.OutputCost
			row.ImageOutputCost = cost.ImageOutputCost
			row.CacheCreationCost = cost.CacheCreationCost
			row.CacheReadCost = cost.CacheReadCost
			row.LongContextBillingApplied = cost.LongContextBillingApplied
		}
	}
}

// GetByID returns the stored user as creative access data. A missing user
// remains a nil interface, allowing creative.Public to handle absence together
// with the original repository error.
func (r creativeUsers) GetByID(ctx context.Context, id int64) (creative.UserAccess, error) {
	v, err := r.store.GetByID(ctx, id)
	if v == nil {
		return nil, err
	}
	return v, err
}

// ListSchedulableByGroupIDAndPlatform adapts stored eligible providers for the
// creative catalog.
func (r creativeProviders) ListSchedulableByGroupIDAndPlatform(ctx context.Context, id int64, platform string) ([]creative.CatalogProvider, error) {
	v, err := r.store.ListSchedulableByGroupIDAndPlatform(ctx, id, platform)
	if err != nil {
		return nil, err
	}
	out := make([]creative.CatalogProvider, len(v))
	for i := range v {
		out[i] = gatewayprovider.CreativeCatalogProvider(&v[i])
	}
	return out, nil
}

// GetByIDLite returns a creative group view in the request language. A nil
// repository result remains nil, while repository errors are returned with any
// available converted group.
func (r creativeGroups) GetByIDLite(ctx context.Context, id int64) (*creative.GroupView, error) {
	v, err := r.store.GetByIDLite(ctx, id)
	return creativeGroupView(v, locale.FromContext(ctx)), err
}

// ListActive converts active routing groups into localized creative catalog
// entries.
func (r creativeGroups) ListActive(ctx context.Context) ([]creative.GroupView, error) {
	v, err := r.store.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]creative.GroupView, len(v))
	for i := range v {
		out[i] = *creativeGroupView(&v[i], locale.FromContext(ctx))
	}
	return out, nil
}

// creativeGroupView returns localized group data, or nil for a nil group.
// Enabled custom model lists and routing policy are copied; ProtocolFallbacks
// retains the group's supplied value, and operation flags are derived from
// protocol permissions.
func creativeGroupView(g *routing.Group, language string) *creative.GroupView {
	if g == nil {
		return nil
	}
	var models []string
	if g.CustomModelsListEnabled() {
		models = append([]string(nil), g.ModelsListConfig.Models...)
	}
	display, _ := routing.GroupDisplay(g, language)
	return &creative.GroupView{
		ModelsList:           models,
		ID:                   g.ID,
		Name:                 display.DisplayName,
		ClaudeCodeOnly:       g.ClaudeCodeOnly,
		IsExclusive:          g.IsExclusive,
		AllowImageGeneration: g.AllowImageGeneration,
		Active:               g.IsActive(),
		RateMultiplier:       g.RateMultiplier,
		RoutingPolicy:        g.RoutingPolicy.Clone(), ProtocolFallbacks: g.ProtocolFallbacks,
		AllowsProtocol: g.AllowsClientProtocol,
		Operations:     creative.OperationsForGroup(true, g.AllowsClientProtocol),
	}
}

// Check delegates the creative request and its media-retention choice to
// moderation. It returns the Allowed decision when available and retains the
// service error; a nil moderation result remains nil.
func (m creativeModeration) Check(ctx context.Context, v creative.ModerationInput) (*creative.ModerationDecision, error) {
	out, err := m.service.Check(ctx, moderation.ContentModerationCheckInput{
		RequestID:        v.RequestID,
		UserID:           v.UserID,
		BillingUserID:    v.BillingUserID,
		GroupID:          v.GroupID,
		GroupName:        v.GroupName,
		Endpoint:         v.Endpoint,
		Provider:         v.Platform,
		Model:            v.Model,
		Protocol:         v.Protocol,
		PreExtracted:     &moderation.ContentModerationInput{Text: v.Prompt, Images: v.Images},
		NoMediaRetention: v.NoMediaRetention,
	})
	if out == nil {
		return nil, err
	}
	return &creative.ModerationDecision{Allowed: out.Allowed}, err
}

// creativeObserve writes a warning with alternating attribute names and values.
// An unmatched trailing value is omitted, and non-string attribute names become
// empty keys through the string assertion.
func creativeObserve(event string, values ...any) {
	fields := make([]zap.Field, 0, len(values)/2)
	for i := 0; i+1 < len(values); i += 2 {
		key, _ := values[i].(string)
		fields = append(fields, zap.Any(key, values[i+1]))
	}
	logging.L().Warn(event, fields...)
}

// provideCreativeSettingsHTTP combines creative setting reads with worker
// status reporting.
func provideCreativeSettingsHTTP(public *creative.Public, worker *creative.CreativeWorkerRuntime) *creativehttp.SettingsHandler {
	return creativehttp.NewSettingsHandler(public, worker.Status)
}

func (w *creativeCapturingLogWriter) Create(ctx context.Context, row *completion.UsageLog) (bool, error) {
	created, err := w.repo.Create(ctx, row)
	w.err = err
	return created, err
}

func (w *creativeCapturingBestEffortLogWriter) CreateBestEffort(ctx context.Context, row *completion.UsageLog) error {
	err := w.best.CreateBestEffort(ctx, row)
	w.err = err
	return err
}
