package routing

import (
	"fmt"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// model_unsupported_error.go formats group-model rejection errors with optional
// reasoning-effort guidance and bounded alternative-model lists.
// Group-model rejection messages distinguish a missing or unsupported reasoning
// effort from an absent model when providers expose effort-scoped mappings,
// while retaining the group-rejection prefix matched by Ops classification.
//
// Public text trims the requested name, orders supported effort labels
// canonically while excluding the request's own effort, and bounds displayed
// model lists while reporting how many suggestions were omitted, so large
// provider catalogues cannot produce an unbounded error message.

// groupModelUnsupportedAvailableModelsLimit bounds concrete suggestions in
// public error text, with an extra suffix recording the omitted count.
const groupModelUnsupportedAvailableModelsLimit = 20

// GroupModelUnsupportedError contains a rejected request identity, optional
// effort mismatch details, and its group-scoped suggestion lists.
type GroupModelUnsupportedError struct {
	Platform                  string   // provider platform diagnostic scope
	RequestedModel            string   // client model reported rejected
	RequestedEffort           string   // normalized client reasoning effort, or empty
	SupportedEfforts          []string // canonical efforts supporting requested model
	AvailableModels           []string // concrete group model suggestions
	AvailableModelsWithEffort []string // fallback suggestions requiring reasoning effort
}

// Error formats the requested model, optional reasoning-effort mismatch, and
// bounded suggestions for public rejection text. A nil receiver returns an
// empty string, and formatting leaves the supplied slices unchanged.
func (e *GroupModelUnsupportedError) Error() string {
	if e == nil {
		return ""
	}
	requestedEffort := protocol.NormalizeReasoningEffort(e.RequestedEffort)
	return buildGroupModelUnsupportedMessage(
		e.RequestedModel,
		requestedEffort,
		normalizeSupportedEffortsForError(e.SupportedEfforts, requestedEffort),
		truncateModelListForError(e.AvailableModels),
		truncateModelListForError(e.AvailableModelsWithEffort),
	)
}

// buildGroupModelUnsupportedMessage returns rejection text after trimming
// requestedModel's outer whitespace. Supported efforts add effort-specific
// guidance while keeping the leading group-rejection prefix; available models
// take precedence over effort-only fallback suggestions.
func buildGroupModelUnsupportedMessage(requestedModel, requestedEffort string, supportedEfforts, availableModels, availableModelsWithEffort []string) string {
	requestedModel = strings.TrimSpace(requestedModel)
	requestedEffort = protocol.NormalizeReasoningEffort(requestedEffort)

	message := fmt.Sprintf("The current group does not support the requested model %q", requestedModel)
	if len(supportedEfforts) > 0 {
		if requestedEffort == "" {
			message = fmt.Sprintf("%s without a supported reasoning effort. Supported reasoning efforts: %s", message, strings.Join(supportedEfforts, ", "))
		} else {
			message = fmt.Sprintf("%s with reasoning effort %q. Supported reasoning efforts: %s", message, requestedEffort, strings.Join(supportedEfforts, ", "))
		}
	}
	if len(availableModels) > 0 {
		return fmt.Sprintf("%s. Available models: %s", message, strings.Join(availableModels, ", "))
	}
	if len(availableModelsWithEffort) > 0 {
		return fmt.Sprintf("%s. Available models (require reasoning effort): %s", message, strings.Join(availableModelsWithEffort, ", "))
	}
	return message
}

// normalizeSupportedEffortsForError deduplicates and orders effort labels using
// the canonical protocol order without mutating the input slice. Unrecognized,
// blank, or equal-to-excludeEffort entries are omitted, and empty results
// return nil.
func normalizeSupportedEffortsForError(efforts []string, excludeEffort string) []string {
	if len(efforts) == 0 {
		return nil
	}
	excludeEffort = protocol.NormalizeReasoningEffort(excludeEffort)
	seen := make(map[string]struct{}, len(efforts))
	for _, raw := range efforts {
		normalized := protocol.NormalizeReasoningEffort(raw)
		if normalized == "" || normalized == excludeEffort {
			continue
		}
		seen[normalized] = struct{}{}
	}
	if len(seen) == 0 {
		return nil
	}
	ordered := make([]string, 0, len(seen))
	for _, effort := range protocol.AllReasoningEfforts() {
		if _, ok := seen[effort]; ok {
			ordered = append(ordered, effort)
		}
	}
	return ordered
}

// truncateModelListForError copies suggestions and limits the returned list to
// twenty names plus an omitted-count suffix. Short nonempty inputs receive
// separate storage, and every empty input returns nil.
func truncateModelListForError(models []string) []string {
	if len(models) == 0 {
		return nil
	}
	if len(models) <= groupModelUnsupportedAvailableModelsLimit {
		return append([]string(nil), models...)
	}
	// Bound public error size while retaining the omitted-count summary.
	out := append([]string(nil), models[:groupModelUnsupportedAvailableModelsLimit]...)
	out = append(out, fmt.Sprintf("and %d more", len(models)-groupModelUnsupportedAvailableModelsLimit))
	return out
}
