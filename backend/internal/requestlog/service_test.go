package requestlog

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

// service_test.go exercises snapshot persistence and pending request lookups.
// Writer fixtures retain successful snapshot batches and can fail or
// pause selected persistence attempts. Direct flush cases check which timestamp
// versions remain buffered, while later reads expose pending summaries during
// injected database unavailability.
//
// Save callbacks run before retained rows are appended and outside the fixture
// mutex. They can publish a newer snapshot while an older Flush is in progress,
// revealing timestamp acknowledgment and invalid-version behavior.
// Virtual-clock scenarios advance worker and shutdown deadlines while gates
// hold synchronous overflow work. The fixture's returned slice copies are
// shallow, so assertions leave shared record collections and finish pointers
// unchanged.

// testRepository retains successful snapshots and injects persistence or lookup
// outcomes for writer tests.
type testRepository struct {
	// mu protects saved append and outer-slice copying. Stored record values
	// retain their collection and FinishedAt references, so tests treat that
	// nested data as immutable.
	mu    sync.Mutex                // retained fixture row lock
	saved []telemetry.RequestRecord // shallow retained successful snapshots
	// save optionally runs before rows are retained and outside mu. Configure it
	// between completed calls or before workers start; it can publish another
	// Service snapshot.
	save func(context.Context, []telemetry.RequestRecord) error
	// findErr simulates a database outage for detail and provider name reads.
	// Configure it before Find calls; the fixture ignores the query arguments.
	findErr error
}

// batchCleanupRepository wraps testRepository with CleanupBatch so worker tests
// can observe flush interleaving between deletion batches.
type batchCleanupRepository struct {
	*testRepository                                         // embedded base snapshot repository
	mu              sync.Mutex                              // protects events slice
	events          []string                                // ordered Save/CleanupBatch trace
	batch           func(ctx context.Context) (bool, error) // injected CleanupBatch step
}

// Save runs the configured outcome callback before retaining successful record
// values. Callback failure returns immediately with no append; the fixture
// stores shallow record copies and does not itself honor ctx cancellation.
//
// The callback executes outside mu so it can publish a newer Service snapshot
// while Flush holds an older batch. Only the later successful append takes the
// fixture lock. Configure callbacks before concurrent writes or between
// finished calls, and leave retained nested collections and finish pointers
// unchanged when assertions inspect them.
func (r *testRepository) Save(ctx context.Context, records []telemetry.RequestRecord) error {
	if r.save != nil {
		if err := r.save(ctx, records); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.saved = append(r.saved, records...)
	return nil
}

// Find returns no stored details and the configured findErr for every request.
// It ignores context, identifier, ownership, and admin inputs so
// pending-summary tests isolate the service's local access decision.
func (r *testRepository) Find(context.Context, string, int64, bool) ([]Detail, error) {
	return nil, r.findErr
}

// FindProviderNames returns no names and the configured database read error.
func (r *testRepository) FindProviderNames(context.Context, []int64) (map[int64]string, error) {
	return nil, r.findErr
}

// Cleanup reports success and retains every snapshot in this writer fixture.
func (r *testRepository) Cleanup(context.Context, time.Time) error { return nil }

// records copies the retained outer slice under mu for test assertions. Nested
// aliases, attempts, timings, and FinishedAt pointers remain shared with
// retained values, so consumers treat them as immutable.
func (r *testRepository) records() []telemetry.RequestRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]telemetry.RequestRecord(nil), r.saved...)
}

// TestFlushRetriesDatabaseFailure injects a transient error into a single
// pending snapshot write. The snapshot remains buffered until a later
// successful flush removes it and retains one saved row.
func TestFlushRetriesDatabaseFailure(t *testing.T) {
	unavailable := errors.New("database unavailable")
	repo := &testRepository{save: func(context.Context, []telemetry.RequestRecord) error { return unavailable }}
	service := NewService(repo, 30, nil)
	service.Observe(telemetry.RequestRecord{RequestID: "id", State: "failed"})
	require.ErrorIs(t, service.Flush(t.Context()), unavailable)
	health, err := service.Health()
	require.NoError(t, err)
	require.Equal(t, 1, health.Pending)
	repo.save = nil
	require.NoError(t, service.Flush(t.Context()))
	health, err = service.Health()
	require.NoError(t, err)
	require.Zero(t, health.Pending)
	require.Len(t, repo.records(), 1)
}

