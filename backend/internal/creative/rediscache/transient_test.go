package rediscache

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
)

// Miniredis fixtures inspect payload/media round trips, expiry, and queue
// ownership through the Redis adapter. Virtual TTL advancement removes
// temporary data, while direct aging of one active score permits a replacement
// reservation whose new token fences the former acknowledgment.

// cancelOutputWrite simulates loss of the worker lease after the first
// successful staging write, before publication.
type cancelOutputWrite struct {
	cancel context.CancelFunc // test-owned lease cancellation
}

// commandRecorderHook records executed Redis command names for assertions.
type commandRecorderHook struct {
	mu       sync.Mutex
	commands []string
}

// DialHook preserves the test client connection settings.
func (cancelOutputWrite) DialHook(next redis.DialHook) redis.DialHook { return next }

// ProcessPipelineHook leaves unrelated pipeline commands unchanged.
func (cancelOutputWrite) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// ProcessHook cancels only after Redis has accepted the chunk.
func (h cancelOutputWrite) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if err == nil && (cmd.Name() == "eval" || cmd.Name() == "evalsha") {
			h.cancel()
		}
		return err
	}
}

// newCreativeTestRedis starts a test-owned miniredis server and client for
// adapter fixtures. RunT owns server cleanup, while the helper registers
// client close after the test finishes.
func newCreativeTestRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	t.Helper()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	// The test server lifetime is registered by RunT. Close this borrowed-client
	// fixture after adapter assertions, discarding cleanup errors so they do not
	// replace the scenario result.
	t.Cleanup(func() { _ = client.Close() })
	return server, client
}

// newCreativeTestTransientStore returns the Redis transient adapter configured
// for a sixty-second lifetime. The supplied client is borrowed from its
// fixture and remains owned by that fixture cleanup.
func newCreativeTestTransientStore(client *redis.Client) creative.CreativeTransientStore {
	return NewCreativeTransientStore(client, &TransientOptions{TransientTTLSeconds: 60})
}

// TestCreativeTransientStoreRoundTrip stores prompt metadata, two inputs,
// mask, and output, then reads the expected values. Repeated output deletion
// succeeds and task cleanup makes the listed remaining resources unreadable.
func TestCreativeTransientStoreRoundTrip(t *testing.T) {
	_, client := newCreativeTestRedis(t)
	store := newCreativeTestTransientStore(client)
	ctx := context.Background()
	runID := "crun_testroundtrip0123"

	payload := &image.TaskPayload{
		RunID:       runID,
		UserID:      7,
		GroupID:     12,
		APIKeyID:    900,
		Model:       "gemini-3.1-flash-image",
		Operation:   image.OperationInpaint,
		Prompt:      "临时 prompt",
		SourceCount: 2,
		HasMask:     true,
	}
	require.NoError(t, store.SavePayload(ctx, runID, payload))
	loaded, err := store.LoadPayload(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, payload.Prompt, loaded.Prompt)

	require.NoError(t, store.SaveInput(ctx, runID, 0, []byte("img0")))
	require.NoError(t, store.SaveInput(ctx, runID, 1, []byte("img1")))
	inputs, err := store.LoadInputs(ctx, runID, 2)
	require.NoError(t, err)
	require.Equal(t, [][]byte{[]byte("img0"), []byte("img1")}, inputs)

	require.NoError(t, store.SaveMask(ctx, runID, []byte("mask")))
	mask, err := store.LoadMask(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, []byte("mask"), mask)

	require.NoError(t, store.SaveOutput(ctx, runID, 0, []byte("out0"), time.Minute))
	output, err := store.OpenOutput(ctx, runID, 0)
	require.NoError(t, err)
	outputBytes, err := io.ReadAll(output.Content)
	require.NoError(t, err)
	require.Equal(t, []byte("out0"), outputBytes)

	// Deleting an output twice succeeds.
	require.NoError(t, store.DeleteOutput(ctx, runID, 0))
	require.NoError(t, store.DeleteOutput(ctx, runID, 0))
	_, err = store.OpenOutput(ctx, runID, 0)
	require.Error(t, err)

	// Task cleanup removes the remaining payload, mask, and inputs.
	require.NoError(t, store.DeleteRunTransient(ctx, runID, 2, 1))
	_, err = store.LoadPayload(ctx, runID)
	require.Error(t, err)
	_, err = store.LoadMask(ctx, runID)
	require.Error(t, err)
	_, err = store.LoadInputs(ctx, runID, 2)
	require.Error(t, err)
}

