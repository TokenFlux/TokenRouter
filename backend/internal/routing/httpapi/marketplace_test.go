package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/httpapi/dto"
)

// marketplace_test.go verifies public and authenticated marketplace HTTP contracts.
// Controlled group permissions expose grant and public-denial changes between
// requests, while real catalog assembly and JSON decoding protect group
// isolation, response metadata, and optional capacity behavior without a
// database or upstream provider.

// marketplaceHTTPGroups supplies one group with provider membership for
// market browsing tests.
type marketplaceHTTPGroups struct{}

// marketplaceHTTPCapacity records capacity reads initiated by marketplace
// HTTP requests.
type marketplaceHTTPCapacity struct {
	calls int // observed capacity reader calls
}

// marketplaceHTTPModels supplies a visible requestable model for capacity
// parameter tests.
type marketplaceHTTPModels struct{}

// marketplacePersonalGroups provides public and exclusive groups in repository order.
type marketplacePersonalGroups struct{}

// marketplaceMetricsHTTPGroups supplies public enabled, public disabled, and
// exclusive enabled groups for runtime metrics HTTP tests.
type marketplaceMetricsHTTPGroups struct{}

// marketplaceMetricsHTTPReader returns a fixed unmasked snapshot for HTTP tests.
type marketplaceMetricsHTTPReader struct{}

// marketplaceHTTPAccess supplies mutable group permissions and records
// authenticated account reads.
type marketplaceHTTPAccess struct {
	access routing.MarketplaceAccess // current server-side group permissions
	userID int64                     // last authenticated account identifier
	err    error                     // injected permission read failure
}

// ListActive returns one fixture group with an active provider association.
func (marketplaceHTTPGroups) ListActive(context.Context) ([]routing.Group, error) {
	return []routing.Group{{ID: 1, ActiveProviderCount: 1}}, nil
}

// GetGroupCapacityByIDs counts a capacity read and returns the fixture
// group's zero summary. The requested IDs are ignored so the test isolates
// whether the HTTP capacity option initiates a read.
func (s *marketplaceHTTPCapacity) GetGroupCapacityByIDs(context.Context, []int64) (map[int64]accessview.GroupCapacitySummary, error) {
	s.calls++
	return map[int64]accessview.GroupCapacitySummary{1: {}}, nil
}

// TestMarketplaceCapacityQuery serves default, enabled, disabled, and
// malformed capacity options. It checks response status, reader call count,
// capacity JSON presence, and continued model visibility for successful
// queries.
func TestMarketplaceCapacityQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		query  string // URL capacity query suffix
		status int    // expected HTTP response status
		calls  int    // expected capacity reader calls
	}{
		{"", 200, 1},
		{"?include_capacity=true", 200, 1},
		{"?include_capacity=false", 200, 0},
		{"?include_capacity=invalid", 400, 0},
	} {
		t.Run(tc.query, func(t *testing.T) {
			capacity := &marketplaceHTTPCapacity{}
			core := routing.NewMarketplace(marketplaceHTTPGroups{}, nil, marketplaceHTTPModels{}, routing.RequestableResolver{}, nil, capacity, nil, routing.MarketplaceOptions{})
			router := gin.New()
			RegisterPublicMarketplaceRoutes(router.Group("/api/v1"), NewMarketplaceHandler(core, nil, nil))
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/marketplace/models"+tc.query, nil))
			require.Equal(t, tc.status, response.Code)
			require.Equal(t, tc.calls, capacity.calls)
			if tc.calls > 0 {
				require.Contains(t, response.Body.String(), `"capacity":`)
			} else {
				require.NotContains(t, response.Body.String(), `"capacity":`)
			}
			if tc.status == 200 {
				require.Contains(t, response.Body.String(), `"id":"model"`)
			}
		})
	}
}

// ResolveRequestableModels returns one fixture model for every group catalog
// query.
func (marketplaceHTTPModels) ResolveRequestableModels(context.Context, *int64, string) routing.RequestableModelsResult {
	return routing.RequestableModelsResult{Models: []routing.RequestableModel{{ID: "model"}}}
}

