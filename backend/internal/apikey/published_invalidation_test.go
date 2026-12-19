package apikey

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// published_invalidation_test.go verifies that PublishedAuthCacheInvalidator
// evicts the local L1 cache synchronously before deleting and publishing to
// the shared cache, even when shared cache calls fail or are omitted.

type localInvalidatorSpy struct {
	events *[]string
	keys   []string
}

type publishedCacheSpy struct {
	APIKeyCache
	events     *[]string
	deleteErr  error
	publishErr error
}

func (s *localInvalidatorSpy) KeyInvalidateLocalAuthCache(cacheKey string) {
	s.keys = append(s.keys, cacheKey)
	if s.events != nil {
		*s.events = append(*s.events, "local:"+cacheKey)
	}
}

func (s *publishedCacheSpy) DeleteAuthCache(_ context.Context, key string) error {
	if s.events != nil {
		*s.events = append(*s.events, "delete:"+key)
	}
	return s.deleteErr
}

func (s *publishedCacheSpy) PublishAuthCacheInvalidation(_ context.Context, key string) error {
	if s.events != nil {
		*s.events = append(*s.events, "publish:"+key)
	}
	return s.publishErr
}

// TestPublishedAuthCacheInvalidator_EvictsLocalBeforeShared checks the call
// ordering, error tolerance, nil-cache handling, and empty-key no-op contract.
func TestPublishedAuthCacheInvalidator_EvictsLocalBeforeShared(t *testing.T) {
	t.Parallel()

	var _ LocalAuthCacheInvalidator = (*APIKeyService)(nil)

	rawKey := "sk-published-invalidation-test"
	hashed := AuthCacheKey(rawKey)

	var events []string
	local := &localInvalidatorSpy{events: &events}
	cache := &publishedCacheSpy{
		events:     &events,
		deleteErr:  errors.New("redis delete down"),
		publishErr: errors.New("redis publish down"),
	}

	PublishedAuthCacheInvalidator{Cache: cache, Local: local}.InvalidateAuthCacheByKey(context.Background(), rawKey)
	require.Equal(t, []string{"local:" + hashed, "delete:" + hashed, "publish:" + hashed}, events)

	// Empty credential does nothing.
	events = nil
	PublishedAuthCacheInvalidator{Cache: cache, Local: local}.InvalidateAuthCacheByKey(context.Background(), "")
	require.Empty(t, events)

	// Nil shared cache still evicts local L1 synchronously.
	PublishedAuthCacheInvalidator{Local: local}.InvalidateAuthCacheByKey(context.Background(), rawKey)
	require.Equal(t, []string{"local:" + hashed}, events)

	// Nil local invalidator still calls shared cache operations.
	events = nil
	PublishedAuthCacheInvalidator{Cache: cache}.InvalidateAuthCacheByKey(context.Background(), rawKey)
	require.Equal(t, []string{"delete:" + hashed, "publish:" + hashed}, events)
}
