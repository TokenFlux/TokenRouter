package scheduler

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// memoryFeedbackStore retains serialized provider checkpoint blobs in memory
// for warm-restart persistence tests.
type memoryFeedbackStore struct {
	mu      sync.Mutex       // guards entries map
	entries map[int64][]byte // persisted provider checkpoints
	lastTTL time.Duration    // latest expiration duration
}

// TestAdvancedSchedulerCoreUsesRuntimeFeedbackAndNeutralOptionalSignals
// reports repeated failures for one provider and successes for an otherwise
// equal peer. It checks the healthier peer's higher score and absent TTFT
// observations for both providers.
func TestAdvancedSchedulerCoreUsesRuntimeFeedbackAndNeutralOptionalSignals(t *testing.T) {
	providers := []*ScoreProvider{
		{ID: 11, Priority: 1, Platform: capability.PlatformGemini},
		{ID: 12, Priority: 1, Platform: capability.PlatformGemini},
	}
	loadMap := map[int64]*ProviderLoadInfo{
		11: {ProviderID: 11, LoadRate: 20, WaitingCount: 0},
		12: {ProviderID: 12, LoadRate: 20, WaitingCount: 0},
	}
	stats := NewRuntimeStats(time.Now)
	for range 8 {
		stats.Report(11, false, nil)
		stats.Report(12, true, nil)
	}

	candidates, _ := ScoreCandidates(
		providers,
		loadMap,
		stats,
		advancedSchedulerTestWeights(),
		ScoreInput{},
		time.Now(),
	)
	require.Len(t, candidates, 2)
	require.Greater(t, candidates[1].Score, candidates[0].Score)
	require.False(t, candidates[0].HasTTFT)
	require.False(t, candidates[1].HasTTFT)
}

// TestAdvancedSchedulerCoreTreatsMissingErrorRateAsZero compares unknown load
// with an observed neutral load and missing error, latency, and window
// feedback. It requires equal scores, full error-health factors, and zero
// deviation with one known load.
func TestAdvancedSchedulerCoreTreatsMissingErrorRateAsZero(t *testing.T) {
	providers := []*ScoreProvider{
		{ID: 21, Priority: 1, Platform: capability.PlatformGemini},
		{ID: 22, Priority: 1, Platform: capability.PlatformGemini},
	}
	weights := policy.ScoreWeights{
		Load:      1,
		ErrorRate: 1,
		TTFT:      1,
		Reset:     1,
	}

	// Provider 21 has unknown load; provider 22 has load at the neutral value. Neither has
	// error, TTFT, or window feedback, so both receive a 0% error rate and equal scores.
	candidates, skew := ScoreCandidates(
		providers,
		map[int64]*ProviderLoadInfo{22: {ProviderID: 22, LoadRate: 50}},
		nil,
		weights,
		ScoreInput{},
		time.Now(),
	)

	require.Len(t, candidates, 2)
	require.InDelta(t, candidates[0].Score, candidates[1].Score, 0.000001)
	require.Equal(t, 0.0, skew, "只有一个已知负载样本时不能计算出偏斜")
	require.False(t, candidates[0].LoadKnown)
	require.True(t, candidates[1].LoadKnown)
	require.InDelta(t, 1.0, candidates[0].Factors.ErrorRate, 0.000001)
	require.InDelta(t, 1.0, candidates[1].Factors.ErrorRate, 0.000001)
}

// TestAdvancedSchedulerCoreTopKUsesStableOrderForMixedKnownAndUnknownLoads
// scores four equal-priority records with zero factor weights and mixed load
// availability. Every input permutation must select the same two lowest
// provider IDs, protecting deterministic tie ordering.
func TestAdvancedSchedulerCoreTopKUsesStableOrderForMixedKnownAndUnknownLoads(t *testing.T) {
	base, _ := ScoreCandidates(
		[]*ScoreProvider{
			{ID: 1, Priority: 5},
			{ID: 2, Priority: 5},
			{ID: 3, Priority: 5},
			{ID: 4, Priority: 5},
		},
		map[int64]*ProviderLoadInfo{
			1: {ProviderID: 1, LoadRate: 99, WaitingCount: 9},
			3: {ProviderID: 3, LoadRate: 1, WaitingCount: 0},
		},
		nil,
		policy.ScoreWeights{},
		ScoreInput{},
		time.Now(),
	)
	require.Len(t, base, 4)
	require.True(t, base[0].LoadKnown)
	require.False(t, base[1].LoadKnown)
	require.True(t, base[2].LoadKnown)
	require.False(t, base[3].LoadKnown)

	// Zero factor weights erase load differences from ranking. Enumerate every
	// candidate ordering so an input-position preference cannot hide behind one
	// arranged fixture.
	permutation := []int{0, 1, 2, 3}
	var verifyPermutations func(int)
	verifyPermutations = func(position int) {
		if position == len(permutation) {
			candidates := make([]CandidateScore, 0, len(permutation))
			for _, index := range permutation {
				candidates = append(candidates, base[index])
			}
			topK := SelectTopK(candidates, 2)
			require.Len(t, topK, 2)
			require.Equal(t, []int64{1, 2}, []int64{topK[0].Provider.ID, topK[1].Provider.ID}, "输入顺序=%v", permutation)
			return
		}
		for index := position; index < len(permutation); index++ {
			permutation[position], permutation[index] = permutation[index], permutation[position]
			verifyPermutations(position + 1)
			permutation[position], permutation[index] = permutation[index], permutation[position]
		}
	}
	verifyPermutations(0)
}

