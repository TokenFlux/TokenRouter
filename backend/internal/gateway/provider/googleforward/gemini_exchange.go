package googleforward

import (
	"context"
	"net/http"
	"strings"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	gemininative "github.com/TokenFlux/TokenRouter/internal/upstream/gemini"
)

// geminiExchangeOptions binds a single Google exchange. Retry eligibility is decided by the gateway.
func (s *Gemini) geminiExchangeOptions(c *attempt, provider *gatewayprovider.ExecutionProvider, model string) gemininative.ExchangeOptions {
	options := gemininative.ExchangeOptions{
		ProviderID:   provider.Record.ID,
		ProviderName: provider.Record.Name,
		Platform:     provider.Record.Platform,
		ReadError:    s.readUpstreamErrorBody,
		Sanitize:     logredact.SanitizeUpstreamQueries,
		Message:      upstream.ExtractErrorMessage,
		CheckPolicy: func(ctx context.Context, resp *http.Response) (bool, *http.Response) {
			return s.checkErrorPolicyInLoop(ctx, provider, resp, model)
		},
		Observe: func(value gemininative.ExchangeNotice) {
			c.Observe(ops.OpsUpstreamErrorEvent{
				Platform:           value.Platform,
				ProviderID:         value.ProviderID,
				ProviderName:       value.ProviderName,
				UpstreamStatusCode: value.UpstreamStatusCode,
				UpstreamRequestID:  value.UpstreamRequestID,
				Kind:               value.Kind,
				Message:            value.Message,
				Detail:             value.Detail,
			})
		},
		SetError: func(code int, message, detail string) { c.SetError(code, message, detail) },
		Detail:   s.upstreamErrorDetail,
	}
	options.BuildError = func(err error) error {
		status := http.StatusBadGateway
		if strings.Contains(err.Error(), "missing project_id") {
			status = http.StatusBadRequest
		}
		return c.GoogleError(status, err.Error())
	}
	options.FinalError = func(string) error {
		return &forwardcore.UpstreamFailoverError{Platform: provider.Record.Platform, StatusCode: http.StatusBadGateway, RetryableOnSameProvider: provider.View().IsPoolMode() && provider.View().IsPoolModeRetryableStatus(http.StatusBadGateway)}
	}
	return options
}
