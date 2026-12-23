package transport

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/opencode"
)

// execution_headers.go extracts per-request template variables from gateway
// contexts, applies rendered provider header overrides, and injects DeepSeek
// per-user isolation digests into outbound text payloads. Outbound adapters run
// across HTTP text, passthrough, WebSocket handshakes, media endpoints,
// standalone search, and asynchronous creative tasks, while credential, group,
// and model state live in separate context snapshots. BuildExecutionHeaderVars
// assembles one normalized variable table from those in-memory snapshots
// without querying storage.
//
// Provider-scoped digests use the selected target's persistent ID rather than
// the reduced protocol record, whose ID and Name fields are omitted. Acting
// member profile fields stay distinct from team-owner payer fields on team
// credentials, synthetic placeholder OAuth emails are suppressed, and disabled
// header overrides or DeepSeek user-ID settings return before reading request
// context values.

// WithClientModelIfAbsent records clientModel under telemetry.ClientModel when
// ctx has no nonblank client model yet. Existing composite-key or redirect
// client models remain intact so later media or task stages cannot overwrite them.
func WithClientModelIfAbsent(ctx context.Context, clientModel string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmed := strings.TrimSpace(clientModel)
	if trimmed == "" {
		return ctx
	}
	if existing, _ := ctx.Value(telemetry.ClientModel).(string); strings.TrimSpace(existing) != "" {
		return ctx
	}
	return context.WithValue(ctx, telemetry.ClientModel, trimmed)
}

// ApplyExecutionHeaders renders and writes enabled header overrides for value
// using request attributes from ctx. Nil targets, nil destination maps, and
// disabled override configurations return immediately without building variables.
func ApplyExecutionHeaders(ctx context.Context, value *gatewayprovider.ExecutionProvider, headers http.Header) {
	ApplyExecutionHeadersWithModel(ctx, value, "", headers)
}

// ApplyExecutionHeadersWithModel renders and writes enabled header overrides
// for value using ctx and an optional pre-resolved upstreamModel. Disabled or
// nil inputs return before building template variables.
func ApplyExecutionHeadersWithModel(ctx context.Context, value *gatewayprovider.ExecutionProvider, upstreamModel string, headers http.Header) {
	if value == nil || headers == nil || !value.View().IsHeaderOverrideEnabled() {
		return
	}
	vars := BuildExecutionHeaderVars(ctx, value, upstreamModel)
	provideradapter.ApplyProviderHeaderOverridesWithVars(gatewayprovider.ExecutionProtocolRecord(value), vars, headers)
}

// ApplyRecordExecutionHeaders renders and writes enabled header overrides for a
// raw provider record using ctx and an optional upstreamModel. Callers without
// an ExecutionProvider wrapper use this entry point so provider ID and name
// remain available for template rendering.
func ApplyRecordExecutionHeaders(ctx context.Context, record *provider.Record, upstreamModel string, headers http.Header) {
	if record == nil || headers == nil || !record.IsHeaderOverrideEnabled() {
		return
	}
	vars := buildRecordHeaderVars(ctx, record, requeststate.AttemptRoute{}, upstreamModel)
	provideradapter.ApplyProviderHeaderOverridesWithVars(record, vars, headers)
}

// BindExecutionHeaders returns a callback that renders and applies the target's
// current header overrides using ctx. Each invocation rereads value.Record so
// credential updates made before header construction remain visible.
func BindExecutionHeaders(ctx context.Context, value *gatewayprovider.ExecutionProvider) func(http.Header) {
	return func(headers http.Header) {
		ApplyExecutionHeaders(ctx, value, headers)
	}
}

// BindExecutionHeadersWithModel returns a callback that renders and applies the
// target's current header overrides using ctx and upstreamModel. Each call
// rereads value.Record while keeping upstreamModel as the explicit wire model.
func BindExecutionHeadersWithModel(ctx context.Context, value *gatewayprovider.ExecutionProvider, upstreamModel string) func(http.Header) {
	return func(headers http.Header) {
		ApplyExecutionHeadersWithModel(ctx, value, upstreamModel, headers)
	}
}

