package provider

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/provider/qodermodel"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/qoder"
)

// qoder_test_execution_test.go compares the IR-backed Qoder connection probe
// builders and stream readers against the legacy bridge-backed implementation.
// Differential assertions mask only per-request random UUIDs and millisecond
// timestamps so every deterministic message, capability, header, and event
// field stays equivalent before Stage 8 switches production call sites.

// qoderProbeEventSink captures provider TestEvent emissions in memory during
// legacy-vs-IR Qoder probe differential tests.
type qoderProbeEventSink struct {
	events []providercore.TestEvent // ordered probe events emitted so far
}

// qoderProbeSessionStub implements qoderProviderTestSessionProvider and
// qoderProviderTestSessionInvalidator for PAT invalidation assertions.
type qoderProbeSessionStub struct {
	session     *qoder.SessionContext // session returned by GetSession
	invalidated []int64               // provider IDs passed to Invalidate
}

// qoderProbeUserInfoStub implements qoderProviderTestOAuthClient for Global
// site user-info verification tests.
type qoderProbeUserInfoStub struct {
	calls int // count of GetUserInfo invocations
	// info and err configure the fixed GetUserInfo response: a non-nil err fails
	// the Global user-info probe before stream dispatch, whereas info fills absent identity hints.
	info *qoder.UserInfo // user identity returned on success
	err  error           // error returned when non-nil
}

// qoderProbeStreamClientStub records outbound payload bytes and headers while
// returning a fresh SSE body per probe run.
type qoderProbeStreamClientStub struct {
	sseBody string // raw Qoder SSE stream body returned for each call
	// bodies and headers append one cloned entry at matching indices on each
	// StreamRequestContext call so differential assertions inspect paired request captures.
	bodies  [][]byte            // captured JSON request payloads
	headers []map[string]string // captured request header maps
}

// Begin accepts probe stream framing without error for the in-memory event sink.
func (*qoderProbeEventSink) Begin(context.Context, bool) error { return nil }

// Emit appends event onto s.events in arrival order for differential comparison.
func (s *qoderProbeEventSink) Emit(_ context.Context, event providercore.TestEvent) error {
	s.events = append(s.events, event)
	return nil
}

// GetSession returns s.session directly without performing live Qoder credential network calls.
func (s *qoderProbeSessionStub) GetSession(context.Context, *providercore.Record) (*qoder.SessionContext, error) {
	return s.session, nil
}

// Invalidate records providerID on s.invalidated so PAT probes can assert cache eviction.
func (s *qoderProbeSessionStub) Invalidate(providerID int64) {
	s.invalidated = append(s.invalidated, providerID)
}

// GetUserInfo increments s.calls and returns the configured UserInfo and error values.
func (s *qoderProbeUserInfoStub) GetUserInfo(context.Context, string) (*qoder.UserInfo, error) {
	s.calls++
	return s.info, s.err
}

// StreamRequestContext records body and headers and returns a fresh HTTP 200 SSE response.
func (s *qoderProbeStreamClientStub) StreamRequestContext(_ context.Context, _ *qoder.SessionContext, _ string, body []byte, headers map[string]string) (*http.Response, error) {
	s.bodies = append(s.bodies, append([]byte(nil), body...))
	clonedHeaders := make(map[string]string, len(headers))
	maps.Copy(clonedHeaders, headers)
	s.headers = append(s.headers, clonedHeaders)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(s.sseBody)),
	}, nil
}

// normalizeQoderProbePayloadForDiff replaces per-call random UUIDs and begin_at
// timestamps with fixed placeholders in a decoded probe payload map. Callers
// supply valid JSON bytes and compare the returned map across every remaining
// deterministic field.
func normalizeQoderProbePayloadForDiff(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(raw, &payload))
	payload["request_id"] = "<uuid>"
	payload["chat_record_id"] = "<uuid>"
	payload["request_set_id"] = "<uuid>"
	payload["session_id"] = "<uuid>"
	if biz, ok := payload["business"].(map[string]any); ok {
		biz["id"] = "<uuid>"
		biz["begin_at"] = float64(0)
	}
	return payload
}

