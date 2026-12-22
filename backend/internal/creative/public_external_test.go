package creative_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	billingtestkit "github.com/TokenFlux/TokenRouter/internal/billing/testkit"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	testassert "github.com/TokenFlux/TokenRouter/internal/testutil/assertion"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// public_external_test.go exercises Creative Studio admission and funding
// through the public service boundary. In-memory repositories expose the
// selected price, the inputs sent to the queue, and the amounts proposed to
// the funding service before and after provider execution.

// TestCreativeCreateRunPersistsOnlyMetadata submits a prompt and source through
// the in-memory service. It inspects creation hashes, pending output metadata
// and readable transient input, describing the fixture calls made during
// submission.
func TestCreativeCreateRunPersistsOnlyMetadata(t *testing.T) {
	svc := newCreativeTestService()
	ctx := context.Background()
	repo := testassert.MustType[*creativeFakeRunRepo](svc.Repo)
	store := testassert.MustType[*creativeFakeTransient](svc.TransientStore)

	params := validCreateParams()
	params.Prompt = "这是一段绝不应落库的 prompt 明文"
	params.SourceImages = []image.InputImage{{Bytes: makeTestPNG(t, 4, 4), Mime: "image/png"}}
	created, err := svc.CreateRun(ctx, testCreativeScope(7), params, "")
	require.NoError(t, err)
	require.True(t, creative.IsValidCreativeRunID(created.ID))

	require.Len(t, repo.createParams, 1)
	stored := repo.createParams[0]
	// The repository call receives a digest, and the retained creation parameters
	// let this fixture compare identity without a database content-retention claim.
	require.Equal(t, creative.Sha256Hex([]byte(params.Prompt)), stored.PromptHash)
	require.NotContains(t, stored.PromptHash, "绝不应落库")
	require.NotEmpty(t, stored.RequestFingerprint)
	// Task and output rows contain media metadata.
	require.Equal(t, 1, stored.RequestedOutputCount)
	for _, output := range repo.outputs[created.ID] {
		require.Equal(t, creative.CreativeRunOutputStatusPending, output.Status)
		require.Nil(t, output.MimeType)
		require.Nil(t, output.ByteSize)
	}
	// The transient fixture retains the uploaded bytes for worker input loading;
	// this assertion checks the service write independently from metadata creation.
	_, err = store.LoadInputs(ctx, created.ID, 1)
	require.NoError(t, err)
	require.Empty(t, store.outputs)
}

// TestCreativePricingUsesResolvedPricingConfigPrice quotes the supplied image
// price cards through the shared resolver. It checks flat OpenAI tiers and
// Gemini 512 precedence over the card default, followed by default pricing when
// the tier is absent.
func TestCreativePricingUsesResolvedPricingConfigPrice(t *testing.T) {
	price := 1.0
	resolver := newResolverWithPricingConfig(t, []pricing.ModelPricingEntry{{
		Models:          []string{"gpt-image-2"},
		BillingMode:     pricing.BillingModeImage,
		PerRequestPrice: &price,
	}})
	svc := newCreativeTestService()
	svc.ImageUnitPrice = creativePriceFixture(nil, resolver)
	group := newCreativeTestGroup()
	group.ID = 100

	// Permit floating-point rounding across the flat image-card tier quotes.
	unit, ok := svc.ImageUnitPrice(context.Background(), creativeGroupProjection(group), "gpt-image-2", "1K")
	require.True(t, ok)
	require.InDelta(t, 1, unit, 1e-9)
	unit, ok = svc.ImageUnitPrice(context.Background(), creativeGroupProjection(group), "gpt-image-2", "2K")
	require.True(t, ok)
	require.InDelta(t, 1, unit, 1e-9)
	unit, ok = svc.ImageUnitPrice(context.Background(), creativeGroupProjection(group), "gpt-image-2", "4K")
	require.True(t, ok)
	require.InDelta(t, 1, unit, 1e-9)

	// Gemini 512 prefers a matching price tier, then the price card's default.
	price512 := 0.5
	defaultPrice := 1.25
	resolver = newResolverWithPricingConfig(t, []pricing.ModelPricingEntry{{
		Models:          []string{"gemini-3.1-flash-image"},
		BillingMode:     pricing.BillingModeImage,
		PerRequestPrice: &defaultPrice,
		Intervals: []pricing.PricingInterval{{
			TierLabel:       "512",
			PerRequestPrice: &price512,
		}},
	}})
	svc.ImageUnitPrice = creativePriceFixture(nil, resolver)
	geminiGroup := newCreativeTestGroup()
	geminiGroup.ID = 100

	// Permit floating-point rounding when comparing the selected 512 dollar quote.
	unit, ok = svc.ImageUnitPrice(context.Background(), creativeGroupProjection(geminiGroup), "gemini-3.1-flash-image", "512")
	require.True(t, ok)
	require.InDelta(t, price512, unit, 1e-9)
	resolver = newResolverWithPricingConfig(t, []pricing.ModelPricingEntry{{
		Models:          []string{"gemini-3.1-flash-image"},
		BillingMode:     pricing.BillingModeImage,
		PerRequestPrice: &defaultPrice,
	}})
	svc.ImageUnitPrice = creativePriceFixture(nil, resolver)
	// Permit floating-point rounding when the card default supplies this quote.
	unit, ok = svc.ImageUnitPrice(context.Background(), creativeGroupProjection(geminiGroup), "gemini-3.1-flash-image", "512")
	require.True(t, ok)
	require.InDelta(t, defaultPrice, unit, 1e-9)
}

