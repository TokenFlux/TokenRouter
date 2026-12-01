package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	egressprovider "github.com/TokenFlux/TokenRouter/internal/egress/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/deepseektools"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// deepseek_tools_handler.go serves the DeepSeek tool endpoints on the vendor's
// own request and response formats.
// DeepSeek publishes OCR, Search, Fetch, TTS, and ASR outside chat completions,
// so a tool request names its tool through the endpoint and carries no model
// field. The handler therefore reuses shared authentication, group admission,
// moderation, and concurrency, then forwards the bytes unchanged to the
// selected provider's matching path.
//
// Billing differs per tool. Search and Fetch charge one call, OCR charges the
// page count the vendor reports, ASR charges the reported duration in hours,
// and TTS charges the length of the submitted text because the vendor answers
// with audio rather than a count. The capturing writer retains the response
// bytes needed for the first two counts without changing what the client
// receives.

// DeepSeekToolsHTTPPorts extends auxiliary admission with the provider and
// billing operations a tool request needs.
type DeepSeekToolsHTTPPorts interface {
	// NewDeepSeekTool runs one admitted tool exchange and presents its result.
	// The handler has already authenticated, moderated, funded, and acquired the
	// user slot, so the implementation selects a provider, forwards the bytes, and
	// bills the returned units.
	NewDeepSeekTool(*gin.Context, DeepSeekToolInput, *zap.Logger) DeepSeekToolExecution
}

// DeepSeekToolInput carries the admitted tool request to its execution.
type DeepSeekToolInput struct {
	Spec        deepseektools.Spec // tool identity, vendor path and billed unit
	Body        []byte             // request bytes in the vendor's own format
	ContentType string             // original content type including a multipart boundary
}

// DeepSeekToolExecution forwards one tool request and reports whether the
// response was delivered.
type DeepSeekToolExecution interface {
	// Run performs the exchange and writes the response. A non-nil error means the
	// response body was not delivered, so the caller may present a failure.
	Run(context.Context) error
}

// DeepSeekTools serves one tool endpoint. The route suffix selects the
// specification; an unserved suffix returns not found before any admission, so
// an unknown path cannot consume a user slot or reach a provider.
func (h *AuxiliaryHandler) DeepSeekTools(c *gin.Context, tool string) {
	spec, ok := deepseektools.SpecFor(deepseektools.Tool(tool))
	if !ok {
		h.ports.Error(c, http.StatusNotFound, "not_found_error", "Unknown tool endpoint")
		return
	}
	done, accepted := h.BeginRequest(c, "openai")
	if !accepted {
		return
	}
	defer done()

	access, ok := h.ports.Access(c)
	if !ok || !access.HasGroup {
		h.ports.Error(c, http.StatusNotFound, "not_found_error", "Tool API is not supported for this group")
		return
	}
	if !h.ports.Dependencies(c, nil) {
		return
	}
	ports, ok := h.ports.(DeepSeekToolsHTTPPorts)
	if !ok {
		h.ports.Error(c, http.StatusServiceUnavailable, "api_error", "Tool execution is not configured")
		return
	}
	// A failed funding check reports its own status, so the handler returns before
	// reading a body the request cannot pay for.
	if f := h.ports.Billing(c); f != nil {
		h.ports.Error(c, f.Status, f.Code, f.Message)
		return
	}
	body, ok := h.base.readBody(c)
	if !ok {
		return
	}
	contentType := c.GetHeader("Content-Type")
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/json"
	}
	log := h.ports.Logger(c, "handler.deepseek_tools", zap.String("tool", string(spec.Tool)))
	// BindErrors installs the endpoint envelope before execution can write one, so
	// a late failure keeps the same client error shape as admission failures.
	h.ports.BindErrors(c)
	execution := ports.NewDeepSeekTool(c, DeepSeekToolInput{Spec: spec, Body: body, ContentType: contentType}, log)
	if err := execution.Run(c.Request.Context()); err != nil && !c.Writer.Written() {
		h.ports.Error(c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
	}
}

// capturingWriter retains the response bytes a tool bills from while writing
// them to the client unchanged.
// The writer forwards the status and every header, then copies each payload
// write into its buffer. A tool that reports its billable quantity in the body
// therefore keeps both the delivered response and the count.
type capturingWriter struct {
	http.ResponseWriter              // downstream writer receiving the same bytes
	buf                 bytes.Buffer // retained response payload
	status              int          // observed status, zero before WriteHeader
}

