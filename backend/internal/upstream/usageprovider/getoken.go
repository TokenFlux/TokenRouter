package usageprovider

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/upstream/internal/usageclient"
	"github.com/TokenFlux/TokenRouter/internal/upstream/usagecontract"
	"github.com/TokenFlux/TokenRouter/internal/upstream/usageview"
)

// getoken.go reads the GeToken wallet with a dedicated read-only balance key.

// GeTokenUsageAdapter queries the account balance independently of model forwarding.
// @project-doc docs/interfaces/upstream_usage.md#getoken_balance
type GeTokenUsageAdapter struct{}

// Name identifies GeToken in the provider usage registry.
func (*GeTokenUsageAdapter) Name() string { return usageview.UpstreamUsageAdapterGeToken }

// Query requires a separate balance key even when a forwarding key is available.
func (*GeTokenUsageAdapter) Query(ctx context.Context, input *usagecontract.Request) (*usageview.UpstreamUsageInfo, error) {
	key := strings.TrimSpace(input.WalletToken)
	if key == "" || key == strings.TrimSpace(input.APIKey) || strings.ContainsAny(key, "\r\n") {
		return nil, usageview.ErrUpstreamUsageConfigInvalid
	}
	endpoint, err := usageclient.UpstreamUsageRootEndpoint(input.BaseURL, "/api/user/balance")
	if err != nil {
		return nil, usageview.ErrUpstreamUsageConfigInvalid.WithCause(err)
	}
	body, status, err := usageclient.New(input).GetURLWithBearer(ctx, endpoint, key, "")
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, usageview.ErrUpstreamUsageWalletAuthFailed
	}
	if httpErr := usageclient.UpstreamUsageHTTPError(status, true); httpErr != nil {
		return nil, httpErr
	}
	return ParseGeTokenUsage(body)
}

// ParseGeTokenUsage accepts decimal strings and JSON numbers. Missing amounts
// must fail validation before a reminder could interpret them as zero.
func ParseGeTokenUsage(body []byte) (*usageview.UpstreamUsageInfo, error) {
	var response struct {
		Code string `json:"code"`
		Data struct {
			Balance  json.Number `json:"balance"`
			Currency string      `json:"currency"`
		} `json:"data"`
	}
	if wirejson.ValidateUsageEnvelope(body) != nil || json.Unmarshal(body, &response) != nil ||
		response.Code != "" || response.Data.Currency != "USD" {
		return nil, usageview.ErrUpstreamUsageInvalidResponse
	}
	balance, err := response.Data.Balance.Float64()
	if err != nil || !usageview.ValidFiniteNumber(balance) {
		return nil, usageview.ErrUpstreamUsageInvalidResponse
	}
	return &usageview.UpstreamUsageInfo{
		Provider: usageview.UpstreamUsageAdapterGeToken,
		Mode:     "balance",
		Unit:     "USD",
		Balance:  &usageview.UpstreamUsageAmount{Remaining: &balance},
	}, nil
}