// TestCreateRunIdempotency submits same-key replays, a changed prompt and
// another key sequentially. It checks replay identity, conflict classification
// and two distinct creations, with two observed funds reservations and queue
// admissions.
func TestCreateRunIdempotency(t *testing.T) {
	svc := newCreativeTestService()
	ctx := context.Background()

	first, err := svc.CreateRun(ctx, testCreativeScope(7), validCreateParams(), "idem-key-1")
	require.NoError(t, err)
	require.False(t, first.IdempotentReplay)
	require.Equal(t, creative.CreativeRunStatusQueued, first.Status)
	require.True(t, creative.IsValidCreativeRunID(first.ID))

	// The same key and body return the existing task as a replay.
	replay, err := svc.CreateRun(ctx, testCreativeScope(7), validCreateParams(), "idem-key-1")
	require.NoError(t, err)
	require.True(t, replay.IdempotentReplay)
	require.Equal(t, first.ID, replay.ID)

	// Reusing the key for a different body is a conflict.
	conflictParams := validCreateParams()
	conflictParams.Prompt = "完全不同的 prompt"
	_, err = svc.CreateRun(ctx, testCreativeScope(7), conflictParams, "idem-key-1")
	require.ErrorIs(t, err, creative.ErrCreativeRunIdempotencyConflict)

	// A different key creates an independent task for the same body.
	retry, err := svc.CreateRun(ctx, testCreativeScope(7), validCreateParams(), "idem-key-2")
	require.NoError(t, err)
	require.False(t, retry.IdempotentReplay)
	require.NotEqual(t, first.ID, retry.ID)

	// Only the two newly created tasks reserve funds and enter the queue.
	require.Equal(t, 2, testassert.MustType[*creativeFakeBillingRepo](creativeFixtureBilling(svc)).reserveN)
	require.Len(t, testassert.MustType[*creativeFakeQueue](svc.Queue).enqueued, 2)
}

// TestCreativePricingIgnoresQuality creates OpenAI high and low quality tasks
// through one fixture. Their estimates match, the high-quality hold matches its
// estimate, and that task has one pending output row.
func TestCreativePricingIgnoresQuality(t *testing.T) {
	svc := newCreativeTestService()
	configureOpenAICreativeTestService(svc)
	high := validCreateParams()
	high.Model = "gpt-image-2"
	high.ImageSize = "1024x1024"
	high.Quality = "high"
	highRun, err := svc.CreateRun(context.Background(), testCreativeScope(7), high, "quality-high")
	require.NoError(t, err)

	low := high
	low.Quality = "low"
	lowRun, err := svc.CreateRun(context.Background(), testCreativeScope(7), low, "quality-low")
	require.NoError(t, err)

	require.Equal(t, highRun.EstimatedCost, lowRun.EstimatedCost)
	// Permit floating-point rounding between the estimated amount and reserved hold.
	require.InDelta(t, highRun.EstimatedCost, highRun.HoldAmount, 1e-9)
	require.Len(t, testassert.MustType[*creativeFakeRunRepo](svc.Repo).outputs[highRun.ID], 1)
}

// TestCreativeEnabledGate varies runtime and process feature switches in
// isolated services. The checked combinations empty or populate listing, and a
// disabled runtime makes creation return the creative-disabled error.
func TestCreativeEnabledGate(t *testing.T) {
	t.Run("运行时关闭时 ListModels 返回空列表", func(t *testing.T) {
		svc := newCreativeTestService()
		svc.Settings = &creativeFakeSettingReader{enabled: false}

		models, err := svc.ListModels(context.Background(), 7)
		require.NoError(t, err)
		require.NotNil(t, models)
		require.Empty(t, models.Data)
	})

	t.Run("运行时关闭时 CreateRun 拒绝", func(t *testing.T) {
		svc := newCreativeTestService()
		svc.Settings = &creativeFakeSettingReader{enabled: false}

		_, err := svc.CreateRun(context.Background(), testCreativeScope(7), validCreateParams(), "")
		require.ErrorIs(t, err, creative.ErrCreativeDisabled)
	})

	t.Run("运行时开启时 ListModels 正常返回", func(t *testing.T) {
		svc := newCreativeTestService()
		svc.Settings = &creativeFakeSettingReader{enabled: true, models: []creative.CreativeModelSetting{{
			GroupID: 12, Model: "gemini-3.1-flash-image", Operations: []string{image.OperationGenerate},
		}}}

		models, err := svc.ListModels(context.Background(), 7)
		require.NoError(t, err)
		require.NotEmpty(t, models.Data)
	})

	t.Run("进程配置关闭时运行时开关无法打开", func(t *testing.T) {
		svc := newCreativeTestService()
		svc.Options.Enabled = false
		svc.Settings = &creativeFakeSettingReader{enabled: true}

		models, err := svc.ListModels(context.Background(), 7)
		require.NoError(t, err)
		require.Empty(t, models.Data)
	})
}

