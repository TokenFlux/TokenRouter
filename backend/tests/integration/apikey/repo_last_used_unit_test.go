package apikey_test

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/apikey/postgres"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/pagination"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/usage/postgres/query"
)

// Key console reads attach the latest nonempty usage-log IP and preserve
// explicit last-used timestamps. SQLite checks those stored values and error
// paths, while a separate string assertion checks PostgreSQL lateral-query
// shape without executing or measuring that query.

// mustCreateAPIKeyRepoProvider inserts an active OpenAI API-key provider and
// returns its persisted ID. Save errors fail the test before a usage log can
// reference the fixture.
func mustCreateAPIKeyRepoProvider(t *testing.T, ctx context.Context, client *dbent.Client, name string) int64 {
	t.Helper()
	provider, err := client.Provider.Create().
		SetName(name).
		SetPlatform(capability.PlatformOpenAI).
		SetType(capability.ProviderTypeAPIKey).
		SetStatus(billing.StatusActive).
		SetCredentials(map[string]any{"api_key": "sk-test"}).
		Save(ctx)
	require.NoError(t, err)
	return provider.ID
}

// mustCreateAPIKeyRepoUsageLog persists a gpt-5 usage row with the supplied
// request ID and timestamp. A nil IP leaves that field unset, and save errors
// fail the test.
func mustCreateAPIKeyRepoUsageLog(t *testing.T, ctx context.Context, client *dbent.Client, userID, apiKeyID, providerID int64, requestID string, createdAt time.Time, ipAddress *string) {
	t.Helper()
	builder := client.UsageLog.Create().
		SetUserID(userID).
		SetAPIKeyID(apiKeyID).
		SetProviderID(providerID).
		SetRequestID(requestID).
		SetModel("gpt-5").
		SetCreatedAt(createdAt)
	if ipAddress != nil {
		builder.SetIPAddress(*ipAddress)
	}
	_, err := builder.Save(ctx)
	require.NoError(t, err)
}

// TestAPIKeyRepositoryListByUserIDAttachesLastUsedIP creates keys with usable,
// empty, and absent IP histories. Listing attaches the latest nonempty IP to
// the first key and nil to the other two.
func TestAPIKeyRepositoryListByUserIDAttachesLastUsedIP(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "list-last-used-ip@test.com")
	providerID := mustCreateAPIKeyRepoProvider(t, ctx, client, "acc-list-last-used-ip")

	withLogs := &apikey.APIKey{
		UserID: user.ID,
		Key:    "sk-list-last-used-ip-logs",
		Name:   "With Logs",
		Status: billing.StatusActive,
	}
	emptyOnly := &apikey.APIKey{
		UserID: user.ID,
		Key:    "sk-list-last-used-ip-empty",
		Name:   "Empty Only",
		Status: billing.StatusActive,
	}
	noLogs := &apikey.APIKey{
		UserID: user.ID,
		Key:    "sk-list-last-used-ip-none",
		Name:   "No Logs",
		Status: billing.StatusActive,
	}
	require.NoError(t, repo.Create(ctx, withLogs))
	require.NoError(t, repo.Create(ctx, emptyOnly))
	require.NoError(t, repo.Create(ctx, noLogs))

	olderIP := "198.51.100.10"
	newerEmptyIP := ""
	newestIP := "203.0.113.20"
	// Whole-second fixture times keep the SQLite timestamp comparisons
	// deterministic.
	base := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	mustCreateAPIKeyRepoUsageLog(t, ctx, client, user.ID, withLogs.ID, providerID, "req-last-ip-older", base, &olderIP)
	mustCreateAPIKeyRepoUsageLog(t, ctx, client, user.ID, withLogs.ID, providerID, "req-last-ip-empty", base.Add(time.Hour), &newerEmptyIP)
	mustCreateAPIKeyRepoUsageLog(t, ctx, client, user.ID, withLogs.ID, providerID, "req-last-ip-newest", base.Add(2*time.Hour), &newestIP)
	mustCreateAPIKeyRepoUsageLog(t, ctx, client, user.ID, emptyOnly.ID, providerID, "req-empty-ip", base.Add(3*time.Hour), &newerEmptyIP)

	keys, _, err := repo.ListByUserID(ctx, user.ID, pagination.PaginationParams{Page: 1, PageSize: 10}, apikey.APIKeyListFilters{})
	require.NoError(t, err)

	byID := make(map[int64]apikey.APIKey, len(keys))
	for _, key := range keys {
		byID[key.ID] = key
	}
	require.NotNil(t, byID[withLogs.ID].LastUsedIP)
	require.Equal(t, newestIP, *byID[withLogs.ID].LastUsedIP)
	require.Nil(t, byID[emptyOnly.ID].LastUsedIP)
	require.Nil(t, byID[noLogs.ID].LastUsedIP)
}