// TestCreativeTransientStoreExpiry stores payload and output under the
// sixty-second fixture lifetime. Fast-forwarding miniredis beyond that
// lifetime makes both reads match the legacy transient-failed sentinel.
func TestCreativeTransientStoreExpiry(t *testing.T) {
	server, client := newCreativeTestRedis(t)
	store := newCreativeTestTransientStore(client)
	ctx := context.Background()
	runID := "crun_testexpiry012345"

	require.NoError(t, store.SavePayload(ctx, runID, &image.TaskPayload{RunID: runID, Prompt: "x"}))
	require.NoError(t, store.SaveOutput(ctx, runID, 0, []byte("out"), time.Minute))

	// Advance the simulated Redis expiry clock beyond its configured lifetime so
	// this test observes missing keys without waiting for wall-clock expiration.
	server.FastForward(61 * time.Second)

	_, err := store.LoadPayload(ctx, runID)
	require.ErrorIs(t, err, creative.ErrCreativeTransientFailed)
	_, err = store.OpenOutput(ctx, runID, 0)
	require.ErrorIs(t, err, creative.ErrCreativeTransientFailed)
}

// TestCreativeTransientStoreInputsMissing saves only source index zero while
// asking for two inputs. The complete load returns an error rather than a
// successfully truncated source list.
func TestCreativeTransientStoreInputsMissing(t *testing.T) {
	_, client := newCreativeTestRedis(t)
	store := newCreativeTestTransientStore(client)
	ctx := context.Background()
	runID := "crun_testmissing012345"

	require.NoError(t, store.SaveInput(ctx, runID, 0, []byte("img0")))
	_, err := store.LoadInputs(ctx, runID, 2)
	require.Error(t, err)
}

// TestCreativeQueueEnqueueReserveAck enqueues and reserves one run, then
// acknowledges its token. It checks duplicate admission, empty second reserve,
// invalid IDs, and no delayed work after acknowledgment.
func TestCreativeQueueEnqueueReserveAck(t *testing.T) {
	_, client := newCreativeTestRedis(t)
	queue := NewCreativeQueue(client, &QueueOptions{
		QueueReadyKey:      "creative:queue:ready",
		QueueDelayedKey:    "creative:queue:delayed",
		QueueActiveKey:     "creative:queue:active",
		InflightKeyPrefix:  "creative:queue:inflight:",
		LockKeyPrefix:      "creative:queue:lock:",
		InflightTTLSeconds: 3600,
		JobLockTTLSeconds:  60,
	})
	ctx := context.Background()
	runID := "crun_testqueue0123456"

	require.NoError(t, queue.Enqueue(ctx, runID))
	// Duplicate enqueue attempts return a conflict.
	require.ErrorIs(t, queue.Enqueue(ctx, runID), creative.ErrCreativeAlreadyQueued)

	reserved, err := queue.Reserve(ctx, time.Second)
	require.NoError(t, err)
	require.Equal(t, runID, reserved.RunID)

	// A reserved task is no longer available to another reservation.
	_, err = queue.Reserve(ctx, 50*time.Millisecond)
	require.ErrorIs(t, err, creative.ErrCreativeQueueEmpty)

	// Invalid task IDs are rejected before enqueueing.
	require.ErrorIs(t, queue.Enqueue(ctx, "bad-id"), creative.ErrInvalidCreativeQueuePayload)

	// Acknowledgment leaves no delayed task to return to ready.
	require.NoError(t, queue.Ack(ctx, runID, reserved.LeaseToken))
	moved, err := queue.MoveDueDelayedToReady(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 0, moved)
}

