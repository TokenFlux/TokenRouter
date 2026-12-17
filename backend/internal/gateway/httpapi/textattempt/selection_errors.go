package textattempt

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// selection_errors.go presents text selection failures using authenticated
// group data and client-visible model names.
// Selection error diagnosis needs the authenticated group and client-visible
// model while compatible attempts may have different execution targets. HTTP
// adapters mark model and feature denials locally, retain request context when
// present, and choose Google or generic business presentation before the
// attempt loop continues.

func handleGeminiGroupModelUnsupportedError(c *gin.Context, err error) bool {
	var model *routing.GroupModelUnsupportedError
	if !errors.As(err, &model) {
		return false
	}
	gatewayhttp.MarkOpsClientBusinessLimited(c, gatewayhttp.OpsClientBusinessLimitedReasonLocalFeatureGate)
	gatewayhttp.WriteGoogleError(c, http.StatusForbidden, gatewayhttp.FormatGroupModelUnsupportedError(c, model, keyhttp.GetAPIKeyFromContext))
	return true
}

// derefGroupID returns the pointed-to group identifier or zero for absence.
// Callers use zero as the missing-group value in session operations; positive
// group validation remains with request admission.
func derefGroupID(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}
