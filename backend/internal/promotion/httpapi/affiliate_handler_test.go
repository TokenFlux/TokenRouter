package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
)

// affiliate_handler_test.go verifies affiliate record query time parsing across
// date-only DST boundaries, unzoned local datetimes, RFC3339 instants, and
// invalid date fallbacks.

// TestAffiliateRecordFilterInjectedCalendar parses the New York
// daylight-saving reversal date with an invalid requested timezone.
//
// It checks calendar midnight, inclusive end, the 25-hour span, unchanged
// page, and capped page size.
func TestAffiliateRecordFilterInjectedCalendar(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	// Select the daylight-saving reversal date and an invalid user zone so the
	// injected calendar determines the inclusive filter interval.
	c.Request = httptest.NewRequest(http.MethodGet, "/?start_at=2026-11-01&end_at=2026-11-01&timezone=invalid-zone", nil)
	filter := parseAffiliateRecordFilter(c, 2, 200, timezone.NewCalendar(loc))
	require.Equal(t, 2, filter.Page)
	require.Equal(t, 100, filter.PageSize)
	require.NotNil(t, filter.StartAt)
	require.NotNil(t, filter.EndAt)
	require.Equal(t, time.Date(2026, 11, 1, 0, 0, 0, 0, loc), *filter.StartAt)
	require.Equal(t, time.Date(2026, 11, 2, 0, 0, 0, 0, loc).Add(-time.Nanosecond), *filter.EndAt)
	require.Equal(t, 25*time.Hour-time.Nanosecond, filter.EndAt.Sub(*filter.StartAt))
}

// TestAffiliateRecordFilterParsesLocalDateTimeAndRFC3339 submits unzoned local
// datetimes with a user timezone, explicit RFC3339 timestamps, and invalid text
// to parseAffiliateRecordFilter. It verifies exact timestamp bounds without
// whole-day expansion and nil bounds for unparseable text.
func TestAffiliateRecordFilterParsesLocalDateTimeAndRFC3339(t *testing.T) {
	shanghaiLoc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)

	t.Run("unzoned local datetime uses requested user timezone", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(
			http.MethodGet,
			"/?start_at=2026-12-02T19:30:00&end_at=2026-12-03T19:30:00&timezone=Asia/Shanghai",
			nil,
		)
		filter := parseAffiliateRecordFilter(c, 1, 20, timezone.NewCalendar(time.UTC))
		require.NotNil(t, filter.StartAt)
		require.NotNil(t, filter.EndAt)
		require.Equal(t, time.Date(2026, 12, 2, 19, 30, 0, 0, shanghaiLoc), *filter.StartAt)
		require.Equal(t, time.Date(2026, 12, 3, 19, 30, 0, 0, shanghaiLoc), *filter.EndAt)
	})

	t.Run("RFC3339 timestamps keep explicit offsets regardless of user timezone", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(
			http.MethodGet,
			"/?start_at=2026-12-03T11:00:00Z&end_at=2026-12-03T11:15:00Z&timezone=Asia/Shanghai",
			nil,
		)
		filter := parseAffiliateRecordFilter(c, 1, 20, timezone.NewCalendar(time.UTC))
		require.NotNil(t, filter.StartAt)
		require.NotNil(t, filter.EndAt)
		require.True(t, filter.StartAt.Equal(time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)))
		require.True(t, filter.EndAt.Equal(time.Date(2026, 12, 3, 11, 15, 0, 0, time.UTC)))
	})

	t.Run("invalid timestamps leave bounds unset", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/?start_at=bad&end_at=worse", nil)
		filter := parseAffiliateRecordFilter(c, 1, 20, timezone.NewCalendar(time.UTC))
		require.Nil(t, filter.StartAt)
		require.Nil(t, filter.EndAt)
	})
}
