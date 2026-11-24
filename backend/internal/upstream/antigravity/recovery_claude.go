package antigravity

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"

	logger "github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/bridge"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	googlewire "github.com/TokenFlux/TokenRouter/internal/protocol/google"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// recovery_claude.go retries rejected Claude requests with staged signature
// cleanup and thinking-budget correction.
// A rejected Claude conversion can retry with less signature-sensitive content
// before attempting a separate budget correction. Each signature stage starts
// from the supplied request and its own copied message slice, so tool
// degradation does not silently become the input to every later stage.
//
// The selected response and captured error text advance together as retry
// outcomes arrive. Thinking-only recovery precedes thinking/tool recovery, and
// an error that leaves signature classification stops further degradation.
// Budget correction uses initial transform options and skips adaptive
// thinking. Failed bodies become readable captured responses, while
// transport/transform failures can leave the selected earlier failure;
// provider retry and logging callbacks own external state.

// ClaudeRecoveryInput supplies original request state and provider routing
// observations for Claude recovery.
type ClaudeRecoveryInput struct {
	ProviderID int64 // selected recovery provider identifier
	// ProviderName identifies diagnostic provider names; Prefix labels logs;
	// ProjectID supplies envelope project identity; Model selects the mapped
	// model for retries.
	ProviderName, Prefix, ProjectID, Model string
	// Request supplies the original conversion state; recovery copies the request
	// value and message slice while other nested request values remain shared.
	Request protocolanthropic.ClaudeRequest
	// InitialOptions supplies budget-retry conversion controls, while signature
	// stages retrieve current transform options through the callback before
	// disabling thinking.
	InitialOptions TransformOptions
}

// ClaudeRecoveryOptions supplies recovery policy, retry ownership, and
// diagnostic callbacks for rejected Claude requests.
type ClaudeRecoveryOptions struct {
	// Retry returns a nonnil response on nil error for a rebuilt request;
	// recovery consumes failures and returns the selected successful body open.
	// The callback cleans up any response returned together with an error.
	Retry func([]byte) (*http.Response, error)
	// SignatureEnabled permits signature-content recovery; BudgetEnabled permits
	// budget correction. Both receive the request context and are required when
	// their respective failure conditions are considered.
	SignatureEnabled, BudgetEnabled func(context.Context) bool
	// TransformOptions supplies current signature-stage controls using ctx;
	// recovery marks thinking resolved and clears thinking before serializing
	// each stripped request.
	TransformOptions func(context.Context) TransformOptions
	// LogConfig supplies body-log enablement and byte limit for signature retry
	// diagnostics; required when the signature branch is selected.
	LogConfig func() (bool, int)
	// ErrorDetail extracts permitted diagnostic detail from captured error bytes;
	// required when an eligible recovery error is observed.
	ErrorDetail func([]byte) string
	// ReadErrorBody captures the initial or budget-retry error bytes; this caller
	// performs selected explicit closes and rebuilds bodies afterward.
	ReadErrorBody func(*http.Response) []byte
	// Observe accepts provider recovery diagnostics synchronously; required on
	// selected observation paths and does not own returned response bodies.
	Observe func(RetryObservation)
	// IsBudgetConstraint recognizes eligible non-signature error wording before
	// BudgetEnabled is evaluated; required for the budget recovery selection
	// branch.
	IsBudgetConstraint func(string) bool
	// BudgetTokens supplies the corrected thinking budget; MinMaxTokens selects
	// when output correction applies; MaxTokens supplies the replacement output
	// allowance below that threshold.
	BudgetTokens, MinMaxTokens, MaxTokens int
	// TruncateForLog formats a bounded signature-retry rate-limit body for logs;
	// required only when that retry returns status 429.
	TruncateForLog func([]byte, int) string
	// TruncateString bounds captured signature-retry detail when body logging is
	// enabled, using the byte limit returned by LogConfig.
	TruncateString func(string, int) string
}

// ClaudeIRRecoveryInput supplies the attempt Exchange, routing identity, and
// wire preparation inputs for IR-backed Claude signature and budget recovery.
type ClaudeIRRecoveryInput struct {
	ProviderID   int64  // selected recovery provider identifier
	ProviderName string // provider display name for diagnostics
	Prefix       string // gateway log prefix string
	// ProjectID supplies the v1internal GCP project identifier required by
	// WrapV1InternalRequest; blank values skip retry wrapping with ErrProjectIDRequired.
	ProjectID string
	Model     string // mapped upstream Claude model identifier
	// IdentityPatchPrompt supplies the operator identity_patch_prompt override
	// passed to InjectIdentityPatchToGeminiRequestWithPrompt; empty strings use
	// the default Antigravity identity prompt.
	IdentityPatchPrompt string
	// Exchange holds the original per-attempt converter whose cached ToolMap and
	// Dialect remain untouched for response tool restoration and carrier sealing.
	Exchange *convert.Exchange
	// InitialGeminiBody optionally supplies the initial unpatched Gemini request
	// bytes from Exchange.UpstreamRequest so unchanged stages skip duplicate sends.
	InitialGeminiBody []byte
}

