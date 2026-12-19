package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// ops_snapshot_v2_handler_test.go verifies preset-window cache reuse and 304
// ETag responses for GetDashboardSnapshotV2.

type snapshotHandlerRepoStub struct {
	ops.OpsRepository
	overviewCalls int
}

func (s *snapshotHandlerRepoStub) GetDashboardOverview(context.Context, *ops.OpsDashboardFilter) (*ops.OpsDashboardOverview, error) {
	s.overviewCalls++
	return &ops.OpsDashboardOverview{}, nil
}

func (*snapshotHandlerRepoStub) GetThroughputTrend(context.Context, *ops.OpsDashboardFilter, int) (*ops.OpsThroughputTrendResponse, error) {
	return &ops.OpsThroughputTrendResponse{}, nil
}

func (*snapshotHandlerRepoStub) GetErrorTrend(context.Context, *ops.OpsDashboardFilter, int) (*ops.OpsErrorTrendResponse, error) {
	return &ops.OpsErrorTrendResponse{}, nil
}

func (*snapshotHandlerRepoStub) GetLatestSystemMetrics(context.Context, int) (*ops.OpsSystemMetricsSnapshot, error) {
	return &ops.OpsSystemMetricsSnapshot{}, nil
}

func (*snapshotHandlerRepoStub) ListJobHeartbeats(context.Context) ([]*ops.OpsJobHeartbeat, error) {
	return nil, nil
}

// TestGetDashboardSnapshotV2_PresetWindowReturns304OnMatchingETag confirms back
// to back preset requests within the same minute bucket reuse the cached
// snapshot and return 304 Not Modified when If-None-Match matches.
func TestGetDashboardSnapshotV2_PresetWindowReturns304OnMatchingETag(t *testing.T) {
	repo := &snapshotHandlerRepoStub{}
	opts := &ops.Options{}
	opts.Ops.Enabled = true
	svc := ops.NewOpsService(repo, nil, opts, nil, nil, nil, nil, nil)
	handler := NewOpsHandler(svc)
	router := gin.New()
	router.GET("/api/v1/admin/ops/dashboard/snapshot-v2", handler.GetDashboardSnapshotV2)

	for range 2 {
		bucketBefore := time.Now().UTC().Truncate(time.Minute)
		callsBefore := repo.overviewCalls

		w1 := httptest.NewRecorder()
		req1 := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/dashboard/snapshot-v2?time_range=1h", nil)
		router.ServeHTTP(w1, req1)
		require.Equal(t, http.StatusOK, w1.Code)
		require.Equal(t, "miss", w1.Header().Get("X-Snapshot-Cache"))
		etag := w1.Header().Get("ETag")
		require.NotEmpty(t, etag)

		w2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/dashboard/snapshot-v2?time_range=1h", nil)
		req2.Header.Set("If-None-Match", etag)
		router.ServeHTTP(w2, req2)

		w3 := httptest.NewRecorder()
		req3 := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/dashboard/snapshot-v2?time_range=1h", nil)
		router.ServeHTTP(w3, req3)

		bucketAfter := time.Now().UTC().Truncate(time.Minute)
		if !bucketBefore.Equal(bucketAfter) {
			continue
		}
		require.Equal(t, http.StatusNotModified, w2.Code)
		require.Empty(t, w2.Body.Bytes())
		require.Equal(t, etag, w2.Header().Get("ETag"))
		require.Equal(t, http.StatusOK, w3.Code)
		require.Equal(t, "hit", w3.Header().Get("X-Snapshot-Cache"))
		require.Equal(t, callsBefore+1, repo.overviewCalls)
		return
	}
	t.Fatal("minute bucket rolled over across both attempts")
}