// TestFlushFallsBackPerRecord fails a multi-record batch and one individual
// snapshot. The other row saves, the failed row stays pending with reports, and
// recovery later saves that remaining snapshot.
func TestFlushFallsBackPerRecord(t *testing.T) {
	failure := errors.New("write failed")
	repo := &testRepository{save: func(_ context.Context, records []telemetry.RequestRecord) error {
		if len(records) > 1 || records[0].RequestID == "retry" {
			return failure
		}
		return nil
	}}
	service := NewService(repo, 30, nil)
	service.Observe(telemetry.RequestRecord{RequestID: "saved"})
	service.Observe(telemetry.RequestRecord{RequestID: "retry"})
	require.ErrorIs(t, service.Flush(t.Context()), failure)
	require.Equal(t, "saved", repo.records()[0].RequestID)
	require.Len(t, repo.records(), 1)
	health, err := service.Health()
	require.NoError(t, err)
	require.Equal(t, 1, health.Pending)
	require.Positive(t, health.Failures)
	repo.save = nil
	require.NoError(t, service.Flush(t.Context()))
	require.Len(t, repo.records(), 2)
}

// TestFlushDiscardsInvalidRecords checks invalid snapshots alone and alongside
// a valid row. Invalid versions leave the buffer with a report, valid rows
// save, and another flush performs no repeated invalid attempt.
func TestFlushDiscardsInvalidRecords(t *testing.T) {
	for _, withValid := range []bool{false, true} {
		t.Run(fmt.Sprint(withValid), func(t *testing.T) {
			attempts := 0
			var messages []string
			repo := &testRepository{save: func(_ context.Context, records []telemetry.RequestRecord) error {
				attempts++
				for _, record := range records {
					if record.RequestID == "invalid" {
						return fmt.Errorf("malformed data: %w", ErrInvalidRecord)
					}
				}
				return nil
			}}
			service := NewService(repo, 30, func(format string, args ...any) {
				messages = append(messages, fmt.Sprintf(format, args...))
			})
			service.Observe(telemetry.RequestRecord{RequestID: "invalid"})
			if withValid {
				service.Observe(telemetry.RequestRecord{RequestID: "valid"})
			}
			require.NoError(t, service.Flush(t.Context()))
			health, err := service.Health()
			require.NoError(t, err)
			require.Zero(t, health.Pending)
			require.Positive(t, health.Failures)
			require.Contains(t, messages[len(messages)-1], "discard invalid request invalid")
			if withValid {
				require.Len(t, repo.records(), 1)
				require.Equal(t, "valid", repo.records()[0].RequestID)
			}
			before := attempts
			require.NoError(t, service.Flush(t.Context()))
			require.Equal(t, before, attempts)
			require.NoError(t, service.Stop(t.Context()))
		})
	}
}

// TestDiscardInvalidPreservesNewVersion publishes a newer completed snapshot
// inside a callback that rejects the older version. Discard leaves one pending
// ID, which the next successful flush saves as completed.
func TestDiscardInvalidPreservesNewVersion(t *testing.T) {
	repo := &testRepository{}
	service := NewService(repo, 30, nil)
	now := time.Now()
	service.Observe(telemetry.RequestRecord{RequestID: "id", UpdatedAt: now})
	// Publish a newer same-ID snapshot from the persistence callback so
	// acknowledgment of the captured older batch must leave the new timestamp
	// pending.
	repo.save = func(context.Context, []telemetry.RequestRecord) error {
		service.Observe(telemetry.RequestRecord{RequestID: "id", UpdatedAt: now.Add(time.Second), State: "completed"})
		return ErrInvalidRecord
	}
	require.NoError(t, service.Flush(t.Context()))
	health, err := service.Health()
	require.NoError(t, err)
	require.Equal(t, 1, health.Pending)
	repo.save = nil
	require.NoError(t, service.Flush(t.Context()))
	require.Equal(t, "completed", repo.records()[0].State)
}

