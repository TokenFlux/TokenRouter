package convert

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/chat"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/messages"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/qoderchat"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/responses"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// TestFlattenNamespaceToolNameConsistencyAcrossCodecs verifies that standalone
// Messages, Chat, Responses, and Qoder codecs plus convert.AdaptResponsesTools
// all produce the exact same flattened tool identifier as
// ir.FlattenNamespaceToolName for default, short, and overlong ASCII scopes.
func TestFlattenNamespaceToolNameConsistencyAcrossCodecs(t *testing.T) {
	cases := []struct {
		name      string // subtest label
		namespace string // source tool namespace
		toolName  string // source unqualified tool name
	}{
		{name: "bare", namespace: "", toolName: "lookup"},
		{name: "default functions", namespace: "functions", toolName: "wait"},
		{name: "short namespace", namespace: "crm", toolName: "lookup"},
		{
			name:      "overlong namespace",
			namespace: "enterprise_observability_telemetry_connector",
			toolName:  "query_distributed_trace_spans_by_service_alpha",
		},
		{
			name:      "overlong sibling",
			namespace: "enterprise_observability_telemetry_connector",
			toolName:  "query_distributed_trace_spans_by_service_bravo",
		},
		{
			name:      "over 128 bytes",
			namespace: strings.Repeat("org_scope_", 8),
			toolName:  strings.Repeat("run_query_", 8) + "end",
		},
	}

	schema := jsontext.Value(`{"type":"object","properties":{}}`)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want64 := ir.FlattenNamespaceToolName(tc.namespace, tc.toolName, 64)
			req := ir.Request{
				Model: "gpt-5",
				Messages: []ir.Message{{
					Role:  ir.RoleUser,
					Parts: []ir.Part{{Kind: ir.PartText, Text: "hi"}},
				}},
				Tools: []ir.Tool{{
					Kind:        ir.ToolFunction,
					Namespace:   tc.namespace,
					Name:        tc.toolName,
					InputSchema: schema,
				}},
			}
			dialect := ir.Dialect{Tools: ir.ToolSupportFunction, ToolNameMaxBytes: 64}

			msgBody, _, err := messages.EncodeRequest(&req, dialect)
			require.NoError(t, err)
			require.Equal(t, want64, gjson.GetBytes(msgBody, "tools.0.name").String(), "messages codec")

			chatBody, _, err := chat.EncodeRequest(&req, dialect)
			require.NoError(t, err)
			require.Equal(t, want64, gjson.GetBytes(chatBody, "tools.0.function.name").String(), "chat codec")

			respBody, _, err := responses.EncodeRequest(&req, dialect)
			require.NoError(t, err)
			require.Equal(t, want64, gjson.GetBytes(respBody, "tools.0.name").String(), "responses codec")

			qoderBody, _, err := qoderchat.EncodeRequest(&req, dialect)
			require.NoError(t, err)
			require.Equal(t, want64, gjson.GetBytes(qoderBody, "tools.0.function.name").String(), "qoderchat codec")

			// Verify convert.AdaptResponsesTools agrees when lowering a namespace declaration.
			if tc.namespace != "" {
				rawReq := `{"model":"gpt-5","tools":[{"type":"namespace","name":"` + tc.namespace + `","tools":[{"type":"function","name":"` + tc.toolName + `","parameters":{"type":"object"}}]}]}`
				adapted, _, _, adaptErr := AdaptResponsesTools([]byte(rawReq), dialect, nil)
				require.NoError(t, adaptErr)
				require.Equal(t, want64, gjson.GetBytes(adapted, "tools.0.name").String(), "convert.AdaptResponsesTools")
			}
		})
	}
}