// TestAdvancedSchedulerCoreRanksFirstFailureBelowUnknownProvider reports one
// failure beside an unobserved equal-priority provider. Error-only scoring
// must rank the failed record lower, protecting updates from the zero-error
// baseline.
func TestAdvancedSchedulerCoreRanksFirstFailureBelowUnknownProvider(t *testing.T) {
	failed := &ScoreProvider{ID: 31, Priority: 1, Platform: capability.PlatformGemini}
	unknown := &ScoreProvider{ID: 32, Priority: 1, Platform: capability.PlatformGemini}
	stats := NewRuntimeStats(time.Now)
	stats.Report(failed.ID, false, nil)

	candidates, _ := ScoreCandidates(
		[]*ScoreProvider{failed, unknown},
		nil,
		stats,
		policy.ScoreWeights{ErrorRate: 1},
		ScoreInput{},
		time.Now(),
	)

	require.Len(t, candidates, 2)
	require.Less(t, candidates[0].Score, candidates[1].Score)
	require.Equal(t, unknown.ID, candidates[1].Provider.ID)
}

// TestAdvancedSchedulerCoreUsesWeightedSamplingForStickyCandidate supplies
// precomputed scores and varies session seeds for a two-candidate Top-K. It
// requires both retained IDs and observes either one first; this exercises
// ordering rather than bonus computation.
func TestAdvancedSchedulerCoreUsesWeightedSamplingForStickyCandidate(t *testing.T) {
	candidates := []CandidateScore{
		{Provider: &ScoreProvider{ID: 1, Priority: 1}, LoadInfo: &ProviderLoadInfo{}, Score: 10},
		{Provider: &ScoreProvider{ID: 2, Priority: 1}, LoadInfo: &ProviderLoadInfo{}, Score: 9},
		{Provider: &ScoreProvider{ID: 3, Priority: 1}, LoadInfo: &ProviderLoadInfo{}, Score: 1},
	}

	var observedSticky, observedNonSticky bool
	for index := range 128 {
		order := BuildSelectionOrder(candidates, ScoreInput{
			SessionHash:      fmt.Sprintf("weighted-sticky-%d", index),
			StickyWeighted:   true,
			StickyProviderID: 2,
			TopK:             2,
		})

		require.Len(t, order, 2)
		require.ElementsMatch(t, []int64{1, 2}, []int64{order[0].Provider.ID, order[1].Provider.ID})
		observedSticky = observedSticky || order[0].Provider.ID == 2
		observedNonSticky = observedNonSticky || order[0].Provider.ID == 1
	}
	require.True(t, observedSticky, "粘性加分提供商仍应有机会被抽中")
	require.True(t, observedNonSticky, "粘性加权不能退化为强制置首")
}

// TestSelectTopKOpenAICandidates ranks precomputed scores with priority
// differences and a final-score tie. It checks the two selected IDs and the
// complete order when the requested sample covers the pool.
func TestSelectTopKOpenAICandidates(t *testing.T) {
	candidates := []CandidateScore{
		{
			Provider: &ScoreProvider{ID: 11, Priority: 2},
			LoadInfo: &ProviderLoadInfo{LoadRate: 10, WaitingCount: 1},
			Score:    10.0,
		},
		{
			Provider: &ScoreProvider{ID: 12, Priority: 1},
			LoadInfo: &ProviderLoadInfo{LoadRate: 20, WaitingCount: 1},
			Score:    9.5,
		},
		{
			Provider: &ScoreProvider{ID: 13, Priority: 1},
			LoadInfo: &ProviderLoadInfo{LoadRate: 30, WaitingCount: 0},
			Score:    10.0,
		},
		{
			Provider: &ScoreProvider{ID: 14, Priority: 0},
			LoadInfo: &ProviderLoadInfo{LoadRate: 40, WaitingCount: 0},
			Score:    8.0,
		},
	}

	top2 := SelectTopK(candidates, 2)
	require.Len(t, top2, 2)
	require.Equal(t, int64(13), top2[0].Provider.ID)
	require.Equal(t, int64(11), top2[1].Provider.ID)

	topAll := SelectTopK(candidates, 8)
	require.Len(t, topAll, len(candidates))
	require.Equal(t, int64(13), topAll[0].Provider.ID)
	require.Equal(t, int64(11), topAll[1].Provider.ID)
	require.Equal(t, int64(12), topAll[2].Provider.ID)
	require.Equal(t, int64(14), topAll[3].Provider.ID)
}

