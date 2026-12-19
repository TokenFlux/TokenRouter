package provider

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// quotaLifecycleClient blocks serial requests to test cancellation and stop
// result retention.
type quotaLifecycleClient struct {
	// entered is closed by the single fixture query. Tests wait for that signal
	// before shutdown, ensuring cancellation/wait assertions cover admitted work.
	entered chan struct{}
	// release optionally holds the query even after cancellation. The test closes
	// it after a stop timeout so request completion can be observed separately.
	release chan struct{}
}

// GetJSON signals one admitted request before waiting and returns nil with
// ctx.Err afterward. Callers provide an open entered channel and serialize the
// single fixture call.
//
// With release configured, cancellation alone cannot complete the request; the
// test must close release after observing the shutdown timeout. Without
// release, the request waits directly for cancellation. Returning the eventual
// context error after either wait lets lifecycle assertions separate
// cancellation delivery from actual completion, rather than simulate a
// successful quota response.
func (c *quotaLifecycleClient) GetJSON(ctx context.Context, _ string, _ map[string]string) (map[string]any, error) {
	// Signal one admitted query before waiting, letting stop assertions cover
	// active work. Explicit release can hold completion beyond cancellation so
	// the suite can observe its bounded shutdown result first.
	close(c.entered)
	if c.release != nil {
		<-c.release
	} else {
		<-ctx.Done()
	}
	return nil, ctx.Err()
}

// GetJSONRaw reports an unexpected detail call without accessing fixture
// state.
func (*quotaLifecycleClient) GetJSONRaw(context.Context, string, map[string]string) ([]byte, error) {
	return nil, errors.New("unexpected credit detail request")
}

// PostJSON reports an unexpected consumption call without accessing fixture
// state.
func (*quotaLifecycleClient) PostJSON(context.Context, string, map[string]any) (map[string]any, error) {
	return nil, errors.New("unexpected quota reset")
}

// TestOpenAIQuotaQueryChecksConfigurationBeforeLookup ensures an unavailable
// quota service cannot expose a provider lookup error or invoke an unusable reader.
func TestOpenAIQuotaQueryChecksConfigurationBeforeLookup(t *testing.T) {
	for _, configured := range []func() bool{nil, func() bool { return false }} {
		reads := 0
		service := NewOpenAIQuotaService(OpenAIQuotaOptions{
			Configured: configured,
			Read: func(context.Context, int64) (*Record, error) {
				reads++
				return nil, billing.ErrProviderNotFound
			},
		})
		_, err := service.QueryUsage(t.Context(), 42)
		require.Equal(t, "OPENAI_QUOTA_NOT_CONFIGURED", apperror.Reason(err))
		require.Zero(t, reads)
	}
}

// TestOpenAIQuotaResetLookupOrder verifies reset errors retain lookup priority
// and client preparation uses the same record that passed the initial lookup.
func TestOpenAIQuotaResetLookupOrder(t *testing.T) {
	record := &Record{
		ID: 42, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth,
		Credentials: map[string]any{"chatgpt_account_id": "fixture", "access_token": "stored"},
	}
	reads := 0
	configured := false
	clientErr := errors.New("stop before consumption")
	service := NewOpenAIQuotaService(OpenAIQuotaOptions{
		Configured: func() bool { return configured },
		Read: func(_ context.Context, id int64) (*Record, error) {
			reads++
			if id != record.ID {
				return nil, billing.ErrProviderNotFound
			}
			return record, nil
		},
		Client: func(_ context.Context, selected *Record, token string) (OpenAIQuotaClient, error) {
			require.Same(t, record, selected)
			require.Equal(t, "stored", token)
			return nil, clientErr
		},
	})
	_, err := service.ResetCredit(t.Context(), 99)
	require.ErrorIs(t, err, billing.ErrProviderNotFound)
	require.Equal(t, 1, reads)
	_, err = service.ResetCredit(t.Context(), record.ID)
	require.Equal(t, "OPENAI_QUOTA_NOT_CONFIGURED", apperror.Reason(err))
	require.Equal(t, 2, reads)

	configured = true
	_, err = service.ResetCredit(t.Context(), record.ID)
	require.ErrorIs(t, err, clientErr)
	require.Equal(t, 3, reads)
}

// TestOpenAIQuotaLifecycleCancelsAndWaits starts a blocked query then shuts
// down its service. It checks cancellation, repeated stop success, later query
// rejection, and one reader invocation without constructor-side reads.
func TestOpenAIQuotaLifecycleCancelsAndWaits(t *testing.T) {
	client := &quotaLifecycleClient{entered: make(chan struct{})}
	var reads atomic.Int32
	service := NewOpenAIQuotaService(OpenAIQuotaOptions{
		Configured: func() bool { return true },

		Read: func(context.Context, int64) (*Record, error) {
			reads.Add(1)
			return &Record{
				ID:          1,
				Platform:    "openai",
				Type:        "oauth",
				Credentials: map[string]any{"chatgpt_account_id": "fixture-provider", "access_token": "fixture-token"},
			}, nil
		},

		Client: func(context.Context, *Record, string) (OpenAIQuotaClient, error) { return client, nil },
	})
	require.Zero(t, reads.Load())
	finished := make(chan error, 1)
	// Dispatch the tracked query and wait for client entry before stopping, so
	// shutdown must cancel an active request rather than only reject future work.
	go func() { _, err := service.QueryUsage(context.Background(), 1); finished <- err }()
	<-client.entered
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, service.StopContext(ctx))
	require.ErrorIs(t, <-finished, context.Canceled)
	require.NoError(t, service.StopContext(ctx))
	_, err := service.QueryUsage(context.Background(), 1)
	require.ErrorIs(t, err, ErrOpenAIQuotaStopped)
	require.EqualValues(t, 1, reads.Load())
}

// TestOpenAIQuotaLifecycleReportsUnfinishedRequest blocks a client that
// ignores cancellation until release. It checks bounded stop timeout, eventual
// canceled query, service-labelled diagnostics, and retention of that first
// timeout after completion.
func TestOpenAIQuotaLifecycleReportsUnfinishedRequest(t *testing.T) {
	client := &quotaLifecycleClient{entered: make(chan struct{}), release: make(chan struct{})}
	service := NewOpenAIQuotaService(OpenAIQuotaOptions{
		Configured: func() bool { return true },

		Read: func(context.Context, int64) (*Record, error) {
			return &Record{
				ID:          1,
				Platform:    "openai",
				Type:        "oauth",
				Credentials: map[string]any{"chatgpt_account_id": "fixture-provider", "access_token": "fixture-token"},
			}, nil
		},

		Client: func(context.Context, *Record, string) (OpenAIQuotaClient, error) { return client, nil },
	})
	finished := make(chan error, 1)
	// Dispatch and await client entry before stop, ensuring the held request is
	// registered active work whose completion remains owned until explicit
	// release, separately from cancellation already delivered to its context.
	go func() { _, err := service.QueryUsage(context.Background(), 1); finished <- err }()
	<-client.entered
	// Bound shutdown while the fixture still awaits explicit release, exposing
	// unfinished ownership independently of cancellation already sent to its
	// context. The later release lets its deferred activity completion run.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := service.StopContext(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.True(t, strings.Contains(err.Error(), "OpenAIQuotaService"))
	close(client.release)
	require.ErrorIs(t, <-finished, context.Canceled)
	require.Equal(t, err, service.StopContext(context.Background()))
}
