package scheduler

import (
	"container/heap"
	"context"
	"encoding/json"
	"hash/fnv"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// scoring.go records provider feedback, applies lazy time decay, persists warm
// checkpoints, partitions healthy and priority tiers, and ranks candidates for
// scale-invariant Top-K sampling.
// Advanced selection ranks eligible metadata using priority, load, queue
// pressure, provider feedback, reset windows, and optional quota observations.
// High-error or consecutive-failure providers enter degraded probation when at
// least one healthy peer exists, while primary priority tiers spill over to
// standby tiers once primary load or physical concurrency saturates.
//
// Provider feedback is shared across groups, with each report carrying the
// request's effective error and TTFT blending coefficients plus normalized
// model latency buckets. Lazy exponential decay ages stale error fractions
// toward zero and stale TTFT preferences toward neutral at read time, while an
// optional external checkpoint store preserves recent feedback across restarts.
// Ranked active Top-K candidates are sampled without replacement using a
// cushion scaled to the effective base weight sum so uniform weight scaling
// leaves selection probabilities invariant.

// Default blending coefficients and pool partition labels classify shared
// runtime feedback updates and candidate ranking pools.
const (
	// DefaultErrorRateAlpha supplies the ordinary error-sample blending
	// coefficient.
	DefaultErrorRateAlpha = 0.2
	// DefaultTTFTAlpha supplies the ordinary nonnegative-TTFT sample blending
	// coefficient.
	DefaultTTFTAlpha = 0.2

	// CandidatePoolStateActive, CandidatePoolStateStandbyDeferred, and
	// CandidatePoolStateDegradedProbation classify each candidate's partition
	// before Top-K sampling.
	CandidatePoolStateActive            = "active"             // eligible for regular Top-K sampling
	CandidatePoolStateStandbyDeferred   = "standby_deferred"   // standby priority tier awaiting spillover
	CandidatePoolStateDegradedProbation = "degraded_probation" // unhealthy candidate deferred behind healthy peers

	// Lazy decay intervals, degradation thresholds, spillover limits, and bounded
	// model capacity control health isolation and latency normalization.
	errorDecayGraceWindow           = 15 * time.Second
	errorDecayHalfLifeSeconds       = 180.0
	consecutiveFailureResetIdle     = 5 * time.Minute
	ttftFreshnessGraceWindow        = 30 * time.Second
	ttftFreshnessHalfLifeSeconds    = 600.0
	degradedErrorRateThreshold      = 0.35
	degradedMinErrorSamples         = 3
	degradedConsecutiveFailures     = 3
	fastSwitchErrorRateThreshold    = 0.25
	fastSwitchConsecutiveFailures   = 2
	unobservedTTFTPenaltyErrorRate  = 0.20
	unobservedTTFTPenaltyMinSamples = 3
	ttftDeadbandMinSpanMs           = 1500.0
	ttftDeadbandRelativeRatio       = 0.40
	priorityTierSpilloverLoadRate   = 85
	samplingCushionRatio            = 0.25
	maxModelTTFTEntries             = 4096

	// Checkpoint expiration, minimum coalesce intervals, and bounded I/O timeouts
	// govern optional external feedback persistence.
	runtimeFeedbackCheckpointTTL    = 15 * time.Minute
	runtimeFeedbackFlushMinInterval = time.Second
	runtimeFeedbackStoreTimeout     = 500 * time.Millisecond
)

// RuntimeFeedbackStore persists and restores provider-keyed runtime feedback
// checkpoints across process restarts without blocking request selection.
type RuntimeFeedbackStore interface {
	// LoadRuntimeFeedback reads serialized provider feedback payloads keyed by
	// persistent provider ID. Implementations skip malformed keys and return nil
	// map storage when no checkpoint state exists or when the read fails.
	LoadRuntimeFeedback(ctx context.Context) (map[int64][]byte, error)
	// SaveRuntimeFeedback writes updated provider feedback payloads and refreshes
	// the shared checkpoint expiration window when ttl is positive. Empty inputs
	// return nil without modifying stored checkpoints.
	SaveRuntimeFeedback(ctx context.Context, entries map[int64][]byte, ttl time.Duration) error
}

// RuntimeStats retains provider feedback shared by advanced groups, bounded
// per-model latency buckets, and optional asynchronous checkpoint persistence.
// Atomic fields permit concurrent provider reports while modelTTFTMu guards the
// bounded model-specific latency map.
type RuntimeStats struct {
	// now is called directly when Report records observation times. Callers
	// supply a clock safe for concurrent use because provider reports can
	// sample this shared callback simultaneously.
	now func() time.Time // optional feedback observation clock
	// providers retains shared statistic pointers by provider ID. loadOrCreate
	// initializes their baseline before publication, and later reports change
	// each record's atomic measurements independently.
	providers     sync.Map     // provider-indexed atomic feedback records
	providerCount atomic.Int64 // published provider statistic count
	switchCount   atomic.Int64 // reported provider switch count
	// modelTTFTMu serializes reads, updates, and oldest-entry eviction on
	// modelTTFT so model-specific latency tracking stays bounded in memory.
	modelTTFTMu sync.RWMutex                      // guards modelTTFT map access
	modelTTFT   map[modelTTFTKey]*modelTTFTRecord // bounded provider-model TTFT observations
	// storeMu coordinates store, dirtySet, lastFlushNano, flushMinInterval,
	// flushRunning, flushDone, stopCh, and stopped so a single background worker
	// coalesces dirty checkpoints without losing trailing updates or racing stop.
	storeMu          sync.Mutex           // guards checkpoint persistence state
	store            RuntimeFeedbackStore // optional warm-restart checkpoint store
	dirtySet         map[int64]struct{}   // provider IDs awaiting checkpoint write
	lastFlushNano    int64                // Unix nanoseconds
	flushMinInterval time.Duration        // optional test override for coalesce delay
	flushRunning     bool                 // active single-flight flush worker flag
	flushDone        chan struct{}        // closed when active flush worker exits
	stopCh           chan struct{}        // closed to interrupt coalesce wait on stop
	stopped          bool                 // suppresses new background flushes on stop
}

// runtimeProviderCheckpoint serializes one provider's EWMA health, latency,
// and model-scoped TTFT buckets for Redis warm-restart persistence.
type runtimeProviderCheckpoint struct {
	ErrorRateEWMA         float64                               `json:"error_rate_ewma"`          // stored error fraction
	ErrorSamples          int64                                 `json:"error_samples"`            // recorded outcome sample count
	ConsecutiveFailures   int64                                 `json:"consecutive_failures"`     // consecutive failed outcome count
	TTFTMs                *float64                              `json:"ttft_ms,omitempty"`        // milliseconds
	TTFTSamples           int64                                 `json:"ttft_samples,omitempty"`   // nonnegative TTFT sample count
	LastObservedUnixNano  int64                                 `json:"last_observed_unix_nano"`  // Unix nanoseconds
	LastTTFTObservedNanos int64                                 `json:"last_ttft_observed_nanos"` // Unix nanoseconds
	Models                map[string]runtimeModelTTFTCheckpoint `json:"models,omitempty"`         // normalized model TTFT buckets
}

// runtimeModelTTFTCheckpoint serializes one provider-model latency bucket.
type runtimeModelTTFTCheckpoint struct {
	EWMA             float64 `json:"ewma"`               // milliseconds
	Samples          int64   `json:"samples"`            // recorded nonnegative sample count
	LastObservedNano int64   `json:"last_observed_nano"` // Unix nanoseconds
}

// modelTTFTKey indexes latency observations by persistent provider ID and
// lowercase normalized model name.
type modelTTFTKey struct {
	providerID int64  // persistent provider record identifier
	model      string // lowercase normalized model identifier
}

// modelTTFTRecord stores one provider-model pair's EWMA latency, sample count,
// and latest observation timestamp under RuntimeStats.modelTTFTMu.
type modelTTFTRecord struct {
	ewma             float64 // blended TTFT milliseconds
	samples          int64   // recorded nonnegative sample count
	lastObservedNano int64   // Unix nanoseconds
}

// FeedbackConfig selects independent error and TTFT blending coefficients for
// provider outcome reports.
type FeedbackConfig = policy.FeedbackConfig

// advancedProviderRuntimeStat stores one provider's atomic EWMA values and
// independent observation metadata.
type advancedProviderRuntimeStat struct {
	// errorRateEWMABits starts at zero and ttftEWMABits starts with NaN until
	// a nonnegative latency arrives. errorSamples, consecutiveFailures,
	// ttftSamples, lastObservedUnixNano, and lastTTFTObservedNanos are updated
	// independently after their corresponding value updates.
	errorRateEWMABits     atomic.Uint64 // float64 error fraction encoding
	ttftEWMABits          atomic.Uint64 // float64 TTFT millisecond encoding
	errorSamples          atomic.Int64  // recorded outcome sample count
	consecutiveFailures   atomic.Int64  // consecutive failed outcome streak
	ttftSamples           atomic.Int64  // nonnegative TTFT sample count
	lastObservedUnixNano  atomic.Int64  // Unix nanoseconds
	lastTTFTObservedNanos atomic.Int64  // Unix nanoseconds
}

// FeedbackSnapshot contains sampled provider feedback and separately read
// observation counts, decay factors, and timestamps.
type FeedbackSnapshot struct {
	// HasFeedback reports that a statistic record was found. During concurrent
	// first publication it can be true before the first sample count or
	// timestamp becomes visible.
	HasFeedback         bool    // stored feedback record presence
	ErrorRate           float64 // effective or raw error fraction
	RawErrorRate        float64 // undecayed stored error fraction
	ErrorSamples        int64   // sampled outcome observation count
	ConsecutiveFailures int64   // consecutive failed outcome count
	// TTFT, HasTTFT, TTFTSamples, TTFTFreshness, and ModelScopedTTFT
	// distinguish a recorded latency value, its model scope, and its recency
	// weight from missing latency. LastObservedAt and LastTTFTAt are separate
	// UTC copies when their recorded Unix-nanosecond values are positive.
	TTFT            float64    // milliseconds
	HasTTFT         bool       // populated TTFT observation flag
	TTFTSamples     int64      // sampled nonnegative latency count
	TTFTFreshness   float64    // recency weight from zero to one
	ModelScopedTTFT bool       // model-specific latency bucket matched
	LastObservedAt  *time.Time // optional sampled outcome timestamp
	LastTTFTAt      *time.Time // optional sampled latency timestamp
}

// CandidateScore associates eligible metadata and borrowed load observations
// with computed ranking, partition state, and feedback values.
type CandidateScore struct {
	// Provider remains borrowed from the eligible input pool. Ranking and
	// sampling reorder candidate values while callers keep this metadata
	// stable during scoring, ranking, and sampling.
	Provider *ScoreProvider // borrowed eligible provider metadata
	// LoadInfo retains a supplied observation or a new record containing only
	// ProviderID when data is missing. LoadKnown determines whether its fields
	// contribute measured load and queue factors.
	LoadInfo  *ProviderLoadInfo // borrowed or neutral load data
	LoadKnown bool              // confirmed load observation presence
	// Score equals BaseScore plus StickyBonus. StickyBonus combines
	// PreviousBonus and SessionStickyBonus after HealthMultiplier scales raw
	// weighted contributions; PoolState records active or deferred tier status.
	Score              float64          // base score plus affinity
	BaseScore          float64          // health-scaled weighted factor sum
	StickyBonus        float64          // combined health-scaled affinity bonuses
	PreviousBonus      float64          // previous-response affinity contribution
	SessionStickyBonus float64          // session affinity contribution value
	HealthMultiplier   float64          // quadratic health factor applied to score
	PoolState          string           // active, standby_deferred, or degraded_probation
	Priority           int              // numeric provider priority observation
	ErrorRate          float64          // provider error fraction observation
	TTFT               float64          // milliseconds
	HasTTFT            bool             // populated latency observation flag
	HasFeedback        bool             // stored feedback record presence
	Feedback           FeedbackSnapshot // independently sampled feedback details
	Factors            CandidateFactors // computed normalized scoring preferences
}

// CandidateFactors records individual preference factors used for scoring and
// administrative explanations.
type CandidateFactors struct {
	Priority      float64 // normalized numeric priority preference
	Load          float64 // normalized provider load preference
	Queue         float64 // normalized waiting count preference
	ErrorRate     float64 // normalized error health preference
	TTFT          float64 // normalized observed latency preference
	Reset         float64 // normalized active reset preference
	QuotaHeadroom float64 // normalized quota headroom preference
}

// ScoreRanges records the eligible pool extrema used to normalize comparable
// scheduling observations.
type ScoreRanges struct {
	// MinPriority and MaxPriority span every eligible candidate's priority.
	// Equal endpoints give full priority preference; a span representable as
	// int favors smaller priorities when ScoreCandidatesWithRanges normalizes
	// the differences.
	MinPriority int // smallest numeric provider priority
	MaxPriority int // largest numeric provider priority
	MaxWaiting  int // queue denominator lower-bounded by one
	// MinTTFT, MaxTTFT, and HasTTFTSample describe nonnegative latency samples
	// together. Missing or equal ranges leave the latency factor neutral,
	// including candidates without a latency sample.
	MinTTFT       float64 // milliseconds
	MaxTTFT       float64 // milliseconds
	HasTTFTSample bool    // measured latency range presence
	// MinResetRemaining, MaxResetRemaining, and HasResetSample describe future
	// window ends when reset weight is positive. An equal observed range gives
	// active-window candidates full reset preference; missing windows remain
	// neutral.
	MinResetRemaining float64 // seconds
	MaxResetRemaining float64 // seconds
	HasResetSample    bool    // future reset range presence
}

// candidateHeap retains Top-K peers with the least-preferred candidate at its
// root.
type candidateHeap []CandidateScore

// ScoreInput supplies request affinity, seed context, and optional platform
// quota observations.
type ScoreInput struct {
	// Now supplies entropy for selection seeds when affinity is absent or the
	// hash mix is zero. Nil selects time.Now; scoring's observation instant is
	// passed separately.
	Now func() time.Time // optional selection seed clock
	// GroupID, SessionHash, PreviousResponseID, and RequestedModel supply the
	// sampling seed context. SelectionSeed trims text and skips empty values,
	// while a nil GroupID contributes no decimal group text.
	GroupID            *int64 // optional seed namespace identifier
	SessionHash        string // session affinity seed text
	PreviousResponseID string // previous-response seed text
	RequestedModel     string // requested model seed text
	RoutingModel       string // group-mapped model lookup text
	// StickyProviderID and StickyPreviousProviderID contribute bonuses when
	// StickyWeighted is enabled and the IDs are positive. The same matched
	// provider can receive both affinity contributions in its final score.
	StickyProviderID         int64 // session-affinity provider identifier
	StickyPreviousProviderID int64 // previous-response affinity provider identifier
	StickyWeighted           bool  // enable provider affinity bonuses
	// TopK limits the ranked sample in BuildSelectionOrder. Nonpositive values
	// select one, while values above the pool size retain every candidate.
	TopK int // requested candidate sample size
	// PriorityMode selects tiered priority spillover when set to
	// policy.PriorityModeTieredSpillover. Empty or weighted text scores all
	// healthy priority levels together.
	PriorityMode string // priority tiering strategy
	// BaseWeightSum supplies the sum of active base factor weights so
	// BuildWeightedSelectionOrder scales its positive sampling cushion
	// proportionally. Nonpositive or nonfinite values fall back to one.
	BaseWeightSum float64 // effective base weight sum
	// QuotaHeadroomFactor supplies platform quota preference. The scorer calls
	// it synchronously for each candidate when quota weight is positive, using
	// borrowed metadata and the supplied observation time. Nil uses one-half;
	// callers return finite values because NaN passes through Clamp01.
	// optional platform quota factor
	QuotaHeadroomFactor func(*ScoreProvider, time.Time) float64
}

// SelectionRNG stores a per-selection xorshift generator whose calls mutate
// its state.
type SelectionRNG struct {
	// state is initialized by NewSelectionRNG with a nonzero seed. Callers
	// serialize access to one generator; a zero-value generator's
	// uninitialized state produces zeros.
	state uint64 // current pseudorandom generator state
}

// ScoreSnapshot contains baseline and hypothetical affinity display values for
// administrative provider lists.
type ScoreSnapshot struct {
	BaseScore   float64 // ordinary candidate score value
	StickyScore float64 // hypothetical affinity score value
	// StickyScoreInfinity marks hard affinity when weighted stickiness is
	// disabled. ProvidersView.vue displays positive infinity from this flag
	// while StickyScore retains its zero value.
	StickyScoreInfinity   bool // hard-affinity display infinity flag
	StickyWeightedEnabled bool // effective weighted affinity switch
}

// ScoreProvider contains credential-free provider metadata borrowed for
// ranking and quota-factor callbacks.
type ScoreProvider struct {
	Name string // configured provider display name
	// ProjectionID associates metadata with execution records for
	// PlatformSelector and DiagnosticService quota callbacks. Those adapters
	// assign it within one invocation; pointer-keyed callbacks can leave it
	// zero.
	ProjectionID   uint64 // request execution-record association
	ID             int64  // persistent provider record identifier
	Platform       string // upstream provider platform identifier
	Priority       int    // global numeric provider priority
	MaxConcurrency int    // physical concurrency slot limit
	FeedbackModel  string // provider-resolved model feedback key
	// SessionWindowEnd is a borrowed time pointer consulted when reset scoring
	// is enabled. A missing or expired value leaves that provider's reset
	// factor neutral.
	SessionWindowEnd *time.Time // optional active reset observation
}

// ScoreGroup carries group-level priority partitioning settings into
// administrative score snapshot calculations.
type ScoreGroup struct {
	PriorityMode string // resolved group priority pool strategy
}

// NormalizeFeedbackConfig returns usable independent EWMA coefficients through
// the shared policy rules. Invalid or absent error and TTFT coefficients
// select their defaults separately so one valid factor can remain effective.
func NormalizeFeedbackConfig(value FeedbackConfig) FeedbackConfig {
	return policy.NormalizeFeedback(value)
}

// NewRuntimeStats constructs empty provider feedback using an optional
// observation clock. Nil clock uses time.Now, and the returned instance is
// shared by the advanced selectors whose reports update each provider's
// observations.
func NewRuntimeStats(now func() time.Time) *RuntimeStats {
	return &RuntimeStats{now: now}
}

// ReportSwitch increments this runtime's provider-switch observation when the
// receiver exists. A nil receiver skips the counter, allowing the owning
// selector to invoke optional runtime feedback consistently alongside its
// separate selection metrics.
func (s *RuntimeStats) ReportSwitch() {
	if s != nil {
		s.switchCount.Add(1)
	}
}

// loadOrCreate returns a shared provider statistic or publishes its
// initialized baseline. Concurrent callers use LoadOrStore so one published
// pointer determines subsequent reports and the provider count advances for
// that publication.
//
// Error rate begins at zero while latency begins at a NaN sentinel, allowing
// the first nonnegative latency to install its value directly. If an existing
// entry has an unexpected type, the method returns its fresh local statistic
// without replacing that entry or counting another provider. Normal reports
// supply positive IDs before reaching this helper.
func (s *RuntimeStats) loadOrCreate(providerID int64) *advancedProviderRuntimeStat {
	if value, ok := s.providers.Load(providerID); ok {
		stat, _ := value.(*advancedProviderRuntimeStat)
		if stat != nil {
			return stat
		}
	}

	stat := &advancedProviderRuntimeStat{}
	// A provider with no errors starts fully healthy, while latency has no
	// sample yet. Initialize both baselines before LoadOrStore exposes this
	// record to competing reports.
	stat.errorRateEWMABits.Store(math.Float64bits(0))
	stat.ttftEWMABits.Store(math.Float64bits(math.NaN()))
	actual, loaded := s.providers.LoadOrStore(providerID, stat)
	if !loaded {
		s.providerCount.Add(1)
		return stat
	}
	existing, _ := actual.(*advancedProviderRuntimeStat)
	if existing != nil {
		return existing
	}
	// An unexpected stored type supplies no usable shared record. Return the
	// initialized local statistic here while retaining the existing map entry
	// and its publication count.
	return stat
}

// updateAdvancedSchedulerEWMA blends one sample into an atomically encoded
// float value. Callers provide a nonnil initialized target, finite sample, and
// usable blending coefficient; the calculation keeps the old value's remaining
// contribution beside the new sample.
//
// A concurrent report can publish between reading the old bits and attempting
// replacement. CompareAndSwap determines which calculated update wins, and a
// losing caller reads the new current bits before recalculating its own
// sample. This retry applies both reports through successive blends, while
// sample counts and timestamps remain separate work in Report.
func updateAdvancedSchedulerEWMA(target *atomic.Uint64, sample float64, alpha float64) {
	// A competing report can replace the observed value between read and
	// update. Retry the blend from its newly published bits so this sample
	// does not overwrite another update.
	for {
		oldBits := target.Load()
		oldValue := math.Float64frombits(oldBits)
		newValue := alpha*sample + (1-alpha)*oldValue
		if target.CompareAndSwap(oldBits, math.Float64bits(newValue)) {
			return
		}
	}
}

// Report records one provider outcome and an optional nonnegative TTFT
// latency without model-specific latency bucketing. Nil receiver or
// nonpositive provider ID skips the report, and the first optional feedback
// configuration supplies independently normalized blending factors.
func (s *RuntimeStats) Report(providerID int64, success bool, ttftMs *int, feedback ...FeedbackConfig) {
	s.ReportForModel(providerID, "", success, ttftMs, feedback...)
}

// ReportForModel records one provider outcome, updates the consecutive failure
// streak, and blends nonnegative TTFT into both provider-wide and optional
// model-scoped latency buckets. Nil receiver or nonpositive provider ID skips
// the report, and absent feedback configuration uses the scheduler defaults.
//
// Error updates blend from the zero baseline, reset consecutiveFailures on
// success, and increment consecutiveFailures on failure. Latency uses a NaN
// sentinel so its first recorded sample is installed directly before later
// samples are blended. Nonempty normalized model text also updates a bounded
// provider-model latency table, evicting the oldest entry when full so fast
// lightweight models cannot permanently mask slow reasoning models.
func (s *RuntimeStats) ReportForModel(providerID int64, model string, success bool, ttftMs *int, feedback ...FeedbackConfig) {
	if s == nil || providerID <= 0 {
		return
	}
	feedbackConfig := FeedbackConfig{
		ErrorRateAlpha: DefaultErrorRateAlpha,
		TtftAlpha:      DefaultTTFTAlpha,
	}
	if len(feedback) > 0 {
		feedbackConfig = NormalizeFeedbackConfig(feedback[0])
	}
	stat := s.loadOrCreate(providerID)
	observedNano := s.nowTime().UnixNano()

	errorSample := 1.0
	if success {
		errorSample = 0.0
	}
	// Outcome metadata follows its value update, and the timestamp is stored
	// as Unix nanoseconds for later UTC reconstruction. Separate atomic writes
	// let snapshots see the new value before this count or timestamp.
	updateAdvancedSchedulerEWMA(&stat.errorRateEWMABits, errorSample, feedbackConfig.ErrorRateAlpha)
	stat.errorSamples.Add(1)
	if success {
		stat.consecutiveFailures.Store(0)
	} else {
		stat.consecutiveFailures.Add(1)
	}
	stat.lastObservedUnixNano.Store(observedNano)

	if ttftMs != nil && *ttftMs >= 0 {
		ttft := float64(*ttftMs)
		ttftBits := math.Float64bits(ttft)
		// Install the first recorded latency directly because averaging from
		// NaN would retain an unusable value. Later competing samples blend
		// from the successful current value.
		for {
			oldBits := stat.ttftEWMABits.Load()
			oldValue := math.Float64frombits(oldBits)
			if math.IsNaN(oldValue) {
				if stat.ttftEWMABits.CompareAndSwap(oldBits, ttftBits) {
					stat.ttftSamples.Add(1)
					stat.lastTTFTObservedNanos.Store(observedNano)
					break
				}
				continue
			}
			newValue := feedbackConfig.TtftAlpha*ttft + (1-feedbackConfig.TtftAlpha)*oldValue
			if stat.ttftEWMABits.CompareAndSwap(oldBits, math.Float64bits(newValue)) {
				stat.ttftSamples.Add(1)
				stat.lastTTFTObservedNanos.Store(observedNano)
				break
			}
		}
		if normalizedModel := normalizeFeedbackModel(model); normalizedModel != "" {
			s.recordModelTTFT(providerID, normalizedModel, ttft, feedbackConfig.TtftAlpha, observedNano)
		}
	}
	s.scheduleAsyncFlush(providerID, observedNano)
}

// RecordModelTTFT records one nonnegative latency observation under an
// additional model alias without advancing provider-wide outcome or latency
// sample counters. Callers invoke this after ReportForModel when group or
// provider model mappings translate client model names into distinct upstream
// identifiers.
func (s *RuntimeStats) RecordModelTTFT(providerID int64, model string, ttftMs *int, feedback ...FeedbackConfig) {
	if s == nil || providerID <= 0 || ttftMs == nil || *ttftMs < 0 {
		return
	}
	normalizedModel := normalizeFeedbackModel(model)
	if normalizedModel == "" {
		return
	}
	feedbackConfig := FeedbackConfig{
		ErrorRateAlpha: DefaultErrorRateAlpha,
		TtftAlpha:      DefaultTTFTAlpha,
	}
	if len(feedback) > 0 {
		feedbackConfig = NormalizeFeedbackConfig(feedback[0])
	}
	observedNano := s.nowTime().UnixNano()
	s.recordModelTTFT(providerID, normalizedModel, float64(*ttftMs), feedbackConfig.TtftAlpha, observedNano)
	s.scheduleAsyncFlush(providerID, observedNano)
}

// BindPersistence attaches an optional warm-restart checkpoint store in memory
// without performing network I/O during dependency wiring. Callers invoke
// StartPersistence during service startup to load prior checkpoints and
// StopPersistence during shutdown to drain pending updates.
func (s *RuntimeStats) BindPersistence(store RuntimeFeedbackStore) {
	if s == nil {
		return
	}
	s.storeMu.Lock()
	defer s.storeMu.Unlock()
	s.store = store
	if store != nil {
		if s.dirtySet == nil {
			s.dirtySet = make(map[int64]struct{}, 16)
		}
		if s.stopCh == nil || s.stopped {
			s.stopCh = make(chan struct{})
		}
		s.stopped = false
	}
}

// StartPersistence loads recent provider health and model latency checkpoints
// from the bound store using a bounded timeout when ctx carries no deadline.
// Nil receivers or unbound stores return nil without external reads.
func (s *RuntimeStats) StartPersistence(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, runtimeFeedbackStoreTimeout)
		defer cancel()
	}
	return s.RestoreFromStore(ctx)
}

