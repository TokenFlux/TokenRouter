package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeldisplay"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/modelmap"
)

// group_selection_error.go presents group selection business errors and
// filters model suggestions through the effective group policy and display list.
// Group selection can fail because of a client restriction or a model
// restriction. These failures become local feature-gate observations and
// permission errors, with the effective group's routing allowlist and custom
// display list limiting the model alternatives shown to the client.
//
// The presenter recognizes the client-only restriction before looking for a
// typed unsupported-model error. For the latter, FormatGroupModelUnsupportedError
// preserves the requested model and any effort-support guidance while filtering
// AvailableModels through non-upstream group routing allowlists and then any
// enabled custom display list. Callers across OpenAI, Anthropic, and native
// Gemini endpoints share this helper so denials cannot leak unwhitelisted or
// hidden targets.

// WriteGroupSelectionBusinessError presents Claude-Code-only and unsupported
// group model errors as business denials. It returns true after invoking
// writeError and false for other errors. A routing allowlist and custom model
// list filter displayed alternatives using the effective key; the catalogue
// argument is currently unused.
func WriteGroupSelectionBusinessError(c *gin.Context, err error, streamStarted bool, readAccess func(*gin.Context) (*apikey.APIKey, bool), catalogue modeldisplay.Catalog, writeError func(int, string, string, bool)) bool {
	if errors.Is(err, modelmap.ErrConflict) {
		writeError(http.StatusServiceUnavailable, "model_mapping_conflict", modelmap.ErrConflict.Error(), streamStarted)
		return true
	}
	if errors.Is(err, routing.ErrClaudeCodeOnly) {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalFeatureGate)
		writeError(http.StatusForbidden, "permission_error", routing.ErrClaudeCodeOnly.Error(), streamStarted)
		return true
	}

	if modelErr, ok := errors.AsType[*routing.GroupModelUnsupportedError](err); ok {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalFeatureGate)
		writeError(http.StatusForbidden, "permission_error", FormatGroupModelUnsupportedError(c, modelErr, readAccess), streamStarted)
		return true
	}
	return false
}

// FormatGroupModelUnsupportedError formats modelErr after applying the
// effective group's non-upstream routing allowlist and custom display list.
// Nil errors return empty; requests without a readable key or group retain the
// unedited rejection text while always preserving effort guidance fields.
func FormatGroupModelUnsupportedError(c *gin.Context, modelErr *routing.GroupModelUnsupportedError, readAccess func(*gin.Context) (*apikey.APIKey, bool)) string {
	if modelErr == nil {
		return ""
	}
	availableModels := modelErr.AvailableModels
	availableModelsWithEffort := modelErr.AvailableModelsWithEffort
	if readAccess != nil {
		if apiKey, ok := readAccess(c); ok && apiKey != nil && apiKey.Group != nil {
			availableModels = filterModelsByRoutingAllowlist(availableModels, apiKey.Group)
			availableModelsWithEffort = filterModelsByRoutingAllowlist(availableModelsWithEffort, apiKey.Group)
			if apiKey.Group.CustomModelsListEnabled() {
				availableModels = routing.FilterModelsListCandidates(availableModels, apiKey.Group.ModelsListConfig.Models)
				availableModelsWithEffort = routing.FilterModelsListCandidates(availableModelsWithEffort, apiKey.Group.ModelsListConfig.Models)
			}
		}
	}
	return (&routing.GroupModelUnsupportedError{
		Platform:                  modelErr.Platform,
		RequestedModel:            modelErr.RequestedModel,
		RequestedEffort:           modelErr.RequestedEffort,
		SupportedEfforts:          modelErr.SupportedEfforts,
		AvailableModels:           availableModels,
		AvailableModelsWithEffort: availableModelsWithEffort,
	}).Error()
}

// filterModelsByRoutingAllowlist drops model suggestions rejected by an enabled
// non-upstream group allowlist. Upstream-stage allowlists stay with selection
// because outbound provider targets are unavailable at HTTP presentation time.
func filterModelsByRoutingAllowlist(models []string, group *routing.Group) []string {
	if len(models) == 0 || group == nil {
		return models
	}
	view := routing.BuildGroupPolicyView(group)
	if view == nil || !view.RestrictModels || view.RestrictionSource() == routing.BillingModelSourceUpstream {
		return models
	}
	stage := view.RestrictionSource()
	filtered := make([]string, 0, len(models))
	for _, model := range models {
		resolved := strings.TrimSpace(view.ResolveModel(model))
		if resolved == "" {
			resolved = model
		}
		if view.IsModelRestricted(routing.ModelForRestriction(stage, model, resolved)) {
			continue
		}
		filtered = append(filtered, model)
	}
	return filtered
}