// TestObserveCoalescesSnapshots observes newer and stale updates after mutating
// the original alias slice. One saved row keeps its start, failed terminal
// state, and both correctly retained alias identities.
func TestObserveCoalescesSnapshots(t *testing.T) {
	repo := &testRepository{}
	service := NewService(repo, 30, nil)
	now := time.Now()
	first := telemetry.RequestRecord{RequestID: "id", StartedAt: now, UpdatedAt: now, State: "failed", Aliases: []telemetry.RequestAlias{{Kind: "caller", Value: "client"}}}
	service.Observe(first)
	// Mutate the source alias after Observe returns to expose collection sharing;
	// the eventual saved alias should remain the captured caller identifier.
	first.Aliases[0].Value = "changed"
	service.Observe(telemetry.RequestRecord{RequestID: "id", UpdatedAt: now.Add(time.Second), State: "completed", Aliases: []telemetry.RequestAlias{{Kind: "upstream", Value: "supplier"}}})
	service.Observe(telemetry.RequestRecord{RequestID: "id", UpdatedAt: now, State: "running"})
	require.NoError(t, service.Flush(t.Context()))
	records := repo.records()
	require.Len(t, records, 1)
	require.Equal(t, "failed", records[0].State)
	require.Equal(t, now, records[0].StartedAt)
	require.ElementsMatch(t, []telemetry.RequestAlias{{Kind: "caller", Value: "client"}, {Kind: "upstream", Value: "supplier"}}, records[0].Aliases)
}

// TestFlushPreservesConcurrentUpdate publishes a newer completed snapshot while
// the earlier version saves. The first acknowledgment leaves it pending, and a
// second flush retains the completed version afterward.
func TestFlushPreservesConcurrentUpdate(t *testing.T) {
	repo := &testRepository{}
	service := NewService(repo, 30, nil)
	now := time.Now()
	service.Observe(telemetry.RequestRecord{RequestID: "id", UpdatedAt: now, State: "running"})
	// Publish a newer same-ID snapshot from the persistence callback so
	// acknowledgment of the captured older batch must leave the new timestamp
	// pending.
	repo.save = func(context.Context, []telemetry.RequestRecord) error {
		service.Observe(telemetry.RequestRecord{RequestID: "id", UpdatedAt: now.Add(time.Second), State: "completed"})
		return nil
	}
	require.NoError(t, service.Flush(t.Context()))
	health, err := service.Health()
	require.NoError(t, err)
	require.Equal(t, 1, health.Pending)
	repo.save = nil
	require.NoError(t, service.Flush(t.Context()))
	require.Equal(t, "completed", repo.records()[1].State)
}

// TestObserveOverflowWritesSynchronously fills the pending map before observing
// new request IDs. Overflow saves immediately, a later injected failure
// increases reporting count, and buffered capacity remains unchanged.
func TestObserveOverflowWritesSynchronously(t *testing.T) {
	repo := &testRepository{}
	service := NewService(repo, 30, nil)
	for i := range requestBufferCapacity {
		service.Observe(telemetry.RequestRecord{RequestID: fmt.Sprint(i)})
	}
	service.Observe(telemetry.RequestRecord{RequestID: "overflow"})
	require.Len(t, repo.records(), 1)
	require.Equal(t, "overflow", repo.records()[0].RequestID)
	repo.save = func(context.Context, []telemetry.RequestRecord) error { return errors.New("database unavailable") }
	service.Observe(telemetry.RequestRecord{RequestID: "failed-overflow"})
	health, err := service.Health()
	require.NoError(t, err)
	require.Equal(t, requestBufferCapacity, health.Pending)
	require.Equal(t, uint64(1), health.Failures)
}

// TestStartFlushesInBackground advances a virtual clock through normal writer
// batching. One row saves, and repeated Start and Stop calls, including Start
// after stopping, return nil errors.
func TestStartFlushesInBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &testRepository{}
		service := NewService(repo, 30, nil)
		require.NoError(t, service.Start(t.Context()))
		require.NoError(t, service.Start(t.Context()))
		service.Observe(telemetry.RequestRecord{RequestID: "id"})
		synctest.Wait()
		time.Sleep(requestFlushInterval)
		synctest.Wait()
		require.Len(t, repo.records(), 1)
		require.NoError(t, service.Stop(t.Context()))
		require.NoError(t, service.Stop(t.Context()))
		require.NoError(t, service.Start(t.Context()))
	})
}