// TestCreativeUnpricedModelDoesNotReserve installs a calculator without an
// eligible image price. Listing stays empty and creation returns an error,
// while the fixture funds reservation count remains zero.
func TestCreativeUnpricedModelDoesNotReserve(t *testing.T) {
	svc := newCreativeTestService()
	svc.ImageUnitPrice = creativePriceFixture(billingtestkit.Calculator(nil, nil), nil)
	listed, err := svc.ListModels(context.Background(), 7)
	require.NoError(t, err)
	require.Empty(t, listed.Data)
	_, err = svc.CreateRun(context.Background(), testCreativeScope(7), validCreateParams(), "unpriced-image")
	require.Error(t, err)
	require.Zero(t, testassert.MustType[*creativeFakeBillingRepo](creativeFixtureBilling(svc)).reserveN)
}

// TestCreativeRejectsClientOnlyGroupBeforeFunding marks the fixture group
// client-restricted and configures a fallback group. Both discovery views stay
// empty and creation returns group-forbidden, with no funds reservation
// observed.
func TestCreativeRejectsClientOnlyGroupBeforeFunding(t *testing.T) {
	svc := newCreativeTestService()
	groups := testassert.MustType[*creativeFakeGroupRepo](testassert.MustType[creativeGroupReader](svc.GroupRepo).source)
	groups.byID[12].ClaudeCodeOnly = true
	fallback := int64(99)
	groups.byID[12].FallbackGroupID = &fallback
	groups.active[0] = *groups.byID[12]
	listed, err := svc.ListModels(context.Background(), 7)
	require.NoError(t, err)
	require.Empty(t, listed.Data)
	candidates, err := svc.ListCreativeModelCandidates(context.Background())
	require.NoError(t, err)
	require.Empty(t, candidates)
	_, err = svc.CreateRun(context.Background(), testCreativeScope(7), validCreateParams(), "client-only")
	require.ErrorIs(t, err, creative.ErrCreativeGroupForbidden)
	require.Zero(t, testassert.MustType[*creativeFakeBillingRepo](creativeFixtureBilling(svc)).reserveN)
}