// ClaudeIRRecoveryOptions supplies recovery predicates, retry dispatch, budget
// rectification bounds, and diagnostic callbacks for RecoverClaudeIR.
type ClaudeIRRecoveryOptions struct {
	// Retry dispatches a rebuilt v1internal request body and returns an open
	// response on nil error; failed responses are captured and closed by recovery.
	Retry func([]byte) (*http.Response, error)
	// SignatureEnabled reports whether staged signature degradation is permitted
	// for ctx; nil disables both thinking-removal and tool-downgrade retries.
	SignatureEnabled func(context.Context) bool
	// BudgetEnabled reports whether thinking budget rectification is permitted for
	// ctx after non-signature HTTP 400 errors; nil disables budget retries.
	BudgetEnabled func(context.Context) bool
	// LogConfig reports whether diagnostic error-body logging is enabled alongside
	// its UTF-8 byte cap; nil leaves diagnostic body logging disabled.
	LogConfig func() (bool, int)
	// ErrorDetail formats bounded diagnostic body text for RetryObservation events
	// when present; nil leaves observation Detail fields empty.
	ErrorDetail func([]byte) string
	// ReadErrorBody captures error bytes from an unsuccessful HTTP response; nil
	// falls back to a bounded 8 KiB read from resp.Body.
	ReadErrorBody func(*http.Response) []byte
	// Observe records synchronous RetryObservation events for Ops diagnostics when
	// configured; nil skips observation callbacks without affecting retry selection.
	Observe func(RetryObservation)
	// IsBudgetConstraint reports whether extracted upstream error wording matches
	// an eligible thinking budget constraint failure; nil disables budget matching.
	IsBudgetConstraint func(string) bool
	// BudgetTokens, MinMaxTokens, and MaxTokens configure thinking budget
	// rectification: BudgetTokens sets the replacement thinkingBudget, while output
	// caps missing or below MinMaxTokens rise to MaxTokens.
	BudgetTokens int // rectified thinkingBudget token allowance
	MinMaxTokens int // output token floor triggering MaxTokens override
	MaxTokens    int // replacement maxOutputTokens cap when below floor
	// TruncateForLog formats bounded HTTP 429 retry error bodies for log lines
	// when body logging is active; nil falls back to raw string conversion.
	TruncateForLog func([]byte, int) string
	// TruncateString bounds UTF-8 detail text under LogConfig's byte limit when
	// body logging is active; nil leaves extracted detail text unbounded.
	TruncateString func(string, int) string
}