// TestBuildOpenAIWeightedSelectionOrder_DeterministicBySessionSeed samples the
// same scored pool twice with fixed session, group, and model context. It
// requires identical provider order, protecting repeatability for those
// supplied seed inputs.
func TestBuildOpenAIWeightedSelectionOrder_DeterministicBySessionSeed(t *testing.T) {
	candidates := []CandidateScore{
		{
			Provider: &ScoreProvider{ID: 101},
			LoadInfo: &ProviderLoadInfo{LoadRate: 10, WaitingCount: 0},
			Score:    4.2,
		},
		{
			Provider: &ScoreProvider{ID: 102},
			LoadInfo: &ProviderLoadInfo{LoadRate: 30, WaitingCount: 1},
			Score:    3.5,
		},
		{
			Provider: &ScoreProvider{ID: 103},
			LoadInfo: &ProviderLoadInfo{LoadRate: 50, WaitingCount: 2},
			Score:    2.1,
		},
	}
	req := ScoreInput{
		GroupID:        scoreGroupIDForTest(99),
		SessionHash:    "session_seed_fixed",
		RequestedModel: "gpt-5.1",
	}

	first := BuildWeightedSelectionOrder(candidates, req)
	second := BuildWeightedSelectionOrder(candidates, req)
	require.Len(t, first, len(candidates))
	require.Len(t, second, len(candidates))
	for i := range first {
		require.Equal(t, first[i].Provider.ID, second[i].Provider.ID)
	}
}

// TestDeriveOpenAISelectionSeed_NoAffinityAddsEntropy derives two model-only
// seeds separated by a brief clock delay. It checks nonzero and different
// outputs for those calls, protecting the ordinary no-affinity clock mix.
func TestDeriveOpenAISelectionSeed_NoAffinityAddsEntropy(t *testing.T) {
	req := ScoreInput{
		RequestedModel: "gpt-5.1",
	}
	seed1 := SelectionSeed(req)
	time.Sleep(1 * time.Millisecond)
	seed2 := SelectionSeed(req)
	require.NotZero(t, seed1)
	require.NotZero(t, seed2)
	require.NotEqual(t, seed1, seed2)
}

// TestBuildOpenAIWeightedSelectionOrder_HandlesInvalidScores samples a pool
// containing NaN, infinity, and a negative score. It checks complete length
// and distinct provider membership so repaired individual weights still
// produce every supplied record once.
func TestBuildOpenAIWeightedSelectionOrder_HandlesInvalidScores(t *testing.T) {
	candidates := []CandidateScore{
		{
			Provider: &ScoreProvider{ID: 901},
			LoadInfo: &ProviderLoadInfo{LoadRate: 5, WaitingCount: 0},
			Score:    math.NaN(),
		},
		{
			Provider: &ScoreProvider{ID: 902},
			LoadInfo: &ProviderLoadInfo{LoadRate: 5, WaitingCount: 0},
			Score:    math.Inf(1),
		},
		{
			Provider: &ScoreProvider{ID: 903},
			LoadInfo: &ProviderLoadInfo{LoadRate: 5, WaitingCount: 0},
			Score:    -1,
		},
	}
	req := ScoreInput{
		SessionHash: "seed_invalid_scores",
	}

	order := BuildWeightedSelectionOrder(candidates, req)
	require.Len(t, order, len(candidates))
	seen := map[int64]struct{}{}
	for _, item := range order {
		seen[item.Provider.ID] = struct{}{}
	}
	require.Len(t, seen, len(candidates))
}

// TestOpenAISelectionRNG_SeedZeroStillWorks constructs the generator with zero
// input seed and draws several values. It requires different integer outputs
// and fractional range checks, protecting the constructor's usable default
// state.
func TestOpenAISelectionRNG_SeedZeroStillWorks(t *testing.T) {
	rng := NewSelectionRNG(0)
	v1 := rng.NextUint64()
	v2 := rng.NextUint64()
	require.NotEqual(t, v1, v2)
	require.GreaterOrEqual(t, rng.NextFloat64(), 0.0)
	require.Less(t, rng.NextFloat64(), 1.0)
}

// BenchmarkOpenAIProviderSchedulerSelectTopK compares heap Top-K with a
// full-sort helper on fixed synthetic pool sizes. Its timed loops report
// allocations and require a nonempty result, providing a local algorithm
// workload rather than production latency evidence.
func BenchmarkOpenAIProviderSchedulerSelectTopK(b *testing.B) {
	cases := []struct {
		name string // benchmark pool scenario name
		size int    // synthetic candidate pool size
		topK int    // requested retained sample size
	}{
		{name: "n_16_k_3", size: 16, topK: 3},
		{name: "n_64_k_3", size: 64, topK: 3},
		{name: "n_256_k_5", size: 256, topK: 5},
	}

	for _, tc := range cases {
		candidates := buildOpenAISchedulerBenchmarkCandidates(tc.size)
		b.Run(tc.name+"/heap_topk", func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				result := SelectTopK(candidates, tc.topK)
				if len(result) == 0 {
					b.Fatal("unexpected empty result")
				}
			}
		})
		b.Run(tc.name+"/full_sort", func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				result := selectTopKOpenAICandidatesBySortBenchmark(candidates, tc.topK)
				if len(result) == 0 {
					b.Fatal("unexpected empty result")
				}
			}
		})
	}
}

