package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// frankfurter_test.go checks network response bounds and inverse-rate precision
// against a loopback fixture rather than a live market endpoint.

// TestFrankfurterRates ignores invalid and mismatched rows independently.
func TestFrankfurterRates(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "base=USD" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprint(w, `[{"base":"USD","quote":"JPY","rate":152.25,"date":"2026-01-05"},{"base":"USD","quote":"CNY","rate":7.25,"date":"2026-01-05"},{"base":"EUR","quote":"GBP","rate":0.9},{"base":"USD","quote":"HKD","rate":0},{"base":"USD","quote":"SGD","rate":-1},{"base":"USD","quote":"ZZZ","rate":1e999}]`)
	}))
	defer server.Close()
	quotes, err := FrankfurterOptions{}.fetch(t.Context(), server.URL, "USD")
	require.NoError(t, err)
	require.Len(t, quotes, 2)
	require.Equal(t, 0.00656814, quotes["JPY"].Rate)
	require.Equal(t, 0.13793103, quotes["CNY"].Rate)
	require.Equal(t, "2026-01-05", quotes["CNY"].Date)
}

// TestFrankfurterRejectsInvalidResponses prevents redirects and oversized documents.
func TestFrankfurterRejectsInvalidResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/", http.StatusFound)
		case "/large":
			_, _ = fmt.Fprint(w, strings.Repeat(" ", 256<<10)+"[]")
		case "/bad":
			_, _ = fmt.Fprint(w, "[{]")
		case "/error":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			_, _ = fmt.Fprint(w, "[]")
		}
	}))
	defer server.Close()
	for _, path := range []string{"/redirect", "/large", "/bad", "/error"} {
		_, err := FrankfurterOptions{}.fetch(t.Context(), server.URL+path, "CNY")
		require.Error(t, err, path)
	}
}

// TestFrankfurterOutboundPolicy checks strict DNS and explicit proxy fallback independently.
func TestFrankfurterOutboundPolicy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, `[]`) }))
	defer server.Close()
	_, err := FrankfurterOptions{ValidateResolvedIP: true}.fetch(t.Context(), server.URL, "CNY")
	require.Error(t, err)
	opts := FrankfurterOptions{ProxyURL: "unsupported://proxy.invalid"}
	_, err = opts.fetch(t.Context(), server.URL, "CNY")
	require.Error(t, err)
	opts.AllowDirectOnError = true
	_, err = opts.fetch(t.Context(), server.URL, "CNY")
	require.NoError(t, err)
}
