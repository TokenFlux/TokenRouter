package querycache

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestQueryCacheSnapshotIsolation stores a payload with nested maps, pointers,
// a nil slice, and a time value. Source and returned-pointer mutations must
// leave later hits unchanged while nil and time values remain equivalent.
func TestQueryCacheSnapshotIsolation(t *testing.T) {
	// payload models the nested reference positions exercised by snapshot copying.
	type payload struct {
		Items []map[string]*int // nested fixture map and pointer values
		Empty []string          // nil slice fixture field
		At    time.Time         // time value fixture field
	}
	value := 3
	original := &payload{Items: []map[string]*int{{"value": &value}}, At: time.Now()}
	c := NewCache(time.Minute)
	c.Set("key", original)
	value = 9
	a, ok := c.Get("key")
	require.True(t, ok)
	first, ok := a.Payload.(*payload)
	require.True(t, ok)
	require.Equal(t, 3, *first.Items[0]["value"])
	require.Nil(t, first.Empty)
	require.True(t, first.At.Equal(original.At))
	*first.Items[0]["value"] = 17
	second, _ := c.Get("key")
	secondPayload, ok := second.Payload.(*payload)
	require.True(t, ok)
	require.Equal(t, 3, *secondPayload.Items[0]["value"])
}

// TestQueryCacheConcurrentLoadReturnsIndependentValues starts same-key calls
// while a loader waits on a release channel. Mutating one returned nested slice
// must leave other results and the stored snapshot unchanged.
func TestQueryCacheConcurrentLoadReturnsIndependentValues(t *testing.T) {
	c := NewCache(time.Minute)
	start := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	results := make([]map[string][]int, 8)
	// Each goroutine owns one result slot. Wait for all stores to finish before
	// mutating the first result and checking independence across the other slices.
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e, _, err := c.GetOrLoadContext(context.Background(), "key", func(context.Context) (any, error) {
				once.Do(func() { close(start) })
				<-release
				return map[string][]int{"values": {1, 2}}, nil
			})
			require.NoError(t, err)
			payload, ok := e.Payload.(map[string][]int)
			require.True(t, ok)
			results[i] = payload
		}(i)
	}
	// The first loader announces entry once and waits for release. Open its
	// result path before joining all callers, including any later cache hits.
	<-start
	close(release)
	wg.Wait()
	results[0]["values"][0] = 99
	for _, v := range results[1:] {
		require.Equal(t, 1, v["values"][0])
	}
	e, _ := c.Get("key")
	payload, ok := e.Payload.(map[string][]int)
	require.True(t, ok)
	require.Equal(t, 1, payload["values"][0])
}