// RecoverClaude returns the response selected after eligible signature and
// budget retries. Callers supply a nonnil response/body and callbacks required
// by the chosen branches; successful selected bodies remain open for the
// caller to consume and close.
//
// Signature stages copy the request value and message slice, try thinking
// removal before tool degradation, and skip unchanged or failed
// transformations. Transport errors are observed before trying another stage.
// A non-signature retry response stops degradation and can permit budget
// correction, which skips adaptive thinking and uses initial options. Captured
// failed responses are rebuilt for later readers; this helper does not close
// every replaced initial failure body, so exchange ownership must account for
// consumed bodies.
func RecoverClaude(ctx context.Context, input ClaudeRecoveryInput, resp *http.Response, options ClaudeRecoveryOptions) *http.Response {
	if resp.StatusCode < 400 {
		return resp
	}
	respBody := options.ReadErrorBody(resp)
	claudeReq, projectID, mappedModel, transformOpts, prefix := input.Request, input.ProjectID, input.Model, input.InitialOptions, input.Prefix
	// Select staged degradation for an enabled signature-related 400 so ordinary
	// failures keep their captured body and do not lose tool content.
	if resp.StatusCode == http.StatusBadRequest && IsSignatureRelatedError(respBody) && options.SignatureEnabled(ctx) {
		upstreamMsg := strings.TrimSpace(googlewire.ExtractPlatformMessage(respBody))
		upstreamMsg = logredact.SanitizeUpstreamQueries(upstreamMsg)
		logBody, maxBytes := options.LogConfig()
		upstreamDetail := options.ErrorDetail(respBody)
		options.Observe(RetryObservation{
			ProviderID:         input.ProviderID,
			ProviderName:       input.ProviderName,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  resp.Header.Get("x-request-id"),
			Kind:               "signature_error",
			Message:            upstreamMsg,
			Detail:             upstreamDetail,
		})

		// Try thinking removal before broader tool conversion because the first
		// stage can recover the request while retaining invocation/result content;
		// each stage starts from the supplied request.

		retryStages := []struct {
			name string // diagnostic recovery stage name
			// selected request degradation operation
			strip func(*protocolanthropic.ClaudeRequest) (bool, error)
		}{
			{name: "thinking-only", strip: protocolanthropic.StripThinkingFromClaudeRequest},
			{name: "thinking+tools", strip: protocolanthropic.StripSignatureSensitiveBlocksFromClaudeRequest},
		}

		// Start each stage from the supplied request, skipping unchanged or failed
		// stripping/serialization so an inapplicable recovery does not replace the
		// selected response.
		for _, stage := range retryStages {
			retryClaudeReq := claudeReq
			// Copy the message slice before stage mutation so assigning rewritten turns
			// does not replace entries in the supplied conversation slice.
			retryClaudeReq.Messages = append([]protocolanthropic.ClaudeMessage(nil), claudeReq.Messages...)

			stripped, stripErr := stage.strip(&retryClaudeReq)
			if stripErr != nil || !stripped {
				continue
			}

			logger.LegacyPrintf("service.antigravity_gateway", "Antigravity provider %d: detected signature-related 400, retrying once (%s)", input.ProviderID, stage.name)

			retryOptions := options.TransformOptions(ctx)
			retryOptions.Thinking = nil
			retryOptions.ThinkingResolved = true
			retryGeminiBody, txErr := TransformClaudeToGeminiWithOptions(&retryClaudeReq, projectID, mappedModel, retryOptions)
			if txErr != nil {
				continue
			}
			retryResult, retryErr := options.Retry(retryGeminiBody)
			if retryErr != nil {
				options.Observe(RetryObservation{
					ProviderID:         input.ProviderID,
					ProviderName:       input.ProviderName,
					UpstreamStatusCode: 0,
					Kind:               "signature_retry_request_error",
					Message:            logredact.SanitizeUpstreamQueries(retryErr.Error()),
				})
				logger.LegacyPrintf("service.antigravity_gateway", "Antigravity provider %d: signature retry request failed (%s): %v", input.ProviderID, stage.name, retryErr)
				continue
			}

			retryResp := retryResult
			if retryResp.StatusCode < 400 {
				// The selected retry succeeded; close the preceding response still owned
				// here before returning this new open body for client conversion.
				_ = resp.Body.Close()
				resp = retryResp
				respBody = nil
				break
			}

			// Capture at most eight KiB from the failed retry and close its network
			// body; read failure retains the prefix for classification and
			// reconstruction.
			retryBody, _ := io.ReadAll(io.LimitReader(retryResp.Body, 8<<10))
			_ = retryResp.Body.Close()
			if retryResp.StatusCode == http.StatusTooManyRequests {
				retryBaseURL := ""
				if retryResp.Request != nil && retryResp.Request.URL != nil {
					retryBaseURL = retryResp.Request.URL.Scheme + "://" + retryResp.Request.URL.Host
				}
				logger.LegacyPrintf("service.antigravity_gateway", "%s status=429 rate_limited base_url=%s retry_stage=%s body=%s", prefix, retryBaseURL, stage.name, options.TruncateForLog(retryBody, 200))
			}
			kind := "signature_retry"
			if strings.TrimSpace(stage.name) != "" {
				kind = "signature_retry_" + strings.ReplaceAll(stage.name, "+", "_")
			}
			retryUpstreamMsg := strings.TrimSpace(googlewire.ExtractPlatformMessage(retryBody))
			retryUpstreamMsg = logredact.SanitizeUpstreamQueries(retryUpstreamMsg)
			retryUpstreamDetail := ""
			if logBody {
				retryUpstreamDetail = options.TruncateString(string(retryBody), maxBytes)
			}
			options.Observe(RetryObservation{
				ProviderID:         input.ProviderID,
				ProviderName:       input.ProviderName,
				UpstreamStatusCode: retryResp.StatusCode,
				UpstreamRequestID:  retryResp.Header.Get("x-request-id"),
				Kind:               kind,
				Message:            retryUpstreamMsg,
				Detail:             retryUpstreamDetail,
			})

			// Stop content degradation when the selected retry leaves signature
			// classification, rebuilding its captured response so later budget policy
			// can inspect that failure.
			if retryResp.StatusCode != http.StatusBadRequest || !IsSignatureRelatedError(retryBody) {
				respBody = retryBody
				resp = &http.Response{
					StatusCode: retryResp.StatusCode,
					Header:     retryResp.Header.Clone(),
					Body:       io.NopCloser(bytes.NewReader(retryBody)),
				}
				break
			}

			// Rebuild the failed signature response from captured bytes before the next
			// stage, because its original network body has already been consumed and
			// closed.
			respBody = retryBody
			resp = &http.Response{
				StatusCode: retryResp.StatusCode,
				Header:     retryResp.Header.Clone(),
				Body:       io.NopCloser(bytes.NewReader(retryBody)),
			}
		}
	}

	// Consider budget correction after signature stages select a non-signature
	// 400, so the two recovery mechanisms act on the current captured failure.
	if resp.StatusCode == http.StatusBadRequest && respBody != nil && !IsSignatureRelatedError(respBody) {
		errMsg := strings.TrimSpace(googlewire.ExtractPlatformMessage(respBody))
		if options.IsBudgetConstraint(errMsg) && options.BudgetEnabled(ctx) {
			options.Observe(RetryObservation{
				ProviderID:         input.ProviderID,
				ProviderName:       input.ProviderName,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				Kind:               "budget_constraint_error",
				Message:            errMsg,
				Detail:             options.ErrorDetail(respBody),
			})

			// Skip explicit budget correction for the supplied adaptive mode, whose
			// budget selection follows model rules; other modes can use the corrected
			// enabled configuration.
			if claudeReq.Thinking == nil || claudeReq.Thinking.Type != "adaptive" {
				retryClaudeReq := claudeReq
				retryClaudeReq.Messages = append([]protocolanthropic.ClaudeMessage(nil), claudeReq.Messages...)
				// Allocate separate thinking controls for the budget retry so overwriting
				// its budget does not mutate the supplied request thinking pointer.
				retryClaudeReq.Thinking = &protocolanthropic.ThinkingConfig{
					Type:         "enabled",
					BudgetTokens: options.BudgetTokens,
				}
				// Raise output below the caller correction threshold so this retry pairs
				// its selected thinking budget with the configured output allowance.
				if retryClaudeReq.MaxTokens < options.MinMaxTokens {
					retryClaudeReq.MaxTokens = options.MaxTokens
				}

				logger.LegacyPrintf("service.antigravity_gateway", "Antigravity provider %d: detected budget_tokens constraint error, retrying with rectified budget (budget_tokens=%d, max_tokens=%d)", input.ProviderID, options.BudgetTokens, options.MaxTokens)

				retryOptions := transformOpts
				retryOptions.Thinking = &bridge.GeminiThinkingConfig{IncludeThoughts: true, ThinkingBudget: options.BudgetTokens, BudgetSet: true}
				retryOptions.ThinkingResolved = true
				retryGeminiBody, txErr := TransformClaudeToGeminiWithOptions(&retryClaudeReq, projectID, mappedModel, retryOptions)
				// If budget serialization or dispatch fails, retain the selected failure
				// because this recovery returns a response and suppresses that secondary
				// error.
				if txErr == nil {
					retryResult, retryErr := options.Retry(retryGeminiBody)
					if retryErr == nil {
						retryResp := retryResult
						if retryResp.StatusCode < 400 {
							// Replace the selected failure after budget retry success, closing
							// its current body before caller ownership moves to the accepted
							// response.
							_ = resp.Body.Close()
							resp = retryResp
							respBody = nil
						} else {
							retryBody := options.ReadErrorBody(retryResp)
							_ = retryResp.Body.Close()
							respBody = retryBody
							resp = &http.Response{
								StatusCode: retryResp.StatusCode,
								Header:     retryResp.Header.Clone(),
								Body:       io.NopCloser(bytes.NewReader(retryBody)),
							}
						}
					} else {
						logger.LegacyPrintf("service.antigravity_gateway", "Antigravity provider %d: budget rectifier retry failed: %v", input.ProviderID, retryErr)
					}
				}
			}
		}
	}

	// Restore selected failure bytes as a readable body before returning, because
	// error capture has consumed the stream used by later gateway error handling.
	if resp.StatusCode >= 400 {
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
	}
	return resp
}

