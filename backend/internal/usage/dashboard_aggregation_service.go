package usage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
)

// dashboard_aggregation_service.go schedules usage aggregation, advances
// historical coverage, and repairs buckets after deletions.
// Live aggregation revisits the recent usage window while historical coverage
// advances backward through completed UTC hours. Manual backfill has its own
// target and cursor, and state updates use field-specific changes so a later
// administrator request or live watermark can survive another flow's progress
// write.
//
// Scheduled rounds acquire local admission before consuming their wakeup and
// then acquire the application's singleton lease. Historical chunks have a
// round budget and a maximum hour count; daily rebuilding finishes before
// automatic coverage crosses a completed date. When deployment aggregation is
// enabled but the runtime usage switch is disabled, scheduled ticks still run
// throttled usage_logs partition preparation and retention cleanup without
// writing rollups or consuming the aggregation schedule timestamp. Deletion
// repair uses the same local running flag with a separate runtime task.
// Shutdown closes task admission, cancels runtime contexts and waits for both
// dispatched work and timing-wheel callbacks.

// Aggregation constants bound scheduled rounds, historical chunk work,
// retention frequency and singleton lease lifetime.
const (
	defaultDashboardAggregationTimeout         = 2 * time.Minute  // scheduled and state operation timeout
	defaultDashboardAggregationBackfillTimeout = 30 * time.Minute // deletion repair timeout
	dashboardAggregationRetentionInterval      = 6 * time.Hour    // successful retention cleanup retry interval
	dashboardAggregationPartitionInterval      = 6 * time.Hour    // successful partition check interval while paused
	dashboardAggregationSchedulerTick          = 30 * time.Second // runtime schedule eligibility check interval
	dashboardAggregationBackfillBudget         = 10 * time.Second // historical round work time budget
	dashboardAggregationBackfillMaxHours       = 24               // historical round maximum hour count

	dashboardAggregationLeaderLockKey = "dashboard:aggregation:leader" // distributed aggregation lease identifier
	// The lease outlasts the scheduled timeout so another instance is not admitted
	// while this round still owns its ordinary context-bounded aggregation work.
	dashboardAggregationLeaderLockTTL = 5 * time.Minute // distributed aggregation lease lifetime
)

// Aggregation errors distinguish disabled or oversized manual requests from a
// locally occupied execution slot.
var (
	// ErrDashboardBackfillDisabled reports that deployment configuration rejects
	// manual historical backfill.
	ErrDashboardBackfillDisabled = errors.New("dashboard aggregation backfill is disabled")
	// ErrDashboardBackfillTooLarge reports that the requested elapsed range
	// exceeds its configured maximum.
	ErrDashboardBackfillTooLarge = errors.New("backfill time range is too large")
	// errDashboardAggregationRunning reports an occupied local aggregation slot
	// to repair retry handling.
	errDashboardAggregationRunning = errors.New("aggregation job is already running")
)

// DashboardAggregationRepository combines mandatory usage rollups with the
// maintenance tasks sharing the aggregation lease.
type DashboardAggregationRepository interface {
	UsageAnalyticsAggregationRepository
	// CleanupUsageLogs removes original usage data older than the supplied
	// cutoff under ctx. The PostgreSQL implementation drops expired partitions
	// where available and otherwise commits bounded deletion batches until no
	// full batch remains.
	CleanupUsageLogs(ctx context.Context, cutoff time.Time) error
	// CleanupUsageBillingDedup archives expired billing deduplication records
	// through the application-bound billing operation. The aggregation service
	// passes its retention cutoff and includes failures in the retention round's
	// success decision.
	CleanupUsageBillingDedup(ctx context.Context, cutoff time.Time) error
	// EnsureUsageLogsPartitions prepares usage partitions around the supplied
	// instant when storage is partitioned. The service logs preparation errors
	// and still attempts the range write, which determines whether aggregation
	// can proceed.
	EnsureUsageLogsPartitions(ctx context.Context, now time.Time) error
}

// metricBackfill binds one rollup's hourly writer and progress ownership.
type metricBackfill struct {
	name    string                                            // diagnostic job name
	kind    AnalyticsChangeKind                               // progress fields owned by this job
	cursor  *time.Time                                        // exclusive upper bound of the next chunk
	write   func(context.Context, time.Time, time.Time) error // commit one hour
	advance func(time.Time)                                   // prepare progress after the write succeeds
}

// DashboardAggregationService coordinates live rollups, bounded historical
// coverage and asynchronous deletion repair.
type DashboardAggregationService struct {
	invalidateStats func()                       // optional snapshot eviction after bucket changes
	reporter        func(string, string, ...any) // optional aggregation diagnostic reporter
	// runtimeMu protects runtimeStarted, runtimeStopped and background work
	// registration. Start and StopContext change admission under this lock
	// before dispatch or wait operations can observe those states.
	runtimeMu      sync.Mutex     // runtime task admission lock
	runtimeStarted bool           // runtime task admission start flag
	runtimeStopped bool           // permanent runtime shutdown flag
	runtimeWG      sync.WaitGroup // accepted background task completion count
	// runCtx and runCancel belong to the aggregation runtime. Scheduled,
	// historical and repair contexts derive from runCtx so shutdown can cancel
	// their context-aware work and retry waits.
	runCtx    context.Context    // aggregation runtime cancellation context
	runCancel context.CancelFunc // aggregation runtime cancellation function
	stopOnce  sync.Once          // shutdown sequence invocation guard
	// stopDone closes after timing-wheel callbacks and registered runtime tasks
	// return. StopContext callers wait on this shared completion signal or their
	// own context deadline.
	stopDone    chan struct{}                  // shutdown completion publication channel
	repo        DashboardAggregationRepository // usage rollup and retention store
	timingWheel TimingWheel                    // recurring aggregation callback scheduler
	// cfg and settings supply deployment and runtime schedule choices. cfg
	// remains the enabled ceiling for scheduled work; a bound settings reader
	// can disable usage or replace its interval.
	cfg      DashboardAggregationConfig // deployment aggregation configuration
	settings AggregationSettings        // optional runtime aggregation settings
	// running admits scheduled backfill and repair work through
	// compare-and-swap. Historical chunks execute inside the admitted scheduled
	// round rather than claiming another local slot.
	running int32 // local aggregation execution flag
	// lastScheduledAt records admitted schedule time in Unix nanoseconds.
	// TriggerNow clears it, and the running flag is acquired before its due
	// check so an active job cannot consume that wakeup.
	lastScheduledAt atomic.Int64 // scheduled round admission timestamp
	// lastBackfillAt gates reverse-history rounds to one attempt per minute.
	// A successfully persisted manual request clears this timestamp before
	// requesting another round.
	lastBackfillAt   atomic.Int64 // historical round admission Unix nanoseconds
	nextHistoryCheck time.Time    // next closed UTC day to check under the singleton lease
	// The singleton scheduler alternates metric jobs when both need the same
	// round budget. A failed hour cannot starve the other series.
	preferModelMetrics   bool         // next metric job preference
	lastPartitionEnsure  atomic.Value // last successful usage_logs partition check instant
	lastRetentionCleanup atomic.Value // last successful retention cleanup instant
	// locker is bound before concurrent scheduled work. Nil uses local admission
	// alone; successful configured acquisition returns a release callback held
	// through that scheduled round.
	locker            SingletonLocker   // optional distributed singleton lease function
	maintenanceLocker MaintenanceLocker // optional database-heavy maintenance lock callback
	instanceID        string            // singleton lease owner identifier
	// backfillBudget replaces the normal historical work budget when positive
	// for tests. Zero and negative overrides keep the ten-second production
	// round allowance.
	backfillBudget time.Duration // optional historical budget override
}