// StopPersistence halts background coalesce timers, waits for any in-flight
// worker to finish, and performs one final synchronous checkpoint flush before
// storage clients close. Nil receivers return nil immediately.
//
// Closing stopCh under storeMu wakes a sleeping coalesce timer without racing
// concurrent ReportForModel calls, which observe stopped and record dirty IDs
// without launching new background goroutines. Once the active worker closes
// flushDone, the final FlushToStore writes any remaining dirty provider entries
// under the supplied shutdown context.
func (s *RuntimeStats) StopPersistence(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.storeMu.Lock()
	if !s.stopped {
		s.stopped = true
		if s.stopCh != nil {
			// Signal any sleeping coalesce timer to abort early so shutdown
			// drains immediately instead of waiting out the full 1s window.
			close(s.stopCh)
		}
	}
	running := s.flushRunning
	done := s.flushDone
	s.storeMu.Unlock()

	if running && done != nil {
		<-done
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, runtimeFeedbackStoreTimeout)
		defer cancel()
	}
	return s.FlushToStore(ctx)
}

// RestoreFromStore merges recent provider and model latency checkpoints from
// the bound store without overwriting newer local observations. Nil receivers
// or unbound stores return nil, while load errors propagate to the caller.
//
// Entries older than runtimeFeedbackCheckpointTTL or corrupted JSON payloads
// are skipped individually so one malformed provider field cannot block warm
// recovery for healthy peers. Local atomic records with a newer observation
// timestamp retain their live state while older or empty records adopt the
// checkpoint baseline.
func (s *RuntimeStats) RestoreFromStore(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.storeMu.Lock()
	store := s.store
	s.storeMu.Unlock()
	if store == nil {
		return nil
	}
	rawEntries, err := store.LoadRuntimeFeedback(ctx)
	if err != nil || len(rawEntries) == 0 {
		return err
	}
	cutoffNano := s.nowTime().Add(-runtimeFeedbackCheckpointTTL).UnixNano()
	for providerID, payload := range rawEntries {
		if providerID <= 0 || len(payload) == 0 {
			continue
		}
		var cp runtimeProviderCheckpoint
		if json.Unmarshal(payload, &cp) != nil {
			// Skip unreadable per-provider JSON entries so partial hash
			// corruption never prevents other warm checkpoints from loading.
			continue
		}
		if cp.LastObservedUnixNano <= 0 || (cutoffNano > 0 && cp.LastObservedUnixNano < cutoffNano) {
			continue
		}
		stat := s.loadOrCreate(providerID)
		if stat.lastObservedUnixNano.Load() < cp.LastObservedUnixNano {
			stat.errorRateEWMABits.Store(math.Float64bits(Clamp01(cp.ErrorRateEWMA)))
			if cp.ErrorSamples > 0 {
				stat.errorSamples.Store(cp.ErrorSamples)
			}
			if cp.ConsecutiveFailures >= 0 {
				stat.consecutiveFailures.Store(cp.ConsecutiveFailures)
			}
			stat.lastObservedUnixNano.Store(cp.LastObservedUnixNano)
			if cp.TTFTMs != nil && *cp.TTFTMs >= 0 && !math.IsNaN(*cp.TTFTMs) && !math.IsInf(*cp.TTFTMs, 0) {
				stat.ttftEWMABits.Store(math.Float64bits(*cp.TTFTMs))
				stat.ttftSamples.Store(cp.TTFTSamples)
				stat.lastTTFTObservedNanos.Store(cp.LastTTFTObservedNanos)
			}
		}
		if len(cp.Models) > 0 {
			s.restoreModelTTFTBuckets(providerID, cp.Models, cutoffNano)
		}
	}
	return nil
}

