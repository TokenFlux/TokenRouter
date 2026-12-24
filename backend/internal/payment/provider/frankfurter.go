package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/shopspring/decimal"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/payment"
)

// frankfurter.go converts daily base-to-foreign reference prices into the
// foreign-to-base convention used by the payment pivot table.

// FrankfurterOptions follows the auxiliary download proxy and deployment DNS policy.
type FrankfurterOptions struct {
	ProxyURL           string // deployment-owned auxiliary proxy
	AllowDirectOnError bool   // direct fallback only on proxy initialization failure
	ValidateResolvedIP bool   // reject nonpublic DNS answers under strict egress policy
}

// Fetch uses a fixed HTTPS destination and a single request for all currencies.
func (o FrankfurterOptions) Fetch(ctx context.Context, base string) (map[string]payment.ExchangeQuote, error) {
	return o.fetch(ctx, "https://api.frankfurter.dev/v2/rates", base)
}

// fetch changes redirect policy only on the local client copy. Never retry a
// failed network request over a different route.
func (o FrankfurterOptions) fetch(ctx context.Context, endpoint, base string) (map[string]payment.ExchangeQuote, error) {
	options := httpclient.Options{Timeout: 10 * time.Second, ProxyURL: o.ProxyURL, ValidateResolvedIP: o.ValidateResolvedIP}
	shared, err := httpclient.GetClient(options)
	if err != nil && o.ProxyURL != "" && o.AllowDirectOnError {
		options.ProxyURL = ""
		shared, err = httpclient.GetClient(options)
	}
	if err != nil {
		return nil, err
	}
	client := *shared
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?base="+url.QueryEscape(base), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("frankfurter status %d", resp.StatusCode)
	}
	const maxBytes = 256 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBytes {
		return nil, fmt.Errorf("frankfurter response exceeds %d bytes", maxBytes)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, err
	}
	quotes := make(map[string]payment.ExchangeQuote, len(rows))
	for _, raw := range rows {
		var row struct {
			Base  string          `json:"base"`
			Quote string          `json:"quote"`
			Date  string          `json:"date"`
			Rate  json.RawMessage `json:"rate"`
		}
		if json.Unmarshal(raw, &row) != nil || row.Base != base || row.Quote == base {
			continue
		}
		// Bound numerical exponents before decimal division; one bad quote must
		// not block publication of the provider's other currencies.
		if len(row.Rate) > 64 {
			continue
		}
		text := string(row.Rate)
		value, err := strconv.ParseFloat(text, 64)
		if err != nil || value <= 0 {
			continue
		}
		rate, err := decimal.NewFromString(text)
		if err != nil {
			continue
		}
		reciprocal := decimal.NewFromInt(1).DivRound(rate, 8).InexactFloat64()
		quotes[row.Quote] = payment.ExchangeQuote{Rate: reciprocal, Date: row.Date}
	}
	return quotes, nil
}