// TestOpenAIProviderCandidateHeap_PushPopAndInvalidType adds and removes one
// CandidateScore through the heap adapter and then supplies the wrong dynamic
// type. It checks size, restored ID, and panic rejection of that invalid
// insertion.
func TestOpenAIProviderCandidateHeap_PushPopAndInvalidType(t *testing.T) {
	h := candidateHeap{}
	h.Push(CandidateScore{
		Provider: &ScoreProvider{ID: 7001},
		LoadInfo: &ProviderLoadInfo{LoadRate: 0, WaitingCount: 0},
		Score:    1.0,
	})
	require.Equal(t, 1, h.Len())
	popped, ok := h.Pop().(CandidateScore)
	require.True(t, ok)
	require.Equal(t, int64(7001), popped.Provider.ID)
	require.Equal(t, 0, h.Len())

	require.Panics(t, func() {
		h.Push("bad_element_type")
	})
}

// advancedSchedulerTestWeights returns equal basic factor weights for isolated
// scoring assertions.
func advancedSchedulerTestWeights() policy.ScoreWeights {
	return policy.ScoreWeights{
		Priority:  1,
		Load:      1,
		Queue:     1,
		ErrorRate: 1,
		TTFT:      1,
	}
}

// scoreGroupIDForTest returns a pointer to a separate copy of the supplied
// group ID.
func scoreGroupIDForTest(value int64) *int64 { return &value }

// buildOpenAISchedulerBenchmarkCandidates creates deterministic records for
// local ranking benchmarks. Nonpositive size returns nil, while positive size
// allocates provider and load records with varied priority and precomputed
// scores; its error-rate arithmetic performs integer division and therefore
// yields zero.
func buildOpenAISchedulerBenchmarkCandidates(size int) []CandidateScore {
	if size <= 0 {
		return nil
	}
	candidates := make([]CandidateScore, 0, size)
	// Cycle scalar observations to populate repeatable ranking workloads. These
	// fields are synthetic input; the error fraction remains zero because integer
	// division precedes its float conversion.
	for i := range size {
		providerID := int64(10_000 + i)
		candidates = append(candidates, CandidateScore{
			Provider: &ScoreProvider{
				ID:       providerID,
				Priority: i % 7,
			},
			LoadInfo: &ProviderLoadInfo{
				ProviderID:   providerID,
				LoadRate:     (i * 17) % 100,
				WaitingCount: (i * 11) % 13,
			},
			Score:     float64((i*29)%1000) / 100,
			ErrorRate: float64((i * 5) % 100 / 100),
			TTFT:      float64(30 + (i*3)%500),
			HasTTFT:   i%3 != 0,
		})
	}
	return candidates
}

// selectTopKOpenAICandidatesBySortBenchmark copies and fully sorts candidate
// values before truncating the sample. Empty input returns nil, nonpositive k
// selects one, and metadata/load pointers remain borrowed from the benchmark
// fixture.
func selectTopKOpenAICandidatesBySortBenchmark(candidates []CandidateScore, topK int) []CandidateScore {
	if len(candidates) == 0 {
		return nil
	}
	if topK <= 0 {
		topK = 1
	}
	ranked := append([]CandidateScore(nil), candidates...)
	sort.Slice(ranked, func(i, j int) bool {
		return CandidateBetter(ranked[i], ranked[j])
	})
	if topK > len(ranked) {
		topK = len(ranked)
	}
	// Truncation drops lower-ranked copies while retaining the caller's complete
	// candidate pool for later benchmark iterations.
	return ranked[:topK]
}

// TestAdvancedSchedulerRuntimeStatsUsesIndependentEWMAFactors reports error
// outcomes and positive latencies with separate coefficients. It checks the
// resulting error fraction and latency average, protecting independent error
// and TTFT blends.
func TestAdvancedSchedulerRuntimeStatsUsesIndependentEWMAFactors(t *testing.T) {
	stats := NewRuntimeStats(time.Now)
	stats.Report(31, false, nil, policy.FeedbackConfig{ErrorRateAlpha: 0.8, TtftAlpha: 0.4})
	feedback := stats.FeedbackSnapshot(31)
	require.InDelta(t, 0.8, feedback.ErrorRate, 0.000001)

	firstTTFT := 100
	stats.Report(31, true, &firstTTFT, policy.FeedbackConfig{ErrorRateAlpha: 0.5, TtftAlpha: 0.25})
	secondTTFT := 200
	stats.Report(31, true, &secondTTFT, policy.FeedbackConfig{ErrorRateAlpha: 0.5, TtftAlpha: 0.25})
	feedback = stats.FeedbackSnapshot(31)
	require.InDelta(t, 0.2, feedback.ErrorRate, 0.000001)
	require.InDelta(t, 125, feedback.TTFT, 0.000001)
}

