package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
)

// aggregation_service.go schedules hourly Ops aggregation and coordinates each
// refresh with leadership and shutdown.
// Ops aggregation refreshes the latest stable UTC hour rather than scanning an
// entire missing history, subtracting a five-minute safety delay before flooring
// its end. A saved latest-bucket hint can advance the chosen start but cannot
// extend the default window backward. Daily rollup into ops_metrics_daily has
// been stopped because no query reads its metric columns.
//
// Startup runs immediately and buffered triggers request prompt later work.
// Stop seals future starts, cancels the lifecycle context inherited by active
// aggregation attempts, and waits until the loop exits or the caller's context
// expires. Redis contention skips a run, while Redis failure or absence selects
// the database lock; those separate lock mechanisms do not coordinate with one
// another.

const (
	// opsAggHourlyJobName labels the persisted hourly aggregation heartbeat;
	// the runtime status view reads this job as the Ops aggregation indicator.
	opsAggHourlyJobName = "ops_preaggregation_hourly" // hourly heartbeat job identity

	// opsAggHourlyInterval triggers periodic runs after startup, while the same
	// loop also consumes coalesced manual setting-change triggers.
	opsAggHourlyInterval = 10 * time.Minute // hourly-loop tick cadence

	// opsAggBackfillWindow supplies the initial recent range. opsAggHourlyOverlap
	// subtracts from a saved hint only when that candidate advances this initial start.
	opsAggBackfillWindow = 1 * time.Hour // default recent window before flooring

	opsAggHourlyOverlap = 2 * time.Hour // hourly saved-hint lookback duration

	// opsAggHourlyChunk caps individual repository ranges inside a chosen window;
	// successful earlier chunks remain committed when a later chunk fails.
	opsAggHourlyChunk = 24 * time.Hour // maximum hourly call range

	// opsAggSafeDelay moves the hourly end before flooring so the most recent
	// boundary receives a delay.
	opsAggSafeDelay = 5 * time.Minute // hourly end safety lag

	// opsAggHourlyTimeout governs each hourly attempt, and opsAggMaxQueryTimeout
	// bounds latest-bucket hint reads derived from that attempt context.
	opsAggMaxQueryTimeout = 5 * time.Second // latest-bucket read budget
	opsAggHourlyTimeout   = 5 * time.Minute // hourly attempt query budget

	// opsAggHourlyLeaderLockKey and opsAggHourlyLeaderLockTTL bound Redis
	// ownership without lease renewal during the run.
	opsAggHourlyLeaderLockKey = "ops:aggregation:hourly:leader" // hourly distributed lock identity

	opsAggHourlyLeaderLockTTL = 15 * time.Minute // unrenewed hourly Redis lease
)

// OpsAggregationService coordinates the hourly refresh loop and its persisted
// job status.
type OpsAggregationService struct {
	lifecycle   opsLifecycle          // startup, cancellation, and bounded shutdown join
	opsRepo     AggregationRepository // aggregation and heartbeat persistence
	settingRepo SettingValueReader    // persisted monitoring and classification settings
	// cfg retains deployment options for hard switches and logging. Callers keep
	// those options immutable while aggregation loops read the same object.
	cfg *Options
	// preAggregationSettings supplies the runtime switch and retains a constructor
	// callback for its lifetime. Stop leaves that registration installed, so later
	// updates can still queue triggers.
	preAggregationSettings PreAggregationRuntimeReader // shared aggregation settings reader

	// db supplies the advisory alternative, redisClient supplies preferred Redis
	// claims, and instanceID identifies Redis ownership. Both jobs use separate
	// keys; neither lock system excludes holders of the other system.
	db          AdvisoryLocker   // database advisory lock adapter
	redisClient LeaderLeaseCache // Redis leader lock adapter
	instanceID  string           // Redis lock owner identity

	// hourlyTriggerCh retains at most one wake request, including requests queued
	// before Start or after Stop.
	hourlyTriggerCh chan struct{} // coalesced hourly wake channel

	// hourlyMu serializes private hourly attempts within this instance.
	hourlyMu sync.Mutex // hourly attempt serialization mutex

	// skipLogMu protects skipLogAt across both jobs. A skip from either loop can
	// suppress the other's diagnostic during the shared minute interval,
	// irrespective of its prefix.
	skipLogMu sync.Mutex // shared skip-diagnostic timing mutex
	skipLogAt time.Time  // last skip diagnostic instant
}