// TestCreativeTokenBillingGroup88LifecycleAndFallback configures a token-priced
// GPT Image 2.5 group matching online Group 88 and runs three tasks through
// creation, provider execution, and settlement. It verifies automatic quality
// reservation, observed six-bucket token capture and the use of actual image
// dimensions when a relay returns zero token counters.
func TestCreativeTokenBillingGroup88LifecycleAndFallback(t *testing.T) {
	fx := newCreativeWorkerFixture()
	svc := fx.service
	groups := testassert.MustType[*creativeFakeGroupRepo](testassert.MustType[creativeGroupReader](svc.GroupRepo).source)
	providers := testassert.MustType[*creativeFakeProviderRepo](testassert.MustType[creativeProviderReader](svc.ProviderRepo).source)
	settings := testassert.MustType[*creativeFakeSettingReader](svc.Settings)

	var observedWarnings []string
	svc.Results.Observe = func(event string, _ ...any) {
		observedWarnings = append(observedWarnings, event)
	}
	var recordedLogs []*usage.UsageLog
	svc.Results.RecordUsage = func(_ context.Context, row *usage.UsageLog) error {
		recordedLogs = append(recordedLogs, row)
		return nil
	}

	group88 := &routing.Group{
		ID:               88,
		Name:             "ChatGPT Image (Azure)",
		Status:           billing.StatusActive,
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits},
		RateMultiplier:   1.5,
	}
	groups.byID[88] = group88
	groups.active = []routing.Group{*group88}
	providers.byGroup[88] = []providercore.Record{{
		ID:          881,
		Platform:    capability.PlatformOpenAI,
		Type:        capability.ProviderTypeAPIKey,
		Status:      billing.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"model_whitelist": []string{"gpt-image-2.5"},
		},
	}}
	settings.models = []creative.CreativeModelSetting{{
		GroupID:    88,
		Model:      "gpt-image-2.5",
		Operations: []string{image.OperationGenerate, image.OperationEdit, image.OperationInpaint},
	}}

	inRate, outRate, imgInRate, imgOutRate := 5e-6, 40e-6, 8e-6, 30e-6
	setCreativeConfigPricing(svc, 88, []pricing.ModelPricingEntry{{
		Models:           []string{"gpt-image-2.5"},
		BillingMode:      pricing.BillingModeToken,
		InputPrice:       &inRate,
		OutputPrice:      &outRate,
		ImageInputPrice:  &imgInRate,
		ImageOutputPrice: &imgOutRate,
	}})

	listed, err := svc.ListModels(context.Background(), 7)
	require.NoError(t, err)
	require.Len(t, listed.Data, 1)
	require.NotNil(t, listed.Data[0].Pricing)
	require.Equal(t, string(pricing.BillingModeToken), listed.Data[0].Pricing.PricingMode)
	require.NotNil(t, listed.Data[0].Pricing.TokenEstimation)
	require.Equal(t, 24, listed.Data[0].Pricing.TokenEstimation.Grid["medium"])
	require.InDelta(t, 7.5, *listed.Data[0].Pricing.InputPricePer1M, 1e-9)
	require.InDelta(t, 12.0, *listed.Data[0].Pricing.ImageInputPricePer1M, 1e-9)
	require.InDelta(t, 45.0, *listed.Data[0].Pricing.ImageOutputPricePer1M, 1e-9)

	width, height := 1024, 1024
	createParams := creative.CreateCreativeRunParamsPublic{
		GroupID:   88,
		Model:     "gpt-image-2.5",
		Operation: image.OperationGenerate,
		Prompt:    "minimalist ceramic mug on oak table",
		Width:     &width,
		Height:    &height,
		Quality:   "auto",
	}
	created, err := svc.CreateRun(context.Background(), testCreativeScope(7), createParams, "token-observed")
	require.NoError(t, err)
	require.Equal(t, string(pricing.BillingModeToken), created.PricingMode)
	require.NotNil(t, fx.billing.lastReserveCmd)
	// The auto request keeps the browser's medium estimate for its hold.
	// Its provider can still report higher usage after choosing a quality.
	expectedHoldBase := 32*inRate + 439*imgOutRate
	require.InDelta(t, expectedHoldBase, fx.billing.lastReserveCmd.BaseAmountUSD, 1e-9)
	require.InDelta(t, expectedHoldBase*1.5, fx.billing.lastReserveCmd.HoldAmount, 1e-9)

	// The provider chose high quality, requiring an overage charge.
	fx.exec.result = &image.ExecuteResult{
		UpstreamModel: "gpt-image-2.5",
		Outputs: []images.Output{{
			Index: 0,
			Bytes: makeTestPNG(t, 16, 16),
			Mime:  "image/png",
		}},
		Usage: image.TokenUsage{
			InputTokens:       120,
			OutputTokens:      1756,
			ImageOutputTokens: 1756,
			HasUsage:          true,
		},
	}
	fx.queue.reserveBatch = []string{created.ID}
	require.NoError(t, fx.worker.RunOnce(context.Background()))

	require.NotNil(t, fx.billing.lastCaptureCmd)
	expectedObservedBase := 120*inRate + 1756*imgOutRate
	require.InDelta(t, expectedObservedBase, fx.billing.lastCaptureCmd.ActualBaseAmountUSD, 1e-9)
	require.Greater(t, fx.billing.lastCaptureCmd.ActualBaseAmountUSD, fx.billing.lastReserveCmd.BaseAmountUSD)

	settledRun, err := svc.GetRun(context.Background(), testCreativeScope(7), created.ID)
	require.NoError(t, err)
	require.Equal(t, creative.CreativeRunStatusSucceeded, settledRun.Status)
	require.NotNil(t, settledRun.Usage)
	require.Equal(t, creative.CreativeUsageSourceUpstream, settledRun.UsageSource)
	require.Equal(t, 120, settledRun.Usage.InputTokens)
	require.Equal(t, 1756, settledRun.Usage.ImageOutputTokens)
	require.Len(t, recordedLogs, 1)
	require.NotNil(t, recordedLogs[0].BillingMode)
	require.Equal(t, string(pricing.BillingModeToken), *recordedLogs[0].BillingMode)
	require.Equal(t, 1756, recordedLogs[0].ImageOutputTokens)

	// Second run: upstream relay strips usage (all token counts zero) despite returning an image.
	fallbackCreated, err := svc.CreateRun(context.Background(), testCreativeScope(7), createParams, "token-fallback")
	require.NoError(t, err)
	// The prepared Gemini profile must not govern the winning OpenAI route.
	fx.exec.preparedReference = "google/gemini-3.1-flash-image"
	fx.exec.result = &image.ExecuteResult{
		ProviderID: 56, Platform: capability.PlatformOpenAI,
		UpstreamModel: "gpt-image-2.5",
		Outputs: []images.Output{{
			Index: 0,
			Bytes: makeTestPNG(t, 1536, 1024),
			Mime:  "image/png",
		}},
		Usage: image.TokenUsage{},
	}
	fx.queue.reserveBatch = []string{fallbackCreated.ID}
	require.NoError(t, fx.worker.RunOnce(context.Background()))

	require.Contains(t, observedWarnings, "creative.token_usage_missing_fallback_applied")
	// The delivered landscape image supersedes the square request only
	// for missing usage. Its 24 by 16 grid yields 343 image tokens.
	fallbackRun, err := svc.GetRun(t.Context(), testCreativeScope(7), fallbackCreated.ID)
	require.NoError(t, err)
	require.Equal(t, creative.CreativeUsageSourceEstimated, fallbackRun.UsageSource)
	require.NotNil(t, fallbackRun.Usage)
	require.Equal(t, 343, fallbackRun.Usage.ImageOutputTokens)
	expectedFallbackBase := 32*inRate + 343*imgOutRate
	require.InDelta(t, expectedFallbackBase, fx.billing.lastCaptureCmd.ActualBaseAmountUSD, 1e-9)

	// An input-only report is authoritative even though the provider returned
	// an image. Completing its missing output bucket would inflate the bill.
	partial, err := svc.CreateRun(t.Context(), testCreativeScope(7), createParams, "token-partial")
	require.NoError(t, err)
	fx.exec.result.Usage = image.TokenUsage{InputTokens: 19}
	fx.queue.reserveBatch = []string{partial.ID}
	require.NoError(t, fx.worker.RunOnce(t.Context()))
	reported, err := svc.GetRun(t.Context(), testCreativeScope(7), partial.ID)
	require.NoError(t, err)
	require.Equal(t, creative.CreativeUsageSourceUpstream, reported.UsageSource)
	require.NotNil(t, reported.Usage)
	require.Equal(t, 19, reported.Usage.InputTokens)
	require.Zero(t, reported.Usage.ImageOutputTokens)
	// Compare only the measured input charge within floating point tolerance.
	require.InDelta(t, 19*inRate, fx.billing.lastCaptureCmd.ActualBaseAmountUSD, 1e-9)
}

