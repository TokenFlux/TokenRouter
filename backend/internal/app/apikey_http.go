package app

import (
	"context"
	"log/slog"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/pkg/locale"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/httpapi/dto"
)

// apikey_http.go constructs API key HTTP handlers and enriches their group
// responses with capacity and model data.
// Available key groups include capacity and localized display data assembled
// from routing services. Model lists are resolved when requested by the HTTP
// caller, and attribute lookup errors are logged while the remaining group
// response stays available.

// provideKeyHTTP constructs key handlers with group presentation and capacity
// readers. The presentation callbacks resolve models when requested, batch-load
// model attributes across available groups, and fall back to per-group lookup
// when a batch attribute read fails.
func provideKeyHTTP(keys *apikey.APIKeyService, capacity *routing.CapacityService, catalogue *routing.RequestableCatalogue, attributes *routing.ModelAttributeService) *keyhttp.APIKeyHandler[dto.Group] {
	handler := keyhttp.NewAPIKeyHandler(keys, func(group *routing.Group, summary *accessview.GroupCapacitySummary) *dto.Group {
		result := dto.GroupFromRouting(apikey.RoutingGroup(group))
		if result != nil && summary != nil {
			result.Capacity = dto.GroupCapacityFromSummary(summary)
		}
		return result
	})
	handler.SetGroupCapacityService(capacity)
	presentBase := func(ctx context.Context, group *routing.Group, summary *accessview.GroupCapacitySummary) *dto.Group {
		result := dto.GroupFromRouting(apikey.RoutingGroup(group), locale.FromContext(ctx))
		if summary != nil {
			result.Capacity = dto.GroupCapacityFromSummary(summary)
		}
		return result
	}
	handler.SetGroupPresentation(func(ctx context.Context, group *routing.Group, summary *accessview.GroupCapacitySummary, includeModels bool) *dto.Group {
		result := presentBase(ctx, group, summary)
		if !includeModels {
			return result
		}
		if attributes != nil && routing.ModelAttributesFromContext(ctx) == nil {
			ctx = routing.WithModelAttributes(ctx, attributes)
		}
		resolved := catalogue.ResolveRequestableModels(ctx, &group.ID, "")
		if resolved.Err != nil {
			return result
		}
		applyResolvedGroupModels(result, resolved.Models)
		if attributes != nil {
			var err error
			result.ModelAttributes, err = attributes.ResolveModels(ctx, group.ID, resolved.Models)
			if err != nil {
				// Attribute enrichment can fail after the model list is resolved. Keep
				// the group and models available and log the failed optional lookup.
				slog.Warn("failed to read group model attributes", "group_id", group.ID, "error", err)
			}
		}
		return result
	})
	handler.SetGroupsPresentation(func(ctx context.Context, groups []routing.Group, capacityMap map[int64]accessview.GroupCapacitySummary, includeModels bool) []dto.Group {
		out := make([]dto.Group, 0, len(groups))
		for i := range groups {
			var summary *accessview.GroupCapacitySummary
			if value, ok := capacityMap[groups[i].ID]; ok {
				summary = &value
			}
			out = append(out, *presentBase(ctx, &groups[i], summary))
		}
		if !includeModels || len(groups) == 0 {
			return out
		}
		if attributes != nil {
			session := routing.ModelAttributesFromContext(ctx)
			if session == nil {
				session = attributes.NewSession()
				ctx = session.WithContext(ctx)
			}
			groupIDs := make([]int64, 0, len(groups))
			for i := range groups {
				groupIDs = append(groupIDs, groups[i].ID)
			}
			session.PrimeGroups(ctx, groupIDs)
		}

		type resolvedGroupModels struct {
			index   int                        // position in out preserving groups slice order
			groupID int64                      // owning routing group identifier
			models  []routing.RequestableModel // resolved requestable models in resolver order
		}
		nonEmpty := make([]resolvedGroupModels, 0, len(groups))
		batchInput := make(map[int64][]routing.RequestableModel, len(groups))
		for i := range groups {
			resolved := catalogue.ResolveRequestableModels(ctx, &groups[i].ID, "")
			if resolved.Err != nil {
				continue
			}
			applyResolvedGroupModels(&out[i], resolved.Models)
			if len(resolved.Models) == 0 {
				if attributes != nil {
					out[i].ModelAttributes = map[string]routing.EffectiveModelAttributes{}
				}
				continue
			}
			nonEmpty = append(nonEmpty, resolvedGroupModels{
				index:   i,
				groupID: groups[i].ID,
				models:  resolved.Models,
			})
			batchInput[groups[i].ID] = resolved.Models
		}
		if attributes == nil || len(nonEmpty) == 0 {
			return out
		}

		batchAttrs, err := attributes.ResolveGroups(ctx, batchInput)
		if err == nil {
			for _, item := range nonEmpty {
				out[item.index].ModelAttributes = batchAttrs[item.groupID]
			}
			return out
		}

		// Fall back to per-group attribute reads when batch loading fails so a
		// single corrupt group profile only degrades that group's enrichment.
		for _, item := range nonEmpty {
			groupAttrs, groupErr := attributes.ResolveModels(ctx, item.groupID, item.models)
			if groupErr != nil {
				slog.Warn("failed to read group model attributes", "group_id", item.groupID, "error", groupErr)
				continue
			}
			out[item.index].ModelAttributes = groupAttrs
		}
		return out
	})
	return handler
}

// applyResolvedGroupModels copies resolved model IDs and protocol capabilities
// onto result while preserving resolver output order.
func applyResolvedGroupModels(result *dto.Group, models []routing.RequestableModel) {
	result.Models = make([]string, 0, len(models))
	result.ModelProtocols = make(map[string][]protocol.ProtocolID, len(models))
	for _, model := range models {
		result.Models = append(result.Models, model.ID)
		result.ModelProtocols[model.ID] = model.Protocols
	}
}

// provideKeyAdminHTTP binds API key administration and group response conversion.
func provideKeyAdminHTTP(keys *apikey.Admin) *keyhttp.AdminAPIKeyHandler[dto.Group] {
	return keyhttp.NewAdminAPIKeyHandler(keys, func(group *routing.Group) *dto.Group {
		return dto.GroupFromRouting(apikey.RoutingGroup(group))
	})
}