// BindExecutionHeaderValueWithModel returns a callback that renders and looks
// up one lowercase header override name using ctx and upstreamModel. Nil or
// disabled targets and entries with unavailable placeholders return false.
func BindExecutionHeaderValueWithModel(ctx context.Context, value *gatewayprovider.ExecutionProvider, upstreamModel string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if value == nil || !value.View().IsHeaderOverrideEnabled() {
			return "", false
		}
		vars := BuildExecutionHeaderVars(ctx, value, upstreamModel)
		return provideradapter.HeaderOverrideValueWithVars(gatewayprovider.ExecutionProtocolRecord(value), vars, name)
	}
}

// ResolveDeepSeekUserID returns the 32-character provider-scoped acting-user
// HMAC digest for outbound DeepSeek text requests when per-user isolation is
// enabled on value. Nil or disabled providers, nonpositive provider IDs, and
// unauthenticated background probes without an AccessSnapshot return empty text.
func ResolveDeepSeekUserID(ctx context.Context, value *gatewayprovider.ExecutionProvider) string {
	if value == nil || value.Record.ID <= 0 || !value.View().IsDeepSeekUserIDEnabled() || ctx == nil {
		return ""
	}
	access, ok := apikey.AccessSnapshotFromContext(ctx)
	if !ok {
		return ""
	}
	actorID := firstPositiveInt64(access.ActorUserID, access.PayerUserID, access.OwnerUserID)
	if actorID <= 0 {
		return ""
	}
	return access.ScopedIdentityHash(value.Record.ID, "user", actorID)
}

// ApplyDeepSeekOutboundUserID writes the authenticated acting-user digest into
// body under the wire field recognized by DeepSeek for wireProtocol (top-level
// user_id on Chat Completions, metadata.user_id on Anthropic Messages, and
// top-level user on Responses) while removing cross-protocol top-level user or
// user_id aliases on Chat and Responses. Disabled providers, unsupported wire
// protocols, non-object or malformed payloads, non-object Messages metadata,
// and unauthenticated probe contexts return body unchanged, while enabled user
// requests overwrite client-supplied identifiers to preserve per-user
// concurrency and KV-cache isolation.
func ApplyDeepSeekOutboundUserID(
	ctx context.Context,
	value *gatewayprovider.ExecutionProvider,
	body []byte,
	wireProtocol protocol.ProtocolID,
) []byte {
	if len(body) == 0 {
		return body
	}
	var setPath, clearPath string
	switch wireProtocol {
	case protocol.ProtocolOpenAIChatCompletions:
		setPath = "user_id"
		clearPath = "user"
	case protocol.ProtocolAnthropicMessages:
		setPath = "metadata.user_id"
	case protocol.ProtocolOpenAIResponses:
		setPath = "user"
		clearPath = "user_id"
	default:
		return body
	}
	userID := ResolveDeepSeekUserID(ctx, value)
	if userID == "" {
		return body
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) < 2 || trimmed[0] != '{' || !gjson.ValidBytes(trimmed) {
		// Malformed or non-object request payloads retain their original bytes
		// so downstream protocol handlers report the underlying syntax failure.
		return body
	}
	if wireProtocol == protocol.ProtocolAnthropicMessages {
		if meta := gjson.GetBytes(body, "metadata"); meta.Exists() && !meta.IsObject() && meta.Type != gjson.Null {
			// Retain non-object metadata values untouched so downstream schema
			// checks reject the caller's invalid metadata representation.
			return body
		}
	}
	patched, err := sjson.SetBytes(body, setPath, userID)
	if err != nil {
		return body
	}
	if clearPath != "" && gjson.GetBytes(patched, clearPath).Exists() {
		if cleaned, delErr := sjson.DeleteBytes(patched, clearPath); delErr == nil {
			patched = cleaned
		}
	}
	return patched
}