// restoreModelTTFTBuckets merges model-scoped latency entries for providerID
// while enforcing maxModelTTFTEntries and recency ordering. Expired or
// nonfinite bucket payloads are ignored, and older local entries are updated
// in place under modelTTFTMu.
func (s *RuntimeStats) restoreModelTTFTBuckets(providerID int64, models map[string]runtimeModelTTFTCheckpoint, cutoffNano int64) {
	s.modelTTFTMu.Lock()
	defer s.modelTTFTMu.Unlock()
	if s.modelTTFT == nil {
		s.modelTTFT = make(map[modelTTFTKey]*modelTTFTRecord, min(len(models), maxModelTTFTEntries))
	}
	for rawModel, entry := range models {
		normalized := normalizeFeedbackModel(rawModel)
		if normalized == "" || entry.Samples <= 0 || entry.EWMA < 0 || math.IsNaN(entry.EWMA) || math.IsInf(entry.EWMA, 0) {
			continue
		}
		if entry.LastObservedNano <= 0 || (cutoffNano > 0 && entry.LastObservedNano < cutoffNano) {
			continue
		}
		key := modelTTFTKey{providerID: providerID, model: normalized}
		if existing, ok := s.modelTTFT[key]; ok {
			if existing.lastObservedNano < entry.LastObservedNano {
				existing.ewma = entry.EWMA
				existing.samples = entry.Samples
				existing.lastObservedNano = entry.LastObservedNano
			}
			continue
		}
		if len(s.modelTTFT) >= maxModelTTFTEntries {
			var oldestKey modelTTFTKey
			var hasOldest bool
			var oldestNano int64
			for candidateKey, record := range s.modelTTFT {
				if !hasOldest || record.lastObservedNano < oldestNano {
					oldestKey = candidateKey
					oldestNano = record.lastObservedNano
					hasOldest = true
				}
			}
			if hasOldest && oldestNano < entry.LastObservedNano {
				delete(s.modelTTFT, oldestKey)
			} else if hasOldest {
				continue
			}
		}
		s.modelTTFT[key] = &modelTTFTRecord{
			ewma:             entry.EWMA,
			samples:          entry.Samples,
			lastObservedNano: entry.LastObservedNano,
		}
	}
}