// NewOpsAggregationService constructs inactive loops with single-slot wake
// channels and a Redis owner identity. Dependencies and options are retained;
// when settings are supplied, their lifetime callback queues both jobs on an
// Ops disabled-to-enabled transition. Call Start separately after application
// binding.
func NewOpsAggregationService(
	opsRepo AggregationRepository,
	settingRepo SettingValueReader,
	db AdvisoryLocker,
	redisClient LeaderLeaseCache,
	cfg *Options,
	preAggregationSettings PreAggregationRuntimeReader,
) *OpsAggregationService {
	svc := &OpsAggregationService{
		opsRepo:                opsRepo,
		settingRepo:            settingRepo,
		cfg:                    cfg,
		preAggregationSettings: preAggregationSettings,
		db:                     db,
		redisClient:            redisClient,
		instanceID:             uuid.NewString(),
		hourlyTriggerCh:        make(chan struct{}, 1),
	}
	// Retain the enable-transition listener for the settings service's lifetime.
	// It queues bounded wake requests, so synchronous settings publication does
	// not wait for aggregation.
	if preAggregationSettings != nil {
		preAggregationSettings.RegisterListener(func(previous, next preaggregation.PreAggregationSettings) {
			if !previous.Ops.Enabled && next.Ops.Enabled {
				svc.TriggerNow()
			}
		})
	}
	return svc
}

// TriggerNow queues at most one pending wake for each loop and returns
// immediately when a channel is full. It can run before Start or after Stop;
// queued requests do not establish that gates or locks permit aggregation.
func (s *OpsAggregationService) TriggerNow() {
	if s == nil {
		return
	}
	// Each channel keeps one pending request. Dropping an additional wake
	// preserves the queued request, and stopped loops can leave that request
	// unconsumed.
	select {
	case s.hourlyTriggerCh <- struct{}{}:
	default:
	}
}

// RuntimeStatus derives Ops aggregation health from the first saved hourly
// heartbeat. Missing service or repository reports unavailable; a disabled
// shared aggregation switch reports disabled before storage lookup. Read
// failure reports error and its text, while no hourly heartbeat reports
// pending.
//
// An available heartbeat reports idle unless a present error timestamp is
// strictly later than success, or that error has no success timestamp. This
// phase describes persisted recency, not a running job or continuous historical
// coverage; daily status is
// not consulted. Timestamp pointers are retained from the returned heartbeat,
// and duration and error text are copied when present.
func (s *OpsAggregationService) RuntimeStatus(ctx context.Context) preaggregation.PreAggregationRuntimeStatus {
	status := preaggregation.PreAggregationRuntimeStatus{Phase: "unavailable"}
	if s == nil || s.opsRepo == nil {
		return status
	}
	if s.preAggregationSettings != nil && !s.preAggregationSettings.OpsEnabled(ctx) {
		status.Phase = "disabled"
		return status
	}
	heartbeats, err := s.opsRepo.ListJobHeartbeats(ctx)
	if err != nil {
		status.Phase = "error"
		status.LastError = err.Error()
		return status
	}
	status.Phase = "pending"
	for _, heartbeat := range heartbeats {
		if heartbeat == nil || heartbeat.JobName != opsAggHourlyJobName {
			continue
		}
		status.LastRunAt = heartbeat.LastRunAt
		status.LastSuccessAt = heartbeat.LastSuccessAt
		status.LastErrorAt = heartbeat.LastErrorAt
		if heartbeat.LastDurationMs != nil {
			status.LastDurationMS = *heartbeat.LastDurationMs
		}
		if heartbeat.LastError != nil {
			status.LastError = *heartbeat.LastError
		}
		// A present error wins only when newer than success or success is missing.
		// Equal timestamps remain idle even when stored error text is present.
		status.Phase = "idle"
		if heartbeat.LastErrorAt != nil && (heartbeat.LastSuccessAt == nil || heartbeat.LastErrorAt.After(*heartbeat.LastSuccessAt)) {
			status.Phase = "error"
		}
		break
	}
	return status
}

// Start registers the hourly aggregation loop once unless Stop has permanently
// sealed startup. Nil ctx selects context.Background; active attempts derive
// their timeout from ctx so cancellation or Stop interrupts in-flight work.
func (s *OpsAggregationService) Start(ctx context.Context) {
	if s == nil {
		return
	}
	s.lifecycle.start(ctx, func(runCtx context.Context, wg *sync.WaitGroup) {
		wg.Go(func() { s.hourlyLoop(runCtx) })
	})
}

// Stop permanently refuses future Start calls, cancels the active lifecycle
// context, and waits for the registered loop or until ctx expires. Nil ctx
// waits without a caller deadline.
func (s *OpsAggregationService) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}
	return s.lifecycle.stop(ctx)
}

// hourlyLoop attempts aggregation immediately, then responds to ten-minute
// ticks and single-slot triggers until runCtx is canceled.
func (s *OpsAggregationService) hourlyLoop(runCtx context.Context) {
	if runCtx.Err() != nil {
		return
	}
	s.aggregateHourly()

	ticker := time.NewTicker(opsAggHourlyInterval)
	defer ticker.Stop()

	for {
		select {
		case <-runCtx.Done():
			return
		case <-ticker.C:
			if runCtx.Err() != nil {
				return
			}
			s.aggregateHourly()
		case <-s.hourlyTriggerCh:
			if runCtx.Err() != nil {
				return
			}
			s.aggregateHourly()
		}
	}
}

