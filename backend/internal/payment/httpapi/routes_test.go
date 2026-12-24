package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// routes_test.go verifies purchase, recovery, and provider callback registration while
// omitting an AI-channel listing. The fixture supplies empty handlers and
// pass-through guards, then inspects Gin's registered route table; it checks
// endpoint presence rather than invoking authentication or payment operations.

// routePlansStub supplies no-op billing plan endpoints used solely while
// registering payment routes.
type routePlansStub struct{}

// TestPaymentRoutesDoNotExposeAIChannels registers payment handlers with
// pass-through guards and inspects Gin's route table. It requires
// checkout-info, force-expire, and draft-provider test routes, verifies that
// EPUSDT accepts GET and POST while Infini accepts POST only, and confirms the
// payment channels route remains absent.
func TestPaymentRoutesDoNotExposeAIChannels(t *testing.T) {
	router := gin.New()
	passThrough := func(c *gin.Context) { c.Next() }

	RegisterRoutes(
		router.Group("/api/v1"),
		&PaymentHandler{},
		&PaymentWebhookHandler{},
		&AdminHandler{},
		&routePlansStub{},
		RouteMiddleware{JWT: passThrough, BackendMode: passThrough, Panel: passThrough, PublicIP: passThrough, Admin: passThrough, Audit: passThrough},
	)

	registered := make(map[string]bool)
	for _, route := range router.Routes() {
		registered[route.Method+" "+route.Path] = true
	}

	require.True(t, registered[http.MethodPost+" /api/v1/payment/webhook/epusdt"])
	require.True(t, registered[http.MethodGet+" /api/v1/payment/webhook/epusdt"])
	require.True(t, registered[http.MethodPost+" /api/v1/payment/webhook/infini"])
	require.False(t, registered[http.MethodGet+" /api/v1/payment/webhook/infini"])
	require.False(t, registered[http.MethodGet+" /api/v1/payment/channels"])
	require.True(t, registered[http.MethodGet+" /api/v1/payment/checkout-info"])
	require.True(t, registered[http.MethodPost+" /api/v1/admin/payment/orders/:id/force-expire"])
	require.True(t, registered[http.MethodPost+" /api/v1/admin/payment/providers/test"])
	require.True(t, registered[http.MethodPost+" /api/v1/admin/payment/exchange-rates/sync"])
}

// TestPaymentRoutesApplyBuyerAuditAndPublicIPLimiter verifies that buyer routes
// run JWT, BackendMode, Panel, and Audit in order, while public order recovery
// routes run only the PublicIP limiter.
func TestPaymentRoutesApplyBuyerAuditAndPublicIPLimiter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name      string
		path      string
		stopAfter string
		want      []string
	}{
		{name: "buyer create order", path: "/api/v1/payment/orders", stopAfter: "audit", want: []string{"jwt", "backend", "panel", "audit"}},
		{name: "buyer cancel order", path: "/api/v1/payment/orders/1/cancel", stopAfter: "audit", want: []string{"jwt", "backend", "panel", "audit"}},
		{name: "public verify", path: "/api/v1/payment/public/orders/verify", stopAfter: "public_ip", want: []string{"public_ip"}},
		{name: "public resolve", path: "/api/v1/payment/public/orders/resolve", stopAfter: "public_ip", want: []string{"public_ip"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen []string
			record := func(label string) gin.HandlerFunc {
				return func(c *gin.Context) {
					seen = append(seen, label)
					if label == tc.stopAfter {
						c.AbortWithStatus(http.StatusNoContent)
						return
					}
					c.Next()
				}
			}
			router := gin.New()
			RegisterRoutes(
				router.Group("/api/v1"),
				&PaymentHandler{},
				&PaymentWebhookHandler{},
				&AdminHandler{},
				&routePlansStub{},
				RouteMiddleware{
					JWT:         record("jwt"),
					BackendMode: record("backend"),
					Panel:       record("panel"),
					PublicIP:    record("public_ip"),
					Admin:       record("admin"),
					Audit:       record("audit"),
				},
			)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.path, nil))
			require.Equal(t, http.StatusNoContent, rec.Code)
			require.Equal(t, tc.want, seen)
		})
	}
}

// GetPlans supplies the no-op buyer sale listing handler for route
// registration.
func (*routePlansStub) GetPlans(*gin.Context) {}

// ListPlans supplies the no-op administrator plan listing handler for route
// registration.
func (*routePlansStub) ListPlans(*gin.Context) {}

// CreatePlan supplies the no-op administrator plan creation handler for route
// registration.
func (*routePlansStub) CreatePlan(*gin.Context) {}

// UpdatePlan supplies the no-op administrator plan update handler for route
// registration.
func (*routePlansStub) UpdatePlan(*gin.Context) {}

// DeletePlan supplies the no-op administrator plan deletion handler for route
// registration.
func (*routePlansStub) DeletePlan(*gin.Context) {}