// FlushToStore snapshots and writes dirty provider feedback checkpoints to the
// bound store. Failed writes re-insert snapshotted provider IDs into dirtySet
// so the next report or shutdown flush retries them.
func (s *RuntimeStats) FlushToStore(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.storeMu.Lock()
	store := s.store
	if store == nil || len(s.dirtySet) == 0 {
		s.storeMu.Unlock()
		return nil
	}
	dirtyIDs := make([]int64, 0, len(s.dirtySet))
	for id := range s.dirtySet {
		if id > 0 {
			dirtyIDs = append(dirtyIDs, id)
		}
		delete(s.dirtySet, id)
	}
	s.lastFlushNano = s.nowTime().UnixNano()
	s.storeMu.Unlock()

	if len(dirtyIDs) == 0 {
		return nil
	}
	entries := make(map[int64][]byte, len(dirtyIDs))
	for _, id := range dirtyIDs {
		if encoded, ok := s.encodeProviderCheckpoint(id); ok {
			entries[id] = encoded
		}
	}
	if len(entries) == 0 {
		return nil
	}
	if err := store.SaveRuntimeFeedback(ctx, entries, runtimeFeedbackCheckpointTTL); err != nil {
		// Re-queue failed provider checkpoints under storeMu so transient Redis
		// errors retry on the next report cycle or shutdown drain.
		s.storeMu.Lock()
		if s.dirtySet == nil {
			s.dirtySet = make(map[int64]struct{}, len(entries))
		}
		for id := range entries {
			s.dirtySet[id] = struct{}{}
		}
		s.storeMu.Unlock()
		return err
	}
	return nil
}

// WaitFlush blocks until any active background checkpoint worker finishes its
// coalesced write cycle. Safe for concurrent callers because completion uses a
// closed channel snapshot protected by storeMu rather than a reused WaitGroup.
func (s *RuntimeStats) WaitFlush() {
	if s == nil {
		return
	}
	s.storeMu.Lock()
	running := s.flushRunning
	done := s.flushDone
	s.storeMu.Unlock()
	if running && done != nil {
		<-done
	}
}

// scheduleAsyncFlush marks providerID dirty and starts at most one single-flight
// background worker when an external checkpoint store is active. Reports
// arriving during an active write remain queued in dirtySet for the worker's
// trailing coalesce pass.
func (s *RuntimeStats) scheduleAsyncFlush(providerID int64, _ int64) {
	s.storeMu.Lock()
	if s.store == nil || s.stopped {
		s.storeMu.Unlock()
		return
	}
	if s.dirtySet == nil {
		s.dirtySet = make(map[int64]struct{}, 16)
	}
	s.dirtySet[providerID] = struct{}{}
	if s.flushRunning {
		s.storeMu.Unlock()
		return
	}
	if s.stopCh == nil {
		s.stopCh = make(chan struct{})
	}
	s.flushRunning = true
	done := make(chan struct{})
	s.flushDone = done
	stopCh := s.stopCh
	s.storeMu.Unlock()

	// Run one background worker per dirty burst so request completion never
	// blocks on Redis network writes while trailing updates still flush.
	go s.runFlushLoop(stopCh, done)
}

// runFlushLoop drains dirty provider checkpoints in coalesced batches until no
// pending updates remain or StopPersistence cancels the loop. Closing done on
// return unblocks concurrent WaitFlush and StopPersistence callers.
//
// Consecutive flushes wait at least runtimeFeedbackFlushMinInterval (or
// flushMinInterval in tests) so high-QPS traffic bursts coalesce into one Redis
// pipeline per second. Updates recorded while SaveRuntimeFeedback is in flight
// stay in dirtySet and trigger a trailing iteration before flushRunning clears;
// store errors exit the loop so failed backends do not spin.
func (s *RuntimeStats) runFlushLoop(stopCh <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		s.storeMu.Lock()
		if s.stopped || s.store == nil || len(s.dirtySet) == 0 {
			s.flushRunning = false
			s.storeMu.Unlock()
			return
		}
		minInterval := s.flushMinInterval
		if minInterval <= 0 {
			minInterval = runtimeFeedbackFlushMinInterval
		}
		var wait time.Duration
		if s.lastFlushNano > 0 {
			elapsed := max(int64(0), s.nowTime().UnixNano()-s.lastFlushNano)
			if elapsed < int64(minInterval) {
				wait = minInterval - time.Duration(elapsed)
			}
		}
		s.storeMu.Unlock()

		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-stopCh:
				timer.Stop()
				s.storeMu.Lock()
				s.flushRunning = false
				s.storeMu.Unlock()
				return
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), runtimeFeedbackStoreTimeout)
		err := s.FlushToStore(ctx)
		cancel()
		if err != nil {
			// Leave re-queued dirty IDs for the next report or StopPersistence
			// rather than retrying in a tight background loop during outages.
			s.storeMu.Lock()
			s.flushRunning = false
			s.storeMu.Unlock()
			return
		}
	}
}

// encodeProviderCheckpoint snapshots one provider's atomic feedback and
// model-scoped TTFT records into JSON bytes. Missing provider entries or
// unencodable values return false so callers omit unusable checkpoints.
func (s *RuntimeStats) encodeProviderCheckpoint(providerID int64) ([]byte, bool) {
	value, ok := s.providers.Load(providerID)
	if !ok {
		return nil, false
	}
	stat, _ := value.(*advancedProviderRuntimeStat)
	if stat == nil {
		return nil, false
	}
	cp := runtimeProviderCheckpoint{
		ErrorRateEWMA:         Clamp01(math.Float64frombits(stat.errorRateEWMABits.Load())),
		ErrorSamples:          stat.errorSamples.Load(),
		ConsecutiveFailures:   stat.consecutiveFailures.Load(),
		LastObservedUnixNano:  stat.lastObservedUnixNano.Load(),
		LastTTFTObservedNanos: stat.lastTTFTObservedNanos.Load(),
	}
	if ttftValue := math.Float64frombits(stat.ttftEWMABits.Load()); !math.IsNaN(ttftValue) && !math.IsInf(ttftValue, 0) && ttftValue >= 0 {
		cp.TTFTMs = &ttftValue
		cp.TTFTSamples = stat.ttftSamples.Load()
	}
	s.modelTTFTMu.RLock()
	for key, record := range s.modelTTFT {
		if key.providerID != providerID || record == nil {
			continue
		}
		if cp.Models == nil {
			cp.Models = make(map[string]runtimeModelTTFTCheckpoint, 4)
		}
		cp.Models[key.model] = runtimeModelTTFTCheckpoint{
			EWMA:             record.ewma,
			Samples:          record.samples,
			LastObservedNano: record.lastObservedNano,
		}
	}
	s.modelTTFTMu.RUnlock()
	encoded, err := json.Marshal(cp)
	if err != nil {
		// Omit unserializable observations such as concurrent nonfinite floats
		// rather than aborting checkpoints for the remaining dirty providers.
		return nil, false
	}
	return encoded, true
}

// recordModelTTFT updates or inserts one provider-model EWMA latency record
// while bounding total entries to maxModelTTFTEntries. Callers pass a nonempty
// normalized model key and finite nonnegative latency under observedNano.
func (s *RuntimeStats) recordModelTTFT(providerID int64, normalizedModel string, ttft, alpha float64, observedNano int64) {
	// Synchronize map lookup, in-place EWMA update, and oldest-entry eviction
	// under modelTTFTMu so concurrent model reports keep bounded memory usage.
	s.modelTTFTMu.Lock()
	defer s.modelTTFTMu.Unlock()

	if s.modelTTFT == nil {
		s.modelTTFT = make(map[modelTTFTKey]*modelTTFTRecord, 64)
	}
	key := modelTTFTKey{providerID: providerID, model: normalizedModel}
	if existing, ok := s.modelTTFT[key]; ok {
		existing.ewma = alpha*ttft + (1-alpha)*existing.ewma
		existing.samples++
		existing.lastObservedNano = observedNano
		return
	}
	if len(s.modelTTFT) >= maxModelTTFTEntries {
		// Evict the stalest model latency bucket before inserting a new pair so
		// dynamic model aliases cannot grow the map without bound.
		var oldestKey modelTTFTKey
		var hasOldest bool
		var oldestNano int64
		for candidateKey, record := range s.modelTTFT {
			if !hasOldest || record.lastObservedNano < oldestNano {
				oldestKey = candidateKey
				oldestNano = record.lastObservedNano
				hasOldest = true
			}
		}
		if hasOldest {
			delete(s.modelTTFT, oldestKey)
		}
	}
	s.modelTTFT[key] = &modelTTFTRecord{
		ewma:             ttft,
		samples:          1,
		lastObservedNano: observedNano,
	}
}

