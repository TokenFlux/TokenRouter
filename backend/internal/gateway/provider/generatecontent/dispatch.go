package generatecontent

import (
	"context"
	"errors"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/health"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// classifyDispatch normalizes pre-response failures for native and converted
// clients. The text loop owns cancellation, replay and terminal framing.
// @project-doc docs/interfaces/antigravity_upstream.md#antigravity_native_execution
func (a *attempt) classifyDispatch(ctx context.Context, target *gatewayprovider.ExecutionProvider, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	platform := target.Record.Platform
	if limit, ok := antigravity.IsAntigravityProviderSwitchError(err); ok {
		status := limit.StatusCode
		message := logredact.SanitizeUpstreamQueries(upstream.ExtractErrorMessage(limit.Body))
		if status == 0 {
			status = http.StatusServiceUnavailable
			message = "Provider model cooldown is active"
		}
		a.SetError(status, message, "")
		a.Observe(ops.OpsUpstreamErrorEvent{
			RuleBody: limit.Body,
			Platform: platform, ProviderID: target.Record.ID, ProviderName: target.Record.Name,
			UpstreamStatusCode: status, UpstreamRequestID: limit.Headers.Get("x-request-id"),
			Kind: "failover", Message: message,
		})
		return &failover.UpstreamFailoverError{Platform: platform, StatusCode: status, ResponseHeaders: limit.Headers, ResponseBody: limit.Body, ProviderBlocked: true}
	}
	dispatch, ok := errors.AsType[*upstream.DispatchError](err)
	if !ok {
		return err
	}
	if dispatch.Preparation {
		return failover.ProviderPreparationFailure(platform)
	}
	failure := failover.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
	if platform == capability.PlatformAntigravity && !dispatch.BeforeSend() {
		// A request may already have reached the remote inference service.
		failure.NextProviderAction = failover.NextProviderStop
	}
	return health.PoolFailure(target, failure)
}
