package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/clientmeta"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/routing/modelmap"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// models_list.go resolves visible Key identities once per group and projects
// optional model metadata before the group and route identities are lost.
// A successful empty catalog is authoritative for Codex, so automatic probes
// must omit the extension entirely when no eligible models can be published.

const (
	standardCatalog catalogMode = iota
	automaticCodexCatalog
	explicitCodexCatalog

	// Codex limits implicit gateway discovery to one MiB of response bytes.
	codexDiscoveryLimit = 1 << 20
)

// catalogMode selects the response format independently of Key authorization.
type catalogMode uint8

// modelQuery selects optional protocol and single-resource filters. Single
// resource reads use the same projection over a bounded set of candidates.
type modelQuery struct {
	platform string              // forced platform, empty for a mixed catalogue
	protocol protocol.ProtocolID // optional required entry
	resource *modelResource      // admitted single-resource lookup, nil for enumeration
	mode     catalogMode         // optional Codex extension
}

// modelResource retains the three names established by Key authorization.
// Keeping them separate prevents a second redirect or prefix selection.
type modelResource struct {
	public string // client identity, including the composite prefix
	source string // unprefixed public name
	target string // one-hop Key target
}

// modelBinding is one group authorized for this list, with its public prefix.
type modelBinding struct {
	group  *routing.Group
	prefix string // empty or the configured prefix followed by a slash
}

// listedModel keeps the public identity separate from its original, unmodified
// target. A redirect never reads the result of another redirect.
type listedModel struct {
	id         string                    // public client model
	target     *routing.RequestableModel // single-hop target in the same group
	attributes modelcatalog.Attributes   // presentation attributes of that target
}

// modelList keeps standard visibility independent of Codex group preferences.
type modelList struct {
	mode        catalogMode   // negotiated representation
	items       []listedModel // ordered public identities
	codex       []codexModel  // eligible coding models
	enabled     bool          // at least one authorized group participates
	promptBytes int           // lower bound used to avoid encoding oversized automatic catalogs
}

// codexCatalogMode uses authenticated request headers only as a format hint.
// @project-doc docs/interfaces/http_api.md#codex_model_discovery
func codexCatalogMode(c *gin.Context) catalogMode {
	if c.Query("format") == "codex" {
		return explicitCodexCatalog
	}
	version := openai.NormalizeCodexClientVersion(c.Query("client_version"))
	if clientmeta.MatchesCodexCatalogClient(c.Request.UserAgent(), c.GetHeader("Originator"), version) {
		return automaticCodexCatalog
	}
	return standardCatalog
}

// bindings authorizes groups before prefetch or provider reads. Single
// resource lookup must never enumerate unrelated composite groups.
func (h *Handler) bindings(c *gin.Context, key *apikey.APIKey, q modelQuery) []modelBinding {
	if key == nil {
		return []modelBinding{{}}
	}
	if q.resource != nil || !key.IsComposite {
		return []modelBinding{{group: key.Group}}
	}
	subscription, ready := h.CompositePreferredSubscription(c, key)
	if !ready {
		return nil
	}
	var bindings []modelBinding
	for _, binding := range key.CompositeGroups {
		prefix := binding.Prefix + "/"
		if CompositeGroupAvailableToUser(key, subscription, binding.Group) {
			bindings = append(bindings, modelBinding{group: binding.Group, prefix: prefix})
		}
	}
	return bindings
}

// resolveModelList resolves each participating group once. Catalog-specific
// filtering never removes ordinary entries from a dual-format response.
func (h *Handler) resolveModelList(c *gin.Context, key *apikey.APIKey, q modelQuery) (*modelList, error) {
	list := &modelList{mode: q.mode, codex: []codexModel{}}
	if h.backend.Catalogue == nil {
		if q.mode != standardCatalog {
			return nil, errors.New("model catalog is unavailable")
		}
		return list, nil
	}
	bindings := h.bindings(c, key, q)
	bindings = slices.DeleteFunc(bindings, func(binding modelBinding) bool {
		group := binding.group
		if q.protocol != "" && !group.AllowsClientProtocol(q.protocol) {
			return true
		}
		return q.mode == explicitCodexCatalog && (group == nil || !group.RoutingPolicy.FeaturesConfig.CodexModelCatalogEnabled())
	})
	ctx := c.Request.Context()
	if h.attributes != nil && routing.ModelAttributesFromContext(ctx) == nil {
		ctx = routing.WithModelAttributes(ctx, h.attributes)
	}
	session := routing.ModelAttributesFromContext(ctx)
	if key != nil && key.IsComposite && q.resource == nil {
		ids := make([]int64, 0, len(bindings))
		for _, binding := range bindings {
			ids = append(ids, binding.group.ID)
		}
		session.PrimeGroups(ctx, ids)
	}
	seen := make(map[string]bool)
	for _, binding := range bindings {
		group := binding.group
		enabled := q.mode != standardCatalog && group != nil && group.RoutingPolicy.FeaturesConfig.CodexModelCatalogEnabled()
		list.enabled = list.enabled || enabled
		entries, err := h.groupModels(ctx, key, binding, q)
		if err != nil {
			return nil, err
		}
		for _, item := range entries {
			if seen[item.id] {
				continue
			}
			seen[item.id] = true
			if q.mode != explicitCodexCatalog {
				list.items = append(list.items, item)
			}
			if !enabled || list.oversized() || !group.AllowsClientProtocol(protocol.ProtocolOpenAIResponses) {
				continue
			}
			entry, eligible, err := codexModelForRequest(ctx, group, item.id, *item.target)
			if err != nil {
				return nil, err
			}
			if eligible {
				entry.Priority = len(list.codex)
				list.promptBytes += len(entry.ModelMessages.Instructions)
				list.codex = append(list.codex, entry)
			}
		}
	}
	return list, nil
}