// BuildExecutionHeaderVars collects available template variables from ctx,
// value, and explicitUpstreamModel. Absent attributes are omitted from the
// returned map so templates referencing them are skipped cleanly.
func BuildExecutionHeaderVars(ctx context.Context, value *gatewayprovider.ExecutionProvider, explicitUpstreamModel string) egress.HeaderTemplateVars {
	if value == nil {
		return buildRecordHeaderVars(ctx, nil, requeststate.AttemptRoute{}, explicitUpstreamModel)
	}
	return buildRecordHeaderVars(ctx, &value.Record, value.Route, explicitUpstreamModel)
}

// buildRecordHeaderVars populates template variables from ctx, record, route,
// and explicitUpstreamModel without performing external storage reads. Nil
// contexts or records omit their unavailable attributes rather than failing.
func buildRecordHeaderVars(
	ctx context.Context,
	record *provider.Record,
	route requeststate.AttemptRoute,
	explicitUpstreamModel string,
) egress.HeaderTemplateVars {
	vars := make(egress.HeaderTemplateVars, 16)

	var providerID int64
	if record != nil {
		if record.ID > 0 {
			providerID = record.ID
			vars[egress.HeaderVarProviderID] = strconv.FormatInt(record.ID, 10)
		}
		if name := strings.TrimSpace(record.Name); name != "" {
			vars[egress.HeaderVarProviderName] = name
		}
	}

	access, hasAccess := apikey.AccessSnapshotFromContext(ctx)
	var keyView *apikey.APIKey
	if hasAccess {
		keyView = access.KeyView()
		populateIdentityHeaderVars(vars, access, keyView, providerID)
	}

	populateGroupHeaderVars(ctx, vars, keyView)
	populateRequestAndModelHeaderVars(ctx, vars, record, route, explicitUpstreamModel)
	return vars
}

// populateIdentityHeaderVars extracts acting user, payer, team, credential,
// client IP, and provider-scoped digests from an authenticated AccessSnapshot.
// Missing optional views or nonpositive identifiers leave their corresponding
// placeholder keys unset so templates referencing them are skipped cleanly.
func populateIdentityHeaderVars(
	vars egress.HeaderTemplateVars,
	access apikey.AccessSnapshot,
	keyView *apikey.APIKey,
	providerID int64,
) {
	actorID := firstPositiveInt64(access.ActorUserID, access.PayerUserID, access.OwnerUserID)
	if actorID > 0 {
		vars[egress.HeaderVarUserID] = strconv.FormatInt(actorID, 10)
		if digest := access.ScopedIdentityHash(providerID, "user", actorID); digest != "" {
			vars[egress.HeaderVarUserHash] = digest
		}
	}

	payerID := firstPositiveInt64(access.PayerUserID, access.OwnerUserID, actorID)
	if payerID > 0 {
		vars[egress.HeaderVarPayerID] = strconv.FormatInt(payerID, 10)
		if digest := access.ScopedIdentityHash(providerID, "payer", payerID); digest != "" {
			vars[egress.HeaderVarPayerHash] = digest
		}
	}

	if keyView != nil {
		username, email := resolveActingAccountProfile(keyView, actorID)
		if username != "" {
			vars[egress.HeaderVarUserUsername] = username
		}
		// Omit synthetic placeholder addresses created for OAuth providers lacking
		// real mailboxes so internal invalid domains never reach external upstreams.
		if email != "" && !identity.IsReservedEmail(email) {
			vars[egress.HeaderVarUserEmail] = email
		}
		if keyName := strings.TrimSpace(keyView.Name); keyName != "" {
			vars[egress.HeaderVarAPIKeyName] = keyName
		}
		if keyView.Team != nil {
			if teamName := strings.TrimSpace(keyView.Team.Name); teamName != "" {
				vars[egress.HeaderVarTeamName] = teamName
			}
		}
	}

	var teamID int64
	if access.TeamID != nil && *access.TeamID > 0 {
		teamID = *access.TeamID
	} else if keyView != nil && keyView.TeamID != nil && *keyView.TeamID > 0 {
		teamID = *keyView.TeamID
	}
	if teamID > 0 {
		vars[egress.HeaderVarTeamID] = strconv.FormatInt(teamID, 10)
		if digest := access.ScopedIdentityHash(providerID, "team", teamID); digest != "" {
			vars[egress.HeaderVarTeamHash] = digest
		}
	}

	if access.KeyID > 0 {
		vars[egress.HeaderVarAPIKeyID] = strconv.FormatInt(access.KeyID, 10)
		if digest := access.ScopedIdentityHash(providerID, "api_key", access.KeyID); digest != "" {
			vars[egress.HeaderVarAPIKeyHash] = digest
		}
	}

	if clientIP := strings.TrimSpace(access.ClientIP); clientIP != "" {
		vars[egress.HeaderVarClientIP] = clientIP
	}
}

