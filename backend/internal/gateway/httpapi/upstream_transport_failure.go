package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
)

// upstream_transport_failure.go records sanitized transport failures and
// translates retryable failures into provider failover errors.
// Network failures can arrive before an upstream HTTP response supplies a
// status or body. Ops keeps sanitized diagnostic evidence for transport faults,
// while failover receives a fixed safe 502 error body; client cancellation
// returns its cause before Ops recording, provider activity, or scheduling
// penalties.

// transportFailureBody is shared client-safe transport evidence reused by
// failover errors. Consumers treat its bytes as immutable while presenting failures.
var transportFailureBody = []byte(`{"error":{"type":"upstream_error","message":"Upstream request failed"}}`)

// UpstreamTransportFailure associates transport diagnostics with provider
// scheduling health updates.
type UpstreamTransportFailure struct {
	// Health records attempt activity and persistent scheduling blocks when
	// supplied. Its nil-safe methods leave failover classification available when
	// health tracking is absent.
	Health *provideradapter.TransportHealth
}

// Handle records sanitized transport evidence and returns a generic provider
// failover error. Nil errors return nil; wrapped client cancellation returns
// its cause immediately before Ops error recording, activity tracking, or
// provider health updates so disconnection never becomes a provider fault.
// Other failures record sanitized Ops evidence, activity, and persistent
// transport health when configured; persistent writes require a nonnil
// context, and this helper writes no client body.
func (p *UpstreamTransportFailure) Handle(ctx context.Context, c *gin.Context, target *gatewayadapter.ExecutionProvider, err error, passthrough bool) error {
	if err == nil {
		return nil
	}
	// Return client cancellation before recording Ops upstream errors or provider
	// penalties so disconnected requests never emit spurious upstream fault logs
	// or trigger transport failover.
	if errors.Is(err, context.Canceled) {
		return err
	}
	safe := logredact.SanitizeUpstreamQueries(err.Error())
	platform, name := "", ""
	var id int64
	if target != nil {
		platform, name, id = target.Record.Platform, target.Record.Name, target.Record.ID
	}
	SetOpsUpstreamError(c, 0, safe, "")
	AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{Platform: platform, ProviderID: id, ProviderName: name, UpstreamStatusCode: 0, Passthrough: passthrough, Kind: "request_error", Message: safe})
	if p != nil {
		p.Health.Attempt(gatewayadapter.ExecutionRecord(target))
		if httpclient.ClassifyTransportFailure(err).Persistent {
			p.Health.Persistent(ctx, gatewayadapter.ExecutionRecord(target), safe)
		}
	}
	// Replace diagnostic transport text with fixed safe failure evidence for
	// switching providers; final client presentation should not receive raw
	// network or proxy details.
	return &failover.UpstreamFailoverError{StatusCode: http.StatusBadGateway, ResponseBody: transportFailureBody}
}
