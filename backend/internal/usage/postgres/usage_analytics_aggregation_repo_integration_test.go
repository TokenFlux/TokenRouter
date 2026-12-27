//go:build integration

package postgres

import (
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// TestRepairUsageAnalyticsDay combines a surviving hour with no remaining
// source and an unaggregated hour with raw records, then repeats repair.
func (s *UsageLogRepoSuite) TestRepairUsageAnalyticsDay() {
	actor := mustCreateUser(s.T(), s.client, &identity.User{Email: "repair-day@test.local"})
	key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: actor.ID, Key: "repair-day"})
	up := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "repair-day"})
	first := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	next := first.Add(time.Hour)
	s.createUsageLog(actor, key, up, 10, 2, 1, first)
	s.createUsageLog(actor, key, up, 4, 3, 1, next)
	agg := NewAggregationStoreWithSQL(s.tx)
	s.Require().NoError(agg.AggregateUsageAnalyticsHourlyRange(s.ctx, first, next))
	_, err := s.tx.ExecContext(s.ctx, "DELETE FROM usage_logs WHERE created_at=$1", first)
	s.Require().NoError(err)
	for _, tc := range []struct {
		raw    bool
		tokens int64
	}{{false, 12}, {true, 19}, {true, 19}} {
		s.Require().NoError(agg.RepairUsageAnalyticsDay(s.ctx, first, tc.raw))
		var tokens int64
		s.Require().NoError(infrapostgres.ScanSingleRow(s.ctx, s.tx, "SELECT SUM(input_tokens+output_tokens) FROM usage_analytics_daily WHERE bucket_date=$1", []any{first.Format(time.DateOnly)}, &tokens))
		s.Require().Equal(tc.tokens, tokens)
	}
}
