package creative

import (
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
)

// token_estimation.go projects delivered files and transient inputs to the
// same pricing rules used for gateway admission and the studio preview.

func estimatedUsage(tokens pricing.UsageTokens) image.TokenUsage {
	return image.TokenUsage{
		InputTokens: tokens.InputTokens, ImageInputTokens: tokens.ImageInputTokens,
		OutputTokens: tokens.OutputTokens, ImageOutputTokens: tokens.ImageOutputTokens, HasUsage: true,
	}
}

// estimateDelivered keeps request geometry for unreadable output headers.
func estimateDelivered(rule *pricing.ImageTokenEstimation, payload *image.TaskPayload, outputs []ProviderOutput) image.TokenUsage {
	input := pricing.ImageTokenEstimateInput{
		Prompt: payload.Prompt, ImageSize: payload.ImageSize, Quality: payload.Quality,
		ThinkingLevel: payload.ThinkingLevel, SourceCount: payload.SourceCount, HasMask: payload.HasMask, FrameCount: payload.FrameCount,
	}
	delivered := make([]pricing.DeliveredImage, 0, len(outputs))
	for _, output := range outputs {
		if !output.Success {
			continue
		}
		w, h, frames, err := output.geometry()
		if err != nil {
			delivered = append(delivered, pricing.DeliveredImage{})
			continue
		}
		delivered = append(delivered, pricing.DeliveredImage{Width: w, Height: h, Frames: frames})
	}
	return estimatedUsage(rule.EstimateDelivered(input, delivered))
}