// RecoverClaudeIR retries rejected Antigravity Claude exchanges behind
// UseIRConversion by re-encoding detached IR clones through input.Exchange,
// InjectIdentityPatchToGeminiRequestWithPrompt, CleanGeminiRequest, and
// WrapV1InternalRequest. Successful replacement responses return with their
// body open while input.Exchange retains its original ToolMap and ReplayScheme
// for downstream response conversion and CallMemory sealing.
//
// Signature-related HTTP 400 responses try thinking-only degradation before
// thinking-and-tool text degradation, stopping early if a retry leaves
// signature classification so subsequent non-signature HTTP 400 budget
// constraint checks can inspect the latest failure. Budget rectification skips
// adaptive thinking requests and raises undersized output limits to MaxTokens.
func RecoverClaudeIR(
	ctx context.Context,
	input ClaudeIRRecoveryInput,
	resp *http.Response,
	options ClaudeIRRecoveryOptions,
) *http.Response {
	if resp == nil || resp.StatusCode < http.StatusBadRequest || input.Exchange == nil {
		return resp
	}
	var respBody []byte
	if options.ReadErrorBody != nil {
		respBody = options.ReadErrorBody(resp)
	} else if resp.Body != nil {
		respBody, _ = io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	}
	if resp.Body != nil {
		// Close the consumed network body immediately before reconstructing an
		// in-memory reader so replaced failure responses never leak connections.
		_ = resp.Body.Close()
	}
	resp.Body = io.NopCloser(bytes.NewReader(respBody))

	// Select staged IR degradation on signature-related HTTP 400 responses while
	// keeping unrelated bad requests untouched for budget or terminal handling.
	if resp.StatusCode == http.StatusBadRequest &&
		isClaudeRecoverySignatureError(respBody) &&
		options.SignatureEnabled != nil &&
		options.SignatureEnabled(ctx) {
		upstreamMsg := logredact.SanitizeUpstreamQueries(extractClaudeRecoveryErrorMessage(respBody))
		var logBody bool
		var maxBytes int
		if options.LogConfig != nil {
			logBody, maxBytes = options.LogConfig()
		}
		upstreamDetail := ""
		if options.ErrorDetail != nil {
			upstreamDetail = options.ErrorDetail(respBody)
		}
		if options.Observe != nil {
			options.Observe(RetryObservation{
				ProviderID:         input.ProviderID,
				ProviderName:       input.ProviderName,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				Kind:               "signature_error",
				Message:            upstreamMsg,
				Detail:             upstreamDetail,
			})
		}

		// Try thinking-only removal ahead of tool-block downgrading so structured
		// functionCall and functionResponse turns survive whenever possible.
		stages := []struct {
			name   string                                            // diagnostic recovery stage label
			mutate func(*ir.Request, *convert.Dialect) (bool, error) // detached IR mutation stage
		}{
			{name: "thinking-only", mutate: stripIRThinkingForClaudeRecovery},
			{name: "thinking+tools", mutate: stripIRThinkingAndToolsForClaudeRecovery},
		}

		lastGeminiBody := input.InitialGeminiBody
		for _, stage := range stages {
			reencodedGemini, changed, txErr := input.Exchange.ReencodeUpstream(stage.mutate)
			if txErr != nil || !changed || (len(lastGeminiBody) > 0 && bytes.Equal(reencodedGemini, lastGeminiBody)) {
				continue
			}
			lastGeminiBody = reencodedGemini

			wrappedRetryBody, wrapErr := wrapClaudeRecoveryGeminiBody(
				input.ProjectID,
				input.Model,
				input.IdentityPatchPrompt,
				reencodedGemini,
			)
			if wrapErr != nil || options.Retry == nil {
				continue
			}

			logger.LegacyPrintf("service.antigravity_gateway", "Antigravity provider %d: detected signature-related 400, retrying once (%s)", input.ProviderID, stage.name)

			retryResp, retryErr := options.Retry(wrappedRetryBody)
			if retryErr != nil {
				if options.Observe != nil {
					options.Observe(RetryObservation{
						ProviderID:         input.ProviderID,
						ProviderName:       input.ProviderName,
						UpstreamStatusCode: 0,
						Kind:               "signature_retry_request_error",
						Message:            logredact.SanitizeUpstreamQueries(retryErr.Error()),
					})
				}
				logger.LegacyPrintf("service.antigravity_gateway", "Antigravity provider %d: signature retry request failed (%s): %v", input.ProviderID, stage.name, retryErr)
				continue
			}

			if retryResp.StatusCode < http.StatusBadRequest {
				_ = resp.Body.Close()
				return retryResp
			}

			// Bound failed signature-retry body reads to eight KiB and close the
			// retry network stream before rebuilding an in-memory failure response.
			retryBody, _ := io.ReadAll(io.LimitReader(retryResp.Body, 8<<10))
			_ = retryResp.Body.Close()
			if retryResp.StatusCode == http.StatusTooManyRequests && options.TruncateForLog != nil {
				retryBaseURL := ""
				if retryResp.Request != nil && retryResp.Request.URL != nil {
					retryBaseURL = retryResp.Request.URL.Scheme + "://" + retryResp.Request.URL.Host
				}
				logger.LegacyPrintf("service.antigravity_gateway", "%s status=429 rate_limited base_url=%s retry_stage=%s body=%s", input.Prefix, retryBaseURL, stage.name, options.TruncateForLog(retryBody, 200))
			}

			kind := "signature_retry"
			if strings.TrimSpace(stage.name) != "" {
				kind = "signature_retry_" + strings.ReplaceAll(stage.name, "+", "_")
			}
			retryUpstreamMsg := logredact.SanitizeUpstreamQueries(extractClaudeRecoveryErrorMessage(retryBody))
			retryUpstreamDetail := ""
			if logBody && options.TruncateString != nil {
				retryUpstreamDetail = options.TruncateString(string(retryBody), maxBytes)
			}
			if options.Observe != nil {
				options.Observe(RetryObservation{
					ProviderID:         input.ProviderID,
					ProviderName:       input.ProviderName,
					UpstreamStatusCode: retryResp.StatusCode,
					UpstreamRequestID:  retryResp.Header.Get("x-request-id"),
					Kind:               kind,
					Message:            retryUpstreamMsg,
					Detail:             retryUpstreamDetail,
				})
			}

			_ = resp.Body.Close()
			respBody = retryBody
			resp = &http.Response{
				StatusCode: retryResp.StatusCode,
				Header:     retryResp.Header.Clone(),
				Body:       io.NopCloser(bytes.NewReader(retryBody)),
			}

			// Stop degrading history once the retry leaves signature classification so
			// budget rectification below can inspect a newly surfaced constraint 400.
			if retryResp.StatusCode != http.StatusBadRequest || !isClaudeRecoverySignatureError(retryBody) {
				break
			}
		}
	}

	// Evaluate non-adaptive thinking budget rectification on non-signature HTTP 400
	// responses, including constraint errors surfaced after signature recovery.
	if resp.StatusCode == http.StatusBadRequest && respBody != nil && !isClaudeRecoverySignatureError(respBody) {
		errMsg := extractClaudeRecoveryErrorMessage(respBody)
		if options.IsBudgetConstraint != nil &&
			options.IsBudgetConstraint(errMsg) &&
			options.BudgetEnabled != nil &&
			options.BudgetEnabled(ctx) {
			detail := ""
			if options.ErrorDetail != nil {
				detail = options.ErrorDetail(respBody)
			}
			if options.Observe != nil {
				options.Observe(RetryObservation{
					ProviderID:         input.ProviderID,
					ProviderName:       input.ProviderName,
					UpstreamStatusCode: resp.StatusCode,
					UpstreamRequestID:  resp.Header.Get("x-request-id"),
					Kind:               "budget_constraint_error",
					Message:            errMsg,
					Detail:             detail,
				})
			}

			reencodedBudget, changed, txErr := input.Exchange.ReencodeUpstream(func(req *ir.Request, dialect *convert.Dialect) (bool, error) {
				return applyIRBudgetRectification(req, dialect, options.BudgetTokens, options.MinMaxTokens, options.MaxTokens), nil
			})
			if txErr == nil && changed && options.Retry != nil {
				wrappedBudget, wrapErr := wrapClaudeRecoveryGeminiBody(
					input.ProjectID,
					input.Model,
					input.IdentityPatchPrompt,
					reencodedBudget,
				)
				if wrapErr == nil {
					logger.LegacyPrintf("service.antigravity_gateway", "Antigravity provider %d: detected budget_tokens constraint error, retrying with rectified budget (budget_tokens=%d, max_tokens=%d)", input.ProviderID, options.BudgetTokens, options.MaxTokens)
					retryResp, retryErr := options.Retry(wrappedBudget)
					if retryErr == nil {
						if retryResp.StatusCode < http.StatusBadRequest {
							_ = resp.Body.Close()
							return retryResp
						}
						var retryBody []byte
						if options.ReadErrorBody != nil {
							retryBody = options.ReadErrorBody(retryResp)
						} else if retryResp.Body != nil {
							retryBody, _ = io.ReadAll(io.LimitReader(retryResp.Body, 8<<10))
						}
						_ = retryResp.Body.Close()
						_ = resp.Body.Close()
						respBody = retryBody
						resp = &http.Response{
							StatusCode: retryResp.StatusCode,
							Header:     retryResp.Header.Clone(),
							Body:       io.NopCloser(bytes.NewReader(retryBody)),
						}
					} else {
						logger.LegacyPrintf("service.antigravity_gateway", "Antigravity provider %d: budget rectifier retry failed: %v", input.ProviderID, retryErr)
					}
				}
			}
		}
	}

	if resp.StatusCode >= http.StatusBadRequest {
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
	}
	return resp
}