// NewDashboardAggregationService constructs an idle aggregation runtime with
// its own cancellable context. Bind repositories, settings and the singleton
// locker before Start; StopContext closes admission and waits within the
// caller's shutdown budget.
func NewDashboardAggregationService(repo DashboardAggregationRepository, timingWheel TimingWheel, cfg *Options) *DashboardAggregationService {
	var aggCfg DashboardAggregationConfig
	if cfg != nil {
		aggCfg = cfg.DashboardAgg
	}
	runCtx, runCancel := context.WithCancel(context.Background())
	return &DashboardAggregationService{
		reporter: usageReporter(cfg), runCtx: runCtx, runCancel: runCancel, stopDone: make(chan struct{}),
		repo:        repo,
		timingWheel: timingWheel,
		cfg:         aggCfg,
		instanceID:  uuid.NewString(),
	}
}

// SetDashboardInvalidator binds snapshot eviction before the worker starts.
func (s *DashboardAggregationService) SetDashboardInvalidator(invalidate func()) {
	s.invalidateStats = invalidate
}

// invalidateDashboard evicts snapshots only after a write commits.
func (s *DashboardAggregationService) invalidateDashboard() {
	if s.invalidateStats != nil {
		s.invalidateStats()
	}
}

// SetPreAggregationSettings listens for runtime enable and interval changes
// so an admitted worker can refresh immediately without waiting for a tick.
func (s *DashboardAggregationService) SetPreAggregationSettings(settings AggregationSettings) {
	if s == nil {
		return
	}
	s.settings = settings
	if settings != nil {
		settings.RegisterListener(func(previous, next preaggregation.PreAggregationSettings) {
			if (!previous.Usage.Enabled && next.Usage.Enabled) || previous.Usage.IntervalSeconds != next.Usage.IntervalSeconds {
				// Reset due-time admission before dispatch so the next accepted scheduled
				// round can attempt current settings immediately rather than wait for its
				// previous interval.
				s.lastScheduledAt.Store(0)
				s.runBackground(s.runScheduledAggregation)
			}
		})
	}
}

// SetSingletonLocker binds the scheduled-round lease function before
// concurrent aggregation use. Nil selects local-only admission; successful
// acquisition supplies a release callback whose lifetime covers the admitted
// scheduled round.
func (s *DashboardAggregationService) SetSingletonLocker(locker SingletonLocker) { s.locker = locker }

// SetMaintenanceLocker binds the shared database-heavy maintenance lock held
// while dropping obsolete usage_logs partitions or batch-deleting expired rows.
func (s *DashboardAggregationService) SetMaintenanceLocker(locker MaintenanceLocker) {
	if s == nil {
		return
	}
	s.maintenanceLocker = locker
}

// Start opens runtime task admission once and registers scheduled work when
// deployment and dependencies permit it. Bind dependencies on a nonnil
// receiver and complete Start before beginning StopContext; recurring callback
// registration happens after runtimeMu is released.
//
// Admission opens under runtimeMu even when missing scheduling dependencies or
// disabled deployment prevent recurring work, allowing internal repair to be
// dispatched afterward. Background registration uses that same admission lock
// so StopContext can account for accepted tasks. A stopped runtime stays
// stopped, and repeated Start calls leave its existing admission state in place.
func (s *DashboardAggregationService) Start() {
	if s == nil {
		return
	}
	s.runtimeMu.Lock()
	if s.runtimeStarted || s.runtimeStopped {
		s.runtimeMu.Unlock()
		return
	}
	// Open background admission under runtimeMu before startup dispatch can occur.
	// StopContext takes the same lock to close admission before waiting for accepted tasks.
	s.runtimeStarted = true
	s.runtimeMu.Unlock()

	if s.repo == nil || s.timingWheel == nil {
		return
	}
	if !s.cfg.Enabled {
		s.logMessage("service.dashboard_aggregation", "[DashboardAggregation] Aggregation job is disabled")
		return
	}

	s.timingWheel.ScheduleRecurring("dashboard:aggregation", dashboardAggregationSchedulerTick, func() {
		s.runScheduledAggregation()
	})
	s.runBackground(s.runScheduledAggregation)
	s.logMessage("service.dashboard_aggregation", "[DashboardAggregation] Aggregation job started (scheduler_tick=%v, lookback=%ds)", dashboardAggregationSchedulerTick, s.cfg.LookbackSeconds)
}

// TriggerBackfill persists a manual target and cursor truncated to UTC hours,
// then requests immediate work. Deployment backfill settings, increasing bounds
// and the positive elapsed-range limit are checked before publishing work.
//
// The field-specific request update keeps live progress under its separate
// ownership. Successful persistence resets historical and scheduled admission
// times so an admitted round can read a durable target. Dispatch can be ignored
// before Start or after shutdown while the request remains stored. Inputs
// within one UTC hour can persist equal target and cursor values.
func (s *DashboardAggregationService) TriggerBackfill(start, end time.Time) error {
	if s == nil || s.repo == nil {
		return errors.New("aggregation service is not initialized")
	}
	if !s.cfg.BackfillEnabled {
		s.logMessage("service.dashboard_aggregation", "[DashboardAggregation] Backfill rejected: backfill_enabled=false")
		return ErrDashboardBackfillDisabled
	}
	if !end.After(start) {
		return errors.New("invalid backfill time range")
	}
	if s.cfg.BackfillMaxDays > 0 {
		// The manual range cap measures elapsed days, including DST duration differences.
		maxRange := time.Duration(s.cfg.BackfillMaxDays) * 24 * time.Hour
		if end.Sub(start) > maxRange {
			return ErrDashboardBackfillTooLarge
		}
	}
	ctx, cancel := context.WithTimeout(s.operationContext(), defaultDashboardAggregationTimeout)
	defer cancel()
	state, err := s.readAnalyticsState(ctx)
	if err != nil {
		return err
	}
	// Hour-aligned requests match the buckets processed by manual backfill.
	requestedStart := start.UTC().Truncate(time.Hour)
	// Use an exclusive UTC-hour cursor, omitting any fractional end hour.
	requestedCursor := end.UTC().Truncate(time.Hour)
	// Persist hour-aligned target and cursor together before signaling work. The
	// field-specific request update keeps concurrent live progress owned by its separate flow.
	state.ManualBackfillStart = timePointer(requestedStart)
	state.ManualBackfillCursor = timePointer(requestedCursor)
	state.Phase = "backfill"
	if err := s.updateAnalyticsState(ctx, state, AnalyticsManualRequest); err != nil {
		return err
	}
	// Persist the target before resetting historical and scheduled admission times.
	// The next accepted round can then read this request under its ordinary lease and budget.
	s.lastBackfillAt.Store(0)
	s.TriggerNow()
	return nil
}

