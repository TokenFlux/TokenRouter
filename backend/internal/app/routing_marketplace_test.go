package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	gatewaycatalogue "github.com/TokenFlux/TokenRouter/internal/gateway/provider/catalogue"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	catalogtestkit "github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/routing/httpapi/dto"
)

// routing_marketplace_test.go verifies the identity boundary for personal catalogs.
// Mutable repository fixtures model revoked grants, public-group denials, and
// disabled accounts while checking that administrator roles do not bypass
// restrictions or share mutable slices with routing consumers.

// marketplaceUserRepository supplies current identity state for marketplace permission reads.
type marketplaceUserRepository struct {
	identity.UserRepository                // unused repository method contract
	user                    *identity.User // current stored account snapshot
	err                     error          // injected identity read failure
}

// availableGroupsAttrRepo counts batch and single-group attribute reads and
// injects optional batch or single-group failures for /groups/available tests.
type availableGroupsAttrRepo struct {
	routing.ModelAttributeRepository
	configs        map[int64]*routing.ModelAttributeConfig // configured active profiles by group ID
	batchErr       error                                   // optional ForGroups batch failure
	forGroupErr    map[int64]error                         // optional per-group ForGroup failures
	failAfterPerID map[int64]int                           // fail ForGroup once per-ID call count exceeds threshold
	perGroupCalls  map[int64]int                           // observed ForGroup call count by group ID
	batchCalls     int                                     // observed ForGroups call count
	singleCalls    int                                     // observed ForGroup call count
}

// availableGroupsUserStub returns an ordinary active user for /groups/available.
type availableGroupsUserStub struct{}

// availableGroupsRepoStub lists multiple ordered public groups for /groups/available.
type availableGroupsRepoStub struct {
	apikey.GroupRepository                 // unused group repository methods
	groups                 []routing.Group // ordered active public groups
}

// countedBillingSettingsPrices is an unversioned PricingSource that counts
// GetEffectiveBillingSettings calls while serving mutable model cards and settings.
type countedBillingSettingsPrices struct {
	card          *pricing.ModelPricingEntry // optional active model price card
	settings      pricing.BillingSettings    // custom settings returned when hasSettings is true
	hasSettings   bool                       // selects settings instead of DefaultBillingSettings
	settingsCalls int                        // observed GetEffectiveBillingSettings call count
}

// countedSnapshotPrices implements billing's versioned snapshot pricing source
// so tests verify single-snapshot BillingSettings reuse within a group.
type countedSnapshotPrices struct {
	snapshotID            uint64                     // monotonic non-zero pricing snapshot identifier
	card                  *pricing.ModelPricingEntry // optional active model price card
	settings              pricing.BillingSettings    // custom settings returned when hasSettings is true
	hasSettings           bool                       // selects settings instead of DefaultBillingSettings
	snapshotSettingsCalls int                        // observed GroupBillingSettingsSnapshot call count
	snapshotResolveCalls  int                        // observed ResolveGroupModelPricingSnapshot call count
	directSettingsCalls   int                        // observed GetEffectiveBillingSettings call count
}

// marketplacePrefetchStub supplies prefetched providers for marketplace tests.
type marketplacePrefetchStub struct {
	providers []routing.CatalogueProvider // prefetched provider pool across groups
}

// mutablePricingConfigRepo serves an updatable slice of PricingConfig records
// so marketplace quoting tests can publish new pricing snapshots mid-listing.
type mutablePricingConfigRepo struct {
	routing.PricingConfigRepository                         // unused write repository methods
	configs                         []routing.PricingConfig // active pricing snapshot source
}

// marketplaceLongContextCatalog supplies catalog base pricing with a 200k
// long-context surcharge threshold for atomic GroupQuoter version tests.
type marketplaceLongContextCatalog struct {
	entries map[string]*pricing.CatalogModelPricing // catalog entries by normalized ID
}

// marketplaceDeepSeekToolCatalog supplies token pricing for deepseek-chat and
// official list operation defaults for standalone DeepSeek tools.
type marketplaceDeepSeekToolCatalog struct{}

// GetByID returns the current fixture account or its configured read failure.
func (r *marketplaceUserRepository) GetByID(context.Context, int64) (*identity.User, error) {
	return r.user, r.err
}

