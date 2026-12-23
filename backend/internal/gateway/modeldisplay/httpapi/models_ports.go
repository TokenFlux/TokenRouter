package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// models_ports.go supplies local catalogue and middleware reads. Model
// discovery never requires credentials, provider selection or transport.

// Sources holds only the capabilities used by list and detail requests.
type Sources struct {
	Catalogue interface {
		// ResolveRequestableModels validates finite configured candidates for one
		// group and optional platform. An empty result represents current
		// eligibility or a read failure; Restricted can distinguish configured or
		// failed resolution from absence.
		ResolveRequestableModels(context.Context, *int64, string) routing.RequestableModelsResult
		// ResolveSelectedModels validates the supplied concrete names using current
		// group and provider rules. Single-model reads include the exact alias
		// target when configured, while list enumeration uses
		// ResolveRequestableModels instead.
		ResolveSelectedModels(context.Context, *int64, string, []string) routing.RequestableModelsResult
	}
	ReadAccess   func(*gin.Context) (*apikey.APIKey, bool) // authenticated middleware Key reader
	ReadPlatform func(*gin.Context) (string, bool)         // forced route platform reader
}

// Access prefers the typed effective request Key and otherwise copies the
// authenticated middleware Key. A successfully typed effective pointer is
// returned as stored, including typed nil; callers inspect pointer presence
// separately from the flag.
func (p Sources) Access(c *gin.Context) (*apikey.APIKey, bool) {
	if key, ok := gatewayhttp.EffectiveAPIKey(c); ok {
		return key, true
	}
	key, ok := p.ReadAccess(c)
	return apikey.CopyAPIKey(key), ok
}

// preferredSubscription reads the selected subscription for subscription-only
// catalogue filtering. Missing billing data, another mode, or a nil
// subscription returns false; a present subscription is returned as shared
// billing-context storage.
func preferredSubscription(c *gin.Context) (*billing.UserSubscription, bool) {
	value, ok := gatewayhttp.GetAPIKeyBillingContext(c)
	if !ok || value == nil || value.Mode != billing.APIKeyBillingModeSubscription || value.Subscription == nil {
		return nil, false
	}
	return value.Subscription, true
}
