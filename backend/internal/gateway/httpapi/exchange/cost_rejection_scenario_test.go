package exchange

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/billing/testkit"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// TestImageHeartbeatCostRejection keeps a buffered image response valid after a failover denial.
func TestImageHeartbeatCostRejection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, h := requeststate.WithCostHoldHandle(t.Context())
		defer h.Release(ctx)
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/images/generations", nil)
		cfg := billing.NewCostGuardSettingsRuntime(nil, nil)
		cfg.Publish(billing.APICostGuardSettings{Enabled: true, MaxRequestCost: 5, EstimateMultiplier: 1})
		guard := admission.NewAPICostGuard(nil, cfg)
		prices := textPricingFixture(t, pricing.ModelPricingEntry{Models: []string{"cheap"}, BillingMode: pricing.BillingModeImage, PerRequestPrice: new(1.0)}, pricing.ModelPricingEntry{Models: []string{"expensive"}, BillingMode: pricing.BillingModeImage, PerRequestPrice: new(8.0)})
		check := func(model string) error {
			return guard.CheckImage(ctx, admission.APICostGuardInput{Key: &apikey.APIKey{GroupID: testkit.GroupID()}, RequestID: "retry"}, prices.Resolver, billing.ImageEstimate{PricingInput: billing.PricingInput{Model: model}, Usage: pricing.ImageTokenEstimateInput{OutputCount: 1, ImageSize: "1K"}})
		}
		require.NoError(t, check("cheap"))
		stop := gatewayhttp.StartOpenAIImagesJSONKeepalive(c, time.Second)
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		require.True(t, c.Writer.Written())
		err := check("expensive")
		require.ErrorIs(t, err, billing.ErrRequestCostLimitExceeded)
		gatewayhttp.WriteAPICostRejectedError(c, protocol.ProtocolImagesGenerations, err)
		stop()
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
		require.Contains(t, rec.Body.String(), "request_cost_limit_exceeded")
		failure, ok := gatewayhttp.GetOpsStreamError(c)
		require.True(t, ok)
		require.Equal(t, http.StatusBadRequest, failure.IntendedStatus)
		require.True(t, json.Valid(rec.Body.Bytes()), "non-streaming response must remain JSON")
	})
}