// TestMarketplaceCurrentGrants reads an administrator account before and after
// permission changes. Explicit grants and public-group denials are returned as
// independent copies, while missing, disabled, or unreadable accounts reject
// personal catalog access.
func TestMarketplaceCurrentGrants(t *testing.T) {
	repository := &marketplaceUserRepository{user: &identity.User{
		ID:                   7,
		Status:               "active",
		Role:                 "admin",
		AllowedGroups:        []int64{2},
		DisabledPublicGroups: []int64{5, 8},
	}}
	access := marketplaceGroupAccess{users: repository}
	permissions, err := access.GroupAccess(context.Background(), 7)
	require.NoError(t, err)
	require.Equal(t, []int64{2}, permissions.AllowedGroups)
	require.Equal(t, []int64{5, 8}, permissions.DisabledPublicGroups)
	permissions.AllowedGroups[0] = 99
	permissions.DisabledPublicGroups[0] = 77
	require.Equal(t, []int64{2}, repository.user.AllowedGroups)
	require.Equal(t, []int64{5, 8}, repository.user.DisabledPublicGroups)
	repository.user.AllowedGroups = nil
	repository.user.DisabledPublicGroups = nil
	permissions, err = access.GroupAccess(context.Background(), 7)
	require.NoError(t, err)
	require.Empty(t, permissions.AllowedGroups)
	require.Empty(t, permissions.DisabledPublicGroups)
	repository.user.Status = "disabled"
	_, err = access.GroupAccess(context.Background(), 7)
	require.Error(t, err)
	repository.user = nil
	_, err = access.GroupAccess(context.Background(), 7)
	require.Error(t, err)
	repository.err = errors.New("identity unavailable")
	_, err = access.GroupAccess(context.Background(), 7)
	require.ErrorIs(t, err, repository.err)
}

// ForGroups records a batch read and returns configured profiles or batchErr.
func (r *availableGroupsAttrRepo) ForGroups(_ context.Context, ids []int64) (map[int64]*routing.ModelAttributeConfig, error) {
	r.batchCalls++
	if r.batchErr != nil {
		return nil, r.batchErr
	}
	out := make(map[int64]*routing.ModelAttributeConfig, len(ids))
	for _, id := range ids {
		if cfg := r.configs[id]; cfg != nil {
			out[id] = cfg
		}
	}
	return out, nil
}

// ForGroup records a single-group read and returns its configured profile or error.
func (r *availableGroupsAttrRepo) ForGroup(_ context.Context, id int64) (*routing.ModelAttributeConfig, error) {
	r.singleCalls++
	if r.perGroupCalls == nil {
		r.perGroupCalls = make(map[int64]int)
	}
	r.perGroupCalls[id]++
	if threshold, ok := r.failAfterPerID[id]; ok && r.perGroupCalls[id] > threshold {
		return nil, r.forGroupErr[id]
	}
	if _, hasThreshold := r.failAfterPerID[id]; !hasThreshold {
		if err := r.forGroupErr[id]; err != nil {
			return nil, err
		}
	}
	return r.configs[id], nil
}

// GetByID returns one active ordinary user snapshot.
func (availableGroupsUserStub) GetByID(context.Context, int64) (*identity.User, error) {
	return &identity.User{ID: 1, Status: "active"}, nil
}

// ListActive returns a copy of the fixture's ordered active groups.
func (r availableGroupsRepoStub) ListActive(context.Context) ([]routing.Group, error) {
	return append([]routing.Group(nil), r.groups...), nil
}

// GetByID returns the matching group from the fixture or ErrGroupNotFound.
func (r availableGroupsRepoStub) GetByID(_ context.Context, id int64) (*routing.Group, error) {
	for i := range r.groups {
		if r.groups[i].ID == id {
			clone := r.groups[i]
			return &clone, nil
		}
	}
	return nil, routing.ErrGroupNotFound
}