// TestLatestUsageLogIPsQueryPostgresUsesPerKeyLateralLookup builds SQL for two
// key IDs without executing it. Assertions require lateral per-key lookup,
// empty-IP filtering, descending tie ordering, and one argument.
func TestLatestUsageLogIPsQueryPostgresUsesPerKeyLateralLookup(t *testing.T) {
	query, args := query.KeyLatestUsageLogIPsQuery([]int64{11, 22}, dialect.Postgres)
	normalizedQuery := strings.Join(strings.Fields(query), " ")

	require.Contains(t, normalizedQuery, "FROM unnest($1::bigint[]) AS requested(api_key_id)")
	require.Contains(t, normalizedQuery, "CROSS JOIN LATERAL")
	require.Contains(t, normalizedQuery, "WHERE ul.api_key_id = requested.api_key_id")
	require.Contains(t, normalizedQuery, "AND ul.ip_address IS NOT NULL")
	require.Contains(t, normalizedQuery, "AND ul.ip_address <> ''")
	require.Contains(t, normalizedQuery, "ORDER BY ul.created_at DESC, ul.id DESC LIMIT 1")
	require.NotContains(t, normalizedQuery, "ROW_NUMBER")
	require.Len(t, args, 1)
}

// TestAPIKeyRepository_CreateWithLastUsedAt supplies an earlier timestamp when
// creating a SQLite key. The input object and subsequent repository read retain
// that timestamp within one second.
func TestAPIKeyRepository_CreateWithLastUsedAt(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "create-last-used@test.com")

	// Whole-second inputs and a one-second tolerance allow timestamp round-trip
	// comparison.
	lastUsed := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	key := &apikey.APIKey{
		UserID:     user.ID,
		Key:        "sk-create-last-used",
		Name:       "CreateWithLastUsed",
		Status:     billing.StatusActive,
		LastUsedAt: &lastUsed,
	}

	require.NoError(t, repo.Create(ctx, key))
	require.NotNil(t, key.LastUsedAt)
	require.WithinDuration(t, lastUsed, *key.LastUsedAt, time.Second)

	got, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.NotNil(t, got.LastUsedAt)
	require.WithinDuration(t, lastUsed, *got.LastUsedAt, time.Second)
}

// TestAPIKeyRepository_UpdateLastUsed starts with a key whose last-used time is
// nil. Updating to a supplied timestamp changes both LastUsedAt and UpdatedAt
// within one second.
func TestAPIKeyRepository_UpdateLastUsed(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "update-last-used@test.com")

	key := &apikey.APIKey{
		UserID: user.ID,
		Key:    "sk-update-last-used",
		Name:   "UpdateLastUsed",
		Status: billing.StatusActive,
	}
	require.NoError(t, repo.Create(ctx, key))

	before, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Nil(t, before.LastUsedAt)

	// Whole-second inputs and a one-second tolerance compare both stored activity
	// timestamps.
	target := time.Now().UTC().Add(2 * time.Minute).Truncate(time.Second)
	require.NoError(t, repo.UpdateLastUsed(ctx, key.ID, target))

	after, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.NotNil(t, after.LastUsedAt)
	require.WithinDuration(t, target, *after.LastUsedAt, time.Second)
	require.WithinDuration(t, target, after.UpdatedAt, time.Second)
}

// TestAPIKeyRepository_UpdateLastUsedDeletedKey soft deletes a key before
// attempting a timestamp update. The repository reports APIKeyNotFound for that
// existing but deleted storage row.
func TestAPIKeyRepository_UpdateLastUsedDeletedKey(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "deleted-last-used@test.com")

	key := &apikey.APIKey{
		UserID: user.ID,
		Key:    "sk-update-last-used-deleted",
		Name:   "UpdateLastUsedDeleted",
		Status: billing.StatusActive,
	}
	require.NoError(t, repo.Create(ctx, key))
	require.NoError(t, repo.Delete(ctx, key.ID))

	err := repo.UpdateLastUsed(ctx, key.ID, time.Now().UTC())
	require.ErrorIs(t, err, billing.ErrAPIKeyNotFound)
}

// TestAPIKeyRepository_UpdateLastUsedDBError closes the SQLite Ent client after
// creating a key. The subsequent last-used write reports an error from the
// unavailable database dependency.
func TestAPIKeyRepository_UpdateLastUsedDBError(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "db-error-last-used@test.com")

	key := &apikey.APIKey{
		UserID: user.ID,
		Key:    "sk-update-last-used-db-error",
		Name:   "UpdateLastUsedDBError",
		Status: billing.StatusActive,
	}
	require.NoError(t, repo.Create(ctx, key))

	// Close the shared driver before the timestamp operation to make its storage
	// dependency unavailable; the registered cleanup later tolerates another
	// closure.
	require.NoError(t, client.Close())
	err := repo.UpdateLastUsed(ctx, key.ID, time.Now().UTC())
	require.Error(t, err)
}

