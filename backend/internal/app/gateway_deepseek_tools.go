package app

import (
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
)

// gateway_deepseek_tools.go constructs DeepSeek tool forwarding with transport
// and destination policy.
// Tool requests reuse the common provider transport, so a relay that already
// serves chat completions serves its tools through the same connection policy.
// Destination policy and read limits come from startup configuration, with the
// allowed-host slice copied into the forwarder.

// provideDeepSeekToolForwarder binds tool forwarding to transport and
// destination policy. A nil cfg keeps the default response-read limit and an
// unset URL policy, while positive configured bytes and copied hosts apply when
// supplied.
func provideDeepSeekToolForwarder(cfg *config.Config, transport httpclient.UpstreamTransport, headers *egress.CompiledHeaderFilter) *gatewayhttp.DeepSeekToolForwarder {
	forwarder := &gatewayhttp.DeepSeekToolForwarder{
		Transport:    transport,
		HeaderFilter: headers,
		ReadLimit:    config.DefaultUpstreamResponseReadMaxBytes,
	}
	if cfg != nil {
		policy := cfg.Security.URLAllowlist
		forwarder.URLPolicy = egress.OperatorURLPolicy{
			Enabled:           policy.Enabled,
			AllowInsecureHTTP: policy.AllowInsecureHTTP,
			AllowPrivateHosts: policy.AllowPrivateHosts,
			UpstreamHosts:     append([]string(nil), policy.UpstreamHosts...),
		}
		if cfg.Gateway.UpstreamResponseMaxBytes > 0 {
			forwarder.ReadLimit = cfg.Gateway.UpstreamResponseMaxBytes
		}
	}
	return forwarder
}