// TestProvideKeyHTTPAvailableGroupsBatchesAttributesAndFallsBackPerGroup
// verifies that /groups/available?include_models=true batches model attribute
// lookups via ForGroups while preserving group and model order, and falls back
// per-group to ForGroup when ForGroups fails so healthy groups retain attributes.
func TestProvideKeyHTTPAvailableGroupsBatchesAttributesAndFallsBackPerGroup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groups := []routing.Group{
		{ID: 20, Name: "second-in-order", Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}},
		{ID: 10, Name: "first-id-second-pos", Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}},
	}
	groupRepo := availableGroupsRepoStub{groups: groups}
	keySvc := apikey.NewAPIKeyService(nil, availableGroupsUserStub{}, groupRepo, nil, nil, nil, nil)

	limit10, limit20 := 111, 222
	attrRepo := &availableGroupsAttrRepo{
		configs: map[int64]*routing.ModelAttributeConfig{
			10: {Status: routing.StatusActive, Rules: []routing.ModelAttributeRule{{Models: []string{"gpt-5.4"}, Attributes: modelcatalog.Attributes{OutputLimit: &limit10}}}},
			20: {Status: routing.StatusActive, Rules: []routing.ModelAttributeRule{{Models: []string{"gpt-5.6-sol"}, Attributes: modelcatalog.Attributes{OutputLimit: &limit20}}}},
		},
	}
	attrSvc := &routing.ModelAttributeService{
		Repo:    attrRepo,
		Catalog: routing.ModelAttributeCatalog{View: catalogtestkit.OfflineView},
	}
	policies := routing.NewPricingConfigService(modelCatalogueEmptyPrices{}, nil, routing.PricingConfigOptions{
		ReadGroup: groupRepo.GetByID,
	})
	catalogue := &routing.RequestableCatalogue{
		Read: func(_ context.Context, id *int64) ([]routing.CatalogueProvider, error) {
			if *id == 20 {
				return gatewaycatalogue.CatalogueProviders([]provider.Record{
					{ID: 2, Platform: "openai", Type: "apikey", Credentials: map[string]any{
						"model_whitelist": []string{"gpt-5.6-sol", "gpt-5.4"},
						"model_mapping":   map[string]any{"gpt-5.6-sol": "gpt-5.6-sol", "gpt-5.4": "gpt-5.4"},
					}},
				}), nil
			}
			return gatewaycatalogue.CatalogueProviders([]provider.Record{
				{ID: 1, Platform: "openai", Type: "apikey", Credentials: map[string]any{
					"model_whitelist": []string{"gpt-5.4"},
					"model_mapping":   map[string]any{"gpt-5.4": "gpt-5.4"},
				}},
			}), nil
		},
		Resolver: routing.RequestableResolver{GroupPolicies: policies, Attributes: attrSvc},
	}

	handler := provideKeyHTTP(keySvc, nil, catalogue, attrSvc)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 1}) })
	router.GET("/api/v1/groups/available", handler.GetAvailableGroups)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/groups/available?include_models=true", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var body struct {
		Data []dto.Group `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 2)
	require.Equal(t, int64(20), body.Data[0].ID)
	require.Equal(t, int64(10), body.Data[1].ID)
	require.Equal(t, []string{"gpt-5.4", "gpt-5.6-sol"}, body.Data[0].Models)
	require.Equal(t, []string{"gpt-5.4"}, body.Data[1].Models)
	require.Equal(t, 222, *body.Data[0].ModelAttributes["gpt-5.6-sol"].OutputLimit)
	require.Equal(t, 111, *body.Data[1].ModelAttributes["gpt-5.4"].OutputLimit)
	require.Zero(t, attrRepo.singleCalls)
	require.Equal(t, 1, attrRepo.batchCalls)

	// After a failed prefetch, eligibility and display share one fallback
	// read. The configured failure on a second read must never be reached.
	attrRepo.batchErr = errors.New("corrupt json in batch")
	attrRepo.failAfterPerID = map[int64]int{20: 1}
	attrRepo.forGroupErr = map[int64]error{20: errors.New("corrupt profile 20")}

	recFallback := httptest.NewRecorder()
	router.ServeHTTP(recFallback, httptest.NewRequest(http.MethodGet, "/api/v1/groups/available?include_models=true", nil))
	require.Equal(t, http.StatusOK, recFallback.Code)
	var fallbackBody struct {
		Data []dto.Group `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recFallback.Body.Bytes(), &fallbackBody))
	require.Len(t, fallbackBody.Data, 2)
	require.Equal(t, []string{"gpt-5.4", "gpt-5.6-sol"}, fallbackBody.Data[0].Models)
	require.Equal(t, 222, *fallbackBody.Data[0].ModelAttributes["gpt-5.6-sol"].OutputLimit)
	require.Equal(t, map[int64]int{20: 1, 10: 1}, attrRepo.perGroupCalls)
	require.Equal(t, 111, *fallbackBody.Data[1].ModelAttributes["gpt-5.4"].OutputLimit)
	// A fresh request observes the failed profile, without suppressing group 10.
	failed := httptest.NewRecorder()
	router.ServeHTTP(failed, httptest.NewRequest(http.MethodGet, "/api/v1/groups/available?include_models=true", nil))
	require.Equal(t, http.StatusOK, failed.Code)
	var partial struct {
		Data []dto.Group `json:"data"`
	}
	require.NoError(t, json.Unmarshal(failed.Body.Bytes(), &partial))
	require.Len(t, partial.Data, 2)
	require.Empty(t, partial.Data[0].Models)
	require.Nil(t, partial.Data[0].ModelAttributes)
	require.Equal(t, 111, *partial.Data[1].ModelAttributes["gpt-5.4"].OutputLimit)
}

// GetEffectiveConfigModelPricing returns the configured price card or nil so
// catalog base prices apply.
func (c *countedBillingSettingsPrices) GetEffectiveConfigModelPricing(context.Context, int64, string) *pricing.ModelPricingEntry {
	return c.card
}

// GetEffectiveBillingSettings increments settingsCalls and returns configured or
// default billing settings.
func (c *countedBillingSettingsPrices) GetEffectiveBillingSettings(context.Context, int64) pricing.BillingSettings {
	c.settingsCalls++
	if c.hasSettings {
		return c.settings
	}
	return pricing.DefaultBillingSettings()
}

// effectiveSettings returns configured billing settings or DefaultBillingSettings.
func (c *countedSnapshotPrices) effectiveSettings() pricing.BillingSettings {
	if c.hasSettings {
		return c.settings
	}
	return pricing.DefaultBillingSettings()
}