// TestCreativeQueueRecoverStaleActive reserves one run with a fresh active
// timestamp. The listed positive threshold recovers zero entries, and a zero
// stale duration returns the invalid-payload error.
func TestCreativeQueueRecoverStaleActive(t *testing.T) {
	_, client := newCreativeTestRedis(t)
	queue := NewCreativeQueue(client, &QueueOptions{
		QueueReadyKey:      "creative:queue:ready",
		QueueDelayedKey:    "creative:queue:delayed",
		QueueActiveKey:     "creative:queue:active",
		InflightKeyPrefix:  "creative:queue:inflight:",
		LockKeyPrefix:      "creative:queue:lock:",
		InflightTTLSeconds: 3600,
		JobLockTTLSeconds:  60,
	})
	ctx := context.Background()
	runID := "crun_testrecover012345"

	require.NoError(t, queue.Enqueue(ctx, runID))
	reserved, err := queue.Reserve(ctx, time.Second)
	require.NoError(t, err)
	require.Equal(t, runID, reserved.RunID)

	// A freshly reserved task is not stale.
	recovered, err := queue.RecoverStaleActive(ctx, time.Minute, 10)
	require.NoError(t, err)
	require.Equal(t, 0, recovered)

	// A zero stale threshold is invalid.
	_, err = queue.RecoverStaleActive(ctx, 0, 10)
	require.ErrorIs(t, err, creative.ErrInvalidCreativeQueuePayload)
}

// TestCreativeQueueLeaseFencingOldWorkerCannotAck ages one active score and
// recovers its task for a second reservation. The lease changes, the old token
// cannot acknowledge, and the new token succeeds.
func TestCreativeQueueLeaseFencingOldWorkerCannotAck(t *testing.T) {
	_, client := newCreativeTestRedis(t)
	queue := NewCreativeQueue(client, &QueueOptions{
		QueueReadyKey: "creative:queue:ready", QueueDelayedKey: "creative:queue:delayed", QueueActiveKey: "creative:queue:active",
		InflightKeyPrefix: "creative:queue:inflight:", InflightTTLSeconds: 3600,
	})
	ctx := context.Background()
	runID := "crun_testfencing012345"
	require.NoError(t, queue.Enqueue(ctx, runID))
	first, err := queue.Reserve(ctx, time.Second)
	require.NoError(t, err)
	// Age worker A's heartbeat so recovery moves the task and clears its
	// lease token atomically.
	require.NoError(t, client.ZAdd(ctx, "creative:queue:active", redis.Z{Score: float64(time.Now().Add(-time.Hour).UnixMilli()), Member: runID}).Err())
	moved, err := queue.RecoverStaleActive(ctx, time.Minute, 10)
	require.NoError(t, err)
	require.Equal(t, 1, moved)
	second, err := queue.Reserve(ctx, time.Second)
	require.NoError(t, err)
	require.NotEqual(t, first.LeaseToken, second.LeaseToken)
	require.ErrorIs(t, queue.Ack(ctx, runID, first.LeaseToken), creative.ErrCreativeLeaseLost)
	require.NoError(t, queue.Ack(ctx, runID, second.LeaseToken))
}

// TestOutputChunkReplay uses the same offsets after a missed reply. A gap,
// expiry or short write must not make a partial image visible.
func TestOutputChunkReplay(t *testing.T) {
	server, rdb := newCreativeTestRedis(t)
	ctx := t.Context()
	key, tmp := "creative:output:test:0", "creative:output:test:0:saving:nonce"
	deadline := time.Now().Add(time.Minute).UnixMilli()
	for range 2 {
		n, err := writeOutputChunk.Run(ctx, rdb, []string{tmp}, 0, []byte("abc"), deadline).Int64()
		require.NoError(t, err)
		require.EqualValues(t, 3, n)
	}
	n, err := publishOutput.Run(ctx, rdb, []string{tmp, key}, 6).Int64()
	require.NoError(t, err)
	require.Zero(t, n)
	require.False(t, server.Exists(key))
	require.Positive(t, server.TTL(tmp))
	n, err = writeOutputChunk.Run(ctx, rdb, []string{tmp}, 4, []byte("def"), deadline).Int64()
	require.NoError(t, err)
	require.EqualValues(t, -1, n)
	server.FastForward(2 * time.Minute)
	n, err = writeOutputChunk.Run(ctx, rdb, []string{tmp}, 3, []byte("def"), deadline).Int64()
	require.NoError(t, err)
	require.EqualValues(t, -1, n)
	require.False(t, server.Exists(tmp))
	store := newCreativeTestTransientStore(rdb)
	data := bytes.Repeat([]byte{0x59}, creative.CreativeOutputChunkBytes+3)
	require.NoError(t, store.SaveOutput(ctx, "test", 0, data, time.Minute))
	require.Equal(t, []string{key}, server.Keys())
	result, err := store.OpenOutput(ctx, "test", 0)
	require.NoError(t, err)
	actual, err := io.ReadAll(result.Content)
	require.NoError(t, err)
	require.True(t, bytes.Equal(data, actual))
}

