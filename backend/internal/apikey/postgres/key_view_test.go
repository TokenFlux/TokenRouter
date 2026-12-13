package postgres

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/ent/group"
)

// TestKeyAuthGroupSelectFieldsCoversGroupSchema checks that every Ent group
// column is either projected by GetByKeyForAuth or explicitly classified as
// non-auth metadata, preventing DEFAULT TRUE policy columns from silently
// inverting when omitted from keyAuthGroupSelectFields.
func TestKeyAuthGroupSelectFieldsCoversGroupSchema(t *testing.T) {
	unselectedAuthGroupColumns := []string{
		group.FieldCreatedAt,
		group.FieldUpdatedAt,
		group.FieldDeletedAt,
		group.FieldLocalization,
		group.FieldDescription,
		group.FieldDuplicateOperationID,
		group.FieldDisplayBrand,
		group.FieldUnavailableFallbackGroupID,
		group.FieldSortOrder,
		group.FieldAllowMessagesDispatch,
		group.FieldRequireOauthOnly,
		group.FieldRequirePrivacySet,
		group.FieldAvailabilityProbeConfig,
	}

	require.Contains(t, keyAuthGroupSelectFields, group.FieldOpenaiPersistentEnabled)
	for _, col := range keyAuthGroupSelectFields {
		require.False(t, slices.Contains(unselectedAuthGroupColumns, col), "duplicate classification for %s", col)
	}
	combined := slices.Concat(keyAuthGroupSelectFields, unselectedAuthGroupColumns)
	require.ElementsMatch(t, group.Columns, combined)

	require.True(t, groupEntityToKeyView(&dbent.Group{OpenaiPersistentEnabled: true}).AllowsOpenAIPersistent())
	require.False(t, groupEntityToKeyView(&dbent.Group{OpenaiPersistentEnabled: false}).AllowsOpenAIPersistent())
}
