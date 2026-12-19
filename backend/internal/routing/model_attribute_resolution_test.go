package routing

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
)

// model_attribute_resolution_test.go checks retained attribute sessions and image admission.

// Attribute sessions hold one catalogue and group profile across repeated route
// checks. The fixtures test concurrent cache reads, retained repository
// failures, and value-based route keys so a fresh session can observe updates
// while an existing session keeps its recorded inputs.

// attributeSessionRepo returns shared configuration and counts profile reads
// across session tests.
type attributeSessionRepo struct {
	ModelAttributeRepository // unused repository operations supplied by embedding
	// config and err are set before concurrent reads begin. ForGroup returns
	// these values as supplied; later profile edits exercise the session's copied
	// snapshot after its first load.
	config *ModelAttributeConfig // shared profile returned by fixture
	err    error                 // configured profile read failure
	calls  atomic.Int32          // concurrent profile read counter
}

// ForGroup increments the atomic read counter and returns the fixture's shared
// profile and error. Tests set the profile before concurrent session access and
// use the counter to assert one load.
func (r *attributeSessionRepo) ForGroup(context.Context, int64) (*ModelAttributeConfig, error) {
	r.calls.Add(1)
	return r.config, r.err
}

// TestModelAttributeSessionSnapshotAndConcurrentReads mutates stored limits
// after the first resolution and starts concurrent cache readers. Existing
// results must keep the captured limit, while renewed sessions read updates and
// disabled profiles.
func TestModelAttributeSessionSnapshotAndConcurrentReads(t *testing.T) {
	ctx := context.Background()
	limit := 100
	repo := &attributeSessionRepo{config: &ModelAttributeConfig{Status: StatusActive, Rules: []ModelAttributeRule{{Models: []string{"model"}, Attributes: modelcatalog.Attributes{OutputLimit: &limit}}}}}
	reads := 0
	service := &ModelAttributeService{Repo: repo, Catalog: ModelAttributeCatalog{View: func() modelrules.View { reads++; return modelrules.View{} }}}
	ctx = WithModelAttributes(ctx, service)
	session := ModelAttributesFromContext(ctx)
	target := modelrules.Target{Model: "model", Platform: "openai"}
	first, err := session.Resolve(ctx, 1, target)
	require.NoError(t, err)
	require.Equal(t, 100, *first.Attributes.OutputLimit)
	limit = 200
	display, err := session.DisplayModels(ctx, 1, []RequestableModel{{ID: "alias", Routes: []RequestableRoute{{Target: target}}}})
	require.NoError(t, err)
	require.Equal(t, 100, *display["alias"].OutputLimit)
	var workers sync.WaitGroup
	// Concurrent callers reuse the captured profile and receive detached cache
	// results, so their mutations must not affect each other or the retained
	// limit.
	for range 20 {
		workers.Go(func() {
			result, err := session.Resolve(ctx, 1, target)
			require.NoError(t, err)
			require.Equal(t, 100, *result.Attributes.OutputLimit)
			*result.Attributes.OutputLimit = 300
		})
	}
	// Finish every reader before observing counters or renewing the session; later
	// checks then measure a completed request rather than racing its workers.
	workers.Wait()
	require.EqualValues(t, 1, repo.calls.Load())
	require.Equal(t, 1, reads)
	renewed := ModelAttributesFromContext(RenewModelAttributes(ctx))
	second, err := renewed.Resolve(ctx, 1, target)
	require.NoError(t, err)
	require.Equal(t, 200, *second.Attributes.OutputLimit)
	require.EqualValues(t, 2, repo.calls.Load())
	require.Equal(t, 2, reads)
	repo.config.Status = StatusDisabled
	third, err := service.NewSession().Resolve(ctx, 1, target)
	require.NoError(t, err)
	require.Nil(t, third.Attributes.OutputLimit)
}

// TestModelAttributeSessionCachesReadFailure supplies a repository error and
// resolves twice through one session. Both calls must expose configuration
// unavailability, and the repository counter must remain at one.
func TestModelAttributeSessionCachesReadFailure(t *testing.T) {
	repo := &attributeSessionRepo{err: errors.New("database offline")}
	session := (&ModelAttributeService{Repo: repo}).NewSession()
	for range 2 {
		_, err := session.Resolve(context.Background(), 1, modelrules.Target{Model: "unknown"})
		require.ErrorContains(t, err, "model attribute configuration is unavailable")
	}
	require.EqualValues(t, 1, repo.calls.Load())
}

