package apikey

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/ipmatch"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// authenticate_test.go verifies APIKeyService authentication snapshot behavior
// and single-pass per-request IP rule compilation on cache hits. Authentication
// copies Key-level policies into returned views while keeping reconstructed
// APIKey and CompiledIPRules pointers private to each caller.

// TestAPIKeyService_Authenticate_CopiesForceClaude1hCache authenticates active
// credentials with disabled and enabled Claude one-hour cache flags. It checks
// the returned access snapshot exposes each credential's configured override.
func TestAPIKeyService_Authenticate_CopiesForceClaude1hCache(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		repo := &authRepoStub{
			getByKeyForAuth: func(_ context.Context, key string) (*APIKey, error) {
				return &APIKey{
					ID:                 21,
					UserID:             3,
					Key:                key,
					Status:             StatusAPIKeyActive,
					ForceClaude1hCache: enabled,
					User: &identity.User{
						ID:     3,
						Status: identity.StatusActive,
					},
				}, nil
			},
		}
		svc := NewAPIKeyService(repo, nil, nil, nil, nil, nil, &Options{})
		svc.Start()
		t.Cleanup(svc.Stop)

		access, err := svc.Authenticate(context.Background(), "sk-auth-claude-cache", AuthenticationInput{})
		require.NoError(t, err)
		require.NotNil(t, access)
		require.Equal(t, enabled, access.ForceClaude1hCache())
	}
}

// TestGetByKeyCompilesIPRulesOncePerRequestWithPrivatePointers verifies that
// uncompiled cache reconstruction defers IP rule compilation to GetByKey's
// post-permission preparation while exported snapshot helpers keep compiling
// rules and every GetByKey hit returns request-private CompiledIPRules pointers.
func TestGetByKeyCompilesIPRulesOncePerRequestWithPrivatePointers(t *testing.T) {
	groupID := int64(11)
	dbLoads := 0
	repo := &authRepoStub{
		getByKeyForAuth: func(_ context.Context, key string) (*APIKey, error) {
			dbLoads++
			return &APIKey{
				ID:          77,
				UserID:      5,
				Key:         key,
				Status:      StatusAPIKeyActive,
				GroupID:     &groupID,
				Group:       &routing.Group{ID: groupID, Status: routing.StatusActive},
				IPWhitelist: []string{"198.51.100.0/24", "2001:db8::/32"},
				IPBlacklist: []string{"198.51.100.99"},
				User: &identity.User{
					ID:                      5,
					Status:                  identity.StatusActive,
					GroupRestrictionsLoaded: true,
				},
			}, nil
		},
	}
	svc := NewAPIKeyService(repo, nil, nil, nil, nil, nil, &Options{
		APIKeyAuth: APIKeyAuthCacheConfig{
			L1Size:       1000,
			L1TTLSeconds: 60,
		},
	})
	compileCalls := 0
	svc.compileIPRules = func(patterns []string) *ipmatch.CompiledIPRules {
		compileCalls++
		return ipmatch.CompileIPRules(patterns)
	}
	svc.Start()
	t.Cleanup(svc.Stop)

	ctx := context.Background()
	first, err := svc.GetByKey(ctx, "sk-ip-once")
	require.NoError(t, err)
	// Initial DB miss compiles IP whitelist and blacklist once (2 calls total).
	require.Equal(t, 2, compileCalls)
	svc.authCacheL1.Load().Wait()

	compileCalls = 0
	second, err := svc.GetByKey(ctx, "sk-ip-once")
	require.NoError(t, err)
	require.Equal(t, 1, dbLoads)
	// L1 cache hit must invoke CompileIPRules once for whitelist and once for
	// blacklist (2 calls total, never 4).
	require.Equal(t, 2, compileCalls)
	require.NotSame(t, first, second)
	require.NotNil(t, first.CompiledIPWhitelist)
	require.NotNil(t, first.CompiledIPBlacklist)
	require.NotNil(t, second.CompiledIPWhitelist)
	require.NotNil(t, second.CompiledIPBlacklist)
	require.NotSame(t, first.CompiledIPWhitelist, second.CompiledIPWhitelist)
	require.NotSame(t, first.CompiledIPBlacklist, second.CompiledIPBlacklist)

	snapshot := svc.KeySnapshotFromAPIKey(ctx, first)
	compileCalls = 0
	uncompiled, used, err := svc.keyApplyAuthCacheEntryUncompiled("sk-ip-once", &APIKeyAuthCacheEntry{Snapshot: snapshot})
	require.NoError(t, err)
	require.True(t, used)
	require.Zero(t, compileCalls)
	require.Nil(t, uncompiled.CompiledIPWhitelist)
	require.Nil(t, uncompiled.CompiledIPBlacklist)

	compiled, used, err := svc.KeyApplyAuthCacheEntry("sk-ip-once", &APIKeyAuthCacheEntry{Snapshot: snapshot})
	require.NoError(t, err)
	require.True(t, used)
	require.Equal(t, 2, compileCalls)
	require.NotNil(t, compiled.CompiledIPWhitelist)
	require.NotNil(t, compiled.CompiledIPBlacklist)

	badAllowRepo := &authRepoStub{
		getByKeyForAuth: func(_ context.Context, key string) (*APIKey, error) {
			return &APIKey{
				ID:          78,
				UserID:      5,
				Key:         key,
				Status:      StatusAPIKeyActive,
				IPWhitelist: []string{"not-an-ip"},
				User:        &identity.User{ID: 5, Status: identity.StatusActive, GroupRestrictionsLoaded: true},
			}, nil
		},
	}
	badSvc := NewAPIKeyService(badAllowRepo, nil, nil, nil, nil, nil, &Options{})
	badSvc.Start()
	t.Cleanup(badSvc.Stop)
	_, err = badSvc.Authenticate(ctx, "sk-bad-ip", AuthenticationInput{ClientIP: "198.51.100.10"})
	require.Error(t, err)
}