// WriteHeader records the status and forwards it once.
func (w *capturingWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

// Write retains the payload and forwards it. A writer that was never given an
// explicit status reports 200 for the retained response.
func (w *capturingWriter) Write(payload []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.buf.Write(payload)
	return w.ResponseWriter.Write(payload)
}

// Captured returns the retained payload, which the caller uses to count billed
// units after delivery.
func (w *capturingWriter) Captured() []byte {
	return w.buf.Bytes()
}

// DeepSeekToolForwarder sends one tool request to a selected provider path and
// bills the units the response reports.
// Pricing, transport, and URL policy are required; a missing dependency stops
// locally with a configured 503 instead of selecting a provider. The vendor
// path is applied to the provider base URL, so a provider serving the documented
// API needs no translation.
type DeepSeekToolForwarder struct {
	Transport    httpclient.UpstreamTransport // shared provider HTTP transport
	URLPolicy    egress.OperatorURLPolicy     // operator target URL validation
	HeaderFilter *egress.CompiledHeaderFilter // configured response header filter
	ReadLimit    int64                        // response body bytes, zero for the shared default
	Biller       DeepSeekToolBiller           // unit settlement for one delivered response
}

// DeepSeekToolBiller settles the units one delivered tool response bills.
type DeepSeekToolBiller interface {
	// Bill charges units for a delivered response and returns an error when the
	// charge could not be settled. Callers ignore the error for output already
	// sent, because the response cannot be retracted.
	Bill(*gin.Context, deepseektools.Spec, int, float64) error
}

// Forward sends the request bytes to the selected provider and returns the
// retained response for unit counting.
// The provider must advertise the tool's upstream path through its configured
// protocol, which the caller has already checked. Transport failures return
// before any bytes reach the client, while a delivered response keeps its status
// and headers even when billing then fails.
func (f *DeepSeekToolForwarder) Forward(ctx context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, input DeepSeekToolInput) ([]byte, error) {
	if f == nil || f.Transport == nil {
		return nil, errors.New("tool forwarding is not configured")
	}
	if target == nil {
		return nil, errors.New("tool provider is required")
	}
	// The tool endpoint names its tool in the path and forwards over the OpenAI chat
	// surface, so the attempt protocol is chat. A provider route exists for that
	// protocol and not for the tool endpoint itself, which is what attempt lookup
	// would otherwise demand.
	ctx = requeststate.WithClientProtocol(ctx, protocol.ProtocolOpenAIChatCompletions)
	selected, err := gatewayprovider.ProviderForProtocolAttempt(ctx, target)
	if err != nil {
		return nil, err
	}
	base, err := f.URLPolicy.Validate((provider.ProtocolTarget{Record: selected.View(), Protocol: protocol.ProtocolOpenAIChatCompletions}).BaseURL())
	if err != nil {
		return nil, err
	}
	proxy := ""
	if selected.Record.Proxy != nil {
		proxy = selected.Record.Proxy.URL()
	}
	endpoint := strings.TrimSuffix(base, "/") + input.Spec.UpstreamPath
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(input.Body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", input.ContentType)
	request.Header.Set("Authorization", "Bearer "+selected.View().GetCredential("api_key"))
	gatewayprovider.BindExecutionHeaders(selected)(request.Header)
	gatewayprovider.FinalizeRequestHeaders(selected, endpoint, clientHeaderReader(c), request.Header)
	response, err := f.Transport.Do(request, proxy, selected.Record.ID, selected.Record.Concurrency)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, f.readLimit()))
	if err != nil {
		return nil, err
	}
	egressprovider.WriteFilteredHeaders(c.Writer.Header(), response.Header, f.HeaderFilter)
	c.Status(response.StatusCode)
	if _, err := c.Writer.Write(payload); err != nil {
		return nil, err
	}
	if response.StatusCode >= http.StatusBadRequest {
		return nil, fmt.Errorf("%w: upstream status %d", ErrToolUpstreamFailed, response.StatusCode)
	}
	return payload, nil
}

// ErrToolUpstreamFailed marks a tool exchange the provider rejected so the
// caller can present its own envelope instead of a partially written response.
var ErrToolUpstreamFailed = errors.New("tool upstream failed")

// readLimit returns the configured response cap, defaulting to sixteen MiB so a
// missing configuration still bounds what the handler buffers.
func (f *DeepSeekToolForwarder) readLimit() int64 {
	if f.ReadLimit > 0 {
		return f.ReadLimit
	}
	return 16 << 20
}