// TestModelAttributeSessionCachesRouteValues edits returned attributes, source
// labels, and a target cap before repeating an equivalent route. Cached values
// must stay detached, and changing the upstream protocol must trigger another
// lookup.
func TestModelAttributeSessionCachesRouteValues(t *testing.T) {
	lookups := 0
	service := &ModelAttributeService{Catalog: ModelAttributeCatalog{Lookup: func(string) modelcatalog.Attributes {
		lookups++
		value := 100
		return modelcatalog.Attributes{OutputLimit: &value}
	}}}
	session := service.NewSession()
	cap := 100
	target := modelrules.Target{Model: "private", Platform: "openai", Ollama: true, OllamaOutputCap: &cap, UpstreamProtocol: "openai_chat_completions"}
	first, err := session.Resolve(context.Background(), 1, target)
	require.NoError(t, err)
	*first.Attributes.OutputLimit = 900
	*first.Target.OllamaOutputCap = 900
	first.Sources["output_limit"] = "changed"
	sameCap := 100
	target.OllamaOutputCap = &sameCap
	second, err := session.Resolve(context.Background(), 1, target)
	require.NoError(t, err)
	require.Equal(t, 1, lookups)
	require.Equal(t, 100, *second.Attributes.OutputLimit)
	require.Equal(t, 100, *second.Target.OllamaOutputCap)
	require.NotEqual(t, "changed", second.Sources["output_limit"])
	target.UpstreamProtocol = "openai_responses"
	_, err = session.Resolve(context.Background(), 1, target)
	require.NoError(t, err)
	require.Equal(t, 2, lookups)
}

// TestAttributeReferencesRetainRouteAndSnapshot compares preview and request resolution.
// A wildcard alias borrows explicit false and empty values, retains the outbound
// model, and observes target edits only after a new request session starts.
func TestAttributeReferencesRetainRouteAndSnapshot(t *testing.T) {
	limit, disabled, empty := 100, false, []string{}
	profile := &ModelAttributeConfig{Status: StatusActive, Rules: []ModelAttributeRule{
		{Models: []string{"custom-*"}, ReferenceModel: "target"},
		{Models: []string{"target"}, Match: &ModelAttributeMatch{Platform: "openai"}, Attributes: modelcatalog.Attributes{OutputLimit: &limit, ToolCall: &disabled, OutputModalities: &empty}},
	}}
	repo := &attributeSessionRepo{config: profile}
	service := &ModelAttributeService{Repo: repo, Catalog: ModelAttributeCatalog{View: func() modelrules.View { return modelrules.View{} }}}
	target := modelrules.Target{Model: "custom-image", Platform: "openai", ProviderType: "apikey", ClientProtocol: "openai_images_generations", UpstreamProtocol: "openai_images_generations"}
	session := service.NewSession()
	actual, err := session.Resolve(t.Context(), 7, target)
	require.NoError(t, err)
	require.Equal(t, target.Model, actual.Target.Model)
	require.Equal(t, "target", actual.ReferenceModel)
	require.Equal(t, 100, *actual.Attributes.OutputLimit)
	require.False(t, *actual.Attributes.ToolCall)
	require.Empty(t, *actual.Attributes.OutputModalities)
	preview, err := service.Preview(t.Context(), 7, []modelrules.Target{target}, profile)
	require.NoError(t, err)
	require.Equal(t, actual, preview[0])
	limit = 200
	retained, err := session.Resolve(t.Context(), 7, target)
	require.NoError(t, err)
	require.Equal(t, 100, *retained.Attributes.OutputLimit)
	refreshed, err := service.NewSession().Resolve(t.Context(), 7, target)
	require.NoError(t, err)
	require.Equal(t, 200, *refreshed.Attributes.OutputLimit)
	profile.Rules[0].ReferenceModel = "missing"
	missing, err := service.NewSession().Resolve(t.Context(), 7, target)
	require.NoError(t, err)
	require.Nil(t, missing.Attributes.OutputLimit)
	require.Nil(t, missing.Attributes.OutputModalities)
}