// newQoderTestRecord constructs an active COSY provider record populated with a
// prepared Qoder model catalog snapshot and public-alias mapping for probe
// tests. Non-empty pat inputs attach a PAT credential so callers can exercise
// pre-probe session cache invalidation.
func newQoderTestRecord(id int64, site string, pat string) *providercore.Record {
	creds := map[string]any{
		"site": site,
		"model_mapping": map[string]any{
			"public-alias": "ultimate",
		},
	}
	if pat != "" {
		creds["pat"] = pat
	}
	rec := &providercore.Record{
		ID:          id,
		Name:        "qoder-probe",
		Platform:    capability.PlatformQoder,
		Type:        capability.ProviderTypeCosy,
		Status:      providercore.StatusActive,
		Schedulable: true,
		Credentials: creds,
	}
	rec.Extra = map[string]any{
		providercore.QoderCatalogExtraKey: map[string]any{
			"identity":   providercore.QoderCatalogIdentity(rec),
			"version":    "v1",
			"fetched_at": time.Now(),
			"models": []map[string]any{
				{
					"key":              "ultimate",
					"alias":            "ultimate",
					"name":             "Ultimate Reasoning",
					"enabled":          true,
					"default":          true,
					"reasoning":        true,
					"can_disable":      true,
					"default_thinking": true,
					"default_effort":   "high",
					"efforts":          []string{"low", "medium", "high"},
					"input_limit":      1000000,
					"context_windows":  []int{200000, 1000000},
					"vision":           true,
				},
			},
		},
	}
	rec.PrepareQoderCatalog()
	return rec
}

// TestBuildQoderTestPayloadIR_MatchesLegacyBuilder builds COSY connection-probe
// payloads through both legacy ParseQoderChatCompletionsPayload and
// BuildQoderTestPayloadIR across Global and CN sites. Every deterministic
// message, capability, context-window, vision, and thinking field must match
// after masking per-request UUIDs and timestamps.
func TestBuildQoderTestPayloadIR_MatchesLegacyBuilder(t *testing.T) {
	catalog := qodermodel.NewCatalog("v1", []qodermodel.Model{
		{
			Key:             "ultimate",
			Alias:           "ultimate",
			Name:            "Ultimate Reasoning",
			Enabled:         true,
			Reasoning:       new(true),
			CanDisable:      new(true),
			DefaultThinking: true,
			DefaultEffort:   "high",
			Efforts:         []string{"low", "medium", "high"},
			InputLimit:      1000000,
			ContextWindows:  []int{200000, 1000000},
			Vision:          new(true),
		},
	})

	for _, site := range []qoder.Site{qoder.SiteGlobal, qoder.SiteCN} {
		t.Run(string(site), func(t *testing.T) {
			resolution := modelrules.View{}.Resolve(modelrules.Target{
				Model:          "ultimate",
				ClientProtocol: string(capability.ProtocolOpenAIChatCompletions),
				ProviderModels: catalog,
			}, modelcatalog.Attributes{})

			prompt := "Write a Python function add(a, b) that returns a + b."
			legacyReqBytes, err := json.Marshal(map[string]any{
				"model":      "ultimate",
				"messages":   []map[string]string{{"role": "user", "content": prompt}},
				"max_tokens": 256,
				"stream":     true,
			})
			require.NoError(t, err)
			legacyReq, err := qoder.ParseQoderChatCompletionsPayload(legacyReqBytes)
			require.NoError(t, err)
			legacyReq.Site = site
			legacyReq.Capabilities = &resolution
			legacyPayload, legacyKey, err := qoder.BuildQoderPayloadWithOptions(legacyReq, "", legacyReq.Messages, true, true)
			require.NoError(t, err)

			irPayload, irKey, err := BuildQoderTestPayloadIR("ultimate", prompt, site, resolution)
			require.NoError(t, err)
			require.Equal(t, legacyKey, irKey)

			legacyRaw, err := json.Marshal(legacyPayload)
			require.NoError(t, err)
			irRaw, err := json.Marshal(irPayload)
			require.NoError(t, err)
			require.Equal(t, normalizeQoderProbePayloadForDiff(t, legacyRaw), normalizeQoderProbePayloadForDiff(t, irRaw))
		})
	}
}