// TestStartSlowsFailedWrites fails the first virtual-clock flush before storage
// recovery. Half the retry interval adds no attempt; the complete interval
// triggers a successful second write and one saved row.
func TestStartSlowsFailedWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int64
		repo := &testRepository{save: func(context.Context, []telemetry.RequestRecord) error {
			if attempts.Add(1) == 1 {
				return errors.New("database unavailable")
			}
			return nil
		}}
		service := NewService(repo, 30, nil)
		service.Observe(telemetry.RequestRecord{RequestID: "id"})
		require.NoError(t, service.Start(t.Context()))
		synctest.Wait()
		time.Sleep(requestFlushInterval)
		synctest.Wait()
		require.Equal(t, int64(1), attempts.Load())
		// Advance half the retry interval to separate the pre-retry observation from
		// the full-delay attempt count checked after the next advance.
		time.Sleep(requestRetryInterval / 2)
		synctest.Wait()
		require.Equal(t, int64(1), attempts.Load())
		// Finish the remaining half interval so the recovered write runs at the
		// complete retry delay before its attempt count is inspected.
		time.Sleep(requestRetryInterval / 2)
		synctest.Wait()
		require.Equal(t, int64(2), attempts.Load())
		require.Len(t, repo.records(), 1)
		require.NoError(t, service.Stop(t.Context()))
	})
}

// TestStopDrainsAllBatches buffers more than one batch before any worker
// starts. Stop saves all buffered rows, and a later observation writes
// synchronously while pending count stays zero.
func TestStopDrainsAllBatches(t *testing.T) {
	repo := &testRepository{}
	service := NewService(repo, 30, nil)
	for i := range requestBatchSize + 1 {
		service.Observe(telemetry.RequestRecord{RequestID: fmt.Sprint(i)})
	}
	require.NoError(t, service.Stop(t.Context()))
	require.Len(t, repo.records(), requestBatchSize+1)
	service.Observe(telemetry.RequestRecord{RequestID: "late"})
	require.Equal(t, "late", repo.records()[requestBatchSize+1].RequestID)
	health, err := service.Health()
	require.NoError(t, err)
	require.Zero(t, health.Pending)
}

// TestStopWaitsForSynchronousWrite holds a synchronous overflow save while
// shutdown starts under a virtual clock. Stop stays pending until the gate
// opens, then saved count includes overflow and the drained buffer.
func TestStopWaitsForSynchronousWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		repo := &testRepository{save: func(_ context.Context, records []telemetry.RequestRecord) error {
			if len(records) == 1 && records[0].RequestID == "overflow" {
				// Hold only the overflow write after entry notification so Stop can close
				// admission while this already registered synchronous persistence remains
				// unfinished.
				close(entered)
				<-release
			}
			return nil
		}}
		service := NewService(repo, 30, nil)
		for i := range requestBufferCapacity {
			service.Observe(telemetry.RequestRecord{RequestID: fmt.Sprint(i)})
		}
		// Start the overflow observation independently and wait for its repository
		// gate before launching Stop, fixing the registered-write ordering for the
		// assertion.
		go service.Observe(telemetry.RequestRecord{RequestID: "overflow"})
		<-entered
		stopped := make(chan error, 1)
		go func() { stopped <- service.Stop(t.Context()) }()
		synctest.Wait()
		select {
		case <-stopped:
			t.Fatal("stop returned before the synchronous write completed")
		default:
		}
		// Release the admitted overflow write before joining Stop so drain can save
		// the fixed pending set and publish its final outcome.
		close(release)
		require.NoError(t, <-stopped)
		require.Len(t, repo.records(), requestBufferCapacity+1)
	})
}

// TestStopTimeoutReportsPending makes the fixture wait for its write context to
// expire. Shutdown returns deadline error, later Stop retains that result, and
// health reports the unsaved snapshot and failure.
func TestStopTimeoutReportsPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &testRepository{save: func(ctx context.Context, _ []telemetry.RequestRecord) error {
			// Wait on the supplied write context to model context-aware unavailable
			// storage, making the first stop budget determine this fixture's drain
			// error.
			<-ctx.Done()
			return ctx.Err()
		}}
		service := NewService(repo, 30, nil)
		service.Observe(telemetry.RequestRecord{RequestID: "id"})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		require.ErrorIs(t, service.Stop(ctx), context.DeadlineExceeded)
		synctest.Wait()
		require.ErrorIs(t, service.Stop(t.Context()), context.DeadlineExceeded)
		health, err := service.Health()
		require.NoError(t, err)
		require.Equal(t, 1, health.Pending)
		require.Positive(t, health.Failures)
	})
}

