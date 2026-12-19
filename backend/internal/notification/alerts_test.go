package notification

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// alerts_test.go checks provider quota alert bodies with captured business
// values, including unlimited display, percentage thresholds, and CSS gradient
// formatting.

// TestBuildQuotaAlertEmailBody_AllFieldsPresent renders provider identity and all supplied quota display values.
// It verifies branding, IDs, labels, amounts, and remainder appear, and no
// formatting argument-count/type markers remain in the resulting body.
func TestBuildQuotaAlertEmailBody_AllFieldsPresent(t *testing.T) {
	s := &AlertDelivery{}
	body := s.BuildQuotaAlertEmailBody(
		42,            // providerID
		"acc-foo",     // providerName
		"anthropic",   // platform
		"日限额 / Daily", // dimLabel
		750.50,        // used
		1000.0,        // limit
		249.50,        // remaining
		"$249.50",     // thresholdDisplay
		"MySite",      // siteName
	)

	require.Contains(t, body, "MySite")
	require.Contains(t, body, "#42")
	require.Contains(t, body, "acc-foo")
	require.Contains(t, body, "anthropic")
	require.Contains(t, body, "Daily")
	require.Contains(t, body, "$750.50")
	require.Contains(t, body, "$1000.00")
	require.Contains(t, body, "$249.50")

	// An argument-count mismatch leaves formatting error markers in the output.
	require.NotContains(t, body, "%!")
	require.NotContains(t, body, "MISSING")
	require.NotContains(t, body, "EXTRA")
}

// TestBuildQuotaAlertEmailBody_UnlimitedDisplay supplies a zero quota limit to the raw alert body helper.
// It verifies both language spellings of the unlimited label are present,
// protecting the display representation selected for a nonpositive configured limit.
func TestBuildQuotaAlertEmailBody_UnlimitedDisplay(t *testing.T) {
	s := &AlertDelivery{}
	body := s.BuildQuotaAlertEmailBody(
		1, "n", "p", "dim",
		100.0, 0.0, // limit=0 means unlimited quota
		0.0, "30%", "Site",
	)
	require.Contains(t, body, "无限制")
	require.Contains(t, body, "Unlimited")
}

// TestBuildQuotaAlertEmailBody_PercentageThresholdDisplay passes preformatted percentage threshold text to the raw body formatter.
// It verifies that text appears unchanged in the body and does not create
// a formatting error marker through its percent character.
func TestBuildQuotaAlertEmailBody_PercentageThresholdDisplay(t *testing.T) {
	s := &AlertDelivery{}
	body := s.BuildQuotaAlertEmailBody(
		1, "n", "p", "dim",
		700.0, 1000.0, 300.0,
		"30%", // percentage threshold
		"Site",
	)
	require.Contains(t, body, "30%")
	require.NotContains(t, body, "%!")
}

// TestBuildQuotaAlertEmailBody_RemainingClampedAtZero passes a zero remainder with usage greater than the supplied limit.
// It verifies the body displays zero; the caller supplies that clamped value,
// so this assertion checks formatting rather than performing the clamp itself.
func TestBuildQuotaAlertEmailBody_RemainingClampedAtZero(t *testing.T) {
	// The caller clamps remaining quota to zero; this test checks how zero is displayed.
	s := &AlertDelivery{}
	body := s.BuildQuotaAlertEmailBody(
		1, "n", "p", "dim",
		1500.0, 1000.0, 0.0, // usage exceeds the limit
		"$100.00", "Site",
	)
	require.Contains(t, body, "$0.00")
}

// TestBuildQuotaAlertEmailBody_NoCSSFormatError renders the quota body containing escaped CSS gradient percentages.
// It verifies the formatted HTML retains zero and one-hundred percent spellings,
// protecting the template's doubled-percent formatting of those gradient endpoints.
func TestBuildQuotaAlertEmailBody_NoCSSFormatError(t *testing.T) {
	s := &AlertDelivery{}
	body := s.BuildQuotaAlertEmailBody(1, "n", "p", "d", 0, 0, 0, "$0.00", "Site")
	require.True(t,
		strings.Contains(body, "0%") && strings.Contains(body, "100%"),
		"CSS gradient percentages not rendered; got: %s", body)
}
