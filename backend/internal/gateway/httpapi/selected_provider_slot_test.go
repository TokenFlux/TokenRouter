package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	httptestkit "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/testkit"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// slotStickyBinderSpy counts BindStickySession calls during wait-slot tests.
type slotStickyBinderSpy struct {
	calls int // recorded BindStickySession invocations
}

// BindStickySession increments the spy counter and succeeds without external I/O.
func (s *slotStickyBinderSpy) BindStickySession(context.Context, *int64, string, int64) error {
	s.calls++
	return nil
}

// TestSelectedProviderSlotOwnsOnlyAcquiredResource supplies an already acquired
// selection with a release counter and no sticky service. The acquired hook
// runs once and repeated returned releases invoke underlying cleanup once.
func TestSelectedProviderSlotOwnsOnlyAcquiredResource(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	var released atomic.Int32
	acquired := 0
	hooks := ProviderSlotHooks{Acquired: func(*gin.Context) { acquired++ }, CapacityLimited: func(*gin.Context) { t.Fatal("unexpected capacity failure") }}
	started := false
	release, ok := AcquireSelectedProviderSlot(c, nil, "session", &SelectedProviderSlot{ProviderID: 12, Acquired: true, ReleaseFunc: func() { released.Add(1) }}, false, &started, zap.NewNop(), func(int, string, string, string) { t.Fatal("unexpected HTTP error") }, nil, nil, hooks)
	require.True(t, ok)
	require.Equal(t, 1, acquired)
	require.Zero(t, released.Load())
	release()
	release()
	require.EqualValues(t, 1, released.Load())
}

// TestSelectedProviderSlotMissingWaitPlanKeepsErrorShape supplies a selection
// with no acquired slot or wait plan. It requires the capacity observation and
// unchanged 503 error category, message and empty code.
func TestSelectedProviderSlotMissingWaitPlanKeepsErrorShape(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	limited := false
	status := 0
	kind, message := "", ""
	started := false
	release, ok := AcquireSelectedProviderSlot(c, nil, "", &SelectedProviderSlot{ProviderID: 12}, false, &started, zap.NewNop(), func(s int, k, code, m string) { status = s; kind = k; message = m; require.Empty(t, code) }, nil, nil, ProviderSlotHooks{Acquired: func(*gin.Context) { t.Fatal("unexpected acquired") }, CapacityLimited: func(*gin.Context) { limited = true }})
	require.False(t, ok)
	require.Nil(t, release)
	require.True(t, limited)
	require.Equal(t, 503, status)
	require.Equal(t, "api_error", kind)
	require.Equal(t, "No available providers", message)
}

// TestSelectedProviderSlotPreservesEscapedStickyBindingOnWaitAcquire acquires
// wait-planned provider slots across both quick admission and queued retry with
// PreserveStickyBinding enabled and then disabled. It verifies that escaped
// selections skip immediate sticky cache writes while ordinary wait-slot
// acquisitions bind the session.
func TestSelectedProviderSlotPreservesEscapedStickyBindingOnWaitAcquire(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	started := false
	spy := &slotStickyBinderSpy{}
	cache := &httptestkit.ConcurrencySequence{
		ProviderSeq: []bool{true, false, true, true},
	}
	helper := NewConcurrencyHelper(scheduler.NewConcurrencyService(cache), SSEPingFormatNone, 5*time.Millisecond)
	hooks := ProviderSlotHooks{
		Acquired:        func(*gin.Context) {},
		CapacityLimited: func(*gin.Context) { t.Fatal("unexpected capacity failure") },
	}

	release, ok := AcquireSelectedProviderSlot(
		c,
		nil,
		"session-escaped",
		&SelectedProviderSlot{
			ProviderID:            77,
			PreserveStickyBinding: true,
			WaitPlan:              &scheduler.ProviderWaitPlan{ProviderID: 77, MaxConcurrency: 5, Timeout: time.Second, MaxWaiting: 2},
		},
		false,
		&started,
		zap.NewNop(),
		func(int, string, string, string) { t.Fatal("unexpected HTTP error") },
		helper,
		spy,
		hooks,
	)
	require.True(t, ok)
	require.Zero(t, spy.calls)
	if release != nil {
		release()
	}

	release, ok = AcquireSelectedProviderSlot(
		c,
		nil,
		"session-escaped",
		&SelectedProviderSlot{
			ProviderID:            77,
			PreserveStickyBinding: true,
			WaitPlan:              &scheduler.ProviderWaitPlan{ProviderID: 77, MaxConcurrency: 5, Timeout: time.Second, MaxWaiting: 2},
		},
		false,
		&started,
		zap.NewNop(),
		func(int, string, string, string) { t.Fatal("unexpected HTTP error") },
		helper,
		spy,
		hooks,
	)
	require.True(t, ok)
	require.Zero(t, spy.calls)
	if release != nil {
		release()
	}

	release, ok = AcquireSelectedProviderSlot(
		c,
		nil,
		"session-escaped",
		&SelectedProviderSlot{
			ProviderID:            77,
			PreserveStickyBinding: false,
			WaitPlan:              &scheduler.ProviderWaitPlan{ProviderID: 77, MaxConcurrency: 5, Timeout: time.Second, MaxWaiting: 2},
		},
		false,
		&started,
		zap.NewNop(),
		func(int, string, string, string) { t.Fatal("unexpected HTTP error") },
		helper,
		spy,
		hooks,
	)
	require.True(t, ok)
	require.Equal(t, 1, spy.calls)
	if release != nil {
		release()
	}
}
