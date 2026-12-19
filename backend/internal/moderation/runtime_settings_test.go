package moderation

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	notice "github.com/TokenFlux/TokenRouter/internal/notification/contract"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// runtime_settings_test.go verifies unified moderation cache invalidation,
// TTL overflow clamping, proxy cache revision guards, lazy worker/queue
// initialization, incomplete audit classification, and nil-UserID email safety.

type subscribableSettingRepo struct {
	settings.Repository
	mu           sync.Mutex
	values       map[string]string
	getMulti     int
	getValue     int
	subscribers  []func()
	unsubscribed int
}

type failingRiskSender struct{}

type gatedProxyRepo struct {
	calls   atomic.Int64
	started chan struct{}
	release chan struct{}
	url     atomic.Value
}

func (r *subscribableSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.getValue++
	v, ok := r.values[key]
	if !ok {
		return "", settings.ErrSettingNotFound
	}
	return v, nil
}

func (r *subscribableSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.getMulti++
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *subscribableSettingRepo) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	if r.values == nil {
		r.values = map[string]string{}
	}
	r.values[key] = value
	r.mu.Unlock()
	return nil
}

func (r *subscribableSettingRepo) Subscribe(fn func()) func() {
	r.mu.Lock()
	r.subscribers = append(r.subscribers, fn)
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		r.unsubscribed++
		r.mu.Unlock()
	}
}

func (r *subscribableSettingRepo) notify() {
	r.mu.Lock()
	subs := append([]func(){}, r.subscribers...)
	r.mu.Unlock()
	for _, fn := range subs {
		fn()
	}
}

func (failingRiskSender) SendViolationEmail(context.Context, *notice.RiskPolicy, *notice.RiskLog) error {
	return errors.New("smtp unavailable")
}

func (failingRiskSender) SendAccountDisabledEmail(context.Context, *notice.RiskPolicy, *notice.RiskLog) error {
	return errors.New("smtp unavailable")
}

func (failingRiskSender) SendCyberAccountDisabledEmail(context.Context, *notice.RiskPolicy, *notice.RiskWarning) error {
	return errors.New("smtp unavailable")
}

func (g *gatedProxyRepo) Lookup(ctx context.Context, _ int64, _ time.Time) (ProxyInfo, error) {
	n := g.calls.Add(1)
	if n == 1 && g.started != nil {
		close(g.started)
		select {
		case <-g.release:
		case <-ctx.Done():
			return ProxyInfo{}, ctx.Err()
		}
	}
	u, _ := g.url.Load().(string)
	return ProxyInfo{Name: "p", URL: u, Active: true, Status: StatusActive}, nil
}

// TestParseCyberSessionBlockTTLClampsOverflow checks that positive seconds
// above math.MaxInt64/int64(time.Second) clamp safely without wrapping negative.
func TestParseCyberSessionBlockTTLClampsOverflow(t *testing.T) {
	wantMax := time.Duration(maxCyberSessionBlockTTLSeconds) * time.Second
	require.Positive(t, wantMax)
	require.Equal(t, wantMax, parseCyberSessionBlockTTL(strconv.FormatInt(math.MaxInt64, 10)))
	require.Equal(t, wantMax, parseCyberSessionBlockTTL("999999999999999999999999"))
	require.Equal(t, time.Hour, parseCyberSessionBlockTTL("0"))
	require.Equal(t, time.Hour, parseCyberSessionBlockTTL("-5"))
	require.Equal(t, time.Hour, parseCyberSessionBlockTTL("invalid"))
	require.Equal(t, 120*time.Second, parseCyberSessionBlockTTL("120"))

	_, vals, err := PrepareAdminSettings(AdminSettings{CyberSessionBlockTTLSeconds: math.MaxInt})
	require.NoError(t, err)
	require.Equal(t, strconv.FormatInt(maxCyberSessionBlockTTLSeconds, 10), vals[SettingKeyCyberSessionBlockTTLSeconds])
}