// TestCreativeImageCardPixelDimensionsAutoReRateAndUsageLog configures an
// image-mode 1K/2K/4K price card on GPT Image 2.5 and exercises custom pixel
// reservation, auto-size down-rating and overage re-rating against decoded
// output dimensions, and normalized usage_logs image size evidence.
func TestCreativeImageCardPixelDimensionsAutoReRateAndUsageLog(t *testing.T) {
	fx := newCreativeWorkerFixture()
	svc := fx.service
	groups := testassert.MustType[*creativeFakeGroupRepo](testassert.MustType[creativeGroupReader](svc.GroupRepo).source)
	providers := testassert.MustType[*creativeFakeProviderRepo](testassert.MustType[creativeProviderReader](svc.ProviderRepo).source)
	settings := testassert.MustType[*creativeFakeSettingReader](svc.Settings)

	var recordedLogs []*usage.UsageLog
	svc.Results.RecordUsage = func(_ context.Context, row *usage.UsageLog) error {
		recordedLogs = append(recordedLogs, row)
		return nil
	}

	group90 := &routing.Group{
		ID:               90,
		Name:             "ChatGPT Image Tiered",
		Status:           billing.StatusActive,
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits},
		RateMultiplier:   2.0,
	}
	groups.byID[90] = group90
	groups.active = []routing.Group{*group90}
	providers.byGroup[90] = []providercore.Record{{
		ID:          901,
		Platform:    capability.PlatformOpenAI,
		Type:        capability.ProviderTypeAPIKey,
		Status:      billing.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"model_whitelist": []string{"gpt-image-2.5"},
		},
	}}
	settings.models = []creative.CreativeModelSetting{{
		GroupID:    90,
		Model:      "gpt-image-2.5",
		Operations: []string{image.OperationGenerate},
	}}

	cardDefault, oneK, twoK, fourK := 0.01, 0.04, 0.08, 0.16
	setCreativeConfigPricing(svc, 90, []pricing.ModelPricingEntry{{
		Models:          []string{"gpt-image-2.5"},
		BillingMode:     pricing.BillingModeImage,
		PerRequestPrice: &cardDefault,
		Intervals: []pricing.PricingInterval{
			{TierLabel: "1K", PerRequestPrice: &oneK},
			{TierLabel: "2K", PerRequestPrice: &twoK},
			{TierLabel: "4K", PerRequestPrice: &fourK},
		},
	}})

	// 1) Custom 1200x1600 dimensions normalize to the 2K tier ($0.08 base, $0.16 at 2x).
	w2k, h2k := 1200, 1600
	custom2K, err := svc.CreateRun(context.Background(), testCreativeScope(7), creative.CreateCreativeRunParamsPublic{
		GroupID:   90,
		Model:     "gpt-image-2.5",
		Operation: image.OperationGenerate,
		Prompt:    "portrait poster",
		Width:     &w2k,
		Height:    &h2k,
	}, "image-tier-1200x1600")
	require.NoError(t, err)
	require.InDelta(t, twoK, fx.billing.lastReserveCmd.BaseAmountUSD, 1e-9)
	require.InDelta(t, twoK*2.0, fx.billing.lastReserveCmd.HoldAmount, 1e-9)

	fx.exec.result = &image.ExecuteResult{
		UpstreamModel: "gpt-image-2.5",
		Outputs: []images.Output{{
			Index: 0,
			Bytes: makeTestPNG(t, 1200, 1600),
			Mime:  "image/png",
		}},
	}
	fx.queue.reserveBatch = []string{custom2K.ID}
	require.NoError(t, fx.worker.RunOnce(context.Background()))
	require.Len(t, recordedLogs, 1)
	require.NotNil(t, recordedLogs[0].ImageSize)
	require.Equal(t, "2K", *recordedLogs[0].ImageSize)
	require.NotNil(t, recordedLogs[0].ImageInputSize)
	require.Equal(t, "1200x1600", *recordedLogs[0].ImageInputSize)
	require.NotNil(t, recordedLogs[0].ImageOutputSize)
	require.Equal(t, "1200x1600", *recordedLogs[0].ImageOutputSize)
	require.NotNil(t, recordedLogs[0].ImageSizeSource)
	require.Equal(t, "output", *recordedLogs[0].ImageSizeSource)
	require.Equal(t, map[string]int{"2K": 1}, recordedLogs[0].ImageSizeBreakdown)
	require.Zero(t, recordedLogs[0].ImageOutputCost, "image-mode usage rows must leave ImageOutputCost zero")
	require.InDelta(t, twoK, recordedLogs[0].TotalCost, 1e-9)
	require.InDelta(t, recordedLogs[0].ActualCost/recordedLogs[0].TotalCost, recordedLogs[0].RateMultiplier, 1e-9)

	// 2) auto reserves 2K ($0.08 base), then actual 816x816 output down-rates capture to 1K ($0.04 base).
	auto1K, err := svc.CreateRun(context.Background(), testCreativeScope(7), creative.CreateCreativeRunParamsPublic{
		GroupID:   90,
		Model:     "gpt-image-2.5",
		Operation: image.OperationGenerate,
		Prompt:    "compact avatar",
		ImageSize: "auto",
	}, "image-tier-auto-1k")
	require.NoError(t, err)
	require.InDelta(t, twoK, fx.billing.lastReserveCmd.BaseAmountUSD, 1e-9)

	fx.exec.result = &image.ExecuteResult{
		UpstreamModel: "gpt-image-2.5",
		Outputs: []images.Output{{
			Index: 0,
			Bytes: makeTestPNG(t, 816, 816),
			Mime:  "image/png",
		}},
	}
	fx.queue.reserveBatch = []string{auto1K.ID}
	require.NoError(t, fx.worker.RunOnce(context.Background()))
	require.InDelta(t, oneK, fx.billing.lastCaptureCmd.ActualBaseAmountUSD, 1e-9)
	require.Len(t, recordedLogs, 2)
	require.Equal(t, "1K", *recordedLogs[1].ImageSize)
	require.Equal(t, "auto", *recordedLogs[1].ImageInputSize)
	require.Equal(t, "816x816", *recordedLogs[1].ImageOutputSize)
	require.Equal(t, "output", *recordedLogs[1].ImageSizeSource)
	require.InDelta(t, oneK, recordedLogs[1].TotalCost, 1e-9)

	// 3) auto reserves 2K ($0.08 base), then actual 2064x480 output up-rates capture to 4K ($0.16 base) with balance overage enabled.
	auto4K, err := svc.CreateRun(context.Background(), testCreativeScope(7), creative.CreateCreativeRunParamsPublic{
		GroupID:   90,
		Model:     "gpt-image-2.5",
		Operation: image.OperationGenerate,
		Prompt:    "ultrawide banner",
		ImageSize: "auto",
	}, "image-tier-auto-4k")
	require.NoError(t, err)
	require.InDelta(t, twoK, fx.billing.lastReserveCmd.BaseAmountUSD, 1e-9)

	fx.exec.result = &image.ExecuteResult{
		UpstreamModel: "gpt-image-2.5",
		Outputs: []images.Output{{
			Index: 0,
			Bytes: makeTestPNG(t, 2064, 480),
			Mime:  "image/png",
		}},
	}
	fx.queue.reserveBatch = []string{auto4K.ID}
	require.NoError(t, fx.worker.RunOnce(context.Background()))
	require.InDelta(t, fourK, fx.billing.lastCaptureCmd.ActualBaseAmountUSD, 1e-9)
	require.Greater(t, fx.billing.lastCaptureCmd.ActualBaseAmountUSD, fx.billing.lastCaptureCmd.BaseAmountUSD)
	require.Len(t, recordedLogs, 3)
	require.Equal(t, "4K", *recordedLogs[2].ImageSize)
	require.Equal(t, "auto", *recordedLogs[2].ImageInputSize)
	require.Equal(t, "2064x480", *recordedLogs[2].ImageOutputSize)
	require.Equal(t, "output", *recordedLogs[2].ImageSizeSource)
	require.InDelta(t, fourK, recordedLogs[2].TotalCost, 1e-9)
}

