package provider

import (
	"slices"

	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/bedrock"
)

// default_models.go supplies finite platform model candidates for provider
// mappings and catalogues. Bedrock
// contributes aliases and targets in sorted distinct order, and Qoder reads
// the current account observation rather than a site-wide default table.

// DefaultProviderModels returns platform candidates for a record. Nil records, unsupported platforms, and unavailable Qoder
// observations return nil; Bedrock results are sorted and deduplicated across mapping
// aliases and targets.
func DefaultProviderModels(value *provider.Record) []string {
	if value == nil {
		return nil
	}
	if value.IsBedrock() {
		var ids []string
		for alias, target := range bedrock.DefaultBedrockModelMapping {
			ids = append(ids, alias, target)
		}
		slices.Sort(ids)
		return slices.Compact(ids)
	}
	if value.Platform == capability.PlatformQoder {
		return value.QoderRequestModelIDs()
	}
	return nil
}
