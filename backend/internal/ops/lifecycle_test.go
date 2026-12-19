package ops

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type blockingSettingReader struct {
	started  chan struct{}
	canceled chan struct{}
	release  chan struct{}
	once     sync.Once
}

type stubCleanupBackend struct {
	tables []string
}

func (b *blockingSettingReader) GetValue(ctx context.Context, _ string) (string, error) {
	b.once.Do(func() { close(b.started) })
	select {
	case <-ctx.Done():
		select {
		case <-b.canceled:
		default:
			close(b.canceled)
		}
		if b.release != nil {
			<-b.release
		}
		return "", ctx.Err()
	case <-time.After(5 * time.Second):
		return "", nil
	}
}

func (b *blockingSettingReader) GetMultiple(ctx context.Context, _ []string) (map[string]string, error) {
	_, err := b.GetValue(ctx, "")
	return nil, err
}

// TestOpsLifecycleCancelsAndBoundsStop verifies opsLifecycle propagates
// cancellation on Stop, honors the stop context deadline when a worker blocks,
// and permanently prevents subsequent Start calls.
func TestOpsLifecycleCancelsAndBoundsStop(t *testing.T) {
	var lc opsLifecycle
	started := make(chan struct{})
	canceled := make(chan struct{})
	unblock := make(chan struct{})

	require.True(t, lc.start(context.Background(), func(ctx context.Context, wg *sync.WaitGroup) {
		wg.Go(func() {
			close(started)
			<-ctx.Done()
			close(canceled)
			<-unblock
		})
	}))
	<-started

	shortCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, lc.stop(shortCtx), context.DeadlineExceeded)
	<-canceled

	close(unblock)
	require.NoError(t, lc.stop(context.Background()))
	require.False(t, lc.start(context.Background(), nil))
}

// TestOpsBackgroundServicesCancelOnStop verifies Stop(ctx) cancels active work
// derived from Start(ctx) across OpsMetricsCollector, OpsAggregationService,
// and OpsCleanupService.
func TestOpsBackgroundServicesCancelOnStop(t *testing.T) {
	t.Run("metrics collector", func(t *testing.T) {
		reader := &blockingSettingReader{started: make(chan struct{}), canceled: make(chan struct{})}
		c := &OpsMetricsCollector{opsRepo: &opsRepoMock{}, db: nil, settingRepo: reader}
		c.Start(context.Background())
		<-reader.started
		require.NoError(t, c.Stop(context.Background()))
		<-reader.canceled
	})

	t.Run("aggregation service", func(t *testing.T) {
		reader := &blockingSettingReader{started: make(chan struct{}), canceled: make(chan struct{})}
		s := NewOpsAggregationService(&opsRepoMock{}, reader, nil, nil, nil, nil)
		s.Start(context.Background())
		<-reader.started
		require.NoError(t, s.Stop(context.Background()))
		<-reader.canceled
	})

	t.Run("cleanup service", func(t *testing.T) {
		reader := &blockingSettingReader{started: make(chan struct{}), canceled: make(chan struct{})}
		s := &OpsCleanupService{
			opsRepo:     &opsRepoMock{},
			db:          &stubCleanupBackend{},
			settingRepo: reader,
			cfg:         &Options{},
		}
		s.cfg.Ops.Enabled = true
		s.runCtx, s.runCancel = context.WithCancel(context.Background())
		s.started = true
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.runScheduled()
		}()
		<-reader.started
		require.NoError(t, s.Stop(context.Background()))
		<-reader.canceled
		<-done
	})

	t.Run("cleanup includes ops_job_heartbeats", func(t *testing.T) {
		backend := &stubCleanupBackend{}
		cfg := &Options{}
		cfg.Ops.Cleanup = CleanupOptions{
			ErrorLogRetentionDays:      7,
			SystemLogRetentionDays:     7,
			MinuteMetricsRetentionDays: 7,
			HourlyMetricsRetentionDays: 7,
		}
		s := &OpsCleanupService{db: backend, cfg: cfg, effective: cfg.Ops.Cleanup}
		counts, err := s.runCleanupOnce(context.Background())
		require.NoError(t, err)
		require.Contains(t, backend.tables, "ops_job_heartbeats")
		require.Contains(t, counts.String(), "job_heartbeats=1")
	})
}

func (s *stubCleanupBackend) Acquire(context.Context, string) (func(), bool) {
	return func() {}, true
}

func (s *stubCleanupBackend) AcquireMaintenance(context.Context) (func(), bool, error) {
	return func() {}, true, nil
}

func (s *stubCleanupBackend) RunTarget(_ context.Context, _ bool, _ time.Time, table, _ string, _ bool, _ int, _ time.Duration) (CleanupTargetResult, error) {
	s.tables = append(s.tables, table)
	return CleanupTargetResult{Deleted: 1, Batches: 1}, nil
}