// TestRecordCreativeUsageLogReflectsEffectiveSubscriptionAndZeroMultipliers
// records completed image-mode usage logs under mixed subscription-plus-balance
// overage and explicit zero-multiplier funding results. It verifies that
// TotalCost preserves unmultiplied base USD cost, ImageOutputCost remains zero,
// and RateMultiplier matches the effective charged-to-base ratio.
func TestRecordCreativeUsageLogReflectsEffectiveSubscriptionAndZeroMultipliers(t *testing.T) {
	var rows []*usage.UsageLog
	results := &creative.Results{
		RecordUsage: func(_ context.Context, row *usage.UsageLog) error {
			rows = append(rows, row)
			return nil
		},
	}
	providerID := int64(901)
	subID := int64(55)
	base := 0.16
	run := &creative.CreativeRun{
		RunID:                      "crun_mult_accounting",
		UserID:                     7,
		APIKeyID:                   11,
		GroupID:                    90,
		ProviderID:                 &providerID,
		Platform:                   "openai",
		Model:                      "gpt-image-2.5",
		RequestedModel:             "gpt-image-2.5",
		Operation:                  image.OperationGenerate,
		PricingMode:                string(pricing.BillingModeImage),
		ImageSize:                  "auto",
		BaseUnitPrice:              0.08,
		ActualBaseAmountUSD:        &base,
		SubscriptionRateMultiplier: 1.0,
		BalanceRateMultiplier:      2.0,
	}
	outputs := []*creative.CreativeRunOutput{{
		OutputIndex: 0,
		Status:      creative.CreativeRunOutputStatusSucceeded,
		Width:       2064,
		Height:      480,
	}}

	// Mixed subscription ($0.04 at 1x) + balance overage ($0.24 at 2x) = $0.28 actual on $0.16 base -> 1.75x.
	require.NoError(t, results.RecordCreativeUsageLog(context.Background(), run, 1, &billing.TaskFundsResult{
		BaseAmountUSD:         base,
		ActualAmountUSD:       0.28,
		SubscriptionAmountUSD: 0.04,
		BalanceAmountUSD:      0.24,
		BillingAllocations: []billing.BillingAllocation{
			{Type: billing.BillingAllocationTypeSubscription, SubscriptionID: &subID, AmountUSD: 0.04},
			{Type: billing.BillingAllocationTypeBalance, AmountUSD: 0.24},
		},
	}, time.Now(), outputs...))
	require.Len(t, rows, 1)
	require.Zero(t, rows[0].ImageOutputCost)
	require.InDelta(t, 0.16, rows[0].TotalCost, 1e-9)
	require.InDelta(t, 0.28, rows[0].ActualCost, 1e-9)
	require.InDelta(t, 1.75, rows[0].RateMultiplier, 1e-9)
	require.Equal(t, usage.BillingTypeSubscription, rows[0].BillingType)

	// Explicit 0x free rate on a priced model preserves TotalCost = 0.16, ActualCost = 0, RateMultiplier = 0.
	freeRun := *run
	freeRun.BalanceRateMultiplier = 0
	require.NoError(t, results.RecordCreativeUsageLog(context.Background(), &freeRun, 1, &billing.TaskFundsResult{
		BaseAmountUSD:   base,
		ActualAmountUSD: 0,
	}, time.Now(), outputs...))
	require.Len(t, rows, 2)
	require.InDelta(t, 0.16, rows[1].TotalCost, 1e-9)
	require.Zero(t, rows[1].ActualCost)
	require.Zero(t, rows[1].RateMultiplier)
}

