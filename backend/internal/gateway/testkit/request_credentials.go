package testkit

import (
	"context"
	"log/slog"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaycredentials "github.com/TokenFlux/TokenRouter/internal/gateway/provider/credentials"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	xai "github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// request_credentials.go builds Grok provider and credential-reader fixtures
// for gateway tests. The setup can bind provider reads, Grok token
// acquisition, and runtime quarantine state; supplied credential source objects
// receive those callbacks directly before the fixture is used.

// HealthyGrokOAuthProvider returns an active one-slot Grok OAuth fixture with
// the supplied token. Its expiry is two refresh-skew intervals from now and
// its base URL uses the Grok CLI default.
func HealthyGrokOAuthProvider(id int64, token string) *gatewayadapter.ExecutionProvider {
	return &gatewayadapter.ExecutionProvider{
		Record: provider.Record{
			LoadLocation: time.LoadLocation, ID: id,
			Name:        "grok",
			Platform:    capability.PlatformGrok,
			Type:        capability.ProviderTypeOAuth,
			Status:      billing.StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{
				"access_token":  token,
				"refresh_token": "refresh-token",
				"expires_at":    time.Now().Add(2 * provider.GrokTokenRefreshSkew).UTC().Format(time.RFC3339),
				"base_url":      xai.DefaultCLIBaseURL,
			},
		},
	}
}

// RequestCredentials builds credential and Grok recovery adapters from the
// fixture services. Nil blocks and sources receive fresh defaults; supplied
// sources are updated in place, so callers finish setup before sharing them.
// Store reads and token invalidation are installed only when their
// dependencies exist.
func RequestCredentials(store gatewayadapter.ExecutionProviderStore, source *provider.OpenAIExecutionCredentials, tokens *provider.GrokTokenSource, blocks *provider.RuntimeBlockState) *gatewaycredentials.Resolver {
	if blocks == nil {
		blocks = provider.NewRuntimeBlockState(time.Now)
	}
	if source == nil {
		source = &provider.OpenAIExecutionCredentials{}
	}
	recovery := &provider.GrokCredentialRecovery{Runtime: blocks, Warn: slog.Warn}
	if store != nil {
		recovery.Read = func(ctx context.Context, id int64) (*provider.Record, error) {
			value, err := store.GetByID(ctx, id)
			return gatewayadapter.ExecutionRecord(value), err
		}
		recovery.State, _ = store.(provider.GrokCredentialStateWriter)
	}
	if tokens != nil {
		source.Grok = tokens.GetAccessToken
		recovery.Invalidate = tokens.InvalidateToken
	}
	return &gatewaycredentials.Resolver{Source: source, HasGrokTokenSource: tokens != nil, Recovery: recovery, Runtime: blocks}
}
