package httpapi

import (
	"context"
	"errors"
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeldisplay"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// helpers_test.go supplies a local catalogue with recorded lookups.
// modelsBackendStub supplies configured model results and records catalog
// request/selection evidence.
type modelsBackendStub struct {
	key    *apikey.APIKey                  // configured authenticated fixture Key
	result routing.RequestableModelsResult // default requestable model result
	// byGroup takes precedence when both it and a requested group ID exist.
	// A missing map entry returns zero results, so tests configure each
	// needed group.
	byGroup           map[int64]routing.RequestableModelsResult
	forced            string   // configured forced platform text
	resolvedPlatforms []string // observed model resolver platforms
	selectedModels    []string // observed requested model IDs
	resolveCalls      int      // counted general model resolutions
}

// modelsCatalogStub counts configured fallback reads and rejects unexpected
// embedded catalog operations.
type modelsCatalogStub struct {
	modeldisplay.Catalog     // unconfigured fixture catalog operations
	fallbacks            int // counted configured fallback reads
}

// unavailableAttributeRepo injects group lookup failure into attribute resolution.
type unavailableAttributeRepo struct {
	routing.ModelAttributeRepository // unused repository operations
}

// Access returns the configured fixture Key pointer and its presence flag.
// Nil reports absent access. Returned Key data remains shared, so tests keep it
// stable during model handling and serialize replacement before another call.
func (p *modelsBackendStub) Access(*gin.Context) (*apikey.APIKey, bool) { return p.key, p.key != nil }

// ForcedPlatform returns the configured platform text with nonempty presence.
// Whitespace is returned as supplied and remains present; empty text returns
// false, leaving platform interpretation to the model handler.
func (p *modelsBackendStub) ForcedPlatform(*gin.Context) (string, bool) {
	return p.forced, p.forced != ""
}

// ResolveRequestableModels records platform and count, then chooses configured group results
// when both id and byGroup exist. A missing map key yields zero results;
// otherwise the general fixture result is used. Returned model collections stay
// shared with configured input, which tests keep stable during consumption.
func (p *modelsBackendStub) ResolveRequestableModels(_ context.Context, id *int64, platform string) routing.RequestableModelsResult {
	p.resolveCalls++
	p.resolvedPlatforms = append(p.resolvedPlatforms, platform)
	if id != nil && p.byGroup != nil {
		return p.byGroup[*id]
	}
	return p.result
}

// ResolveSelectedModels records requested model IDs and filters the chosen fixture
// result. A nonnil id with configured byGroup chooses that map entry, including
// zero results for an absent key; other calls use result. The outer output
// slice is new while references inside model entries remain shared.
func (p *modelsBackendStub) ResolveSelectedModels(_ context.Context, id *int64, platform string, models []string) routing.RequestableModelsResult {
	p.resolvedPlatforms = append(p.resolvedPlatforms, platform)
	p.selectedModels = append(p.selectedModels, models...)
	result := p.result
	if id != nil && p.byGroup != nil {
		result = p.byGroup[*id]
	}
	out := routing.RequestableModelsResult{}
	for _, item := range result.Models {
		if slices.Contains(models, item.ID) {
			out.Models = append(out.Models, item)
		}
	}
	return out
}

func (p *modelsCatalogStub) GeminiList(bool) modeldisplay.GeminiModelsList {
	p.fallbacks++
	return modeldisplay.GeminiModelsList{Models: []modeldisplay.GeminiModel{{Name: "models/fallback"}}}
}

// GeminiModel counts fallback use and prefixes the supplied fixture name with
// models/.
func (p *modelsCatalogStub) GeminiModel(name string, _ bool) modeldisplay.GeminiModel {
	p.fallbacks++
	return modeldisplay.GeminiModel{Name: "models/" + name}
}

// HasGeminiFallback recognizes the fixed known fixture model as fallback
// eligible.
func (p *modelsCatalogStub) HasGeminiFallback(name string) bool { return name == "known" }

// ForGroup returns a database failure for every group attribute lookup.
func (unavailableAttributeRepo) ForGroup(context.Context, int64) (*routing.ModelAttributeConfig, error) {
	return nil, errors.New("database offline")
}

func prefaceKey() *apikey.APIKey {
	id := int64(7)
	return &apikey.APIKey{ID: 9, GroupID: &id, Group: &routing.Group{ID: id, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent}}}
}

func (p *modelsBackendStub) sources() Sources {
	return Sources{Catalogue: p, ReadAccess: p.Access, ReadPlatform: p.ForcedPlatform}
}
