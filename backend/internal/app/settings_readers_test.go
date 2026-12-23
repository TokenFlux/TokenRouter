package app

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/settings"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// Gateway execution readers must retain the same settings instances used for
// post-save publication. The scenario assembles them without loading storage,
// publishes provider scheduling thresholds, and checks execution reads the
// changed value through the shared cache while process-global User-Agent
// callbacks are cleared afterward.

// TestSettingsReadersSharePublishedState assembles domain readers and execution
// settings over one Store. It checks every bound instance is shared,
// construction performs no source read, and published provider thresholds reach
// execution without another read.
func TestSettingsReadersSharePublishedState(t *testing.T) {
	repo := &readerStoreProbe{}
	store := settings.New(repo)
	gatewayRuntime := provideGatewaySettings(store)
	provider := provideProviderSettings(store)
	quota := provideQuotaSettings(store)
	attributes := &routing.ModelAttributeService{}
	readers := provideGatewayRuntimeReaders(gatewayRuntime, provider, attributes)
	t.Cleanup(func() {
		// User-Agent resolvers are process-global callbacks installed by assembly.
		// Clear both after this scenario so later tests can bind their own settings instances independently.
		openai.SetCodexCanonicalUserAgentResolver(nil)
		antigravity.SetUserAgentVersionResolver(nil)
	})
	require.Zero(t, repo.reads)
	require.Same(t, gatewayRuntime, readers.Gateway)
	require.Same(t, provider, readers.Provider)
	require.Same(t, attributes, readers.Attributes)
	// Selection owns the quota reader directly. Publishing a committed setting
	// must also hit its shared cache without a storage read.
	thresholds := providercore.QuotaAutoPauseSettings{DefaultThreshold5h: 0.73, DefaultThreshold7d: 0.81}
	quota.Apply(thresholds, true)
	require.Equal(t, thresholds, quota.GetOpenAIQuotaAutoPauseSettings(t.Context()))
	provider.ApplySchedulingThresholds(map[string]int{"openai": 73})
	require.Equal(t, 73, readers.Provider.GetProviderSchedulingThresholds(context.Background())["openai"])
	require.Zero(t, repo.reads, "提交后发布必须命中执行消费者共用的缓存")
}