// TestFindPendingChecksOwnership injects lookup failure while one user's
// summary remains pending. Another user receives that error; the owner and
// administrator see an isolated attempt slice and nil error. A failed provider
// name query leaves the provider ID visible on the administrator result.
func TestFindPendingChecksOwnership(t *testing.T) {
	repo := &testRepository{findErr: errors.New("database unavailable")}
	service := NewService(repo, 30, nil)
	service.Observe(telemetry.RequestRecord{
		RequestID: "id",
		UserID:    1,
		Attempts: []telemetry.RequestAttempt{{
			ProviderID: 7,
			RequestID:  "supplier",
			ProtocolConversion: telemetry.NewProtocolConversion(
				telemetry.ConversionModeToolAdapted,
				"openai_responses",
				"openai_responses",
				"openai",
				"openai",
				map[string]int{"tool_lowered": 1},
			),
		}},
	})
	items, err := service.Find(t.Context(), "id", 2, false)
	require.Error(t, err)
	require.Empty(t, items)
	items, err = service.Find(t.Context(), "id", 1, false)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.True(t, items[0].Pending)
	require.Nil(t, items[0].Attempts[0].ProtocolConversion)
	// Change the returned attempt slice before querying again so shared pending
	// storage would be visible if response collection copying were missing.
	items[0].Attempts[0].RequestID = ""
	items, err = service.Find(t.Context(), "id", 0, true)
	require.NoError(t, err)
	require.Equal(t, "supplier", items[0].Attempts[0].RequestID)
	require.Equal(t, int64(7), items[0].Attempts[0].ProviderID)
	require.NotNil(t, items[0].Attempts[0].ProtocolConversion)
	require.Equal(t, "tool_adapted", items[0].Attempts[0].ProtocolConversion.Mode)
	require.Empty(t, items[0].ProviderNames)
}

// Save records a save trace event before delegating to testRepository.Save.
func (r *batchCleanupRepository) Save(ctx context.Context, records []telemetry.RequestRecord) error {
	r.mu.Lock()
	r.events = append(r.events, fmt.Sprintf("save:%d", len(records)))
	r.mu.Unlock()
	return r.testRepository.Save(ctx, records)
}

// CleanupBatch records a cleanup trace event and invokes the injected callback.
func (r *batchCleanupRepository) CleanupBatch(ctx context.Context, _ time.Time) (bool, error) {
	r.mu.Lock()
	r.events = append(r.events, "cleanup")
	r.mu.Unlock()
	return r.batch(ctx)
}

// TestRunCleanupYieldsBetweenDeleteBatchesToFlushPending enqueues a live
// snapshot during the first retention delete batch and verifies that run
// flushes the pending snapshot before executing the second delete batch.
func TestRunCleanupYieldsBetweenDeleteBatchesToFlushPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var service *Service
		calls := 0
		repo := &batchCleanupRepository{
			testRepository: &testRepository{},
		}
		repo.batch = func(context.Context) (bool, error) {
			calls++
			if calls == 1 {
				// Simulate a live request arriving while the first 10,000-row delete
				// batch is running; return more=true so cleanup must yield to Flush.
				service.Observe(telemetry.RequestRecord{RequestID: "during-cleanup", UpdatedAt: time.Now()})
				return true, nil
			}
			return false, nil
		}
		service = NewService(repo, 30, nil)
		require.NoError(t, service.Start(t.Context()))

		time.Sleep(time.Hour + time.Millisecond)
		synctest.Wait()
		require.NoError(t, service.Stop(t.Context()))

		repo.mu.Lock()
		events := append([]string(nil), repo.events...)
		repo.mu.Unlock()
		require.Equal(t, []string{"cleanup", "save:1", "cleanup"}, events)
		require.Len(t, repo.records(), 1)
		require.Equal(t, "during-cleanup", repo.records()[0].RequestID)
	})
}

