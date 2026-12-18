package health

import (
	"context"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
)

// observation.go captures the admitted attempt's health evidence, separating
// explicit model presence from the fallback used for transient failures.

// FromContext captures response evidence and request hints
// for provider health handling. Headers and body are borrowed, so callers keep
// them stable while the health consumer reads.
//
// Model retains the first supplied argument verbatim and ModelProvided records
// its presence, including an empty value. EffectiveModel uses the trimmed
// nonblank first argument or the stored attempt hint; later arguments are
// ignored. HandleDefault uses argument presence for model observation, while
// temporary-rule checks use EffectiveModel.
func FromContext(ctx context.Context, status int, headers http.Header, body []byte, models []string) provideradapter.HealthObservation {
	input := provideradapter.HealthObservation{
		Status:         status,
		Headers:        headers,
		Body:           body,
		EffectiveModel: requeststate.HealthModel(ctx, models),
		ModelProvided:  len(models) > 0,
		Thinking:       requeststate.HealthThinking(ctx),
		Effort:         requeststate.RoutingReasoningEffortFromContext(ctx),
		ImagesEndpoint: requeststate.OpenAIImagesEndpointFromContext(ctx),
	}
	if len(models) > 0 {
		input.Model = models[0]
	}
	return input
}
