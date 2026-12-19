package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// client_lab_codex_catalog_scenario_test.go verifies models_list.go and
// models_codex.go through the real app-server picker and the first HTTP turn
// handled by openai_responses_execution.go. The TLS trust root and synthetic
// credential are scoped to the isolated client process.

// TestClientLabCodexCatalog exercises automatic and explicitly configured
// discovery on a custom public name, which cannot be supplied by bundled models.
func TestClientLabCodexCatalog(t *testing.T) {
	if !clientLabEnabled() {
		return
	}
	root := resolveClientLabDir(t)
	const alias = "work/coding"
	const model = "gpt-5.5"
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprintf("explicit=%t", explicit), func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, model, "catalog", "OK"))
			}))
			defer upstream.Close()
			lab := newProtocolLabRouter(t, labOptions{
				Providers:        []labProvider{{Platform: "openai", BaseURL: upstream.URL, ModelMapping: map[string]string{"coding": model}}},
				AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses},
				ModelAttributeRules: []routing.ModelAttributeRule{{Models: []string{model}, Attributes: modelcatalog.Attributes{
					Context: new(64000), InputModalities: new([]string{"text"}), OutputModalities: new([]string{"text"}), ToolCall: new(true), Reasoning: new(true),
					ReasoningOptions: new([]modelcatalog.ReasoningOption{{Type: "effort", Values: []*string{new("low"), new("medium"), new("high")}}}), DefaultReasoningEffort: new("medium"),
				}}},
			})
			// Match the group model before provider mapping. A client choosing
			// high would hit the deny rule after the scoped rewrite to max.
			lab.groupMu.Lock()
			lab.group.RoutingPolicy = accessview.GroupRoutingPolicy{Enabled: true, ModelMapping: map[string]string{alias: "coding"}}
			lab.group.MaxReasoningEffort = "high"
			lab.group.MaxReasoningEffortOverLimit = "deny"
			lab.group.ReasoningEffortMappings = []accessview.ReasoningEffortMapping{{Model: "coding", From: "high", To: "max"}}
			lab.groupMu.Unlock()
			var discovery atomic.Bool
			var request atomic.Pointer[[]byte]
			gateway := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/models" && (r.URL.Query().Get("format") == "codex") == explicit && r.URL.Query().Get("client_version") != "" && r.Header.Get("Authorization") == "Bearer "+clientLabSyntheticAPIKey {
					discovery.Store(true)
				}
				if r.URL.Path == "/v1/responses" {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					request.Store(&body)
					r.Body = io.NopCloser(bytes.NewReader(body))
				}
				lab.ServeHTTP(w, r)
			}))
			cert := startCatalogTLS(t, gateway)
			defer gateway.Close()
			profile := findClientLabProfile("codex")
			profile.clientModel = alias
			invocation := prepareClientLabInvocation(t, root, profile, gateway.URL, "Reply OK", false)
			invocation.env = append(invocation.env, "CODEX_CA_CERTIFICATE="+cert, "SSL_CERT_FILE="+cert)
			config := filepath.Join(invocation.configDir, "config.toml")
			body, err := os.ReadFile(config)
			require.NoError(t, err)
			// Leave the effort unset so only the gateway's default can supply medium.
			text := strings.Replace(string(body), "model_reasoning_effort = \"none\"\n", "", 1)
			if explicit {
				text += "\nmodel_catalog_url = \"" + gateway.URL + "/v1/models?format=codex\"\n"
			}
			require.NoError(t, os.WriteFile(config, []byte(text), 0o600))
			picker := readCodexPicker(t, invocation)
			require.True(t, discovery.Load(), "expected an authenticated gateway catalog request")
			choice := picker.Get(`result.data.#(id=="work/coding")`)
			require.True(t, choice.Exists(), "picker IDs: %s", picker.Get("result.data.#.id"))
			require.Equal(t, "medium", choice.Get("defaultReasoningEffort").String())
			require.JSONEq(t, `["low","medium"]`, choice.Get("supportedReasoningEfforts.#.reasoningEffort").Raw)
			require.Zero(t, calls.Load())
			result := runClientLabSubprocess(t.Context(), invocation, clientLabScriptedTimeout)
			require.NoError(t, result.runErr, "client errors: %v", result.errorMessages)
			require.True(t, result.completed)
			require.Positive(t, calls.Load())
			captured := request.Load()
			require.NotNil(t, captured)
			require.Equal(t, alias, gjson.GetBytes(*captured, "model").String())
			require.Equal(t, "medium", gjson.GetBytes(*captured, "reasoning.effort").String())
			require.True(t, gjson.GetBytes(*captured, `tools.#(name=="apply_patch")`).Exists())
		})
	}
}

// startCatalogTLS uses a separate leaf and CA because the Codex TLS
// verifier rejects httptest's default CA certificate as an end entity.
func startCatalogTLS(t *testing.T, server *httptest.Server) string {
	t.Helper()
	root, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	leaf, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Client lab CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &root.PublicKey, root)
	require.NoError(t, err)
	address, ok := server.Listener.Addr().(*net.TCPAddr)
	require.True(t, ok)
	endpoint := &x509.Certificate{
		SerialNumber: big.NewInt(2), IPAddresses: []net.IP{address.IP},
		NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, endpoint, ca, &leaf.PublicKey, root)
	require.NoError(t, err)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leaf}}}
	path := filepath.Join(t.TempDir(), "lab.pem")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER}), 0o600))
	server.StartTLS()
	return path
}

// readCodexPicker waits for initialization before listing visible models.
// Notifications may be interleaved with either JSON-RPC response.
func readCodexPicker(t *testing.T, inv clientLabInvocation) gjson.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, inv.executable, "app-server", "--stdio")
	cmd.Dir = inv.workDir
	cmd.Env = inv.env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	defer func() {
		_ = stdin.Close()
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Log(stderr.String())
		}
	}()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(nil, 2<<20)
	receive := func(id int64) gjson.Result {
		for scanner.Scan() {
			message := gjson.Parse(scanner.Text())
			if message.Get("id").Int() == id {
				require.False(t, message.Get("error").Exists(), "%s", message.Get("error"))
				return message
			}
		}
		t.Fatalf("missing app-server response %d: %v", id, scanner.Err())
		return gjson.Result{}
	}
	_, err = fmt.Fprintln(stdin, `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"tr_lab","title":"TR Lab","version":"1.0.0"}}}`)
	require.NoError(t, err)
	receive(1)
	_, err = fmt.Fprintln(stdin, `{"method":"initialized"}`)
	require.NoError(t, err)
	_, err = fmt.Fprintln(stdin, `{"id":2,"method":"model/list","params":{}}`)
	require.NoError(t, err)
	return receive(2)
}