// resolveActingAccountProfile returns trimmed username and email for the acting
// user. Team credentials without a hydrated ActorUser return empty values when
// keyView.User belongs to a different owner so payer details never impersonate a member.
func resolveActingAccountProfile(keyView *apikey.APIKey, actorID int64) (string, string) {
	if keyView == nil {
		return "", ""
	}
	if keyView.ActorUser != nil {
		return strings.TrimSpace(keyView.ActorUser.Username), strings.TrimSpace(keyView.ActorUser.Email)
	}
	if keyView.User != nil && (keyView.TeamID == nil || keyView.User.ID == actorID) {
		return strings.TrimSpace(keyView.User.Username), strings.TrimSpace(keyView.User.Email)
	}
	return "", ""
}

// populateGroupHeaderVars resolves the effective group from RoutingState first
// so composite selection and cross-group fallbacks supersede initial Key
// bindings. When RoutingState carries no group, hydrated Key group fields fill
// any missing group ID or name.
func populateGroupHeaderVars(ctx context.Context, vars egress.HeaderTemplateVars, keyView *apikey.APIKey) {
	if group, ok := requeststate.GroupFromContext(ctx); ok && group != nil {
		if group.ID > 0 {
			vars[egress.HeaderVarGroupID] = strconv.FormatInt(group.ID, 10)
		}
		if name := strings.TrimSpace(group.Name); name != "" {
			vars[egress.HeaderVarGroupName] = name
		}
	}
	if keyView == nil {
		return
	}
	if vars[egress.HeaderVarGroupID] == "" {
		if keyView.Group != nil && keyView.Group.ID > 0 {
			vars[egress.HeaderVarGroupID] = strconv.FormatInt(keyView.Group.ID, 10)
		} else if keyView.GroupID != nil && *keyView.GroupID > 0 {
			vars[egress.HeaderVarGroupID] = strconv.FormatInt(*keyView.GroupID, 10)
		}
	}
	if vars[egress.HeaderVarGroupName] == "" && keyView.Group != nil {
		if name := strings.TrimSpace(keyView.Group.Name); name != "" {
			vars[egress.HeaderVarGroupName] = name
		}
	}
}

