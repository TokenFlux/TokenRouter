package postgres

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/ent/apikey"
	"github.com/TokenFlux/TokenRouter/ent/group"
	_ "github.com/TokenFlux/TokenRouter/ent/runtime"
	"github.com/TokenFlux/TokenRouter/ent/user"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// TestGetByKeyForAuthLoadsUnavailableFallbackGroupID verifies that the SQL
// query emitted by GetByKeyForAuth for an ordinary API key selects
// unavailable_fallback_group_id and hydrates it on the returned group view.
func TestGetByKeyForAuthLoadsUnavailableFallbackGroupID(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	now := time.Now().UTC().Truncate(time.Second)
	keyCols := []string{
		apikey.FieldID,
		apikey.FieldUserID,
		apikey.FieldTeamID,
		apikey.FieldTeamOwnerDisabled,
		apikey.FieldCreatedAt,
		apikey.FieldGroupID,
		apikey.FieldIsComposite,
		apikey.FieldName,
		apikey.FieldStatus,
		apikey.FieldFastModePolicy,
		apikey.FieldForceClaude1hCache,
		apikey.FieldBillingMode,
		apikey.FieldPreferredSubscriptionID,
		apikey.FieldModelMapping,
		apikey.FieldIPWhitelist,
		apikey.FieldIPBlacklist,
		apikey.FieldQuota,
		apikey.FieldQuotaUsed,
		apikey.FieldExpiresAt,
		apikey.FieldConcurrencyLimit,
		apikey.FieldRpmLimit,
		apikey.FieldRateLimit5h,
		apikey.FieldRateLimit1d,
		apikey.FieldRateLimit7d,
		apikey.FieldFallbackWhenGroupUnavailable,
	}
	mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE`).
		WithArgs("sk-ordinary").
		WillReturnRows(sqlmock.NewRows(keyCols).AddRow(
			int64(1), int64(2), nil, false, now, int64(10), false, "k", "active",
			"", false, "wallet", nil, nil, nil, nil, 0.0, 0.0, nil, 0, 0, 0.0, 0.0, 0.0, true,
		))

	userCols := []string{
		user.FieldID,
		user.FieldEmail,
		user.FieldUsername,
		user.FieldStatus,
		user.FieldRole,
		user.FieldBalance,
		user.FieldConcurrency,
		user.FieldBalanceNotifyEnabled,
		user.FieldBalanceNotifyThresholdType,
		user.FieldBalanceNotifyThreshold,
		user.FieldBalanceNotifyExtraEmails,
		user.FieldTotalRecharged,
		user.FieldSignupSource,
		user.FieldLastLoginAt,
		user.FieldLastActiveAt,
		user.FieldRpmLimit,
	}
	mock.ExpectQuery(`SELECT .* FROM "users" WHERE`).
		WithArgs(int64(2)).
		WillReturnRows(sqlmock.NewRows(userCols).AddRow(
			int64(2), "u@example.com", "u", "active", "user", 1.0, 1,
			false, "", 0.0, "", 0.0, "", nil, nil, 0,
		))
	mock.ExpectQuery(`SELECT .* FROM "groups" JOIN "user_allowed_groups"`).
		WithArgs(int64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "id"}))
	mock.ExpectQuery(`SELECT .* FROM "user_disabled_public_groups" WHERE`).
		WithArgs(int64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "group_id"}))

	groupVals := make([]driver.Value, len(keyAuthGroupSelectFields))
	for i, col := range keyAuthGroupSelectFields {
		switch col {
		case group.FieldID:
			groupVals[i] = int64(10)
		case group.FieldName:
			groupVals[i] = "primary"
		case group.FieldSchedulerType:
			groupVals[i] = "basic"
		case group.FieldStatus:
			groupVals[i] = routing.StatusDisabled
		case group.FieldRateMultiplier:
			groupVals[i] = 1.0
		case group.FieldUnavailableFallbackGroupID:
			groupVals[i] = int64(20)
		case group.FieldOpenaiPersistentEnabled:
			groupVals[i] = true
		case group.FieldIsExclusive,
			group.FieldAllowImageGeneration,
			group.FieldClaudeCodeOnly,
			group.FieldModelRoutingEnabled,
			group.FieldMcpXMLInject,
			group.FieldForceOpenaiFast,
			group.FieldSessionIsolationEnabled:
			groupVals[i] = false
		case group.FieldRpmLimit:
			groupVals[i] = 0
		case group.FieldResponsesImagePolicy,
			group.FieldDefaultImageModel,
			group.FieldOpenaiFastPolicy,
			group.FieldOpenaiFastDisallowedAction,
			group.FieldAnthropicFastPolicy,
			group.FieldAnthropicContext1mPolicy,
			group.FieldAnthropicCacheBreakpointPolicy,
			group.FieldAnthropicCacheBreakpointMode,
			group.FieldAnthropicCacheTTLPolicy,
			group.FieldDefaultMappedModel,
			group.FieldMaxReasoningEffort,
			group.FieldMaxReasoningEffortOverLimit:
			groupVals[i] = ""
		default:
			groupVals[i] = nil
		}
	}
	mock.ExpectQuery(`SELECT .*"unavailable_fallback_group_id".* FROM "groups" WHERE`).
		WithArgs(int64(10)).
		WillReturnRows(sqlmock.NewRows(keyAuthGroupSelectFields).AddRow(groupVals...))
	mock.ExpectQuery(`SELECT .* FROM "api_key_composite_groups" WHERE`).
		WithArgs(int64(1)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "api_key_id", "group_id", "prefix", "normalized_prefix", "sort_order"}))

	store := NewKeyStore(client, db, nil)
	got, err := store.GetByKeyForAuth(context.Background(), "sk-ordinary")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.NotNil(t, got.Group)
	require.True(t, got.FallbackWhenGroupUnavailable)
	require.NotNil(t, got.Group.UnavailableFallbackGroupID)
	require.Equal(t, int64(20), *got.Group.UnavailableFallbackGroupID)
	require.True(t, got.Group.AllowsOpenAIPersistent())
}