// normalizeFeedbackModel trims and lowercases model text for bucket lookup.
func normalizeFeedbackModel(model string) string {
	return strings.ToLower(strings.TrimSpace(model))
}

// FeedbackSnapshot samples a provider's shared raw EWMA values, counts, and
// UTC observation times without applying clock decay. Missing receiver,
// invalid ID, or absent statistic returns an empty value; time pointers are
// new copies and recorded latency is distinguished from its NaN sentinel.
func (s *RuntimeStats) FeedbackSnapshot(providerID int64) FeedbackSnapshot {
	if s == nil || providerID <= 0 {
		return FeedbackSnapshot{}
	}
	value, ok := s.providers.Load(providerID)
	if !ok {
		return FeedbackSnapshot{}
	}
	stat, _ := value.(*advancedProviderRuntimeStat)
	if stat == nil {
		return FeedbackSnapshot{}
	}

	rawError := Clamp01(math.Float64frombits(stat.errorRateEWMABits.Load()))
	snapshot := FeedbackSnapshot{
		HasFeedback:         true,
		ErrorRate:           rawError,
		RawErrorRate:        rawError,
		ErrorSamples:        stat.errorSamples.Load(),
		ConsecutiveFailures: stat.consecutiveFailures.Load(),
		TTFTFreshness:       1.0,
	}
	if observedAt := stat.lastObservedUnixNano.Load(); observedAt > 0 {
		timestamp := time.Unix(0, observedAt).UTC()
		snapshot.LastObservedAt = &timestamp
	}
	if ttftValue := math.Float64frombits(stat.ttftEWMABits.Load()); !math.IsNaN(ttftValue) {
		snapshot.TTFT = ttftValue
		snapshot.HasTTFT = true
		snapshot.TTFTSamples = stat.ttftSamples.Load()
		if observedAt := stat.lastTTFTObservedNanos.Load(); observedAt > 0 {
			timestamp := time.Unix(0, observedAt).UTC()
			snapshot.LastTTFTAt = &timestamp
		}
	}
	return snapshot
}

// DecayedFeedbackSnapshot returns a provider's feedback aged lazily to now and
// prefers a matching model-scoped TTFT observation when model is nonempty.
// Missing state returns an empty snapshot; active observations inside their
// grace windows retain exact undecayed values.
func (s *RuntimeStats) DecayedFeedbackSnapshot(providerID int64, model string, now time.Time) FeedbackSnapshot {
	return s.DecayedFeedbackSnapshotForModels(providerID, now, model)
}

// DecayedFeedbackSnapshotForModels returns a provider's feedback aged lazily to
// now, probing candidate model keys in order for a model-scoped TTFT bucket
// before falling back to the provider-wide latency EWMA. Missing state returns
// an empty snapshot, and zero now skips clock-based decay.
//
// Checking provider-mapped, group-mapped, and client-requested model keys in
// priority order keeps model-specific latency isolation intact across group and
// provider model mappings. After errorDecayGraceWindow, ErrorRate decays toward
// zero with a 180-second half-life and ConsecutiveFailures resets after five
// idle minutes; after ttftFreshnessGraceWindow, TTFTFreshness decays with a
// 600-second half-life so stale latency spikes regress toward neutral.
func (s *RuntimeStats) DecayedFeedbackSnapshotForModels(providerID int64, now time.Time, models ...string) FeedbackSnapshot {
	snapshot := s.FeedbackSnapshot(providerID)
	if !snapshot.HasFeedback {
		return snapshot
	}
	if len(models) > 0 {
		s.modelTTFTMu.RLock()
		for _, candidateModel := range models {
			normalizedModel := normalizeFeedbackModel(candidateModel)
			if normalizedModel == "" {
				continue
			}
			if record := s.modelTTFT[modelTTFTKey{providerID: providerID, model: normalizedModel}]; record != nil {
				snapshot.TTFT = record.ewma
				snapshot.HasTTFT = true
				snapshot.TTFTSamples = record.samples
				snapshot.ModelScopedTTFT = true
				if record.lastObservedNano > 0 {
					timestamp := time.Unix(0, record.lastObservedNano).UTC()
					snapshot.LastTTFTAt = &timestamp
				}
				break
			}
		}
		s.modelTTFTMu.RUnlock()
	}
	if now.IsZero() {
		return snapshot
	}
	if snapshot.LastObservedAt != nil && now.After(*snapshot.LastObservedAt) {
		idle := now.Sub(*snapshot.LastObservedAt)
		if idle >= consecutiveFailureResetIdle {
			// Clear the consecutive failure streak after prolonged idle time so
			// decayed error health alone governs single-request recovery probes.
			snapshot.ConsecutiveFailures = 0
		}
		if idle > errorDecayGraceWindow {
			// Apply exponential half-life decay after the short active grace
			// window so idle providers recover without mutating stored atomics.
			decaySeconds := (idle - errorDecayGraceWindow).Seconds()
			snapshot.ErrorRate = Clamp01(snapshot.RawErrorRate * math.Pow(0.5, decaySeconds/errorDecayHalfLifeSeconds))
		}
	}
	if snapshot.HasTTFT && snapshot.LastTTFTAt != nil && now.After(*snapshot.LastTTFTAt) {
		ttftIdle := now.Sub(*snapshot.LastTTFTAt)
		if ttftIdle > ttftFreshnessGraceWindow {
			// Regress stale latency observations toward neutral preference over a
			// ten-minute half-life so old slow outliers stop freezing rankings.
			freshSeconds := (ttftIdle - ttftFreshnessGraceWindow).Seconds()
			snapshot.TTFTFreshness = Clamp01(math.Pow(0.5, freshSeconds/ttftFreshnessHalfLifeSeconds))
		}
	}
	return snapshot
}

// IsProviderDegradedForFastSwitch reports whether runtime observations at now
// show active provider degradation warranting immediate failover without
// repeating same-provider pool retries. Nil receivers, nonpositive IDs, and
// unobserved providers return false so healthy targets retain normal retries.
func (s *RuntimeStats) IsProviderDegradedForFastSwitch(providerID int64, now time.Time) bool {
	if s == nil || providerID <= 0 {
		return false
	}
	snapshot := s.DecayedFeedbackSnapshot(providerID, "", now)
	if !snapshot.HasFeedback {
		return false
	}
	// Skip same-provider retries once consecutive failures or decayed error
	// rate cross fast-switch thresholds so healthy group peers serve sooner.
	return snapshot.ConsecutiveFailures >= fastSwitchConsecutiveFailures ||
		(snapshot.ErrorSamples >= 2 && snapshot.ErrorRate >= fastSwitchErrorRateThreshold)
}

// Snapshot returns sampled error fraction, latency, and latency presence for
// one provider. Missing state produces zero values with absent latency; the
// two atomic value reads can reflect different reporting instants during
// concurrent updates.
func (s *RuntimeStats) Snapshot(providerID int64) (errorRate float64, ttft float64, hasTTFT bool) {
	if s == nil || providerID <= 0 {
		return 0, 0, false
	}
	value, ok := s.providers.Load(providerID)
	if !ok {
		return 0, 0, false
	}
	stat, _ := value.(*advancedProviderRuntimeStat)
	if stat == nil {
		return 0, 0, false
	}
	errorRate = Clamp01(math.Float64frombits(stat.errorRateEWMABits.Load()))
	ttftValue := math.Float64frombits(stat.ttftEWMABits.Load())
	if math.IsNaN(ttftValue) {
		return errorRate, 0, false
	}
	return errorRate, ttftValue, true
}

// Size reports how many provider statistic records this runtime has published.
// A nil receiver returns zero, and this independent atomic count can become
// visible separately from a record's first reported feedback values.
func (s *RuntimeStats) Size() int {
	if s == nil {
		return 0
	}
	return int(s.providerCount.Load())
}

// Len returns the number of candidates currently retained by the Top-K heap.
func (h candidateHeap) Len() int {
	return len(h)
}

// Less orders heap entries with CandidateBetter reversed so the
// least-preferred record stays at the root.
func (h candidateHeap) Less(i, j int) bool {
	return CandidateBetter(h[j], h[i])
}

// Swap exchanges retained candidate values during container/heap maintenance.
// It changes the heap slice in place, so callers supply indices inside the
// current storage while referenced provider and observation objects retain
// their ownership.
func (h candidateHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
}

// Push appends a CandidateScore supplied by container/heap to the retained
// slice. Other dynamic types panic, requiring heap callers to keep every
// inserted value in that declared element form.
func (h *candidateHeap) Push(x any) {
	candidate, ok := x.(CandidateScore)
	if !ok {
		panic("candidateHeap: invalid element type")
	}
	*h = append(*h, candidate)
}

// Pop removes and returns the final retained candidate for container/heap.
// Callers use it with a nonempty heap after the heap package has arranged the
// removable element's position.
func (h *candidateHeap) Pop() any {
	old := *h
	n := len(old)
	last := old[n-1]
	*h = old[:n-1]
	return last
}

// CandidateBetter compares candidate pool partition state, then final score,
// then numeric provider priority, then provider ID. A missing left provider
// loses and a missing right provider permits a nonnil left winner. Callers
// supply finite scores so comparisons establish a total deterministic order.
//
// Active candidates precede standby-deferred tiers, which precede degraded
// probation candidates. Within the same partition state, equal scores break
// ties by smaller priority and smaller provider ID, keeping Top-K independent
// of input slice order.
func CandidateBetter(left, right CandidateScore) bool {
	if left.Provider == nil {
		return false
	}
	if right.Provider == nil {
		return true
	}
	leftRank := candidatePoolStateRank(left.PoolState)
	rightRank := candidatePoolStateRank(right.PoolState)
	if leftRank != rightRank {
		return leftRank < rightRank
	}
	if left.Score != right.Score {
		return left.Score > right.Score
	}
	if left.Provider.Priority != right.Provider.Priority {
		return left.Provider.Priority < right.Provider.Priority
	}
	return left.Provider.ID < right.Provider.ID
}

// candidatePoolStateRank maps active and empty states ahead of standby and
// degraded states for deterministic ordering.
func candidatePoolStateRank(state string) int {
	switch state {
	case CandidatePoolStateStandbyDeferred:
		return 1
	case CandidatePoolStateDegradedProbation:
		return 2
	default:
		return 0
	}
}

