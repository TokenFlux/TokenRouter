package image

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// routes.go enumerates authorized image entry points and orders candidate
// platforms for discovery, initial scheduling, and in-turn failover.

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
		Edit:     operation == OperationEdit || operation == OperationInpaint,
		Mask:     operation == OperationInpaint,
		Count:    1,
	}
}

// OperationRoutes yields native entries first on each preferred platform.
// Masked edits must use OpenAI's edits entrance.
func OperationRoutes(platforms []string, operation string, allows func(protocol.ProtocolID) bool) []OperationRoute {
	if operation == "" {
		operation = OperationGenerate
	}
	images := protocol.ProtocolImagesGenerations
	if operation != OperationGenerate {
		images = protocol.ProtocolImagesEdits
	}
	var routes []OperationRoute
	for _, platform := range platforms {
		if !slices.Contains(OperationsForPlatform(platform), operation) {
			continue
		}
		first, second := images, protocol.ProtocolGeminiGenerateContent
		if platform == capability.PlatformGemini {
			first, second = second, first
		}
		if allows == nil || allows(first) {
			routes = append(routes, OperationRoute{Platform: platform, Source: first})
		}
		if allows != nil && operation != OperationInpaint && allows(second) {
			routes = append(routes, OperationRoute{Platform: platform, Source: second})
		}
	}
	return routes
}

// OperationsForGroup filters possible operations by group admission.
func OperationsForGroup(explicit bool, allows func(protocol.ProtocolID) bool) map[string][]string {
	out := make(map[string][]string)
	for _, platform := range []string{capability.PlatformOpenAI, capability.PlatformGemini, capability.PlatformGrok} {
		operations := OperationsForPlatform(platform)
		if explicit {
			operations = slices.DeleteFunc(operations, func(operation string) bool {
				return len(OperationRoutes([]string{platform}, operation, allows)) == 0
			})
		}
		out[platform] = operations
	}
	return out
}

// ExecutionRoutes orders authorized entries for both preparation and retries.
// A saved platform is a preference within the currently compatible routes.
// Attribute lookup probes task.Platform first when pinned, and probes a
// platform-agnostic target before checking individual platforms in mixed groups.
func ExecutionRoutes(ctx context.Context, task Task, groupModel, thinkingLevel string, allows func(protocol.ProtocolID) bool) []OperationRoute {
	if task.FrameCount > 0 || OutputFormatFromMIME(task.ResponseMIMEType) == "gif" {
		return OperationRoutes([]string{capability.PlatformOpenAI}, task.Operation, func(source protocol.ProtocolID) bool {
			return source != protocol.ProtocolGeminiGenerateContent && (allows == nil || allows(source))
		})
	}
	var reference, author string
	if session := routing.ModelAttributesFromContext(ctx); session != nil {
		lookupPlatforms := []string{task.Platform, ""}
		if strings.TrimSpace(task.Platform) == "" {
			lookupPlatforms = []string{"", capability.PlatformOpenAI, capability.PlatformGemini, capability.PlatformGrok}
		}
		for _, plat := range lookupPlatforms {
			if resolved, err := session.Resolve(ctx, task.GroupID, modelrules.Target{Platform: plat, Model: groupModel}); err == nil {
				reference = cmp.Or(reference, resolved.ReferenceModel)
				author = cmp.Or(author, resolved.CanonicalAuthor)
				if reference != "" || author != "" {
					break
				}
			}
		}
	}
	platforms := PreferredPlatformsForModel(groupModel, thinkingLevel, reference, author)
	if index := slices.Index(platforms, task.Platform); index > 0 {
		copy(platforms[1:], platforms[:index])
		platforms[0] = task.Platform
	}
	return OperationRoutes(platforms, task.Operation, allows)
}

// PreferredPlatformsForModel orders candidate execution platforms so mixed
// groups try a model family's native protocol first before cross-protocol relays.
func PreferredPlatformsForModel(model, thinkingLevel string, hints ...string) []string {
	if strings.TrimSpace(thinkingLevel) != "" {
		return []string{capability.PlatformGemini, capability.PlatformOpenAI, capability.PlatformGrok}
	}
	candidates := make([]string, 0, len(hints)+1)
	candidates = append(candidates, hints...)
	candidates = append(candidates, model)
	for _, candidate := range candidates {
		lower := strings.ToLower(strings.TrimSpace(candidate))
		if lower == "" {
			continue
		}
		bare := lower
		if slash := strings.LastIndex(bare, "/"); slash >= 0 {
			bare = bare[slash+1:]
		}
		switch {
		case lower == "google",
			strings.HasPrefix(lower, "google/"),
			strings.HasPrefix(bare, "gemini-"),
			strings.Contains(bare, "nano-banana"):
			return []string{capability.PlatformGemini, capability.PlatformOpenAI, capability.PlatformGrok}
		case lower == "xai",
			strings.HasPrefix(lower, "xai/"),
			strings.HasPrefix(bare, "grok-"):
			return []string{capability.PlatformGrok, capability.PlatformOpenAI, capability.PlatformGemini}
		case lower == "openai",
			strings.HasPrefix(lower, "openai/"),
			strings.HasPrefix(bare, "gpt-image-"),
			strings.HasPrefix(bare, "chatgpt-image"),
			strings.HasPrefix(bare, "dall-e-"):
			return []string{capability.PlatformOpenAI, capability.PlatformGemini, capability.PlatformGrok}
		}
	}
	return []string{capability.PlatformOpenAI, capability.PlatformGemini, capability.PlatformGrok}
}