// populateRequestAndModelHeaderVars resolves request.id, model.requested, and
// model.upstream across gateway ingress, redirect traces, route plans, and
// provider mapping rules.
//
// Composite-key prefixes and API-key model redirects rewrite the payload model
// before RoutePlan construction while recording the caller's original spelling
// in telemetry.ClientModel and modeltrace. Reading those client-facing sources
// ahead of RoutePlan preserves the caller's requested name, while keeping the
// post-redirect plan model as the fallback basis for effort-aware ModelPolicy
// mapping when explicitUpstreamModel is not supplied by the wire builder.
func populateRequestAndModelHeaderVars(
	ctx context.Context,
	vars egress.HeaderTemplateVars,
	record *provider.Record,
	route requeststate.AttemptRoute,
	explicitUpstreamModel string,
) {
	var clientTelemetryModel, traceClientModel, observedTelemetryModel string
	if ctx != nil {
		if reqID := strings.TrimSpace(telemetry.RequestIDValue(ctx)); reqID != "" {
			vars[egress.HeaderVarRequestID] = reqID
		}
		if v, _ := ctx.Value(telemetry.ClientModel).(string); strings.TrimSpace(v) != "" {
			clientTelemetryModel = strings.TrimSpace(v)
		}
		if trace, ok := modeltrace.FromContext(ctx); ok && trace != nil {
			traceClientModel = strings.TrimSpace(trace.ClientModel)
		}
		if v, _ := ctx.Value(telemetry.Model).(string); strings.TrimSpace(v) != "" {
			observedTelemetryModel = strings.TrimSpace(v)
		}
	}

	var planRequestedModel, groupMappedModel, planEffort, candRequestedModel, candProviderModel string
	if plan, ok := requeststate.RoutePlanFromContext(ctx); ok {
		planRequestedModel = strings.TrimSpace(plan.Models().RequestedModel)
		groupMappedModel = strings.TrimSpace(plan.Models().GroupMappedModel)
		planEffort = plan.ReasoningEffort()
	}
	if cand, ok := route.Candidate(); ok {
		candRequestedModel = strings.TrimSpace(cand.Models.RequestedModel)
		candProviderModel = strings.TrimSpace(cand.Models.ProviderMappedModel)
		if groupMappedModel == "" {
			groupMappedModel = strings.TrimSpace(cand.Models.GroupMappedModel)
		}
	}

	requestedModel := firstNonBlank(
		clientTelemetryModel,
		traceClientModel,
		planRequestedModel,
		candRequestedModel,
		observedTelemetryModel,
	)
	if requestedModel != "" {
		vars[egress.HeaderVarModelRequest] = requestedModel
	}

	upstreamModel := strings.TrimSpace(explicitUpstreamModel)
	if upstreamModel == "" && record != nil {
		basis := firstNonBlank(groupMappedModel, planRequestedModel, candRequestedModel, requestedModel)
		if basis != "" {
			policy := gatewayprovider.ModelPolicy{Record: record, Route: route}
			if hintEffort, set := requeststate.RoutingReasoningEffortLookupFromContext(ctx); set {
				policy = policy.WithEffort(hintEffort)
			} else if planEffort != "" {
				policy = policy.WithEffort(planEffort)
			}
			upstreamModel = strings.TrimSpace(policy.Mapped(basis))
		}
	}
	if upstreamModel == "" {
		upstreamModel = firstNonBlank(candProviderModel, observedTelemetryModel)
	}
	if upstreamModel != "" {
		vars[egress.HeaderVarModelUpstream] = upstreamModel
	}
}

// firstPositiveInt64 returns the first strictly positive value in candidates,
// or zero when none are positive.
func firstPositiveInt64(candidates ...int64) int64 {
	for _, v := range candidates {
		if v > 0 {
			return v
		}
	}
	return 0
}

// firstNonBlank returns the first non-empty trimmed string in candidates, or
// empty text when every candidate is blank.
func firstNonBlank(candidates ...string) string {
	for _, v := range candidates {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// FinalizeRequestHeaders installs the provider's final authentication and
// conversation identity after configured overrides. Callers validate targetURL
// before sending; read supplies inbound client headers and may be nil.
//
// An OpenCode provider owns its bearer key, agent, and session, so those
// replace whatever the protocol builder and overrides wrote. Other API-key
// providers addressed to HTTPS opencode.ai, such as an OpenAI relay pointed at
// that host, receive only the conversation ID; any other destination is left
// untouched so session data never reaches an untrusted origin.
func FinalizeRequestHeaders(value *gatewayprovider.ExecutionProvider, targetURL string, read func(string) string, headers http.Header) {
	if value == nil || headers == nil {
		return
	}
	if value.View().IsOpenCode() {
		opencode.ApplyHeaders(headers, value.View().GetCredential("api_key"), read)
		return
	}
	if value.Record.Type != capability.ProviderTypeAPIKey {
		return
	}
	parsed, err := url.Parse(targetURL)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || !strings.EqualFold(parsed.Hostname(), "opencode.ai") {
		return
	}
	opencode.SetSession(headers, opencode.SessionID(read))
}