// FilterActivePool returns candidates in the active sampling partition when at
// least one exists, otherwise returning candidates unchanged so exhausted or
// precomputed pools remain selectable. Empty input returns nil without
// allocating intermediate slice storage.
func FilterActivePool(candidates []CandidateScore) []CandidateScore {
	if len(candidates) == 0 {
		return nil
	}
	activeCount := 0
	for i := range candidates {
		if candidatePoolStateRank(candidates[i].PoolState) == 0 {
			activeCount++
		}
	}
	if activeCount == 0 || activeCount == len(candidates) {
		return candidates
	}
	// Restrict Top-K sampling to active healthy primary-tier peers whenever at
	// least one active peer is available.
	active := make([]CandidateScore, 0, activeCount)
	for i := range candidates {
		if candidatePoolStateRank(candidates[i].PoolState) == 0 {
			active = append(active, candidates[i])
		}
	}
	return active
}

// SelectTopK returns the preferred ranked candidates from the active pool in
// new slice storage while borrowing their referenced metadata. Empty input
// returns nil and nonpositive k selects one; a k covering the active pool
// copies and ranks every active candidate.
//
// Smaller samples use a heap whose root is the worst retained peer, letting a
// better candidate replace that peer without sorting the complete pool.
// CandidateBetter supplies the same partition, score, priority, and ID
// ordering for retention and the final ranked result.
func SelectTopK(candidates []CandidateScore, topK int) []CandidateScore {
	candidates = FilterActivePool(candidates)
	return selectTopKFromSubset(candidates, topK)
}

// SelectPoolStateTopK filters candidates matching poolState and returns the
// preferred Top-K ranked entries within that partition. Empty input or an
// absent partition returns nil, and nonpositive topK selects one entry.
func SelectPoolStateTopK(candidates []CandidateScore, poolState string, topK int) []CandidateScore {
	if len(candidates) == 0 {
		return nil
	}
	subset := make([]CandidateScore, 0, len(candidates))
	for i := range candidates {
		if candidates[i].PoolState == poolState {
			subset = append(subset, candidates[i])
		}
	}
	if len(subset) == 0 {
		return nil
	}
	return selectTopKFromSubset(subset, topK)
}

// selectTopKFromSubset ranks at most topK entries from an already partitioned
// candidate slice using CandidateBetter without re-filtering PoolState. Empty
// input returns nil and nonpositive topK selects one entry.
func selectTopKFromSubset(candidates []CandidateScore, topK int) []CandidateScore {
	if len(candidates) == 0 {
		return nil
	}
	if topK <= 0 {
		topK = 1
	}
	if topK >= len(candidates) {
		ranked := slices.Clone(candidates)
		SortCandidates(ranked)
		return ranked
	}

	best := make(candidateHeap, 0, topK)
	for _, candidate := range candidates {
		if len(best) < topK {
			heap.Push(&best, candidate)
			continue
		}
		if CandidateBetter(candidate, best[0]) {
			best[0] = candidate
			heap.Fix(&best, 0)
		}
	}

	ranked := make([]CandidateScore, len(best))
	copy(ranked, best)
	SortCandidates(ranked)
	return ranked
}

// BuildPoolStateSelectionOrder ranks up to input.TopK candidates within
// poolState and returns a scale-invariant weighted permutation. Empty
// partitions return nil so callers skip spillover passes when no standby or
// probation peers exist.
func BuildPoolStateSelectionOrder(candidates []CandidateScore, poolState string, input ScoreInput) []CandidateScore {
	ranked := SelectPoolStateTopK(candidates, poolState, input.TopK)
	if len(ranked) == 0 {
		return nil
	}
	return BuildWeightedSelectionOrder(ranked, input)
}

// SortCandidates orders candidate values in place using CandidateBetter's
// score, priority, and ID comparisons. Equal comparisons retain their current
// order, and referenced provider, load, and feedback-time values remain
// borrowed.
func SortCandidates(candidates []CandidateScore) {
	for i := 1; i < len(candidates); i++ {
		for j := i; j > 0 && CandidateBetter(candidates[j], candidates[j-1]); j-- {
			candidates[j], candidates[j-1] = candidates[j-1], candidates[j]
		}
	}
}

// ScoreCandidates returns candidate values and known-load population deviation
// in percentage points. Supply valid weights, finite quota observations, and
// priorities whose span fits int; keep provider and load records stable during
// scoring. Returned candidates borrow those records, and unknown loads are
// omitted from the deviation calculation.
// @project-doc docs/architecture/provider_scheduling_and_cache.md#advanced_scheduler_selection
func ScoreCandidates(
	providers []*ScoreProvider,
	loadMap map[int64]*ProviderLoadInfo,
	stats *RuntimeStats,
	weights policy.ScoreWeights,
	input ScoreInput,
	now time.Time,
) ([]CandidateScore, float64) {
	candidates, skew, _ := ScoreCandidatesWithRanges(providers, loadMap, stats, weights, input, now)
	return candidates, skew
}

// ScoreCandidatesWithRanges computes partition states, factors, and health-
// scaled score components for eligible nonnil provider metadata, returning
// pool normalization ranges and known-load population deviation in percentage
// points. Callers supply valid weights and finite quota observations, and keep
// providers, loadMap, and their referenced records stable during scoring.
//
// Candidates with high decayed error rates or consecutive failure streaks are
// placed in degraded probation whenever at least one healthy peer exists; in
// tiered spillover mode, higher numeric priorities wait as standby until
// active tiers reach the spillover load threshold or exhaust physical slots.
// Base and sticky scores are scaled by (1 - ErrorRate)^2, TTFT normalization
// uses a relative deadband span, and failing candidates without TTFT
// observations receive zero latency preference instead of a neutral bonus.
func ScoreCandidatesWithRanges(
	providers []*ScoreProvider,
	loadMap map[int64]*ProviderLoadInfo,
	stats *RuntimeStats,
	weights policy.ScoreWeights,
	input ScoreInput,
	now time.Time,
) ([]CandidateScore, float64, ScoreRanges) {
	candidates := make([]CandidateScore, 0, len(providers))
	for _, provider := range providers {
		if provider == nil {
			continue
		}
		loadInfo, loadKnown := loadMap[provider.ID]
		// An absent or nil load entry supplies no measured preference. Retain
		// the provider identity in a neutral record and let LoadKnown
		// distinguish it from an observed zero load.
		if !loadKnown || loadInfo == nil {
			loadInfo = &ProviderLoadInfo{ProviderID: provider.ID}
			loadKnown = false
		}
		feedback := FeedbackSnapshot{TTFTFreshness: 1.0}
		if stats != nil {
			feedback = stats.DecayedFeedbackSnapshotForModels(
				provider.ID,
				now,
				provider.FeedbackModel,
				input.RoutingModel,
				input.RequestedModel,
			)
		}
		candidates = append(candidates, CandidateScore{
			Provider:         provider,
			LoadInfo:         loadInfo,
			LoadKnown:        loadKnown,
			HealthMultiplier: 1.0,
			PoolState:        CandidatePoolStateActive,
			Priority:         provider.Priority,
			ErrorRate:        feedback.ErrorRate,
			TTFT:             feedback.TTFT,
			HasTTFT:          feedback.HasTTFT,
			HasFeedback:      feedback.HasFeedback,
			Feedback:         feedback,
		})
	}
	if len(candidates) == 0 {
		return nil, 0, ScoreRanges{}
	}

	partitionCandidatePools(candidates, weights, input)

	minPriority, maxPriority := candidates[0].Priority, candidates[0].Priority
	// Keep queue normalization defined when all observed waiting counts are
	// zero.
	maxWaiting := 1
	loadRateSum := 0.0
	loadRateSumSquares := 0.0
	knownLoadCount := 0
	minTTFT, maxTTFT := 0.0, 0.0
	hasTTFTSample := false
	activeMinTTFT, activeMaxTTFT := 0.0, 0.0
	hasActiveTTFTSample := false
	for i := range candidates {
		candidate := &candidates[i]
		minPriority = min(minPriority, candidate.Priority)
		maxPriority = max(maxPriority, candidate.Priority)
		if candidate.LoadKnown && candidate.LoadInfo.WaitingCount > maxWaiting {
			maxWaiting = candidate.LoadInfo.WaitingCount
		}
		if candidate.HasTTFT && candidate.TTFT >= 0 {
			if !hasTTFTSample {
				minTTFT, maxTTFT, hasTTFTSample = candidate.TTFT, candidate.TTFT, true
			} else {
				minTTFT = min(minTTFT, candidate.TTFT)
				maxTTFT = max(maxTTFT, candidate.TTFT)
			}
			if candidate.PoolState == CandidatePoolStateActive {
				if !hasActiveTTFTSample {
					activeMinTTFT, activeMaxTTFT, hasActiveTTFTSample = candidate.TTFT, candidate.TTFT, true
				} else {
					activeMinTTFT = min(activeMinTTFT, candidate.TTFT)
					activeMaxTTFT = max(activeMaxTTFT, candidate.TTFT)
				}
			}
		}
		if candidate.LoadKnown {
			loadRate := float64(candidate.LoadInfo.LoadRate)
			loadRateSum += loadRate
			loadRateSumSquares += loadRate * loadRate
			knownLoadCount++
		}
	}
	if hasActiveTTFTSample {
		// Anchor latency normalization to active healthy candidates so fast
		// error responses on degraded nodes cannot skew the active pool baseline.
		minTTFT, maxTTFT = activeMinTTFT, activeMaxTTFT
	}

	minResetRemaining, maxResetRemaining := 0.0, 0.0
	hasResetSample := false
	if weights.Reset > 0 {
		for _, candidate := range candidates {
			end := candidate.Provider.SessionWindowEnd
			if end == nil || !now.Before(*end) {
				continue
			}
			// Express active-window remaining time in seconds for the
			// normalization range.
			remaining := end.Sub(now).Seconds()
			if !hasResetSample {
				minResetRemaining, maxResetRemaining, hasResetSample = remaining, remaining, true
				continue
			}
			minResetRemaining = min(minResetRemaining, remaining)
			maxResetRemaining = max(maxResetRemaining, remaining)
		}
	}

	ranges := ScoreRanges{
		MinPriority:       minPriority,
		MaxPriority:       maxPriority,
		MaxWaiting:        maxWaiting,
		MinTTFT:           minTTFT,
		MaxTTFT:           maxTTFT,
		HasTTFTSample:     hasTTFTSample,
		MinResetRemaining: minResetRemaining,
		MaxResetRemaining: maxResetRemaining,
		HasResetSample:    hasResetSample,
	}

	// Quota is an optional adapter observation. Keep candidates available with
	// a neutral factor when no callback can provide platform headroom for this
	// pool.
	quotaFactor := input.QuotaHeadroomFactor
	if quotaFactor == nil {
		quotaFactor = func(*ScoreProvider, time.Time) float64 { return 0.5 }
	}
	effectiveTTFTSpan := EffectiveTTFTSpan(minTTFT, maxTTFT)
	for i := range candidates {
		item := &candidates[i]
		priorityFactor := 1.0
		if maxPriority > minPriority {
			priorityFactor = 1 - float64(item.Priority-minPriority)/float64(maxPriority-minPriority)
		}
		// Missing load observations supply no measured capacity or queue
		// preference. Keep both factors neutral until LoadKnown identifies
		// data that can distinguish this provider.
		loadFactor := 0.5
		queueFactor := 0.5
		if item.LoadKnown {
			// Convert load percentages to fractions before applying the
			// saturation clamp.
			loadFactor = 1 - Clamp01(float64(item.LoadInfo.LoadRate)/100.0)
			queueFactor = 1 - Clamp01(float64(item.LoadInfo.WaitingCount)/float64(maxWaiting))
		}
		// Missing error feedback uses the zero-error baseline so an unobserved
		// provider does not receive a health penalty merely because it has
		// served no reported request.
		errorFactor := 1.0
		healthMultiplier := 1.0
		if item.HasFeedback {
			errorFactor = 1 - Clamp01(item.ErrorRate)
			healthMultiplier = errorFactor * errorFactor
		}
		item.HealthMultiplier = healthMultiplier

		ttftFactor := 0.5
		if !item.HasTTFT {
			if hasUnobservedTTFTFailurePenalty(item.Feedback, item.ErrorRate) {
				// Providers failing repeatedly before emitting a first token
				// receive zero latency preference instead of a neutral 0.5 bonus.
				ttftFactor = 0.0
			}
		} else if hasTTFTSample && maxTTFT > minTTFT && effectiveTTFTSpan > 0 {
			measuredTTFT := 1 - Clamp01((item.TTFT-minTTFT)/effectiveTTFTSpan)
			freshness := 1.0
			if item.HasFeedback {
				freshness = Clamp01(item.Feedback.TTFTFreshness)
			}
			// Blend aged latency preference toward neutral 0.5 as observations
			// grow stale while keeping fresh measurements at full weight.
			ttftFactor = freshness*measuredTTFT + (1-freshness)*0.5
		}
		// Only future windows participate in reset preference. Missing windows
		// remain neutral, while equal active ends receive the full reset
		// factor when this signal is enabled.
		resetFactor := 0.5
		if weights.Reset > 0 && hasResetSample {
			if end := item.Provider.SessionWindowEnd; end != nil && now.Before(*end) {
				if maxResetRemaining > minResetRemaining {
					// Compare remaining seconds with the same active-window
					// pool range.
					resetFactor = 1 - Clamp01((end.Sub(now).Seconds()-minResetRemaining)/(maxResetRemaining-minResetRemaining))
				} else {
					resetFactor = 1
				}
			}
		}
		quotaHeadroomFactor := 0.5
		if weights.QuotaHeadroom > 0 {
			quotaHeadroomFactor = Clamp01(quotaFactor(item.Provider, now))
		}
		item.Factors = CandidateFactors{
			Priority:      priorityFactor,
			Load:          loadFactor,
			Queue:         queueFactor,
			ErrorRate:     errorFactor,
			TTFT:          ttftFactor,
			Reset:         resetFactor,
			QuotaHeadroom: quotaHeadroomFactor,
		}
		rawBaseScore := weights.Priority*priorityFactor +
			weights.Load*loadFactor +
			weights.Queue*queueFactor +
			weights.ErrorRate*errorFactor +
			weights.TTFT*ttftFactor +
			weights.Reset*resetFactor +
			weights.QuotaHeadroom*quotaHeadroomFactor
		item.BaseScore = rawBaseScore * healthMultiplier
		item.Score = item.BaseScore
		if input.StickyWeighted {
			if input.StickyPreviousProviderID > 0 && item.Provider.ID == input.StickyPreviousProviderID {
				item.PreviousBonus = weights.Previous * healthMultiplier
				item.StickyBonus += item.PreviousBonus
			}
			if input.StickyProviderID > 0 && item.Provider.ID == input.StickyProviderID {
				item.SessionStickyBonus = weights.SessionSticky * healthMultiplier
				item.StickyBonus += item.SessionStickyBonus
			}
		}
		item.Score += item.StickyBonus
	}

	return candidates, LoadSkewByMoments(loadRateSum, loadRateSumSquares, knownLoadCount), ranges
}