// GetEffectiveConfigModelPricing returns the configured card for non-snapshot callers.
func (c *countedSnapshotPrices) GetEffectiveConfigModelPricing(context.Context, int64, string) *pricing.ModelPricingEntry {
	return c.card
}

// GetEffectiveBillingSettings records direct non-snapshot settings reads.
func (c *countedSnapshotPrices) GetEffectiveBillingSettings(context.Context, int64) pricing.BillingSettings {
	c.directSettingsCalls++
	return c.effectiveSettings()
}

// GroupBillingSettingsSnapshot captures the group's settings once per quoter
// initialization and returns the active snapshot identifier.
func (c *countedSnapshotPrices) GroupBillingSettingsSnapshot(context.Context, int64) (pricing.BillingSettings, uint64) {
	c.snapshotSettingsCalls++
	return c.effectiveSettings(), c.snapshotID
}

// ResolveGroupModelPricingSnapshot resolves a model card against knownID and
// reports changed=false while snapshotID matches knownID.
func (c *countedSnapshotPrices) ResolveGroupModelPricingSnapshot(
	_ context.Context,
	_ int64,
	model string,
	knownID uint64,
) (string, *pricing.ModelPricingEntry, pricing.BillingSettings, uint64, bool) {
	c.snapshotResolveCalls++
	if knownID != 0 && knownID == c.snapshotID {
		return model, c.card, pricing.BillingSettings{}, c.snapshotID, false
	}
	return model, c.card, c.effectiveSettings(), c.snapshotID, true
}

// TestMarketplaceGroupQuoterReusesBillingSettingsPerGroup quotes models in one
// group through both versioned snapshot and unversioned custom price sources.
// Versioned sources capture group billing settings once per group, while
// unversioned sources read settings per quote and reflect live price updates.
func TestMarketplaceGroupQuoterReusesBillingSettingsPerGroup(t *testing.T) {
	catalog := marketplaceLongContextCatalog{
		entries: map[string]*pricing.CatalogModelPricing{
			"claude-sonnet-4-6": {
				InputPricePresent:               true,
				OutputPricePresent:              true,
				InputCostPerToken:               1e-6,
				OutputCostPerToken:              2e-6,
				LongContextInputTokenThreshold:  200000,
				LongContextInputCostMultiplier:  2.0,
				LongContextOutputCostMultiplier: 2.0,
			},
		},
	}
	calc := billing.NewCalculator(catalog, billing.CalculatorOptions{})

	versionedSource := &countedSnapshotPrices{snapshotID: 1}
	versionedPrices := marketplacePrices{
		resolver:   billing.NewPriceResolver(versionedSource, calc, nil, nil),
		calculator: calc,
	}
	versionedQuoter := versionedPrices.GroupQuoter(context.Background(), 7)
	for _, model := range []string{"gpt-5.4", "gpt-5.5", "claude-sonnet-4-6"} {
		_ = versionedQuoter(context.Background(), routing.MarketplaceQuoteRequest{
			Model:          model,
			GroupID:        7,
			RateMultiplier: 1.0,
		})
	}
	require.Equal(t, 1, versionedSource.snapshotSettingsCalls)
	require.Equal(t, 3, versionedSource.snapshotResolveCalls)
	require.Zero(t, versionedSource.directSettingsCalls)

	v1In, v1Out := 1e-6, 2e-6
	unversionedSource := &countedBillingSettingsPrices{
		hasSettings: true,
		settings:    pricing.BillingSettings{LongContextPricingEnabled: true},
		card: &pricing.ModelPricingEntry{
			BillingMode: pricing.BillingModeToken,
			Models:      []string{"claude-sonnet-4-6"},
			InputPrice:  &v1In,
			OutputPrice: &v1Out,
		},
	}
	unversionedPrices := marketplacePrices{
		resolver:   billing.NewPriceResolver(unversionedSource, calc, nil, nil),
		calculator: calc,
	}
	unversionedQuoter := unversionedPrices.GroupQuoter(context.Background(), 7)
	for _, model := range []string{"gpt-5.4", "gpt-5.5"} {
		_ = unversionedQuoter(context.Background(), routing.MarketplaceQuoteRequest{
			Model:          model,
			GroupID:        7,
			RateMultiplier: 1.0,
		})
	}
	quoteBeforeUpdate := unversionedQuoter(context.Background(), routing.MarketplaceQuoteRequest{
		Model:          "claude-sonnet-4-6",
		GroupID:        7,
		RateMultiplier: 1.0,
	})
	require.Equal(t, 3, unversionedSource.settingsCalls)
	require.Len(t, quoteBeforeUpdate.ContextIntervals, 2)
	require.InDelta(t, 1e-6, quoteBeforeUpdate.ContextIntervals[0].InputPricePerToken, 1e-12)
	require.InDelta(t, 2e-6, quoteBeforeUpdate.ContextIntervals[1].InputPricePerToken, 1e-12)

	// Mutate both unit price and billing settings on the unversioned source and
	// verify the existing GroupQuoter closure reflects both updates immediately.
	v2In, v2Out := 4e-6, 8e-6
	unversionedSource.card = &pricing.ModelPricingEntry{
		BillingMode: pricing.BillingModeToken,
		Models:      []string{"claude-sonnet-4-6"},
		InputPrice:  &v2In,
		OutputPrice: &v2Out,
	}
	unversionedSource.settings = pricing.BillingSettings{LongContextPricingEnabled: false}
	quoteAfterUpdate := unversionedQuoter(context.Background(), routing.MarketplaceQuoteRequest{
		Model:          "claude-sonnet-4-6",
		GroupID:        7,
		RateMultiplier: 1.0,
	})
	require.Equal(t, 4, unversionedSource.settingsCalls)
	require.InDelta(t, 4e-6, quoteAfterUpdate.InputPricePerToken, 1e-12)
	require.Empty(t, quoteAfterUpdate.ContextIntervals)
}