// TestAttributeReferencesReplaceSourceCatalogData borrows a different known model.
// Removing target data stays unknown even though the source has catalog values;
// disabling the profile restores that source's ordinary route attributes.
func TestAttributeReferencesReplaceSourceCatalogData(t *testing.T) {
	view := testkit.OfflineView()
	profile := &ModelAttributeConfig{Status: StatusActive, Rules: []ModelAttributeRule{{Models: []string{"gpt-5.4"}, ReferenceModel: "gpt-image-2"}}}
	service := &ModelAttributeService{Repo: &attributeRepoFixture{config: profile}, Catalog: ModelAttributeCatalog{View: func() modelrules.View { return view }}}
	target := modelrules.Target{Model: "gpt-5.4", Platform: "openai", ProviderType: "apikey"}
	actual, err := service.NewSession().Resolve(t.Context(), 1, target)
	require.NoError(t, err)
	lookup := target
	lookup.Model = "gpt-image-2"
	require.Equal(t, view.Resolve(lookup, modelcatalog.Attributes{}).Attributes, actual.Attributes)
	require.Equal(t, "gpt-5.4", actual.Target.Model)
	profile.Rules[0].ReferenceModel = "missing-reference-target"
	absent, err := service.NewSession().Resolve(t.Context(), 1, target)
	require.NoError(t, err)
	require.Nil(t, absent.Attributes.Context)
	require.Nil(t, absent.Attributes.OutputModalities)
	profile.Status = StatusDisabled
	disabled, err := service.NewSession().Resolve(t.Context(), 1, target)
	require.NoError(t, err)
	require.Equal(t, view.Resolve(target, modelcatalog.Attributes{}).Attributes, disabled.Attributes)
}

// TestModelAttributeSessionPrimeGroupsAndBatchFallback primes two groups in one
// batch read and then simulates a batch failure. Primed sessions must resolve
// both groups with zero ForGroup calls, while a failed batch prime must leave
// per-group ForGroup fallback intact.
func TestModelAttributeSessionPrimeGroupsAndBatchFallback(t *testing.T) {
	limitA, limitB := 120, 240
	profileA := &ModelAttributeConfig{Status: StatusActive, Rules: []ModelAttributeRule{{Models: []string{"gpt-5.4"}, Attributes: modelcatalog.Attributes{OutputLimit: &limitA}}}}
	profileB := &ModelAttributeConfig{Status: StatusActive, Rules: []ModelAttributeRule{{Models: []string{"gpt-5.4"}, Attributes: modelcatalog.Attributes{OutputLimit: &limitB}}}}
	repo := &attributeRepoFixture{
		config: profileA,
		groups: map[int64]*ModelAttributeConfig{10: profileA, 20: profileB},
	}
	service := &ModelAttributeService{Repo: repo, Catalog: ModelAttributeCatalog{View: testkit.OfflineView}}

	session := service.NewSession()
	session.PrimeGroups(t.Context(), []int64{0, 20, 10, 20, 30})
	require.Equal(t, 1, repo.batchCalls)
	require.Equal(t, []int64{20, 10, 30}, repo.requested)

	// Mutating source rules after PrimeGroups must not alter the session's
	// detached JSON copy.
	*profileA.Rules[0].Attributes.OutputLimit = 999
	target := modelrules.Target{Model: "gpt-5.4", Platform: "openai", ProviderType: "apikey"}
	res10, err := session.Resolve(t.Context(), 10, target)
	require.NoError(t, err)
	require.Equal(t, 120, *res10.Attributes.OutputLimit)
	res20, err := session.Resolve(t.Context(), 20, target)
	require.NoError(t, err)
	require.Equal(t, 240, *res20.Attributes.OutputLimit)
	_, err = session.Resolve(t.Context(), 30, target)
	require.NoError(t, err)
	require.Equal(t, 0, repo.singleCalls)

	// When ForGroups fails, PrimeGroups leaves groups unpopulated so Resolve
	// falls back per-group to ForGroup.
	*profileA.Rules[0].Attributes.OutputLimit = 360
	repo.err = errors.New("corrupt batch profile")
	fallbackSession := service.NewSession()
	fallbackSession.PrimeGroups(t.Context(), []int64{10, 20})
	require.Equal(t, 2, repo.batchCalls)
	fallbackRes, err := fallbackSession.Resolve(t.Context(), 10, target)
	require.NoError(t, err)
	require.Equal(t, 360, *fallbackRes.Attributes.OutputLimit)
	require.Equal(t, 1, repo.singleCalls)
}

