package app

import (
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	egressprovider "github.com/TokenFlux/TokenRouter/internal/egress/provider"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
)

// gateway_deepseek_tools.go constructs the standalone DeepSeek Search, Fetch,
// OCR, TTS, and ASR executor from shared transport, TLS profiles, URL
// validation, response header filtering, provider health, and request activity.
// Configured URL allowlists and response size limits override built-in defaults
// when a server configuration is present.

// provideDeepSeekToolsExecutor binds standalone DeepSeek tool forwarding to the
// shared HTTP transport, TLS fingerprint profiles, URL allowlist policy,
// response header filter, upstream health service, and graceful-shutdown barrier.
// A nil configuration retains DefaultUpstreamResponseReadMaxBytes and an
// unconfigured URL allowlist policy.
func provideDeepSeekToolsExecutor(cfg *config.Config, transport httpclient.UpstreamTransport, profiles *egressprovider.TLSProfiles, headers *egress.CompiledHeaderFilter, health *provideradapter.UpstreamHealth, activity *gatewayRequestActivity) *gatewayhttp.DeepSeekToolsExecutor {
	executor := &gatewayhttp.DeepSeekToolsExecutor{
		Transport:    transport,
		Profiles:     profiles,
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
