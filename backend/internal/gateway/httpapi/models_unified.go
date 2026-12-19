package httpapi

import (
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/modeldisplay"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// models_unified.go formats Key-projected models for OpenAI, Grok, and
// Claude-compatible clients. The public ID always survives enrichment.

// compositeModelItems intentionally omits route ownership and uses the
// complete prefixed name so similarly named groups stay distinguishable.
func compositeModelItems(items []listedModel) []gin.H {
	out := make([]gin.H, 0, len(items))
	for _, item := range items {
		out = append(out, gin.H{"id": item.id, "object": "model", "type": "model", "created": 0, "created_at": "", "owned_by": "token-router", "display_name": item.id})
	}
	return out
}

// publicMetadata reads vendor metadata using the one-hop target. With no
// known display name an alias must not expose an internal target ID.
func (h *ModelsHandler) publicMetadata(item listedModel) modeldisplay.OpenAIModel {
	model := h.catalog.Model(item.target.ID)
	model.ID = item.id
	if model.DisplayName == item.target.ID {
		model.DisplayName = item.id
	}
	if item.attributes.DisplayName != nil {
		model.DisplayName = *item.attributes.DisplayName
	}
	return model
}

// unifiedModelItems preserves configured order, including xAI effort choices.
func (h *ModelsHandler) unifiedModelItems(items []listedModel) []gin.H {
	out := make([]gin.H, 0, len(items))
	for _, item := range items {
		model := h.publicMetadata(item)
		row := gin.H{"id": item.id, "object": "model", "type": "model", "display_name": model.DisplayName, "owned_by": model.OwnedBy, "created": model.Created}
		if model.OwnedBy == "xai" || item.grok() {
			row["owned_by"] = "xai"
			row["created"] = 0
			if values := item.attributes.Efforts(); len(values) > 0 {
				row["supportsReasoningEffort"] = true
				row["reasoningEffort"], row["reasoningEfforts"] = grokEffortOptions(values)
			}
		}
		out = append(out, row)
	}
	return out
}

// grok reports whether any admitted provider route supplies xAI metadata.
func (m listedModel) grok() bool {
	for _, route := range m.target.Routes {
		if route.Target.Platform == capability.PlatformGrok {
			return true
		}
	}
	return false
}

// writePlatformModels keeps the existing platform-specific response shapes.
func (h *ModelsHandler) writePlatformModels(c *gin.Context, platform string, items []listedModel) {
	out := make([]any, 0, len(items))
	for _, item := range items {
		model := h.publicMetadata(item)
		switch platform {
		case capability.PlatformOpenAI:
			out = append(out, model)
		case capability.PlatformGrok:
			grok := grokModelListItem{GrokModel: modeldisplay.GrokModel{ID: item.id, Object: "model", OwnedBy: "xai", DisplayName: model.DisplayName}, Type: "model"}
			if efforts := item.attributes.Efforts(); len(efforts) > 0 {
				grok.SupportsReasoningEffort = true
				grok.ReasoningEffort, grok.ReasoningEfforts = grokEffortOptions(efforts)
			}
			out = append(out, grok)
		default:
			out = append(out, modeldisplay.ClaudeModel{ID: item.id, Type: "model", DisplayName: model.DisplayName})
		}
	}
	c.JSON(http.StatusOK, gin.H{"object": "list", "data": out})
}

// grokEffortOptions builds ordered display options and returns their chosen
// default value. Empty input returns an empty default and nil options. High
// is preferred when present; otherwise the first supplied value becomes the
// default.
//
// Every input entry retains its exact Value and position, including
// duplicates or empty strings. Labels capitalize the first-byte prefix of
// nonempty values, with xhigh displayed as xHigh. Each Default flag compares
// its retained value with the chosen default, so duplicate default values
// each receive that flag. Callers display labels while sending the retained
// values upstream.
func grokEffortOptions(values []string) (string, []grokReasoningEffortOption) {
	if len(values) == 0 {
		return "", nil
	}
	defaultValue := values[0]
	// The returned default controls each option's Default flag. Prefer the
	// supplied high value while retaining configured ordering for the separate
	// client choice list.
	if slices.Contains(values, "high") {
		defaultValue = "high"
	}
	options := make([]grokReasoningEffortOption, 0, len(values))
	for _, value := range values {
		label := value
		if value != "" {
			label = strings.ToUpper(value[:1]) + value[1:]
		}
		// Format the xhigh option with its established client label while retaining
		// the upstream effort value and configured order used to select it.
		if value == "xhigh" {
			label = "xHigh"
		}
		options = append(options, grokReasoningEffortOption{Value: value, Label: label, Default: value == defaultValue})
	}
	return defaultValue, options
}