// stripIRThinkingForClaudeRecovery disables top-level reasoning, clears any
// tool-call replay tokens, converts readable historical reasoning segments to
// plain text parts, and removes redacted reasoning parts. Messages emptied by
// reasoning removal receive a "(content removed)" placeholder part.
func stripIRThinkingForClaudeRecovery(req *ir.Request, _ *convert.Dialect) (bool, error) {
	if req == nil {
		return false, nil
	}
	changed := false
	if req.Reasoning != nil {
		req.Reasoning = nil
		changed = true
	}

	for m := range req.Messages {
		msg := &req.Messages[m]
		if len(msg.Parts) == 0 {
			continue
		}
		filtered := make([]ir.Part, 0, len(msg.Parts))
		modifiedMsg := false
		for _, part := range msg.Parts {
			switch part.Kind {
			case ir.PartReasoning:
				modifiedMsg = true
				if part.Reasoning != nil && !part.Reasoning.Redacted {
					if text := strings.Join(part.Reasoning.Segments, ""); text != "" {
						filtered = append(filtered, ir.Part{
							Kind: ir.PartText,
							Text: text,
						})
					}
				}
			case ir.PartToolCall:
				if part.Call != nil && part.Call.Token != nil {
					callCopy := *part.Call
					callCopy.Token = nil
					part.Call = &callCopy
					changed = true
				}
				filtered = append(filtered, part)
			default:
				filtered = append(filtered, part)
			}
		}
		if !modifiedMsg {
			continue
		}
		if len(filtered) == 0 {
			// Supply non-empty placeholder text when every block in the turn was
			// removed so Gemini contents legalization retains turn structure.
			filtered = append(filtered, ir.Part{
				Kind: ir.PartText,
				Text: "(content removed)",
			})
		}
		msg.Parts = filtered
		changed = true
	}
	return changed, nil
}