// TestCreativeGrokPricing checks a public alias that resolves to Grok Imagine.
// Token pricing must fail before reservation while both supported fixed
// price modes remain visible and fund exactly one generation.
func TestCreativeGrokPricing(t *testing.T) {
	for _, mode := range []string{"image", "per_request", "token"} {
		t.Run(mode, func(t *testing.T) {
			fx := newCreativeWorkerFixture()
			svc := fx.service
			providers := testassert.MustType[*creativeFakeProviderRepo](testassert.MustType[creativeProviderReader](svc.ProviderRepo).source)
			providers.byGroup[12] = []providercore.Record{{
				ID: 55, Platform: capability.PlatformGrok, Status: "active", Schedulable: true,
				Credentials: map[string]any{
					"model_mapping":   map[string]any{"draw": "grok-imagine-image-2.0"},
					"model_whitelist": []string{"grok-imagine-image-2.0"},
				},
			}}
			testassert.MustType[*creativeFakeSettingReader](svc.Settings).models = []creative.CreativeModelSetting{{
				GroupID: 12, Model: "draw", Operations: []string{"generate"},
			}}
			svc.ModelPricing = func(context.Context, *creative.GroupView, string, []string) (creative.CreativeModelPricingQuote, bool) {
				return creative.CreativeModelPricingQuote{Mode: mode, UnitPrice: 2, ImagePrices: map[string]float64{"1K": 2}}, true
			}
			list, err := svc.ListModels(t.Context(), 7)
			require.NoError(t, err)
			params := validCreateParams()
			params.Model = "draw"
			run, err := svc.CreateRun(t.Context(), testCreativeScope(7), params, "grok")
			if mode == "token" {
				require.Empty(t, list.Data)
				require.ErrorIs(t, err, creative.ErrCreativeTokenPricingUnsupported)
				require.Empty(t, fx.repo.createParams)
				require.Zero(t, fx.billing.reserveN)
				return
			}
			require.NoError(t, err)
			require.Len(t, list.Data, 1)
			require.Nil(t, list.Data[0].Pricing.TokenEstimation)
			require.Equal(t, 2.0, run.HoldAmount)
			require.Empty(t, run.UsageSource)
		})
	}
}

