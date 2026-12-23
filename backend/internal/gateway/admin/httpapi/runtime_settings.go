package httpapi

import (
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// runtime_settings.go exposes admin reads and replacements for request
// correction settings. Gateway correction switches are runtime settings stored
// through one shared service. Admin updates validate their supplied shape, save
// the complete configuration and read it back for response DTOs; empty pattern
// lists are presented as JSON arrays.

// RuntimeSettingsHandler reads and replaces gateway policy settings through the
// shared service.
type RuntimeSettingsHandler struct {
	settingService *gateway.RuntimeSettings // shared gateway settings service
}

// RegisterGatewaySettingsRoutes binds rectifier reads and updates below
// adminSettings. Assembly installs authentication and auditing on that parent
// group before registration; these routes reuse the supplied settings endpoint
// implementation.
func RegisterGatewaySettingsRoutes(adminSettings *gin.RouterGroup, endpoint *RuntimeSettingsHandler) {
	adminapi.Register(adminSettings, ManagementOperations["settings.rectifier.list"], endpoint.GetRectifierSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.rectifier.update"], endpoint.UpdateRectifierSettings)
}

// NewRuntimeSettingsHandler binds the shared service used for gateway settings.
func NewRuntimeSettingsHandler(settings *gateway.RuntimeSettings) *RuntimeSettingsHandler {
	return &RuntimeSettingsHandler{settingService: settings}
}

// GetRectifierSettings returns stored or service-default request-correction
// settings in the HTTP success envelope. Missing pattern slices become JSON
// arrays, and service failures use shared error presentation with the request
// context.
func (h *RuntimeSettingsHandler) GetRectifierSettings(c *gin.Context) {
	settings, err := h.settingService.GetRectifierSettings(c.Request.Context())
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}

	// Keep the service-owned settings immutable when normalizing empty lists.
	response := *settings
	if response.APIKeySignaturePatterns == nil {
		response.APIKeySignaturePatterns = []string{}
	}
	httpx.Success(c, response)
}

// UpdateRectifierSettings replaces the correction switches and cleaned
// signature patterns. It bounds supplied entry count before trimming, drops
// blank patterns and limits each retained string by bytes. Saving precedes a
// readback response; a readback failure can follow successful persistence.
func (h *RuntimeSettingsHandler) UpdateRectifierSettings(c *gin.Context) {
	var req gateway.RectifierSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	// Bound supplied list work before cleaning; retained patterns are measured
	// in bytes after trimming so their stored text stays within the HTTP budget.
	const maxPatterns = 50
	const maxPatternLen = 500
	if len(req.APIKeySignaturePatterns) > maxPatterns {
		httpx.BadRequest(c, "Too many signature patterns (max 50)")
		return
	}
	var cleanedPatterns []string
	for _, p := range req.APIKeySignaturePatterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if len(p) > maxPatternLen {
			httpx.BadRequest(c, "Signature pattern too long (max 500 characters)")
			return
		}
		cleanedPatterns = append(cleanedPatterns, p)
	}

	req.APIKeySignaturePatterns = cleanedPatterns
	if err := h.settingService.SetRectifierSettings(c.Request.Context(), &req); err != nil {
		httpx.BadRequest(c, err.Error())
		return
	}

	h.GetRectifierSettings(c)
}