// TestQueryCacheSetNoReturnIsolationAndAmortizedExpiredSweep verifies that
// Set and SetNoReturn start TTL after deep cloning, bound per-write expired
// eviction work, compact sparse storage once expired keys drain, and leave
// active GetOrLoadContext flights untouched during write-time sweeps.
func TestQueryCacheSetNoReturnIsolationAndAmortizedExpiredSweep(t *testing.T) {
	var nilCache *Cache
	nilCache.SetNoReturn("ignored", []int{1})

	var clockMu sync.Mutex
	fakeNow := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)
	c := NewCache(30 * time.Second)
	c.now = func() time.Time {
		clockMu.Lock()
		now := fakeNow
		clockMu.Unlock()
		return now
	}
	c.SetNoReturn("", []int{1})
	require.Empty(t, c.items)

	source := map[string][]int{"nums": {7, 8}}
	liveCache := NewCache(time.Minute)
	beforeSet := time.Now()
	setEntry := liveCache.Set("set-ttl", source)
	require.False(t, setEntry.ExpiresAt.Before(beforeSet.Add(time.Minute)), "Set must sample TTL start after cloning")

	beforeNoReturn := time.Now()
	liveCache.SetNoReturn("isolated", source)
	source["nums"][0] = 999
	hit, ok := liveCache.Get("isolated")
	require.True(t, ok)
	require.False(t, hit.ExpiresAt.Before(beforeNoReturn.Add(time.Minute)), "SetNoReturn must sample TTL start after cloning")
	isolatedMap, ok := hit.Payload.(map[string][]int)
	require.True(t, ok)
	require.Equal(t, 7, isolatedMap["nums"][0])

	// Insert 300 entries under a deterministic clock, advance past TTL, and
	// verify bounded per-write eviction plus eventual map compaction while a
	// GetOrLoadContext flight runs concurrently.
	for i := range 300 {
		c.SetNoReturn(fmt.Sprintf("ephemeral-%d", i), i)
	}
	c.mu.RLock()
	require.Equal(t, 300, len(c.items))
	c.mu.RUnlock()

	clockMu.Lock()
	fakeNow = fakeNow.Add(31 * time.Second)
	clockMu.Unlock()

	loaderStarted := make(chan struct{})
	releaseLoader := make(chan struct{})
	flightDone := make(chan error, 1)
	go func() {
		_, _, err := c.GetOrLoadContext(context.Background(), "inflight-key", func(context.Context) (any, error) {
			close(loaderStarted)
			<-releaseLoader
			return "loaded", nil
		})
		flightDone <- err
	}()
	<-loaderStarted

	// Read-expire 225 of the 300 entries via Get to cross the <= peakItems/4 (75)
	// compaction threshold while verifying Get unlinks single nodes without
	// rebuilding c.items or resetting peakItems on the read path.
	for i := range 225 {
		_, ok = c.Get(fmt.Sprintf("ephemeral-%d", i))
		require.False(t, ok)
	}
	c.mu.RLock()
	require.Equal(t, 75, len(c.items))
	require.Equal(t, 300, c.peakItems)
	c.mu.RUnlock()

	// First write sweeps expiredSweepBudget (64) of the remaining 75 expired nodes
	// and compacts the sparse map, and one more write drains the last 11 expired keys.
	c.SetNoReturn("fresh", "ok")
	c.mu.RLock()
	afterFirstSweep := len(c.items)
	peakAfterFirstWrite := c.peakItems
	c.mu.RUnlock()
	require.Equal(t, 75-expiredSweepBudget+1, afterFirstSweep)
	require.Less(t, peakAfterFirstWrite, mapCompactMinPeak, "sparse map must compact on write once live entries cross peakItems/4")

	c.SetNoReturn("fresh", "ok")
	c.mu.RLock()
	remaining := len(c.items)
	peakAfterCompact := c.peakItems
	c.mu.RUnlock()
	require.Equal(t, 1, remaining, "bounded incremental sweeps must reclaim all remaining expired entries")
	require.Less(t, peakAfterCompact, mapCompactMinPeak, "sparse map must remain compacted after spike drains")

	close(releaseLoader)
	require.NoError(t, <-flightDone)
}

// BenchmarkQueryCacheSetNoReturn compares SetNoReturn against Set on a nested
// dashboard-shaped map payload.
func BenchmarkQueryCacheSetNoReturn(b *testing.B) {
	payload := map[string][]int{
		"series_a": {1, 2, 3, 4, 5, 6, 7, 8},
		"series_b": {10, 20, 30, 40, 50, 60, 70, 80},
	}
	b.Run("Set", func(b *testing.B) {
		c := NewCache(time.Minute)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = c.Set("k", payload)
		}
	})
	b.Run("SetNoReturn", func(b *testing.B) {
		c := NewCache(time.Minute)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			c.SetNoReturn("k", payload)
		}
	})
}

// BenchmarkQueryCacheHotKeyAfterLargeExpiry compares overwriting one hot key on
// a fresh cache against overwriting one hot key after 20,000 keys expire,
// verifying O(1) per-write time independent of historical peak capacity.
func BenchmarkQueryCacheHotKeyAfterLargeExpiry(b *testing.B) {
	payload := map[string][]int{
		"series_a": {1, 2, 3, 4},
	}
	b.Run("fresh_single_key", func(b *testing.B) {
		c := NewCache(time.Minute)
		c.SetNoReturn("hot", payload)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			c.SetNoReturn("hot", payload)
		}
	})
	b.Run("after_20000_expired_keys", func(b *testing.B) {
		c := NewCache(2 * time.Millisecond)
		for i := range 20000 {
			c.SetNoReturn(fmt.Sprintf("spike-%d", i), i)
		}
		time.Sleep(10 * time.Millisecond)
		c.mu.Lock()
		c.ttl = time.Minute
		c.mu.Unlock()
		for range 20000/expiredSweepBudget + 2 {
			c.SetNoReturn("hot", payload)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			c.SetNoReturn("hot", payload)
		}
	})
}
