package httpapi

import (
	"github.com/gin-gonic/gin"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
)

// reasoning_effort_usage.go stamps the original client effort on HTTP
// completion records. Adapters only see the rewritten request and cannot
// recover the original choice. Keep their evidence when no choice was bound.

// StampOpenAIRequestedReasoningEffort binds the admitted client choice.
func StampOpenAIRequestedReasoningEffort(result *gatewayexecution.Observation, c *gin.Context) {
	if result == nil || c == nil || c.Request == nil {
		return
	}
	if effort := requeststate.RequestedReasoningEffortFromContext(c.Request.Context()); effort != nil {
		result.RequestedReasoningEffort = effort
	}
}

// StampForwardRequestedReasoningEffort binds the same choice on native paths.
func StampForwardRequestedReasoningEffort(result *gatewayexecution.NativeResult, c *gin.Context) {
	if result == nil || c == nil || c.Request == nil {
		return
	}
	if effort := requeststate.RequestedReasoningEffortFromContext(c.Request.Context()); effort != nil {
		result.RequestedReasoningEffort = effort
	}
}