// TestCreativeQualityReservation freezes the selected resolution's rates and
// charges source images once in both the displayed estimate and the hold.
func TestCreativeQualityReservation(t *testing.T) {
	table := map[string]pricing.MediaPrices{"low": {"1.5K": 0.05}, "medium": {"1.5K": 0.07}}
	public := &creative.Public{ModelPricing: func(context.Context, *creative.GroupView, string, []string) (creative.CreativeModelPricingQuote, bool) {
		return creative.CreativeModelPricingQuote{Mode: "image", ImagePricesByQuality: table, InputPricePerImage: new(0.01)}, true
	}}
	params := &creative.ValidatedCreativeParams{Group: &creative.GroupView{ID: 1, RateMultiplier: 2}, Operation: "edit", Quality: "auto", Model: "future", FinalModel: "future", ImageSize: "1.5K", Sources: make([]image.InputImage, 2), OutputCount: 1}
	quote, err := public.ResolveCreativePricing(t.Context(), 1, params)
	require.NoError(t, err)
	require.InDelta(t, 0.18, quote.EstimatedCost, 1e-10)
	require.NotNil(t, quote.ImageUsage)
	table["medium"]["1.5K"] = 1
	require.Equal(t, 0.07, quote.ImageUsage.OutputRates["medium"])
	hold, err := creative.BuildHoldCommand(&creative.CreativeRun{RunID: "image-quote", APIKeyID: 5, PricingMode: "image", RequestedOutputCount: 1, ImageUsage: quote.ImageUsage, BaseUnitPrice: quote.BaseUnitPrice, EstimatedBaseAmountUSD: quote.EstimatedBaseAmountUSD, EstimatedCost: quote.EstimatedCost}, "hold", 0)
	require.NoError(t, err)
	require.InDelta(t, 0.09, hold.BaseAmountUSD, 1e-10)
	params.ImageSize = "4K"
	_, err = public.ResolveCreativePricing(t.Context(), 1, params)
	require.ErrorIs(t, err, creative.ErrCreativePricingMissing)
}

// TestCreativeCreateRunPreEnqueueFailureReleasesIdempotencyKey verifies that a
// pre-enqueue reservation failure releases the idempotency key so a subsequent
// retry with the same key creates a fresh run instead of replaying failed.
func TestCreativeCreateRunPreEnqueueFailureReleasesIdempotencyKey(t *testing.T) {
	svc := newCreativeTestService()
	ctx := context.Background()
	repo := testassert.MustType[*creativeFakeRunRepo](svc.Repo)
	bill := testassert.MustType[*creativeFakeBillingRepo](creativeFixtureBilling(svc))
	bill.reserveErr = errors.New("insufficient balance")

	_, err := svc.CreateRun(ctx, testCreativeScope(7), validCreateParams(), "idem-retry-1")
	require.Error(t, err)
	require.Empty(t, repo.byIdem, "pre-enqueue failure must clear idempotency key")

	bill.reserveErr = nil
	created, err := svc.CreateRun(ctx, testCreativeScope(7), validCreateParams(), "idem-retry-1")
	require.NoError(t, err)
	require.False(t, created.IdempotentReplay)
	require.Len(t, repo.createParams, 2)
}
