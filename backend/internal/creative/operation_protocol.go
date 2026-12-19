package creative

import (
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// operation_protocol.go delegates image entry-point routing helpers to the
// shared gateway/image contract package.

// OperationRoute aliases the shared gateway/image client-entry route pair.
type OperationRoute = gatewayimage.OperationRoute

// ImageOperationIntent carries operation constraints before input loading.
func ImageOperationIntent(operation string) protocol.ImageIntent {
	return gatewayimage.ImageOperationIntent(operation)
}

// OperationRoutes yields native entries first on each preferred platform.
func OperationRoutes(platforms []string, operation string, allows func(protocol.ProtocolID) bool) []OperationRoute {
	return gatewayimage.OperationRoutes(platforms, operation, allows)
}

// OperationsForGroup filters possible operations by group admission.
func OperationsForGroup(explicit bool, allows func(protocol.ProtocolID) bool) map[string][]string {
	return gatewayimage.OperationsForGroup(explicit, allows)
}