// TestAdvancedSchedulerRuntimeFeedbackSnapshot_RecordsSamplesAndObservedTime
// reports one positive latency and another failed outcome. It checks sample
// counts, populated observation times, and expected feedback values for their
// different reporting histories.
func TestAdvancedSchedulerRuntimeFeedbackSnapshot_RecordsSamplesAndObservedTime(t *testing.T) {
	stats := NewRuntimeStats(time.Now)
	ttft := 240
	stats.Report(401, true, &ttft)
	stats.Report(401, false, nil)

	snapshot := stats.FeedbackSnapshot(401)
	require.True(t, snapshot.HasFeedback)
	require.EqualValues(t, 2, snapshot.ErrorSamples)
	require.NotNil(t, snapshot.LastObservedAt)
	require.True(t, snapshot.HasTTFT)
	require.EqualValues(t, 1, snapshot.TTFTSamples)
	require.NotNil(t, snapshot.LastTTFTAt)
	require.InDelta(t, 0.2, snapshot.ErrorRate, 0.000001)
	require.InDelta(t, 240, snapshot.TTFT, 0.000001)
}

// TestOpenAIProviderRuntimeStats_ReportAndSnapshot reports success followed by
// two latency-bearing failures for one provider. It checks the expected error
// and latency EWMAs, positive latency presence, and one retained provider
// statistic.
func TestOpenAIProviderRuntimeStats_ReportAndSnapshot(t *testing.T) {
	stats := NewRuntimeStats(time.Now)
	stats.Report(1001, true, nil)
	firstTTFT := 100
	stats.Report(1001, false, &firstTTFT)
	secondTTFT := 200
	stats.Report(1001, false, &secondTTFT)

	errorRate, ttft, hasTTFT := stats.Snapshot(1001)
	require.True(t, hasTTFT)
	require.InDelta(t, 0.36, errorRate, 1e-9)
	require.InDelta(t, 120.0, ttft, 1e-9)
	require.Equal(t, 1, stats.Size())
}

// TestOpenAIProviderRuntimeStats_ReportConcurrent dispatches concurrent
// reports across four provider IDs and joins all workers. It checks retained
// provider count, bounded error fractions, and positive observed latency,
// protecting concurrent update results without asserting a coherent snapshot
// tuple.
func TestOpenAIProviderRuntimeStats_ReportConcurrent(t *testing.T) {
	stats := NewRuntimeStats(time.Now)

	// Use several workers on the same small provider set so reports contend on
	// shared atomic records rather than creating an independent record per
	// worker.
	const (
		providerCount = 4
		workers       = 16
		iterations    = 800
	)
	var wg sync.WaitGroup
	wg.Add(workers)
	for worker := range workers {
		// Worker reports can compete on the same provider's atomic values. Join
		// every worker before inspecting the final samples so assertions observe
		// completed update work.
		go func() {
			defer wg.Done()
			for i := range iterations {
				providerID := int64(i%providerCount + 1)
				success := (i+worker)%3 != 0
				ttft := 80 + (i+worker)%40
				stats.Report(providerID, success, &ttft)
			}
		}()
	}
	wg.Wait()

	require.Equal(t, providerCount, stats.Size())
	for providerID := int64(1); providerID <= providerCount; providerID++ {
		errorRate, ttft, hasTTFT := stats.Snapshot(providerID)
		require.GreaterOrEqual(t, errorRate, 0.0)
		require.LessOrEqual(t, errorRate, 1.0)
		require.True(t, hasTTFT)
		require.Greater(t, ttft, 0.0)
	}
}

// TestClamp01_AllBranches supplies finite values below zero, inside the unit
// interval, and above one. It checks both endpoint clamps and the retained
// middle value for those inputs.
func TestClamp01_AllBranches(t *testing.T) {
	require.Equal(t, 0.0, Clamp01(-0.2))
	require.Equal(t, 1.0, Clamp01(1.3))
	require.Equal(t, 0.5, Clamp01(0.5))
}

// TestCalcLoadSkewByMoments_Branches supplies one-sample, deliberately
// negative-variance, and ordinary moments. It checks zero recovery for the
// first cases and a nonnegative result for the multi-sample calculation.
func TestCalcLoadSkewByMoments_Branches(t *testing.T) {
	require.Equal(t, 0.0, LoadSkewByMoments(1, 1, 1))
	// A negative sumSquares/count - mean^2 is clamped to zero before taking the square root.
	require.Equal(t, 0.0, LoadSkewByMoments(1, 0, 2))
	require.GreaterOrEqual(t, LoadSkewByMoments(6, 20, 3), 0.0)
}

// TestScoreCandidatesRetainsMeasuredZeroLatency compares zero, positive and absent
// samples using only TTFT weight. Measured zero participates in normalization,
// while unknown and equal-range observations retain their neutral factors.
func TestScoreCandidatesRetainsMeasuredZeroLatency(t *testing.T) {
	for _, tc := range []struct {
		name     string    // scoring fixture identity
		measured []int     // reported provider latency values
		missing  bool      // append an unobserved provider
		min, max float64   // expected observed range milliseconds
		factors  []float64 // expected candidate latency factors
	}{
		{"zero_and_positive", []int{0, 100}, false, 0, 100, []float64{1, 0}},
		{"equal_zero", []int{0, 0}, false, 0, 0, []float64{0.5, 0.5}},
		{"zero_and_unknown", []int{0}, true, 0, 0, []float64{0.5, 0.5}},
		{"mixed", []int{0, 100}, true, 0, 100, []float64{1, 0, 0.5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats := NewRuntimeStats(time.Now)
			var providers []*ScoreProvider
			for i, latency := range tc.measured {
				id := int64(i + 1)
				stats.Report(id, true, &latency)
				providers = append(providers, &ScoreProvider{ID: id})
			}
			if tc.missing {
				providers = append(providers, &ScoreProvider{ID: int64(len(providers) + 1)})
			}
			candidates, _, ranges := ScoreCandidatesWithRanges(providers, nil, stats, policy.ScoreWeights{TTFT: 1}, ScoreInput{}, time.Now())
			require.True(t, ranges.HasTTFTSample)
			require.Equal(t, tc.min, ranges.MinTTFT)
			require.Equal(t, tc.max, ranges.MaxTTFT)
			for i, candidate := range candidates {
				require.Equal(t, tc.factors[i], candidate.Factors.TTFT)
				require.Equal(t, tc.factors[i], candidate.Score)
				require.Equal(t, i < len(tc.measured), candidate.HasTTFT)
			}
		})
	}
}

