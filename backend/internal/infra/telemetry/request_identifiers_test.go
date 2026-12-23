package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRequestIdentifiersSelectOneHeader supplies competing standard and custom
// headers. Only the selected response header becomes an upstream request alias,
// while an absent configured header remains unrecorded.
func TestRequestIdentifiersSelectOneHeader(t *testing.T) {
	for _, tc := range []struct {
		name   string // fixture case label
		header string // selected response header
		want   string // expected diagnostic identifier
	}{
		{"default", "", "standard"},
		{"custom", " X-Client-Request-ID ", "custom"},
		{"missing", "X-Missing-ID", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var saved RequestRecord
			ctx := WithRequestCapture(t.Context(), RequestRecord{RequestID: "local"}, func(r RequestRecord) { saved = r })
			ctx = WithRequestProvider(ctx, 7, tc.header)
			ctx = BeginRequestAttempt(ctx, 1)
			ref := RequestAttemptFromContext(ctx)
			headers := http.Header{"X-Request-Id": {"standard"}, "X-Client-Request-Id": {" custom "}}
			ObserveRequestHeaders(ctx, ref, headers, 200)
			ObserveRequestHeaders(ctx, ref, http.Header{}, 0)
			require.Equal(t, tc.want, saved.Attempts[0].RequestID)
			if tc.want == "" {
				require.Empty(t, saved.Aliases)
			} else {
				require.Equal(t, []RequestAlias{{Kind: "upstream_request", Value: tc.want, Source: ref.Header, AttemptNumber: 1, ProviderID: 7}}, saved.Aliases)
			}
			ObserveResponseID(ctx, ref, "resp_result")
			require.Equal(t, "response", saved.Aliases[len(saved.Aliases)-1].Kind)
			encoded, err := json.Marshal(NormalizeRequestRecord(saved))
			require.NoError(t, err)
			var decoded RequestRecord
			require.NoError(t, json.Unmarshal(encoded, &decoded))
			require.Equal(t, saved.Aliases, decoded.Aliases)
		})
	}
}

// TestRequestIdentifiersKeepDispatchOwnership returns an old response after a
// replacement dispatch. Different and same-provider retries retain separate IDs,
// and a mismatched provider cannot modify the referenced attempt.
func TestRequestIdentifiersKeepDispatchOwnership(t *testing.T) {
	for _, nextProvider := range []int64{7, 8} {
		var saved RequestRecord
		root := WithRequestCapture(t.Context(), RequestRecord{RequestID: "local"}, func(r RequestRecord) { saved = r })
		first := BeginRequestAttempt(WithRequestProvider(root, 7, "X-Client-Request-ID"), 1)
		second := BeginRequestAttempt(WithRequestProvider(root, nextProvider, ""), 2)
		ObserveRequestHeaders(second, RequestAttemptFromContext(second), http.Header{"X-Request-Id": {"second"}}, 200)
		ObserveRequestHeaders(first, RequestAttemptFromContext(first), http.Header{"X-Request-Id": {"unselected"}, "X-Client-Request-Id": {"first"}}, 502)
		wrong := RequestAttemptFromContext(second)
		wrong.ProviderID = 999
		ObserveRequestHeaders(second, wrong, http.Header{"X-Request-Id": {"wrong"}}, 400)
		require.Equal(t, "first", saved.Attempts[0].RequestID)
		require.Equal(t, "second", saved.Attempts[1].RequestID)
		require.Equal(t, 200, saved.Attempts[1].Status)
		require.Len(t, saved.Aliases, 2)
		require.Equal(t, RequestAttemptRef{}, FindRequestAttempt(root, 2, 999))
		require.Equal(t, RequestAttemptRef{}, FindRequestAttempt(root, 2, nextProvider, http.Header{"X-Request-Id": {"first"}}))
		if nextProvider == 7 {
			require.Equal(t, RequestAttemptRef{}, FindRequestAttempt(root, 0, 7))
		}
	}
}

// TestRequestIdentifiersPreserveLegacyAndRejectInvalidValues round-trips ambiguous
// historical aliases and invalid new observations. Prefixes never assign a new
// category, and unrecordable values cannot replace a valid identifier.
func TestRequestIdentifiersPreserveLegacyAndRejectInvalidValues(t *testing.T) {
	var saved RequestRecord
	root := WithRequestCapture(context.Background(), RequestRecord{RequestID: "local", Aliases: []RequestAlias{{Kind: "upstream", Value: "resp_legacy"}}}, func(r RequestRecord) { saved = r })
	ctx := BeginRequestAttempt(WithRequestProvider(root, 7, ""), 0)
	ref := RequestAttemptFromContext(ctx)
	ObserveRequestHeaders(ctx, ref, http.Header{"X-Request-Id": {"invalid\x00id"}}, 200)
	require.Empty(t, saved.Attempts[0].RequestID)
	ObserveRequestHeaders(ctx, ref, http.Header{"X-Request-Id": {"valid"}}, 200)
	ObserveRequestHeaders(ctx, ref, http.Header{"X-Request-Id": {"replacement"}}, 200)
	require.Equal(t, "valid", saved.Attempts[0].RequestID)
	require.Equal(t, RequestAlias{Kind: "upstream", Value: "resp_legacy"}, saved.Aliases[0])
	require.Len(t, saved.Aliases, 2)
}

