package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// media_auxiliary_test.go verifies Grok Realtime WebSocket upgrade validation,
// user concurrency slot ordering, route planning, and switch-budget forwarding.

type realtimePortsFixture struct {
	AuxiliaryHTTPPorts
	order           []string
	status          int
	access          *MediaAccess
	accessOK        bool
	subject         MediaSubject
	subjectOK       bool
	mappedModel     string
	maxSwitches     int
	userReleased    bool
	selectCalls     int
	observedDialMod string
}

type realtimeExecFixture struct {
	RealtimeHTTPExecution
	root *realtimePortsFixture
}

func (f *realtimePortsFixture) Access(*gin.Context) (*MediaAccess, bool) {
	return f.access, f.accessOK
}

func (f *realtimePortsFixture) Subject(*gin.Context) (MediaSubject, bool) {
	return f.subject, f.subjectOK
}

func (f *realtimePortsFixture) Logger(*gin.Context, string, ...zap.Field) *zap.Logger {
	return zap.NewNop()
}

func (f *realtimePortsFixture) Dependencies(*gin.Context, *zap.Logger) bool { return true }

func (f *realtimePortsFixture) Error(_ *gin.Context, status int, _, _ string) { f.status = status }

func (f *realtimePortsFixture) ObserveRequest(_ *gin.Context, _ string, _, _ bool) {
	f.order = append(f.order, "observe")
}

func (f *realtimePortsFixture) Plan(c *gin.Context, model string, _ bool) (context.Context, routing.GroupMappingResult) {
	f.order = append(f.order, "plan:"+model)
	mapped := f.mappedModel
	if mapped == "" {
		mapped = model
	}
	return c.Request.Context(), routing.GroupMappingResult{MappedModel: mapped, Mapped: mapped != model}
}

func (f *realtimePortsFixture) AuthLatency(*gin.Context, time.Duration) {}

func (f *realtimePortsFixture) AcquireUser(*gin.Context, MediaSubject, bool, *bool, *zap.Logger) (func(), bool) {
	f.order = append(f.order, "acquireUser")
	return func() {
		f.userReleased = true
		f.order = append(f.order, "releaseUser")
	}, true
}

func (f *realtimePortsFixture) Billing(*gin.Context) *MediaHTTPFailure {
	f.order = append(f.order, "billing")
	return nil
}

func (f *realtimePortsFixture) MaxSwitches() int { return f.maxSwitches }

func (f *realtimePortsFixture) RealtimeDialTimeout() time.Duration { return time.Second }

func (f *realtimePortsFixture) NewRealtime(*gin.Context, *zap.Logger) RealtimeHTTPExecution {
	return &realtimeExecFixture{root: f}
}

func (e *realtimeExecFixture) SelectRealtime(context.Context, map[int64]struct{}) (provider.ProviderSnapshot, bool, error) {
	e.root.selectCalls++
	return provider.ProviderSnapshot{ID: int64(e.root.selectCalls)}, true, nil
}

func (e *realtimeExecFixture) AcquireRealtime(context.Context, provider.ProviderSnapshot) (func(), bool) {
	return func() {}, true
}

func (e *realtimeExecFixture) RealtimeCredential(context.Context, provider.ProviderSnapshot) (string, error) {
	return "tok", nil
}

func (e *realtimeExecFixture) OpenRealtime(_ context.Context, _ provider.ProviderSnapshot, _, model string) (upstream.FrameConn, error) {
	e.root.observedDialMod = model
	return nil, &failover.UpstreamFailoverError{StatusCode: 502}
}

func (e *realtimeExecFixture) RealtimeOpenFailed(context.Context, provider.ProviderSnapshot, error) {}

// TestGrokRealtimeAdmissionOrderAndSlot verifies non-upgrade rejection, user
// concurrency slot acquisition before billing, route planning of mapped models,
// configurable switch budgets, and guaranteed slot release.
func TestGrokRealtimeAdmissionOrderAndSlot(t *testing.T) {
	groupID := int64(7)
	nonWS := &realtimePortsFixture{}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
	NewAuxiliaryHandler(nonWS).GrokRealtime(c)
	require.Equal(t, 426, nonWS.status)

	ports := &realtimePortsFixture{
		access:      &MediaAccess{ID: 1, GroupID: &groupID, HasGroup: true},
		accessOK:    true,
		subject:     MediaSubject{UserID: 9, Concurrency: 2},
		subjectOK:   true,
		mappedModel: "grok-voice-mapped",
		maxSwitches: 1,
	}
	c2, _ := gin.CreateTestContext(httptest.NewRecorder())
	c2.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime?model=grok-voice-latest", nil)
	c2.Request.Header.Set("Upgrade", "websocket")
	c2.Request.Header.Set("Connection", "Upgrade")

	NewAuxiliaryHandler(ports).GrokRealtime(c2)
	require.Equal(t, 502, ports.status)
	require.True(t, ports.userReleased)
	require.Equal(t, "grok-voice-mapped", ports.observedDialMod)
	require.Equal(t, 2, ports.selectCalls)
	require.Equal(t, []string{"observe", "plan:grok-voice-latest", "acquireUser", "billing", "releaseUser"}, ports.order)
}
