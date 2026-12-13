package requeststate

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// responses_features.go carries immutable Responses transport requirements
// between request admission and provider selection. Only small flags travel
// through the request context so scheduler checks and retries do not retain
// or rescan large inline media attachments.

// responsesFeaturesKey keeps a turn's requirements separate from model routing.
type responsesFeaturesKey struct{}

// WithResponsesFeatures binds one turn's requirements, including a zero value
// that clears an inherited requirement. Nil contexts default to
// context.Background(), and callers derive each retry from the same admitted
// turn until a new request has been validated.
func WithResponsesFeatures(ctx context.Context, features openai.ResponsesFeatures) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, responsesFeaturesKey{}, features)
}

// ResponsesFeatures returns the request requirements or zero for ordinary traffic.
func ResponsesFeatures(ctx context.Context) openai.ResponsesFeatures {
	if ctx == nil {
		return openai.ResponsesFeatures{}
	}
	features, _ := ctx.Value(responsesFeaturesKey{}).(openai.ResponsesFeatures)
	return features
}