// TestRunCleanupCapsFlushYieldToOneBatchAndDeadline enqueues a new snapshot
// inside every Save callback across rapid and twenty-millisecond-spaced delete
// slices, then runs a slow delete slice followed by a blocked Save. It verifies
// that rapid sub-20ms slices honor normal flush spacing without back-to-back
// writes while due slices yield at most one batch and inherit the 30s deadline.
func TestRunCleanupCapsFlushYieldToOneBatchAndDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var service *Service
		saveSeq := 0
		repo := &batchCleanupRepository{
			testRepository: &testRepository{
				save: func(context.Context, []telemetry.RequestRecord) error {
					saveSeq++
					// Enqueue another snapshot during every Save so hasPending remains
					// true after each yielded flush batch completes.
					service.Observe(telemetry.RequestRecord{
						RequestID: fmt.Sprintf("continuous-%d", saveSeq),
						UpdatedAt: time.Now(),
					})
					return nil
				},
			},
		}
		deleteCalls := 0
		repo.batch = func(context.Context) (bool, error) {
			deleteCalls++
			switch deleteCalls {
			case 1:
				service.Observe(telemetry.RequestRecord{RequestID: "seed", UpdatedAt: time.Now()})
			case 3:
				// Advance virtual time by the 20ms normal batching interval so the
				// third slice yields a second due flush after slice 2 skipped an
				// immediate back-to-back write.
				time.Sleep(requestFlushInterval)
			}
			return deleteCalls < 4, nil
		}
		service = NewService(repo, 30, nil)
		require.NoError(t, service.Start(t.Context()))

		time.Sleep(time.Hour + requestFlushInterval + time.Millisecond)
		synctest.Wait()

		repo.mu.Lock()
		events := append([]string(nil), repo.events...)
		repo.mu.Unlock()
		require.Equal(t, []string{"cleanup", "save:1", "cleanup", "cleanup", "save:1", "cleanup"}, events)

		// Clear the trailing continuous snapshot before stopping the first worker.
		repo.save = nil
		require.NoError(t, service.Stop(t.Context()))
	})

	synctest.Test(t, func(t *testing.T) {
		var service *Service
		var yieldedFlushDuration time.Duration
		repo := &batchCleanupRepository{
			testRepository: &testRepository{
				save: func(ctx context.Context, _ []telemetry.RequestRecord) error {
					started := time.Now()
					<-ctx.Done()
					yieldedFlushDuration = time.Since(started)
					return ctx.Err()
				},
			},
		}
		deleteCalls := 0
		repo.batch = func(context.Context) (bool, error) {
			deleteCalls++
			// Consume 28s of the 30s cleanup budget so the yielded flush inherits
			// only the remaining 2s rather than a full 5s write timeout.
			time.Sleep(28 * time.Second)
			service.Observe(telemetry.RequestRecord{RequestID: "deadline-bound", UpdatedAt: time.Now()})
			return true, nil
		}
		service = NewService(repo, 30, nil)
		require.NoError(t, service.Start(t.Context()))

		// Advance past the 1h cleanup trigger plus the 30s cleanup budget, staying
		// well below the next 1s retry tick after failure.
		time.Sleep(time.Hour + requestCleanupTimeout + 100*time.Millisecond)
		synctest.Wait()

		require.Equal(t, 1, deleteCalls)
		require.Equal(t, 2*time.Second, yieldedFlushDuration)

		repo.save = nil
		require.NoError(t, service.Stop(t.Context()))
	})
}

// TestRunCleanupHonorsOneSecondRetryBackoffOnFailedSave fails the first yielded
// Save during multi-slice retention cleanup while fast delete slices continue.
// Subsequent slices skip Save until the one-second retry backoff elapses, then
// flush the retained snapshot once backoff expires.
func TestRunCleanupHonorsOneSecondRetryBackoffOnFailedSave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var service *Service
		saveAttempts := 0
		repo := &batchCleanupRepository{
			testRepository: &testRepository{
				save: func(context.Context, []telemetry.RequestRecord) error {
					saveAttempts++
					if saveAttempts == 1 {
						return errors.New("database unavailable")
					}
					return nil
				},
			},
		}
		deleteCalls := 0
		repo.batch = func(context.Context) (bool, error) {
			deleteCalls++
			switch deleteCalls {
			case 1:
				service.Observe(telemetry.RequestRecord{RequestID: "retry-during-cleanup", UpdatedAt: time.Now()})
				return true, nil
			case 2:
				// Only 200ms elapsed since the failed Save; backoff must skip Save here.
				time.Sleep(200 * time.Millisecond)
				return true, nil
			case 3:
				// Reaching 1s total elapsed unlocks the retry flush after slice 3.
				time.Sleep(800 * time.Millisecond)
				return true, nil
			default:
				return false, nil
			}
		}
		service = NewService(repo, 30, nil)
		require.NoError(t, service.Start(t.Context()))

		time.Sleep(time.Hour + 1100*time.Millisecond)
		synctest.Wait()
		require.NoError(t, service.Stop(t.Context()))

		repo.mu.Lock()
		events := append([]string(nil), repo.events...)
		repo.mu.Unlock()
		require.Equal(t, []string{"cleanup", "save:1", "cleanup", "cleanup", "save:1", "cleanup"}, events)
		require.Len(t, repo.records(), 1)
		require.Equal(t, "retry-during-cleanup", repo.records()[0].RequestID)
	})
}