// TestScoreCandidatesIsolatesHighErrorAndUnobservedFailingPeers reproduces
// production groups where fast-failing or unobserved-TTFT broken providers
// previously outranked healthy slower peers under TTFT-heavy weights. It
// verifies that degraded probation and unobserved-latency failure penalties
// keep Top-K focused on the healthy provider.
func TestScoreCandidatesIsolatesHighErrorAndUnobservedFailingPeers(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	stats := NewRuntimeStats(func() time.Time { return now })
	weights := policy.ScoreWeights{
		Priority:  5,
		Load:      5,
		Queue:     3,
		ErrorRate: 5,
		TTFT:      10,
	}

	fastTTFT := 2900
	slowTTFT := 15200
	// Provider 101 fails repeatedly after one fast sample; provider 102 fails on
	// every attempt before first token; provider 103 succeeds reliably with higher latency.
	stats.Report(101, true, &fastTTFT)
	for range 8 {
		stats.Report(101, false, nil)
		stats.Report(102, false, nil)
		stats.Report(103, true, &slowTTFT)
	}

	providers := []*ScoreProvider{
		{ID: 101, Priority: 1, Platform: capability.PlatformOpenAI},
		{ID: 102, Priority: 1, Platform: capability.PlatformOpenAI},
		{ID: 103, Priority: 1, Platform: capability.PlatformOpenAI},
	}
	input := ScoreInput{
		TopK:          7,
		PriorityMode:  policy.PriorityModeTieredSpillover,
		BaseWeightSum: weights.BaseWeightSum(),
	}
	candidates, _, _ := ScoreCandidatesWithRanges(providers, nil, stats, weights, input, now)
	require.Len(t, candidates, 3)
	require.Equal(t, CandidatePoolStateDegradedProbation, candidates[0].PoolState)
	require.Equal(t, CandidatePoolStateDegradedProbation, candidates[1].PoolState)
	require.Zero(t, candidates[1].Factors.TTFT)
	require.Equal(t, CandidatePoolStateActive, candidates[2].PoolState)
	require.Greater(t, candidates[2].Score, candidates[0].Score)
	require.Greater(t, candidates[2].Score, candidates[1].Score)

	topK := SelectTopK(candidates, 7)
	require.Len(t, topK, 1)
	require.Equal(t, int64(103), topK[0].Provider.ID)
}

// TestScoreCandidatesDeadbandAndScaleInvariance feeds two relays separated by
// sub-second TTFT jitter across 0.1x, 1x, and 10x scaled weight vectors. It
// verifies that deadband normalization avoids a zero-factor cliff and uniform
// weight scaling leaves Top-K sampling probabilities invariant.
func TestScoreCandidatesDeadbandAndScaleInvariance(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	stats := NewRuntimeStats(func() time.Time { return now })
	ttftFast := 4659
	ttftSlightlySlower := 5102
	stats.Report(201, true, &ttftFast)
	stats.Report(202, true, &ttftSlightlySlower)

	providers := []*ScoreProvider{
		{ID: 201, Priority: 1, Platform: capability.PlatformAnthropic},
		{ID: 202, Priority: 1, Platform: capability.PlatformAnthropic},
	}
	loadMap := map[int64]*ProviderLoadInfo{
		201: {ProviderID: 201, LoadRate: 10},
		202: {ProviderID: 202, LoadRate: 10},
	}

	probForScale := func(scale float64) float64 {
		weights := policy.ScoreWeights{
			Priority:  0.5 * scale,
			Load:      0.5 * scale,
			Queue:     0.3 * scale,
			ErrorRate: 0.5 * scale,
			TTFT:      1.0 * scale,
		}
		candidates, _ := ScoreCandidates(providers, loadMap, stats, weights, ScoreInput{
			PriorityMode:  policy.PriorityModeTieredSpillover,
			BaseWeightSum: weights.BaseWeightSum(),
		}, now)
		require.Len(t, candidates, 2)
		require.Greater(t, candidates[1].Factors.TTFT, 0.7)
		topK := SelectTopK(candidates, 2)
		minScore := min(topK[0].Score, topK[1].Score)
		cushion := SamplingCushion(weights.BaseWeightSum())
		w0 := (topK[0].Score - minScore) + cushion
		w1 := (topK[1].Score - minScore) + cushion
		return w0 / (w0 + w1)
	}

	baseProb := probForScale(1.0)
	scaledUpProb := probForScale(10.0)
	scaledDownProb := probForScale(0.1)
	require.InDelta(t, baseProb, scaledUpProb, 1e-9)
	require.InDelta(t, baseProb, scaledDownProb, 1e-9)
	require.Less(t, baseProb, 0.65)
	require.Greater(t, baseProb, 0.50)
}

