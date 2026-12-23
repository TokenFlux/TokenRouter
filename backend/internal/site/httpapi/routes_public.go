package httpapi

import "github.com/gin-gonic/gin"

// routes_public.go registers public site resources on the root router and
// the versioned settings group.

// RegisterPublicRoutes keeps the root icon redirect outside the rate-limited
// settings group. Following it reaches the same guarded PNG as a direct read.
func RegisterPublicRoutes(root gin.IRoutes, group *gin.RouterGroup, endpoint *PublicHandler) {
	registerFaviconRedirect(root)
	group.GET("/public", endpoint.GetPublicSettings)
	group.GET("/favicon", endpoint.GetFavicon)
	group.HEAD("/favicon", endpoint.GetFavicon)
	group.GET("/share-image/:hash", endpoint.GetShareImage)
	group.HEAD("/share-image/:hash", endpoint.GetShareImage)
	group.GET("/legal/:id", endpoint.GetLegalDocument)
}
