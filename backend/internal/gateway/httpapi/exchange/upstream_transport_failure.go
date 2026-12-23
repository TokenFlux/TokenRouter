package exchange

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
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
	gatewayhttp.SetOpsUpstreamError(c, 0, safe, "")
	gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{Platform: platform, ProviderID: id, ProviderName: name, UpstreamStatusCode: 0, Passthrough: passthrough, Kind: "request_error", Message: safe})
	if p != nil {
		p.Health.Attempt(gatewayadapter.ExecutionRecord(target))
		if httpclient.ClassifyTransportFailure(err).Persistent {
			p.Health.Persistent(ctx, gatewayadapter.ExecutionRecord(target), safe)
		}
	}
	// Replace diagnostic transport text with fixed safe failure evidence for
	// switching providers; final client presentation should not receive raw
	// network or proxy details.
	return &failover.UpstreamFailoverError{Platform: platform, StatusCode: http.StatusBadGateway, ResponseBody: transportFailureBody}
}

// handleResourceExchange preserves pre-dispatch evidence before Handle drops
// the private transport cause. No current resource API guarantees cross-provider
// deduplication. A missing response or a partial write is never proof of safety.
// @project-doc docs/interfaces/gateway_error_policy.md#resource_write_recovery
func (p *UpstreamTransportFailure) handleResourceExchange(ctx context.Context, c *gin.Context, target *gatewayadapter.ExecutionProvider, err error, write bool) error {
	if err == nil {
		return nil
	}
	failure := p.Handle(ctx, c, target, err, false)
	if !write || errors.Is(err, context.Canceled) {
		return failure
	}
	evidence, ok := errors.AsType[*upstream.DispatchError](err)
	if !ok {
		evidence = &upstream.DispatchError{Cause: err}
	}
	if evidence.BeforeSend() {
		return failure
	}
	return unknownWriteOutcome(target)
}

// unknownWriteOutcome stops both retry loops while leaving delivery to the
// owning operation after it releases the provider slot.
func unknownWriteOutcome(target *gatewayadapter.ExecutionProvider) *failover.UpstreamFailoverError {
	return &failover.UpstreamFailoverError{
		Platform: target.Record.Platform, StatusCode: http.StatusBadGateway, NextProviderAction: failover.NextProviderStop,
		Reason: failover.WriteOutcomeUnknown,
	}
}

// ambiguousWriteResponse stops recovery before the general HTTP failover
// policy. A proxy timeout or server error cannot prove that creation failed.
func ambiguousWriteResponse(c *gin.Context, target *gatewayadapter.ExecutionProvider, status int) error {
	if status < 300 || (status >= 400 && status < 500 && status != http.StatusRequestTimeout) {
		return nil
	}
	failure := unknownWriteOutcome(target)
	failure.StatusCode = status
	gatewayhttp.SetOpsUpstreamError(c, status, gatewayhttp.UnknownWriteMessage, "")
	gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{ProviderID: target.Record.ID, Platform: target.Record.Platform, UpstreamStatusCode: status, Kind: "write_outcome_unknown", Reason: string(failover.WriteOutcomeUnknown)})
	return failure
}

// readGrokResponse keeps a failed read after a resource write distinct from
// a rejected HTTP response. The owner delivers the terminal error exactly once.
func (s *GrokExecutor) readGrokResponse(ctx context.Context, c *gin.Context, target *gatewayadapter.ExecutionProvider, write bool, reader io.Reader, validReceipt func([]byte) bool) ([]byte, error) {
	if !write {
		return gatewayhttp.ReadUpstreamResponseBody(reader, s.Output.Options.ReadLimit, c, gatewayhttp.OpenAIResponseTooLarge)
	}
	data, err := gatewayhttp.ReadUpstreamResponseBody(reader, s.Output.Options.ReadLimit, c, nil)
	if ctx.Err() == nil && (err != nil || validReceipt != nil && !validReceipt(data)) {
		gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{ProviderID: target.Record.ID, Platform: target.Record.Platform, Kind: "write_outcome_unknown", Reason: string(failover.WriteOutcomeUnknown)})
		return nil, unknownWriteOutcome(target)
	}
	return data, err
}