// Prefetch returns all configured providers and marks prefetch available.
func (s marketplacePrefetchStub) Prefetch(context.Context) ([]routing.CatalogueProvider, bool, error) {
	return s.providers, true, nil
}

// ResolveRequestableModels panics when prefetch should handle group resolution.
func (marketplacePrefetchStub) ResolveRequestableModels(context.Context, *int64, string) routing.RequestableModelsResult {
	panic("unexpected per-group ResolveRequestableModels call")
}

// TestMarketplaceListVisibleReusesLoadedGroupPolicies runs ListVisible across
// two prefetched groups with versioned and unversioned pricing fixtures.
// Loaded Group views avoid ReadGroup queries, versioned sources capture one
// settings snapshot per group, and unversioned sources read settings per model.
func TestMarketplaceListVisibleReusesLoadedGroupPolicies(t *testing.T) {
	groups := []routing.Group{
		{ID: 1, Name: "g1", Status: "active", ActiveProviderCount: 1, RateMultiplier: 1, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}},
		{ID: 2, Name: "g2", Status: "active", ActiveProviderCount: 1, RateMultiplier: 2, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}},
	}
	readGroupCalls := 0
	policies := routing.NewPricingConfigService(modelCatalogueEmptyPrices{}, nil, routing.PricingConfigOptions{
		ReadGroup: func(context.Context, int64) (*routing.Group, error) {
			readGroupCalls++
			return nil, errors.New("unexpected ReadGroup query")
		},
	})
	providers := gatewaycatalogue.CatalogueProviders([]provider.Record{
		{ID: 11, Platform: "openai", Type: "apikey", GroupIDs: []int64{1, 2}, Credentials: map[string]any{
			"model_whitelist": []string{"gpt-5.4", "gpt-5.6-sol"},
			"model_mapping":   map[string]any{"gpt-5.4": "gpt-5.4", "gpt-5.6-sol": "gpt-5.6-sol"},
		}},
	})
	versionedSource := &countedSnapshotPrices{snapshotID: 1}
	calc := billing.NewCalculator(nil, billing.CalculatorOptions{})
	versionedPrices := marketplacePrices{
		resolver:   billing.NewPriceResolver(versionedSource, calc, nil, nil),
		calculator: calc,
	}
	attrRepo := &availableGroupsAttrRepo{configs: map[int64]*routing.ModelAttributeConfig{}}
	attrSvc := &routing.ModelAttributeService{Repo: attrRepo, Catalog: routing.ModelAttributeCatalog{View: catalogtestkit.OfflineView}}

	svc := routing.NewMarketplace(
		availableGroupsRepoStub{groups: groups},
		nil,
		marketplacePrefetchStub{providers: providers},
		routing.RequestableResolver{GroupPolicies: policies, Attributes: attrSvc},
		versionedPrices,
		nil,
		nil,
		routing.MarketplaceOptions{Attributes: attrSvc.ResolveMarketplaceGroups},
	)
	visible, err := svc.ListVisible(context.Background(), routing.MarketplaceAccess{}, routing.MarketplaceListOptions{})
	require.NoError(t, err)
	require.Len(t, visible, 2)
	require.Zero(t, readGroupCalls)
	require.Zero(t, attrRepo.singleCalls)
	require.Equal(t, 2, versionedSource.snapshotSettingsCalls)
	require.Equal(t, 4, versionedSource.snapshotResolveCalls)
	require.Zero(t, versionedSource.directSettingsCalls)

	// Unversioned PricingSource fixtures delegate per model through PublicQuote,
	// reading GetEffectiveBillingSettings once per (group, model) quote (2x2 = 4).
	unversionedSource := &countedBillingSettingsPrices{}
	unversionedPrices := marketplacePrices{
		resolver:   billing.NewPriceResolver(unversionedSource, calc, nil, nil),
		calculator: calc,
	}
	unversionedMarketplace := routing.NewMarketplace(
		availableGroupsRepoStub{groups: groups},
		nil,
		marketplacePrefetchStub{providers: providers},
		routing.RequestableResolver{GroupPolicies: policies, Attributes: attrSvc},
		unversionedPrices,
		nil,
		nil,
		routing.MarketplaceOptions{Attributes: attrSvc.ResolveMarketplaceGroups},
	)
	visibleUnversioned, err := unversionedMarketplace.ListVisible(context.Background(), routing.MarketplaceAccess{}, routing.MarketplaceListOptions{})
	require.NoError(t, err)
	require.Len(t, visibleUnversioned, 2)
	require.Zero(t, readGroupCalls)
	require.Equal(t, 4, unversionedSource.settingsCalls)

	// When PricingConfigService has ReadGroup == nil, GetGroupPolicy's nil-policy
	// contract must still hold so a group with nil AllowedProtocols keeps its
	// declared text models instead of excluding them via an empty protocol slice.
	unconfiguredPolicies := routing.NewPricingConfigService(modelCatalogueEmptyPrices{}, nil)
	nilProtocolGroups := []routing.Group{
		{ID: 1, Name: "nil-protocols", Status: "active", ActiveProviderCount: 1, RateMultiplier: 1, AllowedProtocols: nil},
	}
	unconfiguredSvc := routing.NewMarketplace(
		availableGroupsRepoStub{groups: nilProtocolGroups},
		nil,
		marketplacePrefetchStub{providers: providers},
		routing.RequestableResolver{GroupPolicies: unconfiguredPolicies, Attributes: attrSvc},
		unversionedPrices,
		nil,
		nil,
		routing.MarketplaceOptions{Attributes: attrSvc.ResolveMarketplaceGroups},
	)
	visibleNilPolicy, err := unconfiguredSvc.ListVisible(context.Background(), routing.MarketplaceAccess{}, routing.MarketplaceListOptions{})
	require.NoError(t, err)
	require.Len(t, visibleNilPolicy, 1)
	require.NotEmpty(t, visibleNilPolicy[0].Models)
	require.Equal(t, 6, unversionedSource.settingsCalls)
}

