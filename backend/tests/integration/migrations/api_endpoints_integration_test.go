//go:build integration

package migrations_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// api_endpoints_integration_test.go exercises one-time conversion, privacy of
// migration warnings, and rollback using the real historical PostgreSQL schema.

// TestAPIEndpointsMigration checks both legacy sources independently and together.
func TestAPIEndpointsMigration(t *testing.T) {
	ctx := t.Context()
	tx := historicalTx(t, "365_")
	body, err := migrations.FS.ReadFile("365_unify_api_endpoints.sql")
	require.NoError(t, err)
	const named = `[{"id":"a","name":"East","description":"Fast","endpoint":" /v1 ","localization":{"revision":9,"source_locale":"en","source":{"name":"East","description":"Fast"},"translations":{"zh-Hans":{"value":{"name":"东","description":"快"},"source_revision":4}},"source_revision":4}},{"id":"b","name":"Other","endpoint":"/v1"},{"name":"Third","endpoint":"https://api.example/proxy/v1beta"}]`
	for _, tc := range []struct {
		name   string   // fixture label
		base   string   // old standalone address
		list   string   // old list JSON
		urls   []string // addresses in final order
		issues int      // counted sanitized warnings
	}{
		{"empty", "", "", []string{}, 0},
		{"base only", "  http://127.0.0.1/v1 ", "", []string{"http://127.0.0.1/v1"}, 0},
		{"duplicates", "/v1", named, []string{"/v1", "/v1", "https://api.example/proxy/v1beta"}, 0},
		{"distinct", "https://[::1]:9443/v1", named, []string{"https://[::1]:9443/v1", "/v1", "/v1", "https://api.example/proxy/v1beta"}, 0},
		{"broken with base", "/proxy/v1", `[{"name":"sensitive"`, []string{"/proxy/v1"}, 1},
		{"broken alone", "", `{"sensitive":1}`, []string{}, 1},
		{"both invalid", "abc", `["sensitive"`, []string{}, 2},
		{"mixed", "https://user:sensitive@host/v1", `[{"name":"ok","endpoint":"/a"},{"name":"bad","endpoint":"//sensitive"},{"name":"bad","endpoint":"https://a/?token=sensitive"},{"name":"bad","endpoint":"/a#fragment"},{"name":"bad","endpoint":"https://a:99999"},{"name":"bad","endpoint":"/\\evil"},{"name":"bad","endpoint":"/bad%x"}]`, []string{"/a"}, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES ('api_base_url',$1),('custom_endpoints',$2) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, tc.base, tc.list)
			require.NoError(t, err)
			_, err = tx.ExecContext(ctx, "SAVEPOINT before_merge")
			require.NoError(t, err)
			var first string
			for range 2 {
				_, err = tx.ExecContext(ctx, string(body))
				require.NoError(t, err)
				var got string
				require.NoError(t, tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='api_endpoints'`).Scan(&got))
				if first != "" {
					require.Equal(t, first, got)
				}
				first = got
				var rows []struct {
					ID           string          `json:"id"`           // persisted stable identity
					URL          string          `json:"endpoint"`     // trimmed URL
					Localization json.RawMessage `json:"localization"` // untouched translation metadata
				}
				require.NoError(t, json.Unmarshal([]byte(got), &rows))
				require.NotNil(t, rows)
				urls := make([]string, 0, len(rows))
				for _, row := range rows {
					require.NotEmpty(t, row.ID)
					urls = append(urls, row.URL)
				}
				require.Equal(t, tc.urls, urls)
				if tc.list == named {
					original := rows[len(rows)-3:]
					require.Equal(t, "a", original[0].ID)
					require.Equal(t, "b", original[1].ID)
					var old []map[string]json.RawMessage
					require.NoError(t, json.Unmarshal([]byte(named), &old))
					require.JSONEq(t, string(old[0]["localization"]), string(original[0].Localization))
					var expected string
					require.NoError(t, tx.QueryRowContext(ctx, `SELECT left(encode(sha256(convert_to('endpoint:2:https://api.example/proxy/v1beta','UTF8')),'hex'),16)`).Scan(&expected))
					require.Equal(t, expected, original[2].ID)
				}
				var oldCount, issues int
				var logs string
				require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM settings WHERE key IN ('custom_endpoints','api_base_url')`).Scan(&oldCount))
				require.Zero(t, oldCount)
				require.NoError(t, tx.QueryRowContext(ctx, `SELECT coalesce(sum(jsonb_array_length(extra->'issues')),0),coalesce(string_agg(message||extra::text,''),'') FROM ops_system_logs WHERE component='migration.api_endpoints' AND level='warn'`).Scan(&issues, &logs))
				require.Equal(t, tc.issues, issues)
				require.NotContains(t, logs, "sensitive")
				require.NotContains(t, logs, "https://")
			}
			_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT before_merge")
			require.NoError(t, err)
			var old, standalone string
			require.NoError(t, tx.QueryRowContext(ctx, `SELECT (SELECT value FROM settings WHERE key='custom_endpoints'),(SELECT value FROM settings WHERE key='api_base_url')`).Scan(&old, &standalone))
			require.Equal(t, tc.list, old)
			require.Equal(t, tc.base, standalone)
		})
	}
}