// TestRequestFailureKeepsObservedIdentity rejects another provider's reference
// and ignores failure after a completed outcome. A matching transport failure
// retains its selected ID even after an empty subsequent header observation.
func TestRequestFailureKeepsObservedIdentity(t *testing.T) {
	var saved RequestRecord
	ctx := WithRequestCapture(t.Context(), RequestRecord{RequestID: "local"}, func(r RequestRecord) { saved = r })
	ctx = BeginRequestAttempt(WithRequestProvider(ctx, 7, "X-Custom"), 0)
	ref := RequestAttemptFromContext(ctx)
	ObserveRequestHeaders(ctx, ref, http.Header{"X-Custom": {"known"}}, 200)
	wrong := ref
	wrong.ProviderID = 8
	ObserveRequestResult(ctx, wrong, errors.New("failed"))
	require.Equal(t, "running", saved.Attempts[0].Outcome)
	ObserveRequestResult(ctx, ref, errors.New("failed"))
	ObserveRequestHeaders(ctx, ref, nil, 0)
	require.Equal(t, "failed", saved.Attempts[0].Outcome)
	require.Equal(t, "known", saved.Attempts[0].RequestID)
	UpdateRequest(ctx, func(record *RequestRecord) { record.Attempts[0].Outcome = "completed" })
	ObserveRequestResult(ctx, ref, errors.New("failed"))
	require.Equal(t, "completed", saved.Attempts[0].Outcome)
	require.Len(t, saved.Aliases, 1)
}

// TestUpstreamHTTPStatusFollowsCurrentDispatch retries a provider and delivers the
// abandoned attempt's headers late. Only the final dispatch can supply a wire
// status, including when a later selection stops before opening a connection.
func TestUpstreamHTTPStatusFollowsCurrentDispatch(t *testing.T) {
	root := WithRequestCapture(t.Context(), RequestRecord{}, nil)
	provider := WithRequestProvider(root, 7, "")
	first := BeginRequestAttempt(provider, 0)
	ObserveRequestHeaders(first, RequestAttemptFromContext(first), nil, 502)
	require.Equal(t, new(502), UpstreamHTTPStatus(root, 7))

	second := BeginRequestAttempt(provider, 0)
	ObserveRequestHeaders(first, RequestAttemptFromContext(first), nil, 503)
	require.Nil(t, UpstreamHTTPStatus(root, 7))
	ObserveRequestHeaders(second, RequestAttemptFromContext(second), nil, 200)
	require.Equal(t, new(200), UpstreamHTTPStatus(root, 7))
	require.Nil(t, UpstreamHTTPStatus(root, 8))

	ResetUpstreamHTTPStatus(provider)
	ObserveRequestHeaders(second, RequestAttemptFromContext(second), nil, 200)
	require.Nil(t, UpstreamHTTPStatus(root, 7))
}

// TestBridgeEncodingFollowsDispatch keeps a late error with its own provider
// and ordinal, even after another request to that provider has succeeded.
func TestBridgeEncodingFollowsDispatch(t *testing.T) {
	var saved RequestRecord
	notifications := 0
	root := WithRequestCapture(t.Context(), RequestRecord{}, func(r RequestRecord) { saved = r; notifications++ })
	ctx := WithRequestProvider(root, 7, "")
	first := BeginRequestAttempt(WithRequestCompression(ctx, RequestCompression{OriginalBytes: 12345, WireBytes: 3500, Status: CompressionApplied, Level: 1}), 0)
	second := BeginRequestAttempt(WithRequestCompression(ctx, RequestCompression{OriginalBytes: 555, WireBytes: 555, Status: CompressionBelowThreshold}), 0)
	ObserveRequestResult(second, RequestAttemptFromContext(second), nil)
	before := notifications
	ObserveRequestResult(first, RequestAttemptFromContext(first), errors.New("dial failed"))
	require.Equal(t, before+1, notifications)
	require.Equal(t, int64(3500), saved.Attempts[0].FailureTimings["upstream_request_bytes"])
	require.Equal(t, int64(1), saved.Attempts[0].FailureTimings["upstream_request_zstd_level"])
	require.Nil(t, saved.Attempts[1].FailureTimings)
	require.Nil(t, saved.FailureTimings)
}

// The request summary has a bounded history. Explicit monitoring records
// must still be able to tell two later dispatches apart.
func TestDispatchBeyondSummaryLimit(t *testing.T) {
	root := WithRequestCapture(t.Context(), RequestRecord{}, nil)
	ctx := WithRequestProvider(root, 7, "")
	for i := range 260 {
		ResetUpstreamHTTPStatus(ctx)
		attempt := BeginRequestAttempt(ctx, 0)
		require.Equal(t, i+1, RequestAttemptFromContext(attempt).Number)
	}
}