// TestRequireImageOperation applies the same minimum counts to an unbound
// catalogue entry, a preselected task and a fully decoded request.
func TestRequireImageOperation(t *testing.T) {
	attrs := modelcatalog.Attributes{OutputModalities: new([]string{"image"})}
	generate, edit := protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits
	empty := protocol.ImageIntent{}
	require.NoError(t, RequireImageOperation(attrs, edit, empty))
	attrs.InputModalities = new([]string{"text"})
	require.NoError(t, RequireImageOperation(attrs, generate, empty))
	require.Error(t, RequireImageOperation(attrs, edit, empty))
	require.Error(t, RequireImageOperation(attrs, protocol.ProtocolGeminiGenerateContent, protocol.ImageIntent{Edit: true}))
	require.Error(t, RequireImageOperation(attrs, edit, protocol.ImageIntent{Mask: true}))
	attrs.InputModalities = new([]string{"text", "image"})
	attrs.Media = &modelcatalog.MediaCapabilities{MaxReferenceImages: new(0)}
	require.NoError(t, RequireImageOperation(attrs, generate, empty))
	require.Error(t, RequireImageOperation(attrs, edit, empty))
	attrs.Media.MaxReferenceImages = new(2)
	require.NoError(t, RequireImageOperation(attrs, edit, protocol.ImageIntent{References: 2}))
	require.Error(t, RequireImageOperation(attrs, edit, protocol.ImageIntent{References: 3}))
	attrs.Media.MaxOutputCount = new(0)
	require.Error(t, RequireImageOperation(attrs, generate, empty))
}

// TestCatalogResolutionSharedAcrossPresentations checks that one request
// resolves a route once across eligibility, standard, export and market views.
func TestCatalogResolutionSharedAcrossPresentations(t *testing.T) {
	calls := 0
	s := &ModelAttributeService{Catalog: ModelAttributeCatalog{Lookup: func(string) modelcatalog.Attributes { calls++; return modelcatalog.Attributes{Context: new(64000)} }}}
	session := s.NewSession()
	ctx := session.WithContext(t.Context())
	target := modelrules.Target{Platform: "openai", Model: "m", ClientProtocol: "openai_responses", UpstreamProtocol: "openai_responses"}
	rows := []RequestableModel{{ID: "m", Routes: []RequestableRoute{{Target: target}}}}
	_, err := session.Resolve(ctx, 7, target)
	require.NoError(t, err)
	_, err = session.DisplayModels(ctx, 7, rows)
	require.NoError(t, err)
	_, err = resolveAttributeGroupsForTest(s, ctx, map[int64][]RequestableModel{7: rows})
	require.NoError(t, err)
	_, err = s.ResolveMarketplaceGroups(ctx, map[int64][]RequestableModel{7: rows})
	require.NoError(t, err)
	require.Equal(t, 1, calls)
}

// TestAttributeSessionEquivalentRoutes verifies that shared capabilities do
// not substitute another provider's address or pricing header observations.
func TestAttributeSessionEquivalentRoutes(t *testing.T) {
	calls := 0
	service := &ModelAttributeService{Catalog: ModelAttributeCatalog{Lookup: func(string) modelcatalog.Attributes {
		calls++
		return modelcatalog.Attributes{Context: new(1000)}
	}}}
	session := service.NewSession()
	route := modelrules.Target{Platform: "openai", ProviderType: "apikey", BaseURL: "https://one.example/v1", Model: "alias"}
	first, err := session.Resolve(t.Context(), 1, route)
	require.NoError(t, err)
	*first.Attributes.Context = 42
	route.BaseURL = "https://two.example/v1"
	route.FastBetaHeaderSet = true
	route.FastBetaHeaderEnabled = true
	second, err := session.Resolve(t.Context(), 1, route)
	require.NoError(t, err)
	require.Equal(t, route.BaseURL, second.Target.BaseURL)
	require.True(t, second.Target.FastBetaHeaderSet)
	require.True(t, second.Target.FastBetaHeaderEnabled)
	require.Equal(t, 1000, *second.Attributes.Context)
	require.Equal(t, 1, calls)
	_, err = session.Resolve(t.Context(), 2, route)
	require.NoError(t, err)
	require.Equal(t, 2, calls)
}