// TestAPIKeyRepository_CreateDuplicateKey creates two objects with the same
// credential for one user. The first insertion succeeds and the second maps the
// duplicate to APIKeyExists.
func TestAPIKeyRepository_CreateDuplicateKey(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "duplicate-key@test.com")

	first := &apikey.APIKey{
		UserID: user.ID,
		Key:    "sk-duplicate",
		Name:   "first",
		Status: billing.StatusActive,
	}
	second := &apikey.APIKey{
		UserID: user.ID,
		Key:    "sk-duplicate",
		Name:   "second",
		Status: billing.StatusActive,
	}

	require.NoError(t, repo.Create(ctx, first))
	err := repo.Create(ctx, second)
	require.ErrorIs(t, err, apikey.ErrAPIKeyExists)
}

// TestAPIKeyRepositoryListByUserIDUsageSortPaginatesAndBreaksTies creates
// zero-usage and equal-usage keys on SQLite with a deterministic totals stub.
// It checks descending/ascending tie-breaking, total count preservation, and
// empty out-of-range slices.
func TestAPIKeyRepositoryListByUserIDUsageSortPaginatesAndBreaksTies(t *testing.T) {
	_, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "usage-sort@test.com")

	totals := make(map[int64]float64)
	repo := postgres.NewKeyStoreWithSQL(client, nil, func(_ context.Context, ids []int64) (map[int64]float64, error) {
		out := make(map[int64]float64, len(ids))
		for _, id := range ids {
			out[id] = totals[id]
		}
		return out, nil
	})

	k1 := &apikey.APIKey{UserID: user.ID, Key: "sk-usage-1", Name: "k1", Status: billing.StatusActive}
	k2 := &apikey.APIKey{UserID: user.ID, Key: "sk-usage-2", Name: "k2", Status: billing.StatusActive}
	k3 := &apikey.APIKey{UserID: user.ID, Key: "sk-usage-3", Name: "k3", Status: billing.StatusActive}
	k4 := &apikey.APIKey{UserID: user.ID, Key: "sk-usage-4", Name: "k4", Status: billing.StatusActive}
	for _, k := range []*apikey.APIKey{k1, k2, k3, k4} {
		require.NoError(t, repo.Create(ctx, k))
	}
	// k1 and k2 tie at zero usage; k3 and k4 tie at 5.0 usage.
	totals[k3.ID] = 5.0
	totals[k4.ID] = 5.0

	descPage1, pageMeta, err := repo.ListByUserID(ctx, user.ID, pagination.PaginationParams{
		Page:      1,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "desc",
	}, apikey.APIKeyListFilters{})
	require.NoError(t, err)
	require.Equal(t, int64(4), pageMeta.Total)
	require.Equal(t, []int64{k4.ID, k3.ID}, []int64{descPage1[0].ID, descPage1[1].ID})

	descPage2, _, err := repo.ListByUserID(ctx, user.ID, pagination.PaginationParams{
		Page:      2,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "desc",
	}, apikey.APIKeyListFilters{})
	require.NoError(t, err)
	require.Equal(t, []int64{k2.ID, k1.ID}, []int64{descPage2[0].ID, descPage2[1].ID})

	ascPage1, _, err := repo.ListByUserID(ctx, user.ID, pagination.PaginationParams{
		Page:      1,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "asc",
	}, apikey.APIKeyListFilters{})
	require.NoError(t, err)
	require.Equal(t, []int64{k1.ID, k2.ID}, []int64{ascPage1[0].ID, ascPage1[1].ID})

	emptyPage, emptyMeta, err := repo.ListByUserID(ctx, user.ID, pagination.PaginationParams{
		Page:      3,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "desc",
	}, apikey.APIKeyListFilters{})
	require.NoError(t, err)
	require.Equal(t, int64(4), emptyMeta.Total)
	require.NotNil(t, emptyPage)
	require.Empty(t, emptyPage)

	overflowPage, overflowMeta, err := repo.ListByUserID(ctx, user.ID, pagination.PaginationParams{
		Page:      math.MaxInt/2 + 2,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "desc",
	}, apikey.APIKeyListFilters{})
	require.NoError(t, err)
	require.Equal(t, int64(4), overflowMeta.Total)
	require.NotNil(t, overflowPage)
	require.Empty(t, overflowPage)

	pageReaderCalled := false
	repo.SetUsagePageReader(func(context.Context, []int64, bool, int, int) ([]int64, error) {
		pageReaderCalled = true
		return []int64{k4.ID}, nil
	})
	sqlOverflowPage, sqlOverflowMeta, err := repo.ListByUserID(ctx, user.ID, pagination.PaginationParams{
		Page:      math.MaxInt/2 + 2,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "desc",
	}, apikey.APIKeyListFilters{})
	require.NoError(t, err)
	require.False(t, pageReaderCalled)
	require.Equal(t, int64(4), sqlOverflowMeta.Total)
	require.NotNil(t, sqlOverflowPage)
	require.Empty(t, sqlOverflowPage)
}