// TestModerationRuntimeCacheUnifiedInvalidation verifies RuntimeSettings and
// ContentModerationService both invalidate on store notification, batch-read
// keys, and stop unsubscribes cleanly.
func TestModerationRuntimeCacheUnifiedInvalidation(t *testing.T) {
	cfg := defaultContentModerationConfig()
	cfg.Enabled = true
	cfg.ModelFilter = ContentModerationModelFilter{Type: ContentModerationModelFilterInclude, Models: []string{"GPT-5"}}
	cfg.GroupIDs = []int64{10}
	cfg.AllGroups = false
	cfg.APIKeys = []string{"sk-a", "sk-b"}
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)

	store := &subscribableSettingRepo{values: map[string]string{
		settings.SettingKeyRiskControlEnabled: "true",
		SettingKeyContentModerationConfig:     string(rawCfg),
		SettingKeyCyberSessionBlockEnabled:    "true",
		SettingKeyCyberSessionBlockTTLSeconds: "900",
	}}
	rs := NewRuntimeSettings(store, settings.ErrSettingNotFound)
	defer rs.Close()
	svc := newTestModeration(store, &contentModerationTestRepo{}, nil, nil, nil, nil, nil)
	svc.runtimeCacheTTL = time.Hour

	enabled, ttl := rs.GetCyberSessionBlockRuntime(context.Background())
	require.True(t, enabled)
	require.Equal(t, 900*time.Second, ttl)
	require.Zero(t, store.getValue, "RuntimeSettings should use GetMultiple when available")

	gid := int64(10)
	inScope, err := svc.CyberWarningInScope(context.Background(), ContentModerationCyberWarningInput{GroupID: &gid, Model: "gpt-5"})
	require.NoError(t, err)
	require.True(t, inScope)
	inScope, err = svc.CyberWarningInScope(context.Background(), ContentModerationCyberWarningInput{GroupID: &gid, Model: "other"})
	require.NoError(t, err)
	require.False(t, inScope)
	require.Zero(t, store.getValue, "CyberWarningInScope should read cached runtimeSnapshot")

	snap := svc.runtimeSnapshot.Load()
	require.NotNil(t, snap)
	require.Len(t, snap.apiKeyEntries, 2)
	require.Contains(t, snap.modelFilterSet, "gpt-5")
	require.Contains(t, snap.groupIDSet, int64(10))

	// Flip settings and notify: both caches must invalidate immediately.
	store.mu.Lock()
	store.values[SettingKeyCyberSessionBlockEnabled] = "false"
	store.values[settings.SettingKeyRiskControlEnabled] = "false"
	store.mu.Unlock()
	store.notify()

	enabled, _ = rs.GetCyberSessionBlockRuntime(context.Background())
	require.False(t, enabled)
	inScope, err = svc.CyberWarningInScope(context.Background(), ContentModerationCyberWarningInput{GroupID: &gid, Model: "gpt-5"})
	require.NoError(t, err)
	require.False(t, inScope)

	require.NoError(t, svc.StopContext(context.Background()))
	require.Equal(t, 1, store.unsubscribed)
}

// TestModerationProxyCacheRevisionPreventsStaleOverwrite ensures an in-flight
// proxy lookup started before InvalidateProxyCache cannot overwrite the cleared
// cache entry after invalidation.
func TestModerationProxyCacheRevisionPreventsStaleOverwrite(t *testing.T) {
	repo := &gatedProxyRepo{started: make(chan struct{}), release: make(chan struct{})}
	repo.url.Store("http://old-proxy:8080")
	svc := newTestModeration(nil, nil, nil, nil, nil, nil, nil)
	svc.SetProxyRepository(repo)

	errCh := make(chan error, 1)
	go func() {
		_, err := svc.resolveModerationProxyURL(context.Background(), 7)
		errCh <- err
	}()
	<-repo.started
	repo.url.Store("http://new-proxy:8080")
	svc.InvalidateProxyCache()
	close(repo.release)
	require.NoError(t, <-errCh)

	require.Nil(t, svc.moderationProxyCache.Load(), "stale lookup must not repopulate cache after invalidation")
	got, err := svc.resolveModerationProxyURL(context.Background(), 7)
	require.NoError(t, err)
	require.Equal(t, "http://new-proxy:8080", got)
}