// aggregateHourly refreshes a recent stable-hour window when repository, hard
// switches, monitoring, runtime settings, and leader admission permit work. The
// default range is one hour ending at the UTC hour obtained after subtracting
// the safety delay. A saved latest bucket minus overlap replaces the start only
// when later, so the hint cannot expand this default backward and a future hint
// can leave no range.
//
// The leader claim precedes the local hourly mutex. Settings and writes use the
// attempt budget, while latest-bucket lookup, heartbeat, and release use
// independent background contexts. Successful chunks remain persisted if a
// later chunk fails; a lookup failure keeps the default start. The heartbeat
// measures wall-clock work after local admission through chunk completion,
// excludes admission and later heartbeat/release time, and silently tolerates heartbeat
// failure. Disabled or empty-range paths record no run.
func (s *OpsAggregationService) aggregateHourly() {
	if s == nil || s.opsRepo == nil {
		return
	}
	if s.cfg != nil {
		if !s.cfg.Ops.Enabled {
			return
		}
		if !s.cfg.Ops.Aggregation.Enabled {
			return
		}
	}

	// Derive the attempt timeout from the service lifecycle context so Stop
	// cancels in-flight queries instead of waiting for the full budget.
	ctx, cancel := context.WithTimeout(s.lifecycle.context(), opsAggHourlyTimeout)
	defer cancel()

	if !s.isMonitoringEnabled(ctx) {
		return
	}
	if s.preAggregationSettings != nil && !s.preAggregationSettings.OpsEnabled(ctx) {
		return
	}

	release, ok := s.tryAcquireLeaderLock(ctx, opsAggHourlyLeaderLockKey, opsAggHourlyLeaderLockTTL, "[OpsAggregation][hourly]")
	if !ok {
		return
	}
	// Retain distributed ownership through the attempt and later heartbeat.
	// Deferred release uses its separate cleanup policy even after this attempt
	// context expires.
	if release != nil {
		defer release()
	}

	s.hourlyMu.Lock()
	defer s.hourlyMu.Unlock()

	startedAt := time.Now().UTC()
	runAt := startedAt

	// Floor after subtracting the safety delay so a boundary reached less than
	// five minutes ago remains excluded from this hour's stable window.
	end := utcFloorToHour(time.Now().UTC().Add(-opsAggSafeDelay))
	start := end.Add(-opsAggBackfillWindow)

	// Read the saved hint within the attempt context so shutdown cancellation
	// stops the lookup promptly.
	{
		ctxMax, cancelMax := context.WithTimeout(ctx, opsAggMaxQueryTimeout)
		latest, ok, err := s.opsRepo.GetLatestHourlyBucketStart(ctxMax)
		cancelMax()
		if err != nil {
			reportOptions(s.cfg, "[OpsAggregation][hourly] failed to read latest bucket: %v", err)
		} else if ok {
			candidate := latest.Add(-opsAggHourlyOverlap)
			if candidate.After(start) {
				start = candidate
			}
		}
	}

	start = utcFloorToHour(start)
	if !start.Before(end) {
		return
	}

	ignoredStatusCodes := resolveOpsIgnoredStatusCodesFromRepo(ctx, s.settingRepo)
	var aggErr error
	// Persist selected chunks in order and stop at the first failure. Prior
	// successful chunks remain committed, and heartbeat reports the selected
	// window afterward.
	for cursor := start; cursor.Before(end); cursor = cursor.Add(opsAggHourlyChunk) {
		chunkEnd := minTime(cursor.Add(opsAggHourlyChunk), end)
		if err := s.opsRepo.UpsertHourlyMetrics(ctx, cursor, chunkEnd, ignoredStatusCodes); err != nil {
			aggErr = err
			reportOptions(s.cfg, "[OpsAggregation][hourly] upsert failed (%s..%s): %v", cursor.Format(time.RFC3339), chunkEnd.Format(time.RFC3339), err)
			break
		}
	}

	finishedAt := time.Now().UTC()
	// UTC timestamps discard monotonic readings; heartbeat duration uses
	// wall-clock difference and truncates fractional milliseconds before separate
	// status and release work.
	durationMs := finishedAt.Sub(startedAt).Milliseconds()
	dur := durationMs

	if aggErr != nil {
		// Keep a UTF-8-safe 2048-byte diagnostic prefix for the heartbeat. Report the
		// first chunk error with an independent budget, suppressing heartbeat
		// persistence failure.
		msg := truncateString(aggErr.Error(), 2048)
		errAt := finishedAt
		hbCtx, hbCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer hbCancel()
		_ = s.opsRepo.UpsertJobHeartbeat(hbCtx, &OpsUpsertJobHeartbeatInput{
			JobName:        opsAggHourlyJobName,
			LastRunAt:      &runAt,
			LastErrorAt:    &errAt,
			LastError:      &msg,
			LastDurationMs: &dur,
		})
		return
	}

	// Write the completed window as successful using an independent heartbeat
	// budget. A failed status write is ignored and leaves prior persisted health
	// available.
	successAt := finishedAt
	hbCtx, hbCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer hbCancel()
	result := truncateString(fmt.Sprintf("window=%s..%s", start.Format(time.RFC3339), end.Format(time.RFC3339)), 2048)
	_ = s.opsRepo.UpsertJobHeartbeat(hbCtx, &OpsUpsertJobHeartbeatInput{
		JobName:        opsAggHourlyJobName,
		LastRunAt:      &runAt,
		LastSuccessAt:  &successAt,
		LastDurationMs: &dur,
		LastResult:     &result,
	})
}

