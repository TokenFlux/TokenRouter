package image

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// routes_test.go checks mixed-platform execution route probing and neutral
// default error messages shared across gateway and creative callers.

type probeAttrRepo struct {
	routing.ModelAttributeRepository
	config *routing.ModelAttributeConfig
}

func (r probeAttrRepo) ForGroup(context.Context, int64) (*routing.ModelAttributeConfig, error) {
	return r.config, nil
}

// TestExecutionRoutesProbesTaskPlatformInsteadOfHardcodedOpenAI ensures an
// alias matched only under Gemini routes to Gemini first rather than probing
// only PlatformOpenAI.
func TestExecutionRoutesProbesTaskPlatformInsteadOfHardcodedOpenAI(t *testing.T) {
	svc := &routing.ModelAttributeService{
		Repo: probeAttrRepo{config: &routing.ModelAttributeConfig{
			Status: "active",
			Rules: []routing.ModelAttributeRule{{
				Models:         []string{"my-gemini-alias"},
				ReferenceModel: "google/gemini-3-pro-image-preview",
				Match:          &routing.ModelAttributeMatch{Platform: capability.PlatformGemini},
			}},
		}},
		Catalog: routing.ModelAttributeCatalog{
			Lookup: func(string) modelcatalog.Attributes { return modelcatalog.Attributes{} },
		},
	}
	ctx := routing.WithModelAttributes(context.Background(), svc)
	routes := ExecutionRoutes(ctx, Task{
		GroupID:   1,
		Operation: OperationGenerate,
	}, "my-gemini-alias", "", nil)
	require.NotEmpty(t, routes)
	require.Equal(t, capability.PlatformGemini, routes[0].Platform, "mixed group should probe Gemini instead of stopping at PlatformOpenAI")
}

// TestDefaultErrorMessageHasNoCreativeHoldWording verifies gateway-facing
// default error messages remain neutral and omit held-quota/refund copy.
func TestDefaultErrorMessageHasNoCreativeHoldWording(t *testing.T) {
	for _, code := range []string{
		upstream.ImageContentPolicyBlocked,
		upstream.ImageCopyrightBlocked,
		upstream.ImageModelNoImageReturned,
		upstream.ImageUnsupportedInput,
		upstream.ImageInvalidRequestParams,
		upstream.ImageRateLimited,
		upstream.ImageUpstreamUnavailable,
		upstream.ImageDownloadFailed,
		upstream.InvalidImageOutputCode,
	} {
		msg := DefaultErrorMessage(code, 502)
		require.NotEmpty(t, msg)
		require.NotContains(t, msg, "Held quota")
		require.NotContains(t, msg, "refund")
	}
}