// ListAll returns a cloned slice of the mutable fixture's PricingConfig rows.
func (r *mutablePricingConfigRepo) ListAll(context.Context) ([]routing.PricingConfig, error) {
	out := make([]routing.PricingConfig, len(r.configs))
	for i := range r.configs {
		out[i] = *r.configs[i].Clone()
	}
	return out, nil
}

// GetModelPricing returns the configured catalog record for model or nil.
func (c marketplaceLongContextCatalog) GetModelPricing(model string) *pricing.CatalogModelPricing {
	return c.entries[model]
}

// ForceUpdate satisfies billing.PriceCatalog for offline fixture pricing.
func (marketplaceLongContextCatalog) ForceUpdate() error {
	return nil
}

// TestMarketplaceGroupQuoterRefreshesAtomicallyWhenPricingVersionChanges
// publishes a new PricingConfig between two calls to the same GroupQuoter
// closure—simultaneously raising unit prices and disabling built-in
// long-context surcharge—and verifies the second quote never mixes new unit
// prices with stale long-context intervals.
func TestMarketplaceGroupQuoterRefreshesAtomicallyWhenPricingVersionChanges(t *testing.T) {
	catalog := marketplaceLongContextCatalog{
		entries: map[string]*pricing.CatalogModelPricing{
			"claude-sonnet-4-6": {
				InputPricePresent:               true,
				OutputPricePresent:              true,
				InputCostPerToken:               1e-6,
				OutputCostPerToken:              2e-6,
				LongContextInputTokenThreshold:  200000,
				LongContextInputCostMultiplier:  2.0,
				LongContextOutputCostMultiplier: 2.0,
			},
		},
	}
	v1In, v1Out := 1e-6, 2e-6
	repo := &mutablePricingConfigRepo{
		configs: []routing.PricingConfig{{
			ID:              1,
			Name:            "v1",
			Status:          routing.StatusActive,
			GroupIDs:        []int64{7},
			BillingSettings: pricing.BillingSettings{LongContextPricingEnabled: true},
			ModelPricing: []pricing.ModelPricingEntry{{
				BillingMode: pricing.BillingModeToken,
				Models:      []string{"claude-sonnet-4-6"},
				InputPrice:  &v1In,
				OutputPrice: &v1Out,
			}},
		}},
	}
	pricingSvc := routing.NewPricingConfigService(repo, nil)
	calc := billing.NewCalculator(catalog, billing.CalculatorOptions{})
	resolver := billing.NewPriceResolver(pricingSvc, calc, nil, nil)
	prices := marketplacePrices{resolver: resolver, calculator: calc}

	quoter := prices.GroupQuoter(context.Background(), 7)
	quoteV1 := quoter(context.Background(), routing.MarketplaceQuoteRequest{
		Model:          "claude-sonnet-4-6",
		GroupID:        7,
		RateMultiplier: 1.0,
	})
	require.Len(t, quoteV1.ContextIntervals, 2, "V1 enables built-in 200k long-context surcharge tiers")
	require.InDelta(t, 1e-6, quoteV1.ContextIntervals[0].InputPricePerToken, 1e-12)
	require.InDelta(t, 2e-6, quoteV1.ContextIntervals[1].InputPricePerToken, 1e-12)

	// Publish V2 mid-listing: raise input price to 5e-6 AND disable long-context tiers.
	v2In, v2Out := 5e-6, 1e-5
	repo.configs = []routing.PricingConfig{{
		ID:              1,
		Name:            "v2",
		Status:          routing.StatusActive,
		GroupIDs:        []int64{7},
		BillingSettings: pricing.BillingSettings{LongContextPricingEnabled: false},
		ModelPricing: []pricing.ModelPricingEntry{{
			BillingMode: pricing.BillingModeToken,
			Models:      []string{"claude-sonnet-4-6"},
			InputPrice:  &v2In,
			OutputPrice: &v2Out,
		}},
	}}
	pricingSvc.InvalidateCache()

	quoteV2 := quoter(context.Background(), routing.MarketplaceQuoteRequest{
		Model:          "claude-sonnet-4-6",
		GroupID:        7,
		RateMultiplier: 1.0,
	})
	require.InDelta(t, 5e-6, quoteV2.InputPricePerToken, 1e-12)
	require.Empty(t, quoteV2.ContextIntervals, "V2 quote must not mix V2 unit prices with V1 LongContextPricingEnabled")
}