// TestQoderProviderTest_ExecuteIRMatchesLegacyExecute runs legacy Execute and
// IR-backed ExecuteIR side by side across Global and CN sites, PAT session
// invalidation, and varied SSE termination shapes. Both paths must emit
// identical probe events, outbound payloads, headers, and redacted upstream
// error messages.
func TestQoderProviderTest_ExecuteIRMatchesLegacyExecute(t *testing.T) {
	cases := []struct {
		name           string
		site           string
		pat            string
		modelID        string
		sseBody        string
		wantErr        bool
		wantUserInfo   int
		wantInvalidate int
	}{
		{
			name:           "global site with PAT invalidation userinfo probe and DONE stream",
			site:           "global",
			pat:            "QODER_PAT_TEST",
			modelID:        "public-alias",
			sseBody:        "data: {\"body\":\"{\\\"choices\\\":[{\\\"delta\\\":{\\\"content\\\":\\\"def add\\\"}}]}\"}\n\ndata: {\"body\":\"{\\\"choices\\\":[{\\\"delta\\\":{\\\"content\\\":\\\"(a, b): return a + b\\\"}}]}\"}\n\ndata: {\"body\":\"[DONE]\"}\n\n",
			wantErr:        false,
			wantUserInfo:   1,
			wantInvalidate: 1,
		},
		{
			name:           "cn site skips userinfo probe and accepts EOF after parsed usage or text event without DONE",
			site:           "cn",
			pat:            "",
			modelID:        "",
			sseBody:        "data: {\"body\":\"{\\\"choices\\\":[{\\\"delta\\\":{\\\"content\\\":\\\"ok\\\"}}]}\"}\n\ndata: {\"body\":\"{\\\"usage\\\":{\\\"prompt_tokens\\\":5,\\\"completion_tokens\\\":1}}\"}\n\n",
			wantErr:        false,
			wantUserInfo:   0,
			wantInvalidate: 0,
		},
		{
			name:           "wrapped 112 entitlement error redacts secrets and matches legacy probe error",
			site:           "cn",
			pat:            "",
			modelID:        "ultimate",
			sseBody:        "data: {\"statusCodeValue\":403,\"body\":\"{\\\"code\\\":\\\"112\\\",\\\"message\\\":\\\"Denied for bearer secret-abc-123\\\"}\"}\n\n",
			wantErr:        true,
			wantUserInfo:   0,
			wantInvalidate: 0,
		},
		{
			name:           "empty stream before any event fails identically",
			site:           "cn",
			pat:            "",
			modelID:        "ultimate",
			sseBody:        "",
			wantErr:        true,
			wantUserInfo:   0,
			wantInvalidate: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runOne := func(useIR bool) ([]providercore.TestEvent, map[string]any, map[string]string, *qoderProbeSessionStub, *qoderProbeUserInfoStub, error) {
				rec := newQoderTestRecord(91, tc.site, tc.pat)
				sessStub := &qoderProbeSessionStub{
					session: &qoder.SessionContext{
						Identity: &qoder.AuthIdentity{SecurityOauthToken: "oauth-tok"},
					},
				}
				userStub := &qoderProbeUserInfoStub{
					info: &qoder.UserInfo{ID: "uid-filled", Name: "Probe User"},
				}
				clientStub := &qoderProbeStreamClientStub{sseBody: tc.sseBody}
				probe := &QoderProviderTest{
					Sessions: sessStub,
					Client:   clientStub,
					UserInfo: userStub,
				}
				sink := &qoderProbeEventSink{}
				testRun := NewTestRun(t.Context(), nil, sink)
				defer testRun.Cancel()

				var execErr error
				if useIR {
					execErr = probe.ExecuteIR(testRun, rec, tc.modelID, "Write add")
				} else {
					execErr = probe.Execute(testRun, rec, tc.modelID, "Write add")
				}
				require.Len(t, clientStub.bodies, 1)
				return sink.events, normalizeQoderProbePayloadForDiff(t, clientStub.bodies[0]), clientStub.headers[0], sessStub, userStub, execErr
			}

			legacyEvents, legacyPayload, legacyHeaders, legacySess, legacyUser, legacyErr := runOne(false)
			irEvents, irPayload, irHeaders, irSess, irUser, irErr := runOne(true)

			require.Equal(t, tc.wantErr, legacyErr != nil)
			require.Equal(t, tc.wantErr, irErr != nil)
			if tc.wantErr {
				require.Equal(t, legacyErr.Error(), irErr.Error())
				require.NotContains(t, irErr.Error(), "secret-abc-123")
			}
			require.Equal(t, legacyPayload, irPayload)
			require.Equal(t, legacyHeaders, irHeaders)
			require.Equal(t, legacyEvents, irEvents)
			require.Len(t, legacySess.invalidated, tc.wantInvalidate)
			require.Len(t, irSess.invalidated, tc.wantInvalidate)
			require.Equal(t, tc.wantUserInfo, legacyUser.calls)
			require.Equal(t, tc.wantUserInfo, irUser.calls)
			if tc.wantUserInfo > 0 {
				require.Equal(t, "uid-filled", irSess.session.Identity.UID)
				require.Equal(t, "Probe User", irSess.session.Identity.Name)
			}
		})
	}
}