// BenchmarkGetByKeyL1HitWithIPRules measures L1 authentication cache hits for a
// credential carrying CIDR and single-address allowlist and blocklist patterns.
func BenchmarkGetByKeyL1HitWithIPRules(b *testing.B) {
	repo := &authRepoStub{
		getByKeyForAuth: func(_ context.Context, key string) (*APIKey, error) {
			return &APIKey{
				ID:          99,
				UserID:      5,
				Key:         key,
				Status:      StatusAPIKeyActive,
				IPWhitelist: []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "198.51.100.42"},
				IPBlacklist: []string{"10.9.8.7", "192.168.1.250", "2001:db8::/32", "203.0.113.0/24"},
				User:        &identity.User{ID: 5, Status: identity.StatusActive, GroupRestrictionsLoaded: true},
			}, nil
		},
	}
	svc := NewAPIKeyService(repo, nil, nil, nil, nil, nil, &Options{
		APIKeyAuth: APIKeyAuthCacheConfig{
			L1Size:       1000,
			L1TTLSeconds: 60,
		},
	})
	svc.Start()
	b.Cleanup(svc.Stop)

	ctx := context.Background()
	_, err := svc.GetByKey(ctx, "sk-bench-ip")
	if err != nil {
		b.Fatal(err)
	}
	svc.authCacheL1.Load().Wait()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got, getErr := svc.GetByKey(ctx, "sk-bench-ip")
		if getErr != nil || got == nil || got.CompiledIPWhitelist == nil {
			b.Fatalf("GetByKey() = %v, %v", got, getErr)
		}
	}
}

// TestAccessSnapshot_ClientIPAndScopedIdentityHash authenticates a credential
// with a resolved client IP and a derived instance hash key. It checks that
// ClientIP is trimmed and ScopedIdentityHash stays stable per provider while
// isolating digests across providers, entity kinds, and deployment secrets.
func TestAccessSnapshot_ClientIPAndScopedIdentityHash(t *testing.T) {
	hashKeyA := DeriveHeaderIdentityHashKey("deployment-secret-alpha-32-bytes!!")
	hashKeyB := DeriveHeaderIdentityHashKey("deployment-secret-bravo-32-bytes!!")
	require.Len(t, hashKeyA, 32)
	require.NotEqual(t, hashKeyA, hashKeyB)

	repo := &authRepoStub{
		getByKeyForAuth: func(_ context.Context, key string) (*APIKey, error) {
			return &APIKey{
				ID:     88,
				UserID: 42,
				Key:    key,
				Status: StatusAPIKeyActive,
				User:   &identity.User{ID: 42, Status: identity.StatusActive},
			}, nil
		},
	}
	svc := NewAPIKeyService(repo, nil, nil, nil, nil, nil, &Options{
		HeaderIdentityHashKey: hashKeyA,
	})
	svc.Start()
	t.Cleanup(svc.Stop)

	access, err := svc.Authenticate(context.Background(), "sk-hash", AuthenticationInput{ClientIP: " 203.0.113.9 "})
	require.NoError(t, err)
	require.Equal(t, "203.0.113.9", access.ClientIP)

	digestProvider1 := access.ScopedIdentityHash(10, "user", 42)
	require.Len(t, digestProvider1, 32)
	require.Equal(t, digestProvider1, access.ScopedIdentityHash(10, "user", 42))
	require.NotEqual(t, digestProvider1, access.ScopedIdentityHash(11, "user", 42))
	require.NotEqual(t, digestProvider1, access.ScopedIdentityHash(10, "payer", 42))
	require.NotEqual(t, digestProvider1, access.ScopedIdentityHash(10, "user", 43))
	require.Empty(t, access.ScopedIdentityHash(0, "user", 42))
	require.Empty(t, access.ScopedIdentityHash(10, "user", 0))
	require.Empty(t, access.ScopedIdentityHash(10, "", 42))

	otherDeployment := NewTaskAccessSnapshot(42, 88, nil, hashKeyB)
	require.NotEqual(t, digestProvider1, otherDeployment.ScopedIdentityHash(10, "user", 42))
}
