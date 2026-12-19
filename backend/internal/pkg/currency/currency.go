package currency

import (
	"fmt"
	"strings"
)

// currency.go defines the shared currency-code normalization, decimal-precision
// table, and storage amount ceiling reused by billing and payment packages.
// Callers supply arbitrary currency text; Normalize validates the syntactic
// three-letter uppercase ASCII form without restricting to an ISO membership
// list. MaxFractionDigits returns zero for zero-decimal currencies, three for
// three-decimal currencies, emptyDefault for empty input, and two for all other
// explicit codes.

// AmountCeiling is the exclusive upper bound shared by plan prices, wallet
// credits, and payment amounts, keeping values exact at three-decimal scale in
// float64 and safely inside NUMERIC(20,8) and DECIMAL(22,4) columns.
const AmountCeiling = 1e12

// Normalize trims and uppercases raw. Empty input returns an empty string with
// no error so callers can decide whether to leave the currency unspecified or
// apply a domain default. Non-empty input must be exactly three ASCII letters.
func Normalize(raw string) (string, error) {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "" {
		return "", nil
	}
	if len(code) != 3 {
		return "", fmt.Errorf("currency must be a 3-letter ISO currency code")
	}
	for _, r := range code {
		if r < 'A' || r > 'Z' {
			return "", fmt.Errorf("currency must be a 3-letter ISO currency code")
		}
	}
	return code, nil
}

// MaxFractionDigits returns the accepted fractional decimal digits for raw.
// Empty input returns emptyDefault; invalid or unlisted codes return two.
func MaxFractionDigits(raw string, emptyDefault int) int {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "" {
		return emptyDefault
	}
	switch code {
	case "BIF", "CLP", "DJF", "GNF", "ISK", "JPY", "KMF", "KRW", "MGA", "PYG", "RWF", "UGX", "VND", "VUV", "XAF", "XOF", "XPF":
		return 0
	case "BHD", "IQD", "JOD", "KWD", "LYD", "OMR", "TND":
		return 3
	default:
		return 2
	}
}
