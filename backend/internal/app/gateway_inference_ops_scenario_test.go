package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	opsprovider "github.com/TokenFlux/TokenRouter/internal/ops/provider"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// gateway_inference_ops_scenario_test.go checks the attempts that survive a
// successful inference request after two independent upstream rejections.
func TestGatewayInferenceRecoveredAttempts(t *testing.T) {
	for _, tc := range []struct {
		name           string
		source, target protocol.ProtocolID
		kind, mode     string
		skipFirst      bool
	}{
		{"embeddings", protocol.ProtocolEmbeddings, protocol.ProtocolEmbeddings, "apikey", "", false},
		{"alpha", protocol.ProtocolAlphaSearch, protocol.ProtocolAlphaSearch, "apikey", "", false},
		{"alpha_filtered", protocol.ProtocolAlphaSearch, protocol.ProtocolAlphaSearch, "apikey", "", true},
		{"alpha_pat", protocol.ProtocolAlphaSearch, protocol.ProtocolOpenAIResponses, "oauth", capability.OpenAIAuthModePersonalAccessToken, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := executionRoute{platform: "openai", kind: tc.kind, mode: tc.mode, ExecutionPlan: capability.PlanExecution(tc.source, tc.target, protocol.ImageIntent{})}
			spec := route.httpSpec(t)
			var n atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				count := n.Add(1)
				w.Header().Set("X-Request-Id", fmt.Sprintf("attempt-%d", count))
				if count <= 2 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(503)
					_, _ = fmt.Fprintf(w, `{"error":{"message":"temporary failure","tag":"failure-%d"}}`, count)
					return
				}
				w.Header().Set("Content-Type", spec.replyType)
				_, _ = w.Write([]byte(spec.reply))
			}))
			defer up.Close()
			q := &labOpsErrorRecorder{}
			opts := labOptions{
				OnTelemetry: func(telemetry.RequestRecord) {}, LocalTarget: up.URL, AllowedProtocols: []protocol.ProtocolID{tc.source},
				Ops: ops.NewOpsService(nil, nil, nil, nil, nil, nil, nil, opsprovider.LogControl{}), OpsQueue: q,
			}
			if tc.skipFirst {
				opts.ErrorRules = []*errorpolicy.ErrorPassthroughRule{{Enabled: true, ErrorCodes: []int{503}, Platforms: []string{"openai"}, Keywords: []string{"failure-1"}, MatchMode: errorpolicy.MatchModeAll, PassthroughCode: true, SkipMonitoring: true}}
			}
			for i := range 3 {
				p := route.httpProvider(t, spec, up.URL)
				p.ID += int64(i)
				p.Priority = i
				opts.Providers = append(opts.Providers, p)
			}
			lab := newProtocolLabRouter(t, opts)
			req := httptest.NewRequestWithContext(t.Context(), spec.method, spec.path, strings.NewReader(spec.body))
			req.Header.Set("Authorization", "Bearer "+lab.APIKey)
			req.Header.Set("Content-Type", spec.contentType)
			rec := httptest.NewRecorder()
			lab.ServeHTTP(rec, req)
			require.Equal(t, 200, rec.Code, rec.Body.String())
			require.EqualValues(t, 3, n.Load())
			logs := lab.UsageLogs()
			require.Len(t, logs, 1)
			require.EqualValues(t, 703, logs[0].ProviderID)
			rows := q.Entries()
			require.Len(t, rows, 1)
			row := rows[0]
			require.Equal(t, http.StatusOK, row.StatusCode)
			require.NotNil(t, row.ProviderID)
			require.EqualValues(t, 702, *row.ProviderID)
			first := 1
			if tc.skipFirst {
				first = 2
			}
			require.Len(t, row.UpstreamErrors, 3-first)
			for i, e := range row.UpstreamErrors {
				require.Equal(t, fmt.Sprintf("attempt-%d", first+i), e.UpstreamRequestID)
				require.Nil(t, e.RuleBody)
			}
			row.DetachAttemptDiagnostics()
			require.Len(t, row.Attempts, 3-first)
			for i, attempt := range row.Attempts {
				require.Equal(t, first+i, attempt.Number)
				require.EqualValues(t, 700+first+i, attempt.ProviderID)
				require.Equal(t, 503, attempt.HTTPStatus)
				require.Equal(t, "switch", attempt.RecoveryAction)
			}
		})
	}
}