// Prefetch declines prefetched provider data for the HTTP fixture. The false
// result makes Marketplace resolve the visible group through its single-group
// resolver, which returns the model used by these assertions.
func (marketplaceHTTPModels) Prefetch(context.Context) ([]routing.CatalogueProvider, bool, error) {
	return nil, false, nil
}

// ListActive returns enabled groups with providers for HTTP authorization scenarios.
func (marketplacePersonalGroups) ListActive(context.Context) ([]routing.Group, error) {
	return []routing.Group{
		{ID: 1, ActiveProviderCount: 1},
		{ID: 2, ActiveProviderCount: 1, IsExclusive: true},
		{ID: 3, ActiveProviderCount: 1, IsExclusive: true},
		{ID: 4, ActiveProviderCount: 1},
	}, nil
}

// GroupAccess records userID on the stub and returns the configured exclusive
// grants, public-group denials, and optional read error. Tests mutate access
// and err between requests while keeping slices read-only during a call.
func (a *marketplaceHTTPAccess) GroupAccess(_ context.Context, userID int64) (routing.MarketplaceAccess, error) {
	a.userID = userID
	return a.access, a.err
}

// TestMarketplacePersonalAuthorization serves requests across grant changes and
// public-group denials. Authentication context determines the account, and
// public requests, spoofed query parameters, malformed options, and permission
// failures cannot expose denied or private groups.
func TestMarketplacePersonalAuthorization(t *testing.T) {
	gin.SetMode(gin.TestMode)
	access := &marketplaceHTTPAccess{access: routing.MarketplaceAccess{AllowedGroups: []int64{2}}}
	capacity := &marketplaceHTTPCapacity{}
	core := routing.NewMarketplace(marketplacePersonalGroups{}, nil, marketplaceHTTPModels{}, routing.RequestableResolver{}, nil, capacity, nil, routing.MarketplaceOptions{})
	handler := NewMarketplaceHandler(core, nil, access)
	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterPublicMarketplaceRoutes(v1, handler)
	personal := v1.Group("")
	personal.Use(func(c *gin.Context) {
		if c.GetHeader("X-Test-Authenticated") == "yes" {
			c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 7})
		}
	})
	RegisterUserMarketplaceRoutes(personal, handler)
	for _, scenario := range []struct {
		name          string                    // named authorization scenario
		path          string                    // requested relative endpoint
		authenticated bool                      // installs the fixture identity
		permissions   routing.MarketplaceAccess // current server-side permissions
		readErr       error                     // permission reader failure
		status        int                       // expected HTTP status
		ids           []int64                   // expected visible group order
	}{
		{"anonymous", "/models/available", false, routing.MarketplaceAccess{AllowedGroups: []int64{2}}, nil, 401, nil},
		{"own grants", "/models/available?include_capacity=false&user_id=8&allowed_groups=3&disabled_public_groups=4", true, routing.MarketplaceAccess{AllowedGroups: []int64{2}}, nil, 200, []int64{2, 1, 4}},
		{"other account", "/models/available?include_capacity=false", true, routing.MarketplaceAccess{AllowedGroups: []int64{3}}, nil, 200, []int64{3, 1, 4}},
		{"revoked", "/models/available?include_capacity=false", true, routing.MarketplaceAccess{}, nil, 200, []int64{1, 4}},
		{"disabled public group", "/models/available?include_capacity=false", true, routing.MarketplaceAccess{AllowedGroups: []int64{2}, DisabledPublicGroups: []int64{1}}, nil, 200, []int64{2, 4}},
		{"all public disabled", "/models/available?include_capacity=false", true, routing.MarketplaceAccess{DisabledPublicGroups: []int64{1, 4}}, nil, 200, []int64{}},
		{"public", "/models?include_capacity=false", true, routing.MarketplaceAccess{AllowedGroups: []int64{2}, DisabledPublicGroups: []int64{1}}, nil, 200, []int64{1, 4}},
		{"invalid option", "/models/available?include_capacity=bad", true, routing.MarketplaceAccess{AllowedGroups: []int64{2}}, nil, 400, nil},
		{"read failure", "/models/available", true, routing.MarketplaceAccess{AllowedGroups: []int64{2}}, errors.New("permission store unavailable"), 500, nil},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			access.access = scenario.permissions
			access.err = scenario.readErr
			request := httptest.NewRequest(http.MethodGet, "/api/v1/marketplace"+scenario.path, nil)
			if scenario.authenticated {
				request.Header.Set("X-Test-Authenticated", "yes")
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			require.Equal(t, scenario.status, response.Code)
			if scenario.status != 200 {
				require.NotContains(t, response.Body.String(), `"is_exclusive":true`)
				return
			}
			var body struct {
				Data []dto.ModelMarketplaceGroup `json:"data"` // decoded authorized catalog groups
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
			ids := make([]int64, 0, len(body.Data))
			for _, group := range body.Data {
				ids = append(ids, group.ID)
				require.Equal(t, group.ID == 2 || group.ID == 3, group.IsExclusive)
			}
			require.Equal(t, scenario.ids, ids)
			if scenario.name != "public" {
				require.Equal(t, int64(7), access.userID)
				require.Equal(t, "private, no-store", response.Header().Get("Cache-Control"))
			}
		})
	}
	require.Zero(t, capacity.calls)
}

