//go:build integration

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// remove_key_usage_footer_links_integration_test.go checks saved footer cleanup across upgrades.

// TestRemoveKeyUsageFooterLinks preserves unrelated links and their order on replay.
func TestRemoveKeyUsageFooterLinks(t *testing.T) {
	ctx := t.Context()
	tx := historicalTx(t, "359_")
	body, err := migrations.FS.ReadFile("359_remove_key_usage_footer_links.sql")
	require.NoError(t, err)

	const before = `[
		{"id":"products","links":[
			{"url":"/models"},
			{"url":"/key-usage","localization":{"source":{"url":"/key-usage"}}},
			{"url":"https://example.org/key-usage"}]},
		{"id":"removed","links":[{"url":"/key-usage/?ref=home"}]},
		{"id":"more","links":[{"url":"/key-usage-help","localization":{"translations":{
			"en":{"value":{"url":"/key-usage#help"}},
			"ja":{"value":{"url":"/help"}}}}}]}]`
	const after = `[
		{"id":"products","links":[{"url":"/models"},{"url":"https://example.org/key-usage"}]},
		{"id":"more","links":[{"url":"/key-usage-help","localization":{"translations":{
			"ja":{"value":{"url":"/help"}}}}}]}]`

	for _, tc := range []struct{ input, want string }{
		{"", ""},
		{"[]", "[]"},
		{`[{"links":[{"url":"/key-usage"}]}]`, "[]"},
		{before, after},
	} {
		_, err = tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('footer_links', $1)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, tc.input)
		require.NoError(t, err)
		for range 2 {
			_, err = tx.ExecContext(ctx, string(body))
			require.NoError(t, err)
			var got string
			require.NoError(t, tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = 'footer_links'").Scan(&got))
			if tc.want == "" {
				require.Empty(t, got)
			} else {
				require.JSONEq(t, tc.want, got)
			}
		}
	}
}
