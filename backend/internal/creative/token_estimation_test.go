package creative

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
)

// token_estimation_test.go checks delivery-specific image metadata and fallback.

// TestDeliveredTokenFallback keeps requested geometry when an output has no
// readable header. Multiple outputs share the text and reference charges,
// while the requested animation length scales only their image contribution.
func TestDeliveredTokenFallback(t *testing.T) {
	rule := pricing.ImageTokenRules("gpt-image-2.6", "draw")
	payload := &image.TaskPayload{ImageSize: "1536x1024", Quality: "auto", SourceCount: 1, FrameCount: 3}
	outputs := []ProviderOutput{{Success: true, Mime: "image/png"}, {Success: true, Mime: "image/png"}}
	usage := estimateDelivered(rule, payload, outputs)
	require.Equal(t, 1132, usage.InputTokens)
	require.Equal(t, 2*3*1132, usage.ImageOutputTokens)
	payload.ImageSize = "auto"
	require.Equal(t, 2*3*1449, estimateDelivered(rule, payload, outputs).ImageOutputTokens)

	// Decoded positive GIF frame counts override the requested frame count.
	gifBytes := encodeTestGIF(t, 1024, 1024, 5)
	gifPayload := &image.TaskPayload{ImageSize: "1024x1024", Quality: "auto", FrameCount: 9}
	gifUsage := estimateDelivered(rule, gifPayload, []ProviderOutput{{Success: true, Mime: "image/gif", Bytes: gifBytes}})
	require.Equal(t, 5*1449, gifUsage.ImageOutputTokens)
}