// partitionCandidatePools isolates degraded providers behind healthy peers and
// applies priority tier spillover when weights.Priority is positive and
// input.PriorityMode requests it.
//
// When every candidate is degraded, all candidates remain active so scoring
// fails open instead of emptying the pool. In tiered spillover mode, healthy
// tiers activate in ascending numeric priority order until an unsaturated tier
// (unknown load, or LoadRate below 85% with remaining physical concurrency
// slots) is included; healthy weighted-sticky bindings stay active so session
// affinity can still compete.
func partitionCandidatePools(candidates []CandidateScore, weights policy.ScoreWeights, input ScoreInput) {
	if len(candidates) <= 1 {
		return
	}
	healthyCount := 0
	degradedFlags := make([]bool, len(candidates))
	for i := range candidates {
		feedback := candidates[i].Feedback
		isDegraded := candidates[i].HasFeedback &&
			((feedback.ErrorSamples >= degradedMinErrorSamples && candidates[i].ErrorRate >= degradedErrorRateThreshold) ||
				feedback.ConsecutiveFailures >= degradedConsecutiveFailures)
		degradedFlags[i] = isDegraded
		if !isDegraded {
			healthyCount++
		}
	}
	if healthyCount > 0 && healthyCount < len(candidates) {
		// Isolate degraded candidates from normal sampling while healthy peers
		// remain available; if all peers are degraded, retain all as active.
		for i := range candidates {
			if degradedFlags[i] {
				candidates[i].PoolState = CandidatePoolStateDegradedProbation
			}
		}
	}

	if weights.Priority <= 0 || !strings.EqualFold(strings.TrimSpace(input.PriorityMode), policy.PriorityModeTieredSpillover) {
		return
	}

	tierSet := make(map[int]struct{}, len(candidates))
	for i := range candidates {
		if candidates[i].PoolState == CandidatePoolStateActive {
			tierSet[candidates[i].Priority] = struct{}{}
		}
	}
	if len(tierSet) <= 1 {
		return
	}
	tiers := make([]int, 0, len(tierSet))
	for priority := range tierSet {
		tiers = append(tiers, priority)
	}
	slices.Sort(tiers)

	maxIncludedPriority := tiers[0]
	for _, tier := range tiers {
		maxIncludedPriority = tier
		tierHasHeadroom := false
		for i := range candidates {
			if candidates[i].PoolState != CandidatePoolStateActive || candidates[i].Priority != tier {
				continue
			}
			physicalSaturated := candidates[i].LoadKnown &&
				candidates[i].Provider != nil &&
				candidates[i].Provider.MaxConcurrency > 0 &&
				candidates[i].LoadInfo.CurrentConcurrency >= candidates[i].Provider.MaxConcurrency
			if !candidates[i].LoadKnown || (!physicalSaturated && candidates[i].LoadInfo.LoadRate < priorityTierSpilloverLoadRate) {
				tierHasHeadroom = true
				break
			}
		}
		if tierHasHeadroom {
			// Stop spilling into higher numeric standby priorities once an
			// included tier has at least one candidate with physical slot
			// headroom and LoadRate below 85%.
			break
		}
	}

	for i := range candidates {
		if candidates[i].PoolState != CandidatePoolStateActive || candidates[i].Priority <= maxIncludedPriority {
			continue
		}
		if input.StickyWeighted && candidates[i].Provider != nil &&
			((input.StickyProviderID > 0 && candidates[i].Provider.ID == input.StickyProviderID) ||
				(input.StickyPreviousProviderID > 0 && candidates[i].Provider.ID == input.StickyPreviousProviderID)) {
			// Preserve healthy weighted-sticky targets across priority tiers so
			// configured session bonuses can participate in Top-K sampling.
			continue
		}
		candidates[i].PoolState = CandidatePoolStateStandbyDeferred
	}
}

// hasUnobservedTTFTFailurePenalty reports whether a candidate lacking any
// successful first-token latency sample has accumulated enough decayed failure
// evidence to receive zero latency preference instead of the neutral 0.5 baseline.
func hasUnobservedTTFTFailurePenalty(feedback FeedbackSnapshot, decayedErrorRate float64) bool {
	return feedback.HasFeedback &&
		feedback.ErrorSamples >= unobservedTTFTPenaltyMinSamples &&
		decayedErrorRate >= unobservedTTFTPenaltyErrorRate
}

// EffectiveTTFTSpan returns the latency normalization denominator in
// milliseconds, applying a relative deadband floor for positive minimum
// latencies so sub-second jitter between comparable relays does not collapse
// into an extreme zero-versus-one cliff. Nonpositive spans return zero, while
// zero minimum latency preserves the exact observed range.
func EffectiveTTFTSpan(minTTFT, maxTTFT float64) float64 {
	rawSpan := maxTTFT - minTTFT
	if rawSpan <= 0 {
		return 0
	}
	if minTTFT <= 0 {
		return rawSpan
	}
	// Enforce at least 1500ms or 40% of minTTFT so minor latency jitter yields
	// proportional preference differences rather than a binary cliff.
	deadband := max(ttftDeadbandMinSpanMs, ttftDeadbandRelativeRatio*minTTFT)
	return max(rawSpan, deadband)
}

// SamplingCushion returns the positive score-shift cushion used when converting
// ranked Top-K scores into sampling weights. Positive finite base weight sums
// scale the cushion by 0.25x so uniform weight scaling preserves identical
// selection probabilities; nonpositive, underflowed, or nonfinite values fall
// back to one.
func SamplingCushion(baseWeightSum float64) float64 {
	if baseWeightSum <= 0 || math.IsNaN(baseWeightSum) || math.IsInf(baseWeightSum, 0) {
		return 1.0
	}
	cushion := samplingCushionRatio * baseWeightSum
	if cushion <= 0 || math.IsNaN(cushion) || math.IsInf(cushion, 0) {
		return 1.0
	}
	return cushion
}