// ListActive returns fixture groups with distinct runtime metric opt-in flags.
func (marketplaceMetricsHTTPGroups) ListActive(context.Context) ([]routing.Group, error) {
	return []routing.Group{
		{
			ID:                  1,
			ActiveProviderCount: 1,
			RoutingPolicy: accessview.GroupRoutingPolicy{
				FeaturesConfig: map[string]any{
					routing.FeatureKeyMarketplaceRuntimeMetrics: map[string]any{
						"ttft": true,
						"tps":  true,
					},
				},
			},
		},
		{
			ID:                  2,
			ActiveProviderCount: 1,
			IsExclusive:         true,
			RoutingPolicy: accessview.GroupRoutingPolicy{
				FeaturesConfig: map[string]any{
					routing.FeatureKeyMarketplaceRuntimeMetrics: map[string]any{
						"cache_hit_rate": true,
					},
				},
			},
		},
		{ID: 3, ActiveProviderCount: 1},
	}, nil
}

// GetGroupModelMetrics supplies one unmasked snapshot with low sample count.
func (marketplaceMetricsHTTPReader) GetGroupModelMetrics(context.Context, routing.MarketplaceRuntimeMetricsQuery) (*routing.MarketplaceRuntimeMetricsSnapshot, error) {
	ttft := 420.5
	tps := 66.2
	hit := 75.0
	dur := 2100.0
	return &routing.MarketplaceRuntimeMetricsSnapshot{
		Summary: routing.MarketplaceRuntimeMetricsSummary{
			SampleCount: 4, TTFTSampleCount: 4, TPSSampleCount: 2, DurationSampleCount: 4, TotalInputTokens: 8489,
			AvgTTFTMs:       &ttft,
			AvgTPS:          &tps,
			AvgCacheHitRate: &hit,
			AvgDurationMs:   &dur,
		},
		Points: []routing.MarketplaceRuntimeMetricsPoint{
			{
				Bucket: "2026-12-07 10:00",
				MarketplaceRuntimeMetricsSummary: routing.MarketplaceRuntimeMetricsSummary{
					SampleCount: 4, TTFTSampleCount: 4, TPSSampleCount: 2, DurationSampleCount: 4, TotalInputTokens: 8489,
					AvgTTFTMs:       &ttft,
					AvgTPS:          &tps,
					AvgCacheHitRate: &hit,
					AvgDurationMs:   &dur,
				},
			},
		},
	}, nil
}