// TestModerationLazyQueueAndWorkersNotAllocatedWhenDisabled checks that
// Start and disabled Check calls neither allocate the 100k queue nor spawn the
// 32 background worker goroutines until work is actually enqueued.
func TestModerationLazyQueueAndWorkersNotAllocatedWhenDisabled(t *testing.T) {
	cfg := defaultContentModerationConfig()
	cfg.Enabled = false
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)
	svc := newTestModeration(
		&contentModerationTestSettingRepo{values: map[string]string{
			settings.SettingKeyRiskControlEnabled: "false",
			SettingKeyContentModerationConfig:     string(rawCfg),
		}},
		&contentModerationTestRepo{},
		nil, nil, nil, nil, nil,
	)
	require.Nil(t, svc.asyncQueue)
	svc.Start()
	defer func() { require.NoError(t, svc.StopContext(context.Background())) }()

	decision, err := svc.Check(context.Background(), ContentModerationCheckInput{
		Protocol: ContentModerationProtocolOpenAIChat,
		Body:     []byte(`{"messages":[{"role":"user","content":"hello"}]}`),
	})
	require.NoError(t, err)
	require.True(t, decision.Allowed)
	svc.runtimeMu.RLock()
	require.Nil(t, svc.asyncQueue)
	require.False(t, svc.workersStarted)
	svc.runtimeMu.RUnlock()
}

// TestModerationPartialFailureWithoutHitRecordsIncomplete verifies that when at
// least one unit succeeds without a hit and another unit fails, the recorded
// action is incomplete rather than allow.
func TestModerationPartialFailureWithoutHitRecordsIncomplete(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := decodeModerationRawInput(t, r)
		if strings.Contains(string(raw), "marker=fail") {
			http.Error(w, "image rejected", http.StatusBadRequest)
			return
		}
		require.NoError(t, json.NewEncoder(w).Encode(moderationAPIResponse{Results: []moderationAPIResult{{CategoryScores: map[string]float64{"sexual": 0.01}}}}))
	}))
	defer server.Close()

	imageData := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M/wHwAF/gL+Z8dZAAAAAElFTkSuQmCC"
	body, err := json.Marshal(map[string]any{"messages": []any{map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;marker=fail;base64," + imageData}},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;marker=ok;base64," + imageData}},
		},
	}}})
	require.NoError(t, err)
	svc, repo := newExpandedModerationTestService(t, server.URL, false)
	defer func() { require.NoError(t, svc.StopContext(context.Background())) }()

	decision, err := svc.Check(context.Background(), ContentModerationCheckInput{Protocol: ContentModerationProtocolOpenAIChat, Body: body})
	require.NoError(t, err)
	require.True(t, decision.Allowed)
	require.False(t, decision.Blocked)
	require.Equal(t, ContentModerationActionIncomplete, decision.Action)
	logs := requireContentModerationLogCount(t, repo, 1)
	require.Equal(t, ContentModerationActionIncomplete, logs[0].Action)
	require.False(t, logs[0].AuditComplete)
	require.Equal(t, int64(1), svc.preBlockErrors.Load())
}

// TestModerationSendFlaggedNotificationNilUserIDDoesNotPanic ensures email
// failure diagnostics safely handle a nil log.UserID pointer.
func TestModerationSendFlaggedNotificationNilUserIDDoesNotPanic(t *testing.T) {
	svc := &ContentModerationService{emailService: failingRiskSender{}}
	cfg := defaultContentModerationConfig()
	cfg.EmailOnHit = true
	log := &ContentModerationLog{Flagged: true, UserEmail: "user@example.com", Action: ContentModerationActionBlock}
	require.NotPanics(t, func() {
		svc.sendFlaggedNotificationSideEffects(context.Background(), cfg, log, true)
	})
	require.False(t, log.EmailSent)
}
