package gemini

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// exchange.go dispatches one request with optional signature repair.

// ExchangeNotice identifies an upstream exchange observation and its selected
// diagnostic fields.
type ExchangeNotice struct {
	RuleBody []byte `json:"-"` // borrowed only for synchronous failure rule matching
	// Platform identifies the selected platform; ProviderName identifies its
	// display name.
	Platform, ProviderName string
	ProviderID             int64 // selected provider audit identifier
	UpstreamStatusCode     int   // upstream HTTP status; zero for transport failure
	// UpstreamRequestID identifies the server request; Kind classifies
	// observation; Message supplies public-safe text; Detail supplies diagnostic
	// text.
	UpstreamRequestID, Kind, Message, Detail string
}

// ExchangeOptions supplies synchronous construction, retry policy,
// diagnostics, and body-recovery callbacks.
type ExchangeOptions struct {
	ProviderID int64 // selected provider audit identifier
	// ProviderName labels provider; Platform labels platform; RequestIDHeader
	// selects the initial request-ID header.
	ProviderName, Platform, RequestIDHeader string
	// CountFallback enables an estimate when upstream counting is unavailable.
	// EstimateCount is required when this flag is used, and the estimate remains
	// separate from usage.
	CountFallback bool // native token estimate selection
	// Build and Do are required on every attempt. Other callback fields are
	// called synchronously on their applicable error, policy, throttle, or
	// recovery path and callers supply those used by their selected exchange.
	Build func(context.Context) (*http.Request, string, error) // request and ID-header construction
	// Do returns a nonnil response and body on success. Exchange owns cleanup on failure.
	Do            func(*http.Request) (*http.Response, error) // upstream HTTP exchange callback
	EstimateCount func() int                                  // native fallback token estimation
	ReadError     func(*http.Response) []byte                 // error response body consumption
	// CheckPolicy returns the readable response used for subsequent status
	// handling, including a nonnil replacement when matched. It owns any original
	// stream consumed or replaced during evaluation.
	CheckPolicy func(context.Context, *http.Response) (bool, *http.Response) // error-policy evaluation and response replacement
	Observe     func(ExchangeNotice)                                         // exchange diagnostic observation callback
	SetError    func(int, string, string)                                    // terminal error state callback
	// Message extracts error text; Detail extracts diagnostic body text.
	Message, Detail func([]byte) string
	Sanitize        func(string) string // diagnostic text redaction callback
	// RepairToolReplay rebuilds converted request history without replay
	// signatures after a signature rejection. True permits one repair.
	RepairToolReplay func() bool
}

// ExchangeResult carries a selected response or a separate native token
// estimate.
type ExchangeResult struct {
	CandidateCount int // final request candidate count

	// Response and EstimatedTokens represent alternative outcomes. A nonnil
	// response body belongs to the caller; a native estimate outcome has no
	// response body to close.
	Response        *http.Response // caller-owned selected HTTP response
	RequestIDHeader string         // selected upstream ID-header name
	EstimatedTokens *int           // independent native token estimate
}

func exchange(ctx context.Context, options ExchangeOptions) (ExchangeResult, error) {
	requestIDHeader := options.RequestIDHeader
	var resp *http.Response
	candidateCount := 1
	repairedReplay := false

	for {
		if err := ctx.Err(); err != nil {
			return ExchangeResult{}, err
		}
		upstreamReq, idHeader, err := options.Build(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ExchangeResult{}, ctx.Err()
			}
			return ExchangeResult{}, &upstream.DispatchError{Preparation: true, Cause: err}
		}
		if idHeader != "" {
			requestIDHeader = idHeader
		}
		candidateCount = requestCandidateCount(upstreamReq)

		resp, err = options.Do(upstreamReq)
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			// Caller cancellation terminates the exchange directly, whereas transport
			// header deadlines leave ctx active for outer recovery classification.
			if ctx.Err() != nil {
				return ExchangeResult{}, ctx.Err()
			}
			if errors.Is(err, context.Canceled) {
				return ExchangeResult{}, context.Canceled
			}
			safeErr := options.Sanitize(err.Error())
			options.Observe(ExchangeNotice{
				Platform:           options.Platform,
				ProviderID:         options.ProviderID,
				ProviderName:       options.ProviderName,
				UpstreamStatusCode: 0,
				Kind:               "request_error",
				Message:            safeErr,
			})
			if options.CountFallback {
				estimated := options.EstimateCount()
				return ExchangeResult{EstimatedTokens: &estimated}, nil
			}
			options.SetError(0, safeErr, "")
			return ExchangeResult{}, &upstream.DispatchError{Cause: err}
		}
		if options.CheckPolicy != nil {
			matched, rebuilt := options.CheckPolicy(ctx, resp)
			resp = rebuilt
			if matched {
				break
			}
		}

		// Rebuild one compatibility request without replayed tokens or CallMemory
		// bindings when upstream rejects a cached or replayed signature with HTTP 400.
		if resp.StatusCode == http.StatusBadRequest && !repairedReplay && options.RepairToolReplay != nil {
			respBody := options.ReadError(resp)
			_ = resp.Body.Close()
			if IsGeminiSignatureRelatedError(respBody) && upstream.TakeRepair(ctx, upstream.RepairSignature) && options.RepairToolReplay() {
				upstreamReqID := resp.Header.Get(requestIDHeader)
				if upstreamReqID == "" {
					upstreamReqID = resp.Header.Get("x-goog-request-id")
				}
				upstreamMsg := ""
				if options.Message != nil {
					upstreamMsg = strings.TrimSpace(options.Message(respBody))
				}
				if options.Sanitize != nil {
					upstreamMsg = options.Sanitize(upstreamMsg)
				}
				upstreamDetail := ""
				if options.Detail != nil {
					upstreamDetail = options.Detail(respBody)
				}
				if options.Observe != nil {
					options.Observe(ExchangeNotice{
						RuleBody:           respBody,
						Platform:           options.Platform,
						ProviderID:         options.ProviderID,
						ProviderName:       options.ProviderName,
						UpstreamStatusCode: resp.StatusCode,
						UpstreamRequestID:  upstreamReqID,
						Kind:               "signature_error",
						Message:            upstreamMsg,
						Detail:             upstreamDetail,
					})
				}
				logging.LegacyPrintf(
					"service.gemini_converted",
					"Gemini provider %d: detected signature-related 400, retrying with compatibility replay format",
					options.ProviderID,
				)
				repairedReplay = true

				continue
			}
			// Restore a readable HTTP 400 body when signature recovery is inapplicable
			// so subsequent policy checks and client error mappers inspect the payload.
			resp = &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     resp.Header.Clone(),
				Body:       io.NopCloser(bytes.NewReader(respBody)),
			}
		}

		// Run policy checks once for Google accounts after signature repair has
		// either skipped or already been spent on an earlier iteration.
		if options.CountFallback && (resp.StatusCode == 429 || resp.StatusCode >= 500) {
			_ = resp.Body.Close()
			estimated := options.EstimateCount()
			return ExchangeResult{EstimatedTokens: &estimated}, nil
		}
		break
	}
	return ExchangeResult{Response: resp, RequestIDHeader: requestIDHeader, CandidateCount: candidateCount}, nil
}
