package modelrules

import (
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// grok.go defines xAI Grok request encoding restrictions for text routes. The
// selected upstream protocol determines whether OpenAI-shaped field exclusions
// apply, while GrokDropFields shares model-specific parameter bans between
// attribute resolution and upstream request patching.

// GrokDropFields returns the request parameter names rejected by a specific xAI
// Grok model family. Qualified paths are reduced to their final model segment
// before matching, and models without extra parameter bans return nil.
func GrokDropFields(model string) []string {
	normalized := normalize(model)
	if slash := strings.LastIndex(normalized, "/"); slash >= 0 {
		normalized = normalized[slash+1:]
	}
	switch {
	case strings.HasPrefix(normalized, "grok-4.20"):
		return []string{"logprobs", "top_logprobs"}
	case normalized == "grok-4.5":
		return []string{"presence_penalty", "presencePenalty", "frequency_penalty", "frequencyPenalty", "stop"}
	default:
		return nil
	}
}

// applyGrokEncoding selects payload controls for the final Grok author identity.
func (r *Resolution) applyGrokEncoding(model string, patch *modelcatalog.Attributes) {
	t := r.Target
	// Grok field restrictions are registered for OpenAI-shaped requests; a
	// Messages route does not establish the same payload field ownership.
	if t.UpstreamProtocol == "anthropic_messages" {
		return
	}
	// Grok model-specific removals accompany its control declarations. The
	// forwarding parameter pass consumes DropFields even when the base
	// catalog contains other capability metadata.
	if slices.Contains([]string{"grok-composer", "grok-composer-2.5-fast", "composer-2.5"}, model) {
		patch.ReasoningOptions = new([]modelcatalog.ReasoningOption{})
	}
	if dropped := GrokDropFields(model); len(dropped) > 0 {
		r.Rules.DropFields = append(r.Rules.DropFields, dropped...)
	}
}
