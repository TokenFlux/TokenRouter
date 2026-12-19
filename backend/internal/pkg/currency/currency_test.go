package currency

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// currency_test.go verifies shared currency normalization and decimal precision
// lookups across empty, zero-decimal, two-decimal, three-decimal, and invalid
// inputs.

func TestNormalize(t *testing.T) {
	code, err := Normalize("  usd ")
	require.NoError(t, err)
	require.Equal(t, "USD", code)

	empty, err := Normalize("   ")
	require.NoError(t, err)
	require.Empty(t, empty)

	for _, bad := range []string{"US", "USDD", "U1D", "¥¥¥"} {
		_, err := Normalize(bad)
		require.Error(t, err)
	}
}

func TestMaxFractionDigits(t *testing.T) {
	require.Equal(t, 3, MaxFractionDigits("", 3))
	require.Equal(t, 2, MaxFractionDigits("", 2))
	require.Equal(t, 0, MaxFractionDigits("jpy", 2))
	require.Equal(t, 0, MaxFractionDigits("ISK", 2))
	require.Equal(t, 0, MaxFractionDigits("UGX", 2))
	require.Equal(t, 3, MaxFractionDigits("kwd", 2))
	require.Equal(t, 2, MaxFractionDigits("USD", 3))
	require.Equal(t, 2, MaxFractionDigits("CNY", 3))
}
