package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/pkg/locale"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
	response "github.com/TokenFlux/TokenRouter/internal/server/httpx"
	"github.com/TokenFlux/TokenRouter/internal/site"
)

// pages.go serves authorized Markdown pages, lists page slugs, and delivers
// public page images.
// Markdown page bodies require a logged-in role, while permitted page images
// are served publicly. Body responses expose the selected language and preserve
// page-specific errors; image lookup failures collapse to an empty 404 response.

// PageHandler translates menu-authorized page reads into Markdown and image responses.
type PageHandler struct {
	pages *site.Pages // page authorization service
}

// PageRouteMiddleware supplies the guards and rate limiters applied to page
// routes. Nil handlers are omitted when mounting in isolated unit tests.
type PageRouteMiddleware struct {
	JWT           gin.HandlerFunc // panel JWT authentication for Markdown reads
	BackendUser   gin.HandlerFunc // backend-mode policy for authenticated user reads
	Admin         gin.HandlerFunc // administrator authentication for page listing
	PanelGlobal   gin.HandlerFunc // authenticated panel rate limiter
	PanelPublicIP gin.HandlerFunc // public per-IP rate limiter for page images
	Audit         gin.HandlerFunc // audit trail recorder for authenticated page access
}

// NewPageHandler binds the page service used by the registered HTTP routes.
func NewPageHandler(pages *site.Pages) *PageHandler { return &PageHandler{pages: pages} }

// GetPageContent writes an authorized page body and its resolved content language.
// The caller's role comes from authentication middleware. Invalid slugs become
// 400 responses, hidden pages become 404, and oversized bodies become 413.
func (h *PageHandler) GetPageContent(c *gin.Context) {
	role, _ := authctx.GetUserRoleFromContext(c)
	content, language, err := h.pages.ReadLocalizedMarkdown(c.Request.Context(), c.Param("slug"), role == "admin")
	switch {
	case errors.Is(err, site.ErrPageSlug):
		response.BadRequest(c, "Invalid page slug")
	case errors.Is(err, site.ErrPageNotFound):
		response.NotFound(c, "Page not found")
	case errors.Is(err, site.ErrPageTooLarge):
		response.Error(c, http.StatusRequestEntityTooLarge, "Page too large")
	case err != nil:
		response.InternalError(c, "Failed to read page")
	default:
		c.Header("Content-Language", language)
		c.Header("Vary", "Accept-Language")
		c.Data(http.StatusOK, "text/markdown; charset=utf-8", content)
	}
}

// ListPages writes source page slugs for the administrator's page picker.
// Register protects this endpoint with administrator, panel, and audit
// middleware. Storage errors are reported via the shared error envelope.
func (h *PageHandler) ListPages(c *gin.Context) {
	slugs, err := h.pages.ListPages(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, slugs)
}

// ServePageImage serves a permitted public page image using an optional locale query.
// A normalized query language selects localized assets; absent or invalid
// languages use shared assets. Lookup failures return an empty 404 response.
func (h *PageHandler) ServePageImage(c *gin.Context) {
	ctx := c.Request.Context()
	if language := locale.Normalize(c.Query("locale")); language != "" {
		ctx = locale.WithLanguage(ctx, language)
	} else {
		// Image language selection belongs to the query parameter. Clear any
		// inherited context language so an absent query resolves the shared asset directory.
		ctx = locale.WithoutLanguage(ctx)
	}
	path, err := h.pages.ImagePath(ctx, c.Param("slug"), strings.TrimPrefix(c.Param("filename"), "/"))
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	c.File(path)
}

// useNonNilMiddleware attaches only non-nil handlers to group in order.
func useNonNilMiddleware(group *gin.RouterGroup, handlers ...gin.HandlerFunc) {
	for _, mw := range handlers {
		if mw != nil {
			group.Use(mw)
		}
	}
}

// Register installs authenticated body reads, rate-limited public images, and
// administrator page listing with panel admission and audit guards.
func (h *PageHandler) Register(v1 *gin.RouterGroup, guards PageRouteMiddleware) {
	pages := v1.Group("/pages")
	useNonNilMiddleware(pages, guards.JWT, guards.BackendUser, guards.PanelGlobal, guards.Audit)
	pages.GET("/:slug", h.GetPageContent)

	images := v1.Group("/pages")
	useNonNilMiddleware(images, guards.PanelPublicIP)
	images.GET("/:slug/images/*filename", h.ServePageImage)

	admin := v1.Group("/pages")
	useNonNilMiddleware(admin, guards.Admin, guards.PanelGlobal, guards.Audit)
	adminapi.Register(admin, ManagementOperations["pages.list"], h.ListPages)
}
