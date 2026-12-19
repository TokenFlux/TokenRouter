package creative

import (
	"testing"

	"github.com/stretchr/testify/require"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// model_policy_test.go verifies that discovery and submission agree on a
// model's minimum input and output requirements.

func TestCreativeImageOperationLimits(t *testing.T) {
	service := newTargetQueryPublic(&targetQueryFixture{})
	limits := &modelcatalog.MediaCapabilities{MaxReferenceImages: new(0)}
	service.Attributes = &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{Lookup: func(string) modelcatalog.Attributes {
		return modelcatalog.Attributes{OutputModalities: new([]string{"image"}), Media: limits}
	}}}
	group := &GroupView{ID: 1, Operations: map[string][]string{capability.PlatformOpenAI: gatewayimage.OperationsForPlatform(capability.PlatformOpenAI)}}
	for _, display := range []bool{true, false} {
		query, err := service.prepareCreativeModels(t.Context(), group)
		require.NoError(t, err)
		route, ok, err := query.resolve(t.Context(), "canvas", display)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, []string{gatewayimage.OperationGenerate}, route.Operations)
	}
	limits.MaxOutputCount = new(0)
	query, err := service.prepareCreativeModels(t.Context(), group)
	require.NoError(t, err)
	_, ok, err := query.resolve(t.Context(), "canvas", true)
	require.NoError(t, err)
	require.False(t, ok)
}
