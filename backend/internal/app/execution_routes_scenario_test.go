package app

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// execution_routes_scenario_test.go exercises each individually enabled
// protocol pair through the gateway using synthetic credentials.

type executionRoute struct {
	platform, kind, mode string
	capability.ExecutionPlan
}

func (r executionRoute) name() string {
	return strings.Join([]string{r.platform, r.kind, r.mode, string(r.ClientProtocol), string(r.Operation), string(r.UpstreamProtocol)}, "_")
}

func (r executionRoute) execute(t *testing.T) {
	switch r.Operation {
	case capability.Conversation:
		runStage7RouteTableGatewayCell(t, conversionRouteEntry{ClientProtocol: r.ClientProtocol, Platform: r.platform, ProviderType: r.kind, UpstreamProtocol: r.UpstreamProtocol}, r.mode)
	case capability.ResponsesSession, capability.RealtimeVoice:
		r.executeSocket(t)
	default:
		r.executeHTTP(t)
	}
}

// withMatrixAuth installs synthetic mode-specific credentials. Agent tasks
// are pre-bound so the fixture never contacts a task registration service.
func withMatrixAuth(t *testing.T, p labProvider, mode string) labProvider {
	if mode == "" {
		return p
	}
	if p.Credentials == nil {
		p.Credentials = make(map[string]any)
	}
	p.Credentials["auth_mode"] = mode
	switch mode {
	case capability.OpenAIAuthModeAgentIdentity:
		_, key, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, err)
		der, err := x509.MarshalPKCS8PrivateKey(key)
		require.NoError(t, err)
		p.Credentials["agent_private_key"] = base64.StdEncoding.EncodeToString(der)
		p.Credentials["agent_runtime_id"] = "runtime-test"
		p.Credentials["task_id"] = "task-test"
	case capability.OpenAIAuthModePersonalAccessToken:
		p.Credentials["access_token"] = "matrix-personal-token"
	default:
		t.Fatalf("unknown test credential mode %q", mode)
	}
	return p
}

// assertMatrixTextExchange ties a real gateway exchange to the intended wire
// protocol and checks the exact scripted receipt in the accounting store.
func assertMatrixTextExchange(t *testing.T, lab *protocolLabRouter, mock *mockupstream.Handler, row conversionRouteEntry, mode string) {
	t.Helper()
	requests := mock.Requests()
	require.Len(t, requests, 1)
	req := requests[0]
	require.Equal(t, string(row.UpstreamProtocol), req.Protocol, req.Path)
	if mode != "" {
		require.True(t, matrixCredential(&http.Request{Header: req.Headers}, mode))
	}
	logs := lab.UsageLogs()
	require.Len(t, logs, 1)
	require.EqualValues(t, 701, logs[0].ProviderID)
	if row.ClientProtocol != row.UpstreamProtocol {
		snap := logs[0].ProtocolConversion
		require.NotNil(t, snap)
		require.Equal(t, "ir_converted", snap.Mode)
		require.Equal(t, string(row.ClientProtocol), snap.ClientProtocol)
		require.Equal(t, string(row.UpstreamProtocol), snap.UpstreamProtocol)
	}
	require.Equal(t, 24, logs[0].InputTokens)
	require.Equal(t, 12, logs[0].OutputTokens)
}