// isMonitoringEnabled resolves the persisted monitoring flag after the hard Ops
// switch. Nil settings, missing keys, and read errors all permit monitoring;
// only trimmed case-insensitive false, zero, off, or disabled turn it off.
func (s *OpsAggregationService) isMonitoringEnabled(ctx context.Context) bool {
	if s == nil {
		return false
	}
	if s.cfg != nil && !s.cfg.Ops.Enabled {
		return false
	}
	if s.settingRepo == nil {
		return true
	}
	if ctx == nil {
		ctx = context.Background()
	}

	value, err := s.settingRepo.GetValue(ctx, SettingKeyOpsMonitoringEnabled)
	// Missing or failed monitoring reads select enabled, so this attempt can
	// continue to runtime settings and leader admission despite unavailable
	// settings.
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			return true
		}
		return true
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "false", "0", "off", "disabled":
		return false
	default:
		return true
	}
}

// tryAcquireLeaderLock selects Redis ownership first and returns release after
// successful admission. Redis contention skips work without trying the
// database. Redis absence or claim error tries the named database advisory
// lock; unavailable database locking or refusal also skips.
//
// The two systems use independent ownership and cannot exclude a holder using
// the other system. Redis leases are not renewed; callers release once after
// work, with owner-checked deletion under a separate two-second background
// budget and suppressed cleanup errors. Database release follows its adapter's
// reserved-session cleanup, while the boolean admission API hides acquisition
// diagnostics.
func (s *OpsAggregationService) tryAcquireLeaderLock(ctx context.Context, key string, ttl time.Duration, logPrefix string) (func(), bool) {
	if s == nil {
		return nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// Redis contention retains the selected Redis admission decision. Only Redis
	// absence or error reaches the independent database alternative, whose refusal
	// has no separate diagnostic result.
	if s.redisClient != nil {
		ok, err := s.redisClient.Claim(ctx, key, s.instanceID, ttl)
		if err == nil {
			if !ok {
				s.maybeLogSkip(logPrefix)
				return nil, false
			}
			release := func() {
				ctx2, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				// Attempt owner-checked release after the job even if its work deadline
				// expired. Cleanup errors are ignored and the unrenewed lease can expire
				// independently.
				_ = s.redisClient.Release(ctx2, key, s.instanceID)
			}
			return release, true
		}
		// A failed Redis claim selects database advisory admission; a successful
		// Redis holder elsewhere is independent of that database lock.
	}

	release, ok := acquireAdvisory(ctx, s.db, key)
	if !ok {
		s.maybeLogSkip(logPrefix)
		return nil, false
	}
	return release, true
}

// maybeLogSkip emits at most one skip diagnostic per minute across both
// aggregation jobs under a shared mutex. Empty prefix uses the aggregation
// label; refusal can also mean acquisition failure, even though the fixed log
// text mentions another holder.
func (s *OpsAggregationService) maybeLogSkip(prefix string) {
	s.skipLogMu.Lock()
	defer s.skipLogMu.Unlock()

	now := time.Now()
	// One instance shares this minute gate between hourly and daily skips. The
	// diagnostic records refusal, which can also represent unavailable or failed
	// lock acquisition.
	if !s.skipLogAt.IsZero() && now.Sub(s.skipLogAt) < time.Minute {
		return
	}
	s.skipLogAt = now
	if prefix == "" {
		prefix = "[OpsAggregation]"
	}
	reportOptions(s.cfg, "%s leader lock held by another instance; skipping", prefix)
}

// utcFloorToHour returns the preceding whole UTC hour for bucket selection.
func utcFloorToHour(t time.Time) time.Time {
	return t.UTC().Truncate(time.Hour)
}

// minTime returns the earlier supplied timestamp, choosing b on equality.
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
