package app

import (
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
)

// gateway_deepseek_tools.go constructs the standalone DeepSeek Search and Fetch
// executor from shared transport, URL validation, response header filtering,
// provider health, and request activity tracking.

// provideDeepSeekToolsExecutor binds standalone DeepSeek tool forwarding to the
// shared HTTP transport, URL allowlist policy, response header filter, upstream
// health service, and graceful-shutdown request activity barrier.
func provideDeepSeekToolsExecutor(cfg *config.Config, transport httpclient.UpstreamTransport, headers *egress.CompiledHeaderFilter, health *provideradapter.UpstreamHealth, activity *gatewayRequestActivity) *gatewayhttp.DeepSeekToolsExecutor {
	executor := &gatewayhttp.DeepSeekToolsExecutor{
		Transport:    transport,
		HeaderFilter: headers,
		Health:       health,
		ReadLimit:    config.DefaultUpstreamResponseReadMaxBytes,
		Enter:        activity.Enter,
	}
	if cfg != nil {
		policy := cfg.Security.URLAllowlist
		executor.URLPolicy = egress.OperatorURLPolicy{
			Enabled:           policy.Enabled,
			AllowInsecureHTTP: policy.AllowInsecureHTTP,
			AllowPrivateHosts: policy.AllowPrivateHosts,
			UpstreamHosts:     append([]string(nil), policy.UpstreamHosts...),
		}
		if cfg.Gateway.UpstreamResponseMaxBytes > 0 {
			executor.ReadLimit = cfg.Gateway.UpstreamResponseMaxBytes
		}
	}
	return executor
}