// TestOutputCancellationCleansStaging verifies cleanup can outlive a cancelled
// worker and cannot replace a previously published output with partial bytes.
func TestOutputCancellationCleansStaging(t *testing.T) {
	server, client := newCreativeTestRedis(t)
	store := newCreativeTestTransientStore(client)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	require.NoError(t, store.SaveOutput(ctx, "test", 0, []byte("first"), time.Minute))
	client.AddHook(cancelOutputWrite{cancel: cancel})
	err := store.SaveOutput(ctx, "test", 0, make([]byte, creative.CreativeOutputChunkBytes+1), time.Minute)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, []string{"creative:output:test:0"}, server.Keys())
	require.Equal(t, "first", client.Get(t.Context(), "creative:output:test:0").Val())
}

func (*commandRecorderHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (*commandRecorderHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (h *commandRecorderHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.mu.Lock()
		h.commands = append(h.commands, strings.ToUpper(cmd.Name()))
		h.mu.Unlock()
		return next(ctx, cmd)
	}
}

// TestCreativeTransientDeleteNeverUsesKeys verifies DeleteRunTransient issues
// exact DEL commands for the supplied counts and never falls back to KEYS.
func TestCreativeTransientDeleteNeverUsesKeys(t *testing.T) {
	server, client := newCreativeTestRedis(t)
	recorder := &commandRecorderHook{}
	client.AddHook(recorder)
	store := newCreativeTestTransientStore(client)
	ctx := t.Context()

	runZero := "crun_nokeys_zero"
	require.NoError(t, store.SavePayload(ctx, runZero, &image.TaskPayload{RunID: runZero, Prompt: "p"}))
	require.NoError(t, store.SaveMask(ctx, runZero, []byte("m")))
	require.NoError(t, store.SaveInput(ctx, runZero, 0, []byte("i0")))
	require.NoError(t, store.DeleteRunTransient(ctx, runZero, 0, 0))
	require.False(t, server.Exists("creative:payload:"+runZero))
	require.False(t, server.Exists("creative:mask:"+runZero))
	// Unknown-count legacy input stays until TTL rather than triggering KEYS.
	require.True(t, server.Exists("creative:input:"+runZero+":0"))

	runExact := "crun_nokeys_exact"
	require.NoError(t, store.SavePayload(ctx, runExact, &image.TaskPayload{RunID: runExact, Prompt: "p"}))
	require.NoError(t, store.SaveInput(ctx, runExact, 0, []byte("i0")))
	require.NoError(t, store.SaveInput(ctx, runExact, 1, []byte("i1")))
	require.NoError(t, store.SaveInput(ctx, runExact, 2, []byte("i2")))
	require.NoError(t, store.SaveOutput(ctx, runExact, 0, []byte("o0"), time.Minute))
	require.NoError(t, store.DeleteRunTransient(ctx, runExact, 2, 1))
	require.False(t, server.Exists("creative:payload:"+runExact))
	require.False(t, server.Exists("creative:input:"+runExact+":0"))
	require.False(t, server.Exists("creative:input:"+runExact+":1"))
	require.False(t, server.Exists("creative:output:"+runExact+":0"))
	require.True(t, server.Exists("creative:input:"+runExact+":2"))

	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	require.NotContains(t, recorder.commands, "KEYS")
}