// TestRuntimeStatsLazyDecayAndModelScopedTTFT records distinct model latencies
// and repeated upstream errors before advancing a synthetic clock. It verifies
// per-model latency isolation, idle consecutive-failure recovery, and stale
// TTFT freshness regression toward neutral.
func TestRuntimeStatsLazyDecayAndModelScopedTTFT(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	stats := NewRuntimeStats(func() time.Time { return now })

	haikuTTFT := 800
	opusTTFT := 8500
	stats.ReportForModel(301, "claude-haiku-4-5", true, &haikuTTFT)
	stats.ReportForModel(301, "claude-opus-4-6", true, &opusTTFT)
	stats.RecordModelTTFT(301, "anthropic/claude-opus-4-6", &opusTTFT)

	haikuSnap := stats.DecayedFeedbackSnapshot(301, "claude-haiku-4-5", now)
	opusSnap := stats.DecayedFeedbackSnapshotForModels(301, now, "anthropic/claude-opus-4-6", "claude-opus-4-6")
	require.True(t, haikuSnap.ModelScopedTTFT)
	require.True(t, opusSnap.ModelScopedTTFT)
	require.InDelta(t, 800.0, haikuSnap.TTFT, 1e-6)
	require.InDelta(t, 8500.0, opusSnap.TTFT, 1e-6)

	for range 6 {
		stats.Report(302, false, nil)
	}
	stats.Report(303, true, &haikuTTFT)

	providers := []*ScoreProvider{
		{ID: 302, Priority: 1, Platform: capability.PlatformAnthropic},
		{ID: 303, Priority: 1, Platform: capability.PlatformAnthropic},
	}
	weights := policy.ScoreWeights{ErrorRate: 1, TTFT: 1}
	initial, _ := ScoreCandidates(providers, nil, stats, weights, ScoreInput{PriorityMode: policy.PriorityModeTieredSpillover}, now)
	require.Equal(t, CandidatePoolStateDegradedProbation, initial[0].PoolState)

	// After six idle minutes, 302 clears its consecutive failure streak and its
	// decayed error rate drops below 0.35 so it re-enters active probation.
	recoveredNow := now.Add(6 * time.Minute)
	recovered, _ := ScoreCandidates(providers, nil, stats, weights, ScoreInput{PriorityMode: policy.PriorityModeTieredSpillover}, recoveredNow)
	require.Equal(t, CandidatePoolStateActive, recovered[0].PoolState)
	require.Less(t, recovered[0].ErrorRate, degradedErrorRateThreshold)

	// After forty idle minutes, stale TTFT observations regress near neutral 0.5.
	staleNow := now.Add(40 * time.Minute)
	staleSnap := stats.DecayedFeedbackSnapshot(301, "claude-opus-4-6", staleNow)
	require.Less(t, staleSnap.TTFTFreshness, 0.1)
}

// TestScoreCandidatesTieredSpilloverActivatesStandbyOnHighLoadOrDegradation
// evaluates primary and standby priority tiers under low load, physical slot
// saturation with higher LoadFactor, and 90% load. It verifies standby deferral
// during normal headroom, immediate spillover on physical slot exhaustion, and
// BuildScoreSnapshot parity under tiered spillover mode.
func TestScoreCandidatesTieredSpilloverActivatesStandbyOnHighLoadOrDegradation(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	stats := NewRuntimeStats(func() time.Time { return now })
	fastPrimary := 1000
	slowStandby := 9000
	stats.Report(401, true, &fastPrimary)
	stats.Report(402, true, &slowStandby)
	providers := []*ScoreProvider{
		{ID: 401, Priority: 1, MaxConcurrency: 5, Platform: capability.PlatformOpenAI},
		{ID: 402, Priority: 2, MaxConcurrency: 5, Platform: capability.PlatformOpenAI},
	}
	weights := policy.ScoreWeights{Priority: 1, Load: 1, ErrorRate: 1, TTFT: 1}

	lowLoad := map[int64]*ProviderLoadInfo{
		401: {ProviderID: 401, CurrentConcurrency: 2, LoadRate: 20},
		402: {ProviderID: 402, CurrentConcurrency: 0, LoadRate: 0},
	}
	candidates, _ := ScoreCandidates(providers, lowLoad, stats, weights, ScoreInput{PriorityMode: policy.PriorityModeTieredSpillover}, now)
	require.Equal(t, CandidatePoolStateActive, candidates[0].PoolState)
	require.Equal(t, CandidatePoolStateStandbyDeferred, candidates[1].PoolState)
	require.Len(t, SelectTopK(candidates, 5), 1)

	// BuildScoreSnapshot must apply PriorityMode so active-tier TTFT baselines match ScoreCandidates.
	snapshot := BuildScoreSnapshot(providers, lowLoad, stats, &ScoreGroup{PriorityMode: policy.PriorityModeTieredSpillover}, weights, false, nil, now)
	require.InDelta(t, candidates[0].Score, snapshot[401].BaseScore, 1e-9)

	// Physical slot exhaustion (5/5 slots at LoadRate=50 when LoadFactor=10) spills over to Tier 2.
	physicalFull := map[int64]*ProviderLoadInfo{
		401: {ProviderID: 401, CurrentConcurrency: 5, LoadRate: 50},
		402: {ProviderID: 402, CurrentConcurrency: 0, LoadRate: 0},
	}
	physicallySpilled, _ := ScoreCandidates(providers, physicalFull, stats, weights, ScoreInput{PriorityMode: policy.PriorityModeTieredSpillover}, now)
	require.Equal(t, CandidatePoolStateActive, physicallySpilled[0].PoolState)
	require.Equal(t, CandidatePoolStateActive, physicallySpilled[1].PoolState)
	require.Len(t, SelectTopK(physicallySpilled, 5), 2)

	highLoad := map[int64]*ProviderLoadInfo{
		401: {ProviderID: 401, CurrentConcurrency: 4, LoadRate: 90},
		402: {ProviderID: 402, CurrentConcurrency: 0, LoadRate: 10},
	}
	spilled, _ := ScoreCandidates(providers, highLoad, stats, weights, ScoreInput{PriorityMode: policy.PriorityModeTieredSpillover}, now)
	require.Equal(t, CandidatePoolStateActive, spilled[0].PoolState)
	require.Equal(t, CandidatePoolStateActive, spilled[1].PoolState)
	require.Len(t, SelectTopK(spilled, 5), 2)
}