// stripIRThinkingAndToolsForClaudeRecovery disables top-level reasoning and
// downgrades historical reasoning, tool calls, and tool results into readable
// text parts for the second Claude signature recovery stage. Dedicated RoleTool
// messages convert to RoleUser while retaining embedded media attachments.
func stripIRThinkingAndToolsForClaudeRecovery(req *ir.Request, _ *convert.Dialect) (bool, error) {
	if req == nil {
		return false, nil
	}
	changed := false
	if req.Reasoning != nil {
		req.Reasoning = nil
		changed = true
	}

	for m := range req.Messages {
		msg := &req.Messages[m]
		if len(msg.Parts) == 0 {
			continue
		}
		filtered := make([]ir.Part, 0, len(msg.Parts))
		modifiedMsg := false
		for _, part := range msg.Parts {
			switch part.Kind {
			case ir.PartReasoning:
				modifiedMsg = true
				if part.Reasoning != nil && !part.Reasoning.Redacted {
					if text := strings.Join(part.Reasoning.Segments, ""); text != "" {
						filtered = append(filtered, ir.Part{
							Kind: ir.PartText,
							Text: text,
						})
					}
				}
			case ir.PartToolCall:
				if part.Call == nil {
					continue
				}
				modifiedMsg = true
				filtered = append(filtered, ir.Part{
					Kind: ir.PartText,
					Text: formatDowngradedIRToolCall(part.Call),
				})
			case ir.PartToolResult:
				if part.Result == nil {
					continue
				}
				modifiedMsg = true
				filtered = append(filtered, formatDowngradedIRToolResultParts(part.Result)...)
			default:
				filtered = append(filtered, part)
			}
		}
		if !modifiedMsg {
			continue
		}
		if msg.Role == ir.RoleTool {
			// Switch downgraded RoleTool turns to RoleUser because IR RoleTool
			// messages only carry structured PartToolResult entries.
			msg.Role = ir.RoleUser
		}
		if len(filtered) == 0 {
			// Insert placeholder text when removing redacted reasoning empties the turn
			// so Gemini contents legalization preserves turn alternation.
			filtered = append(filtered, ir.Part{
				Kind: ir.PartText,
				Text: "(content removed)",
			})
		}
		msg.Parts = filtered
		changed = true
	}
	return changed, nil
}

