package creative

import (
	"slices"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// operation_protocol.go enumerates authorized image entry points for discovery,
// initial scheduling, and retries. A group can expose a compatible image model
// through either entry family. Provider protocol and model checks still run for
// each candidate before admission.

// OperationRoute keeps the admitted client entry separate from the platform.
type OperationRoute struct {
	Platform string              // forced candidate platform
	Source   protocol.ProtocolID // authorized client protocol
}

// ImageOperationIntent carries operation constraints before a task's temporary
// input files have been loaded by the worker.
func ImageOperationIntent(operation string) protocol.ImageIntent {
	return protocol.ImageIntent{
		Explicit: true,
		Edit:     operation != CreativeOperationGenerate,
		Mask:     operation == CreativeOperationInpaint,
		Count:    1,
	}
}

// OperationRoutes yields native entries first on each preferred platform.
// Masked edits must use OpenAI's edits entrance. A nil policy preserves the
// legacy native-only behavior of unconfigured operation snapshots.
func OperationRoutes(platforms []string, operation string, allows func(protocol.ProtocolID) bool) []OperationRoute {
	if operation == "" {
		operation = CreativeOperationGenerate
	}
	images := protocol.ProtocolImagesGenerations
	if operation != CreativeOperationGenerate {
		images = protocol.ProtocolImagesEdits
	}
	var routes []OperationRoute
	for _, platform := range platforms {
		if !slices.Contains(CreativeOperationsForPlatform(platform), operation) {
			continue
		}
		first, second := images, protocol.ProtocolGeminiGenerateContent
		if platform == PlatformGemini {
			first, second = second, first
		}
		if allows == nil || allows(first) {
			routes = append(routes, OperationRoute{Platform: platform, Source: first})
		}
		// A native Gemini provider only has GenerateContent. An OpenAI
		// provider may need the alternative source even when Images is open,
		// because each source has its own permission for OAuth Responses.
		if allows != nil && operation != CreativeOperationInpaint && allows(second) && (platform == PlatformOpenAI || !allows(first)) {
			routes = append(routes, OperationRoute{Platform: platform, Source: second})
		}
	}
	return routes
}

// OperationsForGroup filters possible operations by group admission. The
// provider-level check in discovery applies the configured fallback targets.
func OperationsForGroup(explicit bool, allows func(protocol.ProtocolID) bool) map[string][]string {
	out := make(map[string][]string)
	for _, platform := range []string{PlatformOpenAI, PlatformGemini, PlatformGrok} {
		operations := CreativeOperationsForPlatform(platform)
		if explicit {
			operations = slices.DeleteFunc(operations, func(operation string) bool {
				return len(OperationRoutes([]string{platform}, operation, allows)) == 0
			})
		}
		out[platform] = operations
	}
	return out
}
