package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeldisplay"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	gemini "github.com/TokenFlux/TokenRouter/internal/upstream/gemini"
)

// models_gemini.go renders list and resource requests from the shared Key
// projection. The URL prefix identifies one binding for a resource read.

// GeminiV1BetaListModels returns admitted Gemini resources in configured order.
// @project-doc docs/domains/api_key_routing.md#model_list_projection
func (h *Handler) GeminiV1BetaListModels(c *gin.Context) {
	h.serveGeminiModels(c, false)
}

// GeminiV1BetaGetModel looks up only the requested name and its one-hop target.
func (h *Handler) GeminiV1BetaGetModel(c *gin.Context) {
	h.serveGeminiModels(c, true)
}

// serveGeminiModels uses identical resource metadata for list and detail.
func (h *Handler) serveGeminiModels(c *gin.Context, single bool) {
	done, accepted := h.BeginRequest(c, "google")
	if !accepted {
		return
	}
	defer done()
	c.Header("Cache-Control", "private, no-store")
	key, ok := h.backend.Access(c)
	if !ok || key == nil {
		gatewayhttp.WriteGoogleError(c, http.StatusUnauthorized, "Invalid API key")
		return
	}
	platform, _ := h.backend.ReadPlatform(c)
	query := modelQuery{platform: strings.TrimSpace(platform), protocol: protocol.ProtocolGeminiGenerateContent}
	if single {
		target := strings.TrimPrefix(strings.TrimSpace(c.Param("model")), "/")
		resource := &modelResource{public: target, source: target, target: target}
		if trace, redirected := modeltrace.FromContext(c.Request.Context()); redirected {
			resource.source, resource.public = trace.SourceModel, trace.ClientModel
		} else if public, source, composite := gatewayhttp.GetCompositeModelFromContext(c); composite {
			resource.public, resource.source = public, source
		}
		query.resource = resource
		if !h.validGeminiResource(resource.source) {
			gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, "Invalid model in URL")
			return
		}
	}
	if !key.IsComposite && !key.Group.AllowsClientProtocol(query.protocol) {
		gatewayhttp.WriteGoogleError(c, http.StatusForbidden, "This group does not allow Gemini GenerateContent requests")
		return
	}
	list, err := h.resolveModelList(c, key, query)
	if err != nil {
		gatewayhttp.WriteGoogleError(c, http.StatusServiceUnavailable, err.Error())
		return
	}
	models := make([]modeldisplay.GeminiModel, 0, len(list.items))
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
		gatewayhttp.WriteGoogleError(c, http.StatusNotFound, "Model is not available in this group")
		return
	}
	c.JSON(http.StatusOK, modeldisplay.GeminiModelsList{Models: models})
}

// validGeminiResource restricts public URL segments only. JSON model names
// and internal mapping targets do not need to be valid path segments.
func (h *Handler) validGeminiResource(name string) bool {
	return name != "" && !strings.ContainsAny(name, "*?") && gemini.IsSafeGeminiModelPathSegment(name)
}