// formatDowngradedIRToolCall renders a structured IR ToolCall into the readable
// "(tool_use)" text format used by stage-two Claude signature recovery. Blank
// tool names, blank call IDs, and empty or "null" JSON arguments are omitted.
func formatDowngradedIRToolCall(call *ir.ToolCall) string {
	text := "(tool_use)"
	if call.Tool.Name != "" {
		text += " name=" + call.Tool.Name
	}
	if call.CallID != "" {
		text += " id=" + call.CallID
	}
	args := strings.TrimSpace(call.Arguments)
	if args != "" && args != "null" {
		text += " input=" + args
	}
	return text
}

// formatDowngradedIRToolResultParts renders an IR ToolResult into a readable
// "(tool_result)" text part followed by any preserved media attachments. Error
// results append "is_error=true" to the header before joining non-empty text lines.
func formatDowngradedIRToolResultParts(res *ir.ToolResult) []ir.Part {
	header := "(tool_result)"
	if res.CallID != "" {
		header += " tool_use_id=" + res.CallID
	}
	if res.IsError {
		header += " is_error=true"
	}

	var textLines []string
	var mediaParts []ir.Part
	for _, sub := range res.Content {
		switch sub.Kind {
		case ir.PartText:
			if sub.Text != "" {
				textLines = append(textLines, sub.Text)
			}
		case ir.PartMedia:
			mediaParts = append(mediaParts, sub)
		}
	}
	if len(textLines) > 0 {
		header += "\n" + strings.Join(textLines, "\n")
	}

	out := make([]ir.Part, 0, 1+len(mediaParts))
	out = append(out, ir.Part{
		Kind: ir.PartText,
		Text: header,
	})
	out = append(out, mediaParts...)
	return out
}