// TestRunWorkerFlushSpacesCleanupYieldWhenObserveRacesAfterTickEntry holds
// flushMu while runWorkerFlush starts with an empty buffer, then enqueues
// record A before unlocking flushMu so flushBatch drains A after tick entry.
// It verifies nextFlushAllowedAt advances by twenty milliseconds from actual
// batch drainage rather than pre-flush emptiness, and that virtual-clock
// retention slices honor that twenty-millisecond spacing.
func TestRunWorkerFlushSpacesCleanupYieldWhenObserveRacesAfterTickEntry(t *testing.T) {
	repo := &testRepository{}
	service := NewService(repo, 30, nil)
	ticker := time.NewTicker(requestFlushInterval)
	defer ticker.Stop()

	// Hold flushMu so runWorkerFlush enters while pending is empty and parks
	// before flushBatch acquires mu to drain pending.
	service.flushMu.Lock()
	enteredWorkerFlush := make(chan struct{})
	flushDone := make(chan bool, 1)
	go func() {
		close(enteredWorkerFlush)
		flushDone <- service.runWorkerFlush(ticker)
	}()
	<-enteredWorkerFlush
	time.Sleep(2 * time.Millisecond)

	service.Observe(telemetry.RequestRecord{RequestID: "late-arrival-A", UpdatedAt: time.Now()})
	beforeUnlock := time.Now()
	service.flushMu.Unlock()

	require.True(t, <-flushDone)
	require.Len(t, repo.records(), 1)
	require.Equal(t, "late-arrival-A", repo.records()[0].RequestID)
	require.False(t, service.nextFlushAllowedAt.IsZero())
	require.False(t, service.nextFlushAllowedAt.Before(beforeUnlock.Add(requestFlushInterval)))

	// Verify under virtual time that empty flushes clear nextFlushAllowedAt while
	// non-empty flushes enforce the 20ms spacing across subsequent cleanup slices.
	synctest.Test(t, func(t *testing.T) {
		var spacedService *Service
		cleanupRepo := &batchCleanupRepository{testRepository: &testRepository{}}
		deleteCalls := 0
		cleanupRepo.batch = func(context.Context) (bool, error) {
			deleteCalls++
			switch deleteCalls {
			case 1:
				spacedService.Observe(telemetry.RequestRecord{RequestID: "during-cleanup-B", UpdatedAt: time.Now()})
				return true, nil
			case 2:
				time.Sleep(15 * time.Millisecond)
				return true, nil
			default:
				return false, nil
			}
		}
		spacedService = NewService(cleanupRepo, 30, nil)
		spacedTicker := time.NewTicker(requestFlushInterval)
		defer spacedTicker.Stop()

		// Empty flush leaves nextFlushAllowedAt zero.
		require.True(t, spacedService.runWorkerFlush(spacedTicker))
		require.True(t, spacedService.nextFlushAllowedAt.IsZero())

		// Non-empty flush arms 20ms spacing, preventing slice 1 (+5ms) from writing B.
		spacedService.Observe(telemetry.RequestRecord{RequestID: "batch-A", UpdatedAt: time.Now()})
		require.True(t, spacedService.runWorkerFlush(spacedTicker))
		require.Equal(t, time.Now().Add(requestFlushInterval), spacedService.nextFlushAllowedAt)

		time.Sleep(5 * time.Millisecond)
		spacedService.runWorkerCleanup(spacedTicker)

		cleanupRepo.mu.Lock()
		events := append([]string(nil), cleanupRepo.events...)
		cleanupRepo.mu.Unlock()
		require.Equal(t, []string{"save:1", "cleanup", "cleanup", "save:1", "cleanup"}, events)
		require.Len(t, cleanupRepo.records(), 2)
	})
}