// TestMarketplaceRuntimeMetricsHTTP verifies public and personal runtime metrics
// endpoints across invalid parameters, disabled groups, exclusive authorization,
// cache headers, and masked DTO fields.
func TestMarketplaceRuntimeMetricsHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	access := &marketplaceHTTPAccess{access: routing.MarketplaceAccess{AllowedGroups: []int64{2}}}
	core := routing.NewMarketplace(
		marketplaceMetricsHTTPGroups{},
		nil,
		marketplaceHTTPModels{},
		routing.RequestableResolver{},
		nil,
		nil,
		nil,
		routing.MarketplaceOptions{
			Timezone:       "UTC",
			RuntimeMetrics: marketplaceMetricsHTTPReader{},
		},
	)
	handler := NewMarketplaceHandler(core, nil, access)
	router := gin.New()
	v1 := router.Group("/api/v1")
	RegisterPublicMarketplaceRoutes(v1, handler)
	personal := v1.Group("")
	personal.Use(func(c *gin.Context) {
		if c.GetHeader("X-Test-Authenticated") == "yes" {
			c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 7})
		}
	})
	RegisterUserMarketplaceRoutes(personal, handler)

	for _, tc := range []struct {
		name          string // test case label
		path          string // request URL under /api/v1/marketplace
		authenticated bool   // sets auth subject when true
		status        int    // expected HTTP status code
	}{
		{"invalid group id", "/groups/abc/models/metrics?model=model", false, 400},
		{"missing model", "/groups/1/models/metrics", false, 400},
		{"invalid timezone", "/groups/1/models/metrics?model=model&timezone=Mars/Olympus", false, 400},
		{"range exceeds 90 days", "/groups/1/models/metrics?model=model&start_time=2026-01-01T00:00:00Z&end_time=2026-06-01T00:00:00Z", false, 400},
		{"hour granularity exceeds 7 days", "/groups/1/models/metrics?model=model&start_time=2026-12-01T00:00:00Z&end_time=2026-12-15T00:00:00Z&granularity=hour", false, 400},
		{"default disabled group", "/groups/3/models/metrics?model=model", false, 404},
		{"exclusive denied on public", "/groups/2/models/metrics?model=model", false, 404},
		{"public enabled group", "/groups/1/models/metrics?model=model&start_time=2026-12-06T10:00:00Z&end_time=2026-12-07T10:00:00Z", false, 200},
		{"personal unauthorized anonymous", "/available/groups/2/models/metrics?model=model", false, 401},
		{"personal authorized exclusive", "/available/groups/2/models/metrics?model=model&start_time=2026-12-06T10:00:00Z&end_time=2026-12-07T10:00:00Z", true, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/marketplace"+tc.path, nil)
			if tc.authenticated {
				req.Header.Set("X-Test-Authenticated", "yes")
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code)
			if tc.status != 200 {
				return
			}
			var body struct {
				Data dto.ModelMarketplaceRuntimeMetrics `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.True(t, body.Data.LowSample)
			require.Len(t, body.Data.Points, 1)
			require.Equal(t, body.Data.EnabledMetrics, body.Data.Points[0].LowSampleMetrics)
			require.Equal(t, body.Data.EnabledMetrics, body.Data.Summary.LowSampleMetrics)
			for _, hidden := range []string{"sample_count", "input_tokens", "min_samples", "min_input_tokens"} {
				require.NotContains(t, rec.Body.String(), hidden)
			}
			if tc.name == "public enabled group" {
				require.Equal(t, []string{"ttft", "tps"}, body.Data.EnabledMetrics)
				require.NotNil(t, body.Data.Summary.AvgTTFTMs)
				require.NotNil(t, body.Data.Summary.AvgTPS)
				require.Nil(t, body.Data.Summary.AvgCacheHitRate)
				require.Nil(t, body.Data.Summary.AvgDurationMs)
			}
			if tc.name == "personal authorized exclusive" {
				require.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
				require.Equal(t, []string{"cache_hit_rate"}, body.Data.EnabledMetrics)
				require.NotNil(t, body.Data.Summary.AvgCacheHitRate)
				require.Nil(t, body.Data.Summary.AvgTTFTMs)
			}
		})
	}
}