// NewSelectionRNG initializes one mutable selection generator from the
// supplied seed. A zero seed chooses the fixed nonzero default so the
// recurrence can advance; callers serialize use of the returned generator.
func NewSelectionRNG(seed uint64) SelectionRNG {
	if seed == 0 {
		seed = 0x9e3779b97f4a7c15
	}
	return SelectionRNG{state: seed}
}

// NextUint64 advances the generator's xorshift state and returns its scrambled
// output. Callers initialize the state through NewSelectionRNG and serialize
// calls that share this mutable generator.
func (r *SelectionRNG) NextUint64() uint64 {
	// Apply the xorshift64* transition before scrambling its returned output.
	x := r.state
	x ^= x >> 12
	x ^= x << 25
	x ^= x >> 27
	r.state = x
	return x * 2685821657736338717
}

// NextFloat64 advances the generator and returns a fractional value from zero
// inclusive to one exclusive. It retains the upper fifty-three output bits,
// and callers follow the generator's initialization and serialization rules.
func (r *SelectionRNG) NextFloat64() float64 {
	// Retain fifty-three bits for an exactly representable float64 fraction.
	return float64(r.NextUint64()>>11) / (1 << 53)
}

// SelectionSeed mixes trimmed nonempty affinity and model text with optional
// group context for sampling. A nonzero hash with session or previous-response
// affinity is repeatable for identical supplied inputs. Absent affinity mixes
// the selected clock so ordinary requests can produce different orders.
//
// Each retained text value ends with a zero byte to distinguish concatenated
// value fragments, while empty fields contribute no bytes. The optional group
// ID is appended in decimal form. A zero mixed hash receives another
// clock-and-constant mix; NewSelectionRNG still handles any zero seed supplied
// to it. The returned seed controls pseudorandom ordering for this sampling
// invocation.
func SelectionSeed(input ScoreInput) uint64 {
	now := input.Now
	if now == nil {
		now = time.Now
	}
	hasher := fnv.New64a()
	writeValue := func(value string) {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return
		}
		// End every retained text value with a separator so differently split
		// fragments such as ab/c and a/bc contribute different byte sequences.
		// FNV Write returns a nil error, so both writes can discard their
		// results while adding the complete text and delimiter to the seed.
		_, _ = hasher.Write([]byte(trimmed))
		_, _ = hasher.Write([]byte{0})
	}
	writeValue(input.SessionHash)
	writeValue(input.PreviousResponseID)
	writeValue(input.RequestedModel)
	if input.GroupID != nil {
		// Add the group namespace after text fields so it influences sampling
		// within that group. FNV Write returns nil error for this decimal text.
		_, _ = hasher.Write([]byte(strconv.FormatInt(*input.GroupID, 10)))
	}
	seed := hasher.Sum64()
	// Without affinity text, nanosecond clock readings can vary sampling for
	// otherwise identical request inputs. Mix that clock value into the hash
	// before checking the resulting seed.
	if strings.TrimSpace(input.SessionHash) == "" && strings.TrimSpace(input.PreviousResponseID) == "" {
		seed ^= uint64(now().UnixNano())
	}
	// A zero mixed seed cannot advance the raw xorshift recurrence. Try the
	// clock-and-constant mix here; NewSelectionRNG handles any zero that remains
	// after this mix.
	if seed == 0 {
		seed = uint64(now().UnixNano()) ^ 0x9e3779b97f4a7c15
	}
	return seed
}

// BuildWeightedSelectionOrder returns a sampled permutation of the supplied
// pool without replacing its input slice entries. It copies candidate values
// and assigns each a weight equal to its score minus the pool minimum plus the
// scale-invariant SamplingCushion derived from input.BaseWeightSum.
//
// Invalid or nonpositive individual weights become one, and each chosen peer
// is removed before the next draw so its record appears once. SelectionSeed
// initializes the generator; a fixed returned seed and candidate pool produce
// the same permutation, and uniformly scaling all weights leaves probabilities
// invariant.
func BuildWeightedSelectionOrder(candidates []CandidateScore, input ScoreInput) []CandidateScore {
	if len(candidates) <= 1 {
		return slices.Clone(candidates)
	}

	pool := slices.Clone(candidates)
	weights := make([]float64, len(pool))
	minScore := pool[0].Score
	for i := 1; i < len(pool); i++ {
		minScore = min(minScore, pool[i].Score)
	}
	cushion := SamplingCushion(input.BaseWeightSum)
	for i := range pool {
		// Shift relative scores by a base-sum-proportional cushion so uniform
		// weight scaling preserves candidate selection probabilities.
		weight := (pool[i].Score - minScore) + cushion
		if math.IsNaN(weight) || math.IsInf(weight, 0) || weight <= 0 {
			weight = cushion
		}
		weights[i] = weight
	}

	order := make([]CandidateScore, 0, len(pool))
	rng := NewSelectionRNG(SelectionSeed(input))
	for len(pool) > 0 {
		total := 0.0
		for _, weight := range weights {
			total += weight
		}
		selectedIdx := 0
		// The draw and cumulative comparisons use the unvalidated total. When
		// it overflows, a positive random fraction selects an infinite prefix;
		// a zero fraction leaves the default index after producing NaN.
		if total > 0 {
			random := rng.NextFloat64() * total
			accumulated := 0.0
			for i, weight := range weights {
				accumulated += weight
				if random <= accumulated {
					selectedIdx = i
					break
				}
			}
		} else {
			// An unusable nonpositive total cannot supply a weighted draw.
			// Choose an index from generator output so the remaining
			// permutation can still advance.
			selectedIdx = int(rng.NextUint64() % uint64(len(pool)))
		}
		order = append(order, pool[selectedIdx])
		pool = append(pool[:selectedIdx], pool[selectedIdx+1:]...)
		weights = append(weights[:selectedIdx], weights[selectedIdx+1:]...)
	}
	return order
}

// BuildSelectionOrder ranks a Top-K pool and delegates weighted permutation to
// BuildWeightedSelectionOrder. Empty input returns nil, nonpositive Top-K
// selects one, and returned candidate values keep the borrowed references
// described by the ranking and sampling helpers.
func BuildSelectionOrder(candidates []CandidateScore, input ScoreInput) []CandidateScore {
	if len(candidates) == 0 {
		return nil
	}
	topK := input.TopK
	if topK <= 0 {
		topK = 1
	}
	ranked := SelectTopK(candidates, topK)
	return BuildWeightedSelectionOrder(ranked, input)
}

// BuildScoreSnapshot returns baseline and hypothetical affinity values keyed
// by provider ID. Empty eligible input returns nil, while a nonnil group
// applies its PriorityMode so active-tier TTFT baselines match production
// selection and diagnostic views; caller weights and quota observations follow
// the production scorer's validity rules.
//
// Weighted affinity adds the session bonus to each baseline and adds
// previous-response bonus for OpenAI providers. Disabled weighting marks the
// hard-affinity infinity flag and leaves the numeric sticky value at zero.
// These are display scenarios, not actual request affinity selections, because
// this call supplies no bound provider IDs to the scorer.
func BuildScoreSnapshot(
	providers []*ScoreProvider,
	loadMap map[int64]*ProviderLoadInfo,
	stats *RuntimeStats,
	group *ScoreGroup,
	weights policy.ScoreWeights,
	stickyWeightedEnabled bool,
	quotaHeadroomFactor func(*ScoreProvider, time.Time) float64,
	now time.Time,
) map[int64]ScoreSnapshot {
	priorityMode := ""
	if group != nil {
		priorityMode = group.PriorityMode
	}
	candidates, _ := ScoreCandidates(providers, loadMap, stats, weights, ScoreInput{
		PriorityMode:        priorityMode,
		BaseWeightSum:       weights.BaseWeightSum(),
		QuotaHeadroomFactor: quotaHeadroomFactor,
	}, now)
	if len(candidates) == 0 {
		return nil
	}
	result := make(map[int64]ScoreSnapshot, len(candidates))
	for _, candidate := range candidates {
		score := ScoreSnapshot{
			BaseScore:             candidate.Score,
			StickyWeightedEnabled: stickyWeightedEnabled,
			StickyScoreInfinity:   !stickyWeightedEnabled,
		}
		if stickyWeightedEnabled {
			// Model hypothetical session affinity for every provider, scaled by
			// its health multiplier. Add previous-response affinity for OpenAI
			// metadata because that display scenario has the additional signal.
			platform := candidate.Provider.Platform
			score.StickyScore = candidate.Score + weights.SessionSticky*candidate.HealthMultiplier
			if platform == capability.PlatformOpenAI {
				score.StickyScore += weights.Previous * candidate.HealthMultiplier
			}
		}
		result[candidate.Provider.ID] = score
	}
	return result
}

// nowTime returns the injected feedback clock or time.Now when none was
// supplied. Report samples it separately for outcome and recorded-latency
// timestamps, so concurrent observations can reflect independent clock
// readings.
func (s *RuntimeStats) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Clamp01 restricts comparable values to the interval zero through one. NaN
// passes through because neither comparison matches, so callers that need
// finite scores validate their observations before using this helper.
func Clamp01(value float64) float64 {
	switch {
	case value < 0:
		return 0
	case value > 1:
		return 1
	default:
		return value
	}
}

// LoadSkewByMoments returns population standard deviation from the sum and sum
// of squares for one set of load observations. Callers pass moments from the
// same set and its sample count; zero or one sample returns zero because no
// between-provider spread is reported.
//
// Variance subtracts two floating-point terms, so rounding can make an
// equal-load pool slightly negative. Negative results are clamped before
// taking the square root, allowing that case to report zero deviation. The
// result uses the same units as the supplied observations.
func LoadSkewByMoments(sum float64, sumSquares float64, count int) float64 {
	if count <= 1 {
		return 0
	}
	mean := sum / float64(count)
	variance := sumSquares/float64(count) - mean*mean
	// Floating-point moment subtraction can yield a small negative variance.
	// Clamp that result before the square root so known-load diagnostics can
	// represent an equal-load pool.
	if variance < 0 {
		variance = 0
	}
	return math.Sqrt(variance)
}
