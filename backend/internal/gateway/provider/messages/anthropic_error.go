package messages

import (
	"context"
	"fmt"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// anthropic_error.go handles Anthropic HTTP failures through provider policy,
// retry decisions, and client error output. Anthropic HTTP errors retain their
// source status and body for provider policy even when the client receives a
// different error envelope. Direct handling records activity and diagnostics,
// then selects generic output, failover, or display rules in that order.
// Retry-exhausted handling first gives retry policy the captured body through a
// replacement reader.
//
// Display rules can override status or extracted message after recovery has
// been decided. Unmatched direct HTTP 400 responses retain their raw body;
// other unmatched errors use protocol summaries, while exhausted retries use
// their separate generic summary. Additional body logging does not select
// those client display paths. Error results retain the source status in their
// diagnostic text even when a rule supplies another client-facing status.

// presentError records direct HTTP failure observations and handles the
// selected recovery or client-output path. It can classify partial bytes after
// a body read error. Generic policy writes a 500 response, failover returns its
// signal before commitment, and remaining paths commit before applying display.
//
// A matching display rule supplies status and message fields independently.
// Without one, HTTP 400 writes raw captured bytes and other statuses choose
// built-in summaries. The returned error describes the source status and usable
// summary, while response-resource closure stays with the exchange owner.
func (p *errorExchange) presentError(ctx context.Context, models []string) (*gatewayexecution.NativeResult, error) {
	// A completed unsuccessful HTTP exchange still used this provider. Record
	// that activity before parsing the response so body-read failure does not
	// prevent the direct error path's activity observation.
	p.runtime.scheduleActivity(p.target)
	status := p.response.StatusCode
	requestID := p.response.Header.Get("x-request-id")
	record := &p.target.Record
	body, readErr := p.ReadBody()
	if readErr != nil {
		// A read failure can leave partial body evidence for later classification.
		// Record the read error separately while retaining whatever bytes the
		// adapter supplied for diagnostics and policy.
		logging.LegacyPrintf("service.gateway", "[Forward] Failed to fully read upstream error body: Provider=%d(%s) Status=%d err=%v",
			record.ID, record.Name, status, readErr)
	}

	// Keep a bounded routine excerpt even when optional body detail is disabled.
	logging.LegacyPrintf("service.gateway", "[Forward] Upstream error (non-retryable): Provider=%d(%s) Status=%d RequestID=%s Body=%s",
		record.ID, record.Name, status, requestID, logredact.TruncateUTF8(string(body), 1000))

	upstreamMsg := strings.TrimSpace(upstream.ExtractErrorMessage(body))
	upstreamMsg = logredact.SanitizeUpstreamQueries(upstreamMsg)

	p.ScopeDiagnostic(upstreamMsg, status, requestID)

	upstreamDetail := ""
	if p.runtime.options.LogErrorBody {
		maxBytes := p.runtime.options.LogErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		// Bound stored body detail independently of the extracted error summary.
		upstreamDetail = logredact.TruncateUTF8(string(body), maxBytes)
	}
	p.output.SetError(status, upstreamMsg, upstreamDetail)
	p.output.Observe(conversation.Notice{
		RuleBody:           body,
		Platform:           record.Platform,
		ProviderID:         record.ID,
		UpstreamStatusCode: status,
		UpstreamRequestID:  requestID,
		Kind:               "http_error",
		Message:            upstreamMsg,
		Detail:             upstreamDetail,
	})

	// Health policy can terminate output or request provider recovery before a
	// display rule runs. A display override therefore cannot undo a chosen
	// failover or replace the generic policy rejection.
	decision := p.Health(ctx, status, models)
	if decision.Generic {
		p.output.Commit()
		p.output.MessageError(500, "upstream_error", "Upstream gateway error")
		return nil, fmt.Errorf("upstream error: %d (not in custom error codes)", status)
	}
	if decision.Failover {
		return nil, p.Failover(status, body, decision.RetrySameProvider)
	}

	p.output.Commit()

	// Additional body logging follows its diagnostic flag and byte budget.
	// Client display below independently chooses a structured summary, matched
	// rule message, or the direct 400 raw-body path.
	if p.runtime.options.LogErrorBody {
		logging.LegacyPrintf("service.gateway",
			"Upstream error %d (provider=%d platform=%s type=%s): %s",
			status,
			record.ID,
			record.Platform,
			record.Type,
			logredact.TruncateLine(body, p.runtime.options.LogErrorBodyMaxBytes),
		)
	}

	// Match display rules against the source status and body, even though the
	// committed client envelope can use another status or message after matching.
	fallback := errorpolicy.UpstreamResponse(status, true)
	if rule := p.output.MatchRule(record.Platform, status, body); rule != nil {
		out := rule.Resolve(status, upstream.ExtractErrorMessage(body), fallback)
		p.output.ApplyRuleObservation(rule)
		p.output.MessageError(out.Status, errorpolicy.MessagesType(out.Status, out.Type), out.Message)
		summary := upstreamMsg
		if summary == "" {
			summary = out.Message
		}
		if summary == "" {
			return nil, fmt.Errorf("upstream error: %d (passthrough rule matched)", status)
		}
		return nil, fmt.Errorf("upstream error: %d (passthrough rule matched) message=%s", status, summary)
	}

	// An unmatched 400 retains the upstream's request-validation body. Other
	// statuses use built-in summaries and translate upstream authentication or
	// server failure into gateway errors for the client's protocol.
	statusCode, errType, errMsg := fallback.Status, errorpolicy.MessagesType(fallback.Status, fallback.Type), fallback.Message

	if status == 400 {
		p.output.RawError(400, body)
		summary := upstreamMsg
		if summary == "" {
			// A missing extracted message leaves the returned diagnostic error with
			// a bounded raw-body excerpt; the separate upstream 400 body has
			// already been submitted through the raw-output path.
			summary = logredact.TruncateLine(body, 512)
		}
		if summary == "" {
			return nil, fmt.Errorf("upstream error: %d", status)
		}
		return nil, fmt.Errorf("upstream error: %d message=%s", status, summary)
	}

	p.output.MessageError(statusCode, errType, errMsg)

	if upstreamMsg == "" {
		return nil, fmt.Errorf("upstream error: %d", status)
	}
	return nil, fmt.Errorf("upstream error: %d message=%s", status, upstreamMsg)
}