// TestRuntimeStatsCheckpointPersistenceAndWarmRestore exercises coalesced
// background flushes, trailing dirty updates, StopPersistence draining, and
// warm restoration on a restarted RuntimeStats instance. It verifies that
// persisted health and per-model TTFT buckets recover without overwriting
// newer local observations.
func TestRuntimeStatsCheckpointPersistenceAndWarmRestore(t *testing.T) {
	now := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	store := &memoryFeedbackStore{}

	writer := NewRuntimeStats(func() time.Time { return now })
	writer.flushMinInterval = 5 * time.Millisecond
	writer.BindPersistence(store)
	require.NoError(t, writer.StartPersistence(context.Background()))
	opusTTFT := 6400
	writer.ReportForModel(701, "claude-opus-4-6", true, &opusTTFT)
	now = now.Add(2 * time.Second)
	writer.ReportForModel(702, "gpt-5.4", false, nil)
	writer.ReportForModel(702, "gpt-5.4", false, nil)
	writer.WaitFlush()
	require.NoError(t, writer.StopPersistence(context.Background()))
	require.Equal(t, runtimeFeedbackCheckpointTTL, store.lastTTL)

	// Record a newer observation on 703 before StartPersistence so warm restore
	// never overwrites newer local state.
	fastTTFT := 300
	newerNow := now.Add(5 * time.Second)
	newerWriter := NewRuntimeStats(func() time.Time { return now.Add(-time.Minute) })
	newerWriter.BindPersistence(store)
	oldTTFT := 9000
	newerWriter.ReportForModel(703, "gpt-5.4", true, &oldTTFT)
	require.NoError(t, newerWriter.StopPersistence(context.Background()))

	restored := NewRuntimeStats(func() time.Time { return newerNow })
	restored.ReportForModel(703, "gpt-5.4", true, &fastTTFT)
	restored.BindPersistence(store)
	require.NoError(t, restored.StartPersistence(context.Background()))

	snap701 := restored.DecayedFeedbackSnapshot(701, "claude-opus-4-6", newerNow)
	require.True(t, snap701.HasFeedback)
	require.True(t, snap701.HasTTFT)
	require.True(t, snap701.ModelScopedTTFT)
	require.InDelta(t, 6400, snap701.TTFT, 1e-6)

	snap702 := restored.DecayedFeedbackSnapshot(702, "gpt-5.4", newerNow)
	require.True(t, snap702.HasFeedback)
	require.Equal(t, int64(2), snap702.ConsecutiveFailures)
	require.Greater(t, snap702.ErrorRate, 0.3)

	snap703 := restored.DecayedFeedbackSnapshot(703, "gpt-5.4", newerNow)
	require.InDelta(t, 300, snap703.TTFT, 1e-6)
}

// LoadRuntimeFeedback returns a cloned copy of stored provider checkpoints.
func (m *memoryFeedbackStore) LoadRuntimeFeedback(context.Context) (map[int64][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[int64][]byte, len(m.entries))
	for id, raw := range m.entries {
		out[id] = slices.Clone(raw)
	}
	return out, nil
}

// SaveRuntimeFeedback merges supplied provider checkpoints under m.mu.
func (m *memoryFeedbackStore) SaveRuntimeFeedback(_ context.Context, entries map[int64][]byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries == nil {
		m.entries = make(map[int64][]byte, len(entries))
	}
	for id, raw := range entries {
		m.entries[id] = slices.Clone(raw)
	}
	m.lastTTL = ttl
	return nil
}
