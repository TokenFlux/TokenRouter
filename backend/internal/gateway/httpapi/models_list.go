package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/clientmeta"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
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

// modelList keeps standard visibility independent of Codex group preferences.
type modelList struct {
	mode        catalogMode     // negotiated representation
	ids         []string        // ordered standard identities
	seen        map[string]bool // deduplicate prefixed identities
	codex       []codexModel    // eligible coding models
	enabled     bool            // at least one authorized group participates
	promptBytes int             // lower bound used to avoid encoding oversized automatic catalogs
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

// resolveModelList shares one attributes snapshot across all eligible bindings.
// Explicit discovery skips disabled groups before reading their providers.
func (h *ModelsHandler) resolveModelList(c *gin.Context, key *apikey.APIKey, platform string, mode catalogMode) (*modelList, error) {
	list := &modelList{mode: mode, seen: make(map[string]bool), codex: make([]codexModel, 0)}
	if !h.backend.Available() {
		if mode != standardCatalog {
			return nil, errors.New("model catalog is unavailable")
		}
		return list, nil
	}
	ctx := c.Request.Context()
	if h.attributes != nil && routing.ModelAttributesFromContext(ctx) == nil {
		ctx = routing.WithModelAttributes(ctx, h.attributes)
		c.Request = c.Request.WithContext(ctx)
	}
	if key == nil || !key.IsComposite {
		var group *routing.Group
		if key != nil {
			group = key.Group
		}
		return list, h.appendModelGroup(c, ctx, list, key, group, "", platform)
	}
	subscription, ready := h.CompositePreferredSubscription(c, key)
	if !ready {
		return list, nil
	}
	include := func(group *routing.Group) bool {
		return mode != explicitCodexCatalog || group.RoutingPolicy.FeaturesConfig.CodexModelCatalogEnabled()
	}
	ctx = h.primeCompositeGroupAttributes(ctx, key, subscription, include)
	for _, binding := range key.CompositeGroups {
		if !CompositeGroupAvailableToUser(key, subscription, binding.Group) {
			continue
		}
		if err := h.appendModelGroup(c, ctx, list, key, binding.Group, binding.Prefix+"/", platform); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// appendModelGroup applies custom selection before Key redirects. A concrete
// source caught by a wildcard inherits exactly one target's metadata. Aliases
// are never themselves eligible targets unless independently requestable.
func (h *ModelsHandler) appendModelGroup(c *gin.Context, ctx context.Context, list *modelList, key *apikey.APIKey, group *routing.Group, prefix, platform string) error {
	var groupID *int64
	if group != nil {
		groupID = &group.ID
	}
	enabled := list.mode != standardCatalog && group != nil && group.RoutingPolicy.FeaturesConfig.CodexModelCatalogEnabled()
	if !enabled && list.mode == explicitCodexCatalog {
		return nil
	}
	list.enabled = list.enabled || enabled
	result := h.backend.Resolve(ctx, groupID, platform)
	if result.Err != nil {
		return result.Err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if prefix == "" && list.mode != explicitCodexCatalog && platform != capability.PlatformAntigravity {
		if err := h.captureModelAttributes(c, groupID, result.Models, prefix); err != nil && enabled {
			return errors.New("model attribute configuration is unavailable")
		}
	}
	ids := routing.RequestableModelIDs(result.Models)
	if customListEnabled(group) {
		ids = FilterModelsByCustomList(ids, nil, group.ModelsListConfig.Models)
	}
	var targets map[string]*routing.RequestableModel
	if enabled && group.AllowsClientProtocol(protocol.ProtocolOpenAIResponses) && group.AllowsClaudeCodeClient("") {
		// Keep the allowed target set separate from public aliases. A redirect
		// into a hidden model must not reintroduce it through another name.
		targets = make(map[string]*routing.RequestableModel, len(ids))
		for _, id := range ids {
			targets[id] = nil
		}
		for i := range result.Models {
			model := &result.Models[i]
			if _, visible := targets[model.ID]; visible {
				targets[model.ID] = model
			}
		}
	}
	if key != nil {
		ids = apikey.AppendAPIKeyModelAliases(ids, key.ModelMapping)
	}
	for _, id := range ids {
		public := prefix + id
		if list.seen[public] {
			continue
		}
		list.seen[public] = true
		list.ids = append(list.ids, public)
		if len(targets) == 0 || strings.ContainsAny(id, "*?") || list.oversized() {
			continue
		}
		target, _ := key.ResolveModelMapping(id)
		model := targets[target]
		if model == nil {
			continue
		}
		entry, eligible, err := codexModelForRequest(ctx, group, public, *model)
		if err != nil {
			return err
		}
		if eligible {
			entry.Priority = len(list.codex)
			list.promptBytes += len(entry.ModelMessages.Instructions)
			list.codex = append(list.codex, entry)
		}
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