// GetModelPricing returns token rates for deepseek-chat.
func (marketplaceDeepSeekToolCatalog) GetModelPricing(model string) *pricing.CatalogModelPricing {
	if model != "deepseek-chat" {
		return nil
	}
	return &pricing.CatalogModelPricing{
		InputPricePresent:  true,
		OutputPricePresent: true,
		InputCostPerToken:  1e-6,
		OutputCostPerToken: 2e-6,
	}
}

// ForceUpdate satisfies billing.PriceCatalog as a no-op.
func (marketplaceDeepSeekToolCatalog) ForceUpdate() error { return nil }

// BillingDefaults supplies DeepSeek Search, Fetch, OCR, TTS, and ASR list rates.
func (marketplaceDeepSeekToolCatalog) BillingDefaults() pricing.OperationPrices {
	searchFetch := 0.75
	ocr := 0.225
	tts := 0.45
	asr := 0.116
	return pricing.OperationPrices{
		DeepSeekSearchPricePer1k:    &searchFetch,
		DeepSeekFetchPricePer1k:     &searchFetch,
		DeepSeekOCRPricePer1kPages:  &ocr,
		DeepSeekTTSPricePer10kChars: &tts,
		DeepSeekASRPricePerHour:     &asr,
	}
}

// TestMarketplaceSynthesizesDeepSeekToolsAndQuotesPerRequest exercises mixed
// DeepSeek chat-and-tool groups alongside tool-only and per-request groups.
// Standalone tool protocols must be stripped from chat models and rendered as
// dedicated Marketplace cards with group-scaled operation prices.
func TestMarketplaceSynthesizesDeepSeekToolsAndQuotesPerRequest(t *testing.T) {
	customOCR := 0.50
	perReqDefault := 0.04
	groups := []routing.Group{
		{
			ID:                  1,
			Name:                "deepseek-mixed",
			Status:              routing.StatusActive,
			ActiveProviderCount: 1,
			RateMultiplier:      2.0,
			AllowedProtocols: []protocol.ProtocolID{
				protocol.ProtocolOpenAIChatCompletions,
				protocol.ProtocolDeepSeekSearch,
				protocol.ProtocolDeepSeekOCR,
				protocol.ProtocolDeepSeekTTS,
				protocol.ProtocolDeepSeekASR,
			},
		},
		{
			ID:                  2,
			Name:                "deepseek-tools-only",
			Status:              routing.StatusActive,
			ActiveProviderCount: 1,
			RateMultiplier:      1.0,
			AllowedProtocols: []protocol.ProtocolID{
				protocol.ProtocolDeepSeekOCR,
			},
		},
	}
	providers := gatewaycatalogue.CatalogueProviders([]provider.Record{
		{
			ID:          101,
			Name:        "ds-mixed",
			Platform:    capability.PlatformDeepseek,
			Type:        capability.ProviderTypeAPIKey,
			Status:      provider.StatusActive,
			Schedulable: true,
			GroupIDs:    []int64{1},
			Credentials: map[string]any{
				"model_whitelist": []string{"deepseek-chat", "custom-per-req"},
				"upstream_protocols": []string{
					"openai_chat_completions",
					"deepseek_search",
					"deepseek_ocr",
					"deepseek_tts",
					"deepseek_asr",
				},
			},
		},
		{
			ID:          102,
			Name:        "ds-ocr-only",
			Platform:    capability.PlatformDeepseek,
			Type:        capability.ProviderTypeAPIKey,
			Status:      provider.StatusActive,
			Schedulable: true,
			GroupIDs:    []int64{2},
			Credentials: map[string]any{
				"upstream_protocols": []string{"deepseek_ocr"},
			},
		},
	})
	repo := &mutablePricingConfigRepo{
		configs: []routing.PricingConfig{{
			ID:       1,
			Name:     "ds-pricing",
			Status:   routing.StatusActive,
			GroupIDs: []int64{1},
			BillingSettings: pricing.BillingSettings{
				DeepSeekOCRPricePer1kPages: &customOCR,
			},
			ModelPricing: []pricing.ModelPricingEntry{{
				BillingMode:     pricing.BillingModePerRequest,
				Models:          []string{"custom-per-req"},
				PerRequestPrice: &perReqDefault,
			}},
		}},
	}
	pricingSvc := routing.NewPricingConfigService(repo, nil, routing.PricingConfigOptions{
		ReadGroup: func(_ context.Context, id int64) (*routing.Group, error) {
			for i := range groups {
				if groups[i].ID == id {
					return &groups[i], nil
				}
			}
			return nil, nil
		},
	})
	calc := billing.NewCalculator(marketplaceDeepSeekToolCatalog{}, billing.CalculatorOptions{})
	prices := marketplacePrices{
		resolver:   billing.NewPriceResolver(pricingSvc, calc, nil, nil),
		calculator: calc,
	}
	attrSvc := &routing.ModelAttributeService{
		Repo:    &availableGroupsAttrRepo{configs: map[int64]*routing.ModelAttributeConfig{}},
		Catalog: routing.ModelAttributeCatalog{View: catalogtestkit.OfflineView},
	}
	svc := routing.NewMarketplace(
		availableGroupsRepoStub{groups: groups},
		nil,
		marketplacePrefetchStub{providers: providers},
		routing.RequestableResolver{GroupPolicies: pricingSvc, Attributes: attrSvc},
		prices,
		nil,
		nil,
		routing.MarketplaceOptions{Attributes: attrSvc.ResolveMarketplaceGroups},
	)

	visible, err := svc.ListPublic(context.Background(), routing.MarketplaceListOptions{})
	require.NoError(t, err)
	require.Len(t, visible, 2)

	dtos := dto.ModelMarketplaceGroupsFromRouting(visible)
	byModel := make(map[string]dto.ModelMarketplaceModel, len(dtos[0].Models))
	for _, m := range dtos[0].Models {
		byModel[m.ID] = m
	}

	// Chat model must not carry standalone tool protocols.
	chatModel := byModel["deepseek-chat"]
	require.Equal(t, []protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions}, chatModel.Protocols)

	// Non-image per_request custom card must quote request_units scaled by 2.0.
	customPerReq := byModel["custom-per-req"]
	require.Equal(t, "per_request", customPerReq.Pricing.PricingMode)
	require.Equal(t, []dto.ModelMarketplaceRequestUnit{{Unit: "request", USDPerUnit: 0.08}}, customPerReq.Pricing.RequestUnits)

	require.Equal(t, []string{"text", "image"}, byModel["deepseek-search"].InputModalities)
	require.Equal(t, []string{"text", "image"}, byModel["deepseek-search"].OutputModalities)

	// Group 1 overrides OCR ($0.50 * 2 = $1.00/1K pages) and inherits defaults for Search/TTS/ASR (* 2).
	require.Equal(t, []dto.ModelMarketplaceRequestUnit{{Unit: "1k_pages", USDPerUnit: 1.0}}, byModel["deepseek-ocr"].Pricing.RequestUnits)
	require.Equal(t, []dto.ModelMarketplaceRequestUnit{{Unit: "1k_calls", USDPerUnit: 1.5}}, byModel["deepseek-search"].Pricing.RequestUnits)
	require.Equal(t, []dto.ModelMarketplaceRequestUnit{{Unit: "10k_chars", USDPerUnit: 0.9}}, byModel["deepseek-tts"].Pricing.RequestUnits)
	require.InDelta(t, 0.232, byModel["deepseek-asr"].Pricing.RequestUnits[0].USDPerUnit, 1e-12)
	_, hasFetch := byModel["deepseek-fetch"]
	require.False(t, hasFetch, "deepseek_fetch was not enabled on group 1")

	// Group 2 has no chat models at all, yet remains visible with its OCR tool card.
	require.Len(t, dtos[1].Models, 1)
	require.Equal(t, "deepseek-ocr", dtos[1].Models[0].ID)
	require.Equal(t, []dto.ModelMarketplaceRequestUnit{{Unit: "1k_pages", USDPerUnit: 0.225}}, dtos[1].Models[0].Pricing.RequestUnits)
}
