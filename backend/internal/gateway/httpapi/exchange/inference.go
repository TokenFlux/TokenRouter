package exchange

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
)

// inference.go binds common exchange services and rejection evidence for
// embeddings, native Alpha search and hosted search through Responses.

// InferenceExecutor runs standalone Alpha search and embeddings for an
// already selected provider. Only Alpha search reads PAT metadata and Codex usage.
type InferenceExecutor struct {
	Requests      *OpenAIRequests                     // shared outgoing request services
	Output        *OpenAIResponseOutput               // shared response and health adapters
	CodexUsage    *provideradapter.CodexUsageObserver // Codex quota-header observation service
	Authorization *providercore.OpenAIAuthorization   // PAT account-metadata discovery service
	// Enter optionally registers application work before the native
	// exchange. Successful admission returns cleanup that execution invokes
	// after original response-body closure.
	Enter func() (func(), error)
}

// observeRejection binds the original status and rule body to this dispatch
// before the next selection can overwrite the active provider. The optional
// diagnostic excerpt is independent of rule matching and attempt indexing.
func (s *InferenceExecutor) observeRejection(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, resp *http.Response, body []byte, message, kind string) {
	detail := ""
	if s.Output.Options.LogUpstreamErrorBody {
		limit := s.Output.Options.LogUpstreamErrorBodyMaxBytes
		if limit <= 0 {
			limit = 2048
		}
		detail = logredact.TruncateUTF8(string(s.Output.redact(ctx, provider, body)), limit)
	}
	gatewayhttp.AppendOpsUpstreamError(c, ops.OpsUpstreamErrorEvent{
		RuleBody: body, Platform: provider.Record.Platform, ProviderID: provider.Record.ID, ProviderName: provider.Record.Name,
		UpstreamStatusCode: resp.StatusCode, UpstreamRequestID: resp.Header.Get("x-request-id"),
		Kind: kind, Message: message, Detail: detail,
	}, telemetry.RequestAttemptFromResponse(resp))
}
