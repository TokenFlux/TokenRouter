package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// models_gemini.go renders list and resource requests from the shared Key
// projection. The URL prefix identifies one binding for a resource read.

// GeminiV1BetaListModels returns admitted Gemini resources in configured order.
// @project-doc docs/domains/api_key_routing.md#model_list_projection
func (h *ModelsHandler) GeminiV1BetaListModels(c *gin.Context) {
	h.serveGeminiModels(c, false)
}

// GeminiV1BetaGetModel looks up only the requested name and its one-hop target.
func (h *ModelsHandler) GeminiV1BetaGetModel(c *gin.Context) {
	h.serveGeminiModels(c, true)
}

// serveGeminiModels uses identical resource metadata for list and detail.
func (h *ModelsHandler) serveGeminiModels(c *gin.Context, single bool) {
	done, accepted := h.BeginRequest(c, "google")
	if !accepted {
		return
	}
	defer done()
	c.Header("Cache-Control", "private, no-store")
	key, ok := h.backend.Access(c)
	if !ok || key == nil {
		WriteGoogleError(c, http.StatusUnauthorized, "Invalid API key")
		return
	}
	platform, _ := h.backend.ForcedPlatform(c)
	query := modelQuery{platform: strings.TrimSpace(platform), protocol: protocol.ProtocolGeminiGenerateContent}
	if single {
		query.resource = strings.TrimPrefix(strings.TrimSpace(c.Param("model")), "/")
		segment := query.resource
		if key.IsComposite {
			if _, rest, found := strings.Cut(segment, "/"); found {
				segment = rest
			}
		}
		if segment == "" || strings.ContainsAny(segment, "*?") || !h.backend.SafeModelSegment(segment) {
			WriteGoogleError(c, http.StatusBadRequest, "Invalid model in URL")
			return
		}
	}
	if !key.IsComposite && !key.Group.AllowsClientProtocol(query.protocol) {
		WriteGoogleError(c, http.StatusForbidden, "This group does not allow Gemini GenerateContent requests")
		return
	}
	list, err := h.resolveModelList(c, key, query)
	if err != nil {
		WriteGoogleError(c, http.StatusServiceUnavailable, err.Error())
		return
	}
	models := make([]GeminiModel, 0, len(list.items))
	for _, item := range list.items {
		model := h.catalog.GeminiModel(item.target.ID, query.platform == capability.PlatformAntigravity)
		model.Name = "models/" + item.id
		if item.id != item.target.ID {
			model.DisplayName = item.id
		}
		if single {
			c.JSON(http.StatusOK, model)
			return
		}
		models = append(models, model)
	}
	if single {
		WriteGoogleError(c, http.StatusNotFound, "Model is not available in this group")
		return
	}
	c.JSON(http.StatusOK, GeminiModelsList{Models: models})
}
