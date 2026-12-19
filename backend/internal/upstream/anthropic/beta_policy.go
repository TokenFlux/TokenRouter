package anthropic

import (
	"strings"

	"github.com/tidwall/gjson"

	wire "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
)

// beta_policy.go evaluates group-level Anthropic Fast Mode and 1M Context
// policies and returns blocking errors and outbound beta header filters.
// Blocking inspects client headers, body fast-speed flags, or synthesized
// beta tokens, while filtering builds a drop set that request builders apply
// to both required and client-supplied headers.
//
// Evaluating synthesized tokens separately lets request preparation reject a
// capability added after the client header check, while the caller decides
// how a reported BetaBlockedError becomes an HTTP 400 response.

// GroupBetaPolicy carries a routing group's normalized Anthropic Fast Mode
// and 1M Context policy settings for request evaluation.
type GroupBetaPolicy struct {
	FastPolicy      string // follow_request, force_fast, filter, or block
	Context1MPolicy string // pass, filter, or block
}

// BetaPolicyResult holds the first blocking error and accumulated filter tokens.
type BetaPolicyResult struct {
	// BlockErr retains the first matching block error; nil means no block policy
	// matched the inspected request.
	BlockErr *BetaBlockedError // selected blocking error
	// FilterSet contains exact filter tokens even when absent from the client
	// header; nil means no filter policy contributed.
	FilterSet map[string]struct{} // outbound drop tokens
}

// BetaBlockedError carries the rejection message for a blocked beta request.
type BetaBlockedError struct {
	Message string // selected rejection text
}

// Error returns the beta blocking message for the caller.
func (e *BetaBlockedError) Error() string { return e.Message }

// HasFastSpeed reports whether body declares top-level speed="fast" after
// trimming and case-folding. Empty or nonmatching bodies return false.
func HasFastSpeed(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(gjson.GetBytes(body, "speed").String()), "fast")
}

// EvaluateGroupBetaPolicy applies group Fast Mode and 1M Context policies to
// an inbound beta header and optional body fast-speed flag.
//
// Block checks run for BetaFastMode (from betaHeader or fastBodyRequested) and
// BetaContext1M (from betaHeader); the first matching block wins. Filter
// policies contribute their respective tokens to FilterSet even when absent
// from betaHeader so downstream header synthesis enforces the same exclusions.
func EvaluateGroupBetaPolicy(policy GroupBetaPolicy, betaHeader string, fastBodyRequested bool) BetaPolicyResult {
	var result BetaPolicyResult
	addFilter := func(token string) {
		if result.FilterSet == nil {
			result.FilterSet = make(map[string]struct{})
		}
		result.FilterSet[token] = struct{}{}
	}

	switch strings.ToLower(strings.TrimSpace(policy.FastPolicy)) {
	case "block":
		if fastBodyRequested || (betaHeader != "" && ContainsBetaToken(betaHeader, wire.BetaFastMode)) {
			result.BlockErr = &BetaBlockedError{Message: "beta feature " + wire.BetaFastMode + " is not allowed"}
		}
	case "filter":
		addFilter(wire.BetaFastMode)
	}

	switch strings.ToLower(strings.TrimSpace(policy.Context1MPolicy)) {
	case "block":
		if result.BlockErr == nil && betaHeader != "" && ContainsBetaToken(betaHeader, wire.BetaContext1M) {
			result.BlockErr = &BetaBlockedError{Message: "beta feature " + wire.BetaContext1M + " is not allowed"}
		}
	case "filter":
		addFilter(wire.BetaContext1M)
	}

	return result
}

// CheckGroupBetaPolicyBlockForTokens returns a BetaBlockedError when any token
// in tokens is blocked by policy. Empty token lists return nil. Callers invoke
// this helper after request preparation synthesizes or translates platform
// beta tokens so forced or body-implied features cannot bypass group blocks.
func CheckGroupBetaPolicyBlockForTokens(policy GroupBetaPolicy, tokens []string) *BetaBlockedError {
	if len(tokens) == 0 {
		return nil
	}
	tokenSet := BuildBetaTokenSet(tokens)
	if strings.EqualFold(strings.TrimSpace(policy.FastPolicy), "block") {
		if _, present := tokenSet[wire.BetaFastMode]; present {
			return &BetaBlockedError{Message: "beta feature " + wire.BetaFastMode + " is not allowed"}
		}
	}
	if strings.EqualFold(strings.TrimSpace(policy.Context1MPolicy), "block") {
		if _, present := tokenSet[wire.BetaContext1M]; present {
			return &BetaBlockedError{Message: "beta feature " + wire.BetaContext1M + " is not allowed"}
		}
	}
	return nil
}