// TriggerRecomputeRange requests deletion repair for a strictly increasing
// range. Calls before Start or after shutdown can return nil while leaving the
// repair unstarted; nil acknowledges validation and the dispatch request.
//
// Admitted work derives each attempt's thirty-minute timeout from the runtime
// context. An occupied local slot permits up to three attempts, with a
// five-second wait after each occupied-slot result. Other failures are logged
// and end that task. Runtime cancellation interrupts retry waits and
// context-aware storage, while recomputeRange controls local write admission.
func (s *DashboardAggregationService) TriggerRecomputeRange(start, end time.Time) error {
	if s == nil || s.repo == nil {
		return errors.New("aggregation service is not initialized")
	}
	if !end.After(start) {
		return errors.New("invalid recalculation time range")
	}

	s.runBackground(func() {
		// Repair can collide with the local scheduled slot. Bound retries so an
		// occupied runtime does not retain this deletion-repair task indefinitely.
		const maxRetries = 3
		for range maxRetries {
			ctx, cancel := context.WithTimeout(s.operationContext(), defaultDashboardAggregationBackfillTimeout)
			err := s.recomputeRange(ctx, start, end)
			cancel()
			if err == nil {
				return
			}
			if !errors.Is(err, errDashboardAggregationRunning) {
				s.logMessage("service.dashboard_aggregation", "[INFO] [DashboardAggregation] Recalculation failed: %v", err)
				return
			}
			// Wait between occupied-slot retries under the runtime cancellation signal
			// so shutdown can release this registered repair task before another attempt starts.
			select {
			case <-s.operationContext().Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
		s.logMessage("service.dashboard_aggregation", "[DashboardAggregation] Recalculation abandoned: aggregation job remains busy")
	})
	return nil
}

// recomputeRange replaces the affected multidimensional buckets under the
// same local admission slot and singleton lease as scheduled work. Repair
// never publishes live progress or extends historical coverage.
func (s *DashboardAggregationService) recomputeRange(ctx context.Context, start, end time.Time) error {
	// Admit one local range-writing sequence and release its flag on every exit.
	// Competing scheduled or repair tasks leave this active sequence in control of progress.
	if !atomic.CompareAndSwapInt32(&s.running, 0, 1) {
		return errDashboardAggregationRunning
	}
	defer atomic.StoreInt32(&s.running, 0)

	// Acquire the distributed singleton lease so cleanup repair cannot race with
	// scheduled aggregation or backfill running on another instance.
	release, ok := s.acquireSingleton(ctx)
	if !ok {
		return errDashboardAggregationRunning
	}
	if release != nil {
		defer release()
	}

	jobStart := time.Now().UTC()
	if err := s.repo.RecomputeUsageAnalyticsRange(ctx, start, end); err != nil {
		return err
	}
	s.invalidateDashboard()
	s.logMessage("service.dashboard_aggregation", "[DashboardAggregation] Recalculation completed (start=%s end=%s duration=%s)",
		start.UTC().Format(time.RFC3339),
		end.UTC().Format(time.RFC3339),
		time.Since(jobStart).String(),
	)
	return nil
}

// runScheduledAggregation performs an eligible live round and its bounded
// historical and retention work. Deployment-disabled services return immediately,
// matching the documented deployment gate. When deployment aggregation is
// enabled but the runtime usage switch is disabled, it delegates to
// runScheduledMaintenance so usage_logs partition preparation and retention
// cleanup continue on their own throttled cadence without writing rollups.
//
// When enabled, it acquires the local running flag before consuming schedule
// time, then takes the singleton lease. Start and progress both use the
// analytics singleton. A failed state read or publication cannot advance
// coverage. Maintenance still runs under the same lease.
func (s *DashboardAggregationService) runScheduledAggregation() {
	if s == nil || s.repo == nil || !s.cfg.Enabled {
		return
	}
	if !s.usageEnabled(s.operationContext()) {
		s.runScheduledMaintenance()
		return
	}
	// Admit one local range-writing sequence and release its flag on every exit.
	// Competing scheduled or repair tasks leave this active sequence in control of progress.
	if !atomic.CompareAndSwapInt32(&s.running, 0, 1) {
		return
	}
	defer atomic.StoreInt32(&s.running, 0)
	// Acquire execution before consuming the wakeup. TriggerNow can reset the
	// schedule while another job is active, and that new request must remain available.
	if !s.scheduledRunDue(time.Now()) {
		return
	}

	jobStart := time.Now().UTC()
	ctx, cancel := context.WithTimeout(s.operationContext(), defaultDashboardAggregationTimeout)
	defer cancel()

	// Acquire the singleton lease before rollup and watermark writes so scheduled
	// work from another instance cannot publish competing progress during this admitted round.
	release, ok := s.acquireSingleton(ctx)
	if !ok {
		return
	}
	defer release()

	now := time.Now().UTC()
	// Run throttled retention before releasing the lease even when live
	// aggregation fails, so rollup errors cannot starve raw-log or dedup cleanup.
	defer s.invalidateDashboard()
	defer s.maybeCleanupRetention(ctx, now)
	state, err := s.repo.ApplyUsageAnalyticsState(ctx, AnalyticsStateChange{
		Kind: AnalyticsRunStarted, State: UsageAnalyticsAggregationState{Phase: "live", LastRunAt: timePointer(now)},
	})
	if err != nil {
		s.logMessage("service.dashboard_aggregation", "[DashboardAggregation] Failed to load live progress: %v", err)
		return
	}
	last := state.LiveWatermark
	lookback := time.Duration(s.cfg.LookbackSeconds) * time.Second
	epoch := time.Unix(0, 0).UTC()
	start := last.Add(-lookback)
	if !last.After(epoch) {
		// Uninitialized progress starts with recent live data. Older retained hours
		// advance through bounded reverse backfill, keeping the first live round limited.
		start = now.Add(-lookback)
	} else if start.After(now) {
		// A future stored watermark cannot supply a usable start. Restore recent
		// lookback so this round can refresh current data before historical work.
		start = now.Add(-lookback)
	}
	if !now.After(start) {
		s.maybeEnsureUsageLogsPartitions(ctx, now)
	}
	if err := s.aggregateLiveRange(ctx, start, now); err != nil {
		s.logMessage("service.dashboard_aggregation", "[INFO] [DashboardAggregation] Aggregation failed: %v", err)
		s.markAnalyticsRunFailed(ctx, now, jobStart, err)
		return
	}

	// Leave failed progress eligible for an overlapping retry. Never begin
	// historical work against an unpublished live range.
	if err := s.markAnalyticsLiveSuccess(ctx, now, start, jobStart); err != nil {
		s.logMessage("service.dashboard_aggregation", "[DashboardAggregation] Failed to publish live progress: %v", err)
		s.markAnalyticsRunFailed(ctx, now, jobStart, err)
		return
	}
	slog.Debug("[DashboardAggregation] Aggregation completed", "start", start, "end", now, "duration", time.Since(jobStart))
	s.runHistoricalBackfill(ctx, now)
}

// runScheduledMaintenance runs throttled partition preparation and retention
// cleanup while deployment aggregation is enabled and the runtime usage switch
// is disabled. It returns without taking local admission or the singleton lease
// when neither task is due, and leaves lastScheduledAt unchanged so re-enabling
// aggregation can proceed immediately.
func (s *DashboardAggregationService) runScheduledMaintenance() {
	if s == nil || s.repo == nil || !s.cfg.Enabled {
		return
	}
	now := time.Now().UTC()
	if !s.partitionEnsureDue(now) && !s.retentionCleanupDue(now) {
		return
	}
	if !atomic.CompareAndSwapInt32(&s.running, 0, 1) {
		return
	}
	defer atomic.StoreInt32(&s.running, 0)

	ctx, cancel := context.WithTimeout(s.operationContext(), defaultDashboardAggregationTimeout)
	defer cancel()
	release, ok := s.acquireSingleton(ctx)
	if !ok {
		return
	}
	defer release()

	now = time.Now().UTC()
	s.maybeEnsureUsageLogsPartitions(ctx, now)
	s.maybeCleanupRetention(ctx, now)
	s.invalidateDashboard()
}

// aggregateHourlyRange prepares partitions before rebuilding UTC hours.
// Existing partitions can still accept writes when preparation fails.
func (s *DashboardAggregationService) aggregateHourlyRange(ctx context.Context, start, end time.Time) error {
	if !end.After(start) {
		return nil
	}
	s.ensureUsageLogsPartitions(ctx, end)
	return s.repo.AggregateUsageAnalyticsHourlyRange(ctx, start, end)
}

// aggregateLiveRange refreshes hourly data before rebuilding touched closed
// UTC dates. An hourly error ends the operation before any daily writes.
//
// The start's UTC midnight and end's UTC midnight bound the daily rebuild.
// This refreshes yesterday repeatedly while the live lookback still crosses
// midnight, absorbing late rows into its closed-day bucket. When the lookback
// lies within the current UTC day, no closed date is rebuilt by this path.
func (s *DashboardAggregationService) aggregateLiveRange(ctx context.Context, start, end time.Time) error {
	if err := s.aggregateHourlyRange(ctx, start, end); err != nil {
		return err
	}
	// Late records can still enter yesterday while live lookback crosses midnight.
	// Rebuild touched closed dates after hourly writes so daily reports receive those updates.
	dayStart := truncateToDayUTC(start)
	closedDayEnd := truncateToDayUTC(end)
	if !closedDayEnd.After(dayStart) {
		return nil
	}
	return s.repo.RebuildUsageAnalyticsDailyRange(ctx, dayStart, closedDayEnd)
}

// aggregateAutomaticBackfillHour writes an automatic historical chunk and
// rebuilds a day when its boundary becomes complete. An hourly failure skips the day rebuild.
//
// Reaching UTC midnight marks a fully processed date; reaching oldestHour can
// finish a retained partial date. In either case, daily rebuilding finishes
// before this helper succeeds, allowing the caller to publish its cursor
// afterward. A daily error therefore keeps that hour eligible for a later
// retry.
func (s *DashboardAggregationService) aggregateAutomaticBackfillHour(ctx context.Context, start, end, oldestHour time.Time) error {
	if err := s.aggregateHourlyRange(ctx, start, end); err != nil {
		return err
	}
	// Compare completed chunk boundaries at the stored UTC-hour bucket
	// precision.
	chunkStart := start.UTC().Truncate(time.Hour)
	if chunkStart.Hour() != 0 && !chunkStart.Equal(oldestHour.UTC().Truncate(time.Hour)) {
		return nil
	}
	dayStart := truncateToDayUTC(chunkStart)
	return s.repo.RebuildUsageAnalyticsDailyRange(ctx, dayStart, dayStart.AddDate(0, 0, 1))
}

// ensureUsageLogsPartitions runs partition preparation, logs failures, and
// advances lastPartitionEnsure monotonically so historical backfills cannot
// rewind a newer successful check timestamp.
func (s *DashboardAggregationService) ensureUsageLogsPartitions(ctx context.Context, now time.Time) {
	if err := s.repo.EnsureUsageLogsPartitions(ctx, now); err != nil {
		s.logMessage("service.dashboard_aggregation", "[INFO] [DashboardAggregation] Partition check failed: %v", err)
		return
	}
	if lastAny := s.lastPartitionEnsure.Load(); lastAny != nil {
		if last, ok := lastAny.(time.Time); ok && !now.After(last) {
			return
		}
	}
	s.lastPartitionEnsure.Store(now)
}

// maybeEnsureUsageLogsPartitions runs partition preparation when the throttle
// interval has elapsed or no check has succeeded yet.
func (s *DashboardAggregationService) maybeEnsureUsageLogsPartitions(ctx context.Context, now time.Time) {
	if !s.partitionEnsureDue(now) {
		return
	}
	s.ensureUsageLogsPartitions(ctx, now)
}

// partitionEnsureDue reports whether partition preparation is outside its cooldown.
func (s *DashboardAggregationService) partitionEnsureDue(now time.Time) bool {
	return !recentTimestamp(&s.lastPartitionEnsure, now, dashboardAggregationPartitionInterval)
}

// retentionCleanupDue reports whether retention cleanup is outside its cooldown.
func (s *DashboardAggregationService) retentionCleanupDue(now time.Time) bool {
	return !recentTimestamp(&s.lastRetentionCleanup, now, dashboardAggregationRetentionInterval)
}

// recentTimestamp reports whether slot holds a timestamp strictly within interval of now.
func recentTimestamp(slot *atomic.Value, now time.Time, interval time.Duration) bool {
	lastAny := slot.Load()
	if lastAny == nil {
		return false
	}
	last, ok := lastAny.(time.Time)
	return ok && now.Sub(last) < interval
}

// maybeCleanupRetention attempts configured rollup, original-row and
// billing-dedup cleanup using cutoffs derived from now. A successful prior
// cleanup suppresses another attempt within six hours measured against the
// supplied instant.
//
// Each selected operation still runs after an earlier failure, so one call can
// finish some cleanup targets while leaving others unfinished. The shared
// lastRetentionCleanup timestamp advances only when all selected operations
// succeed. Failures are logged and retain the previous timestamp, allowing a
// later admitted round to retry the incomplete retention pass.
func (s *DashboardAggregationService) maybeCleanupRetention(ctx context.Context, now time.Time) {
	// Throttle from the last fully successful cleanup, allowing failed retention
	// operations to be attempted again on a later round instead of consuming the interval.
	if !s.retentionCleanupDue(now) {
		return
	}

	hourlyCutoff := now.AddDate(0, 0, -s.cfg.Retention.HourlyDays)
	dailyCutoff := now.AddDate(0, 0, -s.cfg.Retention.DailyDays)
	usageCutoff := now.AddDate(0, 0, -s.cfg.Retention.UsageLogsDays)
	dedupCutoff := now.AddDate(0, 0, -s.cfg.Retention.UsageBillingDedupDays)

	// Independent retention operations still run after a sibling fails.
	aggErr := s.repo.CleanupUsageAnalytics(ctx, hourlyCutoff, dailyCutoff)
	if aggErr != nil {
		s.logMessage("service.dashboard_aggregation", "[DashboardAggregation] Analytics retention cleanup failed: %v", aggErr)
	}
	usageErr := s.cleanupUsageLogsWithMaintenanceLock(ctx, usageCutoff)
	if usageErr != nil {
		s.logMessage("service.dashboard_aggregation", "[INFO] [DashboardAggregation] usage_logs retention cleanup failed: %v", usageErr)
	}
	dedupErr := s.repo.CleanupUsageBillingDedup(ctx, dedupCutoff)
	if dedupErr != nil {
		s.logMessage("service.dashboard_aggregation", "[INFO] [DashboardAggregation] usage_billing_dedup retention cleanup failed: %v", dedupErr)
	}
	// Publish the shared retention timestamp only after every selected cleanup
	// succeeds. Any failed operation leaves the next admitted round eligible to retry cleanup.
	if aggErr == nil && usageErr == nil && dedupErr == nil {
		s.lastRetentionCleanup.Store(now)
	}
}

// TriggerNow clears scheduled admission time and requests a background
// aggregation attempt. Nil services return immediately; dispatch is accepted
// only by a started runtime that has not begun shutdown.
func (s *DashboardAggregationService) TriggerNow() {
	if s == nil {
		return
	}
	// Reset due-time admission before dispatch so the next accepted scheduled
	// round can attempt current settings immediately rather than wait for its
	// previous interval.
	s.lastScheduledAt.Store(0)
	s.runBackground(s.runScheduledAggregation)
}

// RuntimeStatus returns analytics progress for the settings page, or
// unavailable when that capability is absent. Read failures report error,
// runtime disablement overrides the phase, and lag is clamped to nonnegative
// whole seconds. Returned progress pointers retain the state reader's storage,
// so callers treat those pointed-to timestamps as immutable.
func (s *DashboardAggregationService) RuntimeStatus(ctx context.Context) preaggregation.PreAggregationRuntimeStatus {
	status := preaggregation.PreAggregationRuntimeStatus{Phase: "unavailable"}
	if s == nil || s.repo == nil {
		return status
	}
	state, err := s.readAnalyticsState(ctx)
	if err != nil {
		status.Phase = "error"
		status.LastError = err.Error()
		return status
	}
	status.Phase = state.Phase
	if !s.usageEnabled(ctx) {
		status.Phase = "disabled"
	}
	if !state.LiveWatermark.IsZero() && state.LiveWatermark.After(time.Unix(0, 0)) {
		watermark := state.LiveWatermark.UTC()
		status.LiveWatermark = &watermark
		// Future watermark values display zero lag; fractional seconds are discarded.
		status.LagSeconds = maxInt64(0, int64(time.Since(watermark).Seconds()))
	}
	status.CoverageStart = state.CoverageStart
	status.SourceOldestAt = state.SourceOldestAt
	status.LastRunAt = state.LastRunAt
	status.LastSuccessAt = state.LastSuccessAt
	status.LastErrorAt = state.LastErrorAt
	status.LastError = state.LastError
	status.LastDurationMS = state.LastDurationMS
	return status
}

// usageEnabled reports whether deployment and runtime settings permit
// scheduled usage work. Nil services or disabled deployment return false;
// eligible services without a settings reader use the deployment enablement
// alone.
func (s *DashboardAggregationService) usageEnabled(ctx context.Context) bool {
	if s == nil || !s.cfg.Enabled {
		return false
	}
	if s.settings == nil {
		return true
	}
	return s.settings.UsageEnabled(ctx)
}

// scheduledRunDue claims a due schedule timestamp using the runtime interval
// when one is bound. Nonpositive intervals select one minute, and a recent
// positive timestamp rejects another scheduled attempt.
//
// The atomic compare-and-swap publishes the new timestamp only if the value
// read for eligibility remains current. Callers acquire the running slot
// before this helper so an occupied round cannot consume a TriggerNow reset.
// The helper therefore coordinates timing admission separately from the
// runtime's task registration and distributed lease acquisition.
func (s *DashboardAggregationService) scheduledRunDue(now time.Time) bool {
	interval := time.Duration(s.cfg.IntervalSeconds) * time.Second
	if s.settings != nil {
		interval = time.Duration(s.settings.Resolve(s.operationContext()).Usage.IntervalSeconds) * time.Second
	}
	if interval <= 0 {
		interval = time.Minute
	}
	last := s.lastScheduledAt.Load()
	if last > 0 && now.Sub(time.Unix(0, last)) < interval {
		return false
	}
	// Eligibility used the observed timestamp. Publish only while it still matches
	// so a concurrent reset or schedule claim can make this attempted admission lose.
	return s.lastScheduledAt.CompareAndSwap(last, now.UnixNano())
}

// markAnalyticsLiveSuccess publishes progress only after every affected bucket
// has committed. The locked merge initializes missing cursors without replacing
// historical progress or a concurrent manual request.
func (s *DashboardAggregationService) markAnalyticsLiveSuccess(ctx context.Context, now, start, jobStart time.Time) error {
	coverage := start.UTC().Truncate(time.Hour)
	state := UsageAnalyticsAggregationState{
		LiveWatermark: now, CoverageStart: &coverage, BackfillCursor: &coverage,
		PerformanceCoverageStart: &coverage, ModelMetricsCoverageStart: &coverage, ModelMetricsBackfillCursor: &coverage,
		Phase: "idle", LastSuccessAt: &now, LastDurationMS: time.Since(jobStart).Milliseconds(),
	}
	return s.updateAnalyticsState(ctx, &state, AnalyticsLiveSuccess)
}

// markAnalyticsRunFailed only writes the fields owned by the failed run.
// Reading or replacing other progress here could hide concurrent work.
func (s *DashboardAggregationService) markAnalyticsRunFailed(ctx context.Context, now, jobStart time.Time, runErr error) {
	state := UsageAnalyticsAggregationState{Phase: "error", LastError: runErr.Error(), LastErrorAt: &now, LastDurationMS: time.Since(jobStart).Milliseconds()}
	if err := s.updateAnalyticsState(ctx, &state, AnalyticsRunFailed); err != nil {
		s.logMessage("service.dashboard_aggregation", "[DashboardAggregation] Failed to record aggregation error %v: %v", runErr, err)
	}
}

// runHistoricalBackfill advances automatic retained-history coverage unless a
// complete manual request takes precedence. It admits at most one historical
// round per minute and processes at most twenty-four reverse UTC-hour chunks
// within its work budget.
//
// An automatic chunk rebuilds any newly completed date before cursor
// publication. A deadline after completed chunks requests a pause with saved
// progress; a first-chunk deadline reports failure. Successful chunks publish
// field-specific coverage and cursor changes, and a persistence error ends
// the round before another hour begins.
func (s *DashboardAggregationService) runHistoricalBackfill(ctx context.Context, now time.Time) {
	if s.repo == nil {
		return
	}
	// Bound historical rounds independently of live scheduling. Claim this minute's
	// attempt atomically so another invocation cannot advance the same saved cursor concurrently.
	last := s.lastBackfillAt.Load()
	if last > 0 && now.Sub(time.Unix(0, last)) < time.Minute {
		return
	}
	if !s.lastBackfillAt.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	state, err := s.readAnalyticsState(ctx)
	// Without readable progress this round cannot choose a trustworthy reverse
	// cursor. Leave persisted coverage as supplied and let a later admitted
	// round retry the state read.
	if err != nil {
		return
	}
	if state.ManualBackfillStart != nil && state.ManualBackfillCursor != nil {
		s.runManualHistoricalBackfill(ctx, state, now)
		return
	}
	if state.SourceOldestAt == nil {
		oldest, oldestErr := s.repo.GetOldestUsageLogTime(ctx)
		// An unreadable source beginning cannot anchor reverse coverage. Leave
		// historical progress for a later round while completed live work remains
		// available.
		if oldestErr != nil {
			return
		}
		state.SourceOldestAt = oldest
	}
	if state.SourceOldestAt == nil {
		return
	}
	// Retained-source coverage begins at its enclosing UTC-hour bucket.
	oldestHour := state.SourceOldestAt.UTC().Truncate(time.Hour)
	cursor := now.UTC().Truncate(time.Hour)
	if state.BackfillCursor != nil {
		cursor = state.BackfillCursor.UTC().Truncate(time.Hour)
	}
	if !cursor.After(oldestHour) {
		state.Phase = "idle"
		state.CoverageStart = timePointer(oldestHour)
		state.BackfillCursor = timePointer(oldestHour)
		if err := s.updateAnalyticsState(ctx, state, AnalyticsAutomaticProgress); err != nil {
			return
		}
		if s.preferModelMetrics && s.runModelMetricsHistoricalBackfill(ctx, state, now, oldestHour) {
			s.preferModelMetrics = false
			return
		}
		if s.runPerformanceHistoricalBackfill(ctx, state, now, oldestHour) {
			s.preferModelMetrics = true
			return
		}
		if !s.preferModelMetrics && s.runModelMetricsHistoricalBackfill(ctx, state, now, oldestHour) {
			return
		}
		s.checkRetainedHistory(ctx, now, oldestHour)
		return
	}

	started := time.Now()
	budget := s.resolveBackfillBudget()
	var previousIterationDuration time.Duration
	state.Phase = "backfill"
	// Phase or completed-target publication is best effort here. If persistence
	// fails, the stored request remains available for a later admitted round.
	_ = s.updateAnalyticsState(ctx, state, AnalyticsAutomaticProgress)
	for processed := range dashboardAggregationBackfillMaxHours {
		chunkStart := cursor.Add(-time.Hour)
		if chunkStart.Before(oldestHour) {
			chunkStart = oldestHour
		}
		remaining := budget - time.Since(started)
		if !shouldStartBackfillChunk(processed, remaining, previousIterationDuration) {
			s.pauseHistoricalBackfill(ctx, state, started)
			return
		}
		iterationStarted := time.Now()
		// Give this hour the remaining round budget so context-aware SQL cannot use
		// an independent full timeout after earlier chunks have consumed part of the allowance.
		chunkCtx, cancel := context.WithTimeout(ctx, remaining)
		chunkErr := s.aggregateAutomaticBackfillHour(chunkCtx, chunkStart, cursor, oldestHour)
		chunkContextErr := chunkCtx.Err()
		cancel()
		if chunkErr != nil {
			if errors.Is(chunkContextErr, context.DeadlineExceeded) {
				// Completed chunks already have durable progress. A later deadline requests
				// normal pause, while failure before any completed hour is recorded as an error.
				if processed > 0 {
					s.pauseHistoricalBackfill(ctx, state, started)
					return
				}
				timeoutErr := fmt.Errorf("backfill for one hour exceeded the %s work budget", budget)
				s.markAnalyticsRunFailed(ctx, time.Now().UTC(), started, timeoutErr)
				return
			}
			s.markAnalyticsRunFailed(ctx, time.Now().UTC(), started, chunkErr)
			return
		}
		cursor = chunkStart
		state.CoverageStart = timePointer(cursor)
		state.BackfillCursor = timePointer(cursor)
		state.LastSuccessAt = timePointer(time.Now().UTC())
		state.LastError = ""
		state.LastErrorAt = nil
		state.LastDurationMS = time.Since(started).Milliseconds()
		if !cursor.After(oldestHour) {
			state.Phase = "idle"
		} else {
			state.Phase = "backfill"
		}
		// Publish this completed chunk before admitting another hour. Failed persistence
		// leaves the stored cursor eligible for repeat work and ends this round's advancement.
		if err := s.updateAnalyticsState(ctx, state, AnalyticsAutomaticProgress); err != nil {
			return
		}
		previousIterationDuration = time.Since(iterationStarted)
		if !cursor.After(oldestHour) {
			return
		}
	}
}

// checkRetainedHistory probes one closed day per idle backfill round. The
// cursor is only an optimization: probes are idempotent after a restart.
// Never rebuild from a day clipped by hourly retention or from expired logs.
func (s *DashboardAggregationService) checkRetainedHistory(ctx context.Context, now, oldest time.Time) {
	retention := s.cfg.Retention
	days := min(retention.HourlyDays, retention.DailyDays)
	if days <= 0 {
		return
	}
	end := truncateToDayUTC(now)
	day := end.AddDate(0, 0, 1-days)
	if first := truncateToDayUTC(oldest); first.After(day) {
		day = first
	}
	if s.nextHistoryCheck.After(day) {
		day = s.nextHistoryCheck
	}
	if !day.Before(end) {
		return
	}
	repairCtx, cancel := context.WithTimeout(ctx, s.resolveBackfillBudget())
	defer cancel()
	rawRetained := !day.Before(now.AddDate(0, 0, -retention.UsageLogsDays))
	if err := s.repo.RepairUsageAnalyticsDay(repairCtx, day, rawRetained); err != nil {
		s.logMessage("service.dashboard_aggregation", "[DashboardAggregation] Failed to check UTC date %s: %v", day.Format(time.DateOnly), err)
		return
	}
	s.nextHistoryCheck = day.AddDate(0, 0, 1)
}

// runPerformanceHistoricalBackfill uses an independent reverse cursor so an
// upgrade never resets or republishes the main usage coverage.
func (s *DashboardAggregationService) runPerformanceHistoricalBackfill(ctx context.Context, state *UsageAnalyticsAggregationState, now, oldestHour time.Time) bool {
	repo, ok := s.repo.(PerformanceAggregationRepository)
	if !ok || state == nil || state.PerformanceCoverageStart == nil {
		return false
	}
	return s.runMetricBackfill(ctx, state, now, oldestHour, metricBackfill{
		name: "Usage performance", kind: AnalyticsPerformanceProgress,
		cursor:  state.PerformanceCoverageStart,
		write:   repo.BackfillUsagePerformanceHour,
		advance: func(cursor time.Time) { state.PerformanceCoverageStart = timePointer(cursor) },
	})
}

// runModelMetricsHistoricalBackfill catches up marketplace metrics using their
// own coverage and cursor after the main hourly rollups are available.
func (s *DashboardAggregationService) runModelMetricsHistoricalBackfill(ctx context.Context, state *UsageAnalyticsAggregationState, now, oldestHour time.Time) bool {
	repo, ok := s.repo.(GroupModelMetricsAggregationRepository)
	if !ok || state == nil {
		return false
	}
	return s.runMetricBackfill(ctx, state, now, oldestHour, metricBackfill{
		name: "Model metrics", kind: AnalyticsModelMetricsProgress,
		cursor: state.ModelMetricsBackfillCursor,
		write:  repo.AggregateGroupModelMetricsHourlyRange,
		advance: func(cursor time.Time) {
			state.ModelMetricsCoverageStart = timePointer(cursor)
			state.ModelMetricsBackfillCursor = timePointer(cursor)
		},
	})
}

// runMetricBackfill reports whether this job used the round. Each successful
// UTC hour is committed before publishing progress. A failed hour remains
// eligible for retry without changing the primary analytics phase.
func (s *DashboardAggregationService) runMetricBackfill(ctx context.Context, state *UsageAnalyticsAggregationState, now, oldestHour time.Time, job metricBackfill) bool {
	targetHour := oldestHour.UTC().Truncate(time.Hour)
	if s.cfg.Retention.HourlyDays > 0 {
		// Avoid scanning history older than the hourly retention horizon because
		// retention cleanup removes those buckets immediately afterward.
		retentionFloor := now.UTC().AddDate(0, 0, -s.cfg.Retention.HourlyDays).Truncate(time.Hour)
		if retentionFloor.After(targetHour) {
			targetHour = retentionFloor
		}
	}
	cursor := now.UTC().Truncate(time.Hour)
	if job.cursor != nil {
		cursor = job.cursor.UTC().Truncate(time.Hour)
	}
	if !cursor.After(targetHour) {
		if job.kind == AnalyticsModelMetricsProgress && (state.ModelMetricsCoverageStart == nil || state.ModelMetricsCoverageStart.After(targetHour)) {
			job.advance(targetHour)
			_ = s.updateAnalyticsState(ctx, state, job.kind)
		}
		return false
	}
	started := time.Now()
	budget := s.resolveBackfillBudget()
	var previousIterationDuration time.Duration
	for processed := range dashboardAggregationBackfillMaxHours {
		chunkStart := cursor.Add(-time.Hour)
		if chunkStart.Before(targetHour) {
			chunkStart = targetHour
		}
		remaining := budget - time.Since(started)
		if !shouldStartBackfillChunk(processed, remaining, previousIterationDuration) {
			return true
		}
		iterationStarted := time.Now()
		// Bound each hourly backfill scan to the remaining round budget so a slow
		// hour cannot overrun the shared ten-second background slice.
		chunkCtx, cancel := context.WithTimeout(ctx, remaining)
		chunkErr := job.write(chunkCtx, chunkStart, cursor)
		chunkContextErr := chunkCtx.Err()
		cancel()
		if chunkErr != nil {
			// Leave the prior cursor intact so the next scheduled round resumes from
			// this hour without failing main analytics. Log first-hour timeouts and
			// query errors so stalled backfill stays visible, while staying quiet on
			// shutdown cancellation or normal multi-hour budget pauses.
			if errors.Is(ctx.Err(), context.Canceled) {
				return true
			}
			if errors.Is(chunkContextErr, context.DeadlineExceeded) && ctx.Err() == nil {
				if processed == 0 {
					s.logMessage("service.dashboard_aggregation", "[WARN] [DashboardAggregation] %s backfill for hour %s exceeded the %s work budget: %v",
						job.name, chunkStart.Format(time.RFC3339),
						budget,
						chunkErr,
					)
				}
				return true
			}
			s.logMessage("service.dashboard_aggregation", "[WARN] [DashboardAggregation] %s backfill failed for hour %s: %v",
				job.name, chunkStart.Format(time.RFC3339),
				chunkErr,
			)
			return true
		}
		cursor = chunkStart
		job.advance(cursor)
		if err := s.updateAnalyticsState(ctx, state, job.kind); err != nil {
			return true
		}
		previousIterationDuration = time.Since(iterationStarted)
		if !cursor.After(targetHour) {
			return true
		}
	}
	return true
}

// runManualHistoricalBackfill recomputes the observed manual range backward
// toward its UTC-hour target. Missing request fields return immediately; an
// already-completed target requests clearing its independent manual cursor.
//
// Each successful chunk finishes range writes before manual cursor
// publication and can extend automatic coverage only where its interval
// touches that coverage. Persistence compares the observed manual request
// through updateAnalyticsState, so a replaced request ends older progress.
// Round limits and deadline handling preserve completed chunks for later
// resumption, with first-chunk failure recorded separately.
func (s *DashboardAggregationService) runManualHistoricalBackfill(ctx context.Context, state *UsageAnalyticsAggregationState, now time.Time) {
	if state == nil || state.ManualBackfillStart == nil || state.ManualBackfillCursor == nil {
		return
	}
	// Process persisted manual targets at the UTC-hour bucket precision.
	target := state.ManualBackfillStart.UTC().Truncate(time.Hour)
	cursor := state.ManualBackfillCursor.UTC().Truncate(time.Hour)
	// A saved request may outlive its source. Do not replace healthy buckets
	// with empty raw hours or rebuild a day clipped by hourly retention.
	if days := s.cfg.Retention.UsageLogsDays; days > 0 {
		floor := now.UTC().AddDate(0, 0, -days).Add(time.Hour - time.Nanosecond).Truncate(time.Hour)
		if target.Before(floor) {
			target = floor
		}
	}
	if days := s.cfg.Retention.HourlyDays; days > 0 {
		floor := truncateToDayUTC(now).AddDate(0, 0, 1-days)
		if target.Before(floor) {
			target = floor
		}
	}
	if !cursor.After(target) {
		state.ManualBackfillStart = nil
		state.ManualBackfillCursor = nil
		state.Phase = "idle"
		// Phase or completed-target publication is best effort here. If persistence
		// fails, the stored request remains available for a later admitted round.
		_ = s.updateAnalyticsState(ctx, state, AnalyticsManualProgress)
		return
	}

	started := time.Now()
	budget := s.resolveBackfillBudget()
	var previousIterationDuration time.Duration
	state.Phase = "backfill"
	// Phase or completed-target publication is best effort here. If persistence
	// fails, the stored request remains available for a later admitted round.
	_ = s.updateAnalyticsState(ctx, state, AnalyticsManualProgress)
	for processed := range dashboardAggregationBackfillMaxHours {
		chunkEnd := cursor
		chunkStart := cursor.Add(-time.Hour)
		if chunkStart.Before(target) {
			chunkStart = target
		}
		remaining := budget - time.Since(started)
		if !shouldStartBackfillChunk(processed, remaining, previousIterationDuration) {
			s.pauseHistoricalBackfill(ctx, state, started)
			return
		}
		iterationStarted := time.Now()
		// Give this hour the remaining round budget so context-aware SQL cannot use
		// an independent full timeout after earlier chunks have consumed part of the allowance.
		chunkCtx, cancel := context.WithTimeout(ctx, remaining)
		s.ensureUsageLogsPartitions(chunkCtx, chunkEnd)
		chunkErr := s.repo.AggregateUsageAnalyticsRange(chunkCtx, chunkStart, chunkEnd)
		chunkContextErr := chunkCtx.Err()
		cancel()
		if chunkErr != nil {
			if errors.Is(chunkContextErr, context.DeadlineExceeded) {
				// Completed chunks already have durable progress. A later deadline requests
				// normal pause, while failure before any completed hour is recorded as an error.
				if processed > 0 {
					s.pauseHistoricalBackfill(ctx, state, started)
					return
				}
				timeoutErr := fmt.Errorf("backfill for one hour exceeded the %s work budget", budget)
				s.markAnalyticsRunFailed(ctx, time.Now().UTC(), started, timeoutErr)
				return
			}
			s.markAnalyticsRunFailed(ctx, time.Now().UTC(), started, chunkErr)
			return
		}

		cursor = chunkStart
		extendUsageAnalyticsCoverage(state, chunkStart, chunkEnd)
		state.ManualBackfillCursor = timePointer(cursor)
		state.LastSuccessAt = timePointer(time.Now().UTC())
		state.LastError = ""
		state.LastErrorAt = nil
		state.LastDurationMS = time.Since(started).Milliseconds()
		if !cursor.After(target) {
			state.ManualBackfillStart = nil
			state.ManualBackfillCursor = nil
			state.Phase = "idle"
		} else {
			state.Phase = "backfill"
		}
		// Publish this completed chunk before admitting another hour. Failed persistence
		// leaves the stored cursor eligible for repeat work and ends this round's advancement.
		if err := s.updateAnalyticsState(ctx, state, AnalyticsManualProgress); err != nil {
			return
		}
		previousIterationDuration = time.Since(iterationStarted)
		if !cursor.After(target) {
			return
		}
	}
}

// resolveBackfillBudget returns a positive test override or the ten-second
// historical-round budget. Nil services and nonpositive overrides use the
// production value for chunk admission and context deadlines.
func (s *DashboardAggregationService) resolveBackfillBudget() time.Duration {
	if s != nil && s.backfillBudget > 0 {
		return s.backfillBudget
	}
	return dashboardAggregationBackfillBudget
}

// shouldStartBackfillChunk reports whether the remaining round budget permits
// another historical hour. Exhausted time rejects every chunk, while the
// first chunk or a missing positive prior duration can begin with any
// positive remainder.
//
// Later chunks use the preceding iteration as an estimate and require
// strictly more remaining time than it consumed. This comparison lets
// completed progress pause before another likely over-budget query, while the
// chunk context still supplies the actual deadline. The estimate cannot
// establish how long the next repository operation will take.
func shouldStartBackfillChunk(processed int, remaining, previousIterationDuration time.Duration) bool {
	if remaining <= 0 {
		return false
	}
	if processed == 0 || previousIterationDuration <= 0 {
		return true
	}
	return remaining > previousIterationDuration
}

// pauseHistoricalBackfill attempts to retain backfill phase and completed
// progress after budget exhaustion. It clears prior error observations and
// selects manual or automatic field ownership from the state's remembered
// manual request.
func (s *DashboardAggregationService) pauseHistoricalBackfill(ctx context.Context, state *UsageAnalyticsAggregationState, started time.Time) {
	if s == nil || s.repo == nil || state == nil {
		return
	}
	state.Phase = "backfill"
	state.LastError = ""
	state.LastErrorAt = nil
	state.LastDurationMS = time.Since(started).Milliseconds()
	// This progress annotation is best effort. Leave the caller's data-work outcome
	// as the primary result if the state update cannot be persisted in this context.
	_ = s.updateAnalyticsState(ctx, state, progressKind(state))
}

// extendUsageAnalyticsCoverage moves an existing continuous coverage start
// when a manual chunk touches or overlaps it. Callers supply an increasing
// processed chunk, and nil state or missing coverage leaves the state
// unchanged.
//
// A chunk entirely before coverage with a gap, or starting after coverage,
// cannot establish a continuous extension. An admitted chunk supplies the
// earlier CoverageStart and moves BackfillCursor backward only if absent or
// later. Keeping both positions consistent lets automatic work resume at the
// newly covered edge while retaining an already earlier automatic cursor.
func extendUsageAnalyticsCoverage(state *UsageAnalyticsAggregationState, chunkStart, chunkEnd time.Time) {
	if state == nil || state.CoverageStart == nil {
		return
	}
	// Coverage intersections compare the same UTC-hour precision as processed
	// chunks.
	coverage := state.CoverageStart.UTC().Truncate(time.Hour)
	if chunkEnd.Before(coverage) || chunkStart.After(coverage) {
		return
	}
	// A touching manual interval keeps coverage continuous. Move its start and
	// any later automatic cursor together so subsequent automatic work resumes at that edge.
	state.CoverageStart = timePointer(chunkStart)
	if state.BackfillCursor == nil || state.BackfillCursor.After(chunkStart) {
		state.BackfillCursor = timePointer(chunkStart)
	}
}

// timePointer returns a new pointer holding value converted to UTC.
func timePointer(value time.Time) *time.Time {
	result := value.UTC()
	return &result
}

// maxInt64 returns the greater of the two supplied integer values.
func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// truncateToDayUTC returns UTC midnight for the date containing the supplied
// instant.
func truncateToDayUTC(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// runBackground registers fn while the runtime has started and remains open,
// then dispatches it asynchronously. Calls before Start or after shutdown
// silently leave fn unstarted; accepted callbacks must be nonnil and return
// before runtime shutdown can finish.
//
// Registration holds runtimeMu through the WaitGroup admission that launches
// fn. StopContext closes admission under the same lock before waiting, so an
// accepted task cannot be missed when dispatch overlaps shutdown. A callback
// may still be running after one StopContext caller's deadline expires; the
// shared completion wait continues until registered work returns.
func (s *DashboardAggregationService) runBackground(fn func()) {
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if !s.runtimeStarted || s.runtimeStopped {
		return
	}
	// Register under the same admission lock checked by StopContext. Its wait can
	// then include this task even if dispatch overlaps the beginning of runtime shutdown.
	s.runtimeWG.Go(func() { ; fn() })
}

// Stop cancels runtime aggregation and waits for all accepted work to finish.
// It uses a background shutdown context, so callers needing a finite waiting
// budget use StopContext directly.
func (s *DashboardAggregationService) Stop() { _ = s.StopContext(context.Background()) }

// StopContext closes runtime task admission, cancels work and waits within
// ctx's remaining budget. Nil services return successfully; repeated calls
// share the same stop sequence and completion channel. Pass a nonnil ctx to
// select the waiting budget.
//
// The stop sequence cancels the runtime context before waiting for
// timing-wheel callbacks and registered tasks. Those waits continue in a
// completion goroutine even if one caller's deadline expires. Closing
// stopDone publishes their completion to later callers; expiration returns
// ctx.Err and reports that shutdown work remains incomplete.
func (s *DashboardAggregationService) StopContext(ctx context.Context) error {
	if s == nil {
		return nil
	}
	// Close runtime admission and cancel its context in one stop sequence. Existing
	// tasks remain registered until completion, while later callers share that sequence's signal.
	s.stopOnce.Do(func() {
		s.runtimeMu.Lock()
		s.runtimeStopped = true
		if s.runCancel != nil {
			s.runCancel()
		}
		if s.stopDone == nil {
			s.stopDone = make(chan struct{})
		}
		s.runtimeMu.Unlock()
		// Completion keeps waiting after an individual StopContext deadline expires.
		// Close stopDone only after scheduled callbacks and registered tasks have both returned.
		go func() {
			if s.timingWheel != nil {
				s.timingWheel.CancelAndWait("dashboard:aggregation")
			}
			s.runtimeWG.Wait()
			close(s.stopDone)
		}()
	})
	select {
	case <-s.stopDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// operationContext returns the aggregation runtime context when one was
// constructed. Directly assembled test instances and nil receivers use
// context.Background, leaving their caller-supplied operation contexts to
// provide any timeout.
func (s *DashboardAggregationService) operationContext() context.Context {
	if s != nil && s.runCtx != nil {
		return s.runCtx
	}
	return context.Background()
}

// cleanupUsageLogsWithMaintenanceLock acquires the shared database-heavy
// maintenance lock around raw usage_logs partition drops and batch deletion.
func (s *DashboardAggregationService) cleanupUsageLogsWithMaintenanceLock(ctx context.Context, cutoff time.Time) error {
	if s.maintenanceLocker != nil {
		release, acquired, err := s.maintenanceLocker(ctx)
		if err != nil {
			return fmt.Errorf("acquire maintenance lock: %w", err)
		}
		if !acquired {
			return ErrDatabaseMaintenanceBusy
		}
		if release != nil {
			defer release()
		}
	}
	return s.repo.CleanupUsageLogs(ctx, cutoff)
}

// acquireSingleton requests the configured distributed lease for this runtime
// instance. A nil locker returns success with a no-op release; successful
// configured acquisition requires the caller to invoke its returned release
// callback.
func (s *DashboardAggregationService) acquireSingleton(ctx context.Context) (func(), bool) {
	if s.locker == nil {
		// A runtime without a lease provider relies on the local running flag alone.
		// Supply a no-op release so admitted callers can use the same deferred cleanup sequence.
		return func() {}, true
	}
	return s.locker(ctx, dashboardAggregationLeaderLockKey, s.instanceID, dashboardAggregationLeaderLockTTL)
}

// progressKind chooses manual progress when state remembers an observed
// manual target. Callers supply a nonnil state; other observations select
// automatic progress, including a state whose manual fields were cleared
// during completion.
func progressKind(state *UsageAnalyticsAggregationState) AnalyticsChangeKind {
	if state.observedManualStart != nil {
		return AnalyticsManualProgress
	}
	return AnalyticsAutomaticProgress
}

// logMessage sends aggregation diagnostics through the configured reporter
// when present. Nil services or missing reporters use logUsage, keeping
// lifecycle, retry and retention failures visible for directly constructed
// runtimes.
func (s *DashboardAggregationService) logMessage(component, format string, args ...any) {
	if s != nil && s.reporter != nil {
		s.reporter(component, format, args...)
		return
	}
	// Directly constructed runtimes can lack the injected reporter. Use logUsage
	// so retained cleanup, progress and retry failures still produce package diagnostics.
	logUsage(component, format, args...)
}