// applyIRBudgetRectification configures explicit enabled thinking with
// budgetTokens on req and dialect while raising missing or sub-threshold
// maxOutputTokens below minMaxTokens up to maxTokens. Nil inputs, non-positive
// budgets, and adaptive thinking requests return false without mutating req or dialect.
func applyIRBudgetRectification(
	req *ir.Request,
	dialect *convert.Dialect,
	budgetTokens, minMaxTokens, maxTokens int,
) bool {
	if req == nil || dialect == nil || budgetTokens <= 0 {
		return false
	}
	// Skip explicit budget rectification when the inbound request requested
	// adaptive thinking, whose budget follows model-rule adaptive defaults.
	if req.Reasoning != nil && req.Reasoning.Mode == "adaptive" {
		return false
	}

	b := int64(budgetTokens)
	req.Reasoning = &ir.ReasoningConfig{
		Mode:         "enabled",
		BudgetTokens: &b,
	}
	dialect.Reasoning.ForceBudget = true
	dialect.Reasoning.Budget = true
	dialect.Reasoning.BudgetMin = 0
	dialect.Reasoning.BudgetMax = 0
	dialect.Reasoning.Supported = nil

	if maxTokens > 0 && (req.MaxOutputTokens == nil || *req.MaxOutputTokens < int64(minMaxTokens)) {
		m := int64(maxTokens)
		req.MaxOutputTokens = &m
	}
	return true
}

// wrapClaudeRecoveryGeminiBody injects the Antigravity identity prompt into
// reencodedGemini, runs CleanGeminiRequest schema normalization, and wraps the
// resulting payload inside a v1internal envelope for mappedModel. Empty
// identityPatchPrompt values use the default Antigravity prompt, CleanGeminiRequest
// errors fall back to the patched Gemini bytes, and blank projectID values
// return ErrProjectIDRequired.
func wrapClaudeRecoveryGeminiBody(
	projectID, mappedModel, identityPatchPrompt string,
	reencodedGemini []byte,
) ([]byte, error) {
	patched, err := InjectIdentityPatchToGeminiRequestWithPrompt(reencodedGemini, identityPatchPrompt)
	if err != nil {
		return nil, err
	}
	// Keep the identity-patched Gemini bytes emitted by codec/generatecontent when
	// CleanGeminiRequest fails so recovery envelope wrapping still proceeds.
	if cleaned, cleanErr := CleanGeminiRequest(patched); cleanErr == nil {
		patched = cleaned
	}
	return WrapV1InternalRequest(projectID, mappedModel, patched)
}

// isClaudeRecoverySignatureError reports whether respBody or its unwrapped
// v1internal response object matches Claude signature or expected-thinking
// error wording. Unwrap failures fall back to the direct raw payload check.
func isClaudeRecoverySignatureError(respBody []byte) bool {
	if IsSignatureRelatedError(respBody) {
		return true
	}
	if unwrapped, err := unwrapV1InternalConvertedPayload(respBody); err == nil && len(unwrapped) > 0 {
		return IsSignatureRelatedError(unwrapped)
	}
	return false
}

// extractClaudeRecoveryErrorMessage extracts trimmed Google platform error text
// from respBody, falling back to an unwrapped v1internal response object when
// the outer wrapper carries the error nested under "response". Bodies without
// an extractable platform error message return an empty string.
func extractClaudeRecoveryErrorMessage(respBody []byte) string {
	msg := strings.TrimSpace(googlewire.ExtractPlatformMessage(respBody))
	if msg != "" {
		return msg
	}
	if unwrapped, err := unwrapV1InternalConvertedPayload(respBody); err == nil && len(unwrapped) > 0 {
		return strings.TrimSpace(googlewire.ExtractPlatformMessage(unwrapped))
	}
	return ""
}