// groupModels builds the immutable target index before applying any Key
// redirects. Only concrete names from the group or exact aliases are public.
func (h *Handler) groupModels(ctx context.Context, key *apikey.APIKey, binding modelBinding, q modelQuery) ([]listedModel, error) {
	group := binding.group
	var groupID *int64
	if group != nil {
		groupID = &group.ID
	}
	var result routing.RequestableModelsResult
	if q.resource == nil {
		result = h.backend.Catalogue.ResolveRequestableModels(ctx, groupID, q.platform)
	} else {
		selected := []string{q.resource.source}
		if q.resource.target != q.resource.source {
			selected = append(selected, q.resource.target)
		}
		result = h.backend.Catalogue.ResolveSelectedModels(ctx, groupID, q.platform, selected)
	}
	if result.Err != nil {
		return nil, result.Err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	ids := routing.RequestableModelIDs(result.Models)
	if group.CustomModelsListEnabled() {
		ids = routing.FilterModelsListCandidates(ids, group.ModelsListConfig.Models)
	}
	targets := make(map[string]*routing.RequestableModel, len(ids))
	for _, id := range ids {
		targets[id] = nil
	}
	for i := range result.Models {
		target := &result.Models[i]
		if _, visible := targets[target.ID]; visible {
			targets[target.ID] = target
		}
	}
	ids, aliases := key.ProjectModelNames(ids)
	if resource := q.resource; resource != nil {
		// Wildcards select concrete sources but never generate new names.
		target := targets[resource.target]
		if target == nil || !slices.ContainsFunc(ids, func(id string) bool { return modelmap.Normalize(id) == modelmap.Normalize(resource.source) }) || !slices.Contains(target.Protocols, q.protocol) {
			return nil, nil
		}
		return []listedModel{{id: resource.public, target: target}}, nil
	}
	var items []listedModel
	for _, name := range ids {
		public := binding.prefix + name
		if strings.Contains(name, "*") || q.protocol == protocol.ProtocolGeminiGenerateContent && !h.validGeminiResource(name) {
			continue
		}
		resolved := aliases.Lookup(name)
		if resolved.Conflict {
			continue
		}
		target := targets[resolved.Target]
		if target == nil || q.protocol != "" && !slices.Contains(target.Protocols, q.protocol) {
			continue
		}
		items = append(items, listedModel{id: public, target: target})
	}
	if binding.prefix == "" && q.mode != explicitCodexCatalog && q.platform != capability.PlatformAntigravity && q.protocol == "" {
		if err := h.attachModelAttributes(ctx, groupID, items); err != nil && q.mode == automaticCodexCatalog {
			return nil, err
		}
	}
	return items, nil
}

// attachModelAttributes computes the standard presentation once per target.
// Aliases read that immutable result, regardless of their display order.
func (h *Handler) attachModelAttributes(ctx context.Context, groupID *int64, items []listedModel) error {
	if h.attributes == nil || groupID == nil {
		if source, ok := h.catalog.(interface {
			ModelAttributes(string) modelcatalog.Attributes
		}); ok {
			for i, item := range items {
				items[i].attributes = source.ModelAttributes(item.target.ID)
			}
		}
		return nil
	}
	models := make([]routing.RequestableModel, 0, len(items))
	seen := make(map[string]bool)
	for _, item := range items {
		if !seen[item.target.ID] {
			models = append(models, *item.target)
			seen[item.target.ID] = true
		}
	}
	attributes, err := routing.ModelAttributesFromContext(ctx).DisplayModels(ctx, *groupID, models)
	if err != nil {
		return errors.New("model attribute configuration is unavailable")
	}
	for i, item := range items {
		items[i].attributes = attributes[item.target.ID].Attributes
	}
	return nil
}

// oversized short-circuits repeated templates without truncating either list.
func (l *modelList) oversized() bool {
	return l.mode == automaticCodexCatalog && l.promptBytes > codexDiscoveryLimit
}

// write measures the final encoded envelope including standard metadata and
// JSON escaping. An oversized probe keeps the ordinary OpenAI response.
func (l *modelList) write(c *gin.Context, items []gin.H) {
	body := gin.H{"object": "list", "data": items}
	if len(l.codex) > 0 && !l.oversized() {
		body["models"] = l.codex
		if encoded, err := json.Marshal(body); err == nil && len(encoded) <= codexDiscoveryLimit {
			c.Data(http.StatusOK, "application/json; charset=utf-8", encoded)
			return
		}
		delete(body, "models")
	}
	c.JSON(http.StatusOK, body)
}
